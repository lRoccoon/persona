package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func recordedTimeoutFailure() *rpc.Error {
	return &rpc.Error{
		Message: "Codex opened in a new tab on the computer, but did not recognise its session within 180 seconds\nError: workspace routing discovery timed out",
		Data:    json.RawMessage(`{"idempotency_recorded":true}`),
	}
}

type autoRetryStore struct {
	*staleAcceptStore
	failUpdate atomic.Bool
	onUpdate   func(s *autoRetryStore, id, expect, next string, tasks json.RawMessage)
}

func newAutoRetryStore() *autoRetryStore {
	return &autoRetryStore{staleAcceptStore: newStaleAcceptStore()}
}

func (s *autoRetryStore) UpdateTaskPlan(ctx context.Context, id, expectState, nextState string, tasks json.RawMessage, at time.Time) (bool, error) {
	if s.onUpdate != nil {
		s.onUpdate(s, id, expectState, nextState, tasks)
	}
	if s.failUpdate.Load() {
		return false, errors.New("simulated plan write failure")
	}
	return s.staleAcceptStore.UpdateTaskPlan(ctx, id, expectState, nextState, tasks, at)
}

type autoRetryHub struct {
	*resumeFakeHub
	mu        sync.Mutex
	onStart   func(h *autoRetryHub, params map[string]any) (string, error)
	launchers map[string][]proto.Launcher
	checks    map[string]proto.LauncherCheck
	nextSeq   int
}

func newAutoRetryHub() *autoRetryHub {
	base := newResumeFakeHub()
	base.devices = []assistant.Device{
		{ID: "server", Name: "server", Home: "/home/me", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/Users/me", Online: true, Reachable: true, StartIdempotency: true},
	}
	base.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/me/.persona/assistant",
	})
	base.setSessions("box")
	base.hello.Agents.LauncherHealth.Enabled = new(true)
	return &autoRetryHub{
		resumeFakeHub: base,
		launchers: map[string][]proto.Launcher{
			"box": {
				{Name: "first", Agent: "claude", Source: "zshrc"},
				{Name: "second", Agent: "claude", Source: "zshrc"},
			},
		},
		checks: map[string]proto.LauncherCheck{},
	}
}

func (h *autoRetryHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case w.DeviceSessionStart:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		h.resumeFakeHub.mu.Lock()
		h.resumeFakeHub.starts = append(h.resumeFakeHub.starts, m)
		h.resumeFakeHub.mu.Unlock()
		h.mu.Lock()
		fn := h.onStart
		h.nextSeq++
		sid := "sess-" + string(rune('a'+h.nextSeq))
		h.mu.Unlock()
		if fn != nil {
			gotSID, err := fn(h, m)
			if err != nil {
				return nil, err
			}
			if gotSID != "" {
				sid = gotSID
			}
		}
		cwd, _ := m["cwd"].(string)
		out, _ := json.Marshal(map[string]any{"session": proto.Session{SessionID: sid, Cwd: cwd, Agent: "claude"}})
		return out, nil
	case w.DeviceLaunchersList:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		h.mu.Lock()
		list := append([]proto.Launcher(nil), h.launchers[p.Device]...)
		h.mu.Unlock()
		if m["source"] == proto.ExternalLauncherSource {
			external := []proto.Launcher{}
			for _, l := range list {
				if proto.IsExternalLauncher(l.Name) {
					external = append(external, l)
				}
			}
			out, _ := json.Marshal(models.LauncherListing{Source: proto.ExternalLauncherSource, Launchers: external})
			return out, nil
		}
		out, _ := json.Marshal(map[string]any{"launchers": list})
		return out, nil
	case models.DeviceLaunchersCatalog:
		return nil, fmt.Errorf("unknown method %s", p.Method)
	case w.DeviceLaunchersModels:
		out, _ := json.Marshal(proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{{ID: "model-one"}}})
		return out, nil
	case w.DeviceLaunchersCheck:
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		name, _ := m["name"].(string)
		h.mu.Lock()
		c, ok := h.checks[p.Device+"/"+name]
		h.mu.Unlock()
		if ok {
			out, _ := json.Marshal(c)
			return out, nil
		}
		out, _ := json.Marshal(proto.LauncherCheck{OK: true, Agent: "claude", Model: "model-one", Answer: "ok"})
		return out, nil
	default:
		return h.resumeFakeHub.DeviceCall(ctx, p)
	}
}

func (h *autoRetryHub) startCalls() []map[string]any {
	h.resumeFakeHub.mu.Lock()
	defer h.resumeFakeHub.mu.Unlock()
	return append([]map[string]any(nil), h.resumeFakeHub.starts...)
}

func newAutoRetryService(t *testing.T, h *autoRetryHub, st *autoRetryStore, backoff []time.Duration) *assistant.Service {
	t.Helper()
	ctx := t.Context()
	if err := st.PutSetting(ctx, models.ModelRecordKey("agent.new"), models.ModelRecord{
		Binding: w.ModelBinding{Provider: "launcher.first", Model: "model-one", Effort: "high"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":          "server",
		"main":                "conv1",
		"collaboration_roles": false,
	}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{
		Hub:            h,
		Store:          func() assistant.Store { return st },
		Logf:           func(string, ...any) {},
		StartAutoRetry: backoff,
	})
	t.Cleanup(s.Close)
	return s
}

func createAndWaitAutoRetryPlan(t *testing.T, s *assistant.Service, st *autoRetryStore, title string) (string, assistant.Todo) {
	t.Helper()
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":     title,
		"role":      "worker",
		"machine":   "box",
		"cwd":       "/Users/me/code/app",
		"why":       "the repository is on box",
		"prompt":    "Run the task.",
		"done_when": []string{"Task finishes"},
	}}})
	planID := cleanupPlanID.FindString(out)
	if err != nil || planID == "" {
		t.Fatalf("task_plan failed: err=%v out=%s", err, out)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, taskPlansPath+planID+"/start", map[string]any{}); code != http.StatusOK {
		t.Fatalf("start plan %s: status=%d body=%s", planID, code, body)
	}
	var settled assistant.Todo
	waitWorkspaceCond(t, "auto-retry task start to settle", func() bool {
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			return false
		}
		var resp struct {
			Todos []assistant.Todo `json:"todos"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return false
		}
		for _, td := range resp.Todos {
			if td.Title == title && (len(td.Agents) == 1 || td.StartError != "") {
				settled = td
				return true
			}
		}
		return false
	})
	// Wait briefly until no task start goroutine is mid-update.
	waitWorkspaceCond(t, "plan persisted", func() bool {
		st.plansMu.Lock()
		_, ok := st.plans[planID]
		st.plansMu.Unlock()
		return ok
	})
	return planID, settled
}

func healthOf(t *testing.T, st *autoRetryStore, machine, launcher string) models.LauncherHealth {
	t.Helper()
	var hs models.HealthStore
	if _, err := st.Setting(t.Context(), models.LaunchersHealthKey, &hs); err != nil {
		t.Fatal(err)
	}
	for _, r := range hs.Records {
		if r.Machine == machine && r.Launcher == launcher {
			return r
		}
	}
	return models.LauncherHealth{}
}

func planStartAttemptKey(t *testing.T, st *autoRetryStore, planID string) proto.StartIdempotencyKey {
	t.Helper()
	st.plansMu.Lock()
	row := st.plans[planID]
	st.plansMu.Unlock()
	var rawTasks []struct {
		StartOpID string `json:"start_op_id"`
	}
	if err := json.Unmarshal(row.Tasks, &rawTasks); err != nil || len(rawTasks) == 0 {
		t.Fatalf("unmarshal plan tasks: %v raw=%s", err, row.Tasks)
	}
	return proto.StartIdempotencyKey(rawTasks[0].StartOpID)
}

// A definite failure the node recorded under its start key is replayed from the node's receipt on every automatic
// retry with that key. The retry must mint a fresh key instead of asking again with the recorded one, and the task
// must still start once the launcher works.
func TestAutoRetryAfterRecordedStartFailureUsesFreshKey(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	var calls atomic.Int32
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		if calls.Add(1) < 3 {
			return "", recorded
		}
		return "sess-ok", nil
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond})
	_, todo := createAndWaitAutoRetryPlan(t, s, st, "retry a recorded refusal")
	if len(todo.Agents) != 1 || todo.StartError != "" {
		t.Fatalf("todo = %+v, want started after retries", todo)
	}
	starts := h.startCalls()
	if len(starts) != 3 {
		t.Fatalf("starts = %d, want 3", len(starts))
	}
	seen := map[proto.StartIdempotencyKey]bool{}
	for i, stCall := range starts {
		key := proto.KeyOfStart(stCall)
		if key == "" {
			t.Fatalf("start %d sent no idempotency key: %v", i, stCall)
		}
		if seen[key] {
			t.Fatalf("start %d reused recorded key %q", i, key)
		}
		seen[key] = true
	}
}

// An uncertain outcome keeps its saved start key so the retry replays the same key and the node can never start a duplicate.
func TestAutoRetryUncertainRecordedOutcomeKeepsSavedKey(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	uncertain := errors.Join(context.DeadlineExceeded, &rpc.Error{
		Message: "deadline exceeded",
		Data:    json.RawMessage(`{"idempotency_recorded":true,"delivered":"unknown"}`),
	})
	var calls atomic.Int32
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		if calls.Add(1) == 1 {
			return "", uncertain
		}
		return "sess-replayed", nil
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	_, todo := createAndWaitAutoRetryPlan(t, s, st, "keep key on uncertain recorded outcome")
	if len(todo.Agents) != 1 || todo.StartError != "" {
		t.Fatalf("todo = %+v, want started on replay", todo)
	}
	starts := h.startCalls()
	if len(starts) != 2 {
		t.Fatalf("starts = %d, want 2", len(starts))
	}
	k1, k2 := proto.KeyOfStart(starts[0]), proto.KeyOfStart(starts[1])
	if k1 == "" || k1 != k2 {
		t.Fatalf("uncertain recorded outcome changed start key: first=%q second=%q", k1, k2)
	}
}

// When the recorded failure cannot be cleared from the plan (the write fails), the automatic retry must stop instead
// of dispatching with the old key.
func TestAutoRetryStopsWhenRecordedAttemptCannotBeCleared(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	var once sync.Once
	h.onStart = func(_ *autoRetryHub, _ map[string]any) (string, error) {
		once.Do(func() { st.failUpdate.Store(true) })
		return "", recorded
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	planID, todo := createAndWaitAutoRetryPlan(t, s, st, "stop when plan clear fails")
	if todo.StartError == "" {
		t.Fatalf("todo = %+v, want a failed start", todo)
	}
	starts := h.startCalls()
	if len(starts) != 1 {
		t.Fatalf("session.start calls = %d, want 1: retry dispatched after clear failed", len(starts))
	}
	if got, want := planStartAttemptKey(t, st, planID), proto.KeyOfStart(starts[0]); got == "" || got != want {
		t.Fatalf("plan lost recorded attempt key: got %q, want %q", got, want)
	}
}

// When the persisted plan holds a different attempt key before clear runs (another try saved one meanwhile), clearing
// must stop automatic retries and leave the plan's newer attempt untouched.
func TestAutoRetryStopsWhenPlanHoldsDifferentAttemptKey(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	newerKey := proto.NewStartIdempotencyKey(time.Now().Add(time.Minute))
	var swapped atomic.Bool
	h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
		if swapped.CompareAndSwap(false, true) {
			oldKey := string(proto.KeyOfStart(m))
			st.plansMu.Lock()
			for id, row := range st.plans {
				if strings.Contains(string(row.Tasks), oldKey) {
					row.Tasks = json.RawMessage(strings.ReplaceAll(string(row.Tasks), oldKey, string(newerKey)))
					st.plans[id] = row
				}
			}
			st.plansMu.Unlock()
		}
		return "", recorded
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	planID, todo := createAndWaitAutoRetryPlan(t, s, st, "leave newer plan attempt alone")
	if todo.StartError == "" {
		t.Fatalf("todo = %+v, want failed start after mismatch stop", todo)
	}
	starts := h.startCalls()
	if len(starts) != 1 {
		t.Fatalf("session.start calls = %d, want 1: retry dispatched despite different plan key", len(starts))
	}
	if got := planStartAttemptKey(t, st, planID); got != newerKey {
		t.Fatalf("plan's newer attempt key was overwritten: got %q, want %q", got, newerKey)
	}
}

// After a recorded failure is cleared, the automatic retry switches to a healthy backup launcher with a fresh key,
// and the primary's old error is not counted against the backup's health.
func TestAutoRetryRecordedFailureSwitchesToBackupWithFreshKey(t *testing.T) {
	st := newAutoRetryStore()
	h := newAutoRetryHub()
	recorded := recordedTimeoutFailure()
	seen := map[proto.StartIdempotencyKey]*rpc.Error{}
	var seenMu sync.Mutex
	h.onStart = func(_ *autoRetryHub, m map[string]any) (string, error) {
		key := proto.KeyOfStart(m)
		seenMu.Lock()
		defer seenMu.Unlock()
		if prev, ok := seen[key]; ok {
			return "", prev // simulate node replaying the recorded error for the same key
		}
		if len(seen) == 0 {
			seen[key] = recorded
			return "", recorded
		}
		return "sess-backup", nil
	}
	s := newAutoRetryService(t, h, st, []time.Duration{time.Millisecond, 2 * time.Millisecond})
	for _, name := range []string{"first", "second"} {
		requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/execution/discovered", map[string]any{
			"machine": "box", "source": "zshrc", "launcher": name, "enabled": true,
		})
	}
	requireCleanupHTTP(t, s, http.MethodPost, "/api/v1/launchers/health/check", map[string]any{
		"machine": "box", "launcher": "second",
	})
	h.mu.Lock()
	h.checks["box/first"] = proto.LauncherCheck{Error: "request timed out after 90s"}
	h.mu.Unlock()
	_, todo := createAndWaitAutoRetryPlan(t, s, st, "switch to healthy backup with fresh key")
	if len(todo.Agents) != 1 || todo.StartError != "" {
		t.Fatalf("todo = %+v, want started on backup launcher", todo)
	}
	starts := h.startCalls()
	if len(starts) != 2 {
		t.Fatalf("session.start calls = %d, want 2 (primary, backup)", len(starts))
	}
	if starts[0]["launcher"] != "first" || starts[1]["launcher"] != "second" {
		t.Fatalf("launchers = %v then %v, want first then second", starts[0]["launcher"], starts[1]["launcher"])
	}
	firstKey, secondKey := proto.KeyOfStart(starts[0]), proto.KeyOfStart(starts[1])
	if firstKey == "" || secondKey == "" || firstKey == secondKey {
		t.Fatalf("keys = %q then %q, want a fresh key for the backup", firstKey, secondKey)
	}
	if r := healthOf(t, st, "box", "first"); r.State != models.HealthFailing || r.Kind != models.ErrKindTimeout {
		t.Fatalf("primary health = %+v, want failing timeout", r)
	}
	if r := healthOf(t, st, "box", "second"); r.State != models.HealthOK || r.Kind != "" || r.Failing() {
		t.Fatalf("primary's old error tainted backup launcher health: %+v", r)
	}
}

var _ assistant.Store = (*autoRetryStore)(nil)
var _ db.TaskPlanRow
