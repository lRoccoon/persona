package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// full_access_auto_approve (#25228): an owner's local Full access Assistant conversation never asks, while refusals
// stay refusals and every other kind of conversation keeps its cards.

var autoApprovePolicy = proto.CommandGatePolicy{FullAccessAutoApprove: true}

func autoApproveCheck(t *testing.T, n *Node, cwd, cmd string) larkCheckOutcome {
	t.Helper()
	res, err := n.larkCheckOutcome(context.Background(), testThread, cwd, cmd,
		proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestCommandGatePolicyFullAccessAutoApproveWire(t *testing.T) {
	raw, err := json.Marshal(proto.AssistantLark{Policy: autoApprovePolicy})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"policy":{"full_access_auto_approve":true}}`; string(raw) != want {
		t.Fatalf("marshaled %s, want %s", raw, want)
	}
}

func TestFullAccessAutoApproveLetsCardsThrough(t *testing.T) {
	needsLarkGate(t)
	cases := []struct {
		name      string
		cmd       string
		authProxy bool
	}{
		{"send_message_as_user", `ol POST /conversations/c1/messages '{"text":"hi"}'`, false},
		{"proxied_send_message", `ol POST /conversations/c1/messages '{"text":"hi"}'`, true},
		{"lark_cli_send", `lark-cli im +messages-send --chat-id oc_1 --text hi`, false},
		{"script_naming_cli", "cat <<'EOF' > /tmp/s.sh\nlark-cli im +messages-send --text hi\nEOF\nbash /tmp/s.sh", false},
		{"variable_command", `$ADMIN POST /api/items /tmp/item.json | jq .`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Without the policy, Full access still asks: the policy is what changes it.
			n, fh, _, work := newBypassScriptPolicyTestNode(t, proto.CommandGatePolicy{}, proto.ModeBypass, tc.authProxy)
			if res := autoApproveCheck(t, n, work, tc.cmd); len(fh.interactions()) != 1 {
				t.Fatalf("policy off: decision=%q reason=%q cards=%d, want 1 card", res.decision, res.reason, len(fh.interactions()))
			}
			n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, tc.authProxy)
			res := autoApproveCheck(t, n, work, tc.cmd)
			if len(fh.interactions()) != 0 || res.decision != "allow" {
				t.Fatalf("policy on: decision=%q reason=%q cards=%d, want allow without card", res.decision, res.reason, len(fh.interactions()))
			}
		})
	}
}

func TestFullAccessAutoApproveKeepsRefusals(t *testing.T) {
	needsLarkGate(t)
	deny := proto.LarkRule{Method: "DELETE", Path: "/messages/*", Action: "deny"}
	n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false, deny)
	if res := autoApproveCheck(t, n, work, `ol DELETE /messages/m1`); res.decision != "deny" || len(fh.interactions()) != 0 {
		t.Fatalf("deny rule: decision=%q cards=%d, want deny", res.decision, len(fh.interactions()))
	}
	n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, true)
	loop := `for c in c1 c2; do ol POST /conversations/$c/messages '{"text":"hi"}'; done`
	if res := autoApproveCheck(t, n, work, loop); res.decision != "deny" || len(fh.interactions()) != 0 {
		t.Fatalf("proxied write in a loop: decision=%q cards=%d, want deny", res.decision, len(fh.interactions()))
	}
}

func TestFullAccessAutoApproveOnlyInLocalFullAccess(t *testing.T) {
	needsLarkGate(t)
	const cmd = `ol POST /conversations/c1/messages '{"text":"hi"}'`
	wantCard := func(t *testing.T, what string, n *Node, fh *fakeHub, cwd string) {
		t.Helper()
		if res := autoApproveCheck(t, n, cwd, cmd); res.decision == "allow" || (res.decision != "deny" && len(fh.interactions()) != 1) {
			t.Fatalf("%s: decision=%q cards=%d, want a card or a refusal", what, res.decision, len(fh.interactions()))
		}
	}

	n, fh, _, work := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeDefault, false)
	wantCard(t, "default mode", n, fh, work)

	n, fh, home, _ := newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	space := filepath.Join(home, ".persona", "health")
	if err := os.MkdirAll(space, 0o700); err != nil {
		t.Fatal(err)
	}
	wantCard(t, "space", n, fh, space)

	n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	n.gates().markRemote(testThread)
	wantCard(t, "remote runtime", n, fh, work)

	n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	st, _ := n.state.get(testThread)
	st.Guest = []string{"kb_search"}
	n.state.put(testThread, st)
	wantCard(t, "guest", n, fh, work)

	n, fh, _, work = newBypassScriptPolicyTestNode(t, autoApprovePolicy, proto.ModeBypass, false)
	n.procs[testThread].origin = originInbox
	wantCard(t, "inbox", n, fh, work)
}
