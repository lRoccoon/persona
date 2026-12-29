package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/directionwake/daemonalert"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (s *Service) quietMessageRoutes() {
	s.handle(assistantwire.RouteConversationQuietMessages, keptwatch.QuietMessageHandler(decodeBody, s.postQuietMessage))
	s.handle(assistantwire.RouteConversationRelaysDeliver, keptwatch.DeliverHandler(s.resumeUpdates))
}

func (s *Service) postQuietMessage(ctx context.Context, rawTargetID string, in assistantwire.QuietMessageRequest, caller keptwatch.QuietCaller) (assistantwire.QuietMessageReceipt, *keptwatch.QuietMessageError) {
	return keptwatch.PostQuietMessage(ctx, rawTargetID, in, caller, &s.quietMessages, validSessionID, s.canonical, quietServiceHost{s: s})
}

func (s *Service) findQuietTargetSession(ctx context.Context, targetID, preferred string) (string, proto.Session, bool) {
	devices := s.devices(ctx)
	ids := make([]string, 0, len(devices))
	for _, d := range devices {
		ids = append(ids, d.ID)
	}
	return keptwatch.FindTargetSession(ctx, targetID, preferred, ids, s.canonical, s.sessions, s.findSession)
}

// quietMessageNode handles the local node.sock RPC conversation.quiet_send.
func (s *Service) quietMessageNode(ctx context.Context, machine string, in assistantwire.QuietSendRequest) assistantwire.QuietSendReply {
	caller := keptwatch.NodeQuietCaller("cli:"+cmp.Or(s.canonical(machine), "local"), "external:cli")
	res, qerr := s.postQuietMessage(ctx, in.ConversationID.String(), keptwatch.QuietSendToMessageRequest(in), caller)
	return keptwatch.QuietSendNodeReply(res, qerr)
}

func quietSendNodeInvalidReply(message string) assistantwire.QuietSendReply {
	return keptwatch.QuietSendNodeReply(assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusBadRequest, "invalid_params", message, 0))
}

// daemonAlertNode handles conversation.daemon_alert after the node's localOwner check. All policy is in daemonalert;
// this method only supplies one profile/target snapshot and the existing relay adapter.
func (s *Service) daemonAlertNode(ctx context.Context, machine string, in assistantwire.DaemonAlertRequest) assistantwire.DaemonAlertReply {
	cfg := s.settings(ctx)
	host := daemonalert.NewHost(cfg.Main, cmp.Or(machine, cfg.mainRouteMachine()), cfg.DaemonAlertTargets, quietServiceHost{s: s})
	return daemonalert.Post(ctx, in, &s.relays.daemonAlerts, host)
}

// quietServiceHost adapts Service to the read-only conversation ports shared by keptwatch and daemonalert.
type quietServiceHost struct{ s *Service }

func (h quietServiceHost) MainConfig(ctx context.Context) (string, string) {
	cfg := h.s.settings(ctx)
	return cfg.Main, cfg.mainRouteMachine()
}
func (h quietServiceHost) FindTargetSession(ctx context.Context, targetID, preferred string) (string, proto.Session, bool) {
	return h.s.findQuietTargetSession(ctx, targetID, preferred)
}
func (h quietServiceHost) Session(ctx context.Context, machine, targetID string) (proto.Session, bool) {
	return h.s.session(ctx, machine, targetID)
}
func (h quietServiceHost) IsArchived(ctx context.Context, targetID string) (bool, error) {
	archives, err := h.s.archive().Snapshot(ctx)
	return archives.Has(targetID), err
}
func (h quietServiceHost) IsDeleted(ctx context.Context, machine, targetID string) (bool, error) {
	_, deleted, err := h.s.deletedConversation(ctx, machine, targetID)
	return deleted, err
}
func (h quietServiceHost) IsGuest(ctx context.Context, machine, targetID string) (bool, error) {
	_, guest, err := h.s.guestOf(ctx, machine, targetID)
	return guest, err
}
func (h quietServiceHost) IsAside(ctx context.Context, machine, targetID string) (bool, bool) {
	_, aside, known, _ := h.s.asideParent(ctx, machine, targetID)
	return aside, known
}
func (h quietServiceHost) IsBackgroundOrRoom(targetID string) (bool, bool) {
	return h.s.isBackgroundSession(context.Background(), targetID), h.s.isRoom(targetID)
}
func (h quietServiceHost) IsZeroTurnPlaceholder(ctx context.Context, machine, targetID string) bool {
	return h.s.logicalHistory().IsZeroTurnPlaceholderConversation(ctx, machine, targetID)
}
func (h quietServiceHost) DirectionOutside(ctx context.Context, targetID string) (bool, bool) {
	d, known, loaded := h.s.directions().Snapshot(ctx, targetID)
	return known && d.Outside != nil, loaded
}
func (h quietServiceHost) SupervisorSeat(ctx context.Context, targetID string) (bool, bool, bool, string, json.RawMessage) {
	seat, active := h.s.activeSupervisor(ctx, targetID)
	return active, seat.IsDirection(), seat.IsSpace(), seat.Space, seat.Outside
}
func (h quietServiceHost) RowSpace(ctx context.Context, c proto.Session) (string, bool) {
	return h.s.logicalHistory().ConversationRowSpace(ctx, c)
}
func (h quietServiceHost) ExtensionHides(ctx context.Context, c proto.Session) bool {
	return h.s.extensionHidesConversation(ctx, c)
}
func (h quietServiceHost) IsDuplicate(targetID, idempotencyKey string, now time.Time) (int, time.Time, bool, bool) {
	return h.s.isExternalQuietDuplicate(targetID, idempotencyKey, now)
}
func (h quietServiceHost) KeepLater(targetID, onceID, from, fromTitle, state, text string, now time.Time) (int, time.Time, bool, bool, error) {
	msg := relayMsg{OnceID: onceID, From: from, FromTitle: fromTitle, Tool: externalQuietTool, State: state, Text: text, At: now}
	qCount, expAt, dup, err := h.s.keepRelayLaterWithStatus(targetID, msg, now)
	return qCount, expAt, dup, errors.Is(err, errRelayLaterQueueFull), err
}
func (h quietServiceHost) Publish(ctx context.Context) {
	if h.s.hub != nil {
		h.s.publish(ctx)
	}
}
func (h quietServiceHost) DeliverObserved(ctx context.Context, machine, targetID string, c proto.Session, in assistantwire.DaemonAlertMessage, taint *proto.ContentTaint) (string, error) {
	msg := relayMsg{From: in.Source, FromTitle: in.SourceTitle, Tool: assistantwire.DaemonAlertTool, Key: in.Key, Title: in.Title, State: in.Severity, Text: in.Text, At: h.s.relays.clock().UTC(), ContentTaint: taint}
	return h.s.deliverObservedEvent(ctx, machine, targetID, c, true, msg, observedEventOptions{
		method: assistantwire.MethodConversationDaemonAlert, logFrom: "daemon alert " + in.Source,
		goneCode: assistantwire.CodeConversationNotFound, targeted: true, replace: true, queueMost: daemonalert.QueueMost,
	})
}
func (h quietServiceHost) QueuedFor(targetID string) int { return h.s.queuedFor(targetID) }

// resumeUpdates is the owner's "deliver now", also "Resume updates" after a safety refusal: then one turn may go in.
func (s *Service) resumeUpdates(ctx context.Context, id string) (int, error) {
	n, err := s.deliverKeptRelays(ctx, id)
	if machine := s.conversationMachine(ctx, id, ""); err == nil && s.refusalCloses(ctx, machine, id) {
		s.relays.refusals.Resume(id)
		go s.drainConversations(machine, []string{id})
		s.schedule().WakeSchedule()
		s.a2aSignal()
	}
	return n, err
}

// deliverKeptRelays moves a snapshot as one owner-requested notice, preserving the kept provenance block.
func (s *Service) deliverKeptRelays(ctx context.Context, id string) (int, error) {
	machine, c, ok := s.findQuietTargetSession(ctx, id, s.settings(ctx).mainRouteMachine())
	if !ok || machine == "" || !c.Assistant || c.PaneID != "" || c.IsDeleted() || c.Archived || s.archive().Has(id) {
		return 0, &rpc.Error{Code: "not_found", Message: "conversation not found"}
	}
	if _, guest, err := s.guestOf(ctx, machine, id); err != nil || guest {
		return 0, &rpc.Error{Code: "permission_denied", Message: "conversation is not owned here"}
	}
	var waits schedule.DelayedWaitDoc
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, schedule.DelayedWaitsKey, &waits); err != nil {
			return 0, err
		}
	}
	at := relayReceiver{s: s, to: id, now: time.Now().UTC()}
	items, err := relay.NewReceiver(&s.relays.mu, at).Release(ctx, &quietRelease{relayReceiver: at, loc: s.location(ctx), language: answerLanguage(s.hello(ctx).Locale)})
	if errors.Is(err, relay.ErrReserved) && s.refused(ctx, machine, id) {
		return 0, nil // they go in with that delivery, which waits for Resume updates itself (safetyrefusal)
	}
	if err != nil {
		return 0, err
	}
	if len(items) == 0 {
		go s.drainConversations(machine, []string{id})
		return 0, nil
	}
	senders := keptwatch.WakeSenders(items, relayMsgWakeSender)
	s.markConsumedConclusions(ctx, items)
	s.cancelFanoutWakes(context.WithoutCancel(ctx), id, senders)
	for _, wait := range waits.Waits {
		if wait.Fanout != nil && wait.Fanout.Target == id && slices.Contains(senders, wait.Fanout.Sender) {
			s.sendFanout.stopTimer(wait.ID)
		}
	}
	s.publish(context.WithoutCancel(ctx))
	go s.drainConversations(machine, []string{id})
	return len(items), nil
}

// quietRelease is the kept messages of a conversation as "deliver now" sends them, with the run conclusions among them.
type quietRelease struct {
	relayReceiver
	loc      *time.Location
	language string
	consumed map[string]time.Time
}

func (r *quietRelease) Message(quiet []relayMsg) relayMsg {
	return relayMsg{Tool: keptwatch.Tool, FromTitle: "Persona", Text: buildRelayLaterSend(quiet, r.loc, r.language).Text, At: r.now, QueuedAt: r.now, Owner: true, Depth: len(r.Queue()) + 1}
}
func (r *quietRelease) Record(quiet []relayMsg) {
	st := &r.s.relays.st
	r.consumed = st.ConsumedConclusions
	st.ConsumedConclusions = scheduledrun.ConsumeConclusions(r.consumed, quiet, relayMsgTool, relayMsgOnceID, r.now, r.now.Add(-relayLaterKeep))
}
func (r *quietRelease) Withdraw()                 { r.s.relays.st.ConsumedConclusions = r.consumed }
func (r *quietRelease) Released(quiet []relayMsg) { r.s.noteConsumedLocked(r.to, quiet, r.now) }
