package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext/history"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The processing conversation (docs/assistant/inbox.md): each Needs you event binds one conversation by event id.
// Later notes go to that conversation instead of starting over; a gone or cross-engine session is replaced with recap and chain.

func renderNote(n inboxNote, owner string) string { return renderNoteIn(n, owner, "") }

func renderNoteIn(n inboxNote, owner, language string) string {
	return prompts.RenderInboxHandlingNote(n.Name, prompts.InboxHandlingNote{Language: language, Owner: owner, Text: n.Text, Edited: n.Edited, AutoStarted: n.AutoStarted, Failed: n.Failed,
		Context: n.Context, Machine: n.Machine, Session: n.Session, Continued: n.Continued, Who: n.Who, Next: n.Next, TaskID: string(n.TaskID), Checks: n.Checks})
}

// chainLine is a chain entry as the conversation reads it, its time in loc (the user's zone).
func chainLine(e InboxChainEntry, loc *time.Location) string {
	return inboxreconcile.FormatChainLine(e.At, e.Text, e.Detail, loc)
}

func inboxItemCooldownRemaining(b *inboxBook, it *InboxItem, cfg InboxAgentConfig, now time.Time) time.Duration {
	return b.activeChats.Remaining(it.ChatKey(), inboxautoagent.EffectiveActiveChatCooldown(cfg), now)
}
func inboxItemDebounceEnabled(b *inboxBook, it *InboxItem, cfg InboxAgentConfig, now time.Time) bool {
	return it != nil && inboxautoagent.ChatDebounceDuration(it.Kind, it.Lark != nil, it.Lark != nil && it.Lark.IsGroup,
		it.Group != nil, it.Mail != nil, it.Doc != nil, it.Moment != nil, inboxItemCooldownRemaining(b, it, cfg, now), cfg) > 0
}
func (b *inboxBook) noteOwnerChatActive(it *InboxItem, at, now time.Time) {
	b.activeChats.Record(it.ChatKey(), at, now)
}

// escalate hands the manager its work, under b.mu: a newly triaged Needs you event (recent) gets a processing
// conversation (queued); new content of an event that has one — being handled, or triaged Needs you again — is sent into
// that conversation. It returns the items it moved, settled (inbox/ledger/rollback.go).
func (b *inboxBook) escalate(since, now time.Time) []*ledger.Write {
	return b.escalateWithPolicy(since, now, record.ReplyPolicySpec{})
}

func (b *inboxBook) escalateWithPolicy(since, now time.Time, policy record.ReplyPolicySpec, only ...inboxMove) []*ledger.Write {
	changed, _ := b.escalateWithPolicyAndDebounce(since, now, policy, nil, InboxAgentConfig{}, only...)
	return changed
}

func (b *inboxBook) escalateWithPolicyAndDebounce(since, now time.Time, policy record.ReplyPolicySpec, rawPolicy *assistantwire.InboxReplyPolicyConfig, cfg InboxAgentConfig, only ...inboxMove) (changed, taskWrites []*ledger.Write) {
	var among func(id, last string) bool
	if len(only) > 0 {
		among = func(id, last string) bool { return slices.Contains(only, inboxMove{id, last}) }
	}
	return b.Escalate(since, now, policy, rawPolicy, cfg, func(it *InboxItem) time.Duration { return inboxItemCooldownRemaining(b, it, cfg, now) }, among)
}

// conversationsByEvent are the processing conversations by the event they were started for (their origin's ref),
// the newest live (non-deleted) one of each.
func (s *Service) conversationsByEvent(ctx context.Context) map[string]SessionRef {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return nil
	}
	type candidate struct {
		ref, machine, sid string
		at                time.Time
	}
	cands := inboxreconcile.CollectMapEntries(b.m, func(sid string, o *convOrigin) (candidate, bool) {
		return candidate{ref: o.Ref, machine: o.MachineID, sid: sid, at: o.At}, o.Origin == OriginInbox && o.Ref != ""
	})
	b.mu.Unlock()
	deletedRows, delErr := s.deletedConversationsSnapshot(ctx)
	deletedIDs := inboxreconcile.MapKeySet(deletedRows, func(r deletedConversation) string { return r.ID })
	return inboxreconcile.SelectNewestLiveOrigins(cands,
		func(c candidate) string { return c.ref },
		func(c candidate) time.Time { return c.at },
		func(c candidate) bool {
			return delErr == nil && len(deletedRows) > 0 && inboxOriginDeleted(s, deletedRows, deletedIDs, c.machine, c.sid)
		},
		func(c candidate) SessionRef { return SessionRef{MachineID: c.machine, SessionID: c.sid} },
	)
}

func inboxOriginDeleted(s *Service, rows map[string]deletedConversation, ids map[string]bool, machine, sid string) bool {
	if machine == "" {
		return ids[sid]
	}
	return slices.ContainsFunc(s.physicalAliases(machine), func(alias string) bool {
		_, ok := lookupRuntimeListID(rows, alias, sid)
		return ok
	})
}

// deliverPending delivers what waits for the events' conversations.
func (s *Service) deliverPending(ctx context.Context) {
	b := &s.inbox
	cfg := s.inboxConfig(ctx).Agent
	now := time.Now()
	clearInboxDebouncesForCfg(ctx, s, cfg, now)
	for _, it := range b.OwedNotes(now, func(it *InboxItem) bool { return inboxItemDebounceEnabled(b, it, cfg, now) }) {
		s.deliverNotes(ctx, it)
	}
}

// inboxProcessingSource tags hub-generated Inbox processing prompts and handling notes so unattended permission
// checks recognize them as non-owner provenance while ProtectUserMessage keeps pasted blocks owner-authored.
func inboxProcessingSource() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
}

func inboxProcessingPrompt(turn, text string) string {
	return inboxreconcile.FormatProcessingPrompt(turn, text, inboxProcessingSource())
}

var errInboxCrossEngine = errors.New("inbox session engine diverged from configured binding")

// sendInboxSession sends text to an existing inbox session, syncing explicit picks or updated inbox.agent models.
func sendInboxSession(ctx context.Context, s *Service, machine, sid, text string, syncModel bool) (bool, error) {
	params := map[string]any{"session_id": sid, "text": text}
	if syncModel {
		if cross, err := s.models().PrepareInboxSessionSend(ctx, machine, sid, params); err != nil || cross {
			return cross, err
		}
	}
	s.work.mu.Lock()
	s.work.init()
	s.work.sent[[2]string{machine, sid}] = time.Now()
	s.work.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, s.workSendWait(machine, sid))
	defer cancel()
	return false, s.call(cctx, machine, DeviceSessionSend, params, nil)
}

// deliverNotes sends what waits for the event's conversation into it. A conversation found gone is dropped: a note
// that asks for work then queues a new one (carrying the recap and the chain); a send that failed otherwise is tried
// again on the next pass.
func (s *Service) deliverNotes(ctx context.Context, it *InboxItem) {
	b := &s.inbox
	v, _ := b.telling.LoadOrStore(it.ID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	hello := s.hello(ctx)
	// Hello is a blocking hub RPC. Authorize only after it returns; the live session and pending batch are then read
	// under b.mu, so neither a policy activated during preparation nor a replaced session can reuse the old snapshot.
	fullCfg, configErr := s.inboxConfigFresh(ctx)
	if configErr != nil {
		// Pending notes contain the item's full context. An unknown current boundary leaves them queued, never delivered.
		return
	}
	s.quarantineInboxVisibility(ctx, fullCfg.Visibility)
	owner, language := inboxPromptOwner(hello), answerLanguage(hello.Locale)
	turnDraftSeq, turnDraftSeqErr := s.approvalDurable().CurrentGlobalSeq(ctx)
	now := time.Now()
	// Forgotten (drop) while this was on its way: nothing goes, and the lock this may have put back goes again. One of an
	// item kept under the id since is another's, and stays.
	d, err := b.NextDelivery(ctx, it, fullCfg.Agent, fullCfg.ReplyPolicy, func(it *InboxItem) bool { return inboxItemDebounceEnabled(b, it, fullCfg.Agent, now) },
		func() { b.telling.CompareAndDelete(it.ID, mu) }, now)
	if err != nil || d == nil {
		return
	}
	defer d.Close(ctx)
	// Reauthorize the current item and merged members after any quarantine rollback.
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr != nil || !allowed || ctx.Err() != nil {
		return
	}
	texts := inboxcontext.MapStrings(d.Notes(), func(n inboxNote) string { return renderNoteIn(n, owner, language) })
	prompt := inboxProcessingPrompt(d.Turn(), strings.Join(texts, "\n\n---\n\n"))
	if !d.Begin(ctx, turnDraftSeq, turnDraftSeqErr == nil) {
		return
	}
	machine, sid := d.Conversation()
	timing := d.Timing()
	crossEngine, err := sendInboxSession(timing.Dispatch(ctx), s, machine, sid, prompt, d.SyncModel())
	outcome := ledger.CrossEngine()
	if !crossEngine {
		b.timings.Sent(ctx, timing, machine, sid, true, err)
		outcome = ledger.Delivered()
	}
	if err != nil {
		gone := inboxreconcile.SessionSendErrorGone(err,
			func() bool { return inboxSessionDeleted(ctx, s, machine, sid) },
			func() (proto.Session, bool, bool) { return s.inboxAgentSession(ctx, machine, sid) })
		s.logf("inbox: tell the conversation of %s: %v (gone: %v)", it.ID, err, gone)
		if !crossEngine {
			outcome = ledger.NotDelivered(gone)
		}
	}
	if d.End(ctx, outcome, time.Now()) {
		s.handInbox(ctx)
	}
}

// tellSoon delivers an item's notes in the background (a request answers first).
func (s *Service) tellSoon(ctx context.Context, it *InboxItem) {
	ctx = context.WithoutCancel(ctx)
	go func() {
		s.deliverNotes(ctx, it)
		s.handInbox(ctx) // one without a conversation is started
	}()
}

func executeInboxHardBrakes(ctx context.Context, s *Service, plans []inboxautoagent.HardBrakeTarget) {
	b := &s.inbox
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	reject := func(m, sid string) bool {
		return inboxautoagent.RejectMatchingInteractions(s.pendingInteractions(), m, sid, s.sameMachine, s.resolve)
	}
	inboxautoagent.RunHardBrakes(plans, &b.hardBrakes, func() string { return s.settings(cctx).MachineID }, s.hub != nil, reject,
		func(m, sid string) (proto.Session, bool, bool) { return s.inboxAgentSession(cctx, m, sid) },
		func(m, sid string, sess proto.Session) bool {
			rejected := reject(m, sid)
			res, err := s.custodyRelease(cctx, custodyReleaseRequest{Target: Device{ID: m, Name: m}, Session: sess, Mode: custody.ReleaseStop(), Tool: "inbox_hard_brake", SystemAuto: true})
			if err != nil {
				s.logf("inbox hard brake %s: %v", short(sid), err)
				return rejected
			}
			return res.Active || res.Settled || res.BlockedRejected || rejected
		},
		b.AgentNeeded,
		func(itemID, twinSid, autoMachine, autoSid string) bool {
			t, ok := s.taskOf(cctx, s.canonical(autoMachine), autoSid)
			return ok && t.DoneAt == nil && !t.Cancelled() && (!inboxTodoStandalone(t) || (t.Origin != "" && !inboxOriginMatchesItem(cctx, s, t.Origin, itemID, twinSid)))
		},
		func(itemID, why, autoMachine, autoSid string) {
			b.AgentBraked(cctx, itemID, autoMachine, autoSid, i18n.T(b.UserLang(), inboxautoagent.AutoAgentStoppedChainKey(why)), time.Now())
		},
		func(itemID, trigger string) { settleInboxSpawnedTodos(cctx, s, itemID, trigger) },
		func(_, twinMachine, twinSid string) bool { return b.ConversationNeeded(twinMachine, twinSid) })
}

func inboxClosedSessionInteraction(s *Service, ix proto.Interaction) (proto.Resolution, bool) {
	if ix.SessionID == "" {
		return proto.Resolution{}, false
	}
	suppressed := s.inbox.ClosedSessionInteraction(ix.MachineID, ix.SessionID, time.Now())
	if !suppressed {
		return proto.Resolution{}, false
	}
	return inboxautoagent.ClosedSessionInteractionResolution(ix.Kind)
}

// inboxAgentStarted records the Agent an event's conversation started (agent_start from it): the chain links that
// sub-session, the event is In progress (Agent is working) until the conversation hands in what it found.
func (s *Service) inboxAgentStarted(ctx context.Context, self, machine, session, prompt string, spawnedTodoID ...string) {
	if self == "" || session == "" || s.inboxReady(ctx) != nil {
		return
	}
	if hs, ok := ctx.Value(handoffStartKey{}).(*handoffStart); ok {
		s.handoffAgentStarted(hs, machine, session, prompt)
		return
	}
	todo := ""
	if len(spawnedTodoID) > 0 {
		todo = spawnedTodoID[0]
	}
	it, stop := s.inbox.ConversationStartedAgent(self, machine, session, clip(oneLine(inboxautoagent.StripPromptGuardrail(prompt)), 40), todo, s.inboxConfig(ctx).Agent.Enabled, time.Now())
	if stop != "" {
		go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{
			inboxautoagent.NewHardBrakeTarget(stop, "self_replied", "", "", machine, session),
		})
	}
	if it != nil {
		s.saveInbox(ctx, []*InboxItem{it})
	}
}

// settleInboxSpawnedTodos conservatively settles prep to-dos exclusively spawned by itemID's
// processing conversation after the owner replies or explicitly archives the item.
func settleInboxSpawnedTodos(ctx context.Context, s *Service, itemID, trigger string) {
	reasonKey := inboxcontext.SettleReasonKey(trigger)
	if itemID == "" || reasonKey == "" || s.inboxReady(ctx) != nil {
		return
	}
	spawned, ok := s.inbox.SpawnedTodos(itemID)
	if !ok {
		return
	}
	procSession, candidates, lang := spawned.Session(), spawned.Todos(), s.inbox.UserLang()
	openItems, sharedTodos, sharedSessions := spawned.Others()
	todoAgentIDs := func(t Todo) []string {
		return inboxcontext.MapStrings(t.Agents, func(a TodoAgent) string { return a.SessionID })
	}
	candidates = inboxcontext.AppendOriginFallbackTodos(candidates, s.todosOf(ctx, "*"), procSession, spawned.Agents(), func(t Todo) (string, bool, string, []string) {
		return t.ID, t.DoneAt == nil && !t.Cancelled(), t.Origin, todoAgentIDs(t)
	})
	if len(candidates) == 0 {
		return
	}

	reason := i18n.T(lang, reasonKey)
	done := true
	inboxcontext.RunSpawnedTodoSettle(candidates, itemID, trigger, openItems, sharedTodos, sharedSessions, s.todoNow,
		func(t Todo) (bool, bool, bool, bool, bool, []string, string) {
			return t.DoneAt == nil && !t.Cancelled(), t.Origin != "" && inboxOriginMatchesItem(ctx, s, t.Origin, itemID, procSession),
				inboxTodoStandalone(t), inboxTodoHasActiveAgent(ctx, s, t), inboxTodoHasUnmergedPR(ctx, s, t), todoAgentIDs(t), t.InboxItem
		},
		func(todoID, inboxItem string) ([]string, error) {
			return taskapp.ConfirmedInboxItemsForTask(ctx, s.store(), todoID, inboxItem)
		},
		func(todoID string) {
			out, err := s.editTodoChecked(ctx, todoID, db.TodoEdit{Done: &done, DoneReason: &reason}, false, todoBlockerBindings{}, func(cur Todo) error {
				if cur.DoneAt != nil || cur.Cancelled() || !inboxTodoStandalone(cur) {
					return errors.New("inbox settle precondition changed")
				}
				return nil
			})
			if err != nil {
				s.logf("inbox: auto-settle spawned todo %s for %s: %v", todoID, itemID, err)
				return
			}
			if out.Supervision != nil && out.Supervision.State == reviewUserCheck {
				_, _, _ = s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
					if v.State != reviewUserCheck {
						return false
					}
					v.State = reviewAccepted
					return true
				})
			}
			s.askChanged(ctx)
		})
}

func inboxTodoStandalone(t Todo) bool {
	return inboxcontext.TodoIsStandalone(t.PlanID, t.PartOf, len(t.After), t.Kind, t.ItemType, t.InboxItem,
		t.Responsible != nil, t.WaitingKind, t.WaitingOn, t.SplitFrom, t.MergedInto)
}

func inboxOriginMatchesItem(ctx context.Context, s *Service, originSession, itemID, procSession string) bool {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := b.m[originSession]
	return o != nil && o.Origin == OriginInbox && (o.Ref == itemID || (o.Ref == "" && procSession != "" && originSession == procSession))
}

func inboxTodoHasActiveAgent(ctx context.Context, s *Service, t Todo) bool {
	return s.todoHasActiveAgent(ctx, t) || inboxcontext.HasActiveAgentSession(t.Agents,
		func(a TodoAgent) bool { return a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" },
		func(a TodoAgent) bool {
			if s.queuedFor(a.SessionID) > 0 {
				return true
			}
			_, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
			return errors.Is(err, errAgentStateUnknown) || (err == nil && backgroundRunning(c))
		})
}

func inboxTodoHasUnmergedPR(ctx context.Context, s *Service, t Todo) bool {
	delivery, err := s.todoDeliveryPRs(ctx, t)
	if err != nil {
		return true
	}
	var merged []string
	if len(delivery) > 0 {
		if merged, err = s.todoPrerequisiteMergedPRs(ctx, t); err != nil {
			return true
		}
	}
	var primaryURL, primaryState string
	if t.PRStatus != nil {
		primaryURL, primaryState = t.PRStatus.URL, t.PRStatus.State
	}
	observed := inboxcontext.CollectPRStateInputs(t.PRStatus != nil, primaryURL, primaryState, t.OtherPRs, func(pr TodoPRStatus) (string, string) { return pr.URL, pr.State })
	return inboxcontext.HasUnmergedPR(t.Delivery != nil && t.Delivery.waitsForOwner(), delivery, merged, append([]string{t.PRURL}, t.PRs...), observed, normalizePRKey)
}

// richContextSnapshotLocked captures an immutable InboxItem snapshot under b.mu for first-turn AI twin enrichment.
func (b *inboxBook) richContextSnapshotLocked(it *InboxItem, chatID string) inboxcontext.ItemSnapshot {
	conn := cmp.Or(it.Connector, &InboxConnector{})
	personID := inboxcontext.ResolvePersonID(it.Source, cmp.Or(it.Lark, &InboxLark{}).SenderID,
		cmp.Or(it.Mail, &InboxMail{}).From.Email, conn.Tags)
	return inboxcontext.NewItemSnapshot(
		it.ID, it.Source, it.Kind, it.Title, it.Sender, it.Preview, it.Context,
		chatID, personID, conn.ReplyTo, cmp.Or(it.Agent, &InboxAgent{}).TodoID, it.UpdatedAt,
	)
}

func inboxContextTasks(raw []Todo) ([]inboxcontext.TaskInput, map[string]Todo) {
	byID := make(map[string]Todo, len(raw))
	tasks := inboxcontext.BuildRichTaskInputs(raw, func(t Todo) bool { return t.Cancelled() }, func(t Todo) inboxcontext.TaskInput {
		byID[t.ID] = t
		var doneAt time.Time
		if t.DoneAt != nil {
			doneAt = *t.DoneAt
		}
		return inboxcontext.NewTaskInput(t.ID, t.Title, "", t.Notes, t.Project, t.DoneAt == nil, t.ItemType == "personal", t.isConcern(), doneAt, t.UpdatedAt)
	})
	return tasks, byID
}

func coordinationInputFromView(v approvaldurable.CoordinationView) history.CoordinationInput {
	sends := make([]history.CoordinationSend, 0, len(v.RecentSends()))
	for _, e := range v.RecentSends() {
		sends = append(sends, history.NewCoordinationSend(e.At(), e.Connector(), e.Identity(), e.OriginKind(), e.SamePayloadHash()))
	}
	bindings := make([]history.CoordinationBinding, 0, len(v.Bindings()))
	for _, b := range v.Bindings() {
		bindings = append(bindings, history.NewCoordinationBinding(b.TargetKind(), b.Label()))
	}
	return history.NewCoordinationInput(sends, v.PendingApprovalCount(), v.SamePayloadPending(), v.SamePayloadRecentlySent(), bindings)
}

func (s *Service) inboxCoordinationContext(ctx context.Context, itemID, language string, loc *time.Location, now time.Time) string {
	if itemID == "" {
		return ""
	}
	var tk approvaldurable.TargetKey
	var extPath []assistantwire.ExternalRef
	if item, ok := s.inbox.ItemCopy(itemID); ok {
		tk, extPath = record.TargetKeyOf(&item), slices.Clone(item.ExternalPath)
	}
	if !tk.Valid() {
		return ""
	}
	cards := approvaldurable.PendingSends(&s.fleet.cards)
	bindings := approvaldurable.BindingsFromPairs(s.externalSources().LookupBindingLabels(ctx, extPath))
	return history.FormatCoordinationContext(coordinationInputFromView(s.approvalDurable().BuildCoordinationView(ctx, tk, "", "", cards, bindings, now)), language, loc)
}

func inboxAgentRichContext(ctx context.Context, s *Service, itemID string, snap inboxcontext.ItemSnapshot, sent inboxcontext.AgentSends, kbc *prompts.KBContext, owner, language string, loc *time.Location, now time.Time) *prompts.InboxAgentRichContext {
	e, _ := s.knowledge.Get(ctx)
	tasks, _ := inboxContextTasks(s.todosOf(ctx, "*"))
	rc := inboxcontext.BuildRichContext(e, snap, kbc, tasks, owner, language, loc, now, false, sent)
	if coord := s.inboxCoordinationContext(ctx, itemID, language, loc, now); coord != "" {
		rc = cmp.Or(rc, &prompts.InboxAgentRichContext{})
		rc.Coordination = coord
	}
	return rc
}

// inboxDraftContext assembles bounded local KB, project, task, same-chat history, and optional owner style context
// for on-demand drafting (POST /api/v1/inbox/{id}/draft).
func inboxDraftContext(ctx context.Context, s *Service, snap inboxcontext.ItemSnapshot, styleTarget ownerstyle.Target, owner, language, instruction string, loc *time.Location, now time.Time, visibilityExcluded, includeOwnerStyle bool) *prompts.InboxDraftContext {
	if visibilityExcluded {
		return nil
	}
	e, _ := s.knowledge.Get(ctx)
	sent := inboxcontext.NewAgentSendsWithPolicy(s.ownerstyle().ConversationSends(ctx, styleTarget, snap.DraftHistorySince(now), snap.DraftHistoryUntil(now)))
	tasks, byID := inboxContextTasks(append(s.todosOf(ctx, "*"), s.todosOf(ctx, "")...))
	var lists machineSessions
	enrich := func(todoID string) (string, string) {
		t, ok := byID[todoID]
		if !ok || t.DoneAt != nil || t.Origin == "" {
			return "", ""
		}
		if lists == nil {
			lists = machineSessions{}
		}
		agents := s.taskAgentsIn(ctx, t, lists)
		st := taskState(t, agents)
		return st, snapshotTask(t, st, agents, now).Last
	}
	dc := inboxcontext.BuildDraftContext(e, snap, tasks, enrich, owner, language, instruction, loc, now, visibilityExcluded, includeOwnerStyle, sent)
	if coord := s.inboxCoordinationContext(ctx, styleTarget.ItemID, language, loc, now); coord != "" {
		dc = cmp.Or(dc, &prompts.InboxDraftContext{})
		dc.Coordination = coord
	}
	return dc
}

// linkTaskFor asks the judge (model 2) which of the user's tasks going on the event is about
// (docs/assistant/unified-entry.md): the conversation is told that task's progress, and its reply suggestion puts a card
// in the task's conversation. Since phase 1 every Needs you event goes to the manager whatever the judge says of
// handling it; a model that fails leaves the event unlinked. w is the item's write not saved yet (nil: none): the link
// joins that write while the item still holds it (a concurrent move keeps the write from being undone over it).
func (s *Service) linkTaskFor(ctx context.Context, it *InboxItem, tasks []prompts.InboxTask, w *ledger.Write) bool {
	b := &s.inbox
	b.Hold()
	if it.Agent == nil || it.ExternallyRouted() || !it.TaskLinkEligible() {
		b.Release()
		return false
	}
	priorTodo, version := it.Agent.TodoID, it.Last
	src, title, rawURL, prov := inboxItemLinkMeta(it)
	b.Release()
	if priorTodo != "" {
		if t, ok := s.todoNow(priorTodo); ok && taskOpen(t) {
			return false
		}
	}
	routing := s.inboxTodoForwardOn(ctx)
	id, conf, _, err := s.judgeInboxAssociation(ctx, it, tasks, routing, "link_auto")
	if err != nil {
		if paused, _ := modelPaused(err); ctx.Err() == nil && !paused {
			s.logf("inbox: link %s to a task: %v", it.ID, err)
		}
		return false
	}
	if id == "" {
		return false
	}
	linkStale := func() bool {
		return b.Held().Items()[it.ID] != it || !it.Open() || it.Last != version || it.Agent == nil ||
			it.Agent.TodoID != priorTodo || it.ExternallyRouted() || !it.TaskLinkEligible()
	}
	b.Hold()
	stale := linkStale()
	b.Release()
	if stale {
		return false
	}
	_, blocked, preserved, persistErr := taskapp.PersistGovernedInboxLink(ctx, s.store(), id, it.ID, src, title, rawURL, prov,
		links.SourceKindJudge(), links.AuthorityAutomatic(), linksadapt.ConfidenceFromRaw(conf), time.Now().UTC())
	if persistErr != nil {
		s.logf("inbox: persist judged link %s -> %s: %v", it.ID, id, persistErr)
		return false
	}
	if blocked {
		return false
	}
	b.Hold()
	defer b.Release()
	if linkStale() {
		return false
	}
	b.Relist(it.ID)
	if preserved {
		held := w != nil && b.Holds(w)
		it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = id, "", false
		if held {
			b.Settle(w)
		}
	}
	// Unconfirmed judge suggestions stay in task_links only and never populate it.Agent.TodoID.
	return true
}

// judgeInboxTask is the task the judge links item it to, among tasks (inbox_task_scope.go).
func (s *Service) judgeInboxTask(ctx context.Context, it *InboxItem, tasks []prompts.InboxTask) (string, error) {
	id, _, _, err := s.judgeInboxAssociation(ctx, it, tasks, false, "link_auto")
	return id, err
}

func (s *Service) judgeInboxAssociation(ctx context.Context, it *InboxItem, tasks []prompts.InboxTask, routing bool, operation string) (string, string, bool, error) {
	b := &s.inbox
	b.Hold()
	if !it.TaskLinkEligible() {
		b.Release()
		return "", "", false, nil
	}
	sc := inboxScopeOf(it)
	prs, _ := inboxItemPRs(it)
	b.Release()
	if tasks = s.scopeInboxTasks(sc, tasks); len(tasks) == 0 {
		return "", "", false, nil
	}
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr != nil {
		return "", "", false, visibilityErr
	}
	if !allowed {
		return "", "", false, nil
	}
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	b.Hold()
	input := prompts.RenderInboxJudgeInput(prompts.InboxJudgeInput{Language: language, Summary: it.Summary, Item: b.promptItemIn(it, language), Tasks: tasks})
	eventText := taskapp.FoldSpace(strings.Join([]string{it.Title, it.Preview, it.Context}, "\n"))
	b.Release()
	system := prompts.RenderInboxJudge(prompts.InboxJudge{Language: language, Owner: inboxPromptOwner(hello),
		Rules: s.inboxConfig(ctx).AgentRules, Routing: routing})
	var out struct {
		TaskID        string `json:"task_id"`
		Evidence      string `json:"evidence"`
		Confidence    string `json:"confidence"`
		EventEvidence string `json:"event_evidence"`
	}
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	judgeCtx, j := s.models().BeginJudge(models.WithInboxTriageCall(cctx), operation, "first")
	err := j.Model().JSON(judgeCtx, system, input, &out)
	cancel()
	if err != nil {
		j.Finish(err, "unjudged", false)
		return "", "", false, err
	}
	id, conf, high, err := inboxreconcile.MatchJudgedTask(tasks, func(t prompts.InboxTask) string { return t.ID },
		out.TaskID, out.Evidence, out.Confidence, taskapp.FoldSpace(out.EventEvidence), eventText, prs, routing, judgeEvidenceMin,
		taskapp.JudgeEvidence,
		func(taskID, prKey string) bool { return s.inboxTaskDeliversPR(ctx, taskID, prKey) },
		func(string) { s.logf("inbox: judge evidence rejected") })
	j.Finish(err, "judged", strings.TrimSpace(out.TaskID) != "" && (id == "" || routing && conf == "high" && !high))
	return id, conf, high, err
}
