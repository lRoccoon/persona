package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Opt-in Inbox forwarding reuses the task's exact registered and waiting links before the old GitHub hints.
// The existing receipt ledger deduplicates each delivery, including delegation to the supervisor.

const (
	inboxTodoForwardSettingKey = "inbox.todo_forward.enabled"
	inboxTodoForwardLedgerKey  = "inbox.todo_forward.ledger"

	// Delivery statuses persisted on InboxTodoForward and the idempotency ledger.
	TodoForwardSent     = "forwarded"
	TodoForwardQueued   = "queued"
	TodoForwardResumed  = "resumed"
	TodoForwardFallback = "fallback"
	TodoForwardFailed   = "failed"

	// Internal retryable ledger status when a node send/resume returned an ambiguous (sendUnknown) outcome.
	todoForwardUncertain = "uncertain"

	todoForwardMatchPR    = "pull_request"
	todoForwardMatchIssue = "issue"
	todoForwardMatchLink  = "link"
	todoForwardMatchChat  = "chat"
	todoForwardMatchJudge = "judge"
	inboxForwardFailure   = "todo_forward_failed"

	inboxTodoForwardLedgerCap = 2000
)

func isTerminalTodoForwardStatus(status string) bool {
	switch status {
	case TodoForwardSent, TodoForwardQueued, TodoForwardResumed, TodoForwardFallback:
		return true
	default:
		return false
	}
}

// inboxTodoForwardRecord is one persisted idempotency entry keyed by (inbox_item_id, todo_id).
type inboxTodoForwardRecord struct {
	InboxItemID  string    `json:"inbox_item_id"`
	TodoID       string    `json:"todo_id"`
	Last         string    `json:"last,omitempty"`
	CanonicalURL string    `json:"canonical_url,omitempty"`
	Status       string    `json:"status"`
	MachineID    string    `json:"machine_id,omitempty"`
	SessionID    string    `json:"session_id,omitempty"`
	ClientMsgID  string    `json:"client_msg_id,omitempty"`
	WasResume    bool      `json:"was_resume,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	ForwardedAt  time.Time `json:"forwarded_at"`
}

type todoRepositoryBatchStore interface {
	ListTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error)
}

// inboxTodoForwardOn reports whether inbox.todo_forward.enabled is enabled (default false).
func (s *Service) inboxTodoForwardOn(ctx context.Context) bool {
	v := s.settings(ctx).InboxTodoForward
	return v != nil && *v
}

// forwardInboxSoon triggers a single-flight background forwarding pass right after Inbox ingestion.
func (s *Service) forwardInboxSoon(ctx context.Context) {
	b := &s.inbox
	b.forwardAgain.Store(true)
	if !b.forwarding.TryLock() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		for {
			for b.forwardAgain.Swap(false) {
				s.forwardInboxToTodos(ctx)
			}
			b.forwarding.Unlock()
			if !b.forwardAgain.Load() || !b.forwarding.TryLock() {
				return
			}
		}
	}()
}

func githubCanonicalRepoNum(canonical string) string {
	return taskapp.GitHubCanonicalRepoNum(canonical)
}

func normalizeTaskLinkURL(raw string) (string, string, bool) {
	return taskapp.NormalizeTaskLinkURL(raw)
}

func extractInboxTaskURLs(it *InboxItem) (prs, issues, fallbackRepoNums []string) {
	return extractInboxURLs(it, false)
}

func extractInboxGitHubURLs(it *InboxItem) (prs, issues, fallbackRepoNums []string) {
	return extractInboxURLs(it, true)
}

// inboxConnectorLinks is a connector item's object links: its address, open link, then object, MR and PR tags (c nil: none).
func inboxConnectorLinks(c *InboxConnector) []string {
	if c == nil {
		return nil
	}
	return []string{c.URL, c.OpenURL, inboxExternalTag(c.Tags, connector.TagExternalObject), inboxExternalTag(c.Tags, "mr_url"), inboxExternalTag(c.Tags, "pr_url")}
}

func extractInboxURLs(it *InboxItem, githubOnly bool) (prs, issues, fallbackRepoNums []string) {
	direct, ghThread := inboxConnectorLinks(it.Connector), ""
	if githubOnly && direct != nil {
		direct = direct[:2] // its address and open link
	}
	if it.Source == "github" && it.Connector != nil {
		ghThread = it.Connector.Thread
	}
	return taskapp.ExtractInboxTaskURLs(direct, cmp.Or(it.Mail, &InboxMail{}).MessageID, inboxItemTexts(it), ghThread, githubOnly)
}

// inboxItemTexts is the text an Inbox item's links are read from, for its task (extractInboxURLs) and its PRs (inboxItemPRs).
func inboxItemTexts(it *InboxItem) []string {
	return []string{it.Title, it.Preview, it.Body, it.Context}
}

// inboxForwardTodoIndex holds canonical PR and Issue URL bindings for open task to-dos.
type inboxForwardTodoIndex struct {
	open           map[string]Todo
	registered     map[string][]string
	waiting        map[string][]string
	chats          map[string]map[string]time.Time
	prByURL        map[string][]string
	issueByURL     map[string][]string
	prByRepoNum    map[string][]string
	issueByRepoNum map[string][]string
}

func newInboxForwardTodoIndex() *inboxForwardTodoIndex {
	return &inboxForwardTodoIndex{
		open:           map[string]Todo{},
		registered:     map[string][]string{},
		waiting:        map[string][]string{},
		chats:          map[string]map[string]time.Time{},
		prByURL:        map[string][]string{},
		issueByURL:     map[string][]string{},
		prByRepoNum:    map[string][]string{},
		issueByRepoNum: map[string][]string{},
	}
}

// add indexes open task t; excluded names the PRs it references or removed: they are the delivering task's.
func (idx *inboxForwardTodoIndex) add(t Todo, repos []repository.TaskRepository, excluded map[string]bool) {
	idx.open[t.ID] = t
	addLink := func(raw string) {
		if excluded[normalizePRKey(raw)] {
			return
		}
		addInboxForwardLink(idx.registered, raw, t.ID)
		canonical, kind, ok := normalizeTaskLinkURL(raw)
		if !ok {
			return
		}
		repoNum := githubCanonicalRepoNum(canonical)
		if kind == todoForwardMatchPR {
			if !slices.Contains(idx.prByURL[canonical], t.ID) {
				idx.prByURL[canonical] = append(idx.prByURL[canonical], t.ID)
			}
			if repoNum != "" && !slices.Contains(idx.prByRepoNum[repoNum], t.ID) {
				idx.prByRepoNum[repoNum] = append(idx.prByRepoNum[repoNum], t.ID)
			}
		} else if kind == todoForwardMatchIssue {
			if !slices.Contains(idx.issueByURL[canonical], t.ID) {
				idx.issueByURL[canonical] = append(idx.issueByURL[canonical], t.ID)
			}
			if repoNum != "" && !slices.Contains(idx.issueByRepoNum[repoNum], t.ID) {
				idx.issueByRepoNum[repoNum] = append(idx.issueByRepoNum[repoNum], t.ID)
			}
		}
	}
	if t.PRURL != "" {
		addLink(t.PRURL)
	}
	for _, raw := range t.PRs {
		addLink(raw)
	}
	for _, row := range repos {
		for _, link := range row.Links {
			addLink(link.CanonicalURL)
		}
	}
	if t.Supervision != nil { // a review's link is what the supervisor looked at: a PR there is not one the task delivers
		for _, r := range t.Supervision.Reviews {
			if _, kind, _ := normalizeTaskLinkURL(r.Link); kind != todoForwardMatchPR {
				addInboxForwardLink(idx.registered, r.Link, t.ID)
			}
		}
	}
	if raw, _ := inboxForwardWait(t); !taskapp.WaitExcluded(raw, excluded) {
		addInboxForwardLink(idx.waiting, raw, t.ID)
	}
}

func addInboxForwardLink(table map[string][]string, raw, id string) {
	if key := inboxForwardLink(raw); key != "" && !slices.Contains(table[key], id) {
		table[key] = append(table[key], id)
	}
}

func inboxForwardLink(raw string) string { return taskapp.ForwardLink(raw) }

func inboxForwardSourceLinks(it *InboxItem) []string {
	return taskapp.ForwardSourceLinks(inboxConnectorLinks(it.Connector), cmp.Or(it.Mail, &InboxMail{}).MessageID)
}

func inboxForwardWait(t Todo) (string, time.Time) {
	if t.Supervision != nil {
		if p := t.Supervision.parking(); p != nil {
			// The PR sweep owns a wait on a PR event: it wakes the park on that event alone (park_external_pr.go).
			if p.Handoff != nil || p.Evidence == nil || p.WaitingOn == parkOwnerPriority || externalParkPRURL(p) != "" {
				return "", time.Time{}
			}
			if p.Evidence.URL != "" {
				return p.Evidence.URL, p.At
			}
			return p.Evidence.Target, p.At
		}
	}
	if w := t.WaitState; t.Phase == assistantwire.TaskPhaseWaiting && w != nil && w.WaitingOn == assistantwire.WaitExternal {
		return w.Target.Ref, t.runtimeAt
	}
	return "", time.Time{}
}

func (idx *inboxForwardTodoIndex) addChatWriters(rows []db.SentAsUser, allowed func(string, time.Time) bool) {
	tasksByAgent := map[SessionRef][]string{}
	for _, t := range idx.open {
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				ref := SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
				tasksByAgent[ref] = append(tasksByAgent[ref], t.ID)
			}
		}
	}
	for _, row := range rows {
		if row.RecalledAt != nil {
			continue
		}
		feed, chat := wroteFeed(row)
		ref, writer := outboundChatSession(row)
		tasks := tasksByAgent[ref]
		if !chat || !writer || len(tasks) == 0 || !allowed(feed, row.At) {
			continue
		}
		if idx.chats[feed] == nil {
			idx.chats[feed] = map[string]time.Time{}
		}
		for _, id := range tasks {
			t := idx.open[id]
			if t.Thread != nil && t.Thread.ChatID == feed {
				continue // the verified topic follow-up owns messages in this bound chat
			}
			if row.At.After(idx.chats[feed][id]) {
				idx.chats[feed][id] = row.At
			}
		}
	}
}

func (idx *inboxForwardTodoIndex) matchChat(it *InboxItem) (todoForwardMatch, bool) {
	if it.Group == nil || it.Group.Connector != migratedConnectorID {
		return todoForwardMatch{}, false
	}
	feed, _ := larkChatFeed(it.Group.Thread)
	var m todoForwardMatch
	for id, written := range idx.chats[feed] {
		if !it.UpdatedAt.After(written) {
			continue
		}
		if m.todo.ID != "" {
			return todoForwardMatch{}, true // more than one task spoke here
		}
		m = todoForwardMatch{todo: idx.open[id], matchKind: todoForwardMatchChat}
	}
	return m, m.todo.ID != ""
}

func (idx *inboxForwardTodoIndex) matchJudge(it *InboxItem) (todoForwardMatch, bool) {
	a := it.Agent
	// Unconfirmed judge suggestions live only in task_links and never populate a.TodoID;
	// DB state is additionally re-verified in forwardInboxToTodos.
	if a != nil && a.TodoID != "" && a.TaskMatchOf != "" && a.TaskMatchOf == it.Last && a.TaskMatchHigh {
		prs, _ := inboxItemPRs(it) // an item about PRs goes only to a task delivering one or made from it, whatever was judged
		if t, ok := idx.open[a.TodoID]; ok && (t.InboxItem == it.ID || len(prs) == 0 || slices.ContainsFunc(prs, func(pr string) bool { return slices.Contains(idx.prByURL[pr], t.ID) })) {
			return todoForwardMatch{todo: t, matchKind: todoForwardMatchJudge}, true
		}
	}
	return todoForwardMatch{}, false
}

type todoForwardMatch struct {
	todo         Todo
	canonicalURL string
	matchKind    string
	wait         bool
}

// matchWait considers only explicitly registered waits, including current notification text; never a conflict notice.
func (idx *inboxForwardTodoIndex) matchWait(it *InboxItem) (todoForwardMatch, bool, bool) {
	if it.Kind == "review_conflict" {
		return todoForwardMatch{}, false, false
	} else if prs, _ := inboxItemPRs(it); len(prs) > 0 {
		return idx.matchCandidates(prs, idx.waiting, todoForwardMatchLink) // an item about PRs is theirs alone, as in match
	}
	links := inboxForwardSourceLinks(it)
	// A platform notification may carry the exact awaited object link only in its text. Use those links solely
	// for explicit waits, never as a general inferred task assignment or as proof that the event succeeded.
	waitLinks := slices.Clone(links)
	texts := []string{it.Title, it.Preview, it.Body}
	if it.Source == "larkcli" {
		// CLI context includes older chat history. Only the newest source messages may wake an explicit wait.
		_, current, ok := strings.Cut(it.Context, inboxread.LarkCurrentMessages)
		if ok {
			current, _, _ = strings.Cut(current, inboxread.LarkBackground)
			positions := inboxread.LarkContextMessageLine.FindAllStringIndex(current, -1)
			for i, pos := range positions {
				end := len(current)
				if i+1 < len(positions) {
					end = positions[i+1][0]
				}
				message := current[pos[0]:end]
				if strings.HasPrefix(message, "["+it.UpdatedAt.UTC().Format(time.RFC3339)+"] ") {
					texts = append(texts, message)
				}
			}
		}
	} else if it.Mail != nil {
		if it.BodyOf == it.Last && it.Last != "" {
			texts = append(texts, it.Context) // readMailBody pins this context to the newest message
		}
	} else if it.Lark == nil && !strings.HasPrefix(it.Source, "lark") {
		texts = append(texts, it.Context)
	}
	for _, text := range texts {
		for _, raw := range inboxTaskURL.FindAllString(text, -1) {
			if key := inboxForwardLink(raw); key != "" && !slices.Contains(waitLinks, key) {
				waitLinks = append(waitLinks, key)
			}
		}
	}
	return idx.matchCandidates(waitLinks, idx.waiting, todoForwardMatchLink)
}

// match prefers registered task links, the PRs the item is about among them, then explicit waits, before inferred forge
// hints: a task delivering a PR owns the item before one waiting on it, and an item about PRs (inboxItemPRs; a PR's own
// thread by that PR and number alone) matches by them alone. Ambiguous matches select no task, nor does a merge conflict
// notice without a registered (delivery) link.
func (idx *inboxForwardTodoIndex) match(it *InboxItem) (todoForwardMatch, bool) {
	prs, own := inboxItemPRs(it)
	links := append(inboxForwardSourceLinks(it), prs...)
	if own {
		links = prs
	}
	if m, found, ambiguous := idx.matchCandidates(links, idx.registered, todoForwardMatchLink); found {
		return m, true
	} else if ambiguous || it.Kind == "review_conflict" {
		return todoForwardMatch{}, false
	}
	if m, found, ambiguous := idx.matchWait(it); found {
		_, since := inboxForwardWait(m.todo)
		if !it.UpdatedAt.IsZero() && !it.UpdatedAt.Before(since) {
			m.wait = true
			return m, true
		}
		return todoForwardMatch{}, false
	} else if ambiguous || !it.TaskLinkEligible() {
		return todoForwardMatch{}, false
	}
	if m, decided := idx.matchChat(it); decided {
		return m, m.todo.ID != ""
	}
	var issues, fallbackRepoNums []string
	if len(prs) == 0 { // an item about PRs matches by them alone: never by an issue or number its text names
		prs, issues, fallbackRepoNums = extractInboxTaskURLs(it)
	}
	if len(prs) == 0 && len(issues) == 0 && len(fallbackRepoNums) == 0 {
		return idx.matchJudge(it)
	}

	// 1. Exact canonical PR URL match (highest precedence).
	if m, matched, ambiguous := idx.matchCandidates(prs, idx.prByURL, todoForwardMatchPR); matched {
		return m, true
	} else if ambiguous {
		return todoForwardMatch{}, false
	}

	// 2. Exact canonical Issue URL match.
	if m, matched, ambiguous := idx.matchCandidates(issues, idx.issueByURL, todoForwardMatchIssue); matched {
		return m, true
	} else if ambiguous {
		return todoForwardMatch{}, false
	}

	// 3. Fallback for GitHub shared numbering (e.g. notification URL uses /issues/N for PR #N, or thread owner/repo#N).
	// Still prefer PR bindings over Issue bindings, while preserving the event's exact canonical URL and kind when known.
	candidates := make([]repoNumCandidate, 0, len(prs)+len(issues)+len(fallbackRepoNums))
	seen := map[string]bool{}
	addCandidate := func(c repoNumCandidate) {
		if c.repoNum != "" && !seen[c.repoNum] {
			seen[c.repoNum] = true
			candidates = append(candidates, c)
		}
	}
	for _, u := range prs {
		addCandidate(repoNumCandidate{repoNum: githubCanonicalRepoNum(u), canonicalURL: u, matchKind: todoForwardMatchPR})
	}
	for _, u := range issues {
		addCandidate(repoNumCandidate{repoNum: githubCanonicalRepoNum(u), canonicalURL: u, matchKind: todoForwardMatchIssue})
	}
	for _, rn := range fallbackRepoNums {
		addCandidate(repoNumCandidate{repoNum: rn})
	}

	if m, matched, ambiguous := idx.matchRepoNumCandidates(candidates, idx.prByRepoNum, todoForwardMatchPR); matched {
		return m, true
	} else if ambiguous {
		return todoForwardMatch{}, false
	}
	if m, matched, _ := idx.matchRepoNumCandidates(candidates, idx.issueByRepoNum, todoForwardMatchIssue); matched {
		return m, true
	}
	return idx.matchJudge(it)
}

type repoNumCandidate struct {
	repoNum      string
	canonicalURL string
	matchKind    string
}

func (idx *inboxForwardTodoIndex) matchCandidates(urls []string, table map[string][]string, kind string) (todoForwardMatch, bool, bool) {
	found := map[string]string{} // todoID -> first matched canonical URL
	for _, u := range urls {
		for _, id := range table[u] {
			if _, exists := found[id]; !exists {
				found[id] = u
			}
		}
	}
	if len(found) == 0 {
		return todoForwardMatch{}, false, false
	}
	if len(found) > 1 {
		return todoForwardMatch{}, false, true
	}
	for id, u := range found {
		if kind == todoForwardMatchLink {
			if _, linkKind, ok := normalizeTaskLinkURL(u); ok {
				kind = linkKind
			}
		}
		return todoForwardMatch{todo: idx.open[id], canonicalURL: u, matchKind: kind}, true, false
	}
	return todoForwardMatch{}, false, false
}

func (idx *inboxForwardTodoIndex) matchRepoNumCandidates(candidates []repoNumCandidate, table map[string][]string, fallbackKind string) (todoForwardMatch, bool, bool) {
	found := map[string]todoForwardMatch{} // todoID -> first matched candidate
	seg := "issues"
	if fallbackKind == todoForwardMatchPR {
		seg = "pull"
	}
	for _, c := range candidates {
		canonical, kind := c.canonicalURL, c.matchKind
		if canonical == "" {
			repo, num, ok := strings.Cut(c.repoNum, "#")
			if !ok || repo == "" {
				continue
			}
			n, err := strconv.ParseUint(num, 10, 64)
			if err != nil || n == 0 {
				continue
			}
			canonical = fmt.Sprintf("https://github.com/%s/%s/%d", repo, seg, n)
			kind = fallbackKind
		}
		for _, id := range table[c.repoNum] {
			if _, exists := found[id]; !exists {
				found[id] = todoForwardMatch{todo: idx.open[id], canonicalURL: canonical, matchKind: kind}
			}
		}
	}
	if len(found) == 0 {
		return todoForwardMatch{}, false, false
	}
	if len(found) > 1 {
		return todoForwardMatch{}, false, true
	}
	for _, m := range found {
		return m, true, false
	}
	return todoForwardMatch{}, false, false
}

// isSelfAuthoredInboxItem returns true when the Inbox item was authored by the owner themselves or by Persona.
func isSelfAuthoredInboxItem(it *InboxItem, owner string, ownEmails []string) bool {
	if it == nil {
		return true
	}
	if it.Source == inboxPostSource && it.Kind != inboxcontext.DeploymentSkipKind {
		return true
	}
	if it.DoneBy == connector.DoneReplied || it.DoneBy == "replied" {
		return true
	}
	if it.RepliedOf != "" && it.Last != "" && it.RepliedOf == it.Last {
		return true
	}
	if it.Agent != nil && it.Agent.SentOf != "" && it.Last != "" && it.Agent.SentOf == it.Last {
		return true
	}
	if it.Connector != nil {
		for _, tag := range it.Connector.Tags {
			if strings.EqualFold(strings.TrimSpace(tag.Key), "self") && strings.EqualFold(strings.TrimSpace(tag.Value), "true") {
				return true
			}
		}
	}

	mailAccount := ""
	if it.Mail != nil {
		mailAccount = it.AccountName
	}
	matchesOwn := inboxcontext.MatchOwnerAuthor(owner, ownEmails, mailAccount)

	if matchesOwn(it.Sender) {
		return true
	}
	if it.Lark != nil && matchesOwn(it.Lark.SenderID) {
		return true
	}
	if it.Mail != nil {
		if matchesOwn(it.Mail.From.Email) || matchesOwn(it.Mail.From.Name) {
			return true
		}
	}
	if it.Connector != nil {
		// Prefer explicit event sender over object author tags (e.g., an MR's owner
		// when another reviewer or CI posts an event on that MR).
		hasExplicitSender := strings.TrimSpace(it.Sender) != ""
		for _, tag := range it.Connector.Tags {
			k := strings.ToLower(strings.TrimSpace(tag.Key))
			if k == "sender" && strings.TrimSpace(tag.Value) != "" {
				hasExplicitSender = true
				if matchesOwn(tag.Value) {
					return true
				}
			}
		}
		if !hasExplicitSender {
			for _, tag := range it.Connector.Tags {
				if strings.EqualFold(strings.TrimSpace(tag.Key), "author") && matchesOwn(tag.Value) {
					return true
				}
			}
		}
	}
	return false
}

func inboxTodoForwardKey(itemID, todoID string) string {
	return itemID + "\n" + todoID
}

// loadTodoForwardLedger reads persisted (inbox_item_id, todo_id) forwarding records once per process.
// Serialized by forwardStoreMu so overlapping passes cannot race initial load against writes or publish an empty map on failure.
func (s *Service) loadTodoForwardLedger(ctx context.Context) error {
	b := &s.inbox
	b.forwardMu.Lock()
	if b.forwardLoaded {
		b.forwardMu.Unlock()
		return nil
	}
	b.forwardMu.Unlock()

	b.forwardStoreMu.Lock()
	defer b.forwardStoreMu.Unlock()

	b.forwardMu.Lock()
	if b.forwardLoaded {
		b.forwardMu.Unlock()
		return nil
	}
	b.forwardMu.Unlock()

	loaded := map[string]inboxTodoForwardRecord{}
	if st := s.store(); st != nil {
		var stored map[string]inboxTodoForwardRecord
		ok, err := st.Setting(ctx, inboxTodoForwardLedgerKey, &stored)
		if err != nil {
			return err
		}
		if ok && stored != nil {
			loaded = stored
		}
	}

	b.forwardMu.Lock()
	b.forwardLedger = loaded
	if b.forwardPending == nil {
		b.forwardPending = map[string]inboxTodoForwardRecord{}
	}
	for k, rec := range loaded {
		if rec.Status == todoForwardUncertain {
			b.forwardPending[k] = rec
		}
	}
	b.forwardLoaded = true
	b.forwardMu.Unlock()
	return nil
}

func (s *Service) claimTodoForward(ctx context.Context, itemID, todoID, last string) (claimed bool, pending *inboxTodoForwardRecord, err error) {
	if err := s.loadTodoForwardLedger(ctx); err != nil {
		return false, nil, err
	}
	key := inboxTodoForwardKey(itemID, todoID)
	b := &s.inbox
	b.forwardMu.Lock()
	defer b.forwardMu.Unlock()
	if b.forwardInFlight == nil {
		b.forwardInFlight = map[string]bool{}
	}
	if b.forwardInFlight[key] {
		return false, nil, nil
	}
	if rec, exists := b.forwardLedger[key]; exists && isTerminalTodoForwardStatus(rec.Status) {
		if last == "" || rec.Last == "" || rec.Last == last {
			return false, nil, nil
		}
	}
	if p, exists := b.forwardPending[key]; exists && (last == "" || p.Last == "" || p.Last == last) {
		cp := p
		pending = &cp
	}
	b.forwardInFlight[key] = true
	return true, pending, nil
}

// finishTodoForward releases the in-flight claim for (itemID, todoID). When persist is true, it durably persists
// the record under forwardStoreMu BEFORE publishing it into the authoritative in-memory ledger; on persistence error,
// the previous in-memory ledger state is preserved, the in-flight marker is cleared, and the error is returned so a later pass retries.
func (s *Service) finishTodoForward(ctx context.Context, rec inboxTodoForwardRecord, persist bool) error {
	key := inboxTodoForwardKey(rec.InboxItemID, rec.TodoID)
	b := &s.inbox
	if !persist {
		b.forwardMu.Lock()
		delete(b.forwardInFlight, key)
		b.forwardMu.Unlock()
		return nil
	}

	b.forwardStoreMu.Lock()
	defer b.forwardStoreMu.Unlock()

	b.forwardMu.Lock()
	if !b.forwardLoaded {
		delete(b.forwardInFlight, key)
		b.forwardMu.Unlock()
		return fmt.Errorf("todo forward ledger not loaded")
	}
	baseGen := b.forwardGen
	next := maps.Clone(b.forwardLedger)
	if next == nil {
		next = map[string]inboxTodoForwardRecord{}
	}
	next[key] = rec
	if len(next) > inboxTodoForwardLedgerCap {
		pruneTodoForwardLedgerLocked(next, inboxTodoForwardLedgerCap)
	}
	b.forwardMu.Unlock()

	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, inboxTodoForwardLedgerKey, next); err != nil {
			b.forwardMu.Lock()
			delete(b.forwardInFlight, key)
			b.forwardMu.Unlock()
			s.logf("inbox: save todo forward ledger: %v", err)
			return err
		}
	}

	b.forwardMu.Lock()
	if b.forwardGen == baseGen {
		b.forwardLedger = next
	} else {
		if b.forwardLedger == nil {
			b.forwardLedger = map[string]inboxTodoForwardRecord{}
		}
		b.forwardLedger[key] = rec
	}
	b.forwardGen++
	if isTerminalTodoForwardStatus(rec.Status) {
		delete(b.forwardPending, key)
	} else if rec.Status == todoForwardUncertain {
		if b.forwardPending == nil {
			b.forwardPending = map[string]inboxTodoForwardRecord{}
		}
		b.forwardPending[key] = rec
	}
	delete(b.forwardInFlight, key)
	b.forwardMu.Unlock()
	return nil
}

// recordTodoForwardUncertain saves a retryable uncertain-send marker so later passes retry only via the node's
// idempotent send/resume path with the same client_msg_id instead of emitting a duplicate supervisor fallback.
func (s *Service) recordTodoForwardUncertain(ctx context.Context, rec inboxTodoForwardRecord) {
	rec.Status = todoForwardUncertain
	key := inboxTodoForwardKey(rec.InboxItemID, rec.TodoID)
	b := &s.inbox
	// Keep in-memory pending state even if durable persistence fails, so in-process retries still use the same client_msg_id.
	b.forwardMu.Lock()
	if b.forwardPending == nil {
		b.forwardPending = map[string]inboxTodoForwardRecord{}
	}
	b.forwardPending[key] = rec
	b.forwardMu.Unlock()

	_ = s.finishTodoForward(ctx, rec, true)
}

func pruneTodoForwardLedgerLocked(m map[string]inboxTodoForwardRecord, keep int) {
	type entry struct {
		key string
		at  time.Time
	}
	list := make([]entry, 0, len(m))
	for k, v := range m {
		list = append(list, entry{key: k, at: v.ForwardedAt})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].at.After(list[j].at) })
	for i := keep; i < len(list); i++ {
		delete(m, list[i].key)
	}
}

func inboxEventBody(it *InboxItem) string {
	return firstNonEmpty(strings.TrimSpace(it.Context), strings.TrimSpace(it.Body), strings.TrimSpace(it.Preview))
}

func formatInboxTodoForwardEnvelope(it *InboxItem, todo Todo, canonicalURL, matchKind string) string {
	author := strings.TrimSpace(it.Sender)
	if author == "" && it.Mail != nil {
		author = strings.TrimSpace(it.Mail.From.Email)
	}
	return inboxcontext.ForwardEnvelope(it.Source, it.ID, author, it.Title, inboxEventBody(it), todo.ID, canonicalURL, matchKind)
}

func (s *Service) budgetInboxForward(ctx context.Context, machine, session, key string, it *InboxItem, canonicalURL, envelope string) (string, error) {
	budget := eventExternalBytes
	if it.Tier == TierFYI {
		budget = eventFYIBytes
	}
	summary, err := s.budgetSystemEvent(ctx, machine, session, systemEvent{
		budget: budget, key: key, title: it.Title, source: it.Source, status: "forwarded",
		link: canonicalURL, payload: envelope, excerpt: inboxEventBody(it),
	})
	if err != nil || summary == envelope {
		return summary, err
	}
	return "<persona-untrusted-inbox-event>\n" + summary + inboxcontext.ForwardEnvelopeEnd, nil
}

// forwardInboxToTodos runs the opt-in forwarding pass over open Inbox items.
func (s *Service) forwardInboxToTodos(ctx context.Context) {
	if !s.inboxTodoForwardOn(ctx) {
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}

	var openTodos []Todo
	var openIDs []string
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if !taskOpen(*t) || isAskTodo(t.ID) {
			continue
		}
		cp := copyTodoLocked(t)
		openTodos = append(openTodos, cp)
		openIDs = append(openIDs, cp.ID)
	}
	s.todos.mu.RUnlock()
	if len(openTodos) == 0 {
		return
	}

	reposByTodo, err := s.openTodoRepositories(ctx, openIDs)
	seen, seenErr := taskapp.LinkReceipts(ctx, s.store(), openIDs)
	if err = errors.Join(err, seenErr); err != nil { // a PR a task delivers or removed must not go elsewhere: a later pass forwards
		s.logf("inbox: task repository links could not be read: %v", err)
		return
	}
	idx := newInboxForwardTodoIndex()
	for _, t := range openTodos {
		idx.add(t, reposByTodo[t.ID], repository.ExcludedPRKeys(reposByTodo[t.ID], seen[t.ID], normalizePRKey))
	}
	if st, ok := s.store().(chatSentStore); ok {
		cfg := s.settings(ctx)
		if cfg.ChatReplyRelay != nil && *cfg.ChatReplyRelay {
			now := time.Now()
			rows, err := st.SentAsUsersForArchive(ctx, connector.Lark, now.Add(-chatReplyWindow), now)
			if err == nil {
				idx.addChatWriters(rows, func(feed string, at time.Time) bool {
					return !chatReplyChatMuted(cfg, feed) && !s.chatReplyTakenOver(ctx, feed, at, now)
				})
			}
		}
	}

	hello := s.hello(ctx)
	owner := strings.TrimSpace(hello.Owner)

	type candidate struct {
		it       *InboxItem
		snapshot InboxItem
		match    todoForwardMatch
	}
	b := &s.inbox
	var candidates []candidate
	var ownEmails []string
	b.Hold()
	for _, it := range b.Held().Items() {
		if it.Mail != nil && strings.Contains(it.AccountName, "@") && !slices.Contains(ownEmails, it.AccountName) {
			ownEmails = append(ownEmails, it.AccountName)
		}
	}
	for _, it := range b.Held().Items() {
		if it.VisibilityExcluded || (!it.Open() && it.NowKey() != NowDoneMuted) || it.ExternallyRouted() || it.CommandFYI() {
			continue
		}
		if isSelfAuthoredInboxItem(it, owner, ownEmails) {
			continue
		}
		m, ok := idx.match(it)
		if !it.Open() {
			// A mute still files the ordinary notification. Only its exact current wait may notify supervision.
			var ambiguous bool
			m, ok, ambiguous = idx.matchWait(it)
			if !ok || ambiguous {
				continue
			}
			_, since := inboxForwardWait(m.todo)
			ok = !it.UpdatedAt.IsZero() && !it.UpdatedAt.Before(since)
			m.wait = true
		}
		if !ok {
			continue
		}
		if tf := it.TodoForward; tf != nil && tf.TodoID == m.todo.ID && isTerminalTodoForwardStatus(tf.Status) && (it.Last == "" || tf.Last == "" || tf.Last == it.Last) {
			continue
		}
		candidates = append(candidates, candidate{it: it, snapshot: *it, match: m})
	}
	b.Release()

	for _, c := range candidates {
		if c.match.matchKind == todoForwardMatchJudge {
			if !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), c.match.todo.ID, c.snapshot.ID, "") {
				continue
			}
		} else if taskapp.InboxLinkBlockedByTombstone(ctx, s.store(), c.match.todo.ID, c.snapshot.ID) {
			continue
		}
		s.forwardOneInboxItemToTodo(ctx, c.it, c.snapshot, c.match)
	}
}

func (s *Service) loadOpenTodoRepositories(ctx context.Context, ids []string) map[string][]repository.TaskRepository {
	out, _ := s.openTodoRepositories(ctx, ids)
	return out
}

// openTodoRepositories is the repository links of tasks ids, as many as could be read, and why the others could not.
func (s *Service) openTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	if batch, ok := s.store().(todoRepositoryBatchStore); ok && len(ids) > 0 {
		if loaded, err := batch.ListTodoRepositories(ctx, ids); err == nil {
			return loaded, nil
		}
		rejectTodoListCache(ctx) // read them one by one
	}
	out, errs := map[string][]repository.TaskRepository{}, []error(nil)
	for _, id := range ids {
		if rows, err := s.todoRepositoryBindings(ctx, id); err != nil {
			rejectTodoListCache(ctx)
			errs = append(errs, err)
		} else if len(rows) > 0 {
			out[id] = rows
		}
	}
	return out, errors.Join(errs...)
}

type todoForwardDelivery struct {
	status       string
	machineID    string
	sessionID    string
	clientMsgID  string
	wasResume    bool
	reason       string
	commitLedger bool
	uncertain    bool
	// coalesced means the PR-status channel already announced this same head within the window: the ledger is
	// committed but no relay, audit row or wake is emitted (#34981).
	coalesced bool
}

func (s *Service) forwardOneInboxItemToTodo(ctx context.Context, it *InboxItem, snap InboxItem, m todoForwardMatch) {
	b := &s.inbox
	b.Hold()
	stillLegacy := b.Held().Items()[snap.ID] == it && it.Last == snap.Last && !it.ExternallyRouted() && !it.CommandFYI() &&
		(snap.NowKey() != NowDoneMuted || m.wait && it.NowKey() == NowDoneMuted)
	b.Release()
	if !stillLegacy {
		return
	}
	allowed, visErr := s.inboxVisibilityModelAllowed(ctx, &snap)
	if visErr != nil || !allowed {
		return
	}
	claimed, pending, err := s.claimTodoForward(ctx, snap.ID, m.todo.ID, snap.Last)
	if err != nil {
		s.logf("inbox: todo forward ledger check for %s -> %s: %v", snap.ID, m.todo.ID, err)
		return
	}
	if !claimed {
		return
	}

	// Re-check that the to-do is still open right before delivery.
	curTodo, ok := s.todoNow(m.todo.ID)
	if !ok || !taskOpen(curTodo) {
		_ = s.finishTodoForward(ctx, inboxTodoForwardRecord{InboxItemID: snap.ID, TodoID: m.todo.ID}, false)
		return
	}
	if m.wait { // still that wait, on a PR the task has not made a reference or removed since (read failing: not now)
		ref, since := inboxForwardWait(curTodo)
		excluded, err := s.stagePRExclusions(ctx, curTodo.ID)
		if inboxForwardLink(ref) != m.canonicalURL || snap.UpdatedAt.Before(since) || err != nil || taskapp.WaitExcluded(ref, excluded) {
			_ = s.finishTodoForward(ctx, inboxTodoForwardRecord{InboxItemID: snap.ID, TodoID: m.todo.ID}, false)
			return
		}
	}
	won, err := s.claimLegacyExternalInbox(ctx, snap, curTodo.ID)
	if !won || err != nil {
		if err != nil {
			s.logf("inbox: check external receipt before legacy forwarding: %v", err)
		}
		_ = s.finishTodoForward(ctx, inboxTodoForwardRecord{InboxItemID: snap.ID, TodoID: m.todo.ID}, false)
		return
	}
	s.logf("inbox: legacy external receipt claimed todo=%s item=%s cursor=%s", curTodo.ID, snap.ID, snap.Last)

	envelope := formatInboxTodoForwardEnvelope(&snap, curTodo, m.canonicalURL, m.matchKind)
	prs, _ := inboxItemPRs(&snap)
	res := s.deliverInboxForwardToTodo(ctx, &snap, curTodo, m.canonicalURL, envelope, pending)
	if res.status == TodoForwardFailed && curTodo.Supervision != nil && !s.reporterStopped(ctx, curTodo.Origin) {
		g := superviseSignal{Todo: curTodo.ID, Kind: sigInbox, Report: inboxForwardFailure, Key: snap.ID + "@" + snap.Last,
			Detail: "The Inbox event could not reach the task's Agent. Review the linked event and decide the next step.",
			Inbox: &prompts.SuperviseInbox{Item: snap.ID, URL: m.canonicalURL, PRs: prs,
				Title: clip(oneLine(snap.Title), 80), Sender: clip(oneLine(snap.Sender), 40), Count: 1}}
		machine, supervisor := s.resolveFallbackSupervisorConversation(ctx, curTodo)
		if supervisor != "" && s.supervisionAllowed(ctx, g) {
			if err := s.enqueueTodoWake(ctx, g); err != nil {
				s.logf("inbox: persist failed forward for supervision: %v", err)
			} else {
				res.status, res.commitLedger = TodoForwardFallback, true
				res.machineID, res.sessionID = machine, supervisor
			}
		}
	}
	now := time.Now().UTC()

	rec := inboxTodoForwardRecord{
		InboxItemID:  snap.ID,
		TodoID:       curTodo.ID,
		Last:         snap.Last,
		CanonicalURL: m.canonicalURL,
		Status:       res.status,
		MachineID:    res.machineID,
		SessionID:    res.sessionID,
		ClientMsgID:  res.clientMsgID,
		WasResume:    res.wasResume,
		Reason:       res.reason,
		ForwardedAt:  now,
	}

	if res.uncertain {
		// Ambiguous node send outcome: preserve retryable pending state with the same client_msg_id and do not fall back or mark delivered.
		s.recordTodoForwardUncertain(ctx, rec)
		return
	}

	if res.commitLedger {
		if err := s.finishTodoForward(ctx, rec, true); err != nil {
			// Ledger persistence failed: do not mark the Inbox item as delivered so the next pass retries.
			return
		}
	} else {
		// Uncommitted failure (e.g. supervisor delivery was not accepted): release in-flight claim without persisting to ledger.
		_ = s.finishTodoForward(ctx, rec, false)
	}

	// Persist forwarding metadata on the Inbox item without dropping it.
	var w *ledger.Write
	recordAudit := res.commitLedger
	b.Hold()
	if b.Held().Items()[snap.ID] == it {
		unchangedFailure := !res.commitLedger && it.TodoForward != nil &&
			it.TodoForward.TodoID == curTodo.ID &&
			it.TodoForward.Status == res.status &&
			it.TodoForward.Reason == res.reason &&
			it.TodoForward.Last == snap.Last
		if !unchangedFailure {
			w = ledger.BeginWrite(it)
			it.TodoForward = &InboxTodoForward{
				TodoID:       curTodo.ID,
				TodoTitle:    clip(oneLine(curTodo.Title), 120),
				CanonicalURL: m.canonicalURL,
				MatchKind:    m.matchKind,
				Status:       res.status,
				MachineID:    res.machineID,
				SessionID:    res.sessionID,
				Reason:       res.reason,
				ForwardedAt:  now,
				Last:         snap.Last,
			}
			if it.Agent == nil {
				it.Agent = &InboxAgent{State: AgentSkipped}
			}
			if it.Agent.TodoID == "" || res.commitLedger && it.Agent.TaskMatchOf != "" && m.matchKind != todoForwardMatchJudge {
				it.Agent.TodoID = curTodo.ID
				it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = "", false
			}
			if res.status == TodoForwardFailed {
				it.Tier = TierAction
			}
			// Avoid duplicate supervision signal if assistant.inbox_signals is also enabled for this committed delivery.
			if res.commitLedger && it.Agent.TodoID == curTodo.ID && snap.Last != "" {
				it.Agent.SignalUpTo(it.Count, snap.Last)
			}
			b.Settle(w)
			recordAudit = true
		}
	}
	b.Release()
	if w != nil {
		s.saveWrites(ctx, []*ledger.Write{w}, "its deterministic todo forward")
	}
	if res.commitLedger {
		src, title, rawURL, prov := inboxItemLinkMeta(&snap)
		if m.canonicalURL != "" {
			rawURL = m.canonicalURL
		}
		_, _, _, _ = taskapp.PersistGovernedInboxLink(ctx, s.store(), curTodo.ID, snap.ID, src, title,
			rawURL, prov, links.SourceKindForward(), links.AuthorityAutomatic(), links.ConfidenceNone(), now)
	}

	// Append audit entry on the to-do for traceability. A coalesced fallback was already announced by the
	// PR-status channel, so it adds no second feed row (#34981).
	if recordAudit && !res.coalesced {
		s.recordTodoForwardAudit(ctx, &snap, curTodo, m.canonicalURL, res.status, res.machineID, res.sessionID, res.reason)
	}
	// If the task is in reviewNeedsUser and auto-forward delivered to the bound Agent (not already to the supervisor),
	// also emit a non-destructive external-info wake so supervision can evaluate superseding the pending ask (#13112).
	if res.commitLedger && res.status != TodoForwardFallback && needsUserWakeEligible(curTodo) {
		if foreign, err := s.inboxForeignPRChecked(ctx, curTodo, snap.ID, prs); !foreign || err != nil { // unread: its recheck reads them
			s.emitNeedsUserInboxInfo(ctx, curTodo, prompts.SuperviseInbox{Item: snap.ID, Title: clip(oneLine(snap.Title), 80), Sender: clip(oneLine(snap.Sender), 40),
				Preview: clip(oneLine(snap.Preview), 140), Count: max(snap.Count, 1), URL: m.canonicalURL, PRs: prs}, "inbox_forward:"+snap.ID+"@"+snap.Last)
		}
	}
}

func (s *Service) inboxForwardWakeEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || !taskOpen(t) || t.Supervision == nil {
		return prompts.SuperviseEntry{}, false, false
	}
	if err := s.inboxReady(ctx); err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	s.inbox.Hold()
	it := s.inbox.Held().Items()[g.Inbox.Item]
	s.inbox.Release()
	if prs := taskapp.PRKeys(s.inboxItemLinksNow(g.Inbox.Item, g.Inbox.URL, g.Inbox.PRs...)); it == nil {
		return prompts.SuperviseEntry{}, false, false
	} else if foreign, err := s.inboxForeignPRChecked(ctx, t, g.Inbox.Item, prs); foreign || err != nil { // another task's PR: only one this task waits on now holds
		excluded, xerr := s.stagePRExclusions(ctx, t.ID)
		if wait, _ := inboxForwardWait(t); cmp.Or(err, xerr) != nil || !taskapp.WaitsOnPR(wait, it.Kind, prs, excluded) {
			return prompts.SuperviseEntry{}, false, cmp.Or(err, xerr) != nil
		}
	}
	if allowed, err := s.inboxVisibilityModelAllowed(ctx, it); !allowed || err != nil {
		return prompts.SuperviseEntry{}, false, err != nil
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: sigInbox, Detail: g.Detail,
		Link: todoLink(web, t.ID), Quiet: t.Quiet, Inbox: g.Inbox}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

type resolvedBoundAgent struct {
	session proto.Session
	found   bool
	reason  string
}

// resolveLatestBoundAgent resolves the matched open to-do's latest bound Agent (machine + session_id).
// Prefers the latest active live session; if all bound sessions are stopped/offline, returns the latest stopped one.
func (s *Service) resolveLatestBoundAgent(ctx context.Context, t Todo, eligible ...func(proto.Session) bool) resolvedBoundAgent {
	type binding struct {
		agent TodoAgent
		index int
	}
	var active []binding
	for i, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" || a.MachineID == "" || a.SessionID == "" {
			continue
		}
		active = append(active, binding{agent: a, index: i})
	}
	if len(active) == 0 {
		return resolvedBoundAgent{reason: "no bound agent on to-do"}
	}
	// Latest LinkedAt first; break ties by later slice index.
	sort.SliceStable(active, func(i, j int) bool {
		if !active[i].agent.LinkedAt.Equal(active[j].agent.LinkedAt) {
			return active[i].agent.LinkedAt.After(active[j].agent.LinkedAt)
		}
		return active[i].index > active[j].index
	})

	machineCache := map[string][]proto.Session{}
	machineErr := map[string]error{}
	var firstStopped *resolvedBoundAgent
	var lastReason string

	for _, b := range active {
		a := b.agent
		am, ok := s.device(ctx, a.MachineID)
		if !ok || !am.Reachable {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s is offline", a.MachineID)
			}
			continue
		}
		list, cached := machineCache[a.MachineID]
		if !cached {
			var err error
			list, err = s.sessions(ctx, a.MachineID)
			machineCache[a.MachineID], machineErr[a.MachineID] = list, err
		}
		if machineErr[a.MachineID] != nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s unreachable: %v", a.MachineID, machineErr[a.MachineID])
			}
			continue
		}
		var matched *proto.Session
		for i := range list {
			if list[i].SessionID == a.SessionID {
				sess := list[i]
				sess.MachineID = a.MachineID
				matched = &sess
				break
			}
		}
		if matched == nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("bound session %s/%s not found", a.MachineID, short(a.SessionID))
			}
			continue
		}
		if len(eligible) > 0 && !eligible[0](*matched) {
			continue
		}
		stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
		if !stopped {
			return resolvedBoundAgent{session: *matched, found: true}
		}
		if firstStopped == nil {
			firstStopped = &resolvedBoundAgent{session: *matched, found: true}
		}
	}
	if firstStopped != nil {
		return *firstStopped
	}
	if lastReason == "" {
		lastReason = "no usable bound agent"
	}
	return resolvedBoundAgent{reason: lastReason}
}

// deliverInboxForwardToTodo sends, queues, or resumes the bound Agent, falling back to the supervising conversation on definite unavailability.
// When a previous attempt returned an ambiguous (sendUnknown) outcome, pending carries its target and client_msg_id so
// retries go exclusively through the node's idempotent send/resume path without emitting a duplicate supervisor fallback.
func (s *Service) deliverInboxForwardToTodo(ctx context.Context, it *InboxItem, t Todo, canonicalURL, envelope string, pending *inboxTodoForwardRecord) todoForwardDelivery {
	clientMsgID := namedClientID("inbox-todo-forward\n" + it.ID + "\n" + t.ID + "\n" + it.Last)
	if pending != nil && pending.ClientMsgID != "" {
		clientMsgID = pending.ClientMsgID
	}

	if pending != nil && pending.MachineID != "" && pending.SessionID != "" {
		return s.retryUncertainInboxForward(ctx, it, t, canonicalURL, envelope, *pending, clientMsgID)
	}

	if it.Source == inboxPostSource && it.Kind == inboxcontext.DeploymentSkipKind && it.NowKey() != NowDoneMuted {
		delivery, handled := s.forwardDeploymentSkipToWait(ctx, it, t, canonicalURL)
		if handled {
			return delivery
		}
	}

	// An event is evidence for the supervisor to verify, not authorization to restart a parked worker.
	if it.NowKey() == NowDoneMuted || t.Supervision != nil && t.Supervision.parking() != nil {
		var delivery todoForwardDelivery
		if !s.prFeedback.announceDelivered(s.inboxPRObservation(t, canonicalURL), func() bool {
			delivery = s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, reviewParked)
			return delivery.status == TodoForwardFallback
		}) {
			return todoForwardDelivery{
				status:       TodoForwardFallback,
				reason:       "coalesced with the PR-status route",
				commitLedger: true,
				coalesced:    true,
			}
		}
		return delivery
	}

	resolved := s.resolveLatestBoundAgent(ctx, t)
	if !resolved.found {
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, resolved.reason)
	}
	c := resolved.session
	if c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" {
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, "the bound Agent is stopped")
	}

	working := c.Status == proto.StatusWorking || c.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	text, err := s.budgetInboxForward(sctx, c.MachineID, c.SessionID, clientMsgID, it, canonicalURL, envelope)
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}
	}
	params := map[string]any{
		"session_id":    c.SessionID,
		"text":          text,
		"client_msg_id": clientMsgID,
	}
	if err := s.call(sctx, c.MachineID, DeviceSessionSend, params, nil); err != nil {
		if sendUnknown(err) {
			return todoForwardDelivery{
				status:      todoForwardUncertain,
				machineID:   c.MachineID,
				sessionID:   c.SessionID,
				clientMsgID: clientMsgID,
				reason:      clip(oneLine(err.Error()), 240),
				uncertain:   true,
			}
		}
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, clip(oneLine(err.Error()), 240))
	}
	status := TodoForwardSent
	if working {
		status = TodoForwardQueued
	}
	return todoForwardDelivery{
		status:       status,
		machineID:    c.MachineID,
		sessionID:    c.SessionID,
		clientMsgID:  clientMsgID,
		commitLedger: true,
	}
}

// retryUncertainInboxForward resolves a previously ambiguous (sendUnknown) delivery exclusively through the original
// node's idempotent send/resume path using the same client_msg_id, never emitting an independent supervisor fallback.
func (s *Service) retryUncertainInboxForward(ctx context.Context, it *InboxItem, t Todo, canonicalURL, envelope string, pending inboxTodoForwardRecord, clientMsgID string) todoForwardDelivery {
	stayUncertain := func(reason string) todoForwardDelivery {
		return todoForwardDelivery{
			status:      todoForwardUncertain,
			machineID:   pending.MachineID,
			sessionID:   pending.SessionID,
			clientMsgID: clientMsgID,
			wasResume:   pending.WasResume,
			reason:      clip(oneLine(reason), 240),
			uncertain:   true,
		}
	}

	am, ok := s.device(ctx, pending.MachineID)
	if !ok || !am.Reachable {
		return stayUncertain(fmt.Sprintf("awaiting node %s to confirm uncertain delivery", pending.MachineID))
	}
	list, err := s.sessions(ctx, pending.MachineID)
	if err != nil {
		return stayUncertain(fmt.Sprintf("machine %s unreachable during uncertain delivery retry: %v", pending.MachineID, err))
	}
	var matched *proto.Session
	for i := range list {
		if list[i].SessionID == pending.SessionID {
			sess := list[i]
			sess.MachineID = pending.MachineID
			matched = &sess
			break
		}
	}
	if matched == nil {
		return stayUncertain(fmt.Sprintf("bound session %s/%s not listed during uncertain delivery retry", pending.MachineID, short(pending.SessionID)))
	}

	envelope, err = s.budgetInboxForward(ctx, matched.MachineID, matched.SessionID, clientMsgID, it, canonicalURL, envelope)
	if err != nil {
		return stayUncertain(err.Error())
	}
	stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
	if stopped {
		if !pending.WasResume {
			return stayUncertain(fmt.Sprintf("session %s/%s stopped after uncertain send", pending.MachineID, short(pending.SessionID)))
		}
		supervisorSelf := supervisorOf(t)
		if supervisorSelf == "" {
			supervisorSelf = t.Origin
		}
		resumeWhy := fmt.Sprintf("auto-forwarded Inbox event for %s", canonicalURL)
		if err := eventMayResume(*matched); err != nil {
			return stayUncertain(err.Error())
		}
		if err := s.resumeAllowed(ctx, supervisorSelf, am, *matched, resumeWhy, nil, resumeReview{}); err != nil {
			return stayUncertain(err.Error())
		}
		params := map[string]any{
			"session_id":    matched.SessionID,
			"text":          envelope,
			"client_msg_id": clientMsgID,
		}
		if _, err := s.resumeAndSend(ctx, supervisorSelf, am, *matched, params, resumeWhy, envelope, "", nil); err != nil {
			return stayUncertain(err.Error())
		}
		return todoForwardDelivery{
			status:       TodoForwardResumed,
			machineID:    matched.MachineID,
			sessionID:    matched.SessionID,
			clientMsgID:  clientMsgID,
			commitLedger: true,
		}
	}

	working := matched.Status == proto.StatusWorking || matched.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	params := map[string]any{
		"session_id":    matched.SessionID,
		"text":          envelope,
		"client_msg_id": clientMsgID,
	}
	if err := s.call(sctx, matched.MachineID, DeviceSessionSend, params, nil); err != nil {
		return stayUncertain(err.Error())
	}
	status := TodoForwardSent
	if working {
		status = TodoForwardQueued
	}
	return todoForwardDelivery{
		status:       status,
		machineID:    matched.MachineID,
		sessionID:    matched.SessionID,
		clientMsgID:  clientMsgID,
		commitLedger: true,
	}
}

// resolveFallbackSupervisorConversation picks the supervising conversation for a mandatory inbox auto-forward fallback.
// It is controlled strictly by inbox.todo_forward.enabled (never gated by assistant.inbox_signals), remains valid for
// owner-waiting tasks, and routes leader-agent-supervised tasks to the supervising conversation above the leader.
func (s *Service) resolveFallbackSupervisorConversation(ctx context.Context, t Todo) (machineID, convID string) {
	here := s.settings(ctx)
	if here.MachineID == "" {
		return "", ""
	}
	if t.Supervision == nil && t.Origin == "" {
		return "", ""
	}

	var candidates []string
	add := func(id string) {
		if id == "" || slices.Contains(candidates, id) {
			return
		}
		if _, _, isLeaderAgent := parseLeaderRef(id); isLeaderAgent {
			return
		}
		candidates = append(candidates, id)
	}

	if t.Supervision != nil {
		sup := t.Supervision.Supervisor
		if _, _, isLeaderAgent := parseLeaderRef(sup); isLeaderAgent {
			if up, _ := s.supervisorAboveTask(ctx, t); up != "" {
				add(up)
			}
			add(here.Main)
		} else {
			if sup != "" {
				add(sup)
			}
			if sup == "" || sup == here.Main {
				add(s.ownSupervisor(here))
			}
		}
		add(t.Origin)
		add(here.Main)
	} else {
		add(t.Origin)
	}

	// Prefer a currently listed assistant conversation on its authoritative computer.
	for _, id := range candidates {
		m := s.directionMachine(ctx, here, id)
		if c, ok := s.session(ctx, m, id); ok && c.Assistant {
			return cmp.Or(c.MachineID, m), id
		}
	}
	// Otherwise fall back to the first valid supervising conversation (durable queue delivers once it reconnects).
	for _, id := range candidates {
		if id == here.Main || (id != "" && id == here.BackgroundSupervisor) {
			return s.directionMachine(ctx, here, id), id
		}
	}
	if len(candidates) > 0 {
		return s.directionMachine(ctx, here, candidates[0]), candidates[0]
	}
	return "", ""
}

func formatInboxTodoForwardFallbackNotice(it *InboxItem, t Todo, canonicalURL, reason, envelope string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Inbox auto-forward fallback for task %q (%s)\n", clip(oneLine(t.Title), 120), t.ID)
	fmt.Fprintf(&sb, "Canonical URL: %s\n", canonicalURL)
	fmt.Fprintf(&sb, "Fallback reason: %s\n", reason)
	sb.WriteString("Could not deliver this event directly to the bound Agent; please review and decide the next step.\n\n")
	sb.WriteString(envelope)
	return sb.String()
}

func (s *Service) deliverFallbackRelay(ctx context.Context, machineID, convID string, msg relayMsg) (accepted bool, failReason string) {
	c, ok := s.session(ctx, machineID, convID)
	if !ok || c.Starting || s.relayReplacing(convID) || c.Status == proto.StatusWorking || s.relayWaits(convID, msg) {
		n, err := s.queueRelayDurable(convID, msg)
		if err != nil || n == 0 {
			return false, "supervisor queue unavailable"
		}
		s.publish(ctx)
		if ok {
			if c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(machineID, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, machineID, convID)
			}
		}
		return true, ""
	}
	if err := s.tryDirectRelay(ctx, machineID, convID, &msg); err != nil {
		if s.refusedDirect(ctx, machineID, convID, msg, err) {
			return false, "supervisor delivery refused"
		}
		s.logf("inbox: todo forward fallback to %s: %v; queueing", short(convID), err)
		n, qerr := s.queueRelayDurable(convID, msg)
		if qerr != nil || n == 0 {
			return false, "supervisor delivery failed"
		}
		s.publish(ctx)
		s.scheduleQueuedRetry(machineID, convID, err)
		return true, ""
	}
	return true, ""
}

func (s *Service) fallbackInboxForwardToSupervisor(ctx context.Context, it *InboxItem, t Todo, canonicalURL, envelope, reason string) todoForwardDelivery {
	reason = clip(oneLine(reason), 240)
	machineID, convID := s.resolveFallbackSupervisorConversation(ctx, t)
	if machineID == "" || convID == "" {
		return todoForwardDelivery{
			status:       TodoForwardFailed,
			reason:       reason + " (no supervising conversation)",
			commitLedger: false,
		}
	}
	key := namedClientID("inbox-todo-forward-fallback\n" + it.ID + "\n" + t.ID + "\n" + it.Last)
	envelope, err := s.budgetInboxForward(ctx, machineID, convID, key, it, canonicalURL, envelope)
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}
	}
	msg := relayMsg{
		From:      t.ID,
		FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.task_notice_source", i18n.Args{"title": clip(oneLine(t.Title), 60)}),
		Tool:      noticeTool,
		Text:      formatInboxTodoForwardFallbackNotice(it, t, canonicalURL, reason, envelope),
		OnceID:    key,
		At:        time.Now().UTC(),
	}
	accepted, failReason := s.deliverFallbackRelay(ctx, machineID, convID, msg)
	if accepted {
		return todoForwardDelivery{
			status:       TodoForwardFallback,
			machineID:    machineID,
			sessionID:    convID,
			reason:       reason,
			commitLedger: true,
		}
	}
	return todoForwardDelivery{status: TodoForwardFailed, reason: reason + " (" + failReason + ")"}
}

func (s *Service) recordTodoForwardAudit(ctx context.Context, it *InboxItem, t Todo, canonicalURL, status, machineID, sessionID, reason string) {
	conv := supervisorOf(t)
	if conv == "" {
		conv = t.Origin
	}
	summary := fmt.Sprintf("Inbox auto-forward (%s): %s from %s (%s)", status, canonicalURL, oneLine(it.Sender), it.ID)
	if reason != "" {
		summary += " — " + reason
	}
	body := map[string]string{
		"text":                summary,
		"from":                routedFromAssistant,
		"inbox_item":          it.ID,
		"canonical_url":       canonicalURL,
		"todo_forward_status": status,
	}
	if machineID != "" {
		body["machine_id"] = machineID
	}
	if sessionID != "" {
		body["session_id"] = sessionID
	}
	if reason != "" {
		body["reason"] = reason
	}
	if _, err := s.appendFeed(ctx, conv, feedRouted, t.ID, body); err != nil {
		s.logf("task %s: todo forward audit feed: %v", t.ID, err)
	}
}
