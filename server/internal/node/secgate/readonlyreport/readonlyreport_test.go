package readonlyreport

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testPane   = "w1:p2"
	testSess1  = "50000000-0000-4000-8000-000000000001"
	testSess2  = "50000000-0000-4000-8000-000000000002"
	waitIDVal  = "c0de0000-0000-4000-8000-000000000001"
	otherUUID  = "50000000-0000-4000-8000-000000000099"
	peerBinary = "/example/personad"
)

func readyPresence(panes map[string]string, agents map[string]host.Agent) Presence {
	return BuildPresence(panes, nil, agents, nil, true)
}

func codexAgent(pane, session string) host.Agent {
	return host.Agent{Agent: "codex", PaneID: pane, AgentSession: &host.AgentSession{Kind: "id", Value: session}}
}

func TestPlatformReasonAndConfig(t *testing.T) {
	if !SupportedPlatform("linux") || !SupportedPlatform("darwin") || SupportedPlatform("windows") {
		t.Fatal("supported platforms")
	}
	for _, tc := range []struct {
		name                                    string
		goos                                    string
		readOnly                                bool
		binary                                  string
		directRemote, managedRemote, hookActive bool
		want                                    string
	}{
		{"linux plan", "linux", true, peerBinary, false, false, false, ""},
		{"darwin read-only", "darwin", true, peerBinary, false, false, false, ""},
		{"not readonly", "darwin", false, peerBinary, false, false, false, "not_read_only"},
		{"windows", "windows", true, peerBinary, false, false, false, "unsupported_platform"},
		{"missing binary", "darwin", true, "", false, false, false, "missing_node_binary"},
		{"remote", "darwin", true, peerBinary, true, false, false, "remote_app_server"},
		{"managed remote", "darwin", true, peerBinary, false, true, false, "managed_remote_app_server"},
		{"launch hook", "darwin", true, peerBinary, false, false, true, "launch_hook_active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UnavailableReason(tc.goos, tc.readOnly, tc.binary, tc.directRemote, tc.managedRemote, tc.hookActive); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}

	args := strings.Join(Args(peerBinary), " ")
	for _, want := range []string{
		`mcp_servers.persona_reports.command="/example/personad"`,
		`mcp_servers.persona_reports.args=["mcp"]`,
		`mcp_servers.persona_reports.env_vars=["PERSONA_HOME","PERSONA_READONLY_REPORT_TOKEN"]`,
		`enabled_tools=["a2a_report","report_to_supervisor","a2a_get","a2a_read","a2a_sessions","expand_event","todo_decisions","todo_repositories_get"]`,
		`shell_environment_policy.set.PERSONA_READONLY_REPORT_TOKEN=""`,
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("Args missing %q: %s", want, args)
		}
	}

	params := map[string]any{}
	AddThreadConfig(params, peerBinary, "/custom/home", "token123")
	config := params["config"].(map[string]any)
	if config["mcp_servers.persona_reports.command"] != peerBinary || config["shell_environment_policy.set."+nodeclient.ReadonlyReportTokenEnv] != "" {
		t.Fatalf("thread config = %+v", config)
	}
	env := config["mcp_servers.persona_reports.env"].(map[string]string)
	if env["PERSONA_HOME"] != "/custom/home" || env[nodeclient.ReadonlyReportTokenEnv] != "token123" || env["PERSONA_TOOL_SET"] != assistantwire.ReadonlyReportsToolSet {
		t.Fatalf("thread env = %+v", env)
	}
	if len(config["mcp_servers.persona_reports.enabled_tools"].([]string)) != len(assistantwire.ReadonlyReportToolNames) {
		t.Fatal("thread enabled tools")
	}
	AddThreadConfig(params, peerBinary, "", "") // empty token is a no-op
	if err := LaunchHookGuard([]string{"PATH=/bin", nodeclient.ReadonlyReportTokenEnv + "=" + strings.Repeat("a", 64)}); err == nil {
		t.Fatal("LaunchHookGuard accepted a token")
	} else {
		var ee *codexstart.ReadonlyReportStartError
		if !errorsAs(err, &ee) || ee.Reason() != "launch_hook_active" {
			t.Fatalf("LaunchHookGuard error = %v", err)
		}
	}
	if err := LaunchHookGuard([]string{"PATH=/bin"}); err != nil {
		t.Fatalf("LaunchHookGuard without token = %v", err)
	}
}

func errorsAs(err error, target **codexstart.ReadonlyReportStartError) bool {
	for err != nil {
		if v, ok := err.(*codexstart.ReadonlyReportStartError); ok {
			*target = v
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func statusReplyJSON(runtimeStatus, toolsError string, tools ...string) []byte {
	toolMap := map[string]any{}
	for _, name := range tools {
		toolMap[name] = map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}}
	}
	b, _ := json.Marshal(map[string]any{"data": []any{map[string]any{
		"name": ServerName, "runtimeStatus": runtimeStatus, "tools": toolMap, "toolsError": toolsError,
	}}})
	return b
}

func TestPreparedStatusReplyUsesProductionUnboundCatalog(t *testing.T) {
	static := []string{"report_to_supervisor", "todo_decisions", "todo_repositories_get"}
	a2a := []string{"a2a_report", "a2a_get", "a2a_read", "a2a_sessions"}
	for _, tc := range []struct {
		name string
		raw  []byte
		ok   bool
	}{
		// Production Hub with session="" and no A2A scope returns the static AgentTools only.
		{"minimum unbound production catalog", statusReplyJSON("connected", "", static...), true},
		// Production Hub with machine A2A allowed and session="" returns A2A tools but no session-scoped expand_event.
		{"production unbound catalog omits expand_event", statusReplyJSON("connected", "", append(append([]string{}, static...), a2a...)...), true},
		{"missing session-independent required tool", statusReplyJSON("connected", "", static[0], static[1]), false},
		{"unauthorized tool", statusReplyJSON("connected", "", append(append([]string{}, static...), "task_plan")...), false},
		{"server missing", []byte(`{"data":[]}`), false},
		{"runtime not connected", statusReplyJSON("failed", "", static...), false},
		{"status omitted runtime", statusReplyJSON("", "", static...), false},
		{"tool discovery error", statusReplyJSON("connected", "discovery failed", static...), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reply PreparedStatusReply
			if err := json.Unmarshal(tc.raw, &reply); err != nil {
				t.Fatal(err)
			}
			err := reply.Check()
			if (err == nil) != tc.ok {
				t.Fatalf("Check() = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestAllowedToolCoversEightToolAllowlist(t *testing.T) {
	for _, name := range assistantwire.ReadonlyReportToolNames {
		if !AllowedTool(name) {
			t.Fatalf("allowlisted tool %q refused", name)
		}
	}
	for _, name := range []string{"a2a_send", "a2a_cancel", "todo_delete", "task_plan", "kb_update", ""} {
		if AllowedTool(name) {
			t.Fatalf("tool %q allowed", name)
		}
	}
	tools := []proto.Tool{{Name: "a2a_report"}, {Name: "task_plan"}, {Name: "expand_event"}}
	filtered := FilterTools(tools)
	if len(filtered) != 2 || filtered[0].Name != "a2a_report" || filtered[1].Name != "expand_event" {
		t.Fatalf("FilterTools = %+v", filtered)
	}
}

func TestReadonlyReportToolApprovals(t *testing.T) {
	const approvalPrefix = "mcp_servers.persona_reports.tools."
	checkApprovals := func(t *testing.T, enabled []string, approvals map[string]string, wantValue string) {
		t.Helper()
		if len(enabled) != 8 || len(approvals) != len(enabled) {
			t.Fatalf("enabled tools = %v, approvals = %v", enabled, approvals)
		}
		for _, name := range enabled {
			if !assistantwire.IsReadonlyReportTool(name) {
				t.Fatalf("enabled tool %q is not allowlisted", name)
			}
			if approvals[name] != wantValue {
				t.Fatalf("tool %q approval_mode = %q, want %q", name, approvals[name], wantValue)
			}
		}
		for _, name := range assistantwire.ReadonlyReportToolNames {
			if _, ok := approvals[name]; !ok {
				t.Fatalf("allowlisted tool %q missing approval_mode", name)
			}
		}
		for _, name := range []string{"task_plan", "a2a_send", "persona_settings"} {
			if _, ok := approvals[name]; ok {
				t.Fatalf("non-allowlisted tool %q received approval_mode", name)
			}
		}
	}

	args := Args(peerBinary)
	if raw := strings.Join(args, " "); strings.Contains(raw, "default_tools_approval_mode") {
		t.Fatalf("Args set a default tool approval mode: %s", raw)
	}
	overrides := map[string]string{}
	for i := 0; i < len(args); i += 2 {
		if args[i] != "-c" {
			t.Fatalf("Args[%d] = %q, want -c", i, args[i])
		}
		key, value, ok := strings.Cut(args[i+1], "=")
		if !ok {
			t.Fatalf("Args[%d] = %q, want key=value", i+1, args[i+1])
		}
		if _, duplicate := overrides[key]; duplicate {
			t.Fatalf("Args repeated override %q", key)
		}
		overrides[key] = value
	}
	var enabledArgs []string
	if err := json.Unmarshal([]byte(overrides["mcp_servers.persona_reports.enabled_tools"]), &enabledArgs); err != nil {
		t.Fatalf("Args enabled_tools: %v", err)
	}
	cliApprovals := map[string]string{}
	for key, value := range overrides {
		name, ok := strings.CutPrefix(key, approvalPrefix)
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, ".approval_mode")
		if !ok || value != `"approve"` {
			t.Fatalf("unexpected CLI tool override %q=%q", key, value)
		}
		cliApprovals[name] = value
	}
	checkApprovals(t, enabledArgs, cliApprovals, `"approve"`)

	params := map[string]any{}
	AddThreadConfig(params, peerBinary, "/custom/home", "token123")
	config := params["config"].(map[string]any)
	if raw, _ := json.Marshal(config); strings.Contains(string(raw), "default_tools_approval_mode") {
		t.Fatalf("AddThreadConfig set a default tool approval mode: %s", raw)
	}
	enabledConfig, ok := config["mcp_servers.persona_reports.enabled_tools"].([]string)
	if !ok {
		t.Fatalf("thread enabled_tools = %T", config["mcp_servers.persona_reports.enabled_tools"])
	}
	threadApprovals := map[string]string{}
	for key, value := range config {
		name, ok := strings.CutPrefix(key, approvalPrefix)
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, ".approval_mode")
		if !ok {
			t.Fatalf("unexpected thread tool override %q", key)
		}
		approval, ok := value.(string)
		if !ok {
			t.Fatalf("thread tool approval %q = %T, want string", key, value)
		}
		threadApprovals[name] = approval
	}
	checkApprovals(t, enabledConfig, threadApprovals, "approve")

	empty := map[string]any{}
	AddThreadConfig(empty, peerBinary, "/custom/home", "")
	if len(empty) != 0 {
		t.Fatalf("empty token wrote params: %v", empty)
	}
}

func TestGrantLifecycleDiscoveryAndLiveness(t *testing.T) {
	reg := New()
	presence := readyPresence(map[string]string{testPane: testSess1}, map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)})
	token, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	view, status := reg.Check(token, presence)
	if status != StatusLive || view.Session() != "" || view.Pane() != "" || view.Ready() == nil {
		t.Fatalf("issued grant = %+v status=%s", view, status)
	}
	if !strings.HasPrefix(token, reg.Epoch()) || len(token) != 64 {
		t.Fatalf("token %q does not carry epoch %q", token, reg.Epoch())
	}
	if !reg.Bind(token, testPane, testSess1, false) {
		t.Fatal("bind failed")
	}
	view, status = reg.Check(token, presence)
	if status != StatusLive || view.Session() != testSess1 || view.Pane() != testPane || view.Ready() != nil {
		t.Fatalf("bound grant = %+v status=%s", view, status)
	}
	// Same pane/session rebinding revokes the previous grant.
	next, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.Bind(next, testPane, testSess1, false) {
		t.Fatal("rebind failed")
	}
	if reg.Has(token) {
		t.Fatal("rebinding the pane kept the old grant")
	}
	if _, status := reg.Check(token, presence); status != StatusMissing {
		t.Fatalf("revoked grant status = %s", status)
	}

	// Different identified Codex session in the pane kills liveness immediately; the
	// old grant is revoked on check.
	reused := readyPresence(map[string]string{testPane: testSess2}, map[string]host.Agent{testSess2: codexAgent(testPane, testSess2)})
	_ = reg.Bind(next, testPane, testSess1, false)
	if _, status := reg.Check(next, reused); status != StatusDead {
		t.Fatalf("pane reused by another session status = %s", status)
	}
	if reg.Has(next) {
		t.Fatal("dead grant survived check")
	}
	// An identified different report in a pane whose stale binding still names the
	// old session is still dead, not an unidentified startup window.
	staleBound := BuildPresence(map[string]string{testPane: testSess1},
		nil,
		map[string]host.Agent{otherUUID: {Agent: "codex", PaneID: testPane, AgentSession: &host.AgentSession{Kind: "id", Value: otherUUID}}},
		map[string]bool{testPane: true}, true)
	if SessionLive(testSess1, testPane, staleBound) {
		t.Fatal("different identified Codex session treated as live")
	}
	// Even if the old session row is still present, a different identified Codex
	// session in the same pane wins and revokes the old grant.
	bothRows := BuildPresence(map[string]string{testPane: testSess1}, nil,
		map[string]host.Agent{
			testSess1: codexAgent(testPane, testSess1),
			testSess2: codexAgent(testPane, testSess2),
		}, nil, true)
	if SessionLive(testSess1, testPane, bothRows) {
		t.Fatal("old row kept liveness while a different identified Codex session held the pane")
	}
	// Only an unidentified row in an explicit startup window is accepted.
	starting := BuildPresence(map[string]string{testPane: testSess1}, nil,
		map[string]host.Agent{waitIDVal: {Agent: "codex", PaneID: testPane}}, map[string]bool{testPane: true}, true)
	if !SessionLive(testSess1, testPane, starting) {
		t.Fatal("unidentified startup window was not accepted")
	}
	if SessionLive(testSess1, testPane, BuildPresence(map[string]string{testPane: testSess1}, nil,
		map[string]host.Agent{waitIDVal: {Agent: "codex", PaneID: testPane}}, nil, true)) {
		t.Fatal("unidentified non-start row kept liveness")
	}
}

func TestGrantWaitingPendingAndPrune(t *testing.T) {
	reg := New()
	presence := readyPresence(map[string]string{testPane: testSess1}, map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)})
	token, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.Bind(token, testPane, testSess1, true) {
		t.Fatal("waiting bind failed")
	}
	if view, status := reg.Check(token, presence); status != StatusLive || view.Ready() == nil {
		t.Fatalf("waiting grant = %+v status=%s", view, status)
	}
	reg.RebindPane(testPane, testSess1, testSess2, nil)
	if view, ok := reg.Grant(token); !ok || view.Session() != testSess2 || view.Ready() != nil {
		t.Fatalf("rebound waiting grant = %+v ok=%v", view, ok)
	}

	// A pending host snapshot must neither reject nor revoke carried grants.
	pending := BuildPresence(map[string]string{testPane: testSess2}, nil, nil, nil, false)
	if _, status := reg.Check(token, pending); status != StatusPending || !reg.Has(token) {
		t.Fatalf("pending status kept=%v", reg.Has(token))
	}
	reg.Prune(pending, nil)
	if !reg.Has(token) {
		t.Fatal("Prune dropped a grant before the host snapshot was ready")
	}
	// Once ready and the session is gone (empty committed snapshot), Prune drops it.
	dead := BuildPresence(map[string]string{}, nil, map[string]host.Agent{}, nil, true)
	reg.Prune(dead, nil)
	if reg.Has(token) {
		t.Fatal("Prune kept a grant whose session exited")
	}

	// Unbound grants survive pruning.
	unbound, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	reg.Prune(readyPresence(nil, nil), nil)
	if !reg.Has(unbound) {
		t.Fatal("Prune dropped an unbound grant")
	}
}

func TestRegistryCarryAndRestart(t *testing.T) {
	shared := NewShared()
	token, err := shared.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	shared.Bind(token, testPane, testSess1, false)
	// A new Node generation in the same resident process adopts the same Registry.
	nextPresence := readyPresence(map[string]string{testPane: testSess1}, map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)})
	if view, status := shared.Check(token, nextPresence); status != StatusLive || view.Session() != testSess1 {
		t.Fatalf("carried grant = %+v status=%s", view, status)
	}
	if shared.RevokeAllOwned() != 0 || !shared.Has(token) {
		t.Fatal("shared registry cleared on Node generation end")
	}
	if shared.RevokeAll() != 1 || shared.Has(token) {
		t.Fatal("process exit did not clear shared grants")
	}
	// A restarted process has a new epoch and calls the old token stale.
	restarted := New()
	if restarted.Epoch() == shared.Epoch() {
		t.Fatal("restarted registry reused epoch")
	}
	if _, status := restarted.Check(token, nextPresence); status != StatusMissing {
		t.Fatalf("restarted registry status = %s", status)
	}
	if got := restarted.MissingMessage(token); got != StaleRestartMessage() {
		t.Fatalf("restart message = %q", got)
	}
	if got := restarted.MissingMessage("fabricated"); got != "invalid read-only report grant" {
		t.Fatalf("fabricated message = %q", got)
	}
	standalone := New()
	tok, err := standalone.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	standalone.Bind(tok, testPane, testSess1, false)
	if standalone.RevokeAllOwned() != 1 || standalone.Has(tok) {
		t.Fatal("standalone Serve end kept grants")
	}
}

// TestPeerTrustBinaryIdentityAndSubcommand covers PeerTrusted's path check
// (macOS); peer_linux_test.go covers the running-image check.
func TestPeerTrustBinaryIdentityAndSubcommand(t *testing.T) {
	dir := t.TempDir()
	oldBin := filepath.Join(dir, "v1", "personad")
	newBin := filepath.Join(dir, "v2", "personad")
	for _, p := range []string{oldBin, newBin} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("binary "+p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "personad")
	if err := os.Symlink(oldBin, link); err != nil {
		t.Fatal(err)
	}
	reg := New()
	token, err := reg.Issue(link)
	if err != nil {
		t.Fatal(err)
	}
	reg.Bind(token, testPane, testSess1, false)
	peer := func(execPath string, argv []string) bool {
		return reg.PeerTrusted(token, 4242, newBin, Peer{
			execPath: func(int) (string, error) { return execPath, nil },
			argv:     func(int) ([]string, error) { return argv, nil },
		})
	}
	for _, tc := range []struct {
		name     string
		execPath string
		argv     []string
		ok       bool
	}{
		{"issued injected binary", oldBin, []string{oldBin, "mcp"}, true},
		{"issued symlink spelling", link, []string{link, "mcp"}, true},
		{"current node binary after upgrade", newBin, []string{newBin, "mcp"}, true},
		{"spoofed argv0", "/bin/not-node", []string{newBin, "mcp"}, false},
		{"wrong executable", "/bin/not-node", []string{"/bin/not-node", "mcp"}, false},
		{"missing mcp arg", oldBin, []string{oldBin}, false},
		{"extra arg", oldBin, []string{oldBin, "mcp", "extra"}, false},
		{"other subcommand", oldBin, []string{oldBin, "launch"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := peer(tc.execPath, tc.argv); got != tc.ok {
				t.Fatalf("PeerTrusted = %v, want %v", got, tc.ok)
			}
		})
	}
	// A different file now at the issued path is not the issued binary.
	if err := os.Remove(oldBin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldBin, []byte("different image at same path"), 0o755); err != nil {
		t.Fatal(err)
	}
	if peer(oldBin, []string{oldBin, "mcp"}) {
		t.Fatal("different file at the issued path trusted")
	}
	// An upgrade may delete the old version directory; the recorded path still
	// authenticates the already running helper process.
	if err := os.RemoveAll(filepath.Dir(oldBin)); err != nil {
		t.Fatal(err)
	}
	if !peer(oldBin, []string{oldBin, "mcp"}) {
		t.Fatal("deleted issuance binary path rejected")
	}
	argv := func(int) ([]string, error) { return []string{newBin, "mcp"}, nil }
	if reg.PeerTrusted(token, 1, newBin, Peer{execPath: func(int) (string, error) { return newBin, nil }, argv: argv}) {
		t.Fatal("pid <= 1 trusted")
	}
	if reg.PeerTrusted(token, 4242, newBin, Peer{execPath: func(int) (string, error) { return "", os.ErrNotExist }, argv: argv}) {
		t.Fatal("inspection error trusted")
	}
	if reg.PeerTrusted(token, 4242, newBin, Peer{argv: argv}) {
		t.Fatal("peer without a program reader trusted")
	}
}

type reportHost struct {
	reg      *Registry
	presence Presence
	calls    []string
	answer   proto.ToolResult
	tools    []proto.Tool
}

func (h *reportHost) Check(token, kind string) (GrantView, string, string) {
	return h.reg.Access(token, h.presence, kind)
}
func (h *reportHost) Discover(context.Context, json.RawMessage, string, bool) (assistantwire.MCPToolsReply, error) {
	return assistantwire.MCPToolsReply{Tools: h.tools, ToolVisibility: &assistantwire.ToolVisibilityDecision{}}, nil
}
func (h *reportHost) GuestOf(string) bool { return false }
func (h *reportHost) AcceptReport(_ context.Context, session, pane, opID string, args json.RawMessage, guest bool) any {
	h.calls = append(h.calls, "report_to_supervisor:"+session+":"+pane+":"+opID+":"+string(args))
	return proto.TextResult("accepted", false)
}
func (h *reportHost) CallTool(_ context.Context, name, session string, guest bool, args json.RawMessage) proto.ToolResult {
	h.calls = append(h.calls, name+":"+session+":"+string(args))
	return h.answer
}

func TestHandleRPCToolGate(t *testing.T) {
	reg := New()
	presence := readyPresence(map[string]string{testPane: testSess1}, map[string]host.Agent{testSess1: codexAgent(testPane, testSess1)})
	token, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.Bind(token, testPane, testSess1, false) {
		t.Fatal("bind failed")
	}
	h := &reportHost{reg: reg, presence: presence, answer: proto.TextResult("recorded", false)}
	for _, tc := range []struct {
		name, kind, tool string
		ok               bool
	}{
		{"report_to_supervisor with forged session ignored", "mcp.call", "report_to_supervisor", true},
		{"a2a_report", "mcp.call", "a2a_report", true},
		{"a2a_get", "mcp.call", "a2a_get", true},
		{"a2a_read", "mcp.call", "a2a_read", true},
		{"a2a_sessions", "mcp.call", "a2a_sessions", true},
		{"expand_event", "mcp.call", "expand_event", true},
		{"todo_decisions", "mcp.call", "todo_decisions", true},
		{"todo_repositories_get", "mcp.call", "todo_repositories_get", true},
		{"write task_plan", "mcp.call", "task_plan", false},
		{"write kb_update", "mcp.call", "kb_update", false},
		{"mutating a2a_send", "mcp.call", "a2a_send", false},
		{"mutating todo_delete", "mcp.call", "todo_delete", false},
		{"other RPC kind", "cli.call", "a2a_report", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.calls = nil
			res := HandleRPC(t.Context(), NewRPCRequest(tc.kind, tc.tool, token, json.RawMessage(`{}`), nil, false, "op1"), h)
			result, ok := res.(proto.ToolResult)
			if !ok || result.IsError == tc.ok {
				t.Fatalf("HandleRPC = %+v", res)
			}
			if tc.ok {
				if len(h.calls) != 1 || !strings.Contains(h.calls[0], ":"+testSess1+":") {
					t.Fatalf("grant session not enforced: %v", h.calls)
				}
				if tc.tool == "report_to_supervisor" && h.calls[0] != "report_to_supervisor:"+testSess1+":"+testPane+":op1:{}" {
					t.Fatalf("report route = %q", h.calls[0])
				}
			} else if len(h.calls) != 0 {
				t.Fatalf("refused tool reached host: %v", h.calls)
			}
		})
	}
	for _, tok := range []string{"", "fabricated"} {
		if res, ok := HandleRPC(t.Context(), NewRPCRequest("mcp.call", "a2a_report", tok, nil, nil, false, ""), h).(proto.ToolResult); !ok || !res.IsError {
			t.Fatalf("token %q accepted: %+v", tok, res)
		}
	}

	h.tools = []proto.Tool{{Name: "report_to_supervisor"}, {Name: "task_plan"}, {Name: "expand_event"}}
	reply, ok := HandleRPC(t.Context(), NewRPCRequest("mcp.tools", "", token, nil, nil, false, ""), h).(assistantwire.MCPLocalToolsReply)
	if !ok || len(reply.Tools) != 2 || reply.Tools[0].Name != "report_to_supervisor" || reply.Tools[1].Name != "expand_event" || reply.ToolVisibility != nil || reply.Session != testSess1 {
		t.Fatalf("discovery reply = %+v", reply)
	}

	pending := BuildPresence(map[string]string{testPane: testSess1}, nil, nil, nil, false)
	h.presence = pending
	if _, ok := HandleRPC(t.Context(), NewRPCRequest("mcp.tools", "", token, nil, nil, false, ""), h).(assistantwire.MCPLocalToolsReply); !ok {
		t.Fatal("pending discovery refused")
	}
	h.calls = nil
	if res, ok := HandleRPC(t.Context(), NewRPCRequest("mcp.call", "a2a_report", token, nil, nil, false, ""), h).(proto.ToolResult); !ok || !res.IsError || len(h.calls) != 0 {
		t.Fatalf("pending call accepted: %+v calls=%v", res, h.calls)
	}
	h.presence = readyPresence(map[string]string{testPane: testSess2}, map[string]host.Agent{testSess2: codexAgent(testPane, testSess2)})
	h.calls = nil
	if res, ok := HandleRPC(t.Context(), NewRPCRequest("mcp.call", "a2a_report", token, nil, nil, false, ""), h).(proto.ToolResult); !ok || !res.IsError || len(h.calls) != 0 || reg.Has(token) {
		t.Fatalf("dead grant accepted or not revoked: %+v calls=%v has=%v", res, h.calls, reg.Has(token))
	}
}

func TestGrantStartupWindowSurvivesCheckAndPrune(t *testing.T) {
	reg := New()
	presence := BuildPresence(map[string]string{testPane: testSess1}, nil, nil, map[string]bool{testPane: true}, true)
	token, err := reg.Issue(peerBinary)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.Bind(token, testPane, testSess1, false) {
		t.Fatal("bind failed")
	}
	if _, status := reg.Check(token, presence); status != StatusLive || !reg.Has(token) {
		t.Fatalf("startup grant status = %s has=%v", status, reg.Has(token))
	}
	reg.Prune(presence, nil)
	if !reg.Has(token) {
		t.Fatal("Prune revoked a grant while its resumed Codex was still starting")
	}
}
