//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Design section 8 point 4: a child's report held behind its parent's owner turn reaches the parent in that turn, at its
// next Persona tool call, without the turn ending first; it is shown once, and not sent again after the turn.
func TestChildReportReachesTheParentAtItsNextToolCallInTheTurn(t *testing.T) {
	s, h, st, cfg, child, parent := a2aAssistantWakeFixture(t)
	ctx := t.Context()

	raw, _ := json.Marshal(map[string]any{"machine_id": child.Ref.Machine, "session_id": child.Ref.Session,
		"message_id": "inturn-req-1", "text": "Check the flight times."})
	res := s.a2aTool(ctx, parent, "a2a_send", raw)
	if res.IsError {
		t.Fatalf("a2a_send: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil || view.ID == "" {
		t.Fatalf("a2a_send view: %v (%s)", err, resultText(res))
	}
	task, err := decodeA2A(st.A2AGet(ctx, view.ID)) // the child got the request and asks its parent a question
	if err != nil || task == nil {
		t.Fatalf("load task: %v %v", task, err)
	}
	task.Events[0].Delivery = a2aDelivered
	task.Wake = true
	task.append(a2aReturn(task, a2aEvent{ID: "child-q-1", Kind: "status", State: a2aInput, Text: "Which airport, the city or the coast?"}))
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	seq := task.Events[len(task.Events)-1].Seq

	s.userSpoke(parent.Session) // the owner is in a turn with the parent: no message can deliver the report now
	sent := len(h.sentCalls())
	task = processMemA2A(t, s, st, cfg, view.ID)
	if got := task.Events[a2aEventIndex(task, seq)].Delivery; got != a2aQueued || len(h.sentCalls()) != sent {
		t.Fatalf("the report went out during the owner's turn: delivery %q, calls %d", got, len(h.sentCalls())-sent)
	}
	if !s.a2aOwnerTurnActive(parent.Session, time.Now()) {
		t.Fatal("the owner's turn ended: the test must show the report inside it")
	}

	out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("listed", false)) // its next tool call carries it
	if len(out.Content) != 2 || out.Content[0].Text != "listed" || !strings.Contains(out.Content[1].Text, "Which airport") {
		t.Fatalf("the tool call did not carry the child's report: %+v", out.Content)
	}
	task, _ = decodeA2A(st.A2AGet(ctx, view.ID))
	if got := task.Events[a2aEventIndex(task, seq)].Delivery; got != a2aDelivered {
		t.Fatalf("report delivery %q after the tool call showed it, want delivered", got)
	}
	if again := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("again", false)); len(again.Content) != 1 {
		t.Fatalf("the report was shown twice: %+v", again.Content) // once, and not sent again after the turn
	}
	h.mu.Lock()
	h.sessions[parent.Machine][0].Status = proto.StatusDone
	h.mu.Unlock()
	s.ownerRoundsSeen([]proto.Session{{SessionID: parent.Session, Assistant: true, Status: proto.StatusDone, Agent: "claude"}})
	processMemA2A(t, s, st, cfg, view.ID)
	for _, c := range h.sentCalls()[sent:] {
		if strings.Contains(string(c.Params), "Which airport") {
			t.Fatalf("the report was delivered again after the turn: %s", c.Params)
		}
	}
}

// A report the delivery already sent is not shown again by a tool call.
func TestDeliveredReportIsNotAttachedAgain(t *testing.T) {
	s, _, st, _, child, parent := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	raw, _ := json.Marshal(map[string]any{"machine_id": child.Ref.Machine, "session_id": child.Ref.Session,
		"message_id": "inturn-req-2", "text": "Book the hotel."})
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(s.a2aTool(ctx, parent, "a2a_send", raw))), &view); err != nil {
		t.Fatal(err)
	}
	task, _ := decodeA2A(st.A2AGet(ctx, view.ID))
	task.Events[0].Delivery = a2aDelivered
	task.Wake = true
	task.append(a2aReturn(task, a2aEvent{ID: "child-p-1", Kind: "status", State: a2aInput, Text: "Two rooms or one?"}))
	i := len(task.Events) - 1
	s.a2aHoldInTurn(ctx, task, i, parent, child.Ref, proto.Session{Assistant: true})
	task.Events[i].Delivery = a2aDelivered // the ordinary delivery won the race
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	if out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
		t.Fatalf("a delivered report was attached again: %+v", out.Content)
	}
}

// X7/G22: a queued parent-chain conversation_send reaches the receiver's running turn via its next tool call, is
// claimed once from the durable relay queue, and is not redelivered by the end-of-turn drain.
func TestConversationRelayReachesRunningTurnInTurn(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	ctx := t.Context()
	f.mu.Lock()
	f.known["conv2"] = true
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking, Agent: "claude"},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Agent: "claude"})
	args, _ := json.Marshal(map[string]any{"id": "conv1", "text": "Parent alert: the baseline moved, wrap up the research."})
	receipt, err := s.toolConversationSend(ctx, "conv2", args)
	if err != nil {
		t.Fatalf("toolConversationSend: %v", err)
	}
	if !strings.Contains(receipt, "is running") {
		t.Fatalf("running-turn receipt: %s", receipt)
	}
	if n := s.queuedFor("conv1"); n != 1 {
		t.Fatalf("queuedFor(conv1)=%d want 1", n)
	}
	out := s.a2aAttachInTurn(ctx, "conv1", proto.TextResult("tool-ok", false))
	if len(out.Content) != 2 || out.Content[0].Text != "tool-ok" {
		t.Fatalf("tool block plus one relay block: %+v", out.Content)
	}
	block := out.Content[1].Text
	if !strings.Contains(block, "Parent alert") || !strings.Contains(block, "baseline moved") {
		t.Fatalf("in-turn block must carry the relay text: %s", block)
	}
	if n := s.queuedFor("conv1"); n != 0 {
		t.Fatalf("relay not claimed in-turn: queued=%d", n)
	}
	if again := s.a2aAttachInTurn(ctx, "conv1", proto.TextResult("again", false)); len(again.Content) != 1 {
		t.Fatalf("conversation relay shown twice: %+v", again.Content)
	}
	done := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusDone}
	f.setSessions("server", done)
	s.ownerRoundsSeen([]proto.Session{done})
	s.drainRelays("server", []proto.Session{done})
	if got := f.sentTo("conv1"); got != 0 {
		t.Fatalf("claimed relay redelivered by drain: %d sends", got)
	}
}

// The wake-merge path (includeConv=false) leaves conversation relays for the tool-result path.
func TestInTurnBlockWakePathLeavesConversationRelays(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := t.Context()
	msg := relayMsg{From: "conv2", FromTitle: "Parent", Tool: "conversation_send", Text: "keep me for a tool call", At: time.Now().UTC()}
	if n := s.queueRelay("conv1", msg); n != 1 {
		t.Fatalf("queueRelay=%d", n)
	}
	s.holdConversationInTurn(ctx, "conv1", msg)
	if merged := s.inTurnBlock(ctx, "conv1", false); merged != "" {
		t.Fatalf("wake path must not take conversation relays: %q", merged)
	}
	if merged := s.inTurnBlock(ctx, "conv1", true); !strings.Contains(merged, "keep me for a tool call") {
		t.Fatalf("tool-result path must claim and carry the relay: %q", merged)
	}
	if n := s.queuedFor("conv1"); n != 0 {
		t.Fatalf("claimed relay should leave the queue, got %d", n)
	}
}

// C: receipt events stay in seq order; a later queued event waits while an earlier one is queued/sending.
func TestA2ADeliverySequenceGate(t *testing.T) {
	task := &a2aTask{}
	task.append(a2aEvent{ID: "e0", Kind: "message", State: a2aSubmitted, Delivery: a2aDelivered})
	task.append(a2aEvent{ID: "auth", Kind: "status", State: a2aAuth, Delivery: a2aSending})
	task.append(a2aEvent{ID: "resumed", Kind: "status", State: a2aWorking, Delivery: a2aQueued})
	if !a2aEarlierDeliveryPending(task, 2) || a2aEarlierDeliveryPending(task, 1) {
		t.Fatal("earlier-pending gate wrong for in-flight vs delivered events")
	}
	s, _ := newQuietService(t)
	changed, err := s.a2aDeliver(t.Context(), nil, task, 2, a2aRef{Machine: "mac", Session: "parent"}, a2aRef{Machine: "box", Session: "child"})
	if err != nil || changed {
		t.Fatalf("gate must defer the later event: changed=%v err=%v", changed, err)
	}
	if task.Events[2].Delivery != a2aQueued {
		t.Fatalf("deferred event must stay queued, got %q", task.Events[2].Delivery)
	}
	task.Events[1].Delivery = a2aDelivered
	if a2aEarlierDeliveryPending(task, 2) {
		t.Fatal("a delivered earlier event must open the gate")
	}
}
