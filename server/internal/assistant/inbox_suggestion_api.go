package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- POST /api/v1/inbox/{id}/suggestion ----

// Actions on a suggestion.
const (
	suggestConfirm  = "confirm"
	suggestReject   = "reject"
	suggestInstruct = "instruct"
)

type suggestionReq struct {
	Version int     `json:"version"`
	Action  string  `json:"action"`
	Text    *string `json:"text"`
	// Changes is the exact document-move selection a legacy mirror confirmation made. Nil preserves the card's stored
	// selection; a non-nil empty slice explicitly deselects every stored move.
	Changes *[]DocChange `json:"changes,omitempty"`
	// Due is a to-do suggestion's due time as the user left it (a day or a moment, "" none); absent keeps the suggestion's.
	Due            *string         `json:"due"`
	Section        *string         `json:"section,omitempty"`
	StartNew       *bool           `json:"start_new,omitempty"`
	Readonly       *bool           `json:"readonly,omitempty"`
	ClientID       string          `json:"client_id"`
	SelectedSender proto.SenderKey `json:"selected_sender,omitempty"`
}

var errAnswerOnly = requestrole.ErrAnswerOnly

func (s *Service) inboxSuggestionRoutes() {
	s.handle("POST /api/v1/inbox/{id}/suggestion", func(w http.ResponseWriter, r *http.Request) {
		if !inboxItemUp(s, w, r) {
			return
		}
		var in suggestionReq
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if key := inboxreconcile.ValidateSuggestionAction(in.Action, in.Text); key != "" {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish(key))
			return
		}
		if !inboxcontext.CheckExtensionSuggestionConfirm(w, r, in.Action, suggestConfirm) {
			return
		}
		if in.SelectedSender != "" && !ownFullDevice(r) {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		it, err := s.actOnSuggestion(r.Context(), r.PathValue("id"), in, fullRole(r))
		if err == nil {
			apierr.WriteJSON(w, it)
			return
		}
		if inboxreconcile.WriteSuggestionRouteError(w, err, it, it.ID != "", ledger.ErrNoItem,
			record.ErrSuggestionStale, record.ErrItemDone, record.ErrInvalidSender, errInboxSenderChanged, errAnswerOnly,
			errInboxTodoSection, record.ErrMailReplyTargetChanged, record.ErrReplyPolicyBlocked, errors.As(err, new(errSuggestion))) {
			return
		}
		if !s.writeInboxSendError(w, r, "suggestion", r.PathValue("id"), err, it) {
			status, body := apierr.NodeSendError(w, inboxreconcile.NormalizeSuggestionSendErr(err, db.ErrConversationDeleted, ErrNoDevice))
			if it.ID != "" {
				body["item"] = it
			}
			apierr.WriteBody(w, status, body)
		}
	})
}

// actOnSuggestion confirms, rejects or answers the item's current suggestion, at the version the user saw. An
// instruction at version 0 is also accepted when no suggestion is current. full is false for an answer-only device
// (the watch): it may only confirm a reply or a conclusion, as text.
func (s *Service) actOnSuggestion(ctx context.Context, id string, in suggestionReq, full bool) (InboxItem, error) {
	if in.SelectedSender != "" {
		if !full {
			return InboxItem{}, errAnswerOnly
		}
		if in.Action != suggestConfirm || !validSelectedSenderKey(in.SelectedSender) {
			return InboxItem{}, record.ErrInvalidSender
		}
	}
	inboxCfg := s.inboxConfig(ctx)
	haveFreshCfg := false
	var preVeto *InboxReplyPolicySnapshot
	var vetoErr error
	b := &s.inbox
	if in.Action == suggestConfirm {
		p, out, err := b.PreviewConfirm(id, in.Version, in.Text, in.SelectedSender, in.Changes)
		if err != nil {
			return out, err
		}
		if p.Covered() {
			if inboxCfg, preVeto, vetoErr, out, err = s.authorizeConfirm(ctx, id, in, full, p); err != nil {
				return out, err
			}
			haveFreshCfg = true
		} else if p.Found() {
			// Local to-do/conclusion operations need fresh configuration only when a visibility boundary is configured.
			// With no such boundary, retain upstream's behavior during a reply-policy configuration outage.
			freshCfg, err := s.inboxConfigFresh(ctx)
			if err == nil {
				inboxCfg, haveFreshCfg = freshCfg, true
			} else if inboxCfg.Visibility != nil {
				return InboxItem{}, record.ErrCannotReply
			}
		}
	}
	answer := ledger.NewResponse(in.Version, in.Text, ledger.NewReplyRules(inboxCfg.ReplyPolicy, inboxCfg.Visibility))
	if !full {
		answer = answer.AnswerOnly(haveFreshCfg && !inboxCfg.AgentPrefixesUnreadable, inboxCfg.AgentPrefixes)
	}
	var todoFields db.PersonalTodoFieldsEdit
	var fieldsErr error
	if in.Action == suggestConfirm {
		if out, reply, err := s.confirmSuggestionReply(ctx, id, answer, in, preVeto, vetoErr); reply {
			return out, err
		}
		if in.SelectedSender != "" {
			out, _ := b.SnapshotItemListed(id)
			return out, record.ErrInvalidSender
		}
		todoFields, fieldsErr = inboxTodoFields(in.Section)
	}
	a, out, err := b.Respond(ctx, id, in.Action, answer, inboxCfg.Agent.Enabled, fieldsErr)
	if err != nil {
		return out, err
	}
	it, g := a.Item(), a.Suggestion()
	to, note, title := a.Handed()
	if !a.Execute() {
		if a.Tell() {
			s.tellSoon(ctx, it)
		}
		if note != nil {
			s.tellHandoff(ctx, id, title, *to, *note)
		}
		if a.Archived() {
			settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerArchived)
		}
		return out, nil
	}
	text, edited := a.Text()
	switch {
	case g.Kind == SuggestAgent && to != nil:
		return s.confirmHandedAgent(ctx, it, g, text, edited, in.StartNew, in.Readonly, *to, title)
	case g.Kind == SuggestAgent:
		return s.confirmAgent(ctx, it, g, text, edited, in.StartNew, in.Readonly)
	case g.Kind == SuggestHandoff:
		return s.confirmHandoff(ctx, it, g, text, edited, in.ClientID)
	case g.Kind == SuggestTodo:
		due := g.Due
		if in.Due != nil {
			due = strings.TrimSpace(*in.Due)
		}
		out, err := s.confirmTodo(ctx, it, text, due, todoFields, a.Note())
		if err != nil {
			b.GiveBack(it, g)
		}
		return out, err
	}
	return InboxItem{}, record.ErrSuggestionStale
}

// authorizeConfirm reads the rules a confirmed reply or Agent start goes by, and judges the user's own text under them.
// The edit veto runs before consuming any card or reserving a send, and a second fresh read closes a policy transition
// during its model call. A veto that is to be recorded on the reply comes back as judgeErr.
func (s *Service) authorizeConfirm(ctx context.Context, id string, in suggestionReq, full bool, p ledger.ConfirmPreview) (cfg assistantwire.InboxConfig, judged *InboxReplyPolicySnapshot, judgeErr error, out InboxItem, err error) {
	b := &s.inbox
	unread := func(fallback error) error {
		if !full {
			return errAnswerOnly
		}
		return fallback
	}
	before, readErr := s.inboxConfigFresh(ctx)
	if readErr != nil {
		err = unread(record.ErrReplyPolicyBlocked)
		return
	}
	if item, hidden := b.Excluded(id, before.Visibility); hidden {
		out, err = item, record.ErrCannotReply
		return
	}
	legacy, refusal := inboxsend.IsLegacyReplyPolicyConfig(before.ReplyPolicy), record.ErrReplyPolicyBlocked
	if legacy {
		refusal = record.ErrReplyPolicyDenied
		judgeErr = s.vetoEditedReply(ctx, id, in, before.ReplyPolicy)
	} else if subject, edited := p.Edited(); edited {
		if policy := record.CompileReplyPolicy(before.ReplyPolicy); b.PolicyCovers(id, policy) {
			judged, judgeErr = s.gateReplyPolicySend(ctx, policy, subject, strings.TrimSpace(*in.Text))
		}
	}
	if cfg, readErr = s.inboxConfigFresh(ctx); readErr != nil {
		err = unread(refusal)
		return
	}
	moved, item, hidden := b.RulesMoved(id, ledger.NewReplyRules(before.ReplyPolicy, before.Visibility), ledger.NewReplyRules(cfg.ReplyPolicy, cfg.Visibility))
	switch {
	case hidden != nil:
		out, err = item, hidden
	case legacy && judgeErr != nil:
		err = judgeErr
	case judgeErr != nil && p.Reply() && !moved && record.CompileReplyPolicy(cfg.ReplyPolicy).Enabled() && reflect.DeepEqual(before.ReplyPolicy, cfg.ReplyPolicy):
		// the refusal is recorded on the reply's attempt
	case judgeErr != nil || moved || b.AgentRefused(id, in.Version, cfg.ReplyPolicy):
		err = refusal
	}
	return
}

func executeInboxAgentConfirm(ctx context.Context, s *Service, it *InboxItem, g *InboxSuggestion, text, callerSession string,
	startNewOverride, readonlyOverride *bool, auto bool, queryFresh func(context.Context) (assistantwire.InboxConfig, error), hs *handoffStart) (continued bool, machine, session string, turnFloor *time.Time, aborted bool, abortedOut InboxItem, err error) {
	hubMachine := s.settings(ctx).MachineID
	continueSession, effectiveReadonly := inboxreconcile.ResolveAgentConfirmOverrides(g.SessionID != "", g.Readonly, startNewOverride, readonlyOverride)
	launchPrompt := text
	if auto {
		launchPrompt = inboxautoagent.WrapPrompt(text)
	}
	var priorStopTurnAt *time.Time
	linked, cwd := false, ""
	if continueSession {
		machine, session = g.MachineID, g.SessionID
		linked, priorStopTurnAt = s.inbox.LinkedAgent(it, machine, session)
	} else {
		machine = cmp.Or(g.MachineID, hubMachine)
		cwd, _, _ = guardInboxAgentCwd(ctx, s, callerSession, machine, g.Cwd, "~", false)
		cwd = cmp.Or(cwd, "~")
	}
	loc := s.location(ctx)
	// Settings resolution can block. Reauthorize the live item and exact suggestion immediately before launch/send.
	freshCfg, cfgErr := queryFresh(ctx)
	if cfgErr != nil {
		err = record.ErrReplyPolicyBlocked
	} else {
		aborted, abortedOut, err = s.inbox.MayStartAgent(ctx, it, g, auto, freshCfg.Agent, ledger.NewReplyRules(freshCfg.ReplyPolicy, freshCfg.Visibility), time.Now(), loc)
		if aborted {
			return continueSession, machine, session, nil, true, abortedOut, nil
		}
	}
	if err != nil {
		return continueSession, machine, session, nil, false, InboxItem{}, err
	}
	continued, machine, session, turnFloor, err = inboxreconcile.DispatchAgentConfirm(
		continueSession, machine, cwd, session, launchPrompt, g.Tier, g.Model, effectiveReadonly, linked, priorStopTurnAt,
		func(m, sid string) bool { return inboxSessionDeleted(ctx, s, m, sid) },
		func(m, sid string) (proto.Session, bool, bool) { return s.inboxAgentSession(ctx, m, sid) },
		func(args json.RawMessage) error {
			_, err := s.runTool(withInboxAgentResume(outboundonce.WithOwnerConfirmed(ctx)), hubMachine, callerSession, "agent_send", args)
			return err
		},
		func(args json.RawMessage) error {
			runCtx := outboundonce.WithOwnerConfirmed(ctx)
			if hs != nil {
				runCtx = context.WithValue(runCtx, handoffStartKey{}, hs)
			}
			_, err := s.runTool(runCtx, hubMachine, callerSession, "agent_start", args)
			return err
		},
	)
	return continued, machine, session, turnFloor, false, InboxItem{}, err
}

// confirmAgent starts or continues the Agent with the confirmed instruction: new starts use agent_start with
// optional tier/model/readonly routing, while verified ChainAgent continuations use agent_send (with resume).
func (s *Service) confirmAgent(ctx context.Context, it *InboxItem, g *InboxSuggestion, text string, edited bool, startNewOverride, readonlyOverride *bool) (InboxItem, error) {
	return startConfirmedInboxAgent(ctx, s, it, g, text, edited, false, startNewOverride, readonlyOverride)
}

func startConfirmedInboxAgent(ctx context.Context, s *Service, it *InboxItem, g *InboxSuggestion, text string, edited, auto bool, startNewOverride, readonlyOverride *bool) (InboxItem, error) {
	self := s.inbox.ItemConversation(it)
	continued, machine, session, turnFloor, aborted, abortedOut, err := executeInboxAgentConfirm(ctx, s, it, g, text, self, startNewOverride, readonlyOverride, auto, s.queryInboxConfig, nil)
	if aborted {
		return abortedOut, nil
	}
	end := s.inbox.AgentStartEnded(ctx, it, self, ledger.NewAgentStart(auto, continued, machine, session, turnFloor, text, edited, err), s.inboxConfig(ctx).Agent.Enabled, time.Now())
	if stop := end.Stop(); stop != nil {
		go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{*stop})
		return end.Item(), nil
	}
	if n := end.Notify(); n != nil {
		sendInboxAutoAgentNotification(ctx, s, *n)
	}
	if err == nil {
		s.tellSoon(ctx, it)
	}
	return end.Item(), err
}

func reconcileInboxAutoStarts(ctx context.Context, s *Service) {
	b := &s.inbox
	if !b.Loaded() {
		return
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		cfg = s.inboxConfig(ctx)
	}
	loc, now := s.location(ctx), time.Now()
	b.ReconcileAutoStarts(ctx, cfg.Agent, now, loc)
	syncInboxAutoStartWake(s, cfg.Agent, now)
}

func clearInboxDebouncesForCfg(ctx context.Context, s *Service, cfg InboxAgentConfig, now time.Time, only ...inboxMove) {
	b := &s.inbox
	if !inboxautoagent.HasAnyChatDebounce(cfg) {
		b.debounceWake.Stop()
	}
	var among func(id, last string) bool
	if len(only) > 0 {
		among = func(id, last string) bool { return slices.Contains(only, inboxMove{id, last}) }
	}
	b.EndQuiet(ctx, now, func(it *InboxItem) bool { return inboxItemDebounceEnabled(b, it, cfg, now) }, among)
}

func syncInboxDebounceWake(s *Service, cfg InboxAgentConfig, now time.Time) {
	b := &s.inbox
	if !b.Loaded() || !(cfg.Enabled && inboxautoagent.HasAnyChatDebounce(cfg)) {
		b.debounceWake.Stop()
		return
	}
	inboxautoagent.SyncFutureDebounceWake(&b.debounceWake, b.QuietEnds(), now, func() { s.handInbox(s.runCtx()) })
}

func syncInboxAutoStartWake(s *Service, cfg InboxAgentConfig, now time.Time) {
	b := &s.inbox
	if !b.Loaded() || !(cfg.Enabled) {
		b.autoStartWake.Stop()
		return
	}
	inboxautoagent.SyncFutureDebounceWake(&b.autoStartWake, b.AutoStarts(), now, func() { checkInboxAutoAgents(s.runCtx(), s, time.Now(), false) })
}

func syncInboxDeliveryWake(s *Service, cfg InboxAgentConfig, now time.Time) {
	b := &s.inbox
	if !b.Loaded() || !(cfg.Enabled && !s.stopping.Load()) {
		b.deliveryWake.Stop()
		return
	}
	inboxautoagent.SyncFutureDebounceWake(&b.deliveryWake, b.DeliveryEnds(), now, func() {
		if !s.stopping.Load() {
			s.handInbox(s.runCtx())
		}
	})
}

func checkInboxAutoAgents(ctx context.Context, s *Service, now time.Time, wakeDebounced ...bool) {
	b := &s.inbox
	if !b.Loaded() {
		return
	}
	cands, debounceDeadlines, running := b.AutoStartsPlanned()
	if (len(wakeDebounced) == 0 || wakeDebounced[0]) && len(debounceDeadlines) > 0 {
		inboxautoagent.CollectDebounceWake(&b.debounceWake, debounceDeadlines, now, func() { s.handInbox(s.runCtx()) })
	}
	if len(cands) == 0 {
		b.autoStartWake.Stop()
		return
	}
	loc := s.location(ctx)
	inboxautoagent.RunDueAutoStartSweep(cands,
		ledger.AutoStart.At, ledger.AutoStart.ID, now, running,
		func() (assistantwire.InboxConfig, bool) { c, err := s.inboxConfigFresh(ctx); return c, err == nil },
		func(c assistantwire.InboxConfig) bool { return c.Agent.Enabled },
		func(c assistantwire.InboxConfig) int { return inboxautoagent.AutoAgentConcurrency(c.Agent) },
		func() { reconcileInboxAutoStarts(ctx, s) },
		func(c assistantwire.InboxConfig) { syncInboxAutoStartWake(s, c.Agent, time.Now()) },
		func(cand ledger.AutoStart, stepCfg assistantwire.InboxConfig) {
			it, g, ok := b.BeginAutoStart(ctx, cand, stepCfg.Agent, ledger.NewReplyRules(stepCfg.ReplyPolicy, stepCfg.Visibility), now, loc)
			if !ok {
				return
			}
			_, _ = startConfirmedInboxAgent(ctx, s, it, &g, g.Text, false, true, nil, nil)
			b.EndAutoStart(cand.ID())
		})
}

func notifyAutoAgentReady(ctx context.Context, s *Service, id string, version, triggerSeq int) {
	if r, ok := s.inbox.AgentReady(id, version, triggerSeq); ok {
		sendInboxAutoAgentNotification(ctx, s, r.Notice())
		r.Told(ctx)
	}
}

func sendInboxAutoAgentNotification(ctx context.Context, s *Service, n assistantwire.Notification) {
	if s.hub == nil {
		return
	}
	if _, err := s.hub.NotifyRequest(ctx, NotifyRequest{Notification: n}); err != nil {
		s.logf("inbox auto-agent notification %s: %v", n.ID, err)
	}
}
