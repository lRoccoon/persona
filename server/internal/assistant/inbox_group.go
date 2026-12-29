package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Inbox events (#1680, docs/assistant/inbox.md "Event grouping"). A connector that declares group hands a conversation's new messages
// over as a batch (InboxThing.Group) instead of an item. The hub asks the model which events — inbox items of that
// conversation — the messages belong to: it reads the events (the events tool, its own) and the conversation (the
// connector's tools, group.tool through the hub), at most groupCalls calls, and answers with a title, a summary and a tier for every
// event it touches. The connector writes each event (group.append: one event a call, its meta in and out; the hub never
// reads meta) and the hub stores what comes back with the model's words, triaged_by "model". When the model can't (not
// set up, held, failing, too slow, or an answer that does not hold up) the connector groups the batch by structure
// itself (group.fallback). Newly opened events get its title and rule tier. Appends preserve the event's wording
// and use the tier rules in putEvent.

const (
	groupCalls        = 4                  // call allowances per batch (tools and a possible correction)
	groupOpenMax      = 10                 // open events the events tool lists, independently of done events
	groupDoneMax      = 6                  // recent done events the events tool lists, independently of open events
	groupDoneFor      = 3 * 24 * time.Hour // how long a done event is still listed; keep whole days so DoneDays matches
	groupDoneCountMax = 50                 // 50 is a starting value with no supporting measurements; done non-direct-chat events at or above it are not candidates; direct-chat done events are exempt
	groupConcurrency  = 4                  // batches related at once (the others wait for the next round)
	groupAttempts     = 3                  // tries of one event's append
	groupDMJoinWithin = 2 * time.Hour      // 2 hours is a starting value with no supporting measurements
)

// Bounds, variables for tests.
var (
	groupTimeout     = 2 * time.Minute  // the model's part of one batch, its tool calls included
	groupStepTimeout = 45 * time.Second // one model call
	groupCallTimeout = 30 * time.Second // one call to the connector (a tool, the fallback, an append)
	groupRetryWait   = time.Second      // before an append is tried again (doubling)
)

type InboxGroup = assistantwire.InboxGroup

// inboxGrouping is the batches being related: one conversation at a time (two batches of one conversation would
// write the same event's meta over each other), a batch handed again meanwhile is left alone.
type inboxGrouping struct {
	mu      sync.Mutex
	running map[string]string // connector id + thread → the batch being related
	why     map[string]string // connector id → why its last batch went by rules ("" by the model): logged on change
	wg      sync.WaitGroup
}

var undeclaredGroups sync.Map

// relateBatches starts relating c's batches (things with Group) in the background and returns its other things.
// Batches past groupConcurrency, and those of a conversation being related, wait for the next round: the connector
// hands them again until each of their messages is in an event.
func (s *Service) relateBatches(ctx context.Context, c assistantwire.InboxSource, things []connector.InboxThing) []connector.InboxThing {
	rest, batches := inboxreconcile.PartitionGroupBatches(things)
	if len(batches) == 0 {
		return rest
	}
	if !c.Group {
		if _, logged := undeclaredGroups.LoadOrStore(c.ID, true); !logged {
			s.logf("inbox: %s: hands batches to relate but does not declare group: they are dropped", c.ID)
		}
		return rest
	}
	ctx = context.WithoutCancel(ctx) // the round (a pull to refresh) does not wait for them
	gr := &s.inbox.grouping
	for _, t := range batches {
		if t.Thread == "" || t.Group.Batch == "" || len(t.Group.New) == 0 {
			continue
		}
		key := c.ID + "\x00" + t.Thread
		gr.mu.Lock()
		if gr.running == nil {
			gr.running = map[string]string{}
		}
		if _, busy := gr.running[key]; busy || len(gr.running) >= groupConcurrency {
			gr.mu.Unlock()
			continue
		}
		gr.running[key] = t.Group.Batch
		gr.wg.Add(1)
		gr.mu.Unlock()
		go func() {
			defer func() {
				gr.mu.Lock()
				delete(gr.running, key)
				gr.mu.Unlock()
				gr.wg.Done()
			}()
			s.relateBatch(ctx, c, t)
		}()
	}
	return rest
}

// groupEvent is an event as the events tool lists it, and as the model's answer may name it.
type groupEvent struct {
	ID      string          `json:"id"`
	Title   string          `json:"title"`
	Summary string          `json:"summary,omitempty"`
	Tier    string          `json:"tier,omitempty"`
	Version string          `json:"version"`
	Done    bool            `json:"done"`
	Meta    json.RawMessage `json:"meta"`
}

// groupPlan is which messages go to which event, and what each event is: the model's, or the connector's fallback.
type groupPlan struct {
	model              bool
	fallbackCandidates []string // the exact candidate ids supplied to group.fallback; empty on a model plan
	events             []plannedEvent
}

// plannedEvent is one event a batch touches: an existing one or a new one (which may continue a done one).
type plannedEvent struct {
	unpublished  map[string]*InboxItem // local to one group write, independent of a concurrent source round
	existing     string                // the event's id; "" a new one
	messages     []string
	continues    string
	reopen       *bool // nil means true for a done event; ignored for open and new events
	twinDisabled bool  // writeGroup snapshots the AI-twin switch before taking b.mu
	dmJoined     bool  // at least one fallback-new entry was rewritten into this existing event
	dmAssigned   bool  // an ordinary assignment to the same target also contributes the appended thing's rule floor
	// The highest explicit rule tier among those rewritten entries. ruleFloorDefault records that at least one had no
	// explicit tier and still needs putEvent's fallback-new default; dmJoined distinguishes them from an ordinary append.
	ruleFloor        string
	ruleFloorDefault bool
	// The model's words for it; under the fallback only a new one's title and rule tier (the connector's).
	title, summary, tier, reason string
	responseTier                 assistantwire.InboxResponseTier
	urgent                       bool
	// settled: the model says this batch closed the open event (SettledReplied, SettledOver; inbox_settle.go).
	settled string
}

// relateBatch relates one batch: by the model, else by the connector's fallback; then has each event written.
func (s *Service) relateBatch(ctx context.Context, c assistantwire.InboxSource, t connector.InboxThing) {
	fullCfg, allowed := s.inboxVisibilityBatchAllowed(ctx, c.ID, t)
	if !allowed {
		s.noteGroupWhy(c.ID, "chat visibility or its configuration withheld this batch before any model or connector read")
		return
	}
	events := s.groupEventsWithVisibility(c.ID, t.Thread, "", fullCfg.Visibility)
	plan, why := (*groupPlan)(nil), "grouping by the model is switched off in Settings › Models"
	scoped, off := s.externalGroupingConfigured(ctx, c, t), s.models().PurposeDisabled(ctx, assistantwire.PurposeInboxTriageGroup)
	if scoped {
		why = "scoped external routing uses structural grouping"
	} else if !off {
		plan, why = s.askGroup(ctx, c, t, events)
	}
	if plan == nil {
		var err error
		plan, err = s.fallbackGroup(ctx, c, t, events)
		if (scoped || off) && errors.Is(err, errNoFallback) { // no model to wait for: the batch is one event
			plan = &groupPlan{events: []plannedEvent{{messages: t.Group.New, title: t.Title}}}
			err = nil
		}
		if err != nil {
			if errors.Is(err, errNoFallback) { // the batch waits for the model, as an inbox item without a fallback does
				s.noteGroupWhy(c.ID, why+"; no fallback: waiting for the model")
				return
			}
			s.logf("inbox: %s: batch %s: not related (%s), and its fallback failed: %v", c.ID, t.Group.Batch, why, err)
			return
		}
	}
	s.noteGroupWhy(c.ID, why)
	s.inbox.pace.Related(c.ID, t.Thread, t.Last, !s.writeGroup(ctx, c, t, plan) && why == "") // the model read t once its events are written
}

// errNoFallback: the connector has no group.fallback (it answered an unknown method).
var errNoFallback = errors.New("no group.fallback")

// unsupported says whether a connector answered that it has no such method.
func unsupported(err error) bool { return callerror.Unsupported(err) }

// noteGroupWhy logs when a connector's batches start going by rules (or why changes), and when the model is back.
func (s *Service) noteGroupWhy(id, why string) {
	gr := &s.inbox.grouping
	gr.mu.Lock()
	if gr.why == nil {
		gr.why = map[string]string{}
	}
	prev, seen := gr.why[id]
	gr.why[id] = why
	gr.mu.Unlock()
	switch {
	case why != "" && why != prev:
		s.logf("inbox: %s: relating by the connector's rules: %s", id, why)
	case why == "" && seen && prev != "":
		s.logf("inbox: %s: relating by the model again", id)
	}
}

// groupEvents are the events of a conversation as the events tool answers: at most groupOpenMax open ones, then at
// most groupDoneMax done ones within groupDoneFor that are not noise. Non-direct-chat done events also have fewer than
// groupDoneCountMax messages; direct-chat done events have no message-count cap. Each group is newest first and has its
// own quota; query keeps those whose title, summary or meta has it before either cap. Hidden members of merged rows are
// never candidates.
func (s *Service) groupEvents(connectorID, thread, query string) []groupEvent {
	return s.groupEventsWithVisibility(connectorID, thread, query, nil)
}

// groupEventsWithVisibility keeps persistently quarantined rows out of every caller, and also applies the fresh
// configuration snapshot used to authorize a pre-admission batch. The old wrapper retains the legacy signature.
func (s *Service) groupEventsWithVisibility(connectorID, thread, query string, visibility *assistantwire.InboxVisibilityConfig) []groupEvent {
	b := &s.inbox
	b.Hold()
	defer b.Release()
	selected := inboxreconcile.SelectGroupEventCandidates(b.Held().Items(), query, time.Now().Add(-groupDoneFor), TierNoise, KindDM, groupDoneCountMax, groupOpenMax, groupDoneMax,
		func(it *InboxItem) (bool, *time.Time, string, string, int, string) {
			ok := it.Group != nil && it.Group.Connector == connectorID && sameConversation(it.Group.Thread, thread) && it.MergedInto == "" && !b.VisibilityWithMembersExcludedLocked(it, visibility)
			return ok, it.DoneAt, it.Tier, it.Kind, it.Count, it.Title + "\n" + it.Summary + "\n" + string(it.Meta)
		}, ledger.NewerItem)
	out := make([]groupEvent, 0, len(selected))
	for _, it := range selected {
		out = append(out, groupEvent{ID: it.ID, Title: it.Title, Summary: it.Summary, Tier: it.Tier, Version: record.VersionOf(it), Done: it.DoneAt != nil, Meta: it.Meta})
	}
	return out
}

func sameConversation(event, thread string) bool {
	return inboxreconcile.SameConversation(event, thread)
}

type groupAssign struct {
	Message string `json:"message"`
	Event   string `json:"event"`
}
type groupEventDesc struct {
	Event        string `json:"event"`
	Title        string `json:"title"`
	Summary      string `json:"summary"`
	Tier         string `json:"tier"`
	ResponseTier string `json:"response_tier"`
	Reason       string `json:"reason"`
	Urgent       bool   `json:"urgent"`
	Reopen       *bool  `json:"reopen"`
	Continues    string `json:"continues"`
	Settled      any    `json:"settled"` // "replied" | "over"; anything else (false, null…) is ignored
}

// groupAnswer is one model reply: a tool call, or the answer.
type groupAnswer struct {
	Tool   string           `json:"tool"`
	Args   json.RawMessage  `json:"args"`
	Assign []groupAssign    `json:"assign"`
	Events []groupEventDesc `json:"events"`
}

// askGroup has the model relate the batch, calling tools at most groupCalls times, within groupTimeout. One invalid
// answer is handed back for correction, consuming one of those call allowances without adding a tool call. nil and why
// when the model can't or its answer still does not hold up (the fallback then groups it).
func (s *Service) askGroup(ctx context.Context, c assistantwire.InboxSource, t connector.InboxThing, events []groupEvent) (*groupPlan, string) {
	ctx, cancel := context.WithTimeout(ctx, groupTimeout)
	defer cancel()
	rules := strings.TrimSpace(t.Rules)
	if rules == "" {
		rules = s.inboxConfig(ctx).Rules
	}
	hello := s.hello(ctx)
	system := prompts.RenderInboxGroup(prompts.InboxGroup{Owner: hello.Owner, Aliases: s.settings(ctx).OwnerAliases, MetaDescription: strings.TrimSpace(c.MetaDescription),
		Rules: rules, MaxCalls: groupCalls, NewMax: inboxreconcile.GroupNewMax, OpenMax: groupOpenMax, DoneMax: groupDoneMax,
		DoneDays: int(groupDoneFor / (24 * time.Hour)), Language: answerLanguage(hello.Locale)})
	seen := map[string]groupEvent{} // every event the model was shown: the only ones its answer may name
	for _, e := range events {
		seen[e.ID] = e
	}
	in := prompts.InboxGroupInput{Language: answerLanguage(hello.Locale), Thread: t.Thread, New: t.Group.New, Context: t.Context, Events: jsonText(events)}
	if t.Kind == KindDM || t.Kind == KindBot { // a person or a bot on the other side: the batch's lines don't say which
		in.Kind = s.inbox.kindWords(c.ID, t.Kind)
	}
	budget := inboxreconcile.GroupOutputBudget(len(t.Group.New), len(events))
	model := s.models().PurposeModelFor(assistantwire.PurposeInboxTriageGroup, "inbox_group")
	retried := false
	for {
		in.Left = groupCalls - len(in.Calls)
		if retried {
			in.Left-- // the correction spends an allowance, but is not a tool call in Calls
		}
		var out groupAnswer
		sctx, scancel := context.WithTimeout(ctx, groupStepTimeout)
		input := prompts.RenderInboxGroupInput(in)
		in.Problem = "" // a correction is shown on the immediately following request only
		err := model.JSONMax(sctx, system, input, budget, &out)
		scancel()
		paused, _ := modelPaused(err)
		var problem error
		why := "模型出错："
		switch {
		case modelUnconfigured(err):
			return nil, "没有配置分拣模型"
		case paused:
			return nil, "模型暂时不可用：" + err.Error()
		case err != nil && inboxreconcile.GroupJSONProblem(err, ai.ErrNoObject, ai.ErrUnterminated, ai.ErrTruncated):
			problem = err
		case err != nil:
			return nil, why + err.Error()
		case out.Tool == "":
			plan, checkErr := checkGroupAnswer(out, t.Group.New, seen)
			if checkErr == nil {
				return plan, ""
			}
			problem, why = checkErr, "模型的结果不合格："
		case in.Left == 0:
			return nil, fmt.Sprintf("模型查了 %d 次还要查", len(in.Calls))
		}
		if problem != nil {
			if retried {
				return nil, "模型重问后仍不合格：" + problem.Error()
			}
			if in.Left == 0 {
				return nil, why + problem.Error()
			}
			retried = true
			in.Problem = problem.Error()
			continue
		}
		result := s.groupTool(ctx, c.ID, t.Thread, out.Tool, out.Args, seen)
		in.Calls = append(in.Calls, prompts.InboxGroupCall{Tool: out.Tool, Args: inboxreconcile.ArgsText(out.Args), Result: result})
	}
}

// groupTool runs one tool for the model: events here, the conversation's through the connector (at the hub). A
// failure is the tool's answer ({"error": …}), the call counted.
func (s *Service) groupTool(ctx context.Context, connectorID, thread, name string, args json.RawMessage, seen map[string]groupEvent) string {
	fullCfg, configErr := s.inboxConfigFresh(ctx)
	if configErr != nil {
		return jsonText(map[string]string{"error": "Inbox visibility configuration is unavailable; no conversation read was performed"})
	}
	switch name {
	case "events":
		var a struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(args, &a)
		events := s.groupEventsWithVisibility(connectorID, thread, a.Query, fullCfg.Visibility)
		for _, e := range events {
			seen[e.ID] = e
		}
		return jsonText(events)
	case connector.GroupMessagesBefore, connector.GroupMessagesAround, connector.GroupSearch:
		if inboxVisibilityThingItem(connectorID, connector.InboxThing{Thread: thread}).IsVisibilityExcluded(fullCfg.Visibility) {
			return jsonText(map[string]string{"error": "This chat is excluded from AI conversation reads"})
		}
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage(`{}`)
		}
		cctx, cancel := context.WithTimeout(ctx, groupCallTimeout)
		defer cancel()
		var res struct {
			Result string `json:"result"`
		}
		err := s.appCall(cctx, AppInbox, inboxGroupTool, map[string]any{"source": connectorID,
			"call": connector.GroupToolCall{Thread: thread, Name: name, Args: args}}, &res)
		if unsupported(err) {
			return jsonText(map[string]string{"error": "这个工具用不了：连接器没有它，别再调，用已有的信息判断"})
		}
		if err != nil {
			return jsonText(map[string]string{"error": err.Error()})
		}
		return res.Result
	}
	return jsonText(map[string]string{"error": "没有这个工具：" + name})
}

// checkGroupAnswer holds the model's answer to the rules: every new message in exactly one event; an existing event
// only one it was shown, whether open or done; a new one (new:<n>) may continue a done one it was shown; every event
// used described, with a known tier and a title. Reopen is retained only for an event shown done. The prompt's
// new-event limit is guidance, not a validation failure.
func checkGroupAnswer(out groupAnswer, fresh []string, seen map[string]groupEvent) (*groupPlan, error) {
	events, err := inboxreconcile.ValidateGroupAnswer(fresh, out.Assign,
		func(a groupAssign) (string, string) { return a.Message, a.Event },
		out.Events, func(d groupEventDesc) string { return d.Event },
		seen, func(s groupEvent) bool { return s.Done },
		func(ev string, msgs []string, d groupEventDesc, isNew bool, s groupEvent, _ bool) (plannedEvent, error) {
			if !connector.Tier(d.Tier).Known() {
				return plannedEvent{}, fmt.Errorf("事件 %q 的分级 %q 不对", ev, d.Tier)
			}
			if strings.TrimSpace(d.Title) == "" {
				return plannedEvent{}, fmt.Errorf("事件 %q 没有标题", ev)
			}
			pe := plannedEvent{messages: msgs, title: d.Title, summary: d.Summary, tier: d.Tier, reason: d.Reason,
				responseTier: inboxautoagent.NormalizeResponseTier(d.ResponseTier), urgent: d.Urgent && d.Tier == TierAction}
			if isNew {
				if d.Continues != "" {
					if cs, ok := seen[d.Continues]; !ok || !cs.Done {
						return plannedEvent{}, fmt.Errorf("事件 %q 接着的 %q 不是查到的已处理的事", ev, d.Continues)
					}
					pe.continues = d.Continues
				}
			} else {
				if s.Done {
					pe.reopen = d.Reopen
				}
				pe.existing = ev
			}
			if how, _ := d.Settled.(string); (how == SettledReplied || how == SettledOver) && d.Tier != TierAction && pe.existing != "" && !s.Done {
				pe.settled = how
			}
			return pe, nil
		})
	if err != nil {
		return nil, err
	}
	return &groupPlan{model: true, events: events}, nil
}

// fallbackGroup has the connector group the batch by structure, with the same events the model would have seen,
// and holds its answer to the same rules (each new message once; an existing event a listed one, open or done).
func (s *Service) fallbackGroup(ctx context.Context, c assistantwire.InboxSource, t connector.InboxThing, events []groupEvent) (*groupPlan, error) {
	listed := map[string]bool{}
	candidateIDs := make([]string, 0, len(events))
	in := connector.GroupFallback{Thread: t.Thread, Batch: t.Group.Batch, Events: []connector.GroupEvent{}}
	for _, e := range events {
		listed[e.ID] = true
		candidateIDs = append(candidateIDs, e.ID)
		in.Events = append(in.Events, connector.GroupEvent{ID: e.ID, Meta: e.Meta, Done: e.Done})
	}
	cctx, cancel := context.WithTimeout(ctx, groupCallTimeout)
	defer cancel()
	var res connector.GroupFallbackResult
	err := s.appCall(cctx, AppInbox, inboxGroupFallback, map[string]any{"source": c.ID, "fallback": in}, &res)
	if unsupported(err) {
		return nil, errNoFallback
	}
	if err != nil {
		return nil, err
	}
	planned, err := inboxreconcile.ValidateFallbackGroup(t.Group.New, listed, res.Assign,
		func(a connector.GroupAssign) (string, string) { return a.Message, a.Event },
		res.New, func(n connector.GroupNew) (string, []string) { return n.Key, n.Messages },
		func(ev string) plannedEvent { return plannedEvent{existing: ev} },
		func(dst *plannedEvent, msg string) { dst.messages = append(dst.messages, msg) },
		func(n connector.GroupNew) plannedEvent {
			pe := plannedEvent{messages: n.Messages, title: n.Title}
			if n.RuleTier.Known() {
				pe.tier = string(n.RuleTier)
			}
			return pe
		})
	if err != nil {
		return nil, err
	}
	return &groupPlan{fallbackCandidates: candidateIDs, events: planned}, nil
}

// writeGroup writes each event of the plan and keeps it: through the connector when it keeps the events' meta (w; an
// event that failed is tried again, alone), else composed here from the batch, without meta. An existing event takes
// the append with its current meta whether it is open or done; only one that no longer exists gets a new event that
// continues it instead. It says whether an event could not be written (the model's word on it is lost).
func (s *Service) writeGroup(ctx context.Context, c assistantwire.InboxSource, t connector.InboxThing, plan *groupPlan) (failed bool) {
	s.inbox.SyncRuleVisibility(ctx)
	twinDisabled := !s.inboxConfig(ctx).Agent.Enabled // read before taking b.mu below
	b := &s.inbox
	b.Hold()
	b.joinDMFallback(c.ID, t, plan)
	b.foldNoise(c.ID, t.Thread, plan)
	b.Release()
	var saved []*InboxItem
	pending := map[string]*InboxItem{}
	for _, e := range plan.events {
		e.unpublished = pending
		a := connector.GroupAppend{Thread: t.Thread, Messages: e.messages, Continues: e.continues}
		if e.existing != "" {
			b.Hold()
			if cur := b.Held().Items()[e.existing]; cur != nil {
				a.Event, a.Meta = cur.ID, cur.Meta
			} else {
				a.Continues = e.existing
			}
			b.Release()
		}
		var thing connector.InboxThing
		var err error
		if c.Meta {
			thing, err = s.appendEvent(ctx, c.ID, a)
		} else {
			thing = s.composeEvent(c.ID, t, a)
		}
		if err != nil {
			s.logf("inbox: %s: batch %s: writing %s: %v", c.ID, t.Group.Batch, inboxreconcile.OrNewEvent(a.Event), err)
			failed = true
			continue
		}
		e.continues = a.Continues // a done event's follow-up continues it (above)
		e.twinDisabled = twinDisabled
		if it := s.putEvent(c, t.Thread, e, thing, plan.model); it != nil && !containsItem(saved, it) {
			saved = append(saved, it)
		}
	}
	// No rollback here (#4366): the batch is spent once its events are written (a connector with meta stops sending
	// what group.append took, and a repeated batch is related once), so an undone event would never come back and an
	// existing one would hand the connector stale meta. Memory keeps the events; the row catches up at their next save.
	rc := s.entityReconContext(ctx)
	b.Hold()
	now := time.Now()
	saved = b.FollowMerged(saved, now)
	savedIDs := make(map[string]bool, len(saved))
	for _, it := range saved {
		savedIDs[it.ID] = true
	}
	saved = b.reconcileExternalEntityStateItemsLocked(saved, savedIDs, now, false, rc)
	if rc.ok {
		ti := inboxVisibilityThingItem(c.ID, t)
		if ti.Lark == nil {
			for _, it := range saved {
				if it.Lark != nil {
					ti.Lark = it.Lark
					break
				}
			}
		}
		setInboxExternalPath(ti, c.Via, t)
		if ref, st, ok := inboxview.ExtractTerminalEntityState(ti.ExternalPath, t.ThreadState, t.Tags); ok &&
			rc.providerAllowed != nil && rc.providerAllowed(c.ID) && !ti.IsVisibilityExcluded(rc.visCfg) && b.MutedByLocked(ti) == nil {
			extra, _ := b.reconcileExternalEntityStateLocked(savedIDs, ref, st, now, false, rc, nil)
			for _, x := range extra {
				if !containsItem(saved, x) {
					saved = append(saved, x)
				}
			}
		}
	}
	b.Release()
	s.prepareExternalInbox(ctx, saved)
	b.Hold()
	for id, it := range pending {
		if !b.Has(id) {
			b.Publish(id, it)
		}
	}
	b.Release()
	for id := range s.saveInbox(ctx, saved) {
		s.logf("inbox: %s: event %s could not be saved; it stays in memory until its next save", c.ID, id)
	}
	if len(saved) > 0 {
		s.handInbox(ctx) // a new "Needs you" may be the AI twin's
	}
	return failed
}

// appendEvent is one group.append (at the hub), tried groupAttempts times; an answer without an id is a failure. The
// tries carry one append id: one whose answer was lost on the way (the plugin wrote it) is answered by the hub from
// what the plugin said, not written again.
func (s *Service) appendEvent(ctx context.Context, source string, a connector.GroupAppend) (connector.InboxThing, error) {
	raw, _ := json.Marshal(a)
	appendID := namedClientID("append\n" + source + "\n" + string(raw))
	var err error
	wait := groupRetryWait
	for try := range groupAttempts {
		if try > 0 {
			select {
			case <-ctx.Done():
				return connector.InboxThing{}, ctx.Err()
			case <-time.After(wait):
			}
			wait *= 2
		}
		cctx, cancel := context.WithTimeout(ctx, groupCallTimeout)
		var res struct {
			Thing connector.InboxThing `json:"thing"`
		}
		err = s.appCall(cctx, AppInbox, inboxGroupAppend, map[string]any{"source": source, "append": a, "append_id": appendID}, &res)
		cancel()
		thing := res.Thing
		if err == nil && thing.ID == "" {
			err = errors.New("the answer has no id")
		}
		if err == nil {
			return thing, nil
		}
	}
	return connector.InboxThing{}, err
}

// keepsWords protects the user's wording, merged wording and a processing conversation's current summary.
func keepsWords(it *InboxItem) bool {
	a := it.Agent
	return it.TitleBy == TitleByUser || it.TitleBy == TitleByMerged || it.TitleBy == TitleByAssistant &&
		(it.HandlesNewMessages() || a != nil && a.SessionID != "" && a.Of == it.Last)
}

// putEvent keeps an event the connector wrote (or the hub composed), under the item's id: the model's title, summary
// and tier, or under the fallback a new event's title and rule tier with "By rule". Fallback messages joining an
// existing event leave its title, summary, urgency and triager unchanged and never lower its tier. The batch's rule
// floor may raise it, except that noise stays noise and a processing conversation keeps deciding its event's tier;
// only an actual rise replaces the reason with "By rule".
// A done existing event reopens by default; reopen:false or a matching mute keeps it done while its messages advance.
// An open event's fallback append can still need a fresh summary. Its count is the hub's (extra.count is not read
// for an event) and its start is set when it is made. An answer at the version the item has already is a repeat:
// nothing is stored or announced again (nil).
func (s *Service) putEvent(c assistantwire.InboxSource, thread string, e plannedEvent, thing connector.InboxThing, byModel bool) *InboxItem {
	b := &s.inbox
	b.Hold()
	defer b.Release()
	it := b.Held().Items()[thing.ID]
	if it == nil {
		it = e.unpublished[thing.ID]
	}
	if it != nil && it.HoldsLast(thing.Last) {
		return nil
	}
	wasDone := it != nil && it.DoneAt != nil
	var prev inboxSeen
	if it != nil {
		prev = seenOf(it)
	}
	if it == nil {
		it = &InboxItem{ID: thing.ID, Source: c.ID, Account: c.ID, AccountName: c.Name, StartedAt: thing.At}
		if x := thing.Extra; x != nil {
			if x.Source != "" {
				it.Source = x.Source
			}
			it.Account, it.AccountName = x.Account, x.AccountName
			if !x.StartedAt.IsZero() {
				it.StartedAt = x.StartedAt
			}
		}
	}
	count, started, title := it.Count, it.StartedAt, it.Title
	doneAt, doneBy := it.DoneAt, it.DoneBy
	triagedAt, triageRev := it.TriagedAt, it.TriageRev
	summary, tier, reason, triagedBy, urgent, responseTier := it.Summary, it.Tier, it.Reason, it.TriagedBy, it.Urgent, it.ResponseTier
	if thing.Extra != nil {
		fillMigrated(it, thing)
	} else {
		thing.Tier = connector.Tier(eventRuleTier(thing)) // the rule tier, not a decision: set below
		fillConnectorItem(it, thing)
	}
	// The event id belongs to the grouping. The original thread names its source.
	sourceThing := thing
	sourceThing.Thread = thread
	b.setConnectorExternalPath(it, sourceThing)
	// The hub assigns the messages, so it keeps the count (the connector's meta may hold only the newest ones): the
	// event had count, it takes these. Its start is set once, when it is made.
	it.Count, it.StartedAt = count+len(e.messages), started
	m := b.MutedByLocked(it)
	reopened := wasDone && (e.reopen == nil || *e.reopen) && m == nil
	keepDone := wasDone && !reopened
	it.Meta, it.Group = thing.Meta, &InboxGroup{Connector: c.ID, Thread: thread}
	if !keepDone {
		it.Read = false
	}
	// A composed event can share its batch cursor with another event. Use
	// its own most recent message as the receipt's source identity.
	b.noteReceived(it, prev, nil, e.messages[max(0, len(e.messages)-1):]...)
	if reopened {
		it.RetireTurn(false)
		it.DoneAt, it.DoneBy = nil, ""
		b.ChainAdd(it, InboxChainEntry{Kind: ChainReopened, Via: it.Source,
			Text: i18n.T(b.UserLang(), "assistant-inbox_chain.reopened")})
	}
	tierBefore := it.Tier
	owned := it.HandlesNewMessages()
	fallbackFloorRaised := false
	raiseFallbackFloor := func() {
		if floor, raised := inboxreconcile.ComputeFallbackFloorTier(tier, TierNoise, eventRuleTier(thing),
			owned, it.Handled(), e.dmJoined, e.dmAssigned, e.ruleFloorDefault, e.ruleFloor,
			func() string { return b.fallbackEventTier(thing, it) }, higherTier); raised {
			it.Tier, it.Reason, it.ResponseTier = floor, b.byRules(), ""
			fallbackFloorRaised = true
		}
	}
	switch {
	case keepDone:
		// A wrap-up-only update advances the messages without retriaging or reopening the event. A fallback append still
		// takes its rule floor, including when a mute keeps the target done; a model closeout has no rule floor.
		it.Title, it.Summary, it.Tier, it.Reason, it.TriagedBy = title, summary, tier, reason, triagedBy
		it.Urgent, it.ResponseTier = urgent, responseTier
		it.DoneAt, it.DoneBy = doneAt, doneBy
		tierBefore = tier
		if !byModel {
			raiseFallbackFloor()
		}
	case prev.last != "" && owned && !reopened:
		// Messages that join an event being handled follow it: its tier, words and urgency stay, even for a rewritten
		// direct-chat join; its processing conversation decides (inbox_handle.go). A reopen bypasses this branch so a
		// model reopen takes the model's triage; raiseFallbackFloor keeps a fallback reopen's handled triage unchanged.
		it.Title, it.Summary, it.Tier, it.Reason = title, summary, tier, reason
		it.TriagedBy = cmp.Or(it.TriagedBy, "model")
		it.Urgent, it.ResponseTier = urgent, responseTier
		tierBefore = tier // The fill's provisional rule tier is not a triage change.
	case byModel:
		if !keepsWords(it) {
			summary = clip(oneLine(e.summary), 80)
			if it.TitleBy != TitleByAssistant {
				title, it.TitleBy = clip(oneLine(e.title), 40), TitleByModel
			}
		}
		it.Title, it.Summary = title, summary
		it.Tier, it.Reason, it.TriagedBy = e.tier, clip(oneLine(e.reason), 30), "model"
		it.Urgent = e.urgent && e.tier == TierAction
		it.ResponseTier = inboxautoagent.ResolveTriageResponseTier(it.Tier, string(e.responseTier), it.Title, it.Summary, it.Preview, it.Context, it.Doc != nil, it.Mail != nil, it.Moment != nil)
		it.TriageRev = inboxTriageRev // decided now; a fallback append keeps the tier it had, and that tier's criteria
	case prev.last != "":
		// The fallback adds messages to an existing event; its structural title is only for new events. The saved tier,
		// not the fill's provisional rule tier, is the original against which this batch's floor may raise it.
		it.Title, it.Summary, it.Tier, it.Reason, it.TriagedBy = title, summary, tier, reason, triagedBy
		it.Urgent, it.ResponseTier = urgent, responseTier
		tierBefore = tier
		raiseFallbackFloor()
	default:
		tier := e.tier
		if tier == "" {
			tier = b.fallbackEventTier(thing, it)
		}
		if t := inboxreconcile.FallbackEventTitle(e.title, it.Where); t != "" {
			it.Title = t
		}
		it.Summary, it.Tier, it.Reason, it.TriagedBy, it.TitleBy, it.ResponseTier = "", tier, b.byRules(), "rules", TitleByRules, ""
		it.TriageRev = inboxTriageRev
	}
	policyChanged := false
	if !keepDone && !owned && (byModel || !it.Handled()) {
		policyChanged = b.ApplyPolicyTierLocked(it)
	}
	it.TriagedAt, it.RuleOf = it.Last, ""
	switch {
	case fallbackFloorRaised && !policyChanged && higherTier(tierBefore, it.Tier) != tierBefore:
		// Only an actual final rise from this batch's fallback rule floor bypasses noteTriaged's same-text dedup: a
		// conversation may since have concluded at a lower tier, making this a new decision despite the earlier text.
		b.ChainAdd(it, record.TriagedEntry(b.UserLang(), it))
	case !keepDone && (tierBefore != it.Tier || prev.last == ""):
		b.NoteTierLocked(it)
	}
	if e.continues != "" && e.continues != it.ID {
		b.OfferParent(it, &InboxParent{Kind: ParentInbox, ID: e.continues, By: ParentByContinues})
	}
	b.OfferParent(it, thingParent(thing))
	now := time.Now()
	if reopened && it.Agent != nil {
		// A close note belongs to the filing that just ended, not to the conversation's new turn.
		it.Agent.Pending = slices.DeleteFunc(it.Agent.Pending, func(n inboxNote) bool { return n.Name == prompts.NoteClosed })
		if inboxreconcile.ShouldReopenIntoLooking(e.twinDisabled, b.PolicyTwinLocked(it) == TwinNever, it.Source, it.Kind,
			it.Agent.SessionID, it.Context, it.ExternallyRouted(), it.VisibilityExcluded, it.Agent.Of, it.Last) {
			it.Agent.StartedAt, it.Agent.Back = nil, ""
			it.SetHandling(HandlingLooking, "", now)
		}
	}
	if m != nil && it.Open() {
		b.FileMutedLocked(it, now, m.Name)
	}
	if byModel && e.settled != "" && !keepDone && it.Open() && it.Tier != TierAction && !owned && record.CurrentSuggestion(it) == nil {
		b.settleItem(it, e.settled, clip(oneLine(e.reason), 30), "", "", now)
	}
	it.GroupSummaryPending = !byModel && prev.last != "" && it.Open() && !it.HandlesNewMessages() && it.Context != ""
	if it.GroupSummaryPending {
		it.TriagedAt, it.TriageRev, it.RuleOf = triagedAt, triageRev, it.Last
	}
	if e.unpublished != nil && it.CheckingRoute() && !it.Urgent && b.Held().Items()[it.ID] == nil {
		e.unpublished[it.ID] = it
	} else {
		b.Publish(it.ID, it)
	}
	return it
}

// joinDMFallback rewrites fallback-new entries in a direct chat into the most recently active supplied candidate.
// UpdatedAt is the latest message activity, never the handling clock. Under b.mu, before foldNoise.
func (b *inboxBook) joinDMFallback(connectorID string, t connector.InboxThing, plan *groupPlan) {
	if plan.model || len(plan.fallbackCandidates) == 0 || !slices.ContainsFunc(plan.events, func(e plannedEvent) bool { return e.existing == "" }) {
		return
	}
	target, ok := inboxreconcile.PickDMFallbackTarget(plan.fallbackCandidates, nil, t.Kind == KindDM, time.Now().Add(-groupDMJoinWithin),
		func(id string) (*InboxItem, bool, bool, time.Time) {
			it := b.Held().Items()[id]
			if it == nil {
				return nil, false, false, time.Time{}
			}
			return it, it.Group != nil && it.Group.Connector == connectorID && sameConversation(it.Group.Thread, t.Thread), it.Kind == KindDM, it.UpdatedAt
		}, ledger.NewerItem)
	if !ok {
		return
	}
	plan.events = inboxreconcile.JoinDMFallbackEvents(plan.events, target.ID,
		func(e *plannedEvent) string { return e.existing },
		func(e *plannedEvent, id string) { e.existing = id },
		func(dst, src *plannedEvent) { dst.messages = append(dst.messages, src.messages...) },
		func(dst, src *plannedEvent) {
			if src.tier == "" {
				dst.ruleFloorDefault = true
			} else {
				dst.ruleFloor = higherTier(dst.ruleFloor, src.tier)
			}
		},
		func(dst *plannedEvent) { dst.dmAssigned = true },
		func(dst *plannedEvent) {
			dst.continues, dst.reopen = "", nil
			dst.title, dst.summary, dst.tier, dst.reason, dst.responseTier, dst.urgent, dst.dmJoined = "", "", "", "", "", false, true
		})
}

func (b *inboxBook) foldNoise(connectorID, thread string, plan *groupPlan) {
	openID := ""
	var open *InboxItem
	for _, it := range b.Held().Items() {
		if it.Group != nil && it.Group.Connector == connectorID && it.Group.Thread == thread && it.Open() && it.Tier == TierNoise &&
			(open == nil || ledger.NewerItem(it, open)) {
			open, openID = it, it.ID
		}
	}
	plan.events = inboxreconcile.FoldNoiseEvents(plan.events, openID, TierNoise,
		func(e *plannedEvent) string { return e.existing },
		func(e *plannedEvent, id string) { e.existing = id },
		func(e *plannedEvent) { e.continues = "" },
		func(e *plannedEvent) string { return e.tier },
		func(e *plannedEvent) (string, bool) {
			if e.existing != "" {
				if it := b.Held().Items()[e.existing]; it != nil {
					if e.dmJoined || !it.Open() || e.settled != "" {
						return "", true
					}
					return it.Tier, false
				}
			}
			return "", false
		},
		func(dst, src *plannedEvent) { dst.messages = append(dst.messages, src.messages...) })
}

func eventRuleTier(t connector.InboxThing) string { return inboxreconcile.EventRuleTier(t) }

func (b *inboxBook) fallbackEventTier(thing connector.InboxThing, it *InboxItem) string {
	return inboxreconcile.FallbackEventTier(thing, b.ruleTier(it), TierFYI)
}

func higherTier(a, b string) string { return inboxreconcile.HigherTier(a, b, tierRank) }
func jsonText(v any) string         { return inboxreconcile.JSONText(v) }

// Events of a connector that groups but keeps no meta (capability group without meta): the inbox writes them itself,
// from the batch, with no call to the connector and no meta.

// composeEvent is one event of the plan as the hub writes it. A new one gets an id of its own, stable for it (the
// connector, the conversation, its first message), and the text of its messages; an existing one keeps its id and
// title and takes its new messages' text after what it had. Thread, kind, label, sender, preview, last, rules and
// extra come from the batch; title, summary and tier are set by putEvent (the model's, or the rules').
func (s *Service) composeEvent(connectorID string, t connector.InboxThing, a connector.GroupAppend) connector.InboxThing {
	thing := t
	thing.Group, thing.Meta = nil, nil
	thing.LastText, thing.Mentioned = "", false // the batch's newest message may be another event's (group.new has no order): match the preview
	if a.Event == "" {
		thing.ID = connectorID + ":" + t.Thread + "#" + a.Messages[0]
		thing.Context = inboxview.EventText(t.Context, t.Group.New, a.Messages, true)
	} else {
		b := &s.inbox
		b.Hold()
		if cur := b.Held().Items()[a.Event]; cur != nil {
			thing.ID, thing.Title = cur.ID, cur.Title
			thing.Context = strings.TrimSpace(cur.Context + "\n" + inboxview.EventText(t.Context, t.Group.New, a.Messages, false))
		}
		b.Release()
	}
	return thing
}
