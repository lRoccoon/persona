package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

// The owner comes first (#4925, docs/assistant/assistant.md "Messages from the system wait for the owner"): what the
// system puts into an assistant conversation (supervision messages, task notices, late ask_user answers, messages from
// other conversations) waits while the owner is talking there, and what waits goes in by rank, not in the order it
// came. A scheduled run into such a conversation waits as well (runHold, schedule.go runDue). The rules hold for the
// main conversation and leader conversations alike; they are the manager's, and the queue (assistant.relay) keeps
// its shape.
//
// The owner-turn gate (#6394) gives the owner's input priority for the round it starts. The gate ends when a session
// list shows the conversation stopped after showing it working, and on safety limits when the list says nothing.

var (
	// ownerPresentFor is how long after the owner's last message in a conversation nothing from the system is
	// delivered to it.
	ownerPresentFor = 2 * time.Minute
	// relayRankMaxWait bounds priority overtaking among eligible messages. New automatic input must not
	// consume every idle boundary ahead of an older ordinary relay.
	relayRankMaxWait = 5 * time.Minute
	// relayDecisionMax is the longest a message that waits on a decision is held for a present owner, counted from
	// when it queued: the time a card stays on one rung (askHoldFor).
	relayDecisionMax = 5 * time.Minute
	// relaySupervisionMax is the longest a non-decision supervision digest (such as completed task reports or reviews)
	// is held for a continuously active owner, counted from when it queued: once reached, it delivers as one merged
	// summary in the next gap between owner turns instead of starving indefinitely while the owner keeps chatting.
	relaySupervisionMax = 10 * time.Minute
	// ownerTurnStartWait is the safety limit for an owner-turn gate whose round no session list ever shows working
	// (a send the node refused, a conversation the list dropped): it releases anyway so the queue cannot stick.
	ownerTurnStartWait = time.Minute
	// ownerTurnMax is the hard cap for a gate whose round a list keeps showing working without an end (a reconnect
	// back to the same turn, a stuck node). The owner speaking again refreshes it.
	ownerTurnMax = 30 * time.Minute
)

const (
	relayRankAnswer   = supervisequeue.RankAnswer
	relayRankDecision = supervisequeue.RankDecision
	relayRankReport   = supervisequeue.RankReport
	relayRankHandover = supervisequeue.RankHandover
	relayRankOther    = supervisequeue.RankOther
)

func (msg relayMsg) decisionWaiting() bool {
	return supervisequeue.DecisionWaiting(msg.Tool, msg.State, askAnswerTool, superviseTool, noticeTool, msg.Urgent, msg.standalonePermission())
}

func (msg relayMsg) rank() int { return msg.rankIn(false) }

func (msg relayMsg) rankIn(lead bool) int {
	return supervisequeue.RelayRankIn(msg.Tool, askAnswerTool, noticeTool, msg.Handover, msg.decisionWaiting(), lead)
}

// waitsOnDecision: somebody waits on what the conversation decides about the signal, so a present owner holds the
// supervision message no longer than relayDecisionMax. Narrower than immediate (custodyClass, #22427), which is how
// soon it goes out: work handed back with its result (it looks finished, its Agent reported it done, a retry started
// it, a reply batch settled) goes at once, yet nobody waits on an answer; work that stopped without one does wait.
func (g superviseSignal) waitsOnDecision() bool {
	switch g.Kind {
	case sigReview, sigStarted, sigAgentSendReplies:
		return false
	case sigReport:
		return g.Report == upReportQuestion || g.Report == upReportBlocked
	}
	return g.immediate()
}

// anyDecision: one of the signals of a supervision message waits on a decision (relayMsg.Urgent).
func anyDecision(list []superviseSignal) bool {
	return slices.ContainsFunc(list, func(g superviseSignal) bool { return g.waitsOnDecision() })
}

func (msg relayMsg) failedStartWake() bool {
	if msg.Tool != superviseTool || !msg.Urgent {
		return false
	}
	signals, ok := decodeDigestSignals(msg.Signals)
	return ok && slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.Kind == sigFailed })
}

// relayKind is what a queued message counts as in the availability metrics (availability/availability.go): its message
// source, else a notice.
func relayKind(msg relayMsg) string {
	if src := msg.source(); src != nil {
		return src.Kind
	}
	return roundNotice
}

// queuedAs is msg taking queued message old's place: it has waited since old was queued.
func (msg relayMsg) queuedAs(old relayMsg) relayMsg {
	msg.QueuedAt, msg.Depth = old.QueuedAt, old.Depth
	return msg
}

// replacing is msg taking queued message old's place at now. It has waited since old was queued (queuedAs), so a
// message replaced again and again still comes to the end of its hold and its queue wait is the whole wait. One that
// only now waits on a decision counts its relayDecisionMax from now: it starts with the decision, not with the
// ordinary message it merged into.
func (msg relayMsg) replacing(old relayMsg, now time.Time) relayMsg {
	msg = msg.queuedAs(old)
	msg.DecisionAt = time.Time{}
	if msg.decisionWaiting() {
		if old.decisionWaiting() {
			msg.DecisionAt = old.DecisionAt
		} else {
			msg.DecisionAt = now.UTC()
		}
	}
	return msg
}

func (msg relayMsg) decisionSince() time.Time {
	return supervisequeue.DecisionSince(msg.DecisionAt, msg.QueuedAt, msg.At)
}

func (msg relayMsg) queuedSince() time.Time {
	return supervisequeue.QueuedSince(msg.QueuedAt, msg.At)
}

func (b *relayBook) holdLocked(to string, msg relayMsg, now time.Time) time.Duration {
	turn, turnActive := b.ownerTurns[to]
	spoke, hasSpoke := b.st.Spoke[to]
	wait, expired := supervisequeue.RelayHold(
		msg.Due, now, msg.Owner, turnActive, turn.working, turn.agyStatusUnknown,
		msg.failedStartWake(), msg.Tool == extensionEventTool, hasSpoke,
		turn.at, spoke, ownerTurnStartWait, ownerTurnMax, ownerPresentFor,
		msg.decisionWaiting(), msg.decisionSince(), relayDecisionMax,
		msg.Tool == superviseTool, msg.queuedSince(), relaySupervisionMax,
	)
	if expired {
		delete(b.ownerTurns, to)
	}
	return wait
}

func (b *relayBook) recordMsgFailedLocked(to string, msg relayMsg, at time.Time) {
	supervisequeue.SetNested(&b.msgFailedAt, to, relayMsgID(to, msg), at)
}

func (b *relayBook) recordMsgBackoffLocked(to string, msg relayMsg, d time.Duration) {
	supervisequeue.SetNested(&b.msgBackoff, to, relayMsgID(to, msg), d)
}

func (b *relayBook) clearMsgFailedLocked(to, msgID string) {
	supervisequeue.DeleteNested(b.msgFailedAt, to, msgID)
	supervisequeue.DeleteNested(b.msgBackoff, to, msgID)
}

// msgBackoffLocked returns how long msg in conversation to still waits under relayRetryGap before it may be retried
// (0: eligible now). For the last-failed message (b.stuck), b.failedAt takes precedence when set so clearing or
// adjusting failedAt stays authoritative; other previously failed messages honor their own msgFailedAt timestamp so
// multi-message queues cannot ping-pong past relayRetryGap (#17592). b.mu is held.
func (b *relayBook) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (b *relayBook) stopHoldLocked(id string) {
	if t := b.holds[id]; t != nil {
		t.Stop()
		delete(b.holds, id)
	}
}

func (b *relayBook) clearRetryLocked(id string) {
	b.stopHoldLocked(id)
	delete(b.stuck, id)
	delete(b.failedAt, id)
	delete(b.msgFailedAt, id)
	delete(b.msgBackoff, id)
}

func (b *relayBook) msgBackoffLocked(to string, msg relayMsg, now time.Time) time.Duration {
	if relayRetryGap <= 0 {
		return 0
	}
	if setupWait := b.setup.Remaining(to, now); setupWait > 0 {
		return setupWait
	}
	want := relayRetryGap
	if d := b.msgBackoff[to][relayMsgID(to, msg)]; d > want {
		want = d
	}
	if last, stuck := b.stuck[to]; stuck && msg == last {
		if at, ok := b.failedAt[to]; ok && !at.IsZero() {
			if gap := want - now.Sub(at); gap > 0 {
				return gap
			}
			return 0
		}
	}
	if at, ok := b.msgFailedAt[to][relayMsgID(to, msg)]; ok && !at.IsZero() {
		if gap := want - now.Sub(at); gap > 0 {
			return gap
		}
	}
	return 0
}

// pickLocked is the index of the message of conversation to's queue that goes in next: the best rank among those not
// held for the owner, the one that queued first within it (lead: to is a direction's lead, rankIn). The message that
// could not go in last time (b.stuck: its agent's computer unreachable, a delivery that failed) is passed over while
// another may go, so it holds up nothing but itself. Messages still inside their relayRetryGap backoff are held so
// multi-message queues do not alternate past the gap (#17592); a withdrawn one is not, since it is never sent again.
// None may go (-1): wait is how long until the first may.
// Eligible messages waiting relayRankMaxWait go oldest first, including a previously stuck message whose backoff
// expired; new higher-ranked input cannot starve them. b.mu is held.
func (b *relayBook) pickLocked(to string, lead bool, now time.Time) (i int, wait time.Duration) {
	i = -1
	stuck := -1
	q := b.st.Queue[to]
	for j, m := range q {
		lookAfter, backoff := m.LookAfter.Sub(now), b.msgBackoffLocked(to, m, now)
		if m.Withdrawn {
			// No retry is sent: only check whether the original in-flight text landed. Neither its retry time nor its
			// failure backoff holds it.
			lookAfter, backoff = 0, 0
		}
		if h := max(b.holdLocked(to, m, now), lookAfter, backoff); h > 0 {
			if wait == 0 || h < wait {
				wait = h
			}
			continue
		}
		if last, ok := b.stuck[to]; ok && stuck < 0 && m == last &&
			(m.queuedSince().IsZero() || now.Sub(m.queuedSince()) < relayRankMaxWait) {
			stuck = j
			continue
		}
		if i < 0 {
			i = j
			continue
		}
		// An answer submitted by the owner is owner input, not automatic traffic to age ahead of it.
		if m.Owner != q[i].Owner {
			if m.Owner {
				i = j
			}
			continue
		}
		since, pickedSince := m.queuedSince(), q[i].queuedSince()
		aged := !since.IsZero() && now.Sub(since) >= relayRankMaxWait
		pickedAged := !pickedSince.IsZero() && now.Sub(pickedSince) >= relayRankMaxWait
		if aged && (!pickedAged || since.Before(pickedSince)) ||
			!aged && !pickedAged && m.rankIn(lead) < q[i].rankIn(lead) {
			i = j
		}
	}
	if i < 0 {
		i = stuck // nothing else may go: it is tried again
	}
	if i >= 0 {
		wait = 0
	}
	return i, wait
}

// frontLocked moves message i of conversation to's queue to its head, where the message going in is (what replaces
// or drops queued messages leaves the head of a draining queue alone); the others keep their order. b.mu is held.
func (b *relayBook) frontLocked(to string, i int) {
	q := b.st.Queue[to]
	if i <= 0 || i >= len(q) {
		return
	}
	msg := q[i]
	copy(q[1:i+1], q[:i])
	q[0] = msg
}

// ownerSpokeLocked notes that the owner sent conversation id a message at now; b.mu is held. It also arms the
// owner-turn gate (#6394): from now until the round is seen over, nothing of the queue goes into that conversation.
// A gate already armed keeps its working mark, since the owner may have spoken into a round already running (the
// interject case), and the new message refreshes the safety limits.
func (b *relayBook) ownerSpokeLocked(id string, now time.Time) {
	if b.st.Spoke == nil {
		b.st.Spoke = map[string]time.Time{}
	}
	b.st.Spoke[id] = now.UTC()
	if b.ownerTurns == nil {
		b.ownerTurns = map[string]ownerTurn{}
	}
	turn := b.ownerTurns[id]
	turn.at = now.UTC()
	turn.workingSinceInput = false
	turn.agyStatusUnknown = false
	b.ownerTurns[id] = turn
}

// ownerRoundsSeen walks a node's session list and releases owner-turn gates whose rounds are over (#6394). A
// conversation shown working is on its round; one shown stopped after that releases at once. A gate no list ever
// shows working releases after ownerTurnStartWait (the send never ran), and any gate older than ownerTurnMax
// releases as a hard cap, including one whose conversation the list no longer contains.
func (s *Service) ownerRoundsSeen(list []proto.Session) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ownerRoundsSeenLocked(list, time.Now())
}

// ownerRoundsSeenLocked is ownerRoundsSeen with b.mu held and the clock given (the unit tests construct a bare
// relayBook).
func (b *relayBook) ownerRoundsSeenLocked(list []proto.Session, now time.Time) {
	if len(b.ownerTurns) == 0 {
		return
	}
	for id, turn := range b.ownerTurns {
		if now.Sub(turn.at) > ownerTurnMax {
			delete(b.ownerTurns, id)
		}
	}
	for i := range list { // by index: a range value copies every (large) session it passes
		c := &list[i]
		id, status := c.SessionID, c.Status
		turn, ok := b.ownerTurns[id]
		if !ok {
			continue
		}
		switch {
		case status == proto.StatusWorking:
			turn.working = true
			turn.workingSinceInput = true
		case status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusInterrupted || status == proto.StatusOffline:
			if turn.working || now.Sub(turn.at) > ownerTurnStartWait {
				delete(b.ownerTurns, id)
				continue
			}
		}
		turn.agyStatusUnknown = turn.workingSinceInput && status == proto.StatusUnknown && !c.Starting &&
			c.SourceKind == proto.SourceRuntime && c.SourceInstanceID == proto.HostAgy && c.Agent == "agy"
		b.ownerTurns[id] = turn
	}
}

// ownersPresent is when the owner last spoke in each conversation they are present in at now.
func (s *Service) ownersPresent(now time.Time) map[string]time.Time {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return nil
	}
	present := map[string]time.Time{}
	for id, spoke := range b.st.Spoke {
		if now.Sub(spoke) < ownerPresentFor {
			present[id] = spoke
		}
	}
	return present
}

func runHold(present map[string]time.Time, t schedule.Task, due, now time.Time) time.Duration {
	id := t.RunSessionID
	if t.ContinuesSource() {
		id = t.SessionID
	}
	if id == "" {
		return 0
	}
	spoke, ok := present[id]
	return supervisequeue.RunHold(spoke, ok, due, now, ownerPresentFor, relayDecisionMax)
}

// relayWaits: msg can't go into conversation to right now even though it is not running: others wait in its queue
// already, the owner is talking in it, or it is a background supervisor being replaced (replacing). The caller queues
// it and drains (drainRelays), which delivers what may go and comes back when the hold ends.
func (s *Service) relayWaits(to string, msg relayMsg) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return false
	}
	return b.replacing[to] || len(b.st.Queue[to]) > 0 || b.holdLocked(to, msg, time.Now()) > 0
}

// unresolvedSupervision reports whether msg is a supervision relay whose transcript outcome is not yet reconciled:
// a tried attempt, a legacy durable-doubt-only entry, or a legacy withdrawn entry.
func (msg relayMsg) unresolvedSupervision() bool {
	return msg.Tool == superviseTool && (!msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.Withdrawn)
}

// relayHasUnresolvedSupervision reports whether conversation to has a queued supervision relay whose transcript
// outcome is not yet reconciled (tried, durable-doubt-only, withdrawn, or in-memory doubted). It fails closed when
// the relay state cannot be read so an interjection cannot reorder ahead of an unresolved delivery (#12567).
func (s *Service) relayHasUnresolvedSupervision(to string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return true
	}
	for _, m := range b.st.Queue[to] {
		if m.unresolvedSupervision() || m.Tool == superviseTool && !b.doubted[relayMsgID(to, m)].IsZero() {
			return true
		}
	}
	return false
}

// relayReplacing: conversation to is a background supervisor reserved for its replacement (supervise_round.go
// backgroundOutgrown): nothing goes in straight, not even a decision reply that may interject into a running turn.
func (s *Service) relayReplacing(to string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.replacing[to]
}

// drainAfter drains conversation id's queue once more in wait, when the hold on what waits there ends. One timer per
// conversation: a later call replaces it.
func (s *Service) drainAfter(machine, id string, wait time.Duration) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	s.drainAfterLocked(machine, id, wait)
}

func (s *Service) drainAfterLocked(machine, id string, wait time.Duration) {
	if s.stopping.Load() {
		return
	}
	b := &s.relays
	if t := b.holds[id]; t != nil {
		t.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(wait, func() {
		b.mu.Lock()
		if b.holds[id] == t {
			delete(b.holds, id)
		}
		b.mu.Unlock()
		if s.stopping.Load() {
			return
		}
		s.drainConversations(machine, []string{id})
	})
	b.holds[id] = t
}

// drainConversations drains the queues of machine's conversations ids as its list has them now. A list that can't
// be read (false) leaves them to the next look (drainHeldRelays) or the next change of the list.
func (s *Service) drainConversations(machine string, ids []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, err := s.sessions(ctx, machine)
	if err != nil {
		s.logf("relay: held messages of %d conversation(s) wait on: %v", len(ids), err)
		return false
	}
	s.ownerRoundsSeen(list)
	if !s.retractConfirmedStartUnknowns(ctx, list) {
		return false
	}
	list = slices.DeleteFunc(slices.Clone(list), func(c proto.Session) bool { return !slices.Contains(ids, c.SessionID) })
	s.drainRelays(machine, list)
	return true
}

// drainHeldRelays recovers queues whose timers were lost on restart, missed a session-list edge, or could not read
// the session list. It covers all queued relays (including ordinary conversation_send messages, owner presence, rate
// limits, and tries in doubt) across each conversation's routed machine. The owner's last message is forgotten once
// ownerPresentFor has passed and what it held was handed on.
func (s *Service) drainHeldRelays(ctx context.Context, now time.Time) {
	s.escalateStaleSupervisorRelays(ctx, now)
	s.recheckSetupBlockedSupervision(ctx)
	leads := s.queueLeads(ctx)
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return
	}
	var due []string
	pruned := false
	for id, q := range b.st.Queue {
		if b.draining[id] {
			continue // the in-flight attempt owns the head and its outcome
		}
		kept := slices.DeleteFunc(q, func(m relayMsg) bool {
			if !m.standalonePermission() {
				return false
			}
			_, pending := s.pendingStandalonePermission(id, m, now)
			return !pending
		})
		if len(kept) != len(q) {
			pruned = true
			if len(kept) == 0 {
				delete(b.st.Queue, id)
				continue
			}
			b.st.Queue[id] = kept
		}
		if b.replacing[id] {
			continue
		}
		// A live timer may still reflect a working owner's safety deadline after its turn ended and the
		// completion event was missed. Refresh the session list even with a timer; drainRelays rechecks
		// owner presence, not-before times, reconciliation and failure backoff before sending.
		if i, _ := b.pickLocked(id, leads[id], now); i >= 0 || b.ownerTurns[id].working {
			due = append(due, id)
		}
	}
	for id, spoke := range b.st.Spoke {
		if len(b.st.Queue[id]) == 0 && now.Sub(spoke) >= ownerPresentFor {
			delete(b.st.Spoke, id)
		}
	}
	if pruned {
		s.saveRelayBestEffortLocked()
	}
	b.mu.Unlock()
	if pruned {
		s.publish(ctx)
	}
	if len(due) == 0 {
		return
	}
	here := s.settings(ctx)
	byMachine := map[string][]string{}
	for _, id := range due {
		machine := s.conversationMachine(ctx, id, "")
		if machine == "" {
			machine = here.MachineID
		}
		if machine == "" {
			continue
		}
		byMachine[machine] = append(byMachine[machine], id)
	}
	var drained []string
	for machine, ids := range byMachine {
		if s.drainConversations(machine, ids) {
			drained = append(drained, ids...)
		}
	}
	if len(drained) == 0 {
		return
	}
	b.mu.Lock()
	for _, id := range drained {
		if _, turning := b.ownerTurns[id]; turning {
			continue
		}
		if spoke, ok := b.st.Spoke[id]; ok && now.Sub(spoke) >= ownerPresentFor {
			delete(b.st.Spoke, id) // handed on: a delivery that fails waits for the list to change, as ever
		}
	}
	b.mu.Unlock()
}
