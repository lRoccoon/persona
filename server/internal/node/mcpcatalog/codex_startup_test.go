package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRequiresSpaceTools(t *testing.T) {
	check := func(name string, got, want bool) {
		if got != want {
			t.Errorf("%s: got %v", name, got)
		}
	}
	check("a Space conversation", RequiresSpaceTools(true, false, false, "", ""), true)
	check("outside a Space", RequiresSpaceTools(false, false, false, "", ""), false)
	check("a supervision round", RequiresSpaceTools(true, false, false, "", "supervise"), false)
	check("a scheduled routine", RequiresSpaceTools(true, false, false, "readonly", ""), false)
	check("an Inbox conversation", RequiresSpaceTools(true, true, false, "", ""), false)
	check("a guest conversation", RequiresSpaceTools(true, false, true, "", ""), false)
}

// rpcErr is an app-server JSON-RPC error with a code.
type rpcErr struct{ code int }

func (e rpcErr) Error() string { return fmt.Sprintf("codex: synthetic (%d)", e.code) }
func (e rpcErr) RPCCode() int  { return e.code }

type fakeAppServer struct {
	calls     []string
	statuses  []string // JSON answers to mcpServerStatus/list, the last one repeating
	listErr   error
	reloadErr error
	onList    func()
	onReload  func()
}

func (f *fakeAppServer) call(_ context.Context, method string, _, out any) error {
	f.calls = append(f.calls, method)
	if method == "config/mcpServer/reload" {
		if f.onReload != nil {
			f.onReload()
		}
		return f.reloadErr
	}
	if method != "mcpServerStatus/list" {
		return nil
	}
	if f.onList != nil {
		f.onList()
	}
	if f.listErr != nil {
		return f.listErr
	}
	answer := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	return json.Unmarshal([]byte(answer), out)
}

func serverStatus(runtime, toolsError string, tools ...string) string {
	listed := map[string]any{}
	for _, name := range tools {
		listed[name] = map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"data": []any{map[string]any{
		"name": "persona", "runtimeStatus": runtime, "toolsError": toolsError, "tools": listed}}})
	return string(b)
}

func armed(space bool, events *[]string) *CodexStartup {
	s := &CodexStartup{wait: 5 * time.Second}
	s.Arm(space, func(format string, args ...any) { *events = append(*events, fmt.Sprintf(format, args...)) })
	return s
}

func turns(f *fakeAppServer) int {
	return len(slices.DeleteFunc(slices.Clone(f.calls), func(m string) bool { return m != "turn/start" }))
}

func TestCodexStartupSendsTheTurnOnceToolsAreListed(t *testing.T) {
	var events []string
	f := &fakeAppServer{statuses: []string{serverStatus("starting", ""), serverStatus("connected", "", "kb_search", "kb_get", "decisions_query")}}
	s := armed(true, &events)
	for range 2 {
		if _, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"mcpServerStatus/list", "mcpServerStatus/list", "turn/start", "turn/start"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestCodexStartupReloadsAFailedServerOnce(t *testing.T) {
	var events []string
	f := &fakeAppServer{statuses: []string{serverStatus("failed", "synthetic"), serverStatus("connected", "", "kb_search")}}
	if _, err := armed(false, &events).StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"mcpServerStatus/list", "config/mcpServer/reload", "mcpServerStatus/list", "turn/start"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestCodexStartupNeverSendsATurnWithoutTools(t *testing.T) {
	for name, tc := range map[string]struct {
		status, reason string
		space          bool
	}{
		"failed":        {serverStatus("failed", "synthetic"), "startup_failed", false},
		"never ready":   {serverStatus("starting", ""), "startup_timeout", false},
		"not listed":    {`{"data":[]}`, "startup_timeout", false},
		"missing tools": {serverStatus("connected", "", "kb_search"), "reason=missing_tools missing=kb_get,decisions_query", true},
	} {
		t.Run(name, func(t *testing.T) {
			var events []string
			f := &fakeAppServer{statuses: []string{tc.status}}
			s := armed(tc.space, &events)
			if tc.reason == "startup_timeout" {
				s.wait = 100 * time.Millisecond
			}
			if _, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err == nil {
				t.Fatal("turn started without Persona tools")
			}
			if turns(f) != 0 {
				t.Fatalf("calls = %v", f.calls)
			}
			log := strings.Join(events, "\n")
			if !strings.Contains(log, "event=persona_mcp_unavailable runtime=codex") || !strings.Contains(log, tc.reason) {
				t.Fatalf("events = %q", log)
			}
		})
	}
}

func TestCodexStartupFollowsNotifications(t *testing.T) {
	var events []string
	f := &fakeAppServer{listErr: rpcErr{methodNotFound}}
	s := armed(false, &events)
	notify := func(status string) {
		s.Observe("mcpServer/startupStatus/updated", json.RawMessage(`{"name":"persona","status":"`+status+`","error":"synthetic"}`))
	}
	f.onList = func() { notify("ready") }
	if _, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
		t.Fatal(err)
	}
	f.onList, s.wait, s.reloadWait = nil, 100*time.Millisecond, 100*time.Millisecond
	notify("failed")
	if err := s.Await(context.Background(), "thread", f.call); err == nil {
		t.Fatal("a later failure must block the next turn")
	}
	if !strings.Contains(strings.Join(events, "\n"), "event=persona_mcp_status runtime=codex status=failed") {
		t.Fatalf("events = %q", events)
	}
}

func TestUnarmedCodexStartupNeverWaits(t *testing.T) {
	f := &fakeAppServer{}
	if _, err := new(CodexStartup).StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil || !slices.Equal(f.calls, []string{"turn/start"}) {
		t.Fatalf("err = %v, calls = %v", err, f.calls)
	}
}

func TestObserveStartReportsMissingSpaceTools(t *testing.T) {
	var g MissingGuard
	var events []string
	logf := func(format string, args ...any) { events = append(events, fmt.Sprintf(format, args...)) }
	full := []string{"mcp__persona__kb_search", "mcp__persona__kb_get", "mcp__persona__decisions_query"}
	folded := []string{"mcp__persona__kb_search", "mcp__persona__kb_get", "mcp__persona__persona_tools_search", "mcp__persona__persona_tool_call"}
	for _, tools := range [][]string{full, folded} {
		if notice := g.ObserveStart("conversation", tools, true, true, logf); notice != "" || len(events) != 0 {
			t.Fatalf("healthy start: notice %q, events %v", notice, events)
		}
	}
	var turn TurnNotice
	turn.Set(g.ObserveStart("conversation", full[:1], true, true, logf))
	if text, _ := turn.Wrap("", ""); !strings.Contains(text, "kb_get, decisions_query") {
		t.Fatalf("notice = %q", text)
	}
	if text, kind := turn.Wrap("model failed", "transient"); text != "model failed" || kind != "transient" {
		t.Fatalf("an existing failure was replaced: %q %q", text, kind)
	}
	if !g.RebuildPending("conversation") || !strings.Contains(strings.Join(events, "\n"), "runtime=claude space=true reason=missing_tools") {
		t.Fatalf("events = %v", events)
	}
}

func notify(s *CodexStartup, status string) {
	s.Observe("mcpServer/startupStatus/updated", json.RawMessage(`{"name":"persona","status":"`+status+`","error":"synthetic"}`))
}

func TestCodexStartupFailsAtOnceWhenTheAppServerIsGone(t *testing.T) {
	for name, listErr := range map[string]error{"exited": errors.New("codex app-server exited"), "internal": rpcErr{-32603}} {
		t.Run(name, func(t *testing.T) {
			var events []string
			f := &fakeAppServer{listErr: listErr}
			s := armed(false, &events)
			s.wait = time.Minute
			begin := time.Now()
			_, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil)
			if err == nil || time.Since(begin) > 5*time.Second || turns(f) != 0 || len(f.calls) != 1 {
				t.Fatalf("err = %v after %v, calls = %v", err, time.Since(begin), f.calls)
			}
			if !strings.Contains(strings.Join(events, "\n"), "reason=startup_failed") {
				t.Fatalf("events = %q", events)
			}
		})
	}
}

func TestCodexStartupReturnsTheParentCancellation(t *testing.T) {
	var events []string
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeAppServer{statuses: []string{serverStatus("starting", "")}}
	f.onList = cancel
	s := armed(false, &events)
	s.wait = time.Minute
	_, err := s.StartTurn(ctx, "thread", f.call, nil, nil)
	if !errors.Is(err, context.Canceled) || turns(f) != 0 || len(events) != 0 {
		t.Fatalf("err = %v, calls = %v, events = %v", err, f.calls, events)
	}
}

func TestCodexStartupKeepsAReadyNotificationThatRacesTheReload(t *testing.T) {
	var events []string
	// The list says failed; Codex answers the reload and announces readiness before the next list.
	f := &fakeAppServer{statuses: []string{serverStatus("failed", "synthetic"), serverStatus("starting", "")}}
	s := armed(false, &events)
	s.wait = 200 * time.Millisecond
	f.onReload = func() { notify(s, "ready") }
	f.listErr = nil
	// With no status list answer for the second call the notification is what proves readiness.
	calls := 0
	f.onList = func() {
		if calls++; calls > 1 {
			f.listErr = rpcErr{methodNotFound}
		}
	}
	if _, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
		t.Fatalf("err = %v, calls = %v", err, f.calls)
	}
	want := []string{"mcpServerStatus/list", "config/mcpServer/reload", "mcpServerStatus/list", "turn/start"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestCodexStartupDoesNotCarryAnOldFailureAcrossTheReload(t *testing.T) {
	var events []string
	f := &fakeAppServer{listErr: rpcErr{methodNotFound}}
	s := armed(false, &events)
	s.wait, s.legacyGrace = 300*time.Millisecond, 50*time.Millisecond
	notify(s, "failed")
	f.onReload = func() { notify(s, "ready") }
	if _, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
		t.Fatalf("err = %v, calls = %v", err, f.calls)
	}
	if reloads := len(slices.DeleteFunc(slices.Clone(f.calls), func(m string) bool { return m != "config/mcpServer/reload" })); reloads != 1 {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestCodexStartupGivesAReloadItsOwnBudget(t *testing.T) {
	var events []string
	f := &fakeAppServer{statuses: []string{serverStatus("failed", "synthetic"), serverStatus("connected", "", "kb_search")}}
	s := armed(false, &events)
	s.wait, s.reloadWait = 20*time.Millisecond, 5*time.Second
	f.onReload = func() { <-time.NewTimer(60 * time.Millisecond).C } // slower than the first budget
	if _, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
		t.Fatalf("err = %v, calls = %v", err, f.calls)
	}
}

func TestCodexStartupReleasesAnAppServerThatNeverNotifies(t *testing.T) {
	var events []string
	f := &fakeAppServer{listErr: rpcErr{methodNotFound}}
	s := armed(true, &events)
	s.wait, s.legacyGrace = 5*time.Second, 50*time.Millisecond
	if _, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) > 4 || !strings.Contains(strings.Join(events, "\n"), "event=persona_mcp_unverified runtime=codex space=true reason=legacy_app_server") {
		t.Fatalf("calls = %v, events = %v", f.calls, events)
	}
}

func TestCodexStartupTreatsAConnectedServerWithoutToolsAsFailed(t *testing.T) {
	var events []string
	f := &fakeAppServer{statuses: []string{serverStatus("connected", "")}}
	s := armed(true, &events)
	s.wait = time.Minute
	begin := time.Now()
	if _, err := s.StartTurn(context.Background(), "thread", f.call, nil, nil); err == nil || time.Since(begin) > 5*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(begin))
	}
	want := []string{"mcpServerStatus/list", "config/mcpServer/reload", "mcpServerStatus/list"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestCodexStartupRefusalIsCodedAndNothingWasSent(t *testing.T) {
	var events []string
	f := &fakeAppServer{statuses: []string{serverStatus("connected", "", "kb_search")}}
	_, err := armed(true, &events).StartTurn(context.Background(), "thread", f.call, nil, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "persona_tools_missing_tools" || !strings.Contains(string(re.Data), `"delivered":"none"`) {
		t.Fatalf("err = %#v", err)
	}
	if !sessionexec.ConfirmedNotDelivered(err) || sessionexec.MaybeDelivered(err) {
		t.Fatal("the Hub must read the refusal as not delivered, safe to send again")
	}
}
