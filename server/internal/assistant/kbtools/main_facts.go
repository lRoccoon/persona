package kbtools

import (
	"context"
	"crypto/sha256"
	"fmt"
	"html"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const narrowLocalKBEnv = "PERSONA_MEMORY_NARROW_LOCAL_KB"

// NarrowLocalKBEnabled opts in to local fallback without a primary reader.
func NarrowLocalKBEnabled() bool {
	return memorycontrols.RecallSwitchOn(os.Getenv(narrowLocalKBEnv))
}

const (
	semanticUnavailable        = "unavailable"
	semanticConfirmedEmpty     = "confirmed_empty"
	semanticCandidatesFiltered = "candidates_filtered"
	semanticHasResults         = "results"
)

// A timed-out branch publishes the zero value. Derive the state so a
// completed empty read cannot be confused with an unavailable provider.
type semanticFacts struct {
	completed bool
	// filtered marks a provider answer that carried candidates but every one
	// was removed by Core sensitivity, source or visibility checks.
	filtered bool
	entries  []memoryapp.Entry
}

func (r semanticFacts) state() string {
	if !r.completed {
		return semanticUnavailable
	}
	if r.filtered {
		return semanticCandidatesFiltered
	}
	if len(r.entries) == 0 {
		return semanticConfirmedEmpty
	}
	return semanticHasResults
}

const mainFactTimeout = memoryapp.MainReadTimeout

// mainFactFinish is kept back for fusion and the final checks, even if a reader
// ignores cancellation. They took up to 86 ms on a loaded machine.
const mainFactFinish = 150 * time.Millisecond

// Match whole conversational turns only. A short name or a ticket number
// remains useful even when it has no surrounding words.
// i18n-ignore: matches conversational filler in the original user query.
var factFiller = lazyre.New(`^(?:(嗯+|哦+|啊+|在吗|嗨|哈+|好的呢|可以|没问题|明白了?|知道了|对[的啊]?|进展呢?|有进展吗|有结果吗|说说|接着说|再说说|还有吗|好[的啊吧呀]?|行|是的|收到|哈喽|早安|(?:早上|上午|下午|晚上)好|晚安|辛苦你?了?|谢谢你?|拜拜|回见|周末愉快|(?:晚点|回头|下次)再聊|(?:good)?(?:morning|afternoon|evening|night)|(?:thanks|thankyou)(?:alot|somuch)?|gotit|soundsgood|你好|继续[吧呢]?|然后呢?|[这那](个|事)?呢|[咋怎]么?样了?|如何了?|还有呢?|巡检(播报|通知|报告|结果)?|ok(ay)?|hi|hello|thanks|continue|goon|whatnext|howisitgoing)[呀啊啦哦呢吧]*)+$`)

// i18n-ignore: matches credential requests in the original user query.
var credentialTopic = lazyre.New(`密[码鑰钥碼匙]|秘[钥鑰匙]|授权码|认证头|鉴权(key|串|头|bearer)|authorizationbearer|bearerheader|appsecret|webhooksecret|sessionid|dbpwd|令牌|凭[证据]|口令|私钥|助记词|验证码|pass(word|code|phrase)|(api|private|secret|access|master|encryption|signing|ssh|certificate)key|(api|signing|auth)secret|(access|refresh|bearer|api|auth|login|登录|鉴权)token|clientsecret|recoverycode|one(timepassword|timecode)|seedphrase`)

// Punctuation is folded to spaces before matching. Keep boundaries around
// the complete label, including when every letter was separated.
var credentialWord = lazyre.New(credentialWordPattern())

func credentialWordPattern() string {
	labels := []string{"token", "tokens", "ak", "sk", "aksk", "passwd", "pwd", "jwt", "2fa", "totp", "cookie", "cookies", "bearer", "secret"}
	for i, label := range labels {
		labels[i] = strings.Join(strings.Split(label, ""), `\s*`)
	}
	return `(?i)\b(?:` + strings.Join(labels, "|") + `)\b`
}

// i18n-ignore: usage metrics are not authentication tokens.
var tokenMetric = lazyre.New(`(?i)\btokens?\s*(用量|消耗|统计|usage\b)`)

var credentialSyntax = lazyre.New(`(?i)\b[a-z][a-z0-9+.\-]*://[^/\s:@]+:[^/\s@]+@|\b(?:x[-_]?(?:auth|api|session)[-_]?key|authorization\s*:\s*basic)\b|\b(?:auth|basic)["']?\s*[:=]|\bcurl\b[^\r\n]*?\s(?:--(?:user|cookie)\b|-(?-i:[ub]))`)

func credentialText(text string) bool {
	text = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		if r >= '！' && r <= '～' { // i18n-ignore: full-width ASCII
			return r - ('！' - '!') // i18n-ignore
		}
		return r
	}, text)
	if credentialSyntax.MatchString(text) {
		return true
	}
	// Keep word boundaries for short labels. Compact matching handles compound
	// names, including qualified credentials disguised as usage metrics.
	if credentialTopic.MatchString(compactQuery(text)) {
		return true
	}
	words := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return ' '
	}, text)
	return credentialWord.MatchString(tokenMetric.ReplaceAllString(words, " "))
}

func compactQuery(query string) string {
	compact := strings.Map(func(r rune) rune {
		if r >= '！' && r <= '～' {
			r -= '！' - '!'
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, query)
	return compact
}

func skipFactTurn(query string) bool {
	compact := compactQuery(query)
	return compact == "" || factFiller.MatchString(compact)
}

func memoryQueryAllowed(query string) bool {
	return !strings.Contains(query, "<") && safeMemoryText(query)
}

func safeMemoryText(query string) bool {
	return strings.TrimSpace(query) != "" && utf8.ValidString(query) && !strings.ContainsRune(query, 0) && !credentialText(query) && !privateFactText(query)
}

func privateFactText(text string) bool {
	return kb.PrivateProfileLine(text) || outboundtext.PrivacySignal(text)
}

// MainFacts is only for an authenticated owner turn in the main conversation.
// Keep this read separate from shared scene reads and the standing cache.
func (c *Component) MainFacts(ctx context.Context, query string, screen func(context.Context, string) bool, recent ...func(context.Context) []string) []memoryapp.Entry {
	ctx, finish := BeginAutoInject(ctx)
	entries := c.mainFacts(ctx, query, screen, localMainFacts, recent...)
	if len(entries) > 0 {
		// A caller that drops these later records its own reason.
		injectTraceFrom(ctx).clearReason()
	}
	finish(c.logf, len(entries))
	return entries
}

func (c *Component) mainFacts(ctx context.Context, query string, screen func(context.Context, string) bool, search func(context.Context, *kb.Engine, string) []memoryapp.Entry, recent ...func(context.Context) []string) []memoryapp.Entry {
	ctx = withInjectTrace(ctx)
	reader, ok := c.memorySource.(memorySearchReader)
	query = strings.TrimSpace(query)
	personal, _ := ctx.Value(memoryPersonalKey{}).(bool)
	if !ok || !reader.PrimaryMemoryConfigured() {
		if !NarrowLocalKBEnabled() || !personal {
			noteInjectReason(ctx, injectCallerDenied)
			return nil
		}
		reader = nil
	}
	if ctx.Err() != nil {
		noteInjectReason(ctx, injectTimeout)
		return nil
	}
	if c.host.OutwardReader(ctx) {
		noteInjectReason(ctx, injectCallerDenied)
		return nil
	}
	caller := kbrel.CallerFromContext(ctx)
	if !memoryPersonal(ctx) || requestrole.Outward(ctx) || meetingtools.IsRoomScope(ctx) || caller != nil && (!caller.Known || caller.Guest || caller.Space != "") {
		noteInjectReason(ctx, injectCallerDenied)
		return nil
	}
	// Credential/privacy screening and the internal-envelope rejection run
	// on the ORIGINAL text before quote stripping: quoted replies can carry
	// secrets or envelopes. Markup is escaped after stripping.
	if !safeMemoryText(query) || strings.Contains(strings.ToLower(query), "<context>") || kb.AutomatedStatus(query) {
		noteInjectReason(ctx, injectQueryFiltered)
		return nil
	}
	// Retrieval uses only the user's own words; quoted replies are context,
	// not the question. An all-quote message falls back to the original.
	query = stripQuotedReply(query)
	if skipFactTurn(query) {
		noteInjectReason(ctx, injectQueryFiltered)
		return nil
	}
	if strings.Contains(query, "<") {
		query = html.EscapeString(query)
		if len(query) > 2048 {
			noteInjectReason(ctx, injectQueryFiltered)
			return nil
		}
	}
	asked := query
	trace := injectTraceFrom(ctx)
	trace.queries(len(asked), len(query))
	ctx, cancel := context.WithTimeout(ctx, mainFactTimeout)
	defer cancel()
	lookup := query
	if needsRecentSubject(asked) {
		subject, status := readRecentSubject(ctx, asked, recent)
		if ctx.Err() != nil {
			noteInjectReason(ctx, injectTimeout)
			return nil
		}
		trace.update(func() { trace.recent = status })
		// An unresolved reference still searches with its own words.
		if subject != "" {
			lookup = subject + " " + query
		}
	}
	local, ok := reader.(interface{ LocalPrimaryMemory() bool })
	if screen != nil && (!ok || !local.LocalPrimaryMemory()) && (!screen(ctx, asked) || ctx.Err() != nil) {
		noteInjectReason(ctx, injectScreenDenied)
		return nil
	}
	e, err := c.host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil || ctx.Err() != nil {
		noteInjectReason(ctx, injectKnowledgeDown)
		return nil
	}
	// Conversation context stays on the hub. Never forward earlier turns.
	version := e.Store.MutationVersion()
	project, _ := ctx.Value(memoryProjectKey{}).(string)
	if project != "" && (!workerProject(e, project) || e.ArchiveHidden(kb.KindProject, project)) {
		noteInjectReason(ctx, injectProjectHidden)
		return nil
	}
	deadline, _ := ctx.Deadline()
	deadline = deadline.Add(-mainFactFinish)
	semanticCtx, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	// The provider branch keeps its own reason. After a timeout it may still be
	// running and must not write to a finished round.
	provider := &injectTrace{start: time.Now()}
	semanticCtx = context.WithValue(semanticCtx, injectTraceKey{}, provider)
	archiveCtx, stopArchive := context.WithTimeout(semanticCtx, 525*time.Millisecond)
	defer stopArchive()
	var archive <-chan []memoryapp.Entry
	if personal {
		archive = readMainBranch(archiveCtx, func() []memoryapp.Entry { return search(archiveCtx, e, lookup) })
	}
	semantic := readMainBranch(semanticCtx, func() semanticFacts { return semanticMainFacts(semanticCtx, e, reader, query, personal) })
	var rows []memoryapp.Entry
	var result semanticFacts
	trace.branchesStarted()
	for archive != nil || semantic != nil {
		select {
		case rows = <-archive:
			archive = nil
			trace.localDone(len(rows))
		case result = <-semantic:
			semantic = nil
			reason := provider.reasonOr("")
			if !result.completed && semanticCtx.Err() != nil {
				reason = injectTimeout
			}
			state := result.state()
			if !result.completed && reason != "" {
				state = reason
			}
			trace.semanticDone(state, len(result.entries))
			noteInjectReason(ctx, reason)
		case <-ctx.Done():
			noteInjectReason(ctx, injectTimeout)
			return nil
		}
	}
	out := result.entries
	if personal {
		rows = memoryapp.LocalFacts(lookup, rows, result.completed)
		out = memoryapp.OrderMainFacts(out, rows[:min(len(rows), memoryapp.FactCount)])
	}
	if ctx.Err() != nil {
		noteInjectReason(ctx, injectTimeout)
		return nil
	}
	if version != e.Store.MutationVersion() {
		// The knowledge base was written during the read; the whole round is
		// discarded so stale facts never reach the prompt.
		noteInjectReason(ctx, injectKBChanged)
		return nil
	}
	if len(out) == 0 && len(rows) == 0 {
		noteInjectReason(ctx, injectEmpty)
	}
	return out
}

// Publish either a completed batch or a timeout, exactly once. A completed
// batch stays available even after its own deadline while the other read runs.
func readMainBranch[T any](ctx context.Context, read func() T) <-chan T {
	var zero T
	results := make(chan T, 1)
	timeout := context.AfterFunc(ctx, func() { results <- zero })
	go func() {
		if ctx.Err() != nil {
			return
		}
		rows := read()
		if timeout() {
			if ctx.Err() != nil {
				rows = zero
			}
			results <- rows
		}
	}()
	return results
}

func semanticMainFacts(ctx context.Context, e *kb.Engine, reader memorySearchReader, query string, personal bool) semanticFacts {
	if reader == nil {
		return semanticFacts{}
	}
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}}
	if project, leader := ctx.Value(memoryProjectKey{}).(string); leader {
		params.CallerScene = wire.MemoryCallerSceneOwnerLeader
		if project != "" {
			params.Projects = []string{project}
		}
	}
	merged, ok := recallPrimaryFacts(ctx, reader, params, personal, extwire.MemoryTimeoutScopeMain)
	if !ok {
		// recallPrimaryFacts already records the closed reason via classifyPrimaryReads.
		return semanticFacts{}
	}
	checks := projectChecks{}
	var chats map[kbwire.SourceID]string
	var out []memoryapp.Entry
	// Any provider-accepted entry means the source was not empty even if
	// Core sensitivity, source or visibility rules remove every candidate.
	sourceHadEntries := len(merged.Entries()) > 0
	for _, entry := range merged.Entries() {
		if ctx.Err() != nil {
			noteInjectReason(ctx, injectTimeout)
			return semanticFacts{}
		}
		if !entry.AutoFact() {
			continue
		}
		text := entry.Assistant("").Text
		if credentialText(text) || privateFactText(text) || kb.AutomatedStatus(text) {
			continue
		}
		shared := true
		if entry.AllSources(func(src string) bool {
			if kb.SearchPathMatches(src, "", true) {
				if _, _, exists := e.EntitySensitivityFromRel(src); !exists {
					return false
				}
			}
			if !searchSourceMatches(src, "", "", true) || !visibleRecallEntry(ctx, e, src, text, &chats) {
				return false
			}
			// visibleRecallEntry checks the live document grant and revision
			// for shared coordinates. Mixed evidence is never wholly shared.
			kind, _, retained := retainedSourceEntity(src)
			shared = shared && retained && kind == kb.KindDoc && strings.HasPrefix(src, "shared:")
			stamp, valid := checks.verify(e, src, text)
			entry = entry.AtObservation(stamp)
			return valid
		}) {
			if shared {
				entry = entry.WithVerifiedWorkerShare()
			}
			out = append(out, entry)
		}
	}
	if ctx.Err() != nil {
		noteInjectReason(ctx, injectTimeout)
		return semanticFacts{}
	}
	filtered := len(out) == 0 && sourceHadEntries
	if len(out) == 0 {
		// Diagnostic only: the provider may have returned candidates that
		// Core safety or visibility rules removed.
		noteInjectReason(ctx, injectCandidatesFiltered)
	}
	return semanticFacts{completed: true, filtered: filtered, entries: out}
}

// Match demonstrative follow-ups, never infer a topic from another session.
// i18n-ignore: recognizes references in the original user query.
const previousTurn = `(?:上文|上轮|上一轮|前文|前面|刚才|刚刚|上面|之前)\s*`
const referenceAction = `(?:[提讲说问发给聊](?:到|过)?)\s*`                      // i18n-ignore: reference verbs
const referenceObject = `(?:东西|信息|记录|内容|值|串|字段|参数|[那这](?:条|个|串|段|组|份))` // i18n-ignore: referenced objects

var previousReference = lazyre.New(`前一条|上一条|` + previousTurn + `(?:` + referenceAction + `的|(?:` + referenceAction + `)?的?\s*` + referenceObject + `)`) // i18n-ignore: reference grammar

// i18n-ignore: demonstratives in the original query.
var factReference = lazyre.New(`(?i)(?:[那这](?:个|件|块|条|串|组|段|两|些|套|边|次|事|份)|^(?:what|how|where|when|why|did|does|do|is|was|were|can|could|should)\b.*\b(?:that one|this one|it|those)\b)`)

// Named identifiers may precede or follow a demonstrative. A time phrase
// is never evidence of an object, regardless of its length.
// i18n-ignore: technical noun phrases in the original input.
var explicitFactTopic = lazyre.New(`(?i)[a-z][a-z0-9_.-]*[\x60 ]*[这那]个\s*(?:参数|字段|变量|选项|配置|命令)|[那这]个\s*(?:[a-z][a-z0-9_.-]*\s*(?:文件|命令|模块|项目|接口|服务|脚本|工具)|[a-z][a-z0-9_]*(?:[.-][a-z0-9_]+)+|(?:草稿|远端|本地|发布)分支|(?:配置|日志|源)文件|draft\s+pr\b)|^[那这](?:个|套|件|块|条|份)\s*(?:[[:alpha:]][[:alnum:]_-]{2,}|[\p{Han}]{2,}\s+[[:alpha:]][[:alnum:]_-]{2,})`)

// i18n-ignore: separate a Chinese object from temporal and interrogative clauses.
var objectPhrase = lazyre.New(`^[那这](?:个|套|件|块|条|份)\s*([\p{Han}]+?)(?:上次|之前|以前|最近|当时|刚才|怎么|如何|为什么|能否|是否)`)

func selfContainedTopic(query string) bool {
	if explicitFactTopic.MatchString(query) {
		return true
	}
	if parts := objectPhrase.FindStringSubmatch(query); len(parts) == 2 {
		return utf8.RuneCountInString(parts[1]) >= 4 && memoryapp.HasFactSubject(parts[1])
	}
	// An earlier named subject in this same utterance can resolve a later
	// demonstrative without reading, or disclosing, any conversation history.
	if loc := factReference.FindStringIndex(query); loc != nil && loc[0] > 0 {
		return namedSubject.MatchString(query[:loc[0]])
	}
	return false
}

// A request to repeat or paraphrase an implicit object needs the same local
// safety check as a demonstrative, even without a leading pronoun.
// i18n-ignore: dependent clauses in user input.
var dependentRequest = lazyre.New(`^(?:那(?:它|这|.{1,32}算在里面|还|就|到底|是|能|可|要|得|又|算|该|需)|这(?:是|就|能|算)|(?:能否|能不能|可以|请|帮我|麻烦|你|再|把|给我|能|否|不|一下|刚刚|刚才|上面|之前|前面|上一条|前一条|提到|说的|字段|值|串|的|内容|原文|说法|换种|换个说法|换一种说法|用别的话|[，、 ])*(?:转述|复述|重述|重复|告诉我|发一遍|说一遍|发给我|再发|再说))`)

func needsRecentSubject(query string) bool {
	// A named destination does not resolve a reference to an earlier value.
	if previousReference.MatchString(query) {
		return true
	}
	if selfContainedTopic(query) || topicSwitch.MatchString(query) && namedSubject.MatchString(query) {
		return false
	}
	if factReference.MatchString(query) || dependentRequest.MatchString(query) {
		return true
	}
	return followupIntent.MatchString(query) && !namedSubject.MatchString(query) && !topicSwitch.MatchString(query)
}

const historySafetyTurns = 6

// RecentMainTurns binds the history read to this authenticated foreground turn.
func RecentMainTurns(read func(context.Context, string, string, int) ([]string, string), machine, session string) func(context.Context) []string {
	return func(ctx context.Context) []string {
		if machine == "" || session == "" {
			return nil
		}
		// Allow for a current turn already present in the device history.
		asks, _ := read(ctx, machine, session, historySafetyTurns+1)
		return asks
	}
}

// i18n-ignore: dependent clauses and names in the user's input.
var followupIntent = lazyre.New(`^(?:.{1,14}(?:的时候|之后|以前|以后|了.{1,6}还|的能|的会|的要|的可不可以)|(?:之前|刚才|上次).{1,10}(?:如何|在哪|怎么|怎么办))`)

// i18n-ignore: dependent-detail phrases in the user's input.
var dependentDetail = lazyre.New(`^(?:.{0,12}(?:只有|仅有|只看到|手里有|已经有|已有)|重点|其中|需要|目前要|只要|接着|接下来|要区分|再确认|尤其|补充)`)

// i18n-ignore: topic-switch phrases in the user's input.
var topicSwitch = lazyre.New(`^(?:换个|换到|切换到|另外|另一个|转到|再看|改看|再说|接着看)`)
var namedSubject = lazyre.New(`\b(?:[A-Z][A-Za-z0-9_-]{2,}|[a-z][a-z0-9]*(?:_[a-z0-9]+)+)\b`)

// i18n-ignore: introductory phrases do not identify an entity.
var topicLead = lazyre.New(`^(?:我们|现在|刚才|目前|刚|先|这件事|重点|正在|在|要|需要|讨论|核查|核对|复核|对照|排查|看|做|是|整理|区分)+`)

// History can refine the local lookup only. A failed history read must not
// consume the remaining budget for searching the current message.
func readRecentSubject(ctx context.Context, asked string, recent []func(context.Context) []string) (string, string) {
	if len(recent) != 1 || recent[0] == nil {
		return "", "unavailable"
	}
	historyCtx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	turns := recent[0](historyCtx)
	switch {
	case historyCtx.Err() != nil:
		return "", "timeout"
	case len(turns) == 0:
		return "", "unavailable"
	case !safeRecentTurns(turns, asked):
		return "", "filtered"
	}
	if subject := recentFactSubject(turns, asked); subject != "" {
		return subject, "resolved"
	}
	return "", "unresolved"
}

// Reject the entire history window if any turn contains private material.
func safeRecentTurns(asks []string, query string) bool {
	for _, ask := range asks[max(0, len(asks)-historySafetyTurns-1):] {
		if ask = strings.TrimSpace(ask); ask != "" && ask != query && !safeMemoryText(ask) {
			return false
		}
	}
	return true
}

func recentFactSubject(asks []string, query string) string {
	if len(asks) > 0 && strings.TrimSpace(asks[len(asks)-1]) == query {
		asks = asks[:len(asks)-1]
	}
	// Check the full safety window before resolving even a nearby subject.
	for _, ask := range asks[max(0, len(asks)-historySafetyTurns):] {
		if len(ask) > 360 || !memoryQueryAllowed(ask) {
			return ""
		}
	}
	var latest string
	var dependent bool
	// Extend the ordinary two-turn lookup only through explicit refinements.
	start := max(0, len(asks)-2)
	var refinement string
	for i := len(asks) - 1; i >= start; i-- {
		ask := strings.TrimSpace(asks[i])
		if kb.AutomatedStatus(ask) {
			return ""
		}
		if skipFactTurn(ask) {
			continue
		}
		if topicSwitch.MatchString(ask) {
			return ""
		}
		detail := dependentDetail.MatchString(ask)
		ask = strings.TrimSpace(topicLead.ReplaceAllString(ask, ""))
		// A dependent observation can corroborate a short subject whose
		// surrounding generic nouns would otherwise be stripped.
		if previousReference.MatchString(ask) || factReference.MatchString(ask) {
			return ""
		}
		// A refinement between two substantive turns need not name an object.
		if !(detail && latest != "") && !memoryapp.HasFactSubject(ask) && !(dependent && memoryapp.HasFactAnchor(ask)) {
			return ""
		}
		if latest == "" {
			latest = ask
			dependent = detail
			continue
		}
		first, last := namedSubject.FindString(ask), namedSubject.FindString(latest)
		if first != "" && last != "" && !strings.EqualFold(first, last) {
			return ""
		}
		if refinement != "" && first != "" && !strings.EqualFold(refinement, first) {
			return ""
		}
		if detail {
			if first != "" {
				refinement = first
			}
			if start > 0 && len(asks)-start < historySafetyTurns {
				start--
			}
			dependent = true
			continue
		}
		if last != "" && !dependent {
			return latest
		}
		if !dependent {
			// A scope refinement can omit the name in the previous turn.
			// Carry only that identifier, never the earlier request.
			if first != "" && last == "" {
				return first + " " + latest
			}
			return ""
		}
		if first != "" {
			// Retain the named object's adjacent description, not an entire earlier request.
			_, tail, _ := strings.Cut(ask, first)
			if end := strings.IndexFunc(tail, unicode.IsPunct); end >= 0 {
				tail = tail[:end]
			}
			if len(tail) > 60 {
				tail = ""
			}
			ask = first + " " + strings.TrimSpace(tail)
		}
		return ask + " " + latest
	}
	if dependent && !namedSubject.MatchString(latest) {
		return ""
	}
	return latest
}

func localMainFacts(ctx context.Context, e *kb.Engine, query string) []memoryapp.Entry {
	return collectMainFacts(ctx, e, query, e.SearchTieredHits)
}

func collectMainFacts(ctx context.Context, e *kb.Engine, query string, search func(context.Context, string, int, func(string) bool) []kb.Hit) []memoryapp.Entry {
	if !memoryapp.HasFactSubject(query) {
		return nil
	}
	skip := func(path string) bool {
		parts := strings.Split(path, "/")
		return len(parts) != 3 || !(parts[0] == kb.KindProject && (parts[2] == "summary.md" || parts[2] == "log.md") || parts[0] == kb.KindChat && parts[2] == "summary.md")
	}
	const candidates = 36
	// Finish authorized work before the outer archive timer closes delivery.
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-20*time.Millisecond))
		defer cancel()
	}
	decisions := localDecisions(ctx, e, query)
	rules := mainWorkingFacts(ctx, query)
	out := append(rules, decisions...)
	hits := <-readMainBranch(ctx, func() []kb.Hit {
		return search(ctx, query, candidates-len(out), skip)
	})
	for _, hit := range hits {
		if ctx.Err() != nil {
			break
		}
		if skip(hit.Path) {
			continue
		}
		kind, rest, _ := strings.Cut(hit.Path, "/")
		id, _, _ := strings.Cut(rest, "/")
		if e.ArchiveHidden(kind, id) {
			continue
		}
		if kind == kb.KindProject {
			if !searchEntityVisible(e, kind, id) {
				continue
			}
		} else if !searchChatSourceNotSensitive(e, id, "") {
			continue
		}
		text := strings.TrimSpace(hit.Line)
		if text == "" || len(text) > memoryapp.HandoffFactMax || !memoryQueryAllowed(text) || kb.AutomatedStatus(text) {
			continue
		}
		key := fmt.Sprintf("archive-%x", sha256.Sum256([]byte(hit.Path+"\x00"+text)))
		entry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: key, Text: text, SourceRef: hit.Path, Layer: "fact", Status: "active"})
		if ok {
			out = append(out, entry.AtSource("archive", true, true))
		}
	}
	return out
}

// A title supplies scope only for a whole-project decision request.
// i18n-ignore: standalone decision intent after an exact project name.
var decisionOverview = lazyre.New(`(?i)^(?:(?:的|目前|最近|最新|当前|最终|现在|主要|关键)*(?:决定|决策|结论|怎么定的?|如何定的?|定了什么)|(?:(?:latest|recent|current|key) )?(?:decisions|conclusions))[?？。!！]*$`)

// Dispatch resolves retirements and superseded rows before selection.
func localDecisions(ctx context.Context, e *kb.Engine, query string) []memoryapp.Entry {
	projects, err := e.Store.ProjectsContext(ctx)
	if err != nil {
		return nil
	}
	lower := strings.ToLower(query)
	anchor := namedSubject.FindString(query)
	var rows []memoryapp.Entry
	const scanLimit = 32
	if len(projects) > scanLimit {
		// Keep scoped projects inside the fallback scan without reordering their peers.
		bound, _ := ctx.Value(memoryProjectKey{}).(string)
		var scoped, named, rest []*kb.Project
		for _, p := range projects {
			switch {
			case bound != "" && p.Slug == bound:
				scoped = append(scoped, p)
			case p.Name != "" && strings.Contains(lower, strings.ToLower(p.Name)):
				named = append(named, p)
			default:
				rest = append(rest, p)
			}
		}
		projects = append(append(scoped, named...), rest...)[:scanLimit]
	}
	for _, p := range projects {
		if ctx.Err() != nil {
			break
		}
		if p.Mode == "reference-only" || !searchEntityVisible(e, kb.KindProject, p.Slug) || e.ArchiveHidden(kb.KindProject, p.Slug) {
			continue
		}
		suffix, prefix := strings.CutPrefix(lower, strings.ToLower(p.Name))
		overview := prefix && memoryapp.HasFactSubject(p.Name) && decisionOverview.MatchString(strings.TrimSpace(suffix))
		records, _ := e.ProjectMemoryForDispatch(p.Slug, 0, 32, 0)
		for _, r := range records.Decisions {
			if r.Verification != kb.ProjectMemoryAccepted || r.ID == "" || strings.TrimSpace(r.Decision) == "" {
				continue
			}
			text := strings.TrimSpace(r.Question + " " + r.Decision + " " + r.Reason)
			if overview {
				text = p.Name + " — " + text
			}
			if anchor != "" && !strings.Contains(strings.ToLower(text), strings.ToLower(anchor)) {
				continue
			}
			if len(text) > memoryapp.HandoffFactMax || !memoryapp.DecisionRelevant(text, query) {
				continue
			}
			if ctx.Err() != nil {
				break
			}
			if !memoryQueryAllowed(text) || kb.AutomatedStatus(text) {
				continue
			}
			path := kb.KindProject + "/" + p.Slug + "/memory.jsonl"
			key := fmt.Sprintf("decision-%x", sha256.Sum256([]byte(path+"\x00"+r.ID)))
			row, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: key, Text: text, UpdatedAt: r.RecordedAt, SourceRef: path, Layer: "fact", Status: "active"})
			if ok {
				rows = append(rows, row.AtSource("archive", true, true))
			}
		}
	}
	return rows[:min(len(rows), memoryapp.FactCandidates)]
}

type mainRulesKey struct{}

// WithMainWorkingRules binds a lazy owner-only working rule reader.
func WithMainWorkingRules(ctx context.Context, read func(context.Context) string) context.Context {
	return context.WithValue(ctx, mainRulesKey{}, read)
}

func mainWorkingFacts(ctx context.Context, query string) []memoryapp.Entry {
	read, _ := ctx.Value(mainRulesKey{}).(func(context.Context) string)
	if read == nil || ctx.Err() != nil {
		return nil
	}
	var rules []memoryapp.Entry
	for _, line := range strings.Split(read(ctx), "\n") {
		text := strings.TrimSpace(line)
		if ctx.Err() != nil {
			break
		}
		if len(text) > memoryapp.HandoffFactMax || !memoryQueryAllowed(text) || kb.AutomatedStatus(text) {
			continue
		}
		row, ok, _ := memoryapp.FromWire(wire.MemoryEntry{ID: fmt.Sprintf("rule-%x", sha256.Sum256([]byte(text))), Text: text, SourceRef: "owner:working-rules", Layer: "fact", Status: "active"})
		if ok && memoryapp.EntryRelevant(row.Assistant(""), query) {
			rules = append(rules, row.AtSource("archive", true, true))
		}
	}
	return rules[:min(2, len(rules))]
}
