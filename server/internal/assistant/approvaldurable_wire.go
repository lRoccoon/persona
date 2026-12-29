package assistant

// This file is the root side of the prepared-approval component: the Host and
// local flow ports, the frozen message-send descriptor/executor wiring, and the
// fleet/todo/relay adapters for clarification, detached continuation, journal
// delivery and display mirrors. The state machines and pure rules live in
// internal/assistant/approvaldurable (#34788).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Component construction, Host adapters and approved message-send execution.
// The root's side of the durable prepared approvals (internal/assistant/approvaldurable, #21461): the component on
// first use and its Host, which answers its narrow questions from the rest of the root; the parts of a restored card
// that are the fleet's (its pending card, the journal's entry); and the families whose code is the root's: the
// executors of a repository's binding and of one of the assistant's own settings, and a message send's whole family
// (its descriptor, which outbound_messages.go builds, and its executor).

// approvalDurableRef is the Service field that holds the component (Service.durables), made on first use.
type approvalDurableRef = atomic.Pointer[approvaldurable.Component]

// approvalDurable is the Service's durable prepared approvals. A Service gets them at their first use, a Service a
// test builds as a literal too.
func (s *Service) approvalDurable() *approvaldurable.Component {
	if c := s.durables.Load(); c != nil {
		return c
	}
	s.durables.CompareAndSwap(nil, approvaldurable.New(approvaldurableHost{s, s}))
	return s.durables.Load()
}

// updatePreparedApprovalExpiry moves the deadline of card's durable approval, in its stored row (the component's
// SaveExpiry) and then in the card. It does nothing for a card without one.
func (s *Service) updatePreparedApprovalExpiry(ctx context.Context, card *cardbook.Card, deadline time.Time) error {
	ix, d, ok := s.fleet.cards.SavedExpiry(card)
	if !ok {
		return nil
	}
	updated, err := s.approvalDurable().SaveExpiry(ctx, ix, d, deadline)
	if updated != nil && err == nil {
		s.fleet.cards.ExpirySaved(card, updated)
	}
	return err
}

func (s *Service) ownsDurableWaiting(entry approvaldurable.JournalEntry) bool {
	v, ok := s.fleet.cards.View(entry.ID)
	return ok && v.PreparedDurable() && v.PreparedWaiting() && entry.MatchesStored(v.Ix())
}

// retainDurableWaiting says whether the journal's waiting durable card entry is still to be kept after a restart
// (the component's RetainWaiting).
func (s *Service) retainDurableWaiting(ctx context.Context, entry approvaldurable.JournalEntry) (bool, error) {
	return s.approvalDurable().RetainWaitingWithAbort(ctx, entry, func() bool { return s.ownsDurableWaiting(entry) }, s.approvalJournalAborted)
}

// buildAssistantSettingDurable is approvaldurable.BuildAssistantSetting under the name settings_tool.go calls it by.
func (s *Service) buildAssistantSettingDurable(call ToolCall, toolName, action, key string, value json.RawMessage, lang i18n.Lang, proposal, expectedDigest string, sensitive, applyChecksProposal bool, card proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable {
	return approvaldurable.BuildAssistantSetting(call, toolName, action, key, value, lang, proposal, expectedDigest, sensitive, applyChecksProposal, card, replacement, denied, unanswered)
}

type repositoryAddDurableMeta struct {
	Binding RepositoryBinding `json:"binding"`
}

func buildRepositoryAddDurable(machine, session, tool string, in repositorySaveRequest, binding RepositoryBinding, card proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable {
	return approvaldurable.BuildRepositoryAddDurable(machine, session, tool, in, binding, card, replacement, denied, unanswered)
}

// messageSendInput and messageSendDurableMeta are the frozen send descriptor's
// shapes, owned by approvaldurable with the execution flow.
type messageSendInput = approvaldurable.MessageSendInput
type messageSendDurableMeta = approvaldurable.MessageSendDurableMeta

func buildMessageSendDurable(
	machine, session string,
	in messageSendInput,
	meta messageSendDurableMeta,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	return approvaldurable.BuildMessageSendDurable(machine, session, in, meta, ix, replacement, denied, unanswered)
}

func (s *Service) executeDurableMessageSend(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	return (approvaldurable.MessageSendFlow{}).ExecuteDurable(messageSendPortFor(s), ctx, d, r)
}

func (s *Service) discardDurableMessageSend(ctx context.Context, d approvalops.Durable, status string) {
	s.outboundComposers().RecordCardDiscarded(approvaldurable.DurableMessageSendEventID(d), status)
	approvaldurable.DiscardDurableMessageSend(messageSendPortFor(s), ctx, d, status)
}

func (s *Service) recordMessageSendDecline(ctx context.Context, machine, session, cardID string, in messageSendInput, meta messageSendDurableMeta) {
	approvaldurable.RecordMessageSendDecline(messageSendPortFor(s), ctx, machine, session, cardID, in, meta)
}

func (s *Service) applyPreparedMessageSend(
	applyCtx context.Context,
	machine, session, cardID string,
	in messageSendInput,
	meta messageSendDurableMeta,
	prepared outboundtext.Message,
	res proto.Resolution,
	liveCard bool,
	recordFailure func(error),
) (string, error) {
	return (approvaldurable.MessageSendFlow{}).Apply(messageSendPortFor(s), applyCtx, machine, session, cardID, in, meta, prepared, res, liveCard, recordFailure)
}

// messageSendPort is the root side of the approved send execution. It is a local
// seam, not the capped approvaldurable.Host interface.
type messageSendPort struct {
	platform.Base
	s *Service
}

var _ approvaldurable.MessageSendPort = messageSendPort{}

func messageSendPortFor(s *Service) approvaldurable.MessageSendPort {
	return messageSendPort{Base: s, s: s}
}

func (p messageSendPort) OutboundSendBlocked(ctx context.Context, machine, session string) bool {
	return p.s.outboundSendBlocked(ctx, machine, session)
}

func (p messageSendPort) InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return p.s.inboxConfigFresh(ctx)
}

func (p messageSendPort) OutboundIdentity(ctx context.Context) (string, error) {
	return p.s.outboundIdentity(ctx)
}

func (p messageSendPort) OutboundPreTransportError(err error) bool {
	return isOutboundPreTransportError(err)
}

func (p messageSendPort) ToneCardFor(text string, card proto.ToneCardRef) proto.ToneCardRef {
	return p.s.ownerstyle().ToneCardFor(text, card)
}

func (p messageSendPort) OwnerMessageSendDecided(ctx context.Context, machine, session, channel, target, scenario, identity string, approved bool, interactionID string) {
	p.s.ownerMessageSendDecided(ctx, machine, session, channel, target, scenario, identity, approved, interactionID)
}

func (p messageSendPort) StandingLock()   { p.s.standingMu.Lock() }
func (p messageSendPort) StandingUnlock() { p.s.standingMu.Unlock() }

func (p messageSendPort) ConnectorReply(ctx context.Context, source string, reply connector.InboxReply, sendID string) (bool, error) {
	return p.s.connectorReply(ctx, source, reply, sendID)
}

func (p messageSendPort) SendPreparedOutbound(ctx context.Context, chosen *assistantwire.InboxOutboundOption, channel, dispatchTarget, sendText, auditText, sendID string, mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool, approval approvaldurable.OutboundApproval) (bool, error) {
	return p.s.sendPreparedOutbound(ctx, chosen, channel, dispatchTarget, sendText, auditText, sendID, mentions, replyTo, replyInThread, approval)
}

// outboundApproval is the audit identity carried to the root's transport boundary.
type outboundApproval = approvaldurable.OutboundApproval
type outboundApprovalKey = approvaldurable.OutboundApprovalKey

// approvaldurableHost is the durable approvals' Host: the Service it forwards to, held in a field (platform_host.go
// says why).
type approvaldurableHost struct {
	platform.Base
	s *Service
}

var _ approvaldurable.Host = approvaldurableHost{}

// hubPreparedBridge is implemented by BusHub to apply or discard hub-retained settings across manager restarts.
type hubPreparedBridge interface {
	applyPreparedHub(ctx context.Context, interactionID string, r proto.Resolution) (string, error)
	discardPreparedHub(ctx context.Context, interactionID, status string)
}

func (h approvaldurableHost) ApplyHubSetting(ctx context.Context, interactionID string, r proto.Resolution) (string, error) {
	bridge, ok := h.s.hub.(hubPreparedBridge)
	if !ok {
		return "", fmt.Errorf("%w: hub prepared approval bridge is unavailable", approvalops.ErrNotApplied)
	}
	return bridge.applyPreparedHub(ctx, interactionID, r)
}

func (h approvaldurableHost) ApplyOwnSetting(ctx context.Context, call ToolCall, action, key string, value json.RawMessage, lang, proposal, expectedDigest string) (string, error) {
	s := h.s
	if err := s.checkPersonaSettingLocation(ctx, call, personaSettingsInput{Action: action, Key: key, Value: value}); err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	o, found, err := s.lookupManagedOwnSetting(ctx, key)
	if err != nil {
		return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
	}
	if !found {
		return "", approvalops.ErrStale
	}
	fresh, err := s.prepareOwnSettingAction(ctx, o, action, value)
	if err != nil {
		return "", fmt.Errorf("%w: validate the approved operation against current state: %v", approvalops.ErrNotApplied, err)
	}
	if fresh == nil || fresh.apply == nil {
		return "", approvalops.ErrStale
	}
	l := i18n.Lang(lang)
	if l == "" {
		l = s.lang(ctx)
	}
	freshProposal := fresh.card(l)
	if freshProposal != proposal || fresh.effectiveDigest(o.Key, action, freshProposal) != expectedDigest {
		return "", approvalops.ErrStale
	}
	return fresh.apply(ctx)
}

func (h approvaldurableHost) ApprovalWaitingWindow() time.Duration { return approvalWaitingWindow }

func (h approvaldurableHost) BatchSettingsHooks(call ToolCall) settings.BatchHooks {
	return h.s.batchSettingsHooks(call)
}

func (h approvaldurableHost) DiscardHubSetting(ctx context.Context, interactionID, status string) {
	if bridge, ok := h.s.hub.(hubPreparedBridge); ok {
		bridge.discardPreparedHub(ctx, interactionID, status)
	}
}

func (h approvaldurableHost) DiscardMessageSend(ctx context.Context, d approvalops.Durable, status string) {
	h.s.discardDurableMessageSend(ctx, d, status)
}

func (h approvaldurableHost) ExecuteExternalSources(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	return h.s.externalSources().ExecuteDurable(ctx, d, r)
}

func (h approvaldurableHost) ExecuteMessageSend(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	return h.s.executeDurableMessageSend(ctx, d, r)
}

func (h approvaldurableHost) ExecuteRepositoryAdd(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var meta repositoryAddDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil {
		return "", fmt.Errorf("%w: invalid repository durable metadata: %v", approvalops.ErrNotApplied, err)
	}
	saved, err := h.s.saveRepository(ctx, "", meta.Binding)
	if errors.Is(err, repositoryProblem("duplicate")) {
		return "", approvalops.ErrStale
	}
	if err != nil {
		return "", h.s.repositoryToolError(ctx, err)
	}
	out, err := json.Marshal(struct {
		repositoryBindingView
		RepoID repository.RepositoryID `json:"repo_id"`
	}{saved.view(), repository.RepositoryID(saved.ID)})
	return string(out), err
}

func (h approvaldurableHost) FinishJournal(ctx context.Context, ix proto.Interaction, status, text string, finalized bool) {
	h.s.approvals.Finished(journalPort(h.s), ctx, ix, status, text, finalized)
}

func (h approvaldurableHost) HasApprovalJournal(ctx context.Context, ix proto.Interaction) (bool, error) {
	_, found, err := h.s.approvals.Record(journalPort(h.s), ctx, ix)
	return found, err
}

func (h approvaldurableHost) HistoryTimeout() time.Duration { return historyTimeout }

func (h approvaldurableHost) HubKeepsSettings() bool {
	_, ok := h.s.hub.(hubPreparedBridge)
	return ok
}

func (h approvaldurableHost) LivePreparedCreatedAt(id string) (time.Time, bool) {
	v, ok := h.s.fleet.cards.View(id)
	if !ok || !v.PreparedDurable() {
		return time.Time{}, false
	}
	return v.Ix().CreatedAt, true
}

func (h approvaldurableHost) RecordEnd(ix proto.Interaction, status string, r *proto.Resolution) error {
	return h.s.recordEndOccurrenceStrict(ix, status, r)
}

func (h approvaldurableHost) RecordEndBy(ix proto.Interaction, status, by string, r *proto.Resolution) error {
	return h.s.recordEndOccurrenceStrictBy(ix, status, by, r)
}

func (h approvaldurableHost) RestoresItself(ix proto.Interaction) bool {
	return outboundSettingsCard(ix) || ownerActionProposal(ix)
}

func (h approvaldurableHost) TellResolved(done assistantwire.FleetResolved) { h.s.tellResolved(done) }

// journalFlowPort is the root's side of approvaldurable.JournalPort: it forwards
// the journal flow's fleet/relay/history effects to the Service. Like
// approvaldurableHost it holds platform.Base as a field ({s, s}) rather than
// embedding *Service, so the compiler does not generate wrappers for the
// Service's thousands of methods.
type journalFlowPort struct {
	platform.Base
	s *Service
}

var _ approvaldurable.JournalPort = journalFlowPort{}

// journalPort builds the journal flow port for s.
func journalPort(s *Service) approvaldurable.JournalPort {
	return journalFlowPort{Base: s, s: s}
}

func (p journalFlowPort) DeliverResult(ctx context.Context, entry approvaldurable.JournalEntry) error {
	return p.s.deliverApprovalResult(ctx, entry)
}

func (p journalFlowPort) LeaseContext() context.Context { return p.s.writerLease.Held() }

func (p journalFlowPort) FinishRecovered(entry approvaldurable.JournalEntry) error {
	return p.s.approvals.FinishRecoveredEntry(resolvePortFor(p.s), entry)
}

func (p journalFlowPort) RevokeDetachedGrant(ctx context.Context, entry approvaldurable.JournalEntry) error {
	return p.s.approvals.Detached.Revoke(ctx, p.s.store(), entry.ID, func(fingerprint string, createdAt time.Time) bool {
		return approvaldurable.DetachedGrantMatchesJournal(fingerprint, createdAt, entry.Fingerprint, entry.UpdatedAt, entry.Status)
	})
}

func (p journalFlowPort) RetainDetachedWaiting(ctx context.Context, entry approvaldurable.JournalEntry) (bool, error) {
	return p.s.retainDetachedWaiting(ctx, entry)
}

func (p journalFlowPort) RetainDurableWaiting(ctx context.Context, entry approvaldurable.JournalEntry) (bool, error) {
	return p.s.retainDurableWaiting(ctx, entry)
}

func (p journalFlowPort) OwnsDetachedWaiting(entry approvaldurable.JournalEntry) bool {
	return p.s.ownsDetachedWaiting(entry)
}

func (p journalFlowPort) OwnsDurableWaiting(entry approvaldurable.JournalEntry) bool {
	return p.s.ownsDurableWaiting(entry)
}

func (p journalFlowPort) RestoreInteractions(ctx context.Context) { p.s.restoreInteractions(ctx) }

func (p journalFlowPort) ReconcileInterrupted(ctx context.Context) {
	// #35551: interrupted/withdrawn rows abort their journal occurrence through the
	// root's locked handler rather than the nil-abort fail-close path.
	p.s.approvalDurable().ReconcileInterruptedWithAbort(ctx, p.s.approvalJournalAborted)
}

func (p journalFlowPort) HistoryTimeout() time.Duration { return historyTimeout }

// resolvePort is the root's side of the approval flows (approvaldurable.ResolvePort): the cards, and the journal,
// deadline, history and notification effects of the Service. Like journalFlowPort it holds platform.Base as a field.
type resolvePort struct {
	platform.Base
	s *Service
}

var _ approvaldurable.RecoveryPort = resolvePort{}

func resolvePortFor(s *Service) resolvePort { return resolvePort{Base: s, s: s} }

func (p resolvePort) Cards() *cardbook.Book { return &p.s.fleet.cards }

func (p resolvePort) SessionList() cardbook.Sessions { return cardSessions{p.s} }

func (p resolvePort) Windows() cardbook.Windows { return p.s.approvalWindows() }

func (p resolvePort) Grace() cardbook.Grace { return p.s.cardGrace() }

// approvalWindows are the times an approval is waited for, and what ends them.
func (s *Service) approvalWindows() cardbook.Windows {
	runCtx := s.runCtx()
	return cardbook.NewWindows(approvalInitialWait, approvalWaitingWindow, clarificationPauseBudget, approvalStaleNoticeAfter,
		func(card *cardbook.Card, gen uint64) {
			if runCtx.Err() == nil {
				clarifyFlow.WaitOver(resolvePortFor(s), card, gen)
			}
		},
		func(card *cardbook.Card) { clarifyFlow.PausedTooLong(resolvePortFor(s), card) },
		s.refreshPreparedStaleness)
}

func (p resolvePort) WaitingWindow() time.Duration { return approvalWaitingWindow }

func (p resolvePort) PauseBudget() time.Duration { return clarificationPauseBudget }

func (p resolvePort) DispatchConversationScheduled(ctx context.Context, machine, session string) bool {
	return p.s.dispatchConversationClass(ctx, machine, session) == dispatchClassScheduled
}

func (p resolvePort) StartApprovalJournal(ctx context.Context, ix proto.Interaction, waitingUntil time.Time) error {
	return p.s.approvals.Start(journalPort(p.s), ctx, ix, waitingUntil)
}

func (p resolvePort) UpdateInteractionDeadline(ctx context.Context, id string, createdAt time.Time, deadline time.Time) error {
	return p.s.updateInteractionDeadline(ctx, id, createdAt, deadline)
}

func (p resolvePort) JournalAborted(ctx context.Context, ix proto.Interaction) {
	p.s.approvals.Aborted(journalPort(p.s), ctx, ix)
}

func (p resolvePort) ShowCard(ix proto.Interaction) { p.s.show(ix) }

func (p resolvePort) ArmPendingReminder(ix proto.Interaction) { p.s.armPendingReminder(ix) }

func (p resolvePort) JournalStarted(ctx context.Context, ix proto.Interaction) error {
	return p.s.approvals.Started(journalPort(p.s), ctx, ix)
}

func (p resolvePort) PrepareClarifySend(ctx context.Context, ix proto.Interaction, text, clientMsgID, cardID string, origin *approvaldurable.ClarificationOrigin) (approvaldurable.ClarifySend, error) {
	return p.s.prepareClarifySend(ctx, ix, text, clientMsgID, cardID, origin)
}

func (p resolvePort) UserSpoke(ctx context.Context, machine, session string) {
	p.s.UserSpoke(ctx, SessionRef{MachineID: machine, SessionID: session})
}

func (p resolvePort) JustMeSent(machine, session string) {
	p.s.meetingHooks().JustMeSent(machine, session)
}

func (p resolvePort) SameMachine(a, b string) bool { return p.s.sameMachine(a, b) }

func (p resolvePort) RandomHex(n int) string { return randomHex(n) }

func (p resolvePort) RelayInDoubt(err error) bool { return relayInDoubt(err) }

func (p resolvePort) Durable() *approvaldurable.Component { return p.s.approvalDurable() }

func (p resolvePort) HistoryTimeout() time.Duration { return historyTimeout }

func (p resolvePort) AlreadyAnswered(id, status string, kept proto.Resolution) error {
	return &answeredJustNow{id: id, status: status, kept: kept}
}

func (p resolvePort) TerminalError(notice cardbook.TerminalNotice) error {
	return &answeredJustNow{
		id:     notice.ID,
		status: notice.Status,
		code:   notice.Code,
		reason: notice.Reason,
		msg:    notice.Msg,
		kept:   notice.Kept,
	}
}

func (p resolvePort) UpdatePreparedExpiry(ctx context.Context, card *cardbook.Card, deadline time.Time) error {
	return p.s.updatePreparedApprovalExpiry(ctx, card, deadline)
}

func (p resolvePort) FinishPending(card *cardbook.Card) { p.s.finishPending(card) }

func (p resolvePort) JournalApplying(ctx context.Context, ix proto.Interaction) error {
	return p.s.approvals.Applying(journalPort(p.s), ctx, ix)
}

func (p resolvePort) KeepAlways(ix proto.Interaction, r proto.Resolution) { p.s.keepAlways(ix, r) }

func (p resolvePort) RecordEndOccurrenceStrictBy(ix proto.Interaction, status, by string, kept *proto.Resolution) error {
	return p.s.recordEndOccurrenceStrictBy(ix, status, by, kept)
}

func (p resolvePort) RecordEndBy(id, status, by string, kept *proto.Resolution) {
	p.s.recordEndBy(id, status, by, kept)
}

func (p resolvePort) JournalFinished(ctx context.Context, ix proto.Interaction, status, text string, finalized bool) {
	_ = p.s.approvals.Finished(journalPort(p.s), ctx, ix, status, text, finalized)
}

func (p resolvePort) ClearCardNotice(id string, createdAt time.Time) {
	p.s.approvalDurable().ClearCardNotice(id, createdAt)
}

func (p resolvePort) ChannelsEnded(ix proto.Interaction, kept *proto.Resolution) {
	p.s.channelsEnded(ix, kept)
}

func (p resolvePort) CardBurstResolved(ctx context.Context, ix proto.Interaction, kept proto.Resolution, status string) {
	p.s.cardBurstTracker().OnResolved(p.s.cardBurstScope(ctx, ix), ix, kept, status)
}

func (p resolvePort) InteractionResolvedSoon(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string) {
	p.s.interactionResolvedSoon(ctx, InteractionResolved{Interaction: ix, Resolution: r, Status: status})
}

// replayPort is the root side of detached original-hook replay. It embeds the
// resolve/recovery port so the moved state machine keeps the same fleet and
// journal effects.
type replayPort struct {
	resolvePort
}

func replayPortFor(s *Service) approvaldurable.DetachedReplayPort {
	return replayPort{resolvePort: resolvePortFor(s)}
}

func (p replayPort) RestoreInteractions(ctx context.Context) { p.s.restoreInteractions(ctx) }

func (p replayPort) RetainDetachedWaiting(ctx context.Context, entry approvaldurable.JournalEntry) (bool, error) {
	return p.s.retainDetachedWaiting(ctx, entry)
}

func (p replayPort) OwnsDetachedWaiting(entry approvaldurable.JournalEntry) bool {
	return p.s.ownsDetachedWaiting(entry)
}

func (p replayPort) RecoverManagerApprovalJournals() { p.s.recoverManagerApprovalJournals() }

func (p replayPort) RetryRecovery() {
	p.s.approvals.Mu.Lock()
	p.s.approvals.RetryRecoveryLocked(journalPort(p.s))
	p.s.approvals.Mu.Unlock()
}

func (p replayPort) CheckRecordedOccurrence(ctx context.Context, ix proto.Interaction) error {
	return p.s.checkRecordedInteractionOccurrence(ctx, ix)
}

func (p replayPort) ReplayStoredOccurrence(ctx context.Context, ix proto.Interaction) (proto.Interaction, bool, bool, error) {
	st, ok := p.s.store().(interactionRecorder)
	if !ok {
		return proto.Interaction{}, false, false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	rec, err := st.InteractionRecord(readCtx, ix.ID)
	if err != nil {
		return proto.Interaction{}, false, true, err
	}
	if rec == nil {
		return proto.Interaction{}, false, true, nil
	}
	return rec.Interaction, askround.SameOccurrence(ix, rec.Interaction), true, nil
}

func (p replayPort) LocalPreparedCard(id string) bool {
	v, ok := p.s.fleet.cards.View(id)
	return ok && (v.Local() || v.HasPrepared() && !v.PreparedTerminal())
}

func (p replayPort) ReplayOutcome(id string) (proto.Resolution, bool) {
	_, r, ended := p.s.outcome(id)
	return r, ended
}

func (p replayPort) OriginalOutcomeStatus(ctx context.Context, id string) (string, error) {
	st := p.s.fleetStore()
	if st == nil {
		return "", nil
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	status, _, err := st.InteractionOutcome(readCtx, id)
	return status, err
}

func optionFollowUpMessage(a *acceptance.Ask, idx int) *assistantwire.CompositeBotMessage {
	if a == nil {
		return nil
	}
	return approvaldurable.OptionFollowUpMessage(a.OptionFollowUps, idx)
}

func hasOptionFollowUps(a *acceptance.Ask) bool {
	return a != nil && approvaldurable.HasOptionFollowUps(a.OptionFollowUps)
}

func formatCompositeFollowUpCardNotice(l i18n.Lang, a *acceptance.Ask, targetDisplay func(*assistantwire.CompositeBotMessage) string) string {
	if a == nil {
		return ""
	}
	return approvaldurable.FormatCompositeFollowUpCardNotice(l, len(a.Options), a.OptionFollowUps, targetDisplay)
}

func formatCompositeFollowUpsSection(l i18n.Lang, a *acceptance.Ask, targetDisplay func(*assistantwire.CompositeBotMessage) string, markdown bool) string {
	if a == nil {
		return ""
	}
	return approvaldurable.FormatCompositeFollowUpsSection(l, len(a.Options),
		func(i int) string { return a.Options[i].Label }, a.OptionFollowUps, targetDisplay, markdown)
}

// issueCompositeOneShot accepts a human decision only. Automatic answers and
// outside decisions cannot mint grants.
func (s *Service) issueCompositeOneShot(ctx context.Context, t Todo, a *acceptance.Ask, optionIdx int, decisionID string) bool {
	if approvaldurable.CompositeOneShotSuppressed(ctx) || a == nil || a.ByDefault || a.OutsideID != "" || t.ID == "" {
		return false
	}
	raw := optionFollowUpMessage(a, optionIdx)
	if raw == nil {
		return false
	}
	var supervisor string
	if t.Supervision != nil {
		supervisor = strings.TrimSpace(t.Supervision.Supervisor)
	}
	owner := approvaldurable.OutboundApproval{
		ID: "cos_" + randomHex(8), Todo: t.ID, Decision: decisionID,
		Machine: strings.TrimSpace(s.settings(ctx).MachineID), Session: strings.TrimSpace(t.Origin),
	}
	if err := s.oneShot.Issue(owner, supervisor, *raw); err != nil {
		s.logf("task %s: composite one-shot skipped: %v", t.ID, err)
		return false
	}
	return true
}

// Check the task and session on a single snapshot, including after consumption.
// A probe never writes approval details or spends the grant.
func (s *Service) matchCompositeOneShot(machine, session, channel, identity, target, payloadHash string, send *outboundApproval) bool {
	if session == "" {
		return false
	}
	activeTodo := s.activeTodoOf(machine, session)
	scope := func(todoID, hubMachine, origin, supervisor string) (active, inScope bool) {
		cur, ok := s.todoNow(todoID)
		if !ok || cur.Cancelled() || cur.Supervision.state(cur) == reviewCancelled {
			return false, false
		}
		if activeTodo == "" {
			owner := session == supervisor || session == origin
			return true, owner && (hubMachine == "" || machine != "" && s.sameMachine(machine, hubMachine))
		}
		if activeTodo != todoID {
			return true, false
		}
		for _, ag := range cur.Agents {
			if ag.SessionID == session && (ag.MachineID == machine || s.sameMachine(machine, ag.MachineID)) {
				return true, ag.active()
			}
		}
		return true, true
	}
	g, ok := s.oneShot.MatchScoped(s.oneShot.Now(), channel, identity, target, payloadHash, scope, send != nil)
	if ok && send != nil {
		send.ID, send.Decision, send.Todo = g.ID, g.DecisionID, g.TodoID
		send.Kind = outboundvoice.KindCompositeOneShot
	}
	return ok
}

// Prepared-card registration, staleness and the clarify send handle.
var (
	errApprovalClarifying = approvaldurable.ErrApprovalClarifying
	// clarifyFlow is the stateless clarify orchestration moved to the durable
	// package (#34788). It takes the per-Service port, so no Service field is needed.
	clarifyFlow = approvaldurable.ClarifyFlow{}
	// resolveFlow is the stateless resolve/terminal orchestration moved to durable.
	resolveFlow = approvaldurable.ResolveFlow{}
	// clarificationPauseBudget is cumulative per card, not per question.
	clarificationPauseBudget = 24 * time.Hour
	// clarifyQuestionRunes is the root name for the cardpolicy validation bound
	// (#34788); the deny-note sanitizer and white-box tests name it here.
	clarifyQuestionRunes = cardpolicy.ClarifyQuestionRunes
	// approvalInitialWait bounds how long a prepared tool call holds its conversation's turn before returning the
	// non-final waiting result. The owner still has the much longer waiting window to answer the retained card.
	approvalInitialWait = 75 * time.Second
	// approvalWaitingWindow is how long a prepared card stays pending after the original tool call returned unanswered.
	approvalWaitingWindow = 24 * time.Hour
	// approvalStaleNoticeAfter is how old a drafted prepared approval card must be before showing its drafted-age notice.
	approvalStaleNoticeAfter = cardpolicy.DraftAgeAfter
)

// waitPreparedCard registers an authoritative prepared approval. The original
// caller returns either its final tool result or, on the first accepted
// question, a non-final Clarifying outcome while the card stays pending.
func (s *Service) waitPreparedCard(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	if reservedCard(ix) || ix.Kind != proto.IxPermission || op.Apply == nil {
		return approvalops.Outcome{}, cardbook.ErrCannotAsk
	}
	if out, planned, err := ownercard.ApplyPlanCard(ctx, ix, op); planned {
		return out, err
	}
	if proto.InternalMaintenanceApproval(ix) {
		approvaldurable.NotifyOnRegistered(ctx)
		return approvaldurable.WaitOneShotPreparedCard(ctx, ix, op, s.ask)
	}
	if out, ok, err := s.tryAutonomousPreparedCard(ctx, &ix, &op); ok {
		return out, err
	}
	state := cardbook.NewPrepared(ctx, op, !s.preparedCardHasLiveOrigin(ctx, ix.MachineID, ix.SessionID))
	_, err := s.waitInteractionPrepared(ctx, s.ownCard(ctx, ix), state)
	outcome, _, waiting, resultErr := state.Result(&s.fleet.cards)
	if errors.Is(err, errApprovalClarifying) {
		if waiting {
			return approvalops.Outcome{Clarifying: true, Text: approvalops.WaitingText}, nil
		}
		return approvalops.Outcome{Clarifying: true, Text: approvalops.ClarifyingText}, nil
	}
	if err == nil {
		err = resultErr
	}
	if err != nil {
		return approvalops.Outcome{}, err
	}
	return outcome, nil
}

func (s *Service) preparedCardHasLiveOrigin(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	if err := s.conversationAvailable(ctx, machine, session); err == nil {
		var listed bool
		s.fleet.mu.Lock()
		_, listed = s.fleet.prev[machine][session]
		s.fleet.mu.Unlock()
		if !listed {
			if _, ok := s.session(ctx, machine, session); !ok {
				return false
			}
		}
	}
	return true
}

// publishDetachedPreparedCard registers and announces an already-frozen prepared approval card
// once after background async composition finishes (clarified=true, waiting=true, closed release,
// 24h approvalWaitingWindow). The caller must have pre-written the approval journal entry with
// fixedCreatedAt before returning to the tool caller so crash/restart recovery remains lossless.
func (s *Service) publishDetachedPreparedCard(ctx context.Context, ix proto.Interaction, op approvalops.Operation, fixedCreatedAt time.Time) error {
	if reservedCard(ix) || ix.Kind != proto.IxPermission || op.Apply == nil {
		return cardbook.ErrCannotAsk
	}
	if s.fleetOn() {
		s.restoreInteractions(ctx)
	}
	unlockAdmission := s.fleet.admissions.Lock(ix.ID)
	admissionHeld := true
	releaseAdmission := func() {
		if admissionHeld {
			admissionHeld = false
			unlockAdmission()
		}
	}
	defer releaseAdmission()
	ix = screencard.CleanTitle(s.ownCard(ctx, ix))
	ix.CanClarify, ix.NoHandBack = true, true
	ix.Private = ix.Private || s.meetingHooks().JustMeNow(ix.MachineID, ix.SessionID)
	ix.CreatedAt = fixedCreatedAt
	deadline := time.Now().Add(approvalWaitingWindow).UTC()
	ix.ExpiresAt = deadline
	if !ix.MirrorMain {
		if _, ok := s.mainApprovalMirror(ctx, ix); ok {
			ix.MirrorMain = true
		}
	}
	ix = s.bindInteractionTodo(ctx, ix)
	var durable *approvalops.Durable
	if op.Durable != nil {
		defer s.approvalDurable().ClearComposing(ix.ID)
		d, ok, promErr := s.approvalDurable().PromoteOrPersist(ctx, ix, op, s.physicalAliases)
		if promErr != nil {
			return promErr
		}
		if ok {
			durable = d
			ix.Resumable = true
		}
	}
	if burst := s.cardBurstTracker().Observe(s.cardBurstScope(ctx, ix), ix); burst.Tripped() {
		if res, ok := burst.FailClosedResolution(ix); ok {
			s.approvalDurable().Finish(ctx, ix, durable, db.PreparedApprovalCancelled)
			s.noteCardBurstTripped(ix, burst)
			return errors.New(res.Message)
		}
	} else if note := burst.CoalesceNote(); note != "" {
		ix.Reason = strings.TrimSpace(ix.Reason + " " + note)
	}
	var waitingUntil time.Time
	if ix.Resumable && durable != nil {
		waitingUntil = deadline
	}
	if err := s.approvals.Start(journalPort(s), ctx, ix, waitingUntil); err != nil {
		s.approvalDurable().Finish(ctx, ix, durable, db.PreparedApprovalCancelled)
		return err
	}
	draft := cardbook.NewDraft(ix, time.Time{}).Prepared(cardbook.NewRetained(s.runCtx(), op, durable, deadline)).Kept(s.approvalWindows(), false)
	placed := s.fleet.cards.Register(draft, nil)
	if old := placed.Replaced(); old != nil {
		_ = resolveFlow.Publish(resolvePortFor(s), old, "cancelled")
	}
	s.record(ix)
	releaseAdmission()
	if v, ok := s.fleet.cards.View(ix.ID); ok && s.fleet.cards.IsCurrent(placed.Card()) && v.StillPending() {
		s.announce(ix)
		s.armPendingReminder(ix)
	}
	return nil
}

// refreshPreparedStaleness shows an approval again as it gets older, so the apps and the hub's copy say how long ago it
// was drafted. It is no second push.
func (s *Service) refreshPreparedStaleness(card *cardbook.Card) {
	if ix, ok := s.fleet.cards.Refresh(card, s.approvalWindows()); ok {
		s.show(ix)
	}
}

func (s *Service) withPreparedStaleness(ix proto.Interaction) proto.Interaction {
	if ix.Kind != proto.IxPermission || !ix.CanClarify || ix.CreatedAt.IsZero() || ix.Secret {
		return ix
	}
	lang := i18n.Default
	if s != nil && s.hub != nil {
		lang = s.lang(context.Background())
	}
	if s != nil && ix.ToolName == "message_send" {
		if notice := s.approvalDurable().CardNotice(ix.ID, ix.CreatedAt); notice != "" {
			ix = cardpolicy.ApplyCoordinationNotice(ix, lang, notice)
		}
	}
	return approvaldurable.ApplyStalenessNotice(ix, lang, time.Now())
}

type clarifyingCardKey struct{}

func withClarifyingCard(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, clarifyingCardKey{}, id)
}

func clarifyingCardOf(ctx context.Context) string {
	id, _ := ctx.Value(clarifyingCardKey{}).(string)
	return id
}

// clarifySendHandle keeps the wire params (a root map) and the optional Feishu
// run on the root side of the durable ClarifySend seam.
type clarifySendHandle struct {
	s       *Service
	machine string
	params  map[string]any
	run     *channel.Run
}

func (h *clarifySendHandle) Send(ctx context.Context) error {
	return h.s.sendOnce(ctx, h.machine, h.params)
}

func (h *clarifySendHandle) StartRun() {
	if h.run != nil {
		h.s.startChannelRun(h.run)
	}
}

func (h *clarifySendHandle) RunID() string {
	if h.run != nil {
		return h.run.ID
	}
	return ""
}

// prepareClarifySend builds the exact conversation send params and, for a
// Feishu origin, the channel watcher run. The param map stays in the root.
func (s *Service) prepareClarifySend(ctx context.Context, ix proto.Interaction, text, clientMsgID, id string, origin *approvaldurable.ClarificationOrigin) (approvaldurable.ClarifySend, error) {
	questionParams := map[string]any{"session_id": ix.SessionID, "text": text, "client_msg_id": clientMsgID}
	if token := assistantwire.ClarificationProofOf(ctx); token != "" {
		questionParams[assistantwire.ClarificationProofParam] = token
		questionParams[assistantwire.ClarificationInteractionParam] = id
	}
	params, err := s.SendParams(withClarifyingCard(ctx, id), SendParams{MachineID: ix.MachineID, SessionID: ix.SessionID, Params: questionParams, VerbatimText: true})
	if err != nil {
		return nil, err
	}
	var run *channel.Run
	if origin != nil && origin.Channel == channel.Feishu {
		// Base is captured before the owner's message, as for every channel run:
		// the watcher must read this question's answer, not an older turn.
		base := s.lastBase(ctx, ix.MachineID, ix.SessionID)
		run = &channel.Run{ID: "approval-" + id + "-" + randomHex(4), Channel: channel.Feishu,
			MachineID: ix.MachineID, SessionID: ix.SessionID, TargetKind: channel.TargetConversation,
			ReplyTo: origin.MessageID, Started: time.Now().UTC(), Base: base.seq, BaseHistory: base.history,
			MsgIDs: []string{clientMsgID}, Ext: map[string]string{"clarify": id, "chat": origin.ChatID}}
	}
	return &clarifySendHandle{s: s, machine: ix.MachineID, params: params, run: run}, nil
}

type approvalEndHandledKey struct{}

// Detached continuation consume and restored-card adapters.

// consumeDetachedGrant adapts the book's ordered matching and single-consume
// persistence to the root's approval journal and inline-result retirement.
func (s *Service) consumeDetachedGrant(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	// The journal lookup records the winning candidate's entry so the inline
	// retire hook can remove that same record. Consume calls the lookup at most
	// once for the candidate it goes on to consume.
	var journal approvaldurable.JournalEntry
	return s.approvals.Detached.Consume(ctx, s.store(), ix,
		func(ctx context.Context, id, fingerprint string, createdAt time.Time) (string, string, bool, bool, error) {
			entry, found, err := s.approvals.GrantRecord(journalPort(s), ctx, id, fingerprint, createdAt)
			journal = entry
			return entry.Status, entry.Result, entry.Finalized, found, err
		},
		func(ctx context.Context, sessionID, id string, matchContinuation func(digest string, cutoff time.Time) bool) {
			s.retireInlineApprovalResult(ctx, sessionID, id, matchContinuation, journal)
		},
	)
}

// A late release acknowledgement can arrive while the manager still has only
// the durable card. Read the journal only for a pending detachable command.
func (s *Service) detachedNodeEndAfterRelease(ctx context.Context, ix proto.Interaction) (bool, error) {
	if !ix.Detachable || !ix.Resumable {
		return false, nil
	}
	entry, found, err := s.approvals.Record(journalPort(s), ctx, ix)
	return approvaldurable.NodeEndAfterRelease(ix, entry, found), err
}

// restoredDetached is the approval of a stored command that its journal kept for the owner, nil when it has none.
// False leaves the card out: a terminal or unreconstructable entry is the startup finalizer's.
func (s *Service) restoredDetached(ix, stored proto.Interaction, entry approvaldurable.JournalEntry) (*cardbook.Prepared, bool) {
	if !ix.Detachable || entry.ID == "" || !entry.MatchesStored(stored) { // another pending occurrence may have reused the ID
		return nil, true
	}
	if !ix.CreatedAt.Equal(stored.CreatedAt) || !entry.CanResumeDetached(stored) || !entry.WaitingUntil.After(time.Now()) {
		return nil, false
	}
	ix.ExpiresAt = stored.ExpiresAt
	return s.detachedApproval(ix, func(op approvalops.Operation) *cardbook.Prepared {
		return cardbook.NewRetained(s.runCtx(), op, nil, stored.ExpiresAt)
	}), true
}

// detachedApproval is the approval of command ix, which prepare makes of its operation.
func (s *Service) detachedApproval(ix proto.Interaction, prepare func(approvalops.Operation) *cardbook.Prepared) *cardbook.Prepared {
	var state *cardbook.Prepared
	state = prepare(approvalops.Operation{
		Denied:     "The owner denied this command. Nothing was executed. Do not retry it or create another approval for the same call.",
		Unanswered: "The approval ended without an owner Allow. Nothing was executed; do not retry unless the owner asks.",
		Apply: func(applyCtx context.Context, r proto.Resolution) (string, error) {
			if !s.fleet.cards.LetGo(state) {
				if r.Remembered {
					return "A newer Always allow covers this exact command through the original hook.", nil
				}
				return "The owner allowed this exact command through the original hook.", nil
			}
			if r.Remembered {
				// A newer explicit Always decision covers this sibling card. Its
				// late card must not mint another one-time grant or ask the model to
				// repeat a call that a later owner turn may already have run.
				s.fleet.cards.ReportAs(state, "covered")
				return "A newer Always allow covers this exact call. This older card executed nothing and requests no automatic retry; check whether the call already ran before making a later explicit call.", nil
			}
			if err := s.approvals.Detached.Put(applyCtx, s.store(), ix, r); err != nil {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
			}
			s.fleet.cards.ReportAs(state, "approved")
			return cardpolicy.DetachedContinuationText(ix, r), nil
		},
	})
	return state
}

// waitDetachedCard uses the prepared-approval coordinator for its first-answer-
// wins claim, clarification, durable result delivery and short initial wait.
// Apply creates a continuation grant only after the original caller was
// released. An immediate Allow returns through the original hook and leaves no
// unused second execution behind.
func (s *Service) waitDetachedCard(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	state := s.detachedApproval(ix, func(op approvalops.Operation) *cardbook.Prepared { return cardbook.NewPrepared(ctx, op, false) })
	res, err := s.waitInteractionPrepared(ctx, ix, state)
	_, _, waiting, resultErr := state.Result(&s.fleet.cards)
	if errors.Is(err, errApprovalClarifying) {
		if waiting {
			return cardpolicy.WaitingResolution(ix.ID), nil
		}
		text := approvalops.ClarifyingText
		return proto.Resolution{Dismiss: true, Pending: true, ApprovalID: ix.ID, Message: text}, nil
	}
	if err == nil {
		err = resultErr
	}
	if err != nil {
		return proto.Resolution{}, err
	}
	if res.ApprovalID != "" && res.Allow != nil && *res.Allow {
		// A detached Allow is a continuation fact, never an execution permit. The
		// only Allow for a late-approved call comes from consumeDetachedGrant.
		// This also closes a resumable interaction.create replay after its grant
		// was consumed; an immediate Allow has no ApprovalID and keeps the ordinary
		// resumable-hook behavior.
		r := proto.Resolution{Dismiss: true, ApprovalID: res.ApprovalID,
			Message: "The one-time continuation for this approval was already consumed or must be consumed by its exact retry; do not replay the original approval."}
		if !res.Remembered {
			r.Reason = proto.ReasonDetachedApproved
		}
		return r, nil
	}
	return res, nil
}

const detachedApprovalResultSummary = "Terminal"

// Approval result delivery, relay retention and waiting classification.
const approvalRestartCancelledText = prompts.ApprovalRestartCancelledText

var (
	// errApprovalConversationGone is the root name for the durable flow's sentinel;
	// the relay delivery and white-box tests name it here.
	errApprovalConversationGone = approvaldurable.ErrConversationGone
)

// The journal book, its lock/flags and the delivery/recovery state machine live
// in approvaldurable.JournalFlow (approvaldurable/journal_flow.go, #34788). The
// *Service methods below are the root's thin entry points for the call sites and
// tests that name them; the fleet/relay/history side effects stay in the methods
// further down as the flow's JournalPort callbacks.

func (s *Service) approvalJournalAborted(ctx context.Context, ix proto.Interaction) {
	s.approvals.Aborted(journalPort(s), ctx, ix)
}

// Startup and a reconnect can both start this batch. Give it its own manager
// deadline independent of the hook and of preceding scheduler recovery work.
func (s *Service) recoverManagerApprovalJournals() {
	ctx, cancel := context.WithTimeout(s.runCtx(), taskFailTimeout)
	defer cancel()
	s.approvals.Recover(journalPort(s), ctx)
}

// deliverApprovalResult hands one finalized entry to the exact conversation or
// its durable relay queue, within ctx and the writer lease fence: once the fence
// ended it neither sends nor queues. This is the JournalPort.DeliverResult
// callback; the conversation/relay mechanics stay in the root.
func (s *Service) deliverApprovalResult(ctx context.Context, a approvaldurable.JournalEntry) error {
	ctx, unfence := s.writerLease.Bind(ctx)
	defer unfence()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if a.Continuation {
		// Serialize with grant consumption through the actual conversation/queue
		// handoff. If another call consumed first, the late result must not tell
		// the model to execute that same call again (especially under Always).
		s.approvals.Detached.Lock()
		defer s.approvals.Detached.Unlock()
		// An inline consumer can retire the result after the drain took its snapshot.
		if _, found, err := s.approvals.Find(journalPort(s), ctx, a.SameResult); err != nil || !found {
			return err
		}
		pending, err := s.approvals.Detached.ContinuationPendingLocked(ctx, s.store(), a.ID, a.Fingerprint, a.UpdatedAt)
		if err != nil {
			return fmt.Errorf("check detached continuation before delivery: %w", err)
		}
		if !pending {
			a.Result = approvaldurable.ConsumedContinuationText(a.ID)
			a.Status = "consumed"
		}
	}
	if _, deleted, err := s.deletedConversation(ctx, a.MachineID, a.SessionID); err != nil {
		return fmt.Errorf("check the originating conversation's deletion record: %w", err)
	} else if deleted {
		return errApprovalConversationGone
	}
	var res struct {
		OK bool `json:"ok"`
	}
	if err := s.call(ctx, a.MachineID, DeviceSessionGet, map[string]any{"session_id": a.SessionID}, &res); err != nil {
		return err
	}
	if !res.OK {
		// session.get reads the manager's current cache. A restart, an offline
		// node, or a list that has not arrived yet says nothing about deletion.
		return errors.New("the originating conversation is not currently listed")
	}
	title := "Approval result"
	if a.Kind == proto.IxQuestion {
		title = "Question result"
	}
	msg := relayMsg{From: approvalResultFrom + a.ID, FromTitle: title, Tool: askAnswerTool,
		Text: a.Result, ApprovalResultMarker: a.ResultMarker(), At: a.UpdatedAt, Private: a.Private,
		Continuation: a.Continuation, ContinuationDigest: a.Fingerprint}
	if msg.At.IsZero() {
		msg.At = time.Now().UTC()
	}
	if msg.Continuation && msg.OnceID == "" {
		msg.OnceID = relayMsgID(a.SessionID, msg)
	}
	if lost := context.Cause(ctx); errors.Is(lost, db.ErrWriterLeaseLost) {
		return lost // the journal keeps it for the next pass or manager, nothing is queued
	}
	if !s.queueRelaySaved(a.SessionID, msg) {
		return errors.New("the relay queue could not be saved") // the journal still owns the result and tries again
	}
	if c, ok := s.session(ctx, a.MachineID, a.SessionID); ok {
		s.drainRelays(a.MachineID, []proto.Session{c})
	}
	return nil
}

// tryQueuedApprovalRelay words an approval result at the last possible boundary: a repeat of a send in doubt carries
// no retry instruction, and there is only one (approvaldurable/result_repeat.go). Grant consumption stays excluded
// through the actual send, including when an Always rule would let the requested retry execute without a prompt.
func (s *Service) tryQueuedApprovalRelay(ctx context.Context, machine, to string, original *relayMsg) (relayMsg, time.Duration, error) {
	id, approval := strings.CutPrefix(original.From, approvalResultFrom)
	if !approval {
		return s.tryQueuedRelay(ctx, machine, to, original)
	}
	if approvaldurable.SentTwice(original.TriedAt, original.DoubtedAt) {
		return *original, 0, approvaldurable.ErrResultUnconfirmed
	}
	msg := *original
	if !msg.TriedAt.IsZero() {
		msg.OnceID = relayMsgID(to, msg) // the text no longer identifies it
		msg.Text = approvaldurable.RepeatedResultText(id, msg.Text, msg.Continuation)
	}
	if msg.Continuation {
		s.approvals.Detached.Lock()
		defer s.approvals.Detached.Unlock()
		pending, err := s.approvals.Detached.ContinuationPendingLocked(ctx, s.store(), id, msg.ContinuationDigest, msg.At)
		if err != nil {
			return *original, time.Minute, fmt.Errorf("recheck queued detached continuation: %w", err)
		}
		if !pending {
			msg.Text = approvaldurable.ConsumedContinuationText(id)
			msg.ApprovalResultMarker = prompts.ApprovalResultMarker(id, "consumed", "approval", detachedApprovalResultSummary)
		}
	}
	return s.tryQueuedRelayText(ctx, machine, to, original, msg)
}

// approvalUnconfirmed tells the owner that nobody knows whether an approval result arrived. waits: it is still looked for.
func (s *Service) approvalUnconfirmed(ctx context.Context, machine, to string, msg relayMsg, waits bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	notice, lang := approvaldurable.UnconfirmedNotice, s.lang(ctx)
	if waits {
		notice = approvaldurable.UnreadableNotice
	}
	c, listed := s.session(ctx, machine, to)
	name := supervisequeue.OwnerConversationName(lang, to, s.settings(ctx).Main, short(to), c, listed)
	s.push(withCard(ctx, cardRelayRefusal), notice(lang, machine, to, name, strings.TrimPrefix(msg.From, approvalResultFrom)))
}

// retireInlineApprovalResult holds the detached grant book lock through both removals. The
// journal and relay locks are acquired separately. A drain that already read
// the queued head checks that head again under relays.mu before sending it.
// matchesContinuation tests a queued relay message against the consumed grant.
func (s *Service) retireInlineApprovalResult(ctx context.Context, to, id string, matchesContinuation func(digest string, cutoff time.Time) bool, a approvaldurable.JournalEntry) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()
	if a.ID != "" {
		s.approvals.RetireResult(journalPort(s), ctx, a)
	}
	relay.Drop(ctx, &s.relays.mu, relayQueues{s}, to, func(m relayMsg) bool {
		return approvaldurable.IsConsumedInline(approvalResultFrom, id, m.From, m.Continuation, m.ContinuationDigest, m.At, matchesContinuation)
	})
}

// retainDetachedWaiting is the JournalPort.RetainDetachedWaiting callback. It
// classifies a detached candidate against the interaction record and the live fleet.
func (s *Service) retainDetachedWaiting(ctx context.Context, entry approvaldurable.JournalEntry) (bool, error) {
	if s.ownsDetachedWaiting(entry) {
		return true, nil
	}
	recorder, ok := s.store().(interactionRecorder)
	if !ok {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	rec, err := recorder.InteractionRecord(readCtx, entry.ID)
	if err != nil {
		return false, err
	}
	if rec != nil && rec.Status == "pending" && entry.CanResumeDetached(rec.Interaction) && entry.WaitingUntil.After(time.Now()) {
		return true, nil
	}
	// A reconnect can install the card and claim a timely Allow during the read.
	return s.ownsDetachedWaiting(entry), nil
}

func (s *Service) ownsDetachedWaiting(entry approvaldurable.JournalEntry) bool {
	v, ok := s.fleet.cards.View(entry.ID)
	return ok && v.HasPrepared() && v.PreparedWaiting() && entry.MatchesStored(v.Ix())
}

// Display mirrors and the approval explanation route.
var defaultApprovalMirrorTools = settings.DefaultApprovalMirrorTools()

// The read-only tool catalogues and the classification/copy rules moved to
// approvaldurable/mirror.go (#34788, Stage 2 APPR-1); the root keeps the Inbox
// policy catalogues and the *Service settings/extension gathering as the seam.

func approvalMirrorToolName(name string) string { return settings.ApprovalMirrorToolName(name) }

func cleanApprovalMirrorTools(names []string) []string {
	return settings.CleanApprovalMirrorTools(names)
}

func approvalMirrorToolNames(v Settings) []string {
	if v.ApprovalMirrorTools != nil {
		return cleanApprovalMirrorTools(*v.ApprovalMirrorTools)
	}
	return slices.Clone(defaultApprovalMirrorTools)
}

func (s *Service) approvalMirrorToolAllowed(ctx context.Context, ix proto.Interaction) bool {
	v := s.settings(ctx)
	name := approvalMirrorToolName(ix.ToolName)
	custom := []string(nil)
	hasCustom := v.ApprovalMirrorTools != nil
	if hasCustom {
		custom = cleanApprovalMirrorTools(*v.ApprovalMirrorTools)
	}
	extensionKnown, extensionReadOnly := false, false
	if name != "" && s.ext != nil {
		extensionKnown, extensionReadOnly = s.ext.ToolAccess(name)
	}
	return approvaldurable.MirrorToolAllowed(name, ix, inboxReadOnlyTools, inboxReadOnlyPhoneTools,
		custom, hasCustom, extensionKnown, extensionReadOnly)
}

// approvalMirrorMain controls display copies for new cards. Existing copies keep
// following their authoritative card until that card resolves.
func (s *Service) approvalMirrorMain(ctx context.Context) bool {
	return quietOn(s.settings(ctx).ApprovalMirrorMain)
}

// assistantApprovalMirrorEligible is the boundary that persisted display intent
// may never bypass: even an existing copy belongs only to an eligible Assistant
// permission, never to an Agent, a space the main conversation may not read,
// private, nested or server-owned exact proposal card. Exact replies must target
// the authoritative owner-action book.
func (s *Service) assistantApprovalMirrorEligible(ctx context.Context, ix proto.Interaction) bool {
	// Keep the structural short-circuit ahead of the policy lookups exactly as before.
	if ix.Kind != proto.IxPermission || ix.Private || ix.OwnerProposal || ix.SessionID == "" || ix.MirrorOf != "" {
		return false
	}
	return approvaldurable.MirrorEligible(ix, s.ixPolicy(ctx, ix).DeniesMainRead(), s.ixInAssistant(ctx, ix))
}

// nonMainAssistantPermission is the narrow routing boundary shared by the main
// conversation copy and the bot's direct chat. Only owner-decision write tools
// opt in. Agent sessions, private cards, spaces the main conversation may not
// read, questions and display copies themselves never opt in. Existing main
// copies bypass this new-card filter until their authoritative operation ends.
func (s *Service) nonMainAssistantPermission(ctx context.Context, ix proto.Interaction) bool {
	if !s.assistantApprovalMirrorEligible(ctx, ix) || !s.approvalMirrorToolAllowed(ctx, ix) {
		return false
	}
	v := s.settings(ctx)
	if v.Main == "" || ix.SessionID != v.Main {
		return true
	}
	mainMachine := s.confirmedMainMachine(ctx, v)
	return mainMachine != "" && ix.MachineID != mainMachine
}

// approvalMirrorHub reports whether this hub understands display-copy identity,
// validation, normalization and synchronized withdrawal. An older hub receives
// only the authoritative card and keeps its existing behavior.
func (s *Service) approvalMirrorHub(ctx context.Context) bool {
	hello, err := s.hub.Hello(ctx)
	return err == nil && hello.ApprovalMirrors
}

// mainApprovalMirror returns the display-only copy for ix. Only the hub keeps
// this copy; the manager's pending map, decision boundary and aggregate counts
// continue to contain just the authoritative interaction. MirrorMain preserves
// an already-created copy after the preference changes or either side restarts.
func (s *Service) mainApprovalMirror(ctx context.Context, ix proto.Interaction) (proto.Interaction, bool) {
	if !s.assistantApprovalMirrorEligible(ctx, ix) || !s.approvalMirrorHub(ctx) {
		return proto.Interaction{}, false
	}
	if !ix.MirrorMain && (!s.approvalMirrorMain(ctx) || !s.nonMainAssistantPermission(ctx, ix)) {
		return proto.Interaction{}, false
	}
	v := s.settings(ctx)
	mainMachine := s.confirmedMainMachine(ctx, v)
	if v.Main == "" || mainMachine == "" {
		return proto.Interaction{}, false
	}
	return approvaldurable.BuildMirrorInteraction(ix, mainMachine, v.Main), true
}

// recordedApprovalMirrorIntent restores both true and false for the same
// pending occurrence, together with its canonical creation time for the display
// ID. A non-resumable node-listed dialog may be relisted after startup cleanup
// cancelled its row; only the identical timestamp with no owner answer restores
// that intent. Only a genuinely new card falls back to the current setting.
func (s *Service) recordedApprovalMirrorIntent(ctx context.Context, ix proto.Interaction) (intent bool, at time.Time, found bool) {
	return approvaldurable.RestoreMirrorIntent(ctx, ix, historyTimeout,
		func(id string) (proto.Interaction, bool, bool) {
			v, ok := s.fleet.cards.View(id)
			if !ok {
				return proto.Interaction{}, false, false
			}
			cur := v.Ix()
			return cur, true, askround.SameOccurrence(ix, cur)
		}, s.store())
}

// pendingDisplayInteractions is the reconnect snapshot: authoritative pending
// operations plus their display copies, adjacent and in the same order.
func (s *Service) pendingDisplayInteractions(ctx context.Context) []proto.Interaction {
	return approvaldurable.BuildPendingDisplayInteractions(s.pendingInteractions(),
		func(ix proto.Interaction) (proto.Interaction, bool) { return s.mainApprovalMirror(ctx, ix) })
}

// approvalExplanationInput returns arguments from a currently pending owner card.
func (s *Service) approvalExplanationInput(ctx context.Context, id string, created time.Time) (string, json.RawMessage) {
	if !s.approvalPlainExplainOn(ctx) {
		return "", nil
	}
	v, ok := s.fleet.cards.View(id)
	if !ok || v.Claimed() || !v.Told() {
		return "", nil
	}
	ix := v.Ix()
	if !ix.CreatedAt.Equal(created) || ix.Kind != proto.IxPermission || ix.Private || ix.Secret || len(ix.Fields) != 0 || ix.EditableText != "" {
		return "", nil
	}
	return ix.ToolName, ix.ToolInput
}

func (s *Service) approvalExplanationRoute() {
	s.handle(assistantwire.RouteApprovalExplanation, cardpolicy.Handler(fullRole, s.approvalExplanationInput,
		func(ctx context.Context, req ai.Request, out any) error {
			client, _, err := s.models().ResolveDirectPurposeClientFailFast(ctx, "inbox.triage", "approval_explanation")
			if err != nil {
				return err
			}
			if client == nil {
				return errors.New("approval explanation model unavailable")
			}
			return client.JSONRequest(ctx, req, out)
		}))
}

// Result-wording forwarders kept for the root's white-box approval tests.
func approvalResultText(id, status, text string) string {
	return cardpolicy.ApprovalResultText(id, status, text)
}

func approvalResultTextWithSummary(id, status, summary, text string) string {
	return cardpolicy.ApprovalResultTextWithSummary(id, status, summary, text)
}

func questionInvalidationResultText(id, summary string) string {
	return cardpolicy.QuestionInvalidationText(id, summary)
}

func safeInteractionSummary(ix proto.Interaction) string {
	return cardpolicy.SafeInteractionSummary(ix)
}

func shouldNotifyRestartInvalidated(ix proto.Interaction) bool {
	return cardpolicy.RestartInvalidationNotified(ix)
}

func detachedContinuationText(ix proto.Interaction, r proto.Resolution) string {
	return cardpolicy.DetachedContinuationText(ix, r)
}
