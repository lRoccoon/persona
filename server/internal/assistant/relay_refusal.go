package assistant

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// relayFailure classifies a failed relay send (#11393).
type relayFailure = int

const (
	relayFailedInDoubt = supervisequeue.FailureInDoubt
	relayFailedNotNow  = supervisequeue.FailureNotNow
	relayFailedBusy    = supervisequeue.FailureBusy
	relayFailedSetup   = supervisequeue.FailureSetup
	relayFailedGone    = supervisequeue.FailureGone
	relayFailedLocal   = supervisequeue.FailureLocal
	relayFailedRefused = supervisequeue.FailureRefused
)

var (
	relayBusyCodes         = supervisequeue.RelayBusyCodes
	relayAdapterSetupCodes = supervisequeue.RelayAdapterSetupCodes
	relaySetupCodes        = supervisequeue.RelaySetupCodes
)

func relayFailureOf(err error) relayFailure {
	code, coded := relayErrCode(err)
	return relayFailure(supervisequeue.ClassifyRelayFailure(err, code, coded, logicalSwitchingReason, CodeMachineOffline, CodeNodeClosed))
}

func sendNotTaken(err error) bool {
	code, _ := relayErrCode(err)
	return supervisequeue.SendNotTaken(err, int(relayFailureOf(err)), code, CodeMachineOffline)
}

// relayErrCode is err's code as the node or the hub gave it: an rpc.Error's, or the one of an error the bus gave back
// its kind (busError). coded is false for an error with neither: the manager's own.
func relayErrCode(err error) (code string, coded bool) {
	var ce *codedError
	if errors.As(err, &ce) {
		return ce.code, true
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code, true
	}
	return "", false
}

// roleChangeBusy is the node's specific refusal to replace a still-working process after its task-follow-up role
// changed. Other busy codes (compaction, an adapter, a hand-over) keep their ordinary retry behavior.
func roleChangeBusy(err error) bool {
	code, _ := relayErrCode(err)
	return code == assistantwire.CodeConversationBusy
}

// refusedForGood: the relay send failed with err, and the conversation will never take the message.
func refusedForGood(err error) bool {
	return err != nil && relayFailureOf(err) == relayFailedRefused
}

func relayPermanentRPCError(err error) (string, bool) { return supervisequeue.PermanentRPCError(err) }

// approvalResultFrom starts the From of an approval result's relay message (approval_journal.go), which is otherwise a
// card answer's (askAnswerTool).
const approvalResultFrom = "approval-result-"

// relayRefused is what becomes of message msg once conversation to refused it for good with err, by the message's
// kind: the one place that knows (#11393; a queue_refused work event would be written here). stays: msg waits in to's
// queue for a later try, as an approval result does; otherwise it leaves delivery and is not tried again. then, when
// not nil, is what follows: the caller runs it once the queue no longer holds msg, outside the relay lock, so the
// owner's push comes after the message left. Each refusal is asked about once, so each is told once: moved, a line to
// its sender, or a push.
func (s *Service) relayRefused(machine, to string, msg relayMsg, err error) (stays bool, then func(context.Context)) {
	code, _ := relayErrCode(err)
	ctx := context.Background()
	what := "it leaves the queue; the owner is told"
	defer func() { s.logf("relay %s to %s: refused for good (%s): %s", msg.Tool, short(to), code, what) }()
	push := func(ctx context.Context) { s.reportRelayRefused(ctx, machine, to, msg.Tool, code) }
	switch {
	case msg.standalonePermission():
		s.workEvent(machine, to, "ask_internal_delivery_failed", map[string]any{"id": msg.Card, "to": to, "code": code})
		what = "the card can return to the app when its hold ends"
		return false, nil
	case msg.Tool == superviseTool:
		// One try and the owner's push; the task stays open for review. Whether it should move to the main
		// conversation's supervision route instead waits on #11393's decision 2.
		what = "delivery stopped; the owner is told"
		return false, func(ctx context.Context) {
			outcome := taskResultRetryable
			if !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() {
				outcome = taskResultUnconfirmed
			}
			s.markRelayTaskResultOutcome(ctx, msg, outcome)
			push(ctx)
		}
	case msg.Tool == askAnswerTool && strings.HasPrefix(msg.From, approvalResultFrom):
		// It waits for the conversation the approval came from: it has no fallback (deliverApprovalResults). A
		// runtime conversation that cannot take it at all ends it with the owner's push, as it always did (#10338).
		if supervisionRefusalCode(code) {
			return false, push
		}
		what = "an approval result stays queued"
		return true, nil
	case msg.Tool == askAnswerTool:
		// The owner's answer to a card goes to the main conversation, as when the conversation that asked is gone
		// (askTarget). Moved before it leaves, so it is never lost; one the main conversation refuses stays there.
		here := s.settings(ctx)
		if here.Main == "" || here.Main == to {
			what = "a card answer stays queued"
			return true, nil
		}
		if !s.moveRelay(here.Main, msg) {
			what = "a card answer stays queued: the main conversation's queue could not be saved"
			return true, nil
		}
		what = "a card answer moved to the main conversation"
		return false, func(ctx context.Context) {
			s.publish(ctx)
			if c, ok := s.session(ctx, here.MachineID, here.Main); ok && c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(here.MachineID, []proto.Session{c})
			}
		}
	case msg.Tool == "conversation_send" || msg.Tool == "conversation_new":
		what = "its sender is told"
		s.handoverEnded(msg.Handover, code) // a hand-over of the owner's words it carried (relay_handover.go)
		return false, func(ctx context.Context) { s.tellRelayRefused(ctx, machine, to, msg, code) }
	case msg.Tool == noticeTool && (msg.State == "needs" || msg.State == "failed"):
		what = "the push it stood for goes out"
		return false, func(ctx context.Context) { s.quietNoticeRefused(ctx, msg) }
	case msg.Tool == pushDeliveryFailedTool:
		what = "it leaves the queue; push delivery failure already recorded"
		return false, nil
	case msg.Tool == chatReplyTool:
		// The chat's later batches wait the gap as after one that went in, and the owner is pushed once for this
		// conversation until a chat reply goes into it again (chatReplyRefused).
		if !s.chatReplyRefused(to, msg) {
			what = "it leaves the queue; the owner was told of an earlier chat reply"
			return false, nil
		}
	}
	// Persona's own notices: a quiet task's other notices, a task's end, a spawned conversation's notice, a chat's
	// reply, the line to a sender. Nothing else records the refusal yet, so the owner is pushed once.
	return false, push
}

// moveRelay queues msg, which another conversation refused, for conversation to instead, once: a copy already
// waiting there (from a manager that stopped before the refusing conversation's queue let go of it) is not added
// again. False when the queue cannot be read or saved: nothing was added.
func (s *Service) moveRelay(to string, msg relayMsg) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return false
	}
	msg.clearAttemptState() // no try of it went to to
	id := relayMsgID(to, msg)
	q := b.st.Queue[to]
	if slices.ContainsFunc(q, func(m relayMsg) bool { return relayMsgID(to, m) == id }) {
		return true
	}
	msg.QueuedAt, msg.Depth = time.Now().UTC(), len(q)+1
	b.st.Queue[to] = append(q, msg)
	if s.saveRelayLocked() != nil {
		b.st.Queue[to] = q
		if len(q) == 0 {
			delete(b.st.Queue, to)
		}
		return false
	}
	go s.releaseHeldAsks(to) // as queueRelay: a turn to holds with its own question lets go of it for the answer
	return true
}

// reportRelayRefused pushes the owner that conversation to refused a message of kind tool for good (code): it was not
// delivered and will not be sent again. A supervision message's push says the task is still there to open, and with
// assistant_supervision_runtime that the follow-up needs a compatible launcher on this computer; any other message's
// says that this runtime cannot take Persona's separate instructions, or else that an update was refused.
func (s *Service) reportRelayRefused(ctx context.Context, machine, to, tool, code string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	lang := s.lang(ctx)
	args := i18n.Args{}
	if supervisionRefusalCode(code) {
		args = s.supervisionLauncherArgs(ctx, machine, lang)
	}
	s.push(withCard(ctx, cardRelayRefusal), Notification{DeviceID: machine, SessionID: to,
		Title: i18n.T(lang, "assistant-conversations.relay_delivery_failed"), Body: i18n.T(lang, relayRefusedBody(tool, code), args)})
}

// reportRelaySetupHeld notifies the owner once per (conversation, setup code) that queued messages are held until the
// conversation's launcher or setup is fixed, naming the conversation and missing launcher when known.
func (s *Service) reportRelaySetupHeld(ctx context.Context, machine, to, code string, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	lang, main := s.lang(ctx), s.settings(ctx).Main
	name, launcher := short(to), supervisequeue.ExtractMissingLauncher(err, code)
	if to == main && main != "" {
		name = i18n.T(lang, "assistant-conversations.main_chat")
	}
	if c, ok := s.session(ctx, machine, to); ok {
		if to != main {
			if t := strings.TrimSpace(c.Title); t != "" && t != "Claude Code" && t != path.Base(c.Cwd) {
				name = t
			}
		}
		if launcher == "" {
			launcher = strings.TrimSpace(c.Launcher)
		}
	}
	if launcher == "" {
		if pick, ok := s.models().ModelPickOf(ctx, machine, to); ok {
			launcher = strings.TrimSpace(pick.Launcher)
		}
	}
	s.push(withCard(ctx, cardRelayRefusal), supervisequeue.SetupHeldNotice(lang, machine, to, name, code, launcher))
}

// supervisionUnconfirmedTarget is who hears that a supervision send could not be confirmed. It reuses
// nonOwnerCardTarget: the open task's supervisor when that is a different conversation, the background
// supervisor when the recipient is the main conversation, otherwise the main conversation. Empty means
// none is configured. The owner's phone is never a target; this notice is not one of the six card kinds.
func (s *Service) supervisionUnconfirmedTarget(ctx context.Context, machine, to string) string {
	target, _ := s.nonOwnerCardTarget(ctx, machine, to)
	return target
}

// reportSupervisionUnconfirmed tells a conversation that can act when an unconfirmed supervision relay
// exhausts its confirmation retries and is retired, so newer supervision digests can deliver. The notice
// is kept quietly (keepRelayLater), the same hand-off a failed scheduled run uses. It is not pushed: an
// unconfirmed delivery is not one of the six kinds, and a failed keep does not fall through to a push.
func (s *Service) reportSupervisionUnconfirmed(ctx context.Context, machine, to string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	lang := s.lang(ctx)
	title := i18n.T(lang, "assistant-conversations.relay_delivery_failed")
	body := i18n.T(lang, "assistant-conversations.supervision_delivery_unconfirmed")
	target := s.supervisionUnconfirmedTarget(ctx, machine, to)
	if target == "" {
		s.logf("relay to %s: supervision send unconfirmed; no conversation is configured to take the notice", short(to))
		return
	}
	if _, ok := s.keepRelayLater(target, relayMsg{
		From:      to,
		FromTitle: title,
		Tool:      cardRelayRefusal,
		Text:      title + "\n" + body,
		At:        time.Now().UTC(),
	}); !ok {
		s.logf("relay to %s: supervision send unconfirmed; the notice for %s could not be kept", short(to), short(target))
		return
	}
	s.publish(ctx)
}

func relayRefusedBody(tool, code string) string {
	return supervisequeue.RefusedBodyKey(tool, superviseTool, code, supervisionRefusalCode(code))
}

// relayRefusedTool marks the line that tells a conversation its message was refused for good (relayMsg.Tool);
// relayMsg.From is then the conversation that refused it. It is Persona's own notice: refused in turn, it leaves.
const relayRefusedTool = "relay_refused"

// tellRelayRefused gives msg's sender one line saying its message to conversation to was not delivered and will not
// be tried again (code: why). A hand-over that carries the owner's words is to have its own status line here.
func (s *Service) tellRelayRefused(ctx context.Context, machine, to string, msg relayMsg, code string) {
	if msg.From == "" || msg.From == to {
		return
	}
	name := short(to)
	if c, ok := s.session(ctx, machine, to); ok {
		name = conversationName(c, s.settings(ctx).Main)
	}
	text := prompts.RenderRelayRefused(prompts.RelayRefused{Language: answerLanguage(s.hello(ctx).Locale), Tool: msg.Tool,
		ID: to, Title: name, Code: code, Excerpt: clip(oneLine(msg.Text), 120)})
	s.relayOrQueue(ctx, msg.From, relayMsg{From: to, FromTitle: "对话「" + name + "」", Tool: relayRefusedTool, Text: text, // i18n-ignore: the queue's label, as the task notices'
		At: time.Now().UTC()})
}

// quietNoticeRefused: the conversation refused quiet task msg.From's notice for good, so the push the notice stood
// for goes out after all (quiet.go): the card it stands for while that card still waits (needs), or the failed start
// (failed). A needs notice queued before it named its card stands for the task's newest waiting card.
func (s *Service) quietNoticeRefused(ctx context.Context, msg relayMsg) {
	t, ok := s.todoNow(msg.From)
	if !ok {
		return
	}
	switch msg.State {
	case "needs":
		ix, ok := s.pendingUnroutedIx(msg.Card)
		if msg.Card == "" {
			ix, ok = s.newestUnroutedTaskCard(t)
		}
		if !ok {
			return
		}
		if ix.Kind == proto.IxPermission && s.handNonOwnerCard(ix) {
			return
		}
		if !s.muted(ix.MachineID, ix.SessionID) {
			if esc, wasEsc := s.escalatedCardOf(ctx, ix); wasEsc {
				if esc.inApp {
					return
				}
				if esc.explicit {
					s.notifyInteractionWithEscalation(s.withTask(ix), s.machineName(ix.MachineID), s.linkCovers(ix), true, esc.level, esc.key, esc.whyOwner)
					return
				}
			}
			s.notifyInteraction(s.withTask(ix), s.machineName(ix.MachineID), s.linkCovers(ix))
		}
	case "failed":
		machine, reason := "", ""
		for _, a := range t.Agents {
			if a.StartError != "" {
				machine, reason = a.MachineID, a.StartError
			}
		}
		s.notifyTaskFailed(ctx, t, machine, reason)
	}
}

// pendingUnroutedIx returns a still-pending card that is neither claimed nor held by a supervisor route.
func (s *Service) pendingUnroutedIx(id string) (proto.Interaction, bool) {
	if id == "" {
		return proto.Interaction{}, false
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	if p == nil || p.claimed || p.route != nil || p.ix.Delegating {
		return proto.Interaction{}, false
	}
	return p.ix, true
}

// newestUnroutedTaskCard is the newest pending card of task t's agents not held by a supervisor route.
func (s *Service) newestUnroutedTaskCard(t Todo) (proto.Interaction, bool) {
	want := map[string]map[string]bool{}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil {
			continue
		}
		if want[a.MachineID] == nil {
			want[a.MachineID] = map[string]bool{}
		}
		want[a.MachineID][a.SessionID] = true
	}
	var newest proto.Interaction
	found := false
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p == nil || p.claimed || p.route != nil || p.ix.Delegating {
			continue
		}
		if !want[p.ix.MachineID][p.ix.SessionID] {
			continue
		}
		if !found || p.ix.CreatedAt.After(newest.CreatedAt) {
			newest, found = p.ix, true
		}
	}
	return newest, found
}

// refusedDirect: a direct try of msg into conversation to failed with err. A refusal for good is handled by msg's kind
// (relayRefused) at once; true when msg left delivery with it, and the caller queues nothing. Any other failure, and a
// kind that stays, is false: the caller queues msg as before.
func (s *Service) refusedDirect(ctx context.Context, machine, to string, msg relayMsg, err error) bool {
	if !refusedForGood(err) {
		return false
	}
	stays, then := s.relayRefused(machine, to, msg, err)
	if then != nil {
		then(ctx)
	}
	return !stays
}
