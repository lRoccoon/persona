package integration_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// waitingCodex lists a Codex the owner opened with no first message on server (its waiting row, keyed by an id its
// node makes) and makes its node answer that message as Codex begins a thread under an id of its own: thread ("": the
// row's id alone, no thread named yet), which the computer does not list until the test does.
func (w *visitorWorld) waitingCodex(row, thread string) {
	w.hub.list("server", proto.Session{SessionID: row, MachineID: "server", Cwd: "/home/u/work/codex", Agent: "codex", Launcher: "codex",
		Status: proto.StatusIdle, UpdatedAt: w.at, StartedByPersona: true, AwaitingFirstMessage: true})
	w.hub.node("session.send", func(p map[string]any) (any, error) {
		if p["session_id"] != row || thread == "" {
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true, "session": proto.Session{SessionID: thread, MachineID: "server", Cwd: "/home/u/work/codex",
			Agent: "codex", Launcher: "codex", Status: proto.StatusWorking, UpdatedAt: w.at}}, nil
	})
}

// The manager's own message to a Codex the owner opened with no first message (agent_send from the owner's main
// conversation) begins that Codex's thread under an id its node picks, so it is the owner's start: under way from before
// it is sent until its answer names the thread, which names that start from then on. A private-DM visitor's start its
// node answers under that thread, before the computer lists it, is refused with nothing kept as theirs, nothing stopped
// and nothing of it named to them, whether the visitor's start was sent before the owner's message or after; the
// owner's thread keeps mail_list, also after a restart. A first message whose thread was not named yet keeps the
// owner's start under way: a visitor's start answered there under an id nothing knows is stopped and refused.
func TestVisitorStartsAnsweredUnderAWaitingCodexsThreadTheManagerBegan(t *testing.T) {
	for _, c := range []struct {
		name                string
		thread              string // the thread the owner's message began, as its answer names it ("": none named)
		visitorFirst, stops bool   // the visitor's start sent before the owner's message (answered after it); stopped
	}{
		{"the visitor's start after the owner's message", "codex-thread-1", false, false},
		{"the visitor's start under way while the owner's message goes", "codex-thread-2", true, false},
		{"the owner's message answered with no thread named", "", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newVisitorWorld(t)
			const row = "c0de0000-1111-4222-8333-444455556666"
			id := c.thread
			if id == "" {
				id = "codex-thread-unnamed" // the thread Codex began, which the owner's answer did not name
			}
			w.waitingCodex(row, c.thread)
			owner, full := w.on("owner", "owner-main", true), w.on("full session", w.full, true)
			ownersMessage := func() {
				if out, refused := owner.Call("agent_send", `{"machine":"server","session_id":"`+row+`","text":"look into the build"}`); refused {
					t.Fatalf("the owner's first message to their waiting Codex: %s", out)
				}
			}
			w.hub.vmu.Lock()
			sentBefore := w.hub.sent
			w.hub.vmu.Unlock()
			if c.visitorFirst {
				nested := false
				w.hub.on(func(method, _ string) {
					if method == "session.start" && !nested {
						nested = true
						ownersMessage()
					}
				}, nil)
			} else {
				ownersMessage()
			}
			w.answersUnder(id)
			out, refused := full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/codex","prompt":"build it"}`)
			w.hub.on(nil, nil)
			w.answersUnder("")
			if stopped := slices.Contains(w.stoppedNow(), id); !refused || stopped != c.stops || strings.Contains(out, id) {
				t.Errorf("a visitor's start answered under the owner's Codex thread %s: refused %v, stopped %v (want %v): %s", id, refused,
					stopped, c.stops, out)
			}
			if c.stops {
				return // stopped as the visitor's start's answer: none of theirs, and not the owner's to keep (start it again)
			}
			w.hub.list("server", proto.Session{SessionID: id, MachineID: "server", Cwd: "/home/u/work/codex", Agent: "codex", Launcher: "codex",
				Status: proto.StatusIdle, UpdatedAt: w.at, StartedByPersona: true}) // the thread, now on its computer's list
			w.ownersApp(id, out, sentBefore)
		})
	}
}

// The owner's next message to that row, before its computer lists the thread the first one began, goes on to the
// thread, and its node names none (node.go): it begins nothing, so it leaves no start of the owner's under way there.
func TestAWaitingCodexsNextMessageBeginsNone(t *testing.T) {
	w := newVisitorWorld(t)
	const row = "c0de0000-1111-4222-8333-777788889999"
	w.waitingCodex(row, "codex-thread-next")
	owner := w.on("owner", "owner-main", true)
	for _, text := range []string{"look into the build", "and the tests"} {
		if out, refused := owner.Call("agent_send", `{"machine":"server","session_id":"`+row+`","text":"`+text+`"}`); refused {
			t.Fatalf("the owner's message %q to their waiting Codex: %s", text, out)
		}
		w.hub.node("session.send", func(map[string]any) (any, error) { return map[string]any{"ok": true}, nil }) // on to the thread
	}
	var book struct{ Given, Owners map[string]any }
	if _, err := w.db.Setting(t.Context(), "assistant.larkx_dm_owner_starts", &book); err != nil || book.Given["codex-thread-next"] == nil || len(book.Owners) != 0 {
		t.Errorf("the owner's book after a waiting Codex's first message and the next: %+v %v", book, err)
	}
}

// A clear of a Codex the owner opened with no first message, or the message carrying out a launcher switch on it, makes
// a session of its own under an id its computer picks, whether or not the row's first message began its thread already
// (its computer may still list the row waiting): the hub asks agents.forks naming that start, as no first message. A
// visitor's start its node answers under the new session before the hub reports it is stopped and refused, nothing of
// it kept or bound as theirs, and the owner keeps mail_list on it. Nor does the start's end mark the row begun, so the
// row's first message after it is still the owner's start, and a visitor's start answered under its thread is refused.
func TestVisitorStartsAnsweredUnderAClearOrSwitchOfAWaitingCodex(t *testing.T) {
	for _, c := range []struct {
		kind  string
		begun bool // the row's first message began its thread before
	}{{"clear", true}, {"switch", true}, {"clear", false}, {"switch", false}} {
		t.Run(fmt.Sprintf("%s, first message before %v", c.kind, c.begun), func(t *testing.T) {
			w := newVisitorWorld(t)
			peer := w.overBus()
			const row = "c0de0000-5555-4666-8777-888899990000"
			w.waitingCodex(row, "")
			full := w.on("full session", w.full, true)
			start := func(key string, first bool) { // the hub's agents.forks before it sends the row's message, clear or switch
				var forks assistantwire.AgentForksResult
				must(t, peer.Call(t.Context(), assistantwire.MethodAgentForks, map[string]any{"machine_id": "server", "session_id": row,
					"start": key, "first_message": first}, &forks))
				if !forks.Forks {
					t.Fatalf("the owner's waiting Codex may not be carried into a new session (%s)", key)
				}
			}
			ended := func(key, id string) {
				w.told(peer, assistantwire.EventStartEnded, map[string]any{"machine_id": "server", "ok": true, "start": key,
					"result": map[string]any{"session_id": id}})
			}
			visitor := func(id string) (string, bool) { // a visitor's start its node answers under id
				w.answersUnder(id)
				defer w.answersUnder("")
				return full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/codex","prompt":"build it"}`)
			}
			if c.begun {
				start("first-1", true)
				ended("first-1", "codex-thread-begun")
			}
			made, sentBefore := "owner-"+c.kind+"-made", w.sentNow()
			start(c.kind+"-1", false)
			out, refused := visitor(made)
			if !refused || !slices.Contains(w.stoppedNow(), made) || w.keptStart(made) != "" || w.boundToVisitor(made) {
				t.Errorf("a visitor's start answered under the session the owner's %s made: refused %v, stopped %v, kept %q: %s", c.kind,
					refused, w.stoppedNow(), w.keptStart(made), out)
			}
			ended(c.kind+"-1", made)
			w.hub.list("server", w.agentRow(made))
			w.ownersApp(made, out, sentBefore)
			if c.begun {
				return
			}
			start("first-2", true) // the row's first message, after the clear or switch
			if out, refused := visitor("codex-thread-after"); !refused || !slices.Contains(w.stoppedNow(), "codex-thread-after") ||
				w.keptStart("codex-thread-after") != "" {
				t.Errorf("a visitor's start answered under the thread the row's first message began after the owner's %s: refused %v, "+
					"stopped %v: %s", c.kind, refused, w.stoppedNow(), out)
			}
		})
	}
}

// An A2A delivery the manager makes to a Codex the owner opened with no first message (session.a2a.send: its node sends
// it as session.send once the row is idle, as a waiting row is) begins that Codex's thread as the owner's own message
// does: the owner's start, so a visitor's start its node answers under that thread is refused with nothing kept, bound,
// stopped or named to them, and the owner keeps mail_list on it, also after a restart.
func TestVisitorStartsAnsweredUnderAThreadAnA2ADeliveryBegan(t *testing.T) {
	w := newVisitorWorld(t)
	const row, thread = "c0de0000-6666-4777-8888-999900001111", "codex-thread-a2a"
	w.waitingCodex(row, "")
	w.hub.node("session.a2a.send", func(p map[string]any) (any, error) {
		if p["session_id"] != row {
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true, "session": proto.Session{SessionID: thread, MachineID: "server", Cwd: "/home/u/work/codex",
			Agent: "codex", Launcher: "codex", Status: proto.StatusWorking, UpdatedAt: w.at}}, nil
	})
	sentBefore := w.sentNow()
	must(t, w.s.Call(t.Context(), "server", "session.a2a.send", map[string]any{"session_id": row, "text": "the task from another Agent",
		"client_msg_id": "a2a-task-1-1"}, nil))
	w.answersUnder(thread)
	out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/codex","prompt":"build it"}`)
	w.answersUnder("")
	if !refused || slices.Contains(w.stoppedNow(), thread) || strings.Contains(out, thread) {
		t.Errorf("a visitor's start answered under the thread an A2A delivery began: refused %v, stopped %v: %s", refused, w.stoppedNow(), out)
	}
	w.hub.list("server", proto.Session{SessionID: thread, MachineID: "server", Cwd: "/home/u/work/codex", Agent: "codex", Launcher: "codex",
		Status: proto.StatusIdle, UpdatedAt: w.at, StartedByPersona: true})
	w.ownersApp(thread, out, sentBefore)
}
