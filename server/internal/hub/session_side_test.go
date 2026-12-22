package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A side chat goes to a node that opens them, with its question; a node too old for it, or one its manager has not
// reported yet, never gets it (it would make a plain branch and drop the question). A plain branch is relayed whatever
// the node, a side's promotion as a distinct operation (an old node refuses it). None is sent for a session its manager
// says may not be carried into a new one (a private-DM visitor's, #33523), nor while no manager can be asked; an older
// one is not asked. One it lets start (a branch, a side chat; also a cleared session, an agent run in a pane) is named
// to it then (start), and reported to it under that name once the node answers (start_ended: the session made, if
// any). A launcher switch's pick is only asked of; the message carrying it out (apply_switch) makes the other engine's
// session, so it is named too, and reported only when refused (its answer names no session: under way meanwhile). A
// waiting Codex's first message (no to-do with it) begins its thread: named as one (first_message), never refused,
// reported with that thread; a clear of that row, or a switch's message to it, is a start of its own and named as none.
func TestForkSideNeedsANodeThatTakesSides(t *testing.T) {
	newNode := proto.NodeInfo{Version: "t", Protocol: nodeproto.Version, Capabilities: []string{nodeproto.SessionSide, nodeproto.LauncherSwitch}}
	oldNode := proto.NodeInfo{Version: "t", Protocol: nodeproto.Version, Capabilities: []string{nodeproto.Sessions}}
	for _, c := range []struct {
		name, body, code, manager string // manager: whether it says the session forks (yes, no), an older one, or none
		info                      proto.NodeInfo
		calls                     int
		route, method             string // under /api/v1/ ("": the branch route), and the node's method
	}{
		{"side, new node", `{"side":true,"text":"why?"}`, "", "yes", newNode, 1, "", ""},
		{"side, old node", `{"side":true,"text":"why?"}`, "side_unsupported", "yes", oldNode, 0, "", ""},
		{"side, not reported", `{"side":true,"text":"why?"}`, "side_unsupported", "yes", proto.NodeInfo{}, 0, "", ""},
		{"branch, old node", `{"at_item_id":"u#0"}`, "", "yes", oldNode, 1, "", ""},
		{"branch, the node refuses", `{"at_item_id":"busy"}`, "conversation_busy", "yes", oldNode, 1, "", ""},
		{"side, a visitor's session", `{"side":true,"text":"why?"}`, "visitor_session", "no", newNode, 0, "", ""},
		{"branch, a visitor's session", `{"at_item_id":"u#0"}`, "visitor_session", "no", oldNode, 0, "", ""},
		{"promotion", `{"promote_side":true}`, "", "yes", newNode, 1, "", "session.side_promote"},
		{"promotion, a visitor's side", `{"promote_side":true}`, "visitor_session", "no", newNode, 0, "", "session.side_promote"},
		{"branch, no manager", `{"at_item_id":"u#0"}`, "visitor_session", "", oldNode, 0, "", ""},
		{"branch, an older manager", `{"at_item_id":"u#0"}`, "", "old", oldNode, 1, "", ""},
		{"clear", ``, "", "yes", newNode, 1, "sessions/box/s1/clear", "session.clear"},
		{"clear, a visitor's session", ``, "visitor_session", "no", newNode, 0, "sessions/box/s1/clear", "session.clear"},
		{"launcher switch", `{"launcher":"codex","from":"claude"}`, "", "yes", newNode, 1, "sessions/box/s1/modes", "session.modes"},
		{"launcher switch, a visitor's session", `{"launcher":"codex"}`, "visitor_session", "no", newNode, 0, "sessions/box/s1/modes", "session.modes"},
		{"agent in a pane", `{"pane":"p1","launcher":"claude"}`, "", "yes", newNode, 1, "machines/box/panes/agent", "panes.agent"},
		{"message carrying a switch", `{"text":"go","apply_switch":true}`, "", "yes", newNode, 1, "sessions/box/s1/messages", "session.send"},
		{"message carrying a switch, refused", `{"text":"busy","apply_switch":true}`, "conversation_busy", "yes", newNode, 1, "sessions/box/s1/messages", "session.send"},
		{"message carrying a switch, a visitor's session", `{"text":"go","apply_switch":true}`, "visitor_session", "no", newNode, 0, "sessions/box/s1/messages", "session.send"},
		{"message carrying a switch, no manager", `{"text":"go","apply_switch":true}`, "visitor_session", "", newNode, 0, "sessions/box/s1/messages", "session.send"},
		{"first message to a waiting Codex", `{"text":"go"}`, "", "yes", newNode, 1, "sessions/box/s1/messages", "session.send"},
		{"first message to a waiting Codex, refused", `{"text":"busy"}`, "conversation_busy", "yes", newNode, 1, "sessions/box/s1/messages", "session.send"},
		{"first message to a waiting Codex, a session not carried", `{"text":"go"}`, "", "no", newNode, 1, "sessions/box/s1/messages", "session.send"},
		{"first message to a waiting Codex, no manager", `{"text":"go"}`, "", "", newNode, 1, "sessions/box/s1/messages", "session.send"},
		{"clear of a waiting Codex", ``, "", "yes", newNode, 1, "sessions/box/s1/clear", "session.clear"},
		{"message carrying a switch to a waiting Codex", `{"text":"go","apply_switch":true}`, "", "yes", newNode, 1, "sessions/box/s1/messages", "session.send"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, method, ended := newTestHub(t), cmp.Or(c.method, "session.fork"), make(chan json.RawMessage, 1)
			// s1 is a Codex opened with no first message; first: the message is its first, whose thread is the start
			waiting, first := strings.Contains(c.name, "waiting Codex"), strings.HasPrefix(c.name, "first message")
			var mu sync.Mutex
			var got, asked []map[string]any // the node's params, what the manager was asked (agents.forks); ended: told (start_ended)
			record := func(to *[]map[string]any, raw json.RawMessage, keep bool) (p map[string]any) {
				mu.Lock()
				defer mu.Unlock()
				if _ = json.Unmarshal(raw, &p); keep {
					*to = append(*to, p)
				}
				return p
			}
			pipeNodeRPC(t, h, "box", func(_ context.Context, m string, raw json.RawMessage) (any, error) {
				p := record(&got, raw, m == method)
				busy := p["at_item_id"] == "busy" || p["text"] == "busy"
				return map[string]any{"session_id": "side-1", "session": map[string]any{"session_id": "side-1"}}, map[bool]error{true: &rpc.Error{Code: "conversation_busy"}}[busy]
			})
			if forks := (assistantwire.AgentForksResult{Forks: c.manager == "yes"}); c.manager != "" {
				peer, _ := testRPCPair(t, nil, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
					record(&asked, raw, m == assistantwire.MethodAgentForks)
					return forks, nil
				}, func(event string, raw json.RawMessage) {
					if event == assistantwire.EventStartEnded { // not what the owner said (user_spoke, a message to a listed session)
						ended <- raw
					}
				})
				h.bus.current = map[string]*busConn{assistantwire.AssistantID: {peer: peer, presence: busPresence{ID: assistantwire.AssistantID,
					Capabilities: []string{map[bool]string{true: assistantwire.CapabilityAgentForks}[c.manager != "old"]}}}}
			}
			m := h.byID["box"]
			m.mu.Lock()
			m.info, m.sessions = c.info, map[bool][]proto.Session{true: {{SessionID: "s1", Agent: "codex", AwaitingFirstMessage: true}}}[waiting]
			m.mu.Unlock()
			code, body := call(t, h.routes(), "POST", "/api/v1/"+cmp.Or(c.route, "sessions/box/s1/fork"), h.cfg.Token, c.body)
			if want := map[bool]int{true: 200, false: 409}[c.code == ""]; code != want || c.code != "" && body["code"] != c.code {
				t.Fatalf("code %d %v, want %d %s: %s", code, body["code"], want, c.code, body)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(got) != c.calls {
				t.Fatalf("node asked %d times, want %d", len(got), c.calls)
			}
			sid := map[bool]any{true: "s1", false: ""}[method != "panes.agent"] // the session carried (none: a pane's agent)
			if c.calls == 1 && (got[0]["session_id"] != map[bool]any{true: sid}[sid != ""] || c.code == "" && body["session_id"] != "side-1" ||
				strings.Contains(c.body, "why?") && got[0]["text"] != "why?") { // the question reaches the node
				t.Fatalf("node params %v: %v", got[0], body)
			}
			starting := method != "session.side_promote" && method != "session.modes"
			if (c.manager == "yes" || c.manager == "no") && c.code != "side_unsupported" && (len(asked) != 1 || asked[0]["machine_id"] != "box" ||
				asked[0]["session_id"] != sid || (asked[0]["start"] != nil) != starting || (asked[0]["first_message"] == true) != first) {
				t.Fatalf("the manager was asked %v", asked)
			}
			if c.manager != "yes" || c.calls != 1 || !starting || method == "session.send" && c.code == "" && !first {
				return
			}
			raw := receiveWithin(t, ended, time.Minute, "start_ended")
			var e assistantwire.StartEnded // what the node made, under the start's name: a result of no launcher's (no id)
			var named map[string]any
			if json.Unmarshal(raw, &e) != nil || json.Unmarshal(raw, &named) != nil || named["start"] != asked[0]["start"] || e.Result == nil ||
				e.Result.ID != "" || e.OK != (c.code == "") || string(e.Result.SessionID) != map[bool]string{true: "side-1"}[c.code == ""] {
				t.Fatalf("the manager was told %s", raw)
			}
		})
	}
}

// A waiting Codex's first message (no to-do), through a manager on Postgres: the phone's, or the manager's own
// (session.send_once, answered as its node answers). The thread it began is held as another start's in the manager's
// book, so a visitor's start answered under it is refused (larkxdm/visitor_starts.go), and none is left under way on
// box: not by the same message sent again once the hub forgot it (as after a restart: its receipt answers, nothing is
// sent), nor by a next one before the row's computer lists the thread. From a node that names none it stays, alone.
func TestAWaitingCodexsThreadIsHeldAsTheOwnersStart(t *testing.T) {
	for _, c := range []struct{ manager, named bool }{{false, true}, {false, false}, {true, true}} {
		t.Run(fmt.Sprintf("%+v", c), func(t *testing.T) {
			h, srv, _ := newBusHub(t)
			store, thread, msg, sent := managerDB(t, h), "codex-thread-"+randomHex(8), randomHex(8), 0
			clearAssistantSettings(store) // the book outlives a run, and a start whose thread was named none stays under way
			pipeNodeRPC(t, h, "box", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method != "session.send" {
					return map[string]any{"ok": true}, nil
				} else if sent++; c.named && sent == 1 { // the next goes on to the thread, answered with none named (node.go)
					return map[string]any{"ok": true, "session": map[string]any{"session_id": thread}}, nil
				}
				return map[string]any{"ok": true}, nil
			})
			a := dialAssistant(t, h, srv.URL, false)
			rows := []proto.Session{{SessionID: "s1", AwaitingFirstMessage: true}} // a Codex opened with no first message
			editSessions(h.byID["box"], func([]proto.Session) []proto.Session { return rows })
			send := func(id string) {
				if c.manager {
					err := a.svc.Call(t.Context(), "box", assistantwire.DeviceSessionSendOnce, map[string]any{"session_id": "s1", "text": "go", "client_msg_id": id}, nil)
					requireThat(t, err == nil, "the manager's message: %v", err)
					return
				}
				h.sends.mu.Lock()
				h.sends.flights = nil // the messages being sent, forgotten as after a restart
				h.sends.mu.Unlock()
				code, body := call(t, h.routes(), "POST", "/api/v1/sessions/box/s1/messages", h.cfg.Token, `{"text":"go","client_msg_id":"`+id+`"}`)
				requireThat(t, code == 200, "the phone's message: %d %v", code, body)
			}
			for i, id := range []string{msg, msg, randomHex(8)}[:map[bool]int{true: 3, false: 2}[c.named]] {
				send(id)
				eventually(t, time.Minute, fmt.Sprintf("message %d: the thread held as another start's, the owner's on box as named", i), func() bool {
					var book struct{ Given, Owners map[string]any } // each read its own: one with none under way leaves out "owners"
					_, err := store.Setting(t.Context(), "assistant.larkx_dm_owner_starts", &book)
					under, _ := json.Marshal(book.Owners) // the owner's starts under way, each naming its machine
					return err == nil && (book.Given[thread] != nil) == c.named && strings.Count(string(under), `"box"`) == map[bool]int{false: 1}[c.named]
				})
			}
		})
	}
}
