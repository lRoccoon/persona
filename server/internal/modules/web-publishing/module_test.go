package webpublishing_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	webpublishing "github.com/nwverse/persona/server/internal/modules/web-publishing"
	"github.com/nwverse/persona/server/internal/wireids"
)

type stubWebPublishPort struct {
	available  bool
	lastCaller modapi.WebPublishCaller
	lastReq    modapi.WebPublishRequest
	res        modapi.WebPublishResult
	err        error
}

func (s *stubWebPublishPort) Available(context.Context) bool { return s.available }
func (s *stubWebPublishPort) CanDraft(context.Context, modapi.WebPublishCaller) bool {
	return s.available
}
func (s *stubWebPublishPort) Execute(_ context.Context, caller modapi.WebPublishCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	s.lastCaller = caller
	s.lastReq = req
	return s.res, s.err
}
func (s *stubWebPublishPort) OnDraftSettled(assistantwire.ArtifactDraftSettledEvent) {}

type fakeHost struct {
	port  modapi.WebPublishPort
	tools map[string]modapi.MCPTool
}

func (h *fakeHost) Logf(string, ...any)                                        {}
func (h *fakeHost) AddSetting(modapi.Setting) error                            { return nil }
func (h *fakeHost) AddScheduleFacts(modapi.ScheduleFacts) error                { return nil }
func (h *fakeHost) AddHubRoute(string, http.HandlerFunc) error                 { return nil }
func (h *fakeHost) AddBackgroundJob(string, func(context.Context) error) error { return nil }
func (h *fakeHost) AddMCPTool(t modapi.MCPTool) error {
	if h.tools == nil {
		h.tools = map[string]modapi.MCPTool{}
	}
	h.tools[t.Name] = t
	return nil
}
func (h *fakeHost) Tasks() modapi.TaskPort                     { return nil }
func (h *fakeHost) Todos() modapi.TodoPort                     { return nil }
func (h *fakeHost) Inbox() modapi.InboxPort                    { return nil }
func (h *fakeHost) Later() modapi.LaterPort                    { return nil }
func (h *fakeHost) Schedule() modapi.SchedulePort              { return nil }
func (h *fakeHost) Feed() modapi.FeedPort                      { return nil }
func (h *fakeHost) Delivery() modapi.DeliveryPort              { return nil }
func (h *fakeHost) DayRecap() modapi.DayRecapPort              { return nil }
func (h *fakeHost) Prompts() modapi.PromptPort                 { return nil }
func (h *fakeHost) WeeklyReview() modapi.WeeklyReviewPort      { return nil }
func (h *fakeHost) OwnerUtterances() modapi.OwnerUtterancePort { return nil }
func (h *fakeHost) SecondOpinion() modapi.SecondOpinionPort    { return nil }
func (h *fakeHost) WebPublish() modapi.WebPublishPort          { return h.port }

func TestModuleManifestRegistrationAndStrictToolDecode(t *testing.T) {
	info := (webpublishing.Module{}).Info()
	if info.ID != "web-publishing" || info.Feature != "module.web-publishing" {
		t.Fatalf("unexpected manifest info: %+v", info)
	}
	if len(info.MCPTools) != 1 || info.MCPTools[0] != modapi.WebPublishToolName {
		t.Fatalf("unexpected mcp_tools: %+v", info.MCPTools)
	}

	port := &stubWebPublishPort{
		available: true,
		res: modapi.WebPublishResult{
			Status:     modapi.WebPublishOutcomePublished,
			ArtifactID: "art_1",
			Version:    1,
			URL:        "https://pages.example.com/s/tok1/",
		},
	}
	host := &fakeHost{port: port}
	if err := (webpublishing.Module{}).Register(host); err != nil {
		t.Fatalf("Register: %v", err)
	}
	tool, ok := host.tools[modapi.WebPublishToolName]
	if !ok {
		t.Fatal("web_publish tool not registered")
	}
	if tool.Available == nil || !tool.Available(context.Background()) {
		t.Fatal("expected tool.Available == true when port available")
	}

	// Strict unknown field rejection.
	if _, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: wireids.MachineID("m1"),
		Session: wireids.SessionID("c1"),
		Args:    modapi.ToolArgs(`{"html":"<p>hi</p>","auto_approve":true}`),
	}); err == nil {
		t.Fatal("expected unknown field auto_approve to be rejected")
	}

	// Valid publish call dispatches to port.
	res, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: wireids.MachineID("m1"),
		Session: wireids.SessionID("c1"),
		Args:    modapi.ToolArgs(`{"title":"Demo","html":"<p>hi</p>","network_level":"offline"}`),
	})
	if err != nil {
		t.Fatalf("tool.Run: %v", err)
	}
	if port.lastCaller.MachineID != "m1" || port.lastCaller.SessionID != "c1" {
		t.Fatalf("caller = %+v", port.lastCaller)
	}
	if port.lastReq.Title != "Demo" || port.lastReq.NetworkLevel != modapi.WebPublishNetworkOffline {
		t.Fatalf("req = %+v", port.lastReq)
	}
	var decoded modapi.WebPublishResult
	if err := json.Unmarshal([]byte(res.Text), &decoded); err != nil {
		t.Fatalf("unmarshal tool output: %v (raw=%s)", err, res.Text)
	}
	if decoded.Status != modapi.WebPublishOutcomePublished || !strings.Contains(decoded.URL, "pages.example.com") {
		t.Fatalf("unexpected tool output: %+v", decoded)
	}

	// Available returns false when port unavailable.
	port.available = false
	if tool.Available(context.Background()) {
		t.Fatal("expected tool.Available == false when port unavailable")
	}
}
