package assistant

import (
	"context"
	"html"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Assistant conversations are titled "MMDD | kind | topic" (docs/assistant/assistant.md "Chat titles", the user's ask on 2026-11-01):
// MMDD is the day the conversation started in the user's time zone, kind one of titleKinds, topic at most 14
// characters. A conversation the hub starts is noted (titleNew); when its first turn ends (titleAfterTurn) the
// small-task model reads that exchange and names it, off the conversation's path: nothing waits for it and the
// assistant isn't asked to do anything. A scheduled task's conversation is "MMDD | scheduled | task name" from the start,
// with no model call; it stays the same however many runs go into it.
//
// The titles live in the assistant's store (settings assistant.titles) and go to the hub in the snapshot, which puts
// them on the session lists the apps get, so Claude and Codex conversations are named the same way and nothing is
// written into transcripts. A generic title or a thin first request leaves one refinement available through the
// third turn. A rename in the app (POST …/rename with a title) is recorded as the user's and always wins. The main
// conversation has no title of its own (the hub shows it as "Persona", #1313). A naming that ended without an answer
// leaves "explore | the first message" standing in, and a later turn names it again (#1532). An extension's rename is
// a hint, not a name (#3758): the model reads it with the first exchange, and a conversation the hub started is named
// all the same.

var titleKinds = []string{"功能", "设计", "修复", "优化", "发布", "探索", "文档", "研究", "评审", "定时"}

const (
	maxTitleTopic = 14 // characters, in Chinese; titleTopicMax for the user's language
	maxTitleHint  = 80 // characters of an extension's title (titleHinted) the model reads
	titlesKey     = "assistant.titles"
	titleTask     = "定时"
	// titleReview is a weekly review meeting's conversation (#19127): "review | the meeting's name".
	titleReview = "评审" // i18n-ignore: one of titleKinds, the words a title's kind is written in
	// titleInbox is the inbox's AI twin's kind (#3264): the hub's own, not one the model picks (titleKinds).
	titleInbox    = "收件箱"
	titleFallback = "探索"
)

// What one naming may spend: each model call and the whole naming (reading the first exchange too); tests shorten
// them. The title model is often a thinking one behind a gateway: a title-sized call measured p50 6 s and p90 21.6 s
// there (#1532). Nothing waits for a title.
var (
	titleCallTimeout = 45 * time.Second
	titleBudget      = 2 * time.Minute
)

// titleMaxTokens is a title reply's room: a thinking model's thinking comes out of it (188-192 tokens of a 200 room
// left half a topic, #1532).
const titleMaxTokens = 1024

// maxTitleTries is how many namings a conversation gets when none of them ends with an answer (a gateway that is down,
// calls that keep timing out): the stand-in title stays after that.
const maxTitleTries = 3

// The first three exchanges are enough to clarify the opening topic.
const maxTitleRefinementTurn = 3

// Who named a conversation.
const (
	titlePending = conversationhistory.TitlePending // started by the hub, named when its first turn ends
	titleAuto    = conversationhistory.TitleAuto
	titleByTask  = conversationhistory.TitleByTask
	titleByInbox = conversationhistory.TitleByInbox // the inbox's AI twin: "inbox | the item's title"
	titleByUser  = "user"
	// The assistant renamed it (conversation_rename): not replaced by the automatic title, the user's rename wins.
	titleByAssistant = conversationhistory.TitleByAssistant
	// An extension named a conversation the hub never noted (titleHinted): shown until someone renames it.
	titleByExtension = "extension"
)

type convTitle struct {
	MachineID string    `json:"machine_id"`
	Title     string    `json:"title,omitempty"`
	By        string    `json:"by"`
	Started   time.Time `json:"started"`
	// Tries counts the automatic namings that ended for want of an answer: Title is the stand-in, named again after a
	// later turn until maxTitleTries.
	Tries int `json:"tries,omitempty"`
	// Hint is the title the extension that opened it gave (its rename, titleHinted): what the naming reads besides
	// the first exchange.
	Hint string `json:"hint,omitempty"`
	// Refine records the unused early refinement. Older title records have no such opportunity.
	Refine bool `json:"refine,omitempty"`
}

// awaitsName: the hub names the conversation after its next turn: never named yet, or only given the stand-in.
func (t *convTitle) awaitsName() bool {
	return t.By == titlePending || t.By == titleAuto && t.Tries > 0 && t.Tries < maxTitleTries
}

func (t *convTitle) awaitsRefinement() bool {
	return t != nil && t.By == titleAuto && t.Refine
}

type titleNaming struct {
	endedAgain bool // a turn ended while this naming was reading the history or waiting for the model
}

type titleBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*convTitle // by session id
	naming map[string]*titleNaming
}

// isMain: id is the main conversation (the assistant's machine is not checked: session ids are unique).
func (s *Service) isMain(ctx context.Context, id string) bool {
	return id != "" && s.settings(ctx).Main == id
}

// titlesLocked reads the book once; b.mu is held. A failed read leaves it unloaded (nothing is saved over it).
func (s *Service) titlesLocked(ctx context.Context) bool {
	b := &s.titles
	if b.loaded {
		return true
	}
	m := map[string]*convTitle{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, titlesKey, &m); err != nil {
			s.logf("load assistant titles: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]*convTitle{}
	}
	b.m, b.loaded = m, true
	return true
}

func (s *Service) saveTitlesLocked() bool {
	st := s.store()
	if st == nil {
		return true
	}
	// A conversation that never finished its first turn in a day won't: forget it.
	for id, t := range s.titles.m {
		if t.By == titlePending && time.Since(t.Started) > 24*time.Hour {
			delete(s.titles.m, id)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(ctx, titlesKey, s.titles.m); err != nil {
		s.logf("save assistant titles: %v", err)
		return false
	}
	return true
}

// titleNew notes a conversation the hub just started, to name it after its first turn.
func (s *Service) titleNew(machine, id string, started time.Time) {
	s.noteTitle(machine, id, started, "", "")
}

// titleFixed names a conversation the hub just started for something that has a name already: "MMDD | kind |
// topic" now, with no model call (a scheduled task's "scheduled | task name", the inbox's "inbox | the item's title").
func (s *Service) titleFixed(machine, id string, started time.Time, kind, topic string) {
	s.noteTitle(machine, id, started, kind, topic)
}

func (s *Service) noteTitle(machine, id string, started time.Time, kind, topic string) {
	if id == "" {
		return
	}
	ctx := context.Background()
	t := &convTitle{MachineID: machine, By: titlePending, Started: started.UTC()}
	if kind != "" {
		if topic = titleTopic(topic); topic == "" {
			topic = "新对话"
		}
		t.Title, t.By = titleDay(started, s.location(ctx))+" | "+kind+" | "+topic, titleByTask
		if kind == titleInbox {
			t.By = titleByInbox
		}
	}
	b := &s.titles
	b.mu.Lock()
	if !s.titlesLocked(ctx) {
		b.mu.Unlock()
		return
	}
	if _, ok := b.m[id]; !ok {
		b.m[id] = t
		s.saveTitlesLocked()
	}
	b.mu.Unlock()
	if kind != "" {
		s.publish(ctx)
	}
}

// titleOf is who named a conversation ("" when the hub never noted it) and when it started.
func (s *Service) titleOf(id string) (by string, started time.Time) {
	b := &s.titles
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.titlesLocked(context.Background()) {
		return "", time.Time{}
	}
	if t := b.m[id]; t != nil {
		return t.By, t.Started
	}
	return "", time.Time{}
}

// titleSet records a title someone gave (by: user or assistant); a pending automatic one is not made any more.
func (s *Service) titleSet(machine, id, title, by string) {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return
	}
	b := &s.titles
	b.mu.Lock()
	if !s.titlesLocked(context.Background()) {
		b.mu.Unlock()
		return
	}
	t := b.m[id]
	if t == nil {
		t = &convTitle{MachineID: machine}
		b.m[id] = t
	}
	t.Title, t.By = title, by
	t.Tries, t.Refine = 0, false
	s.saveTitlesLocked()
	b.mu.Unlock()
	s.publish(context.Background())
}

// titleHinted records the title an extension gave conversation id (its rename, #3758) as a hint. A conversation the
// hub started is still named after its first turn, with the hint to go by, and one already named keeps its name (the
// node shows the hint until then: it renamed the session). One the hub never noted shows the hint, by: extension,
// until the user, the assistant or the extension again renames it.
func (s *Service) titleHinted(machine, id, hint string) {
	hint = strings.Join(strings.Fields(hint), " ")
	if hint == "" {
		return
	}
	b := &s.titles
	b.mu.Lock()
	if !s.titlesLocked(context.Background()) {
		b.mu.Unlock()
		return
	}
	t := b.m[id]
	switch {
	case t == nil:
		b.m[id] = &convTitle{MachineID: machine, Title: hint, By: titleByExtension, Hint: hint}
	case t.By == titleByExtension:
		t.Title, t.Hint = hint, hint
	case t.Hint == hint:
		b.mu.Unlock()
		return
	default:
		t.Hint = hint
	}
	s.saveTitlesLocked()
	b.mu.Unlock()
	s.publish(context.Background())
}

// renameConversation names an assistant conversation for the assistant's conversation_rename: like the app's "Rename",
// Claude's transcript gets the title too (its own lists show it); a Codex conversation's title is only the
// assistant's (the node would write Claude's custom-title line into the Codex rollout).
func (s *Service) renameConversation(ctx context.Context, c proto.Session, title, by string) error {
	if c.Agent != "codex" {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := s.call(cctx, c.MachineID, DeviceSessionRename, map[string]any{"session_id": c.SessionID, "title": title}, nil); err != nil {
			return err
		}
	}
	s.titleSet(c.MachineID, c.SessionID, title, by)
	return nil
}

type shownTitle struct{ title, machine string }

// titleMachine returns the computer recorded with conversation id's title record, or "" if unknown.
func (s *Service) titleMachine(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	b := &s.titles
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.titlesLocked(ctx) {
		return ""
	}
	if t := b.m[id]; t != nil {
		return t.MachineID
	}
	return ""
}

// conversationTitles are the titles to show, by session id; false while they could not be read.
func (s *Service) conversationTitles() (map[string]shownTitle, bool) {
	b := &s.titles
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.titlesLocked(context.Background()) {
		return nil, false
	}
	out := make(map[string]shownTitle, len(b.m))
	for id, t := range b.m {
		if t.Title != "" {
			out[id] = shownTitle{t.Title, t.MachineID}
		}
	}
	return out, true
}

// titleAfterTurn runs in the background. Recheck once if an early turn ended while naming was in flight.
func (s *Service) titleAfterTurn(ctx context.Context, machine, id string) {
	if s.titleForEndedTurn(ctx, machine, id) {
		s.titleForEndedTurn(ctx, machine, id)
	}
}

func (s *Service) titleForEndedTurn(ctx context.Context, machine, id string) (again bool) {
	b := &s.titles
	b.mu.Lock()
	if !s.titlesLocked(context.Background()) {
		b.mu.Unlock()
		return
	}
	t := b.m[id]
	if t == nil || !t.awaitsName() && !t.awaitsRefinement() {
		b.mu.Unlock()
		return false
	}
	if running := b.naming[id]; running != nil {
		running.endedAgain = true
		b.mu.Unlock()
		return false
	}
	if s.isMain(context.Background(), id) { // it has no title: not worth a model call (#1313)
		delete(b.m, id)
		s.saveTitlesLocked()
		b.mu.Unlock()
		return false
	}
	if b.naming == nil {
		b.naming = map[string]*titleNaming{}
	}
	run := &titleNaming{}
	b.naming[id] = run
	started, hint, refining := t.Started, t.Hint, t.awaitsRefinement()
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.naming, id)
		again = run.endedAgain && b.m[id].awaitsRefinement()
		b.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), titleBudget)
	defer cancel()
	limit := 2 // stop at the second prompt when naming from the first exchange
	if refining {
		limit = maxTitleRefinementTurn + 1
	}
	exchanges, read := s.titleExchanges(ctx, machine, id, limit)
	if refining {
		if !read || len(exchanges) < 2 {
			return false
		}
		if len(exchanges) > maxTitleRefinementTurn {
			s.consumeTitleRefinement(id, t)
			return false
		}
		last := exchanges[len(exchanges)-1]
		if !last.closed {
			// Old transcripts may have no explicit end. Wait for a reply and the turn-ended signal,
			// and skip a turn already reported working again when the signal reached us late.
			if last.reply == "" {
				return false
			}
			if c, ok := s.session(ctx, machine, id); ok && c.Status == proto.StatusWorking {
				return false
			}
		}
	} else {
		if len(exchanges) == 0 {
			// The session list can still have the first message when its transcript is not ready.
			c, _ := s.session(ctx, machine, id)
			exchanges = []titleExchange{{user: c.Title}}
		}
		exchanges = exchanges[:1]
	}
	input := prepareTitleInput(exchanges, hint)
	if refining {
		if !slices.ContainsFunc(input.Exchanges[1:], titleExchangeHasDetail) {
			if len(exchanges) == maxTitleRefinementTurn {
				s.consumeTitleRefinement(id, t)
			}
			return false
		}
		if !s.consumeTitleRefinement(id, t) {
			return false
		}
	}
	title, final, provisional := s.makeTitle(ctx, started, input)

	b.mu.Lock()
	// Recheck under the same lock as titleSet. The user may have renamed it during the model call.
	if title == "" || b.m[id] != t || refining && (t.By != titleAuto || t.Title == title) || !refining && !t.awaitsName() {
		b.mu.Unlock()
		return false
	}
	t.Title, t.By = title, titleAuto
	if !refining {
		t.Refine = provisional
		if final {
			t.Tries = 0
		} else {
			t.Tries++
		}
	}
	s.saveTitlesLocked()
	b.mu.Unlock()
	if final {
		s.logf("assistant conversation %s: titled %q", short(id), title)
	} else {
		s.logf("assistant conversation %s: titled %q for now, the model was out of reach (named again after a later turn)", short(id), title)
	}
	s.publish(context.Background())
	return false
}

// Consume the opportunity before the model call, including on failure or restart.
func (s *Service) consumeTitleRefinement(id string, title *convTitle) bool {
	b := &s.titles
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m[id] != title || !title.awaitsRefinement() {
		return false
	}
	title.Refine = false
	if !s.saveTitlesLocked() {
		title.Refine = true
		return false
	}
	return true
}

type titleExchange struct {
	user, reply string
	closed      bool
}

// titleExchanges reads from the opening prompt even if several turns have already ended.
// Cap paging for tool-heavy histories and only refine when the early window can be established.
func (s *Service) titleExchanges(ctx context.Context, machine, id string, limit int) ([]titleExchange, bool) {
	var exchanges []titleExchange
	after := 0
	for range 3 {
		var page historyPage
		if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "after_seq": after, "lazy_images": true}, &page); err != nil {
			s.logf("title %s: %v", short(id), err)
			break
		}
		for _, it := range page.Items {
			switch {
			case it.Kind == proto.KindText && it.Role == "user" && !it.Queued && strings.TrimSpace(it.Text) != "":
				exchanges = append(exchanges, titleExchange{user: it.Text})
				if len(exchanges) == limit {
					return exchanges, !page.Fallback
				}
			case len(exchanges) == 0:
			case it.Kind == "turn_duration":
				exchanges[len(exchanges)-1].closed = true
			case it.Kind == proto.KindText && it.Role == "assistant" && !it.Narration && strings.TrimSpace(it.Text) != "":
				exchanges[len(exchanges)-1].reply = it.Text
			}
		}
		if !page.MoreAfter || page.Fallback {
			return exchanges, !page.Fallback
		}
		if len(page.Items) == 0 || page.Items[len(page.Items)-1].Seq <= after {
			break
		}
		after = page.Items[len(page.Items)-1].Seq
	}
	return exchanges, false
}

const (
	titleDialogueRunes = 2400 // split evenly across the user and assistant lines of each exchange
	titleContextRunes  = 1050 // split across exchanges so a long opening cannot crowd out later context
	titleContextBlocks = 3    // per exchange
	titleExcerptRunes  = 350
)

func prepareTitleInput(exchanges []titleExchange, hint string) prompts.SessionTitleInput {
	textLimit := titleDialogueRunes / (2 * len(exchanges))
	contextLimit := titleContextRunes / len(exchanges)
	input := prompts.SessionTitleInput{Source: cutRunes(oneLine(hint), maxTitleHint)}
	for _, turn := range exchanges {
		user, contexts := titleMessageExcerpts(turn.user, contextLimit)
		exchange := prompts.SessionTitleExchange{
			User:     strings.TrimSpace(textfmt.Cut(user, textLimit)),
			Reply:    strings.TrimSpace(textfmt.Cut(wire.AssistantCardText(compat.StripContextBlocks(turn.reply, " ", false)), textLimit)),
			Contexts: contexts,
		}
		input.Exchanges = append(input.Exchanges, exchange)
	}
	return input
}

// The Inbox clients append parenthesized connector instructions after the sender and message preview.
// i18n-ignore: the full-width brackets and colon are matched as the clients write them.
var titleContextSourceNote = lazyre.New(`(?m)^[ \t]*[（(][^\n]*(?:\bfeedId\b|\baccount_id\b[^\n]*\bmailbox\b|[:：][ \t]*https?://)[^\n]*[）)][ \t]*$`)

func titleMessageExcerpts(raw string, budget int) (string, []prompts.SessionTitleContext) {
	raw = transcript.StripInterject(raw)
	blocks := compat.FindContextBlocks(raw)
	if len(blocks) == 0 {
		return raw, nil
	}
	var text strings.Builder
	var excerpts []prompts.SessionTitleContext
	pos := 0
	for _, block := range blocks {
		text.WriteString(raw[pos:block.Start()])
		text.WriteByte(' ')
		pos = block.End()
		if len(excerpts) == titleContextBlocks || budget == 0 || strings.TrimSpace(block.Attrs()) == "" {
			continue
		}
		attrs := contextAttrs(block.Attrs())
		title := strings.TrimSpace(attrs["title"])
		switch attrs["kind"] {
		case "snapshot", "message-source", "instructions", "skill-instructions", "file-instructions", "workspace", "side-conversation", "engine-switch":
			continue
		case "forward", "context":
		default:
			if title == "" {
				continue
			}
		}
		// i18n-ignore: the title prompts/assistant/relay.md writes, matched as it is written.
		if strings.HasPrefix(title, "来自对话「") && prompts.ParseRelaySource(raw[block.Start():block.End()]) != nil {
			continue // conversation_new's source header describes its transport
		}
		body := raw[block.OpenEnd():block.CloseAt()]
		// The server's Inbox handoff wrapper carries its subject in the title. Its body is tool guidance.
		if strings.Contains(firstTitleLine(body), "inbox_suggest") &&
			(strings.HasPrefix(title, "Inbox matter · ") || strings.HasPrefix(title, "收件箱事件 · ") || strings.HasPrefix(title, "受信箱の案件 · ")) { // i18n-ignore: prompts/inbox/handoff.md's titles
			body = ""
		}
		body = compat.StripContextBlocks(html.UnescapeString(body), " ", false)
		body = titleContextSourceNote.ReplaceAllString(body, "")
		excerpt := prompts.SessionTitleContext{
			Title:   takeTitleContextRunes(firstNonEmpty(title, attrs["chat"], attrs["project"]), maxTitleHint, &budget),
			Source:  takeTitleContextRunes(firstNonEmpty(attrs["author"], attrs["source"]), maxTitleHint, &budget),
			Excerpt: takeTitleContextRunes(cleanTitleNoise(body), titleExcerptRunes, &budget),
		}
		if excerpt != (prompts.SessionTitleContext{}) {
			excerpts = append(excerpts, excerpt)
		}
	}
	text.WriteString(raw[pos:])
	return text.String(), excerpts
}

func takeTitleContextRunes(value string, limit int, budget *int) string {
	value = strings.TrimSpace(textfmt.Cut(oneLine(value), min(limit, *budget)))
	// Count the characters the template can emit after escaping attributes or excerpts.
	for i, r := range value {
		cost := 1
		switch r {
		case '&':
			cost = len("&amp;")
		case '<', '>':
			cost = len("&lt;")
		case '"', '\'':
			cost = len("&quot;")
		}
		if cost > *budget {
			return strings.TrimSpace(value[:i])
		}
		*budget -= cost
	}
	return value
}

// Match whole phrases made only of generic actions, acknowledgments and placeholders. Even a short identifier
// such as SSH or #42 makes a difference, so length alone cannot decide whether a request is thin.
var genericTitleText = lazyre.New(`(?i)^(?:[\s\p{Zs}\p{P}]+|\b(?:` +
	`please|help|me|can|could|you|i|will|am|just|do|it|this|that|the|a|an|any|to|for|at|into|with|before|` +
	`still|ahead|go|take|look|looking|check|checking|see|review|reviewing|investigate|research|analyze|analysis|` +
	`summarize|handle|fix|debug|continue|follow|up|new|chat|task|issue|problem|update|status|finding|findings|` +
	`details|log|logs|mr|pr|cr|read-only|pre-release|release|thanks|ok|done)\b|` +
	`请|帮我|麻烦|一下|看一看|看一下|看看|看下|查看|看|检查|查一下|核对|排查|分析|代码评审|评审|审查|修复|调研|研究|` + // i18n-ignore: words people write, matched in their messages
	`处理|探索|总结|跟进|继续|这个|那个|问题|日志|上线前|发布前|只读|新对话|好的|收到|` + // i18n-ignore: as above
	`お願い|お願いします|確認|調査|調べて|見て|見てください|して|ください|レビュー|修正|続けて|この|それ|問題|対応|了解)*$`) // i18n-ignore: as above

func titleExchangeHasDetail(exchange prompts.SessionTitleExchange) bool {
	return !genericTitleText.MatchString(exchange.User) || !genericTitleText.MatchString(exchange.Reply) || len(exchange.Contexts) > 0
}

// makeTitle asks the model for "kind | topic" and falls back to "explore | the first message's first 14 characters".
// Each way an answer can go wrong gets one more call, within the naming's time: no answer (the call ran out of time,
// a gateway error: ai.Transient), a reply stopped at max_tokens (half a title even when it has the format: the
// thinking used the room, so twice the room) and an answer that breaks the format (told what was wrong). final is
// false when the naming ended for want of an answer rather than because of one (also when there was no first message
// to read): the title is a stand-in then, and a later turn names the conversation again. A refinement gets one model
// call and returns an empty title on failure or a generic answer, keeping the existing title.
func (s *Service) makeTitle(ctx context.Context, started time.Time, input prompts.SessionTitleInput) (title string, final, provisional bool) {
	first := input.Exchanges[0]
	refining := len(input.Exchanges) > 1
	thin := !refining && len(first.Contexts) == 0 && genericTitleText.MatchString(first.User) && genericTitleText.MatchString(input.Source)
	day := titleDay(started, s.location(ctx))
	fallback := func(final, answered bool) (string, bool, bool) {
		if refining {
			return "", true, false
		}
		topic := titleTopic(first.User)
		if genericTitleText.MatchString(first.User) && len(first.Contexts) > 0 {
			excerpt := first.Contexts[0]
			topic = titleTopic(firstNonEmpty(excerpt.Title, excerpt.Excerpt, excerpt.Source))
		}
		if topic == "" {
			topic = titleTopic(input.Source)
		}
		if topic == "" {
			topic = "新对话"
		}
		return day + " | " + titleFallback + " | " + topic, final, answered && (thin || genericTitleText.MatchString(topic))
	}
	if first.User == "" && len(first.Contexts) == 0 && !refining {
		return fallback(false, false)
	}
	locale := s.hello(ctx).Locale
	max, room := titleTopicMax(locale), titleMaxTokens
	input.SessionTitle = prompts.SessionTitle{Language: answerLanguage(locale), TopicMax: max}
	system := prompts.RenderSessionTitle(input.SessionTitle)
	model := s.models().PurposeModel("assistant.title")
	var failed, cut, misformed bool // each once
	for {
		cctx, cancel := context.WithTimeout(ctx, titleCallTimeout)
		r, err := model.Chat(cctx, ai.Request{
			System:          system,
			Messages:        []ai.Message{{Role: ai.RoleUser, Content: prompts.RenderSessionTitleInput(input)}},
			MaxTokens:       room,
			DisableThinking: true,
		})
		cancel()
		switch {
		case refining && (err != nil || r.Truncated):
			return "", true, false
		case err != nil && ai.Transient(err) && !failed && ctx.Err() == nil:
			s.logf("title: %v (asking once more)", err)
			failed = true
			continue
		case err != nil: // a model that isn't set up or turned it down answers the same next time: that's final
			if !ai.IsPaused(err) {
				s.logf("title: %v", err)
			}
			return fallback(!ai.Transient(err) && !ai.IsPaused(err), false)
		case r.Truncated && !cut:
			cut, room = true, room*2
			continue
		case r.Truncated:
			return fallback(false, false)
		}
		// A relay that surfaces the model's reasoning as text can answer with a cut-off monologue line (title_guard.go).
		// It is never accepted as the topic, not even with a known kind prefix; it spends the same one format retry.
		cleaned := stripTitleThinking(r.Text)
		leaked := titleReplyIsThinkingLeak(cleaned)
		kind, topic, ok := parseTitleMax(cleaned, max)
		generic := genericTitleText.MatchString(topic)
		if refining && (!ok || leaked || generic) {
			return "", true, false
		}
		if ok && !leaked {
			return day + " | " + kind + " | " + topic, true, thin || generic
		}
		if misformed {
			if kind != "" && topic != "" && !leaked { // a known kind and a topic that is still too long: cut it
				topic = cutRunes(topic, max)
				return day + " | " + kind + " | " + topic, true, thin || genericTitleText.MatchString(topic)
			}
			return fallback(true, true)
		}
		if leaked {
			s.logf("title: dropped thinking leakage %q (asking once more)", cutRunes(oneLine(r.Text), 80))
		}
		misformed, input.Retry = true, cutRunes(oneLine(r.Text), 60)
	}
}

// titleDay is MMDD of t in the user's time zone (the hub runs in UTC: 00:30 in Shanghai is the day before there).
func titleDay(t time.Time, loc *time.Location) string { return t.In(loc).Format("0102") }

var titleDate = lazyre.New(`^\d{4}\s*$`)

// titleTopicMax is how many characters a topic in the user's language may have: 14 in Chinese (and when the hub says
// no language), more where a word takes more characters.
func titleTopicMax(locale string) int {
	switch l := i18n.Lang(locale); {
	case !i18n.Valid(l) || l == i18n.ZhHans:
		return maxTitleTopic
	case l == i18n.Ja:
		return 20
	default:
		return 32
	}
}

// parseTitle is parseTitleMax for a Chinese topic.
func parseTitle(out string) (kind, topic string, ok bool) { return parseTitleMax(out, maxTitleTopic) }

// parseTitleMax reads "kind | topic" from what the model said (one line; a date it added anyway, quotes, a full-width
// bar are tolerated). kind is "" when it isn't one of titleKinds; ok when the topic fits in max characters too.
func parseTitleMax(out string, max int) (kind, topic string, ok bool) {
	line := ""
	for l := range strings.SplitSeq(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			line = l
			break
		}
	}
	line = strings.Trim(line, "「」\"'“”` ")
	parts := strings.FieldsFunc(line, func(r rune) bool { return r == '|' || r == '｜' })
	for len(parts) > 2 && titleDate.MatchString(strings.TrimSpace(parts[0])) {
		parts = parts[1:]
	}
	if len(parts) != 2 {
		return "", "", false
	}
	kind = strings.TrimSpace(parts[0])
	if !slices.Contains(titleKinds, kind) {
		kind = ""
	}
	topic = strings.Trim(strings.Join(strings.Fields(parts[1]), " "), "「」\"'“”。.，, ")
	topic = stripTitleKindEcho(kind, topic)
	n := utf8.RuneCountInString(topic)
	return kind, topic, kind != "" && n > 0 && n <= max
}

var titleKindEchoPrefix = map[string]*lazyre.Regexp{
	"修复": lazyre.New(`(?i)^(?:修复|修正|(?:fix|fixing|bugfix)\b)[\s:：-]*`),            // i18n-ignore: a title kind and the words the model echoes
	"研究": lazyre.New(`(?i)^(?:研究|调研|調査|(?:research|investigate)\b)[\s:：-]*`),      // i18n-ignore: as above
	"评审": lazyre.New(`(?i)^(?:代码评审|评审|レビュー|(?:code review|review|CR)\b)[\s:：-]*`), // i18n-ignore: as above
}

// i18n-ignore: the words the model echoes after a review title's topic.
var titleReviewEchoSuffix = lazyre.New(`(?i)(?:\b(?:code review|review|CR)|代码评审|评审|レビュー)$`)

// Strip recognizable action words at the edges only. Keep words that name real subjects, such as CRLF.
func stripTitleKindEcho(kind, topic string) string {
	if prefix := titleKindEchoPrefix[kind]; prefix != nil {
		// These prefixes are part of the subject's name.
		if !strings.HasPrefix(topic, "研究院") && !strings.HasPrefix(topic, "研究所") && // i18n-ignore: subjects' names
			!strings.HasPrefix(topic, "研究生") && !strings.HasPrefix(topic, "修复器") && !strings.HasPrefix(topic, "评审员") { // i18n-ignore: as above
			topic = prefix.ReplaceAllString(topic, "")
		}
	}
	if kind == titleReview {
		topic = titleReviewEchoSuffix.ReplaceAllString(topic, "")
	}
	return strings.TrimSpace(topic)
}

var contextBlock = lazyre.New(`(?s)<` + compat.ContextPattern() + `\b[^>]*>.*?</` + compat.ContextPattern() + `>`)

var (
	// A whole tag block a source channel wraps text in (an at mention or font tag from a card, an older node's
	// injected context block): nothing inside it is part of the title.
	titleTagBlock = lazyre.New(`(?s)<[a-zA-Z][\w-]*[^>]*>.*?</[a-zA-Z][\w-]*>`)
	// Markdown punctuation that is only syntax at the start of a line: an ATX heading, a quote, a list bullet and
	// the clock a scheduled task opens with. The same character mid-line is text: C#, A*, #3471, a>b (#3869). The
	// anchored group repeats, so a whole prefix chain (">>>", "> - x", "- # x") goes in one linear-time match.
	titleLineHead = lazyre.New(`(?m)^[ \t]*(?:[ \t]{0,3}#{1,6}[ \t]+|[ \t]*>+[ \t]?|[ \t]*[-*+][ \t]+|[ \t]*⏰)+`)
	// A paired inline wrap is unwrapped and the text inside is kept; a lone marker is not a wrap and stays.
	titleCodeWrap = lazyre.New("`([^`\n]+)`")
	titleBoldWrap = lazyre.New(`\*\*([^*\n]+)\*\*`)
)

// cleanTitleNoise drops the tag blocks and markdown wrapping a title comes with, without deleting characters that
// are part of the text (# in C#, * in A*, a #-number, > in a>b, a path fragment): line syntax is only taken at the
// start of a line, inline markers only when they pair around text.
func cleanTitleNoise(s string) string {
	s = titleTagBlock.ReplaceAllString(s, " ")
	s = titleCodeWrap.ReplaceAllString(s, "$1")
	s = titleBoldWrap.ReplaceAllString(s, "$1")
	return titleLineHead.ReplaceAllString(s, "")
}

// titleTopic is at most maxTitleTopic characters of s on one line: a task's name, or the fallback from the first
// message (without the tags and markdown around what the user wrote).
func titleTopic(s string) string {
	s = strings.Join(strings.Fields(cleanTitleNoise(s)), " ")
	s = strings.Trim(s, "，。,.：:；; ")
	return cutRunes(s, maxTitleTopic)
}

func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n]))
	}
	return s
}
