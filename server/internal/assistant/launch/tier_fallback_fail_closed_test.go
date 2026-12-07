package launch_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type tierPlanStore struct {
	*platformtest.MemStore
	planMu sync.Mutex
	plans  map[string]db.TaskPlanRow
	feed   []db.FeedRow
}

func (s *tierPlanStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	if s.plans == nil {
		s.plans = map[string]db.TaskPlanRow{}
	}
	s.plans[row.ID] = row
	return nil
}

func (s *tierPlanStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	row, ok := s.plans[id]
	if !ok {
		return nil, nil
	}
	cp := row
	return &cp, nil
}

func (s *tierPlanStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if row, ok := s.plans[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *tierPlanStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range s.plans {
		if conv == "" || row.Conversation == conv {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *tierPlanStore) UpdateTaskPlan(_ context.Context, id, fromState, toState string, tasks json.RawMessage, now time.Time) (bool, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	row, ok := s.plans[id]
	if !ok || (fromState != "" && row.State != fromState) {
		return false, nil
	}
	if toState != "" {
		row.State = toState
	}
	if len(tasks) > 0 {
		row.Tasks = append(json.RawMessage(nil), tasks...)
	}
	row.UpdatedAt = now
	s.plans[id] = row
	return true, nil
}

func (s *tierPlanStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	s.feed = append(s.feed, row)
	return nil
}

func (s *tierPlanStore) Feed(_ context.Context, conv string, after time.Time, limit int) ([]db.FeedRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	var out []db.FeedRow
	for _, row := range s.feed {
		if (conv == "" || row.Conversation == conv) && (after.IsZero() || row.At.After(after)) {
			out = append(out, row)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (s *tierPlanStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	for _, row := range s.feed {
		if row.ID == id {
			cp := row
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *tierPlanStore) MarkFeedSent(_ context.Context, _, _ string, _ time.Time, _ json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *tierPlanStore) FeedByRef(_ context.Context, _ string, _ []string, _ int) ([]db.FeedRow, error) {
	return nil, nil
}

type tierFailClosedHub struct {
	mu           sync.Mutex
	launchers    []proto.Launcher
	checkErrors  map[string]string
	starts       []map[string]any
	startCounter int
}

func (h *tierFailClosedHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Assistant: assistant.Placement{MachineID: "box"}}, nil
}

func (h *tierFailClosedHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.RawMessage(`{"devices":[{"id":"box","name":"Box","home":"/home/me","online":true,"reachable":true,"claude_version":"2.1.300"}]}`), nil
	case assistant.DeviceLaunchersList:
		var env []proto.LauncherEnvelope
		for _, l := range h.launchers {
			env = append(env, proto.LauncherEnvelope(l))
		}
		raw, _ := json.Marshal(map[string]any{"launchers": env})
		return raw, nil
	case "launcher.check":
		var p struct {
			Launcher string `json:"launcher"`
		}
		_ = json.Unmarshal(call.Params, &p)
		if errText := h.checkErrors[p.Launcher]; errText != "" {
			raw, _ := json.Marshal(proto.LauncherCheck{Error: errText})
			return raw, nil
		}
		raw, _ := json.Marshal(proto.LauncherCheck{OK: true})
		return raw, nil
	case assistant.DeviceSessionStart:
		var params map[string]any
		_ = json.Unmarshal(call.Params, &params)
		h.starts = append(h.starts, params)
		h.startCounter++
		raw, _ := json.Marshal(map[string]any{
			"session": proto.Session{
				SessionID: "sess-tier-" + string(rune('a'+h.startCounter)),
				Launcher:  stringField(params, "launcher"),
			},
		})
		return raw, nil
	case "fs.stat":
		return json.RawMessage(`{"exists":true,"is_dir":true}`), nil
	case assistant.DeviceSessionsList:
		return json.RawMessage(`{"sessions":[]}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*tierFailClosedHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*tierFailClosedHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*tierFailClosedHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*tierFailClosedHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*tierFailClosedHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*tierFailClosedHub) Tell(string, any) error                                   { return nil }
func (*tierFailClosedHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *tierFailClosedHub) started() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]map[string]any, len(h.starts))
	copy(out, h.starts)
	return out
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func newTierFailClosedService(t *testing.T, checkErrors map[string]string, unhealthyLaunchers []string, defaultLauncher string) (*assistant.Service, *tierFailClosedHub) {
	t.Helper()
	ctx := t.Context()
	store := &tierPlanStore{MemStore: &platformtest.MemStore{}}
	now := time.Now().UTC()

	// Seed active model profile with a single-candidate strict tier and an ordered multi-candidate strict tier.
	if err := store.PutSetting(ctx, models.ModelProfilesKey, map[string]any{
		"profiles": []models.ModelProfile{{
			ID:   "strict-prof",
			Name: "Strict Profile",
			Tiers: map[string]models.ModelTier{
				"strict-only": {
					Launcher:    "strict-a",
					Model:       "gpt-6.2-sol",
					Description: "Single-candidate strict review tier",
				},
				"strict-multi": {
					Launcher:        "strict-a",
					Model:           "gpt-6.2-sol",
					Description:     "Ordered multi-candidate strict tier",
					CandidatePolicy: models.CandidatePolicyOrdered,
					Candidates: []models.TierCandidate{
						{Launcher: "strict-a", Model: "gpt-6.2-sol"},
						{Launcher: "strict-b", Model: "gpt-6.2-sol"},
					},
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, models.ModelProfileStateKey, map[string]any{"active": "strict-prof"}); err != nil {
		t.Fatal(err)
	}
	if defaultLauncher != "" {
		if err := store.PutSetting(ctx, "model_config.agent.new", models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher." + defaultLauncher},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(unhealthyLaunchers) > 0 {
		recs := make([]models.LauncherHealth, 0, len(unhealthyLaunchers))
		for _, name := range unhealthyLaunchers {
			recs = append(recs, models.LauncherHealth{
				Machine:   "box",
				Launcher:  name,
				Agent:     "codex",
				State:     models.HealthFailing,
				Kind:      models.ErrKindAuth,
				Error:     "401 invalid API key",
				Source:    models.HealthSourceCheck,
				CheckedAt: now,
			})
		}
		if err := store.PutSetting(ctx, models.LaunchersHealthKey, models.HealthStore{Records: recs}); err != nil {
			t.Fatal(err)
		}
	}

	hub := &tierFailClosedHub{
		launchers: []proto.Launcher{
			{Name: "strict-a", Agent: "codex", Source: "zshrc"},
			{Name: "strict-b", Agent: "codex", Source: "zshrc"},
			{Name: "claude", Agent: "claude", Source: "builtin"},
		},
		checkErrors: checkErrors,
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
	})
	return svc, hub
}

var planIDPattern = regexp.MustCompile(`plan_[0-9a-f]+`)

func httpJSON(t *testing.T, svc *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func planAndStart(t *testing.T, svc *assistant.Service, task map[string]any) (string, assistant.TaskPlan) {
	t.Helper()
	if _, ok := task["role"]; !ok {
		task["role"] = "worker"
	}
	if _, ok := task["goal"]; !ok {
		task["goal"] = "Deliver the verified result"
	}
	if _, ok := task["done_when"]; !ok {
		task["done_when"] = []string{"Verified result recorded"}
	}
	rawArgs, err := json.Marshal(map[string]any{"tasks": []any{task}})
	if err != nil {
		t.Fatal(err)
	}
	res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "box",
		SessionID: "conv-main",
		Name:      "task_plan",
		Arguments: rawArgs,
	})
	if res.IsError {
		t.Fatalf("task_plan returned error: %+v", res.Content)
	}
	var text strings.Builder
	for _, b := range res.Content {
		text.WriteString(b.Text)
	}
	planID := planIDPattern.FindString(text.String())
	if planID == "" {
		t.Fatalf("task_plan output missing plan id: %s", text.String())
	}
	startResp := httpJSON(t, svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/start", `{}`)
	if startResp.Code != http.StatusOK {
		t.Fatalf("start plan %s: status %d body %s", planID, startResp.Code, startResp.Body.String())
	}
	var started assistant.TaskPlan
	if err := json.Unmarshal(startResp.Body.Bytes(), &started); err != nil {
		t.Fatalf("decode started plan: %v", err)
	}
	return planID, started
}

func waitForPlan(t *testing.T, svc *assistant.Service, planID string, cond func(assistant.TaskPlan) bool) assistant.TaskPlan {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		resp := httpJSON(t, svc, http.MethodGet, "/api/v1/task-plans/"+planID, "")
		if resp.Code == http.StatusOK {
			var wrap struct {
				Plan assistant.TaskPlan `json:"plan"`
			}
			if json.Unmarshal(resp.Body.Bytes(), &wrap) == nil && cond(wrap.Plan) {
				return wrap.Plan
			}
		}
		select {
		case <-deadline.C:
			resp := httpJSON(t, svc, http.MethodGet, "/api/v1/task-plans/"+planID, "")
			t.Fatalf("timed out waiting for plan %s: status=%d body=%s", planID, resp.Code, resp.Body.String())
			return assistant.TaskPlan{}
		case <-ticker.C:
		}
	}
}

func TestTaskPlanExplicitTierFailClosedWhenUnhealthy(t *testing.T) {
	t.Run("explicit single-candidate tier unhealthy fails closed without clearing tier or mutating permission", func(t *testing.T) {
		for _, policy := range []string{"fixed", "flexible"} {
			t.Run("policy_"+policy, func(t *testing.T) {
				svc, hub := newTierFailClosedService(t,
					map[string]string{"strict-a": "401 invalid API key"},
					[]string{"strict-a"},
					"claude",
				)
				planID, _ := planAndStart(t, svc, map[string]any{
					"title":          "Strict review",
					"prompt":         "Audit the change",
					"machine":        "box",
					"machine_policy": policy,
					"cwd":            "/work",
					"tier":           "strict-only",
					"permission":     "plan",
					"capability":     "readonly",
					"readonly":       true,
					"why":            "strict audit",
				})
				p := waitForPlan(t, svc, planID, func(p assistant.TaskPlan) bool {
					return len(p.Tasks) == 1 && p.Tasks[0].Error != ""
				})
				if got := hub.started(); len(got) != 0 {
					t.Fatalf("unhealthy single-candidate tier escaped to fallback launcher: starts=%+v", got)
				}
				task := p.Tasks[0]
				if task.Tier != "strict-only" {
					t.Fatalf("task.Tier = %q, want strict-only preserved", task.Tier)
				}
				if task.Launcher != "" {
					t.Fatalf("task.Launcher = %q, want empty (tier-owned)", task.Launcher)
				}
				if task.Permission != "plan" || task.Capability != "readonly" {
					t.Fatalf("task authority mutated: permission=%q capability=%q, want plan/readonly", task.Permission, task.Capability)
				}
				if strings.Contains(task.Why, "Skipped unhealthy") || strings.Contains(task.Why, "claude") {
					t.Fatalf("task.Why unexpectedly recorded unhealthy fallback: %q", task.Why)
				}
				if !strings.Contains(task.Error, "strict-a") {
					t.Fatalf("task.Error = %q, want strict-a failure detail", task.Error)
				}
			})
		}
	})

	t.Run("explicit multi-candidate tier falls back strictly inside preset in order", func(t *testing.T) {
		svc, hub := newTierFailClosedService(t,
			map[string]string{"strict-a": "401 invalid API key"},
			[]string{"strict-a"},
			"claude",
		)
		planID, _ := planAndStart(t, svc, map[string]any{
			"title":      "Multi-candidate ordered audit",
			"prompt":     "Audit with ordered tier",
			"machine":    "box",
			"cwd":        "/work",
			"tier":       "strict-multi",
			"permission": "plan",
			"capability": "readonly",
			"readonly":   true,
			"why":        "ordered audit",
		})
		p := waitForPlan(t, svc, planID, func(p assistant.TaskPlan) bool {
			return len(hub.started()) == 1 && len(p.Tasks) == 1 && p.Tasks[0].TodoID != ""
		})
		starts := hub.started()
		if len(starts) != 1 || stringField(starts[0], "launcher") != "strict-b" {
			t.Fatalf("started = %+v, want strict-b (second candidate inside tier)", starts)
		}
		task := p.Tasks[0]
		if task.Tier != "strict-multi" || task.Permission != "plan" || task.Capability != "readonly" {
			t.Fatalf("task fields altered: tier=%q perm=%q cap=%q", task.Tier, task.Permission, task.Capability)
		}
		if strings.Contains(task.Why, "Skipped unhealthy") || strings.Contains(task.Why, "claude") {
			t.Fatalf("task.Why unexpectedly mentioned outside fallback: %q", task.Why)
		}
	})

	t.Run("explicit multi-candidate tier fails closed when all preset candidates are unhealthy", func(t *testing.T) {
		svc, hub := newTierFailClosedService(t,
			map[string]string{"strict-a": "401 invalid API key", "strict-b": "401 invalid API key"},
			[]string{"strict-a", "strict-b"},
			"claude",
		)
		planID, _ := planAndStart(t, svc, map[string]any{
			"title":      "All-unhealthy multi-candidate audit",
			"prompt":     "Audit when both tier candidates are down",
			"machine":    "box",
			"cwd":        "/work",
			"tier":       "strict-multi",
			"capability": "readonly",
			"readonly":   true,
			"why":        "strict multi audit",
		})
		p := waitForPlan(t, svc, planID, func(p assistant.TaskPlan) bool {
			return len(p.Tasks) == 1 && p.Tasks[0].Error != ""
		})
		if got := hub.started(); len(got) != 0 {
			t.Fatalf("all-unhealthy multi-candidate tier escaped to outside launcher: starts=%+v", got)
		}
		task := p.Tasks[0]
		if task.Tier != "strict-multi" || task.Launcher != "" || !task.Readonly || task.Capability != "readonly" {
			t.Fatalf("task fields mutated on fail-closed: tier=%q launcher=%q readonly=%v cap=%q", task.Tier, task.Launcher, task.Readonly, task.Capability)
		}
		if strings.Contains(task.Why, "Skipped unhealthy") || strings.Contains(task.Why, "claude") {
			t.Fatalf("task.Why unexpectedly recorded outside fallback: %q", task.Why)
		}
	})

	t.Run("unspecified tier keeps healthy launcher fallback for unhealthy default", func(t *testing.T) {
		svc, hub := newTierFailClosedService(t,
			map[string]string{"strict-a": "401 invalid API key", "strict-b": "401 invalid API key"},
			[]string{"strict-a", "strict-b"},
			"strict-a",
		)
		planID, _ := planAndStart(t, svc, map[string]any{
			"title":   "Default task without tier",
			"prompt":  "Run regular work without tier",
			"machine": "box",
			"cwd":     "/work",
			"why":     "ordinary work",
		})
		p := waitForPlan(t, svc, planID, func(p assistant.TaskPlan) bool {
			return len(hub.started()) == 1 && len(p.Tasks) == 1 && p.Tasks[0].TodoID != ""
		})
		starts := hub.started()
		if len(starts) != 1 || stringField(starts[0], "launcher") != "claude" {
			t.Fatalf("default unhealthy fallback started = %+v, want claude", starts)
		}
		if p.Tasks[0].Resolved == nil || !p.Tasks[0].Resolved.SwappedLauncher() {
			t.Fatalf("expected SwappedLauncher() on unhealthy default fallback, resolved=%+v", p.Tasks[0].Resolved)
		}
		if !strings.Contains(p.Tasks[0].Why, "codex / shell:strict-a") || !strings.Contains(p.Tasks[0].Why, "claude / native:claude") {
			t.Fatalf("expected pair_switched_unhealthy notice in task.Why, got %q", p.Tasks[0].Why)
		}
	})
}
