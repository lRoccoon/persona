package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// #24107: when the agy runtime package is missing or the companion never registers the pane's agent, the work-agent
// wait must end as a bounded start refusal under the dedicated agy_start_timeout code, carrying the bridge's last
// reason. The tab was already opened and the command typed, so reusing agy_companion_offline (the pre-dispatch
// "nothing ran" refusal) would make the hub word the failure falsely and drop the reason. The unbounded loop kept
// session.start running past the hub timeout (the hub deadline does not cancel the node handler for session.start),
// held the reload active slot and blocked node drain, and left the task dispatching with no failed start for retry.
func TestWaitWorkAgentAgyRegisterDeadlineRefusesStartTimeout(t *testing.T) {
	oldWait := workAgentRegisterWait
	workAgentRegisterWait = 80 * time.Millisecond
	t.Cleanup(func() { workAgentRegisterWait = oldWait })

	n, f, _ := herdrNode(t)
	const pane = "w1:p2"
	// The pane shows an ordinary idle shell: no trust dialog and no startup error line.
	f.setScreen(pane, agyIdleScreen) // The supervised bridge recorded the deterministic root cause: the embedded runtime package was not built.
	n.runtimeHost = &RuntimeHost{}
	n.runtimeHost.agy.setLastError(errors.New("this personad carries no Antigravity runtime package (built without go generate ./internal/runtimepkg)"))

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	start := time.Now()
	_, _, err := n.waitWorkAgent(ctx, pane, agyAgent, nil, &agyWelcomeWatch{})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("bounded agy register wait took %s", elapsed)
	}
	if code := refusalCode(err); code != proto.CodeAgyStartTimeout {
		t.Fatalf("refusal code = %q, want %s (err=%v)", code, proto.CodeAgyStartTimeout, err)
	}
	if !strings.Contains(err.Error(), "carries no Antigravity runtime package") {
		t.Fatalf("refusal must carry the bridge reason, got: %v", err)
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("error is not a coded rpc error: %T", err)
	}
	if !strings.Contains(string(re.Data), "carries no Antigravity runtime package") {
		t.Fatalf("coded error data must carry last_error: %s", re.Data)
	}
	if strings.Contains(string(re.Data), "post_dispatch") {
		t.Fatalf("post-dispatch marker mechanism must be gone; data = %s", re.Data)
	}
}

// The same bound covers non-agy work agents: a Cursor that never registers cannot pin the start (and the drain)
// forever; it gets a bounded timeout error rather than an infinite poll.
func TestWaitWorkAgentOtherKindRegisterDeadlineBounded(t *testing.T) {
	oldWait := workAgentRegisterWait
	workAgentRegisterWait = 80 * time.Millisecond
	t.Cleanup(func() { workAgentRegisterWait = oldWait })

	n, f, _ := herdrNode(t)
	const pane = "w1:p3"
	f.setScreen(pane, agyIdleScreen)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	start := time.Now()
	_, _, err := n.waitWorkAgent(ctx, pane, cursorAgent, nil, &agyWelcomeWatch{})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("bounded cursor register wait took %s", elapsed)
	}
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want a bounded timeout error, got %v", err)
	}
}

// The bridge keeps its latest startup reason under its mutex and clears it once a companion is healthy.
func TestAgyBridgeLastErrorHolder(t *testing.T) {
	var b agyBridge
	if got := b.lastError(); got != "" {
		t.Fatalf("zero bridge last error = %q", got)
	}
	b.setLastError(errors.New("boom"))
	if got := b.lastError(); got != "boom" {
		t.Fatalf("last error = %q, want boom", got)
	}
	b.setLastError(nil)
	if got := b.lastError(); got != "" {
		t.Fatalf("last error not cleared: %q", got)
	}
}

// At the public RPC seam, a session.start for an agy launcher whose agent never registers returns the coded
// agy_start_timeout refusal (with the bridge reason in data) instead of hanging the handler past the hub deadline.
// The timed-out fresh tab is closed by the default failed-start policy so a retry cannot open a second agy tab beside
// the abandoned one.
func TestSessionStartAgyNeverRegistersReturnsCodedStartTimeout(t *testing.T) {
	oldRegister := workAgentRegisterWait
	workAgentRegisterWait = 80 * time.Millisecond
	t.Cleanup(func() { workAgentRegisterWait = oldRegister })

	n, f, home := herdrNode(t)
	catalog, _ := fakeAgyModels(t, home)
	writeFile(t, catalog, "local-model\tLocal Model\n")
	const pane = "w1:p2"
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": pane}})
	f.setScreen(pane, agyIdleScreen)
	// No pane.send_input hook answers with a registered agy agent: the start types the command but discovery never
	// reports the agent, reproducing the missing-runtime-package hang.
	n.runtimeHost = &RuntimeHost{}
	n.runtimeHost.agy.setLastError(errors.New("this personad carries no Antigravity runtime package"))

	raw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd": home, "launcher": agyAgent, "workspace_id": "w1", "async": true,
	})
	if err == nil {
		t.Fatalf("session.start must fail when agy never registers, got %s", raw)
	}
	if code := refusalCode(err); code != proto.CodeAgyStartTimeout {
		t.Fatalf("session.start code = %q, want %s (err=%v)", code, proto.CodeAgyStartTimeout, err)
	}
	if !strings.Contains(err.Error(), "carries no Antigravity runtime package") {
		t.Fatalf("RPC refusal must carry the bridge reason: %v", err)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || !strings.Contains(string(re.Data), "last_error") {
		t.Fatalf("RPC refusal data must carry last_error: err=%v", err)
	}
	if strings.Contains(string(re.Data), `"post_dispatch"`) {
		t.Fatalf("RPC refusal data must not carry the removed marker: %s", re.Data)
	}
	closeTrace := strings.Join(f.trace("tab.close", "pane.close"), "\n")
	if !strings.Contains(closeTrace, `"tab_id":"w1:t2"`) && !strings.Contains(closeTrace, `"pane_id":"w1:p2"`) {
		t.Fatalf("the timed-out agy tab w1:t2 / pane w1:p2 must be closed; close trace: %s; all calls: %v", closeTrace, f.calls())
	}
}

// The post-dispatch agy_start_timeout refusal is a definitive after-dispatch reply: finishStartRequest records it in
// the idempotency receipt (with the replay marker) so a same-key redelivery replays it instead of opening a second tab.
func TestFinishStartRequestAgyStartTimeoutRecordsReceipt(t *testing.T) {
	n := &Node{dir: t.TempDir()}
	dir := filepath.Join(n.dir, startRequestsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "start-receipt-test")
	// The start-request reservation receipt exists before dispatch finishes, as in the real flow.
	if err := os.WriteFile(path, []byte(`{"idempotency_key":"test"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	post := refusal(proto.CodeAgyStartTimeout, "registration timed out", map[string]any{
		"last_error": "carries no Antigravity runtime package",
	})
	var postErr error = post
	if err := n.finishStartRequest(path, nil, &postErr); err != nil {
		t.Fatalf("finish: %v", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("receipt should be kept for replay: %v", err)
	}
	var receipt startRequestReceipt
	if err := json.Unmarshal(body, &receipt); err != nil {
		t.Fatalf("receipt unmarshal: %v", err)
	}
	if receipt.Error == nil || receipt.Error.Code != proto.CodeAgyStartTimeout {
		t.Fatalf("recorded receipt error = %+v", receipt.Error)
	}
	if !strings.Contains(string(receipt.Error.Data), `"idempotency_recorded":true`) {
		t.Fatalf("receipt error must carry the replay marker: %s", receipt.Error.Data)
	}
	if !strings.Contains(string(receipt.Error.Data), "carries no Antigravity runtime package") {
		t.Fatalf("bridge reason must survive in the receipt: %s", receipt.Error.Data)
	}
	if refusalCode(postErr) != proto.CodeAgyStartTimeout {
		t.Fatalf("startErr should be rewritten to the recorded coded error, got %v", postErr)
	}
}

// The pre-dispatch agy_companion_offline refusal (no tab opened) still removes the reservation receipt so an adjusted
// resend runs; the new post-dispatch code must not join that delete list.
func TestFinishStartRequestAgyCompanionOfflineRemovesReceipt(t *testing.T) {
	n := &Node{dir: t.TempDir()}
	dir := filepath.Join(n.dir, startRequestsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "start-receipt-test")
	if err := os.WriteFile(path, []byte(`{"idempotency_key":"test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pre := refusal(proto.CodeAgyCompanionOffline, "companion not connected", nil)
	var preErr error = pre
	if err := n.finishStartRequest(path, nil, &preErr); err != nil {
		t.Fatalf("pre-dispatch finish: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("pre-dispatch receipt should be removed for an adjusted resend, stat err=%v", err)
	}
}
