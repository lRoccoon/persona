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
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext/history"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	outboundIdentityKey     = "assistant.outbound_identity"
	outboundVoiceGateKey    = "assistant.outbound_voice_gate"
	outboundComposeModeKey  = "assistant.outbound_compose_mode"
	outboundDocBriefModeKey = "assistant.outbound_doc_brief_mode"
)

func outboundVoiceGateMode(s *Service, ctx context.Context) proto.OutboundVoiceGateMode {
	return outboundvoice.ResolveGateMode(s.settings(ctx).OutboundVoiceGate, s.hello(ctx).Assistant.OutboundVoiceGate)
}
func outboundComposeMode(s *Service, ctx context.Context) outboundcompose.Mode {
	return outboundcompose.ResolveMode(s.settings(ctx).OutboundComposeMode, s.hello(ctx).Assistant.OutboundComposeMode)
}
func outboundDocBriefMode(s *Service, ctx context.Context) outboundcompose.Mode {
	return outboundcompose.ResolveMode(s.settings(ctx).OutboundDocBriefMode, s.hello(ctx).Assistant.OutboundDocBriefMode)
}

type outboundComposeHost struct {
	platform.Base
	s *Service
}

var _ outboundcomposeadapt.Host = outboundComposeHost{}

func (h outboundComposeHost) ComposeModel(ctx context.Context) *ai.Client {
	c, _, _ := h.s.models().ResolveDirectPurposeClientFailFast(ctx, models.PurposeOutboundCompose, "outbound_compose")
	return c
}
func (h outboundComposeHost) ComposeMode(ctx context.Context) outboundcompose.Mode {
	return outboundComposeMode(h.s, ctx)
}
func (h outboundComposeHost) DocBriefMode(ctx context.Context) outboundcompose.Mode {
	return outboundDocBriefMode(h.s, ctx)
}
func (h outboundComposeHost) DocPreparePrivate(ctx context.Context, machine, session, content string) bool {
	return h.s.outboundSessionRestricted(ctx, machine, session) || h.s.outboundShadowPrivacyBlocked(ctx, content)
}
func (h outboundComposeHost) Knowledge() (*kb.Engine, string) {
	if h.s.knowledge == nil {
		return nil, ""
	}
	return h.s.knowledge.Current(), h.s.knowledge.Dir()
}
func (h outboundComposeHost) ActiveTodoContext(ctx context.Context, machine, session, explicitTodoID string) (outboundcomposeadapt.TodoContext, bool) {
	t, ok := h.s.openTodoOfAgent(machine, session)
	if !ok && explicitTodoID != "" {
		t, ok, _ = h.s.todo(ctx, explicitTodoID)
	}
	if !ok {
		return outboundcomposeadapt.TodoContext{}, false
	}
	return outboundcomposeadapt.NewTodoContext(t.ID, t.Title, t.Notes, t.Project, h.s.todoRestrictedForOutbound(ctx, machine, t)), true
}
func (s *Service) todoRestrictedForOutbound(ctx context.Context, machine string, t Todo) bool {
	if s.ownerStyleTodoBlocked(ctx, t) || s.todoPolicyBlocked(ctx, machine, t) || s.todoPolicy(ctx, t).Strictness() > 0 || (t.Origin != "" && s.selfPolicy(ctx, t.Origin).Strictness() > 0) {
		return true
	}
	for _, sp := range t.Spaces {
		if s.trackPolicy(ctx, sp.Space).Strictness() > 0 || (identity.SpaceAt(sp.Space) != "" && s.trackPolicy(ctx, identity.SpaceAt(sp.Space)).Strictness() > 0) {
			return true
		}
	}
	for _, ag := range t.Agents {
		if (ag.Cwd != "" && identity.SpaceAt(ag.Cwd) != "" && s.trackPolicy(ctx, identity.SpaceAt(ag.Cwd)).Strictness() > 0) || (ag.SessionID != "" && s.selfPolicy(ctx, ag.SessionID).Strictness() > 0) || (ag.MachineID != "" && ag.SessionID != "" && s.meetingHooks().JustMeNow(ag.MachineID, ag.SessionID)) {
			return true
		}
	}
	return false
}

func (s *Service) outboundComposers() *outboundcomposeadapt.Component {
	if c := s.backgroundComponents.outboundCompose.Load(); c != nil {
		return c
	}
	s.backgroundComponents.outboundCompose.CompareAndSwap(nil, outboundcomposeadapt.New(outboundComposeHost{Base: s, s: s}, outboundcomposeadapt.WithDocPolicy(outboundComposeHost{Base: s, s: s}), outboundcomposeadapt.WithHookProviders(s.ext), outboundcomposeadapt.WithModuleSwitchOn(func(id string) bool { return s.moduleRuntime.Current().Switch().On(id) }), outboundcomposeadapt.WithOwnerStyleSamples(func(ctx context.Context, ch, tgt, acct string, grp, bf bool, n int) ([]string, bool) {
		if s.knowledge == nil {
			return nil, false
		}
		return s.ownerstyle().PureOwnerSamplesForIM(ctx, ch, tgt, acct, grp, bf, n)
	})))
	return s.backgroundComponents.outboundCompose.Load()
}

func (s *Service) outboundShadowPrivacyBlocked(ctx context.Context, text string) bool {
	privMode, err := s.outboundPrivacyMode(ctx)
	return err != nil || privMode == privacyModel || outboundtext.PrivacySignal(text)
}
func (s *Service) outboundSessionRestricted(ctx context.Context, machine, session string) bool {
	if session == "" {
		return false
	}
	if s.meetingHooks().JustMeNow(machine, session) || s.selfPolicy(ctx, session).Strictness() > 0 || s.outboundSendBlocked(ctx, machine, session) {
		return true
	}
	if c, ok := s.session(ctx, machine, session); ok && s.trackPolicy(ctx, runSpace(c)).Strictness() > 0 {
		return true
	}
	t, open := s.openTodoOfAgent(machine, session)
	return open && s.todoRestrictedForOutbound(ctx, machine, t)
}
func (s *Service) recordNodeDocWrite(ctx context.Context, machine string, params json.RawMessage) {
	if sessionID, _, _ := outboundvoice.ParseNodeSentMeta(params); !s.outboundSessionRestricted(ctx, machine, sessionID) {
		s.outboundComposers().RecordNodeDocWriteWithHook(ctx, params, outboundDocBriefMode(s, ctx))
	}
}

func (s *Service) snapshotInboxShadow(it *InboxItem, owner string, from *SessionRef, version int, draft, ask string) outboundcomposeadapt.InboxShadowSnapshot {
	if it == nil || strings.TrimSpace(draft) == "" || it.Kind == KindBot || it.Source == inboxPostSource || it.VisibilityExcluded || isSelfAuthoredInboxItem(it, owner, nil) {
		return outboundcomposeadapt.InboxShadowSnapshot{}
	}
	var machine, session, todoID, feedID, connThread, mailThread, mailFrom, fromMachine, fromSession string
	var larkGroup bool
	if it.Agent != nil {
		machine, session, todoID = it.Agent.MachineID, it.Agent.SessionID, it.Agent.TodoID
	}
	if it.Lark != nil {
		feedID, larkGroup = it.Lark.FeedID, it.Lark.IsGroup
	}
	if it.Connector != nil {
		connThread = it.Connector.Thread
	}
	if it.Mail != nil {
		mailThread, mailFrom = it.Mail.Thread, it.Mail.From.Email
	}
	if from != nil {
		fromMachine, fromSession = from.MachineID, from.SessionID
	}
	return outboundcomposeadapt.NewInboxShadowSnapshot(it.ID, it.Source, it.Account, it.Title, it.Context, machine, session, todoID, feedID, larkGroup, connThread, mailThread, mailFrom, fromMachine, fromSession, version, draft, ask)
}

func (s *Service) enforceComposeInboxReply(ctx context.Context, snap outboundcomposeadapt.InboxShadowSnapshot) (outboundcomposeadapt.FrozenPublishResult, bool) {
	if !snap.Valid() || (snap.Session() != "" && s.outboundSendBlocked(ctx, snap.Machine(), snap.Session())) || (snap.FromSession() != "" && s.outboundSendBlocked(ctx, snap.FromMachine(), snap.FromSession())) || s.outboundShadowPrivacyBlocked(ctx, snap.Draft()) {
		return outboundcomposeadapt.FrozenPublishResult{}, false
	}
	return s.outboundComposers().ComposeInboxReply(ctx, snap), true
}

func (s *Service) shadowComposeInboxReply(ctx context.Context, snap outboundcomposeadapt.InboxShadowSnapshot) {
	mode := outboundComposeMode(s, ctx)
	if !snap.Valid() ||
		(snap.Session() != "" && s.outboundSendBlocked(ctx, snap.Machine(), snap.Session())) ||
		(snap.FromSession() != "" && s.outboundSendBlocked(ctx, snap.FromMachine(), snap.FromSession())) ||
		s.outboundShadowPrivacyBlocked(ctx, snap.Draft()) {
		return
	}
	s.outboundComposers().ShadowInboxReplyWithHook(ctx, mode, snap)
}

// outboundChatTitleTimeout bounds the best-effort read-only chat title lookup
// before showing a manual message_send approval card. It is a variable so tests
// can tighten it for deterministic timeout fallback verification.
var (
	outboundChatTitleTimeout = 1500 * time.Millisecond
	outboundReplyChatTimeout = 10 * time.Second
	outboundPrepareWait      = 10 * time.Second
)

var (
	errOutboundAuditUnrecorded  = errors.New("message not sent: cannot persist audit")
	errOutboundAlreadyAttempted = approvaldurable.ErrAlreadyAttempted
	errOutboundSendRefused      = errors.New("message not sent")
	errOutboundSendUnavailable  = errors.New("selected sender is unavailable")
)

// MessageAuthorization is deliberately separate from a computer/directory grant:
// a repository's "send" permission must never authorize an unrelated chat message.
type MessageAuthorization struct {
	Channel    string                   `json:"channel"`
	Target     string                   `json:"target"` // empty explicitly means every chat in this channel
	Scenario   string                   `json:"scenario"`
	Identity   string                   `json:"identity"`
	Delegation *agentCommunicationScope `json:"delegation,omitempty"`
}

func validMessageIdentity(identity string) bool { return identity == "bot" || identity == "user" }

func messageScopeText(l i18n.Lang, scope MessageAuthorization) string {
	if d := scope.Delegation; d != nil {
		return i18n.T(l, "assistant-agent_communication.scope", i18n.Args{"agent": d.MachineID + "/" + d.SessionID, "task": d.TodoID, "recipients": strings.Join(d.Recipients, ", "), "topic": d.Topic, "deadline": d.ExpiresAt.UTC().Format(time.RFC3339), "identity": scope.Identity, "groups": fmt.Sprint(d.AllowGroups), "everyone": fmt.Sprint(d.AllowEveryone)})
	}
	return outboundvoice.FormatMessageScopeText(l, scope.Channel, scope.Target, scope.Scenario, scope.Identity)
}

func checkMessageAuthorization(g StandingAuthorization) error {
	m := g.Messages
	if m.Delegation != nil {
		return checkAgentCommunicationAuthorization(g)
	}
	return outboundvoice.CheckBasicMessageAuthorization(m.Channel, m.Target, m.Scenario, m.Identity, g.MachineID, g.Directory, g.Actions, g.Conditions, g.Reversible)
}

func validMessageChat(target string) bool { return outboundvoice.ValidMessageChat(target) }
func messageTarget(thread string) string  { return outboundvoice.MessageTarget(thread) }

// larkChatFeed is the chat a Lark thread names: "chat:<feed>", "chat:<account>:<feed>" (record.MigratedThread).
func larkChatFeed(thread string) (string, bool) { return outboundvoice.LarkChatFeed(thread) }

func (s *Service) outboundIdentity(ctx context.Context) (string, error) {
	identity := "bot" // the existing lark-cli sender; other connectors keep their own defaults
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, outboundIdentityKey, &identity); err != nil {
			return "", err
		}
	}
	if !validMessageIdentity(identity) {
		return "", errors.New("invalid stored outward-message identity")
	}
	return identity, nil
}

func (s *Service) setOutboundIdentity(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var identity string
	if json.Unmarshal(raw, &identity) != nil || !validMessageIdentity(identity) {
		return nil, errors.New("identity must be bot or user")
	}
	before, err := s.outboundIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if before == identity {
		return &ownChange{summary: "Outward-message identity is unchanged."}, nil
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-outbound.identity_change", i18n.Args{"identity": i18n.T(l, "assistant-outbound."+identity)})
	}, apply: func(ctx context.Context) (string, error) {
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		if s.store() == nil {
			return "", errors.New("outward messages need persistent settings")
		}
		if err := s.store().PutSetting(ctx, outboundIdentityKey, identity); err != nil {
			return "", err
		}
		return identity, nil
	}}, nil
}

func (s *Service) messageGrant(ctx context.Context, channel, target, scenario, identity string) (*StandingAuthorization, error) {
	if !outboundvoice.AuthorizedBotGroup(channel, target, identity) {
		return nil, nil
	}
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	var all *StandingAuthorization
	for _, g := range list.Authorizations {
		m := g.Messages
		if m != nil && m.Delegation == nil && g.ID != "" && !g.GrantedAt.IsZero() && checkStandingGrant(g) == nil && m.Channel == channel && m.Scenario == scenario &&
			m.Identity == identity {
			if m.Target == target {
				return &g, nil
			}
			if m.Target == "" && all == nil {
				all = &g
			}
		}
	}
	return all, nil
}

type sentDraftKey struct{} // the model's draft a reply with the default sender sends (sentDraft)
// inboxDraftSent is what a reply sending a model's draft with the default sender tells the hub for its sent-as-user
// row (#28305): a confirmed suggestion, else the card's or handed draft the request named (sentDraft); nil for any
// other reply and for an automatic send, audited before it goes out.
func inboxDraftSent(ctx context.Context) *assistantwire.InboxDraftSent {
	a, _ := ctx.Value(suggestionReplyOnly{}).(*InboxSuggestionAttempt)
	if _, automatic := ctx.Value(outboundApprovalKey{}).(outboundApproval); automatic || a == nil || a.Proposal == nil {
		d, _ := ctx.Value(sentDraftKey{}).(*outboundvoice.SentDraft) // an automatic send never comes with one
		return d.Sent()
	}
	if a.Proposal.PublishedByExtension != "" {
		return nil
	}
	return outboundvoice.InboxDraftSent(assistantwire.InboxDraftSuggestion, a.Proposal.Text, a.Text, a.Proposal.ToneCard, a.Proposal.Owner)
}

func classifySentOrigin(s *Service, ctx context.Context, kind, scenario, machine, session string) connectorwire.SentOriginKind {
	if kind == "user_direct" {
		return connectorwire.SentOriginDesktop
	}
	isInbox := session != "" && s.isInboxOrigin(ctx, machine, session, false)
	cfg := s.settings(ctx)
	isMain := session != "" && session == cfg.Main && (machine == "" || cfg.mainRouteMachine() == "" || s.sameMachine(machine, cfg.mainRouteMachine()))
	isLeader := session != "" && session != cfg.Main && s.supervisionRoleOf(ctx, session).IsLeader()
	return outboundvoice.ClassifyOriginKind(kind, scenario, isInbox, isMain, isLeader)
}

func nodeSentCtx(s *Service, ctx context.Context, machine string, params json.RawMessage) context.Context {
	sessionID, interactionID, isCard := outboundvoice.ParseNodeSentMeta(params)
	gateMode := outboundVoiceGateMode(s, ctx)
	meta := connectorwire.NodeSentContext{OriginKind: classifySentOrigin(s, ctx, "", "", machine, sessionID), SkipVoiceLint: gateMode == proto.OutboundVoiceGateModeOff}
	if isCard {
		if recorder, ok := s.store().(interactionRecorder); ok {
			readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
			rec, err := recorder.InteractionRecord(readCtx, interactionID)
			cancel()
			if err == nil && rec != nil && s.sameMachine(rec.Interaction.MachineID, machine) &&
				(sessionID == "" || rec.Interaction.SessionID == "" || rec.Interaction.SessionID == sessionID) {
				meta.HasCardRecord = true
				meta.LintHits = outboundvoice.RawNodeLintReport(gateMode, rec.Interaction)
				meta.EditReason = outboundvoice.AttestedEditReason(rec.Interaction.EditableText, rec.Resolution)
			}
		}
	}
	return connectorwire.WithNodeSentContext(ctx, meta)
}

type outboundSendStateStore interface {
	SendState(context.Context, string) (string, error)
}

func (s *Service) userDirectSendState(ctx context.Context, sendID string) (string, error) {
	if sendID == "" {
		return "", nil
	}
	st, ok := s.store().(outboundSendStateStore)
	if !ok {
		return "", nil
	}
	return st.SendState(ctx, "inbox:"+sendID)
}

type outboundSendSettlement struct {
	already          bool
	messageRef       string
	recallAction     string
	target           map[string]string
	auditOutcome     string
	releaseSendClaim bool
}

// Persist the complete attempt before contacting the transport. An unavailable
// audit store stops an automatic send, rather than silently losing its evidence.
func (s *Service) auditedMessage(ctx context.Context, source, target, text, sendID string, a outboundApproval, send func() (bool, string, error)) (bool, error) {
	return s.auditedOutboundMessage(ctx, source, target, text, sendID, a, func() (outboundSendSettlement, error) {
		already, ref, err := send()
		return outboundSendSettlement{already: already, messageRef: ref}, err
	})
}

func (s *Service) auditedOutboundMessage(ctx context.Context, source, target, text, sendID string, a outboundApproval, send func() (outboundSendSettlement, error)) (bool, error) {
	originKind := a.OriginKind
	if !originKind.Valid() {
		originKind = classifySentOrigin(s, ctx, a.Kind, a.Scenario, a.Machine, a.Session)
	}
	req := approvaldurable.NewAuditedSendRequest(source, target, text, clipRunesTo(oneLine(text), 300), sendID, connector.SentTextMost, s.ext).
		WithApproval(a.EventID, a.ID, a.Kind, a.Surface, a.Scenario, a.Identity, a.Machine, a.Session, a.Thread, a.EditedFrom, a.SelectedSender, a.Decision, a.Todo, a.ReplyTo, a.Recipient, a.Draft, a.ReplyInThread).
		WithScope(a.AccountScope, a.TargetKind, a.ResolvedTarget, a.InboxItemID, a.SuggestionVersion).
		WithVoice(originKind, a.VoiceTier, a.LintReport, a.EditReason, a.ToneCard, a.DraftPayloadHash, a.ApprovedPayloadHash, a.SentPayloadHash, a.UnresolvedEntityCount).
		WithHooks(
			func(meta outboundvoice.AuditedRowMeta) {
				s.outboundComposers().RecordAuditedPreSend(source, a.Kind, a.Identity, originKind, outboundVoiceGateMode(s, ctx), a.LintReport, meta)
			},
			func(meta outboundvoice.AuditedRowMeta, ref string, already bool, sendErr error) {
				s.outboundComposers().RecordAuditedSettlement(ctx, source, a.AccountScope, meta, originKind, a.Identity, ref, already, sendErr, errOutboundSendRefused, errOutboundSendUnavailable)
				s.outboundComposers().RecordActionSettlement(meta.EventID(), source, originKind.String(), a.Kind, a.EditedFrom != "", a.IdentitySwitched, a.ApprovedPayloadHash, a.SentPayloadHash, already, sendErr, errOutboundSendRefused, errOutboundSendUnavailable)
			},
			errOutboundAuditUnrecorded, errOutboundAlreadyAttempted, record.ErrReplyInDoubt,
		)
	return s.approvalDurable().ExecuteAuditedSend(ctx, req, func(string) (approvaldurable.AuditedSendSettlement, error) {
		settled, err := send()
		return approvaldurable.NewAuditedSendSettlement(settled.already, settled.messageRef, settled.recallAction, settled.target, settled.auditOutcome, settled.releaseSendClaim), err
	})
}

func connectorMessage(target, text string) connector.InboxReply {
	return connector.InboxReply{Thread: "larkcli:chat:" + target, Text: text}
}

// Called only after the suggestion has been persisted. Its normal version and
// send-once guards still decide whether this exact draft can be consumed.
func (s *Service) autoSendSuggestion(ctx context.Context, id string, version int) (bool, error) {
	it, ok := s.inboxItemCopy(id)
	var target, machine, session, text string
	var hasHardBlocks bool
	if ok && it.Open() && it.Connector != nil && it.Connector.CanReply {
		g := record.CurrentSuggestion(&it)
		if g != nil && g.Version == version && g.Kind == SuggestReply && g.Conversation == nil && !g.Handback && len(g.Changes) == 0 {
			target = messageTarget(it.Connector.Thread)
			text = g.Text
			hasHardBlocks = g.LintReport != nil && len(g.LintReport.HardBlocks) > 0
			if it.Agent != nil {
				machine, session = it.Agent.MachineID, it.Agent.SessionID
			}
		}
	}
	if target == "" {
		return false, nil
	}
	if hasHardBlocks || outboundvoice.HasHardBlocks(outboundVoiceGateMode(s, ctx), text) {
		return false, nil // leave the draft and its voice-gate warnings in the Inbox for owner review
	}
	// Re-read the grant before transport if screening waited for the model.
	identity, err := s.outboundIdentity(ctx)
	if err != nil {
		return false, err
	}
	grant, err := s.messageGrant(ctx, it.Source, target, "inbox_reply", identity)
	if err != nil || grant == nil {
		return false, err
	}
	if s.outboundPrivacyNeedsOwner(ctx, text) {
		return false, nil // leave the existing draft and its owner approval in the Inbox
	}
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	ctx = context.WithValue(ctx, outboundApprovalKey{}, outboundApproval{ID: grant.ID, Kind: "standing_authorization",
		Scenario: "inbox_reply", Identity: identity, Machine: machine, Session: session, InboxItemID: id, SuggestionVersion: version})
	_, err = s.actOnSuggestion(ctx, id, suggestionReq{Version: version, Action: suggestConfirm}, true)
	return true, err
}

func (s *Service) lookupOutboundChatTitle(ctx context.Context, channel, target string) string {
	if channel == "" || target == "" {
		return ""
	}
	lookupCtx, cancel := context.WithTimeout(ctx, outboundChatTitleTimeout)
	defer cancel()
	var res assistantwire.InboxChatTitleResult
	if err := s.appCall(lookupCtx, AppInbox, assistantwire.InboxChatTitle,
		assistantwire.InboxChatTitleParams{Source: channel, Target: target}, &res); err != nil {
		return ""
	}
	return outboundtext.SanitizeDisplay(res.Title, outboundtext.MaxChatTitleRunes)
}

// verifyOutboundReplyTarget checks via the connector's read-only message-chat
// lookup that replyTo genuinely belongs to target. It is strictly fail-closed:
// unsupported connectors, RPC errors, timeouts, unfound messages, empty or
// invalid chat IDs, and cross-chat mismatches all return false so standing-grant
// sends fall back to manual owner approval.
func (s *Service) verifyOutboundReplyTarget(ctx context.Context, channel, identity, target, replyTo string) bool {
	if identity != "bot" || target == "" || replyTo == "" {
		return false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, outboundReplyChatTimeout)
	defer cancel()
	var res assistantwire.InboxMessageChatResult
	if err := s.appCall(lookupCtx, AppInbox, assistantwire.InboxMessageChat,
		assistantwire.InboxMessageChatParams{
			Source:   channel,
			Identity: connectorwire.OutboundIdentity(identity),
			ReplyTo:  replyTo,
		}, &res); err != nil {
		return false
	}
	return res.Found && res.Target == target
}

func (s *Service) outboundSendBlocked(ctx context.Context, machine, session string) bool {
	if s.selfPolicy(ctx, session).ConfirmsOutbound() || s.meetingHooks().JustMeNow(machine, session) {
		return true
	}
	if t, open := s.openTodoOfAgent(machine, session); open && s.todoPolicyBlocked(ctx, machine, t) {
		return true
	}
	return false
}

func isOutboundScopeChanged(err error) bool {
	var msg *i18n.Message
	return errors.As(err, &msg) && msg.Key == "assistant-outbound.scope_changed"
}

func isOutboundPreTransportError(err error) bool {
	return outboundvoice.IsOutboundPreTransportError(err, errOutboundAlreadyAttempted, errOutboundUpgradeTransport, errOutboundAuditUnrecorded, errOutboundSendRefused, errOutboundSendUnavailable)
}

type outboundPreparation func(context.Context, assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error)

func (s *Service) prepareOutboundRequest(ctx context.Context, params assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
	prepare := s.backgroundComponents.prepareOutbound
	if prepare == nil {
		return assistantwire.InboxOutboundPrepareResult{}, i18n.Err("assistant-outbound.prepare_failed")
	}
	prepCtx, cancel := context.WithTimeout(i18n.With(ctx, i18n.From(ctx).Or(s.lang(ctx))), outboundPrepareWait)
	defer cancel()
	return roundbind.DoSend(prepCtx, func(ctx context.Context) (assistantwire.InboxOutboundPrepareResult, error) {
		return prepare(ctx, params)
	})
}

func (s *Service) prepareOutboundOptions(ctx context.Context, channel, target string, prepared outboundtext.Message, defaultIdentity string) []assistantwire.InboxOutboundOption {
	res, err := s.prepareOutboundRequest(ctx, assistantwire.InboxOutboundPrepareParams{
		Channel:         channel,
		Target:          target,
		Text:            prepared.EditableText,
		Mentions:        outboundtext.PreparedMentions(prepared.Bindings),
		DefaultIdentity: connectorwire.OutboundIdentity(defaultIdentity),
	})
	if err != nil || len(res.Options) == 0 {
		return nil
	}
	return res.Options
}

func (s *Service) sendPreparedOutbound(ctx context.Context, chosen *assistantwire.InboxOutboundOption, channel, dispatchTarget, sendText, auditText, sendID string, mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool, sendApproval outboundApproval) (bool, error) {
	if chosen != nil && outboundvoice.IsBotInviteOption(*chosen) && !outboundvoice.AllowsBotInviteDispatch(sendApproval.Kind) {
		return false, cardanswer.ErrInvalidSenderSelection
	}
	requireHash := ((sendApproval.Kind == "card" || sendApproval.Kind == "autonomous") && !sendApproval.LegacyNoPayloadHash) || sendApproval.ApprovedPayloadHash != ""
	if requireHash {
		sentHash := outboundvoice.ComputeMessageSendOptionPayloadHash(channel, chosen.Connector, chosen.OptionKey, dispatchTarget, chosen.ResolvedTarget, replyTo, replyInThread, string(chosen.Key), string(chosen.Identity), sendApproval.AccountScope, sendText, mentions, sendApproval.RendererVersion)
		if err := outboundvoice.VerifyApprovedPayloadHash(sendApproval.ApprovedPayloadHash, sentHash); err != nil {
			return false, err
		}
		sendApproval.SentPayloadHash = sentHash
	}
	auditTarget := dispatchTarget
	if sendApproval.Recipient != "" && chosen.ResolvedTarget != "" {
		auditTarget = chosen.ResolvedTarget
	}
	sendApproval.AccountScope = approvaldurable.ResolveOptionAccountScope(sendApproval.AccountScope, chosen.OptionKey)
	if kind, ok := connectorwire.TargetKindFromChatScope(chosen.ChatScope); ok {
		sendApproval.TargetKind = kind
	}
	sendApproval.ResolvedTarget = chosen.ResolvedTarget
	if sendApproval.ReplyTo == "" {
		sendApproval.ReplyTo = replyTo
	}
	sendApproval.ReplyInThread = sendApproval.ReplyInThread || replyInThread
	return s.auditedOutboundMessage(ctx, chosen.Connector, auditTarget, auditText, sendID, sendApproval, func() (outboundSendSettlement, error) {
		if sendApproval.Kind == "agent_communication" {
			// The caller holds standingMu. Audit persistence can outlast the
			// grant, so check again at the actual transport boundary.
			if _, err := s.agentCommunicationGrant(ctx, sendApproval.Machine, sendApproval.Session, sendApproval.ID, dispatchTarget, time.Now()); err != nil {
				return outboundSendSettlement{}, err
			}
			if s.outboundSendBlocked(ctx, sendApproval.Machine, sendApproval.Session) {
				return outboundSendSettlement{}, errors.New("this conversation cannot send outward messages")
			}
		}
		var out assistantwire.InboxOutboundSendResult
		params := outboundvoice.PreparedSendParams(*chosen, sendID, channel, dispatchTarget, sendText, mentions, replyTo, replyInThread, sendApproval.AccountScope)
		if callErr := s.appCall(outboundvoice.WithApprovalKind(ctx, sendApproval.Kind), AppInbox, assistantwire.InboxOutboundSend, params, &out); callErr != nil {
			return outboundSendSettlement{}, callErr
		}
		if out.Outcome == connectorwire.OutboundOutcomeUnavailable && outboundvoice.IsGroupBotKey(chosen.Key) {
			return outboundSendSettlement{auditOutcome: string(connectorwire.SendFactOutcomeUnavailable), releaseSendClaim: sendApproval.Kind == "standing_authorization"}, errOutboundSendUnavailable
		}
		already, ref, recall, targetMeta, outErr := outboundvoice.MapOutboundSendOutcome(out, errOutboundSendRefused, errOutboundSendUnavailable)
		return outboundSendSettlement{already: already, messageRef: ref, recallAction: recall, target: targetMeta}, outErr
	})
}

func (s *Service) toolMessageSend(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	actionID := s.outboundComposers().BeginMessageSendIngress()
	in, purpose, msgIntent, lintSource, prepared, plainBotGroupRequest, standingBotGroupRequest, err := approvaldurable.DecodeAndPrepareMessageSendInput(raw)
	if err != nil {
		return "", err
	}
	if s.outboundSendBlocked(ctx, machine, session) {
		return "", errors.New("this conversation cannot send outward messages")
	}
	inboxCfg, cfgErr, cfgLoaded := assistantwire.InboxConfig{}, error(nil), false
	loadFreshCfg := func(c context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		if !cfgLoaded {
			inboxCfg, cfgErr = s.inboxConfigFresh(c)
			cfgLoaded = true
		}
		return inboxCfg.Visibility, cfgErr
	}
	if !in.AllowTruncatedURL && outboundvoice.HasOutboundHTTPURL(prepared.EditableText) {
		visCfg, vErr := loadFreshCfg(ctx)
		if vErr != nil {
			return "", i18n.Err("assistant-outbound.prepare_failed")
		}
		if outboundvoice.PrePrepareTargetExcludedByVisibility(visCfg, in.Channel, in.Target) {
			return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
		}
		var eng *kb.Engine
		if s.knowledge != nil {
			eng, _ = s.knowledge.Get(ctx)
		}
		restricted := isOutwardReader(ctx) || s.selfPolicy(ctx, session).Strictness() > 0 || s.meetingHooks().JustMeNow(machine, session)
		if !restricted && session != "" {
			if sess, ok := s.session(ctx, machine, session); ok && s.trackPolicy(ctx, runSpace(sess)).Strictness() > 0 {
				restricted = true
			}
		}
		var leaderSlug string
		if !restricted {
			leaderSlug, _ = s.leaderBoundProject(ctx, session)
		}
		if err := s.outboundComposers().CheckMessageSendURLTruncation(ctx, eng, visCfg, restricted, machine, session, in.Channel, in.Target, in.SourceAccount, leaderSlug, prepared.EditableText); err != nil {
			return "", err
		}
	}

	sendID := "outbound:" + namedClientID(machine+"\n"+session+"\n"+in.Key)
	s.standingMu.Lock()
	identity, err := s.outboundIdentity(ctx)
	if err != nil {
		s.standingMu.Unlock()
		return "", err
	}
	a := outboundApproval{Scenario: "assistant_message", Identity: identity, Machine: machine, Session: session, EventID: actionID}
	// Serialize revocation and identity changes with the final grant check and send.
	// Never hold this lock while waiting for a manual approval.
	var grant *StandingAuthorization
	if standingBotGroupRequest && identity == "bot" {
		grant, err = s.messageGrant(ctx, in.Channel, in.Target, a.Scenario, identity)
		if err != nil {
			s.standingMu.Unlock()
			return "", err
		}
	}
	s.standingMu.Unlock()
	a.OriginKind = classifySentOrigin(s, ctx, "", a.Scenario, machine, session)

	gateMode := outboundVoiceGateMode(s, ctx)
	hasVoiceHardBlocks := outboundvoice.HasHardBlocksWithSource(gateMode, prepared.EditableText, lintSource)
	needsPrivacyReview, privacyScreenedText := false, ""
	if grant != nil {
		needsPrivacyReview, privacyScreenedText = s.outboundPrivacyNeedsOwner(ctx, outboundcomposeadapt.JoinPrivacyText(prepared.WireText, msgIntent)), prepared.WireText
	}
	prepParams := func(defaultID string) assistantwire.InboxOutboundPrepareParams {
		return assistantwire.InboxOutboundPrepareParams{
			Channel: in.Channel, Target: in.Target, Text: prepared.EditableText, Mentions: outboundtext.PreparedMentions(prepared.Bindings),
			DefaultIdentity: connectorwire.OutboundIdentity(defaultID), ReplyTo: in.ReplyTo, ReplyInThread: in.ReplyInThread,
			SourceAccount: in.SourceAccount, IncludeGroupBot: outboundvoice.GroupBotRequest(in.Channel, in.Target, in.SourceAccount, in.ReplyTo, in.ReplyInThread),
		}
	}
	if grant != nil && !needsPrivacyReview && !hasVoiceHardBlocks {
		visCfg, vErr := loadFreshCfg(ctx)
		if vErr != nil {
			return "", i18n.Err("assistant-outbound.prepare_failed")
		}
		if outboundvoice.TargetExcludedByVisibility(visCfg, in.Channel, in.Channel, in.Target, in.Target, "", connectorwire.OutboundChatScopeGroup) {
			return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
		}
		// A standing probe never fans out to external senders. Only an
		// exact group grant can select the paired bot in the CLI's absence.
		probe := prepParams(identity)
		probe.Connector = grant.Messages.Channel
		botPrep, botPrepErr := s.prepareOutboundRequest(ctx, probe)
		switch {
		case botPrepErr != nil:
			// Fail closed out of automatic standing send into manual approval.
		case !botPrep.HasCapOutboundSend && len(botPrep.Options) == 0:
			if !plainBotGroupRequest {
				// Legacy connectorReply cannot carry native reply_to/reply_in_thread
				// or verify reply_to ownership; fail closed out of standing send.
				break
			}
			if visCfg != nil && visCfg.DirectChats && visCfg.AppliesTo(in.Channel) {
				return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
			}
			s.standingMu.Lock()
			defer s.standingMu.Unlock()
			if s.outboundSendBlocked(ctx, machine, session) {
				return "", errors.New("this conversation cannot send outward messages")
			}
			a.ID, a.Kind = grant.ID, "standing_authorization"
			ctx = context.WithValue(ctx, outboundApprovalKey{}, a)
			already, err := s.connectorReply(ctx, in.Channel, connectorMessage(in.Target, prepared.WireText), sendID)
			if err != nil {
				return "", err
			}
			if already {
				return "", i18n.Err("assistant-outbound.already_delivered")
			}
			return `{"sent":true}`, nil
		case len(botPrep.Options) > 0:
			if chosenBot := outboundvoice.StandingBotOption(botPrep.Options, in.Target, grant.Messages.Target); chosenBot != nil {
				if outboundvoice.MessageSendExcludedNow(visCfg, in.Channel, in.Target, botPrep.CanonicalTargets, botPrep.Options, chosenBot) {
					return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
				}
				if in.ReplyTo != "" && !outboundvoice.IsGroupBotKey(chosenBot.Key) {
					// Lark's reply API delivers to the chat owning reply_to rather than
					// in.Target. Positively verify outside standingMu that reply_to
					// belongs to in.Target; any mismatch or lookup failure fails closed
					// into manual approval (never auto-send, never drop reply_to).
					if !outboundvoice.OptionSupportsNativeReply(*chosenBot, in.Target, in.ReplyTo) ||
						!s.verifyOutboundReplyTarget(ctx, in.Channel, "bot", in.Target, in.ReplyTo) {
						break
					}
				}
				s.standingMu.Lock()
				if s.outboundSendBlocked(ctx, machine, session) {
					s.standingMu.Unlock()
					return "", errors.New("this conversation cannot send outward messages")
				}
				curIdentity, idErr := s.outboundIdentity(ctx)
				if idErr != nil {
					s.standingMu.Unlock()
					return "", idErr
				}
				curGrant, gErr := s.messageGrant(ctx, in.Channel, in.Target, a.Scenario, curIdentity)
				if gErr != nil {
					s.standingMu.Unlock()
					return "", gErr
				}
				if curIdentity == "bot" && curGrant != nil && curGrant.ID == grant.ID {
					sendApproval := a
					sendApproval.ID = curGrant.ID
					sendApproval.Kind = "standing_authorization"
					sendApproval.Identity = "bot"
					sendApproval.SelectedSender = string(chosenBot.Key)
					sendApproval.ReplyTo = in.ReplyTo
					sendApproval.ReplyInThread = in.ReplyInThread
					dispatchTarget := cmp.Or(chosenBot.DispatchTarget, in.Target)
					already, sendErr := s.sendPreparedOutbound(ctx, chosenBot, in.Channel, dispatchTarget, prepared.WireText, prepared.WireText, sendID, outboundtext.PreparedMentions(prepared.Bindings), in.ReplyTo, in.ReplyInThread, sendApproval)
					s.standingMu.Unlock()
					if errors.Is(sendErr, approvaldurable.ErrGroupBotReviewRequired) {
						// Verification failed before any write. Keep the failed audit
						// and give a subsequent human decision its own event.
						a.EventID = s.outboundComposers().BeginMessageSendIngress()
						break
					}
					if sendErr != nil {
						return "", sendErr
					}
					if already {
						return "", i18n.Err("assistant-outbound.already_delivered")
					}
					return `{"sent":true}`, nil
				}
				s.standingMu.Unlock()
				return "", i18n.Err("assistant-outbound.scope_changed")
			}
			// Non-group ChatScope (e.g., oc_ DM) or disabled bot fails closed
			// out of automatic standing send into the manual approval card.
		}
	}

	var prepOptions []assistantwire.InboxOutboundOption
	var prepCanonicalTargets []string
	prepHasCapOutbound, prepLoaded, prepErr, replyPreview := false, false, error(nil), ""

	if plainBotGroupRequest && grant == nil && identity == "bot" {
		payloadHash := outboundvoice.CompositePayloadHash(in.Channel, in.Target, identity, prepared)
		if s.matchCompositeOneShot(machine, session, in.Channel, identity, in.Target, payloadHash, nil) {
			prepRes, err := s.prepareOutboundRequest(ctx, prepParams(identity))
			prepOptions, prepCanonicalTargets, prepHasCapOutbound, replyPreview, prepErr, prepLoaded = prepRes.Options, prepRes.CanonicalTargets, prepRes.HasCapOutboundSend, prepRes.ReplyPreview, err, true
			chosenBot, scopeOK := outboundvoice.CompositeBotOption(prepOptions, in.Target)
			if err == nil && scopeOK {
				visCfg, vErr := loadFreshCfg(ctx)
				if vErr != nil {
					return "", i18n.Err("assistant-outbound.prepare_failed")
				}
				if outboundvoice.MessageSendExcludedNow(visCfg, in.Channel, in.Target, prepCanonicalTargets, prepOptions, chosenBot) {
					return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
				}
				if privacyScreenedText != prepared.WireText {
					needsPrivacyReview, privacyScreenedText = s.outboundPrivacyNeedsOwner(ctx, outboundcomposeadapt.JoinPrivacyText(prepared.WireText, msgIntent)), prepared.WireText
				}
				if !needsPrivacyReview && !hasVoiceHardBlocks {
					sendApproval := a
					var hasConsumed bool
					s.standingMu.Lock()
					if s.outboundSendBlocked(ctx, machine, session) {
						s.standingMu.Unlock()
						return "", errors.New("this conversation cannot send outward messages")
					}
					curIdentity, idErr := s.outboundIdentity(ctx)
					if idErr != nil {
						s.standingMu.Unlock()
						return "", idErr
					}
					if curIdentity == "bot" {
						hasConsumed = s.matchCompositeOneShot(machine, session, in.Channel, curIdentity, in.Target, payloadHash, &sendApproval)
					} else {
						identity = curIdentity
						a.Identity = curIdentity
						prepLoaded = false
					}
					s.standingMu.Unlock()
					if hasConsumed {
						sendApproval.Identity = "bot"
						sendApproval.SelectedSender = string(chosenBot.Key)
						dispatchTarget := cmp.Or(chosenBot.DispatchTarget, in.Target)
						already, sendErr := s.sendPreparedOutbound(ctx, chosenBot, in.Channel, dispatchTarget, prepared.WireText, prepared.WireText, sendID, outboundtext.PreparedMentions(prepared.Bindings), "", false, sendApproval)
						if sendErr != nil {
							return "", sendErr
						}
						if already {
							return "", i18n.Err("assistant-outbound.already_delivered")
						}
						return `{"sent":true}`, nil
					}
				}
			}
		}
	}

	if !prepLoaded {
		prepRes, err := s.prepareOutboundRequest(ctx, prepParams(identity))
		prepOptions, prepCanonicalTargets, prepHasCapOutbound, replyPreview, prepErr = prepRes.Options, prepRes.CanonicalTargets, prepRes.HasCapOutboundSend, prepRes.ReplyPreview, err
	}
	if !plainBotGroupRequest && prepErr != nil {
		return "", i18n.Err("assistant-outbound.prepare_failed")
	}

	visCfg, vErr := loadFreshCfg(ctx)
	if vErr != nil {
		return "", i18n.Err("assistant-outbound.prepare_failed")
	}
	lang := s.lang(ctx)
	suppressReplyPreview, filterErr := outboundvoice.FilterAndCheckMessageSendOptions(visCfg, in.Channel, in.Target, in.ReplyTo, in.ReplyInThread, lang, plainBotGroupRequest, prepCanonicalTargets, prepOptions)
	if filterErr != nil {
		return "", filterErr
	}
	if suppressReplyPreview {
		replyPreview = ""
	}

	allowUserAuto := func(allowed bool) bool {
		return !settings.OutboundUserConfirm(ctx, s.store()) && allowed && quietOn(s.settings(ctx).ApprovalInlinePreview) && !prepared.HasAllMention()
	}
	usedUserFallback := allowUserAuto(s.autonomousCaller(ctx, machine, session).Allowed())
	defaultSender := outboundvoice.ChooseMessageSendDefaultSenderWithUserFallback(prepOptions, in.Channel, in.Target, in.ReplyTo, in.SourceAccount, identity, usedUserFallback)
	protoOpts := outboundvoice.ToProtoSenderOptions(prepOptions, outboundtext.SanitizeDisplay)
	var autoFixes []proto.VoiceAutoFixCode
	if fixedRaw, fixes := outboundvoice.AutoFixMessageSendRaw(gateMode, in.Text, identity, protoOpts); fixedRaw != in.Text && len(fixes) > 0 {
		if reprepared, rErr := outboundtext.Prepare(fixedRaw, in.Mentions); rErr == nil &&
			strings.TrimSpace(reprepared.WireText) != "" && len(reprepared.WireText) <= outboundtext.MaxMessageBytes &&
			slices.Equal(reprepared.Bindings, prepared.Bindings) {
			in.Text, prepared, autoFixes = fixedRaw, reprepared, fixes
		}
	}
	chatTitle := outboundvoice.ChatTitle(prepOptions, defaultSender, outboundtext.SanitizeDisplay)
	if chatTitle == "" && validMessageChat(in.Target) {
		chatTitle = s.lookupOutboundChatTitle(ctx, in.Channel, in.Target)
	}
	if in.ReplyTo != "" && replyPreview == "" && !suppressReplyPreview {
		replyPreview = s.lookupInboxReplyPreview(in.Channel, in.Target, in.ReplyTo, visCfg)
	}
	// A failed standing probe must not become autonomous delivery through another option.
	callerNowAllowed := s.autonomousCaller(ctx, machine, session).Allowed()
	defaultSender, autoSendEligible := outboundvoice.ResolveMessageSendAutoSend(prepOptions, protoOpts, in.Channel, in.Target, in.ReplyTo, in.SourceAccount, identity, defaultSender, grant != nil, usedUserFallback, allowUserAuto(callerNowAllowed), callerNowAllowed, autonomy.MessageSendSenderAllowsAutonomousWithUser)
	if !needsPrivacyReview && autoSendEligible && privacyScreenedText != prepared.WireText {
		needsPrivacyReview, privacyScreenedText = s.outboundPrivacyNeedsOwner(ctx, outboundcomposeadapt.JoinPrivacyText(prepared.WireText, msgIntent)), prepared.WireText
	}
	composeMode, composeOrigin := outboundComposeMode(s, ctx), outboundcomposeadapt.OriginFromSentKind(a.OriginKind)
	ownerName, hasDraft := s.hello(ctx).Owner, strings.TrimSpace(prepared.EditableText) != ""
	privacyBlocked := needsPrivacyReview || ((hasDraft || (composeMode == outboundcompose.ModeEnforce && !autoSendEligible)) && s.outboundShadowPrivacyBlocked(ctx, outboundcomposeadapt.JoinPrivacyText(prepared.EditableText, msgIntent)))
	a.ID, a.Kind = "ix_"+randomHex(6), "card"
	spokenTone := s.tonecards().Spoken(session)
	replacement := outboundvoice.MessageSendReplacementScope(machine, session, in.Channel, in.Target, in.Key, in.ReplyTo, in.ReplyInThread, in.SourceAccount)
	physM, physS := physicalCallerOf(ctx, machine, session)
	targetKey := approvaldurable.MessageSendTargetKey(in.Channel, in.Target, in.ReplyTo, in.ReplyInThread, in.SourceAccount)
	baselineDraftHash := outboundvoice.PrepareMessageSendEnvelope(in.Channel, in.Target, in.ReplyTo, in.ReplyInThread, string(defaultSender), in.SourceAccount, prepared.EditableText, outboundtext.PreparedMentions(prepared.Bindings), nil, nil).DraftPayloadHash()
	hasClarifyReplace := func(id string) bool { return s.fleet.cards.AskedReplacement(id, replacement) }
	logicalMachine, logicalSession, coalescedID, unlockOrigin, cErr := s.approvalDurable().PrepareMessageSendForOrigin(ctx, machine, session, physM, physS, targetKey, baselineDraftHash, sendID, s.physicalAliases, hasClarifyReplace)
	defer unlockOrigin()
	if cErr != nil {
		return "", cErr
	}
	if coalescedID != "" {
		return outboundvoice.FormatCoalescedPendingMessageSendJSON(coalescedID), nil
	}
	deniedText := "the owner did not approve: nothing was sent."
	unansweredText := "the approval was closed or unanswered before the owner decided: nothing was sent. Do not assume the owner declined and do not retry automatically."
	buildCard := func(
		cardCtx context.Context, inCard messageSendInput, prepCard outboundtext.Message,
		composed bool, baselineText string, missingDecision, dialectResidual bool, preSendWarnings []string,
		createdAt time.Time, onFailure func(error), onApplied func(),
	) (proto.Interaction, approvalops.Operation, func(context.Context)) {
		lintReport, rawLintReport, draftSHA, summary, envPrep, approvedOpts, composeAnnotated := outboundvoice.BuildMessageSendCardArtifacts(
			lang, gateMode, inCard.Channel, inCard.Target, chatTitle, inCard.ReplyTo, inCard.ReplyInThread, replyPreview,
			inCard.SourceAccount, identity, defaultSender, prepOptions, protoOpts, prepCard,
			lintSource, inCard.MsgType, inCard.AllowLong, needsPrivacyReview, autoFixes,
			composed, baselineText, missingDecision, dialectResidual, preSendWarnings...,
		)
		if docBriefMode := outboundDocBriefMode(s, cardCtx); docBriefMode != outboundcompose.ModeOff {
			if _, docHint := s.outboundComposers().CheckLocalDocLinks(cardCtx, docBriefMode, prepCard.EditableText, inCard.SourceAccount, s.outboundComposers().MessageSendCoreScope(inCard.Channel, inCard.Target, chatTitle, ownerName, prepOptions, defaultSender), lang, needsPrivacyReview || s.outboundShadowPrivacyBlocked(cardCtx, prepCard.EditableText)); docHint != "" { // re-judge privacy and target scope on the actual fan-out text
				summary = outboundvoice.PrependSummaryHint(lang, summary, docHint)
			}
		}
		if coordKey := approvaldurable.TargetKeyFromMessageSend(inCard.Channel, inCard.Target, inCard.SourceAccount, defaultSender, prepOptions); coordKey.Valid() {
			pendingCards := approvaldurable.PendingSends(&s.fleet.cards)
			coordView := s.approvalDurable().BuildCoordinationView(cardCtx, coordKey, a.ID, envPrep.DraftPayloadHash(), pendingCards, nil, createdAt)
			if coordHint := history.FormatCardCoordinationHint(coordinationInputFromView(coordView), lang, s.location(cardCtx)); coordHint != "" {
				summary = outboundvoice.PrependSummaryHint(lang, summary, coordHint)
			}
		}
		durableMeta := messageSendDurableMeta{
			SendID: sendID, EventID: a.EventID, Identity: identity, Scenario: a.Scenario, PlainBotGroupRequest: plainBotGroupRequest,
			NeedsPrivacyReview: needsPrivacyReview, PrepHasCapOutbound: prepHasCapOutbound, PrepErr: prepErr != nil,
			DefaultSender: defaultSender, PrepOptions: prepOptions, PrepCanonicalTargets: prepCanonicalTargets,
			LintReport: lintReport, TelemetryLintReport: rawLintReport, ComposeAnnotated: composeAnnotated, DraftSHA256: draftSHA, PayloadHashVersion: 2,
			DraftRendererVersion: envPrep.RendererVersion(), FrozenEditableText: prepCard.EditableText,
			FrozenDraftMentions: outboundtext.PreparedMentions(prepCard.Bindings), BaselineDraftHash: baselineDraftHash, DraftPayloadHash: envPrep.DraftPayloadHash(),
			ApprovedPayloadHash: envPrep.DraftPayloadHash(), ApprovedOptions: approvedOpts,
			UnresolvedEntityCount: envPrep.UnresolvedEntityCount(), SourceFacts: lintSource, ToneCard: spokenTone,
		}
		var declineOnce sync.Once
		recordDecline := func(declineCtx context.Context) {
			declineOnce.Do(func() { s.recordMessageSendDecline(declineCtx, machine, session, a.ID, inCard, durableMeta) })
		}
		var suggestion *proto.RuleSuggestion
		hasHardBlocks := lintReport != nil && len(lintReport.HardBlocks) > 0
		if !hasHardBlocks && plainBotGroupRequest && prepErr == nil && grant == nil && !needsPrivacyReview && ruleMessageSendEligible(inCard.Channel, inCard.Target, a.Scenario, identity) {
			if outboundvoice.IsBotGroupRuleDefault(prepHasCapOutbound, prepOptions, defaultSender, inCard.Target) {
				suggestion = s.messageSendRuleSuggestion(cardCtx, inCard.Channel, inCard.Target, a.Scenario, identity, lang)
			}
		}
		preview := outboundvoice.BuildMessageSendPreview(lang, inCard.Channel, inCard.Target, chatTitle, inCard.ReplyTo, replyPreview, identity, defaultSender, prepOptions, prepCard, draftSHA)
		ix := outboundvoice.BuildMessageSendInteraction(a.ID, machine, session, summary, prepCard.EditableText, draftSHA, needsPrivacyReview, protoOpts, defaultSender, lintReport, suggestion, createdAt, createdAt.Add(settingCardWait), preview)
		op := approvalops.Operation{
			Replacement: replacement, Denied: deniedText, Unanswered: unansweredText, OwnerOnly: !autoSendEligible || needsPrivacyReview,
			Durable: buildMessageSendDurable(machine, session, inCard, durableMeta, ix, replacement, deniedText, unansweredText),
			Discard: func(discardCtx context.Context, status string) {
				s.outboundComposers().RecordCardDiscarded(a.EventID, status)
				if status == "denied" {
					recordDecline(discardCtx)
				}
			},
			Apply: func(applyCtx context.Context, res proto.Resolution) (string, error) {
				out, applyErr := s.applyPreparedMessageSend(applyCtx, machine, session, ix.ID, inCard, durableMeta, prepCard, res, true, onFailure)
				if applyErr != nil {
					return "", applyErr
				}
				if onApplied != nil {
					onApplied()
				}
				return out, nil
			},
		}
		return ix, op, recordDecline
	}

	if hasDraft && composeMode != outboundcompose.ModeEnforce {
		s.outboundComposers().ShadowMessageSendWithIntent(ctx, composeMode, machine, session, sendID, a.ID, in.Channel, in.Target, in.SourceAccount, chatTitle, prepared.EditableText, in.SingleAsk, purpose, in.Verbatim, in.PriorThreadRef, msgIntent, identity, protoOpts, prepOptions, defaultSender, privacyBlocked, outboundtext.PreparedMentions(prepared.Bindings), in.ReplyTo, in.ReplyInThread, composeOrigin, a.EventID, ownerName)
	}
	composedApplied, missingDecision, dialectResidual, baselineForCard, preSendWarnings := false, false, false, prepared.EditableText, []string(nil)
	if composeMode == outboundcompose.ModeEnforce && s.outboundComposers().MessageSendEnforceEligible(a.EventID, in.Channel, in.Target, chatTitle, ownerName, identity, protoOpts, prepOptions, defaultSender, needsPrivacyReview, !autoSendEligible && privacyBlocked, autoSendEligible, composeOrigin) {
		asyncReq := outboundcomposeadapt.BuildMessageSendAsyncRequest(
			machine, session, sendID, a.ID, a.ID, in.Channel, in.Target, in.SourceAccount, chatTitle,
			prepared.EditableText, in.SingleAsk, purpose, in.Verbatim, in.PriorThreadRef, outboundtext.PreparedMentions(prepared.Bindings), in.ReplyTo, in.ReplyInThread, string(defaultSender), composeOrigin, composeMode,
			outboundcomposeadapt.WithAsyncEventID(a.EventID), outboundcomposeadapt.WithAsyncIdentity(outboundcomposeadapt.ResolveMessageSendIdentity(identity, prepOptions, defaultSender)), outboundcomposeadapt.WithAsyncIntent(msgIntent), outboundcomposeadapt.WithAsyncGroupOptions(prepOptions, defaultSender),
		)
		if s.outboundComposers().CheckAsyncEligibility(asyncReq) {
			if mcpdedup.CodeWriteHash(ctx) == "" && s.preparedCardHasLiveOrigin(ctx, machine, session) {
				fixedCreatedAt := time.Now().UTC().Truncate(time.Microsecond)
				placeholderIx := approvaldurable.NewMessageSendPlaceholderIx(a.ID, machine, session, outboundtext.FormatTarget(lang, in.Target, chatTitle), needsPrivacyReview || s.meetingHooks().JustMeNow(machine, session), fixedCreatedAt, approvalWaitingWindow)
				cancelPlaceholder := func(cctx context.Context, msg string) {
					s.outboundComposers().RecordRenderAborted(a.EventID)
					s.approvalDurable().CancelAsyncPlaceholder(cctx, placeholderIx, s.approvalJournalAborted, func(fc context.Context, ixCancel proto.Interaction) {
						ixCancel.Private = needsPrivacyReview || s.meetingHooks().JustMeNow(machine, session)
						s.approvals.Finished(journalPort(s), fc, ixCancel, "cancelled", msg, true)
					})
				}
				reserveAttempted, raceCoalescedID := false, ""
				pendingID, _, asyncErr := s.outboundComposers().RunAsyncDetachedDeduplicated(
					asyncReq.WithOnAbort(func(abortCtx context.Context) {
						if abortCtx.Err() == nil {
							cancelPlaceholder(abortCtx, "Could not publish approval card.")
						}
					}),
					func(string) error {
						reserveAttempted = true
						cid, rErr := s.approvalDurable().ReserveComposingWithJournal(ctx, placeholderIx, logicalMachine, logicalSession, targetKey, baselineDraftHash, a.EventID, sendID, s.physicalAliases, hasClarifyReplace, func(ctx context.Context, ix proto.Interaction) error {
							return s.approvals.Started(journalPort(s), ctx, ix)
						})
						if cid != "" {
							raceCoalescedID = cid
							return errors.New("coalesced")
						}
						return rErr
					},
					func(baseCtx context.Context, frozen outboundcomposeadapt.FrozenPublishResult) {
						if baseCtx.Err() != nil {
							s.outboundComposers().RecordRenderAborted(a.EventID)
							return
						}
						if s.outboundSendBlocked(baseCtx, machine, session) || s.conversationAvailable(baseCtx, machine, session) != nil {
							cancelPlaceholder(baseCtx, "This conversation cannot send outward messages; nothing was sent.")
							return
						}
						inCard := in
						wire, prepCard, applied := outboundvoice.ApplyFrozenOrDegradedMessageSendTextForChannel(in.Channel, prepared, in.Mentions, in.Text, frozen.Composed(), frozen.DegradedExplicitIntent(), frozen.FinalText())
						inCard.Text = wire
						missingDec, dialectRes := frozen.EffectiveAnnotations(applied)
						ix, op, _ := buildCard(baseCtx, inCard, prepCard, applied, prepared.EditableText, missingDec, dialectRes, frozen.EffectivePreSendWarnings(applied), fixedCreatedAt, nil, nil)
						if pubErr := s.publishDetachedPreparedCard(baseCtx, ix, op, fixedCreatedAt); pubErr != nil {
							if errors.Is(pubErr, approvaldurable.ErrWithdrawn) {
								s.outboundComposers().RecordCardWithdrawnBeforeRender(a.EventID)
								s.approvals.Aborted(journalPort(s), baseCtx, placeholderIx)
								return
							}
							cancelPlaceholder(baseCtx, "Could not publish approval card: "+pubErr.Error())
							return
						}
						s.outboundComposers().RecordRenderedCard(a.EventID, ix.EditableText)
					},
				)
				if asyncErr == nil {
					return outboundvoice.FormatAsyncPendingMessageSendJSON(pendingID), nil
				}
				cid, freshID, fErr := s.approvalDurable().HandleAsyncReserveFailure(ctx, a.ID, fixedCreatedAt, reserveAttempted, raceCoalescedID, asyncErr)
				if cid != "" {
					return outboundvoice.FormatCoalescedPendingMessageSendJSON(cid), nil
				}
				if fErr != nil {
					return "", fErr
				}
				if freshID {
					a.ID = "ix_" + randomHex(6)
				}
				preSendWarnings = s.outboundComposers().FallbackMissingRefWarnings(asyncReq)
			} else {
				unlockOrigin()
				frozen := s.outboundComposers().ComposeSync(ctx, asyncReq)
				in.Text, prepared, composedApplied = outboundvoice.ApplyFrozenOrDegradedMessageSendTextForChannel(in.Channel, prepared, in.Mentions, in.Text, frozen.Composed(), frozen.DegradedExplicitIntent(), frozen.FinalText())
				missingDecision, dialectResidual, preSendWarnings = frozen.EffectiveCardSignals(composedApplied)
			}
		}
	}

	var applyMu sync.Mutex
	appliedOK, cardRegistered, applyFailure := false, false, error(nil)
	ix, op, recordDecline := buildCard(ctx, in, prepared, composedApplied, baselineForCard, missingDecision, dialectResidual, preSendWarnings, time.Now().UTC().Truncate(time.Microsecond), func(err error) { applyMu.Lock(); applyFailure = err; applyMu.Unlock() }, func() { applyMu.Lock(); appliedOK = true; applyMu.Unlock() })
	outcome, err := s.waitPreparedCard(approvaldurable.WithOnRegistered(ctx, func() {
		cardRegistered = true
		unlockOrigin()
		s.outboundComposers().RecordRenderedCard(a.EventID, ix.EditableText)
	}), ix, op)
	if !cardRegistered {
		s.outboundComposers().RecordRenderAborted(a.EventID)
	}
	if outcome.Clarifying {
		return approvaldurable.FormatMessageSendPendingOutcome(ix.ID, outcome.Text), nil
	}
	if err != nil {
		return "", err
	}
	applyMu.Lock()
	ok, failure := appliedOK, applyFailure
	applyMu.Unlock()
	if ok {
		return outcome.Text, nil
	}
	if failure != nil {
		return "", failure
	}
	if strings.HasPrefix(outcome.Text, op.Denied) {
		recordDecline(ctx)
	}
	return "", errors.New(outcome.Text)
}
