package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The inbox's AI twin (docs/assistant/inbox.md): model 1 triages every new item (inbox_triage.go), every "Needs you" item
// (and what an inbox policy hands it, inbox_policies.go) goes to an agent, model 2 links it to one of the user's
// tasks (linkTaskFor), and the agent (model 3, a headless Claude Code in the assistant's
// directory, with its tools: a named handling conversation, archived from the default lists) looks into it and drafts the reply
// (inbox_draft). The draft waits in the inbox; nothing is sent until the user taps "Send" (POST /api/v1/inbox/{id}/reply).

// InboxAgentConfig is manager.json's inbox.agent (the hub hands it over in InboxConfig).
type InboxAgentConfig = assistantwire.InboxAgentConfig

func agentConcurrency(c InboxAgentConfig) int { return c.EffectiveConcurrency() }

func agentTimeout(c InboxAgentConfig) time.Duration {
	return inboxreconcile.AgentTimeout(c.TimeoutMinutes)
}

func agentMaxAge(c InboxAgentConfig) time.Duration { return inboxreconcile.AgentMaxAge(c.MaxAgeHours) }

const (
	AgentFailed = record.AgentFailed
)

// inboxAgentStartWait bounds one assistant.send: the node builds the conversation before it answers, which can take
// a while on a waking machine, so a timeout leaves the result unknown (the session may exist on the node).
var inboxAgentStartWait = 110 * time.Second

// inboxAgentStartMaxAttempts bounds starts whose result was unknown: the first try plus two retries.
const inboxAgentStartMaxAttempts = 3

// inboxAgentStartBackoff is the wait before the second and third starts, indexed by attempts already made minus one.
// The waits are covered by the hub's inbox rounds (it starts queued agents on every round, a couple of minutes).
var inboxAgentStartBackoff = []time.Duration{time.Minute, 5 * time.Minute}

// errNoInboxMachine is the definite "no computer can run the inbox agent" refusal before any node call.
var errNoInboxMachine = errors.New("no machine for the inbox agent")

// errInboxStartAuthorization means the final fence stopped a start before any outward session was created.
var errInboxStartAuthorization = errors.New("inbox agent start authorization changed")

// handInbox coalesces starts, pending deliveries and due checks. A release that
// races the end of a pass must still schedule the next one.
func (s *Service) handInbox(ctx context.Context) {
	b := &s.inbox
	inboxreconcile.RequestPass(ctx, &b.handAgain, &b.handing, s.handPass)
}

// inboxTwinChangedCall applies a committed switch without waiting for a source collection or a full handling pass.
func (s *Service) inboxTwinChangedCall(ctx context.Context, change assistantwire.InboxTwinChanged) (assistantwire.InboxAck, error) {
	b := &s.inbox
	b.cfgMu.Lock()
	inboxautoagent.ApplyTwinChanged(&b.cfg.Agent, change)
	cfg := b.cfg.Agent
	b.cfgAt, b.cfgEpoch = time.Time{}, b.cfgEpoch+1
	b.cfgMu.Unlock()
	if err := s.inboxReady(ctx); err != nil {
		return assistantwire.InboxAck{}, err
	}
	if !change.Enabled {
		b.debounceWake.Stop()
		b.autoStartWake.Stop()
		b.deliveryWake.Stop()
		s.releaseInboxAgents(ctx)
	}
	if change.GroupDebounceSeconds != nil || change.DMDebounceSeconds != nil || change.ActiveChatCooldownSeconds != nil {
		clearInboxDebouncesForCfg(ctx, s, cfg, time.Now())
	}
	reconcileInboxAutoStarts(ctx, s)
	s.handInbox(ctx)
	return assistantwire.InboxAck{}, nil
}

// handPass is one pass of handInbox, with b.handing held.
func (s *Service) handPass(ctx context.Context) {
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		s.logf("inbox: fresh settings before model and delivery passes: %v", err)
		return
	}
	cfg := fullCfg.Agent
	policy := record.CompileReplyPolicy(fullCfg.ReplyPolicy)
	s.quarantineInboxVisibility(ctx, fullCfg.Visibility)
	if inboxsend.IsLegacyReplyPolicyConfig(fullCfg.ReplyPolicy) {
		// The legacy pass classifies every actionable row before passHook. The compiled schema keeps upstream's narrower
		// queue pass below; running both would classify a failed snapshot twice before the queue gate can release it.
		s.classifyInboxReplyPolicies(ctx, fullCfg.ReplyPolicy)
	}
	b := &s.inbox
	s.forwardInboxToTodos(ctx)
	s.linkInboxTaskURLs(ctx)
	s.checkInboxFollowUps(ctx, cfg, time.Now())
	if !cfg.Enabled {
		s.releaseInboxAgents(ctx)
		return
	}
	if f := b.passHook; f != nil {
		f()
	}
	now := time.Now()
	s.sweepInboxAgents(ctx, cfg, now)
	clearInboxDebouncesForCfg(ctx, s, cfg, now)
	checkInboxAutoAgents(ctx, s, now, false)
	s.gateReplyPolicyQueue(ctx, policy, now.Add(-agentMaxAge(cfg)))
	// The legacy queue gate runs in startInboxAgents below; filter escalated rows under b.mu while escalating so held/blocked
	// items stay out of task judging and supervision without racing concurrent inbox writes.
	escalated, taskWrites := b.escalateWithPolicyAndDebounce(now.Add(-agentMaxAge(cfg)), now, policy, fullCfg.ReplyPolicy, cfg)
	linked := map[*InboxItem]bool{}
	if tasks := s.activeTasks(ctx); len(tasks) > 0 { // which of the user's tasks a new one is about
		for _, w := range taskWrites {
			it := w.Item()
			todo, fresh := b.NewMessagesTask(it)
			// A link to a task that was closed, with no one task carrying it on (superviseInbox would have moved it
			// there), is no link: the judge picks again among the open ones.
			if !fresh && todo != "" {
				t, ok := s.todoNow(todo)
				fresh = !ok || !taskOpen(t)
			}
			if fresh && s.linkTaskFor(ctx, it, tasks, w) {
				linked[it] = true
			}
		}
	}
	// A failed row gives the event back its old state: the next pass escalates it again.
	s.saveWrites(ctx, escalated, "its escalation")
	if len(escalated) > 0 {
		syncInboxDebounceWake(s, cfg, time.Now())
	}
	if len(linked) > 0 {
		s.forwardInboxToTodos(ctx) // newly judged input uses the same destination and receipt as an exact link
	}
	s.superviseInbox(ctx, ledger.ItemsOf(taskWrites), linked) // a supervised task's supervisor hears of its new messages (supervise_inbox.go)
	s.deliverPending(ctx)
	s.startInboxAgents(ctx, cfg)
	nowEnd := time.Now()
	syncInboxDebounceWake(s, cfg, nowEnd)
	syncInboxDeliveryWake(s, cfg, nowEnd)
}

// releaseInboxAgents returns unfinished twin work to the user even while promotion and starts are disabled.
func (s *Service) releaseInboxAgents(ctx context.Context) {
	s.inbox.deliveryWake.Stop()
	s.inbox.ReleaseAgents(ctx, time.Now())
}

// startInboxAgents starts a processing conversation for the queued events that have none (newest first, while fewer
// than the configured number are looking): one the event's id finds (a start the manager restarted during) is taken
// back instead; one that comes after a lost conversation carries the recap and the chain.
func (s *Service) startInboxAgents(ctx context.Context, cfg InboxAgentConfig, only ...inboxMove) {
	b := &s.inbox
	linked := inboxreconcile.IndexSlicePtrs(s.activeTasks(ctx), func(t prompts.InboxTask) string { return t.ID }) // read before the inbox lock (todos and sessions)
	hello := s.hello(ctx)
	owner, language := inboxPromptOwner(hello), answerLanguage(hello.Locale)
	loc := s.location(ctx) // the chain's times, read in the user's zone (the hub runs in UTC)
	now := time.Now().UTC()
	byEvent := s.conversationsByEvent(ctx)
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		// Queue admission is an authorization boundary too: an unknown current policy leaves work queued for the next pass.
		s.logf("inbox: fresh settings before queue admission: %v", err)
		return
	}
	if !fullCfg.Agent.Enabled {
		return
	}
	// Tests and internal callers may start a queue pass without a preceding handPass. Apply the same fresh visibility
	// configuration as reply-policy admission, so a newly listed stored chat cannot start or keep an AI session.
	s.quarantineInboxVisibility(ctx, fullCfg.Visibility)
	clearInboxDebouncesForCfg(ctx, s, fullCfg.Agent, now, only...)
	var among func(id, last string) bool
	if len(only) > 0 {
		among = func(id, last string) bool { return slices.Contains(only, inboxMove{id, last}) }
	}
	starts, adopted := b.ReserveStarts(ctx, agentConcurrency(cfg), ledger.NewReplyRules(fullCfg.ReplyPolicy, fullCfg.Visibility),
		func(id string) (SessionRef, bool) { ref, ok := byEvent[id]; return ref, ok }, among, now)
	for _, it := range adopted {
		s.deliverNotes(ctx, it) // nothing goes for an undone one (no conversation)
	}
	larkDefault := b.larkDefault()
	for _, r := range starts {
		it := r.Item()
		jobCfg, configErr := s.inboxConfigFresh(ctx)
		if configErr != nil {
			// Each outward start is its own authorization boundary. With no fresh policy there is no start and no
			// consumed attempt; the next pass can admit the still-queued item.
			s.logf("inbox: fresh settings before starting %s: %v", it.ID, configErr)
			r.Restore(ctx)
			continue
		}
		// Only the legacy empty profile receives automatic KB context. source_only and every unknown profile fail closed.
		allowKBContext := jobCfg.Agent.ReadProfile == ""
		window, filedSince := inboxautoagent.EffectiveSessionReuseWindow(jobCfg.Agent), time.Time{}
		if allowKBContext && window > 0 {
			filedSince = now.Add(-window)
		}
		turnDraftSeq, turnDraftSeqErr := s.approvalDurable().CurrentGlobalSeq(ctx)
		// Rebuilt from live state immediately before the outward call, including the carried-note cursor and policy scope
		// captured in the prompt.
		first, hidden := r.FirstMessage(ctx, ledger.NewReplyRules(jobCfg.ReplyPolicy, jobCfg.Visibility), turnDraftSeq, turnDraftSeqErr == nil, filedSince)
		if hidden {
			s.quarantineInboxVisibility(ctx, jobCfg.Visibility)
		}
		if first == nil {
			continue
		}
		item, timing := first.Item(), first.Timing()
		todoID, chat := item.Agent.TodoID, b.kbChatOf(item)
		promptAgent := b.inboxAgentForIn(item, owner, linked[todoID], larkDefault, loc, language)
		promptAgent.ResponseTier = string(item.ResponseTier)
		promptAgent.ReplyPolicy = record.ReplyPolicyApplies(jobCfg.ReplyPolicy, item)
		promptAgent.AutoStartAgent, promptAgent.AutoStartDelayMinutes, promptAgent.AutoStartDelaySeconds = inboxautoagent.PromptAutoStartDelayForTier(jobCfg.Agent, first.AutoAgent(), item.ResponseTier, now, loc)
		styleTarget := b.ownerStyleTargetLocked(item)
		styleTarget.TargetLang = outboundvoice.InferTargetLang(item.Context, item.Summary, item.Title, item.Agent.Task)
		var richSnap inboxcontext.ItemSnapshot
		if allowKBContext {
			promptAgent.KnowledgeDir = s.knowledge.Dir()
			promptAgent.RecentChatMatters = recentChatMatters(first.Filed(), item, now, window, loc)
			richSnap = b.richContextSnapshotLocked(item, chat)
		}
		render := inboxreconcile.ProcessingPrompt(r.Turn(), promptAgent, inboxProcessingSource())
		var kbc *prompts.KBContext
		var richCtx *prompts.InboxAgentRichContext
		var style ownerstyle.Guidance
		if allowKBContext {
			if chat != "" {
				kbc = s.knowledge.ChatContext(ctx, chat)
			}
			if !styleTarget.Empty() {
				style = s.ownerstyle().GuidanceWithVisibility(ctx, styleTarget, jobCfg.Visibility)
			}
			richCtx = inboxAgentRichContext(ctx, s, styleTarget.ItemID, richSnap, inboxcontext.NewAgentSendsWithPolicy(s.ownerstyle().ConversationSends(ctx, styleTarget, richSnap.HistorySince(now), richSnap.DraftHistoryUntil(now))), kbc, owner, language, loc, now)
		}
		targets := s.inboxPromptHandoffTargets(ctx, todoID)
		linkedAgents := inboxreconcile.CollectMapped(item.ChainAgents(), func(ca inboxreconcile.ChainAgentTarget) (prompts.InboxLinkedAgent, bool) {
			return prompts.InboxLinkedAgent{Machine: ca.MachineID(), Session: ca.SessionID(), Title: ca.Title()}, !inboxSessionDeleted(ctx, s, ca.MachineID(), ca.SessionID())
		})
		suggested := s.inboxSuggestedTasks(ctx, it.ID, todoID, linked)
		if ctx.Err() != nil {
			r.Restore(ctx)
			continue
		}
		prompt := func(reused bool, prevTitle string) string {
			return render(kbc, richCtx, allowKBContext, targets, linkedAgents, style, suggested, reused, prevTitle)
		}
		cctx, cancel := context.WithTimeout(timing.Dispatch(ctx), inboxAgentStartWait)
		settings := s.settings(cctx)
		target := s.models().InboxMachine(cctx, jobCfg.Agent.Machine, settings.MachineID, machineFallbacksOf(settings), s.machineLink)
		machineID, sessionID, reused, authChanged := tryReuseInboxChatSession(cctx, s, target, jobCfg, r, now, func(prevTitle string) string { return prompt(true, prevTitle) })
		var err error
		if authChanged {
			err = errInboxStartAuthorization
		} else if !reused && cctx.Err() != nil {
			err = cctx.Err()
		} else if !reused {
			machineID, sessionID, err = s.startInboxAgentAuthorized(cctx, jobCfg.Agent, r, prompt(false, ""), target)
		}
		b.timings.Sent(cctx, timing, machineID, sessionID, reused, err)
		cancel()
		if errors.Is(err, errInboxStartAuthorization) {
			// No outward session was created. Return the reservation to queued without consuming its attempt budget.
			r.Restore(ctx)
			continue
		}
		if err != nil {
			lang := s.lang(ctx)
			r.Failed(ctx, func(attempts int) (*time.Time, string) { return nextInboxStart(lang, err, attempts, time.Now().UTC()) })
			s.logf("inbox: agent for %s: %v", it.ID, err)
			continue
		}
		end := r.Started(ctx, machineID, sessionID, reused, style.Tone)
		if end.Recorded() {
			s.tonecards().Spoke(sessionID, style.Tone)
		}
		if stop := end.Stop(); stop != nil {
			go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{*stop})
		}
		if end.Tell() {
			s.deliverNotes(ctx, it)
		}
	}
	if len(starts) > 0 {
		s.publish(ctx) // the hub knows the agents' conversations (no finished push for them)
	}
	if len(only) == 0 {
		syncInboxDebounceWake(s, fullCfg.Agent, time.Now())
	}
}

// recentChatMatters are the matters of the item's chat that were filed lately, for its conversation's first message.
func recentChatMatters(filed []InboxItem, it *InboxItem, now time.Time, window time.Duration, loc *time.Location) []prompts.InboxRecentChatMatter {
	matters := map[string]InboxItem{}
	for _, o := range filed {
		matters[o.ID] = o
	}
	key := it.ChatKey()
	return inboxautoagent.SelectRecentChatMatters(matters, it.ID, key, now, window, inboxautoagent.MaxRecentChatMatters, loc,
		func(o InboxItem) (string, string, string, string, string, string, time.Time, bool) {
			return o.ID, key, o.Title, o.Summary, o.Recap, o.DoneBy, *o.DoneAt, true
		})
}

// kbChatOf is the knowledge base's chat of an item: Feishu, mail, subscription archive, or connector chat.
func (b *inboxBook) kbChatOf(it *InboxItem) string {
	switch {
	case it.Lark != nil:
		return kb.ChatID("lark", it.Lark.FeedID)
	case it.Mail != nil:
		return kb.ChatID("mail", it.Mail.AccountID+"-"+strings.ToLower(it.Mail.From.Email))
	case it.Connector != nil:
		b.srcMu.RLock()
		defer b.srcMu.RUnlock()
		via, isSub := b.vias[it.Source]
		return inboxview.ConnectorKBChat(it.Source, it.Connector.Thread, it.Connector.Tags, via.chats[it.Connector.Thread], isSub)
	}
	return ""
}

// startInboxAgentAuthorized receives the exact authorization tuple captured under the same lock as the prompt. Device
// and KB preparation may block; the final fence must compare the live row with that tuple, never with a newer snapshot
// captured after the wait.
func (s *Service) startInboxAgentAuthorized(ctx context.Context, cfg InboxAgentConfig, r *ledger.Reservation, prompt, machine string) (machineID, sessionID string, err error) {
	if _, ok := s.device(ctx, machine); !ok || machine == "" {
		return "", "", errNoInboxMachine
	}
	freshCfg, configErr := s.inboxConfigFresh(ctx)
	if configErr != nil || !freshCfg.Agent.Enabled {
		return "", "", errInboxStartAuthorization
	}
	authorized, visibilityDenied := r.Allowed(cfg, freshCfg.Agent, ledger.NewReplyRules(freshCfg.ReplyPolicy, freshCfg.Visibility))
	if visibilityDenied {
		s.quarantineInboxVisibility(ctx, freshCfg.Visibility)
	}
	if !authorized {
		return "", "", errInboxStartAuthorization
	}
	startCtx, attempt := s.models().BeginInboxStart(ctx, machine)
	sess, err := s.Start(startCtx, StartParams{Text: prompt, Purpose: models.PurposeAgent, MachineID: machine, Untitled: true, Origin: OriginInbox, OriginRef: r.Item().ID})
	if err != nil {
		s.models().FinishInboxStartFailure(context.WithoutCancel(ctx), machine, r.Item().ID+":"+r.Turn(), attempt, definiteStartError(err), err, time.Now().UTC())
		return machine, "", err
	}
	// "MMDD | Inbox | the item's title" from the start, not its prompt's first line (#3264).
	s.titleFixed(sess.MachineID, sess.SessionID, time.Now(), titleInbox, r.Title())
	return sess.MachineID, sess.SessionID, nil
}

func tryReuseInboxChatSession(
	ctx context.Context, s *Service, targetMachine string, jobCfg assistantwire.InboxConfig,
	r *ledger.Reservation, now time.Time,
	buildPrompt func(prevTitle string) string,
) (string, string, bool, bool) {
	window := inboxautoagent.EffectiveSessionReuseWindow(jobCfg.Agent)
	cfg := jobCfg.Agent
	if window <= 0 || cfg.ReadProfile != "" || targetMachine == "" {
		return "", "", false, false
	}
	b := &s.inbox
	var freshCfg assistantwire.InboxConfig
	var prevItem *InboxItem
	return inboxautoagent.RunChatSessionReuse(window, true, r.Item().ID, now, &b.sessionReuses,
		func() (inboxautoagent.ReusableChatSession, bool) {
			return r.Reusable(&b.sessionReuses, targetMachine, s.physicalSameMachine, jobCfg.Visibility, window, now)
		},
		func(m, sid string) bool {
			sess, found, reachable := s.inboxAgentSession(ctx, m, sid)
			v, originKnown, originIsInbox := s.settings(ctx), false, false
			s.origins.mu.Lock()
			if s.originsLocked(ctx) && s.origins.m[sid] != nil {
				originKnown, originIsInbox = true, s.origins.m[sid].Origin == OriginInbox
			}
			s.origins.mu.Unlock()
			if unsendable := inboxreconcile.SessionUnsendable(sess) || inboxSessionDeleted(ctx, s, m, sid) || slices.Contains(v.Leaders, sid); !inboxautoagent.IsHealthyReusableTwinSession(sess, found, reachable, unsendable, OriginInbox, v.Main, v.BackgroundSupervisor, s.queuedFor(sid), originKnown, originIsInbox) {
				return false
			}
			compat, err := s.models().InboxSessionEngineCompatible(ctx, m, sess)
			return err == nil && compat
		},
		func() (bool, bool, bool) {
			var err error
			freshCfg, err = s.inboxConfigFresh(ctx)
			return err == nil, err == nil && freshCfg.Agent.Enabled, err == nil && freshCfg.Agent.ReadProfile == "" && cfg.ReadProfile == freshCfg.Agent.ReadProfile
		},
		func(prevID string) (func(), bool) {
			v, _ := b.telling.LoadOrStore(prevID, &sync.Mutex{})
			mu := v.(*sync.Mutex)
			if !mu.TryLock() {
				return nil, false
			}
			return mu.Unlock, true
		},
		func(cand inboxautoagent.ReusableChatSession) (bool, bool) {
			t := r.TakeOver(cand, cfg, freshCfg.Agent, ledger.NewReplyRules(freshCfg.ReplyPolicy, freshCfg.Visibility))
			if t.Hidden() {
				s.quarantineInboxVisibility(ctx, freshCfg.Visibility)
			}
			prevItem = t.From()
			return prevItem != nil, t.Refused()
		},
		func(m, sid string) { s.originSet(ctx, m, sid, OriginInbox, r.Item().ID, "") },
		func(string) {
			if prevItem != nil {
				s.saveInbox(ctx, []*InboxItem{prevItem})
			}
		},
		func(m, sid, prevTitle string) error {
			cross, err := sendInboxSession(ctx, s, m, sid, buildPrompt(prevTitle), true)
			if cross {
				return errInboxCrossEngine
			}
			return err
		},
		func(_, sid string) bool { return r.UndoTakeOver(sid) },
		func(m, sid string) { s.titleFixed(m, sid, time.Now(), titleInbox, r.Title()) },
	)
}

func definiteStartError(err error) bool {
	return inboxreconcile.DefiniteStartError(err, errNoInboxMachine, ErrNoDevice, models.ErrInboxLauncherIncompatible)
}

// nextInboxStart is when a start that answered without a conversation is tried again, or why it is not. A definite refusal
// fails at once; one whose result is unknown is tried again until its attempts are used up.
func nextInboxStart(lang i18n.Lang, err error, attempts int, now time.Time) (retryAt *time.Time, reason string) {
	retryAt, key := inboxreconcile.StartFailureDecision(err, attempts, inboxAgentStartMaxAttempts,
		inboxAgentStartBackoff, now, true, models.ErrInboxLauncherIncompatible, errNoInboxMachine, ErrNoDevice)
	if retryAt == nil {
		reason = i18n.T(lang, key)
	}
	return retryAt, reason
}

// sweepInboxAgents settles the events' conversations: one looking that ended its turn without a suggestion (after its
// first minute) or ran past the timeout fails, so does one whose sub-session ran past four timeouts. A turn woken from
// waiting instead returns to waiting with its next check time. A start the manager did not live to record goes back to
// the queue (the event's id finds its conversation).
func (s *Service) sweepInboxAgents(ctx context.Context, cfg InboxAgentConfig, now time.Time) {
	turns, changed := s.inbox.OpenTurns(now, now.Add(-inboxAgentStartWait-time.Minute))
	notices := map[*ledger.Write]assistantwire.Notification{}
	for _, it := range turns {
		t, ok := s.inbox.Turn(it)
		if !ok {
			continue
		}
		end, w := s.judgeInboxTurn(ctx, t, cfg, now)
		if end != nil {
			var n *assistantwire.Notification
			if w, n = t.End(*end, now); n != nil {
				notices[w] = *n
			}
		}
		if w != nil {
			changed = append(changed, w)
		}
	}
	// Undone, a settled conversation is still running in memory: the next sweep settles it again.
	s.saveWrites(ctx, changed, "its settled conversation")
	for w, n := range notices {
		if !w.Undone() {
			sendInboxAutoAgentNotification(ctx, s, n)
		}
	}
}

// judgeInboxTurn finds out how the turn ended; nil when it goes on. A retry whose Agent is gone goes on at once, with
// the write to save.
func (s *Service) judgeInboxTurn(ctx context.Context, t ledger.Turn, cfg InboxAgentConfig, now time.Time) (*ledger.TurnEnd, *ledger.Write) {
	failed := func(key string, waiting, again, settled bool) (*ledger.TurnEnd, *ledger.Write) {
		end := ledger.TurnFailed(i18n.T(s.lang(ctx), key), waiting, again, settled)
		return &end, nil
	}
	machine, session := t.Conversation()
	switch t.State() {
	case HandlingAgent:
		if link := t.Agent(); link != nil {
			sess, found, reachable := s.inboxAgentSession(ctx, link.MachineID, link.SessionID)
			if reachable && found {
				// This also repairs a stop report lost in a restart. Known unsettled work (or an undone stop) waits for the
				// next pass and is never timed out now; a stop that was told returned the item to its conversation.
				if !s.recordInboxAgentStops(ctx, sess) || !t.StillWithAgent() {
					return nil, nil
				}
			} else if t.AskedAgain() && reachable {
				return nil, t.Retry(cfg, now)
			}
		}
		// Only a session known to be unsettled waits past this bound. A link evicted by the chain cap, a session the
		// node definitively says is gone, or an unreachable node keeps the old four-timeout fallback instead of hanging.
		if t.Longer(4*agentTimeout(cfg), now) {
			return failed("assistant-inbox_agent.timeout", false, false, false)
		}
	case HandlingLooking:
		if t.Longer(agentTimeout(cfg), now) {
			return failed("assistant-inbox_agent.timeout", t.FromWaiting(), false, false)
		}
		if !t.Longer(time.Minute, now) {
			return nil, nil
		}
		sess, found, reachable := s.inboxAgentSession(ctx, machine, session)
		wake, ready := t.Told()
		action := inboxreconcile.EvaluateLookingSweep(wake, ready, sess, found, reachable)
		if action == inboxreconcile.SweepSessionGone() {
			end := ledger.TurnGone()
			return &end, nil
		}
		if key := inboxreconcile.SweepFailureReasonKey(action, sess); key != "" {
			again := action == inboxreconcile.SweepRetryTurn()
			if again || action == inboxreconcile.SweepTurnFailed() {
				s.models().RecordInboxSessionUpstreamFailure(ctx, machine, sess, now)
			}
			return failed(key, t.FromWaiting(), again, true)
		}
	}
	return nil, nil
}

// inboxAgentFor is what the AI twin's first message is made of, but the knowledge base's part.
func (b *inboxBook) inboxAgentFor(it *InboxItem, owner string, linked *prompts.InboxTask, larkDefault int, loc *time.Location) prompts.InboxAgent {
	return b.inboxAgentForIn(it, owner, linked, larkDefault, loc, answerLanguage(string(b.UserLang())))
}

func (b *inboxBook) inboxAgentForIn(it *InboxItem, owner string, linked *prompts.InboxTask, larkDefault int, loc *time.Location, language string) prompts.InboxAgent {
	a := prompts.InboxAgent{Language: language, Owner: owner, EventID: it.ID, Title: it.Title, Item: b.promptItemIn(it, language), Task: it.Agent.Task, Reason: it.Agent.Reason,
		Linked: linked}
	a.Resumed = len(it.Agent.Lost) > 0
	if a.Resumed || it.Agent.HasRetryNote() {
		a.Recap = it.Recap
		a.Chain = inboxreconcile.CollectMapped(it.Chain, func(e InboxChainEntry) (string, bool) { return chainLine(e, loc), true })
	}
	a.Notes = inboxreconcile.CollectFiltered(it.Agent.Pending,
		func(n inboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages },
		func(n inboxNote) string { return renderNoteIn(n, owner, language) })
	b.agentSourceRefLocked(it, larkDefault).ApplyToInboxAgent(&a)
	return a
}

// twinPlace is the tone-card place the AI twin in conversation sessionID writes at (its item's target) when twin, with its
// first message's card; busy while the book is held (TryLock: a send made under b.mu must not wait), known false for an unknown item.
func (s *Service) twinPlace(sessionID string, twin bool) (p assistantwire.TonePlace, first proto.ToneCardRef, known, busy bool) {
	if !twin {
		return p, first, false, false
	}
	it, known, busy := s.inbox.ConversationItem(sessionID)
	if !known {
		return p, first, false, busy
	}
	return ownerstyle.TonePlace(s.inbox.ownerStyleTargetLocked(&it)), it.Agent.ToneCard, true, false
}

// inboxDraftWait bounds how long a draft waits for its agent's start to record the conversation (agentStarting).
var inboxDraftWait = 15 * time.Second

// messageCardOf is the card for an item whose draft is about a task; nil when it is about none. Under b.mu.
func messageCardOf(it *InboxItem) *MessageCard {
	if it.Agent == nil || it.Agent.TodoID == "" || it.Agent.Draft == "" {
		return nil
	}
	return &MessageCard{TodoID: it.Agent.TodoID, Source: it.Source, Account: it.AccountName, Chat: it.Title, Sender: it.Sender,
		Text: clip(strings.TrimSpace(it.Preview), 400), Draft: it.Agent.Draft, MessageVersion: it.Last, Card: proto.ReplyDraftCard()}
}

// inboxSentAt finds completed replies Persona recorded as sent. The filing reason alone also covers replies made in the source.
func (s *Service) inboxSentAt(ctx context.Context, ids []string) map[string]time.Time {
	return s.inboxCardDoneAt(ctx, ids, true)
}

// inboxFiledAt finds each item's own filing time. An unfinished merged member has none, even when it is not open.
func (s *Service) inboxFiledAt(ctx context.Context, ids []string) map[string]time.Time {
	return s.inboxCardDoneAt(ctx, ids, false)
}

// inboxCardDoneAt keeps closed drafts filed for as long as their history is stored, including after memory eviction
// and for merged members whose survivor was filed.
func (s *Service) inboxCardDoneAt(ctx context.Context, ids []string, sentOnly bool) map[string]time.Time {
	if s.inboxReady(ctx) != nil {
		return map[string]time.Time{}
	}
	sentTime := func(it *InboxItem) *time.Time { return it.RepliedDoneAt() }
	out, err := feed.ResolveCardDoneAt(ids, sentOnly,
		func(id string) (*time.Time, *time.Time, string, bool) {
			return s.inbox.CardDoneFacts(id)
		},
		func(missing []string) ([][]byte, error) {
			if st := s.inboxDB(); st != nil {
				return st.DoneInboxItemsByID(ctx, missing)
			}
			return nil, nil
		},
		func(raw []byte) (string, *time.Time, *time.Time, bool) {
			var it InboxItem
			if json.Unmarshal(raw, &it) != nil || it.ID == "" {
				return "", nil, nil, false
			}
			return it.ID, it.DoneAt, sentTime(&it), true
		})
	if err != nil {
		s.logf("inbox: read card history: %v", err)
	}
	return out
}

// ActiveTasks are the tasks going on, as the inbox's judge and AI twin link messages to them.
func (s *Service) ActiveTasks(ctx context.Context) []prompts.InboxTask { return s.activeTasks(ctx) }

func (s *Service) inboxSuggestedTasks(ctx context.Context, itemID, confirmedTodoID string, linked map[string]*prompts.InboxTask) []prompts.InboxSuggestedTask {
	reader := s.inboxTodoLinkReader()
	if reader == nil || itemID == "" {
		return nil
	}
	rows, err := reader(ctx, []string{itemID})
	if err != nil {
		return nil
	}
	return taskapp.BuildSuggestedInboxTasks(rows, itemID, confirmedTodoID, func(taskID string) (prompts.InboxTask, bool) {
		if t := linked[taskID]; t != nil {
			return *t, true
		}
		if t, ok := s.todoNow(taskID); ok && !t.Cancelled() && !isAskTodo(t.ID) && !t.isConcern() && t.ItemType != db.ItemTypePersonal {
			return inboxreconcile.SuggestedInboxTask(t.ID, t.Title, t.DoneAt != nil), true
		}
		return prompts.InboxTask{}, false
	})
}

func (s *Service) inboxRetryRoutes() {
	s.handle("POST /api/v1/inbox/{id}/retry", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) && r.Header.Get(RoleHeader) != roleExtension {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		if !inboxItemUp(s, w, r) {
			return
		}
		it, status, code, err := s.retryInboxHandling(r.Context(), r.PathValue("id"))
		if status == http.StatusConflict {
			body := apierr.LocalizedBody(status, code, err, i18n.OfWriter(w))
			body["item"] = it
			apierr.WriteBody(w, status, body)
		} else if err != nil {
			apierr.Write(w, status, err)
		} else {
			apierr.WriteJSON(w, it)
		}
	})
}

// retryInboxHandling takes an open failed item once and saves its recovery before scheduling any work.
func (s *Service) retryInboxHandling(ctx context.Context, id string) (InboxItem, int, string, error) {
	inboxCfg := s.inboxConfig(ctx)
	cfg := inboxCfg.Agent
	policy := record.CompileReplyPolicy(inboxCfg.ReplyPolicy)
	out, err := s.inbox.Retry(ctx, id, cfg.Enabled, policy, time.Now().UTC())
	switch {
	case err == nil:
		s.handInbox(ctx)
		return out, http.StatusOK, "", nil
	case errors.Is(err, ledger.ErrNoItem):
		return out, http.StatusNotFound, "", err
	case errors.Is(err, ledger.ErrRetryStale):
		return out, http.StatusConflict, "inbox_retry_stale", err
	case errors.Is(err, ledger.ErrRetryOff), errors.Is(err, ledger.ErrRetryNever):
		return out, http.StatusConflict, "inbox_retry_disabled", err
	case errors.Is(err, record.ErrReplyPolicyBlocked):
		return out, http.StatusConflict, assistantwire.CodeInboxReplyPolicyBlocked, err
	}
	return out, http.StatusServiceUnavailable, "", err
}

// An Agent linked by an item's agent chain entry reports each settled stop back to that item. The chain entry's At
// keeps the display order; its TurnAt is the node's activity time, the only clock the once-per-stop check compares.
// That makes the check survive a manager restart without mixing the hub's and the node's clocks.

// inboxAgentTurnSettled is called after a turn stayed still. Look up the session again: more input or background work
// may have arrived during the settle window. Failed turns count as stopped, as they do in spawnedTurnSettled.
func (s *Service) inboxAgentTurnSettled(ctx context.Context, machine, sid string) {
	if s.inboxReady(ctx) != nil || !s.inbox.HasAgentLink(machine, sid) {
		return
	}
	sess, ok := s.decoratedSession(machine, sid)
	if !ok {
		sess, ok = s.session(ctx, machine, sid)
	}
	if !ok {
		return
	}
	sess.MachineID = machine
	s.recordInboxAgentStops(ctx, sess)
}

// inboxAgentStopState is the same settled check as spawnedTurnSettled, plus the node's own queued input and any wait
// for the user (blocked, needs_you or a pending interaction). A failure is a stop even with queued or background work.
func (s *Service) inboxAgentStopState(sess proto.Session) (settled, failed bool, detail string) {
	turnError, _ := latestTurnError(sess)
	return inboxreconcile.AgentStopState(sess, turnError, s.queuedFor(sess.SessionID), backgroundRunning(sess))
}

// recordInboxAgentStops records sess's current stop once on every open item that links it. Each item has its own
// marker and notification: two matters may deliberately share an Agent. A save that is undone does not wake anyone.
// False means it stopped being settled, or a write was undone; sweep must wait for the next pass rather than turn an
// unrecorded stop into a timeout. Task supervision notices are independent and never replace the Inbox wake.
func (s *Service) recordInboxAgentStops(ctx context.Context, sess proto.Session) bool {
	settled, failed, detail := s.inboxAgentStopState(sess)
	if !settled {
		return false
	}
	if key := inboxreconcile.SessionUpstreamFailureReasonKey(sess); failed && key != "" {
		detail = i18n.T(s.lang(ctx), key)
	}
	told := s.inbox.AgentStopped(ctx, ledger.NewAgentStop(sess, failed, detail), s.inboxConfig(ctx).Agent, time.Now().UTC())
	for _, it := range told.Tell() {
		s.tellSoon(ctx, it)
	}
	for _, n := range told.Notify() {
		sendInboxAutoAgentNotification(ctx, s, n)
	}
	return told.Saved()
}

// inboxSessionDeleted reports whether (machine, sid) is recorded deleted in Persona's deletion ledger.
func inboxSessionDeleted(ctx context.Context, s *Service, machine, sid string) bool {
	if sid == "" {
		return false
	}
	if machine == "" {
		if st, ok := s.store().(durableConversationDeletions); ok {
			deleted, err := st.ConversationDeletedID(ctx, sid)
			return err == nil && deleted
		}
		rows, err := s.deletedConversationsSnapshot(ctx)
		return err == nil && inboxreconcile.MapKeySet(rows, func(r deletedConversation) string { return r.ID })[sid]
	}
	_, deleted, err := s.deletedConversation(ctx, machine, sid)
	return err == nil && deleted
}

// inboxAgentSession separates an unreachable/unlisted node or unconfirmed cache miss from a reachable
// node authoritatively confirming the session is gone or deleted.
func (s *Service) inboxAgentSession(ctx context.Context, machine, sid string) (sess proto.Session, found, reachable bool) {
	if inboxSessionDeleted(ctx, s, machine, sid) {
		return proto.Session{}, false, true
	}
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, machine, DeviceSessionGet, map[string]any{"session_id": sid}, &res); err != nil {
		return proto.Session{}, false, inboxreconcile.SessionSendGone(err)
	}
	if !res.OK {
		if s.logicalHistory().PhysicalDevices() == nil {
			return proto.Session{}, false, true
		}
		if !s.currentConnectionListed(machine) {
			return proto.Session{}, false, false
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		infoErr := s.call(cctx, machine, "session.info", map[string]any{"session_id": sid}, nil)
		cancel()
		return proto.Session{}, false, inboxreconcile.SessionInfoConfirmedMissing(infoErr)
	}
	if res.Session.IsDeleted() {
		return proto.Session{}, false, true
	}
	res.Session.MachineID = machine
	return res.Session, true, true
}
