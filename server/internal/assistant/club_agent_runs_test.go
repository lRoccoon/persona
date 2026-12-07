package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// clubExtension is the club connector as the assistant sees it: club_agent_start opens session clubTestKey, sends go
// through, and club_agent_read answers what the test last set.
type clubExtension struct {
	ExtensionTools
	mu    sync.Mutex
	calls []clubCall
	read  string
	fail  bool
}

type clubCall struct {
	name string
	args json.RawMessage
}

const clubTestKey = "agent:gemini_tasks:acc_1:sess_1"

func (*clubExtension) ConnectorTool(name string) bool { return strings.HasPrefix(name, "club_") }

func (*clubExtension) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, []proto.Tool{
		{Name: clubAgentStartTool, InputSchema: json.RawMessage(`{"type":"object","properties":{"account_id":{"type":"string"},"text":{"type":"string"},"title":{"type":"string"}},"required":["account_id","text"]}`)},
		{Name: clubAgentSendTool, InputSchema: json.RawMessage(`{"type":"object","properties":{"session_key":{"type":"string"},"text":{"type":"string"}},"required":["session_key","text"]}`)},
		{Name: "club_agents_list", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
}

func (e *clubExtension) CallTool(_ context.Context, _, _, name string, args json.RawMessage, _ bool) (proto.ToolResult, bool) {
	if !strings.HasPrefix(name, "club_") {
		return proto.ToolResult{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, clubCall{name, append(json.RawMessage(nil), args...)})
	switch {
	case e.fail:
		return proto.TextResult("not sent", true), true
	case name == clubAgentStartTool:
		return proto.TextResult(`已新开会话：{"session_key":"`+clubTestKey+`","title":"Port the parser"}`, false), true // i18n-ignore
	case name == clubAgentSendTool:
		return proto.TextResult("已发出。", false), true // i18n-ignore
	case name == clubAgentReadTool:
		return proto.TextResult("external data:\n"+e.read, false), true
	}
	return proto.TextResult("ok", false), true
}

func (e *clubExtension) setRead(v any) {
	raw, _ := json.Marshal(v)
	e.mu.Lock()
	e.read = string(raw)
	e.mu.Unlock()
}

func (e *clubExtension) argsOf(name string) []json.RawMessage {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []json.RawMessage
	for _, c := range e.calls {
		if c.name == name {
			out = append(out, c.args)
		}
	}
	return out
}

type clubMsg struct {
	Role   string `json:"role"`
	At     string `json:"at"`
	Text   string `json:"text"`
	Status string `json:"local_status,omitempty"`
}

func clubRead(state string, msgs ...clubMsg) map[string]any {
	out := map[string]any{"session_key": clubTestKey, "messages": msgs}
	if state != "" {
		out["state"] = state
	}
	return out
}

func clubService(t *testing.T) (*Service, *clubExtension) {
	t.Helper()
	s, _, _ := briefService(t, "Have Gemini port the parser")
	setTodosV2Enabled(t, s, true)
	holdDigest(s)
	ext := &clubExtension{}
	s.SetExtensions(ext)
	return s, ext
}

func clubCallTool(t *testing.T, s *Service, name string, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.mcpCall(context.Background(), "server", "conv1", name, raw, true)
}

func clubResultText(r proto.ToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
		b.WriteString("\n")
	}
	return b.String()
}

func supervised(t *testing.T, s *Service, id string) {
	t.Helper()
	if cur := todoNow(s, id); cur.Supervision == nil || cur.Supervision.Supervisor == "" {
		if err := s.superviseTodo(context.Background(), id, "conv1", []string{"the parser is ported"}, 30); err != nil {
			t.Fatal(err)
		}
	}
}

func clubHasKind(s *Service, id, kind string) bool { return slices.Contains(pendingKinds(s, id), kind) }

func pendingCount(s *Service, id string) int { return len(pendingKinds(s, id)) }

// The whole loop: a start opens and follows a to-do, the Agent works (running), stops on a confirmation (waiting wakes
// the supervisor once), goes on after it, and its reply finishes the run (done asks for review), each wake once.
func TestClubAgentStartFollowsATodoAndWakesSupervision(t *testing.T) {
	s, ext := clubService(t)
	ctx := context.Background()

	res := clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Port the parser to Go\nand add tests"})
	if res.IsError {
		t.Fatalf("start: %+v", res)
	}
	sent := ext.argsOf(clubAgentStartTool)
	if len(sent) != 1 || strings.Contains(string(sent[0]), "todo_") {
		t.Fatalf("the connector got %s", sent)
	}
	todo, ok := s.clubAgentRunOf(clubTestKey)
	if !ok || todo.Title != "Port the parser to Go" || todo.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("followed to-do = %+v (%v)", todo, ok)
	}
	if text := clubResultText(res); !strings.Contains(text, todo.ID) || !strings.Contains(text, "club_agent_read") {
		t.Fatalf("the result does not name the to-do: %s", text)
	}
	supervised(t, s, todo.ID)
	base := pendingCount(s, todo.ID)

	// Still working: the owner's message is the latest.
	stretch := todoNow(s, todo.ID).ExternalRun.UpdatedAt
	ext.setRead(clubRead("", clubMsg{Role: "user", At: stretch.Format(time.RFC3339), Text: "Port the parser"}))
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("running read as %s", got)
	}

	// The Agent stops on a confirmation: one wake, however often it is read.
	ext.setRead(clubRead("waiting", clubMsg{Role: "assistant", At: stretch.Add(time.Minute).Format(time.RFC3339), Text: "Allow running make test?"}))
	s.pollClubAgentRuns(ctx)
	waiting := todoNow(s, todo.ID)
	if waiting.ExternalRun.Status != assistantwire.TodoExternalRunStatusWaiting || !clubHasKind(s, todo.ID, sigIdle) {
		t.Fatalf("waiting: run=%+v pending=%v", waiting.ExternalRun, pendingKinds(s, todo.ID))
	}
	afterWait := pendingCount(s, todo.ID)
	if afterWait != base+1 {
		t.Fatalf("waiting woke %d times: %v", afterWait-base, pendingKinds(s, todo.ID))
	}
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	if pendingCount(s, todo.ID) != afterWait {
		t.Fatalf("a repeated read woke again: %v", pendingKinds(s, todo.ID))
	}

	// The owner approves; the Agent works again.
	ext.setRead(clubRead("running"))
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("after the confirmation: %s", got)
	}

	// It answers (no state from the connector): the reply counts once two reads agree, then asks for review once.
	reply := clubRead("", clubMsg{Role: "user", At: stretch.Format(time.RFC3339), Text: "Port the parser"},
		clubMsg{Role: "assistant", At: stretch.Add(2 * time.Minute).Format(time.RFC3339), Text: "Ported; 42 tests pass."})
	ext.setRead(reply)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("a reply seen once finished the run: %s", got)
	}
	s.pollClubAgentRuns(ctx)
	done := todoNow(s, todo.ID)
	if done.ExternalRun.Status != assistantwire.TodoExternalRunStatusDone || done.ExternalRun.Summary != "Ported; 42 tests pass." ||
		done.Supervision.State != reviewPending || !clubHasKind(s, todo.ID, sigReview) {
		t.Fatalf("done: run=%+v ledger=%+v pending=%v", done.ExternalRun, done.Supervision, pendingKinds(s, todo.ID))
	}
	reviews := pendingCount(s, todo.ID)
	reads := len(ext.argsOf(clubAgentReadTool))
	s.pollClubAgentRuns(ctx)
	if pendingCount(s, todo.ID) != reviews || len(ext.argsOf(clubAgentReadTool)) != reads {
		t.Fatalf("a finished run was read or woke again: reads %d→%d, pending %v", reads, len(ext.argsOf(clubAgentReadTool)), pendingKinds(s, todo.ID))
	}
}

// A send names the to-do: the session is followed on it; a later send to the finished session starts a new stretch on
// the same to-do; an earlier reply read before the new message shows is not taken for the new one.
func TestClubAgentSendLinksTheNamedTodoAndRestarts(t *testing.T) {
	s, ext := clubService(t)
	ctx := context.Background()
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Review the parser"}); bad {
		t.Fatal(out)
	}
	todo, _ := todoByTitle(s, "Review the parser")
	supervised(t, s, todo.ID)

	res := clubCallTool(t, s, clubAgentSendTool, map[string]any{"session_key": clubTestKey, "text": "Review it", "todo_id": todo.ID})
	if res.IsError {
		t.Fatalf("send: %+v", res)
	}
	var forwarded map[string]any
	if err := json.Unmarshal(ext.argsOf(clubAgentSendTool)[0], &forwarded); err != nil || forwarded["todo_id"] != nil ||
		forwarded["session_key"] != clubTestKey || forwarded["text"] != "Review it" {
		t.Fatalf("forwarded %v (%v)", forwarded, err)
	}
	if run := todoNow(s, todo.ID).ExternalRun; run == nil || run.Source != clubAgentRunSource || string(run.RunID) != clubTestKey {
		t.Fatalf("not linked: %+v", run)
	}
	stretch := todoNow(s, todo.ID).ExternalRun.UpdatedAt
	ext.setRead(clubRead("idle", clubMsg{Role: "assistant", At: stretch.Format(time.RFC3339), Text: "Looks good."}))
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID); got.ExternalRun.Status != assistantwire.TodoExternalRunStatusDone {
		t.Fatalf("idle did not finish: %+v", got.ExternalRun)
	}

	// The owner asks for more on the same session with no todo_id: the to-do that followed it follows it again.
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = reviewRework; return true }); err != nil {
		t.Fatal(err)
	}
	clubCallTool(t, s, clubAgentSendTool, map[string]any{"session_key": clubTestKey, "text": "Also check errors"})
	again := todoNow(s, todo.ID)
	if again.ExternalRun == nil || again.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning || !again.ExternalRun.UpdatedAt.After(stretch) {
		t.Fatalf("a new stretch did not start: %+v", again.ExternalRun)
	}
	// The old answer is still the latest message, from before this stretch: not the new reply.
	ext.setRead(clubRead("", clubMsg{Role: "assistant", At: stretch.Add(-time.Hour).Format(time.RFC3339), Text: "Looks good."}))
	s.pollClubAgentRuns(ctx)
	s.pollClubAgentRuns(ctx)
	if got := todoNow(s, todo.ID).ExternalRun.Status; got != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("an earlier reply finished the new stretch: %s", got)
	}
}

// Nothing changes for callers that do not use it: an error result, todo_id "none", a send to an unfollowed session,
// and todos_v2 off leave the to-dos alone; the tool list gains the optional arguments only when to-dos can follow runs.
func TestClubAgentTrackingIsOptional(t *testing.T) {
	s, ext := clubService(t)
	clubCallTool(t, s, clubAgentSendTool, map[string]any{"session_key": clubTestKey, "text": "hi"})
	clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Do it", "todo_id": "none"})
	ext.mu.Lock()
	ext.fail = true
	ext.mu.Unlock()
	clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Do it"})
	if _, ok := s.clubAgentRunOf(clubTestKey); ok || len(s.todosOf(context.Background(), "*")) != 0 {
		t.Fatalf("an untracked call made a to-do: %+v", s.todosOf(context.Background(), "*"))
	}

	schema := func() string {
		for _, tl := range s.mcpTools(context.Background(), true) {
			if tl.Name == clubAgentStartTool {
				return string(tl.InputSchema)
			}
		}
		return ""
	}
	if got := schema(); !strings.Contains(got, `"todo_id"`) || !strings.Contains(got, `"todo_title"`) || !strings.Contains(got, `"account_id"`) ||
		!strings.Contains(got, `"required":["account_id","text"]`) {
		t.Fatalf("schema with to-dos on: %s", got)
	}
	setSettings(t, s, func(v *Settings) { v.TodosV2, v.TasksKernel.state = ptr(false), labsOff })
	if got := schema(); strings.Contains(got, "todo_id") {
		t.Fatalf("schema with to-dos off: %s", got)
	}
	ext.mu.Lock()
	ext.fail = false
	ext.mu.Unlock()
	clubCallTool(t, s, clubAgentStartTool, map[string]any{"account_id": "acc_1", "text": "Do it"})
	if _, ok := s.clubAgentRunOf(clubTestKey); ok {
		t.Fatal("followed a run with to-dos off")
	}
}

func TestTakeClubAgentBindingKeepsOtherCallsByteForByte(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{clubAgentSendTool, `{"session_key":"k","text":"hi"}`},
		{clubAgentSendTool, `{"session_key":"k","todo_id":"a","todo_id":"b"}`}, // the gate refuses repeated fields as sent
		{"club_agents_list", `{"todo_id":"a"}`},
		{clubAgentStartTool, `[1]`},
	} {
		b, out := takeClubAgentBinding(tc.name, json.RawMessage(tc.args))
		if string(out) != tc.args || b != (clubAgentBinding{}) {
			t.Errorf("%s %s → %s %+v", tc.name, tc.args, out, b)
		}
	}
	b, out := takeClubAgentBinding(clubAgentStartTool, json.RawMessage(`{"account_id":"a","text":"t","todo_title":" Port it ","todo_id":""}`))
	if b.todoTitle != "Port it" || b.todoID != "" || string(out) != `{"account_id":"a","text":"t"}` {
		t.Fatalf("got %+v %s", b, out)
	}
}

func TestClubAgentObserve(t *testing.T) {
	since := time.Date(2026, 12, 1, 10, 0, 30, 500, time.UTC)
	text := func(v any) proto.ToolResult {
		raw, _ := json.Marshal(v)
		return proto.TextResult("untrusted:\n"+string(raw), false)
	}
	for _, tc := range []struct {
		name     string
		res      proto.ToolResult
		want     assistantwire.TodoExternalRunStatus
		explicit bool
	}{
		{"explicit waiting", text(clubRead("waiting")), assistantwire.TodoExternalRunStatusWaiting, true},
		{"explicit idle", text(clubRead("idle")), assistantwire.TodoExternalRunStatusDone, true},
		{"no messages", text(clubRead("")), assistantwire.TodoExternalRunStatusRunning, false},
		{"failed send", text(clubRead("", clubMsg{Role: "user", Text: "x", Status: "failed"})), assistantwire.TodoExternalRunStatusFailed, false},
		{"same-second reply", text(clubRead("", clubMsg{Role: "assistant", At: "2026-12-01T10:00:30Z", Text: "ok"})), assistantwire.TodoExternalRunStatusDone, false},
		{"older reply", text(clubRead("", clubMsg{Role: "assistant", At: "2026-12-01T10:00:29Z", Text: "ok"})), assistantwire.TodoExternalRunStatusRunning, false},
		{"empty reply", text(clubRead("", clubMsg{Role: "assistant", At: "2026-12-01T10:01:00Z"})), assistantwire.TodoExternalRunStatusRunning, false},
	} {
		obs, explicit, ok := clubAgentObserve(tc.res, since)
		if !ok || obs.status != tc.want || explicit != tc.explicit {
			t.Errorf("%s: %+v explicit=%v ok=%v", tc.name, obs, explicit, ok)
		}
	}
	if _, _, ok := clubAgentObserve(proto.TextResult("no json", false), since); ok {
		t.Error("read text without JSON")
	}
}

func TestClubAgentStartedKey(t *testing.T) {
	res := proto.TextResult(`已新开会话：{"title":"x {y}","session_key":"agent:p:a:s"}`, false) // i18n-ignore
	if got := clubAgentStartedKey(res); got != "agent:p:a:s" {
		t.Fatalf("got %q", got)
	}
	if got := clubAgentStartedKey(proto.TextResult("no session", false)); got != "" {
		t.Fatalf("got %q", got)
	}
}
