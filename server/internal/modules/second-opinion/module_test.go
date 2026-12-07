package secondopinion_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	secondopinion "github.com/nwverse/persona/server/internal/modules/second-opinion"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakePort struct {
	available bool
	status    modapi.SecondOpinionStatus
	policy    modapi.SecondOpinionPolicy
	reviewFn  func(context.Context, modapi.SecondOpinionCaller, modapi.SecondOpinionRequest) (modapi.SecondOpinionResponse, error)
}

func (f *fakePort) Available(context.Context) bool { return f.available }

func (f *fakePort) Status(context.Context) (modapi.SecondOpinionStatus, error) {
	return f.status, nil
}

func (f *fakePort) Policy(context.Context) (modapi.SecondOpinionPolicy, error) {
	return f.policy, nil
}

func (f *fakePort) UpdatePolicy(_ context.Context, p modapi.SecondOpinionPolicy) (modapi.SecondOpinionPolicy, error) {
	f.policy = p
	return p, nil
}

func (f *fakePort) Review(ctx context.Context, caller modapi.SecondOpinionCaller, req modapi.SecondOpinionRequest) (modapi.SecondOpinionResponse, error) {
	return f.reviewFn(ctx, caller, req)
}

type fakeHost struct {
	port   modapi.SecondOpinionPort
	mux    *http.ServeMux
	routes map[string]http.HandlerFunc
	tools  map[string]modapi.MCPTool
}

func newFakeHost(port modapi.SecondOpinionPort) *fakeHost {
	return &fakeHost{
		port:   port,
		mux:    http.NewServeMux(),
		routes: map[string]http.HandlerFunc{},
		tools:  map[string]modapi.MCPTool{},
	}
}

func (h *fakeHost) Logf(string, ...any)                                        {}
func (h *fakeHost) AddSetting(modapi.Setting) error                            { return nil }
func (h *fakeHost) AddScheduleFacts(modapi.ScheduleFacts) error                { return nil }
func (h *fakeHost) AddBackgroundJob(string, func(context.Context) error) error { return nil }
func (h *fakeHost) Tasks() modapi.TaskPort                                     { return nil }
func (h *fakeHost) Todos() modapi.TodoPort                                     { return nil }
func (h *fakeHost) WebPublish() modapi.WebPublishPort                          { return nil }
func (h *fakeHost) Inbox() modapi.InboxPort                                    { return nil }
func (h *fakeHost) Later() modapi.LaterPort                                    { return nil }
func (h *fakeHost) Schedule() modapi.SchedulePort                              { return nil }
func (h *fakeHost) Feed() modapi.FeedPort                                      { return nil }
func (h *fakeHost) Delivery() modapi.DeliveryPort                              { return nil }
func (h *fakeHost) DayRecap() modapi.DayRecapPort                              { return nil }
func (h *fakeHost) Prompts() modapi.PromptPort                                 { return nil }
func (h *fakeHost) WeeklyReview() modapi.WeeklyReviewPort                      { return nil }
func (h *fakeHost) OwnerUtterances() modapi.OwnerUtterancePort                 { return nil }
func (h *fakeHost) SecondOpinion() modapi.SecondOpinionPort                    { return h.port }
func (h *fakeHost) AddHubRoute(pattern string, fn http.HandlerFunc) error {
	h.routes[pattern] = fn
	h.mux.HandleFunc(pattern, fn)
	return nil
}
func (h *fakeHost) AddMCPTool(tool modapi.MCPTool) error {
	h.tools[tool.Name] = tool
	return nil
}

func TestSecondOpinionModuleRoutesRoleAndToolAvailability(t *testing.T) {
	var seenCaller modapi.SecondOpinionCaller
	var seenReq modapi.SecondOpinionRequest
	port := &fakePort{
		available: false,
		status:    modapi.SecondOpinionStatus{Configured: false, DailyLimit: 10},
		policy:    modapi.SecondOpinionPolicy{DailyLimit: 10, ProviderRepoAllowlist: map[string][]string{}},
		reviewFn: func(_ context.Context, c modapi.SecondOpinionCaller, req modapi.SecondOpinionRequest) (modapi.SecondOpinionResponse, error) {
			seenCaller, seenReq = c, req
			return modapi.SecondOpinionResponse{
				OpinionID:      "so_1",
				Kind:           req.Kind,
				PlanID:         req.PlanID,
				Outcome:        modapi.SecondOpinionNoBlockingFound,
				Summary:        "No blocking issues found.",
				Findings:       []modapi.SecondOpinionFinding{},
				UncoveredScope: []string{"Runtime execution not verified."},
				ContentHash:    "sha256:" + strings.Repeat("a", 64),
				AdvisoryOnly:   true,
				Quota:          modapi.SecondOpinionQuota{DirectionID: "dir-1", Used: 1, Limit: 10, ResetsAt: time.Now().Add(time.Hour)},
			}, nil
		},
	}

	var mod secondopinion.Module
	info := mod.Info()
	if info.ID != "second-opinion" || info.Feature != "module.second-opinion" {
		t.Fatalf("unexpected info: %+v", info)
	}
	h := newFakeHost(port)
	if err := mod.Register(h); err != nil {
		t.Fatalf("Register: %v", err)
	}

	tool, ok := h.tools[modapi.SecondOpinionToolName]
	if !ok || tool.Available == nil {
		t.Fatalf("missing tool or Available gate: %+v", h.tools)
	}
	if tool.Available(t.Context()) {
		t.Fatal("tool must be unavailable when review.plan is unconfigured")
	}
	port.available = true
	if !tool.Available(t.Context()) {
		t.Fatal("tool must be available once review.plan is configured")
	}

	// Read-only role rejected on POST review and PUT policy.
	req := httptest.NewRequest(http.MethodPost, assistantwire.SecondOpinionPath+"/review", strings.NewReader(`{"kind":"plan","plan_id":"p1"}`))
	req.Header.Set(assistantwire.RoleHeader, "readonly")
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("readonly POST review = %d, want 403", w.Code)
	}

	req = httptest.NewRequest(http.MethodPut, assistantwire.SecondOpinionPath+"/policy", strings.NewReader(`{"daily_limit":20}`))
	req.Header.Set(assistantwire.RoleHeader, "readonly")
	w = httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("readonly PUT policy = %d, want 403", w.Code)
	}

	// HTTP review strictly refuses context_files with worktree_required before reaching port.
	req = httptest.NewRequest(http.MethodPost, assistantwire.SecondOpinionPath+"/review", strings.NewReader(`{"kind":"plan","plan_id":"p1","context_files":["README.md"]}`))
	req.Header.Set(assistantwire.RoleHeader, "full")
	w = httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), string(modapi.SecondOpinionErrWorktreeRequired)) {
		t.Fatalf("HTTP context_files = %d %s, want 400 worktree_required", w.Code, w.Body.String())
	}

	// Valid HTTP review reaches port with FromHTTP=true.
	req = httptest.NewRequest(http.MethodPost, assistantwire.SecondOpinionPath+"/review", strings.NewReader(`{"kind":"plan","plan_id":"p1"}`))
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set("Accept-Language", "zh-Hans")
	w = httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid POST review = %d %s", w.Code, w.Body.String())
	}
	if !seenCaller.FromHTTP || seenReq.PlanID != "p1" || seenReq.Lang != "zh-Hans" {
		t.Fatalf("unexpected port call: caller=%+v req=%+v", seenCaller, seenReq)
	}

	// MCP tool call passes machine/session and FromHTTP=false.
	out, err := tool.Run(t.Context(), modapi.ToolCall{
		Machine: wireids.MachineID("m1"),
		Session: wireids.SessionID("s1"),
		Args:    modapi.ToolArgs(`{"kind":"plan","plan_id":"p2","context_files":["a.go"]}`),
	})
	if err != nil {
		t.Fatalf("tool.Run: %v", err)
	}
	var resp modapi.SecondOpinionResponse
	if err := json.Unmarshal([]byte(out.Text), &resp); err != nil || !resp.AdvisoryOnly || resp.Outcome != modapi.SecondOpinionNoBlockingFound {
		t.Fatalf("unexpected tool output: %s (%v)", out.Text, err)
	}
	if seenCaller.FromHTTP || seenCaller.MachineID != "m1" || seenCaller.SessionID != "s1" {
		t.Fatalf("unexpected MCP caller: %+v", seenCaller)
	}

	// MCP tool strictly rejects draft_tasks and lang via DisallowUnknownFields.
	for _, badArgs := range []string{
		`{"kind":"plan","plan_id":"p2","draft_tasks":[{"title":"Forged"}]}`,
		`{"kind":"plan","plan_id":"p2","lang":"en"}`,
	} {
		if _, err := tool.Run(t.Context(), modapi.ToolCall{
			Machine: wireids.MachineID("m1"),
			Session: wireids.SessionID("s1"),
			Args:    modapi.ToolArgs(badArgs),
		}); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
			t.Fatalf("MCP args %s err = %v, want invalid arguments", badArgs, err)
		}
	}
}
