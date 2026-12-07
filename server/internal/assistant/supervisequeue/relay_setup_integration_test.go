package supervisequeue_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

type setupTestStore struct {
	*backlogStore
	agents []db.TodoAgentRow
}

func newSetupTestStore() *setupTestStore {
	return &setupTestStore{backlogStore: newBacklogStore(false)}
}

func (s *setupTestStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}

func (s *setupTestStore) PutTodoSupervision(_ context.Context, row db.TodoSupervisionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.supervision {
		if s.supervision[i].TodoID == row.TodoID {
			s.supervision[i] = row
			return nil
		}
	}
	s.supervision = append(s.supervision, row)
	return nil
}

func (s *setupTestStore) UpdateTodo(_ context.Context, id string, title, note *string, done *bool, now time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.todos {
		if s.todos[i].ID != id {
			continue
		}
		if title != nil {
			s.todos[i].Title = *title
		}
		if note != nil {
			s.todos[i].Notes = *note
		}
		if done != nil {
			if *done {
				t := now.UTC()
				s.todos[i].DoneAt = &t
			} else {
				s.todos[i].DoneAt = nil
			}
		}
		s.todos[i].UpdatedAt = now.UTC()
		cp := s.todos[i]
		return &cp, nil
	}
	return nil, nil
}

func (s *setupTestStore) EditTodo(_ context.Context, id string, edit db.TodoEdit, now time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.todos {
		if s.todos[i].ID != id {
			continue
		}
		if edit.Title != nil {
			s.todos[i].Title = *edit.Title
		}
		if edit.Notes != nil {
			s.todos[i].Notes = *edit.Notes
		}
		if edit.Done != nil {
			if *edit.Done {
				t := now.UTC()
				s.todos[i].DoneAt = &t
			} else {
				s.todos[i].DoneAt = nil
			}
		}
		if edit.Origin != nil {
			s.todos[i].Origin = *edit.Origin
		}
		s.todos[i].UpdatedAt = now.UTC()
		cp := s.todos[i]
		return &cp, nil
	}
	return nil, nil
}

func (s *setupTestStore) DeleteTodo(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todos = slices.DeleteFunc(s.todos, func(r db.TodoRow) bool { return r.ID == id })
	s.supervision = slices.DeleteFunc(s.supervision, func(r db.TodoSupervisionRow) bool { return r.TodoID == id })
	s.agents = slices.DeleteFunc(s.agents, func(r db.TodoAgentRow) bool { return r.TodoID == id })
	return nil
}

func (s *setupTestStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.todos {
		if s.todos[i].ID == id {
			cp := s.todos[i]
			return &cp, nil
		}
	}
	return nil, nil
}

type sendAttempt struct {
	SessionID string
	OnceID    string
	Text      string
	At        time.Time
	Err       error
}

type setupTestHub struct {
	mu         sync.Mutex
	clock      *fakeClock
	sessions   []proto.Session
	launchers  []proto.Launcher
	failByConv map[string]error
	attempts   []sendAttempt
	delivered  []recordedSend
	transcript map[string][]proto.Item
	itemChecks map[string]int
	pushes     []assistant.NotifyRequest
}

func newSetupTestHub(clock *fakeClock) *setupTestHub {
	return &setupTestHub{
		clock:      clock,
		failByConv: map[string]error{},
		transcript: map[string][]proto.Item{},
		itemChecks: map[string]int{},
	}
}

func (h *setupTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: "server"},
	}, nil
}

func (h *setupTestHub) setFail(conv string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		delete(h.failByConv, conv)
	} else {
		h.failByConv[conv] = err
	}
}

func (h *setupTestHub) attemptCount(conv string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, a := range h.attempts {
		if a.SessionID == conv {
			n++
		}
	}
	return n
}

func (h *setupTestHub) deliveredTo(conv string) []recordedSend {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []recordedSend
	for _, s := range h.delivered {
		if s.SessionID == conv {
			out = append(out, s)
		}
	}
	return out
}

func (h *setupTestHub) itemCheckCount(conv string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.itemChecks[conv]
}

func (h *setupTestHub) resetItemChecks(conv string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.itemChecks[conv] = 0
}

func (h *setupTestHub) pushSnapshot() []assistant.NotifyRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.pushes)
}

func (h *setupTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices": []assistant.Device{
				{ID: "server", Name: "workstation", Online: true, Reachable: true},
			},
		})
	case assistant.DeviceSessionsList:
		h.mu.Lock()
		list := slices.Clone(h.sessions)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": list})
	case assistant.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, sess := range h.sessions {
			if sess.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistant.DeviceLaunchersList:
		h.mu.Lock()
		list := slices.Clone(h.launchers)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"launchers": list})
	case assistant.DeviceSessionItems:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &in)
		h.mu.Lock()
		h.itemChecks[in.SessionID]++
		items := slices.Clone(h.transcript[in.SessionID])
		h.mu.Unlock()
		return json.Marshal(map[string]any{"items": items})
	case assistant.DeviceSessionSend, assistantwire.DeviceAssistantSend:
		var in struct {
			SessionID     string               `json:"session_id"`
			Text          string               `json:"text"`
			OnceID        string               `json:"once_id"`
			MessageSource *proto.MessageSource `json:"message_source"`
		}
		_ = json.Unmarshal(call.Params, &in)
		srcKind := ""
		if in.MessageSource != nil {
			srcKind = in.MessageSource.Kind
		}
		h.mu.Lock()
		failErr := h.failByConv[in.SessionID]
		now := h.clock.Now()
		h.attempts = append(h.attempts, sendAttempt{
			SessionID: in.SessionID,
			OnceID:    in.OnceID,
			Text:      in.Text,
			At:        now,
			Err:       failErr,
		})
		if failErr != nil {
			h.mu.Unlock()
			return nil, failErr
		}
		h.delivered = append(h.delivered, recordedSend{
			SessionID: in.SessionID,
			OnceID:    in.OnceID,
			Text:      in.Text,
			Source:    srcKind,
		})
		h.transcript[in.SessionID] = append(h.transcript[in.SessionID], proto.Item{
			Role: "user",
			Kind: proto.KindText,
			Text: in.Text,
			TS:   time.Now().UTC(),
		})
		h.mu.Unlock()
		return json.Marshal(map[string]any{"ok": true})
	}
	return json.RawMessage(`{}`), nil
}

func (*setupTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*setupTestHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == "devices.list" {
		return json.Marshal(map[string]any{
			"devices": []assistant.Device{
				{ID: "server", Name: "workstation", Online: true, Reachable: true},
			},
		})
	}
	return json.RawMessage(`{}`), nil
}
func (h *setupTestHub) NotifyRequest(_ context.Context, req assistant.NotifyRequest) (assistant.NotifyResult, error) {
	h.mu.Lock()
	h.pushes = append(h.pushes, req)
	h.mu.Unlock()
	return assistant.NotifyResult{}, nil
}
func (*setupTestHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*setupTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*setupTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*setupTestHub) Tell(string, any) error                                   { return nil }

func waitUntil(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.Now().Add(4 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for time.Now().Before(deadline) {
		<-tick.C
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func serveJSONRequest(t *testing.T, svc *assistant.Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func savedQueueHeads(st *setupTestStore, conv string) []map[string]any {
	raw := st.rawSetting(relaySettingKey)
	if len(raw) == 0 {
		return nil
	}
	var doc struct {
		Queue map[string][]map[string]any `json:"queue"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	return doc.Queue[conv]
}

func TestRelaySetupFailureBackoffFakeClockNoTranscriptChecks(t *testing.T) {
	cases := []struct {
		name         string
		code         string
		errMessage   string
		launcherData string
		wantLauncher string
	}{
		{
			name:         "launcher_missing",
			code:         proto.CodeLauncherMissing,
			errMessage:   "missing-cli did not start (exited after 300ms): persona: missing-cli: command not found",
			launcherData: `{"delivered":"none","launcher":"missing-cli"}`,
			wantLauncher: "missing-cli",
		},
		{
			name:         "claude_missing",
			code:         proto.CodeClaudeMissing,
			errMessage:   "claude CLI not installed on this computer",
			launcherData: `{"delivered":"none"}`,
			wantLauncher: "Claude Code",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := newFakeClock(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))
			st := newSetupTestStore()
			hub := newSetupTestHub(clock)
			hub.sessions = []proto.Session{
				{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
				{SessionID: "conv_old", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Retired Assistant", Launcher: ""},
			}
			hub.setFail("conv_old", &rpc.Error{
				Code:    tc.code,
				Message: tc.errMessage,
				Data:    json.RawMessage(tc.launcherData),
			})

			st.seedSetting("assistant", map[string]any{
				"machine_id": "server",
				"main":       "conv_main",
			})
			// Seed a queued relay that already has stale in-doubt state (TriedAt != 0, Looks = 2),
			// matching the production bug where every 30s cycle ran transcript checks forever.
			st.seedSetting(relaySettingKey, map[string]any{
				"queue": map[string]any{
					"conv_old": []map[string]any{{
						"from":       "conv_main",
						"from_title": "Main",
						"tool":       "conversation_send",
						"text":       "status check",
						"at":         clock.Now().Add(-5 * time.Minute),
						"queued_at":  clock.Now().Add(-5 * time.Minute),
						"tried_at":   clock.Now().Add(-2 * time.Minute),
						"doubted_at": clock.Now().Add(-2 * time.Minute),
						"looks":      2,
					}},
				},
			})

			var logMu sync.Mutex
			var logs []string
			failedLogs := 0
			failedLogCount := func() int {
				logMu.Lock()
				defer logMu.Unlock()
				return failedLogs
			}
			svc := assistant.New(assistant.Options{
				Hub:      hub,
				Store:    func() assistant.Store { return st },
				Modules:  []modapi.Module{},
				RelayNow: clock.Now,
				Logf: func(format string, args ...any) {
					line := fmt.Sprintf(format, args...)
					logMu.Lock()
					logs = append(logs, line)
					if strings.HasPrefix(line, "relay to conv_old:") && !strings.Contains(line, "no match after") && !strings.Contains(line, "transcript") {
						failedLogs++
					}
					logMu.Unlock()
				},
			})

			ctx := context.Background()
			trigger := func() {
				svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
			}

			// First pass resolves the pre-existing stale Looks=2 -> 3, hits setup failure, and clears doubt/attempt state.
			trigger()
			waitUntil(t, "first setup-failure attempt settled", func() bool {
				return hub.attemptCount("conv_old") == 1 && failedLogCount() == 1
			})
			waitUntil(t, "one-time owner notice recorded", func() bool { return len(hub.pushSnapshot()) == 1 })
			waitUntil(t, "stale attempt state cleared in saved queue", func() bool {
				heads := savedQueueHeads(st, "conv_old")
				return len(heads) == 1 && heads[0]["tried_at"] == nil && heads[0]["doubted_at"] == nil && heads[0]["looks"] == nil
			})

			// Reset transcript check count and log buffer after initial pre-existing doubt clears.
			hub.resetItemChecks("conv_old")
			logMu.Lock()
			logs = nil
			logMu.Unlock()

			// Verify exponential backoff progression with fake clock up to the 60m cap.
			expectedGaps := []time.Duration{
				30 * time.Second,
				time.Minute,
				2 * time.Minute,
				4 * time.Minute,
				8 * time.Minute,
				16 * time.Minute,
				32 * time.Minute,
				supervisequeue.SetupBackoffMax, // 60m
				supervisequeue.SetupBackoffMax, // capped at 60m
			}
			wantAttempts := 1
			for idx, gap := range expectedGaps {
				// Just before backoff expires: must NOT send.
				clock.Advance(gap - time.Second)
				trigger()
				trigger()
				if got := hub.attemptCount("conv_old"); got != wantAttempts {
					t.Fatalf("step %d (before %v): attempts=%d, want %d", idx, gap, got, wantAttempts)
				}

				// At exact backoff expiry: MUST send once more and finish recording its new backoff.
				clock.Advance(time.Second)
				wantAttempts++
				trigger()
				waitUntil(t, fmt.Sprintf("attempt %d settled after %v", wantAttempts, gap), func() bool {
					return hub.attemptCount("conv_old") == wantAttempts && failedLogCount() == wantAttempts
				})
			}

			// Prove zero transcript checks ran after setup failure cleared doubt, and no "no match after" log occurred.
			if checks := hub.itemCheckCount("conv_old"); checks != 0 {
				t.Fatalf("expected 0 transcript checks after setup failure proved nothing started, got %d", checks)
			}
			logMu.Lock()
			joinedLogs := strings.Join(logs, "\n")
			logMu.Unlock()
			if strings.Contains(joinedLogs, "no match after") {
				t.Fatalf("unexpected transcript-check retry log after setup failure:\n%s", joinedLogs)
			}

			// Prove owner was notified ONCE across all 10 attempts, naming the conversation and missing launcher.
			pushes := hub.pushSnapshot()
			if len(pushes) != 1 {
				t.Fatalf("owner pushes = %d across %d attempts, want 1", len(pushes), wantAttempts)
			}
			body := pushes[0].Notification.Body
			if !strings.Contains(body, "Retired Assistant") || !strings.Contains(body, tc.wantLauncher) {
				t.Fatalf("owner notice body %q must name conversation %q and launcher %q", body, "Retired Assistant", tc.wantLauncher)
			}
		})
	}
}

func TestRelaySetupNoticeOncePerConversationAndCodeAndResumeHooks(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 6, 1, 14, 0, 0, 0, time.UTC))
	st := newSetupTestStore()
	hub := newSetupTestHub(clock)
	hub.sessions = []proto.Session{
		{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		{SessionID: "conv_a", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Alpha Lead", Launcher: "missing-alpha"},
		{SessionID: "conv_b", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Beta Lead", Launcher: "missing-beta"},
	}
	hub.launchers = []proto.Launcher{
		{Name: "good-cli", Assistant: true, SupervisionPolicy: true},
	}
	hub.setFail("conv_a", &rpc.Error{
		Code:    proto.CodeLauncherMissing,
		Message: "missing-alpha did not start",
		Data:    json.RawMessage(`{"delivered":"none","launcher":"missing-alpha"}`),
	})
	hub.setFail("conv_b", &rpc.Error{
		Code:    proto.CodeLauncherMissing,
		Message: "missing-beta did not start",
		Data:    json.RawMessage(`{"delivered":"none","launcher":"missing-beta"}`),
	})

	st.seedSetting("assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv_main",
	})
	st.seedSetting(relaySettingKey, map[string]any{
		"queue": map[string]any{
			"conv_a": []map[string]any{{
				"from":       "conv_main",
				"from_title": "Main",
				"tool":       "conversation_send",
				"text":       "ping alpha",
				"at":         clock.Now(),
				"queued_at":  clock.Now(),
			}},
			"conv_b": []map[string]any{{
				"from":       "conv_main",
				"from_title": "Main",
				"tool":       "conversation_send",
				"text":       "ping beta",
				"at":         clock.Now(),
				"queued_at":  clock.Now(),
			}},
		},
	})

	var failLogMu sync.Mutex
	failLogs := map[string]int{}
	failLogsFor := func(conv string) int {
		failLogMu.Lock()
		defer failLogMu.Unlock()
		return failLogs[conv]
	}
	svc := assistant.New(assistant.Options{
		Hub:      hub,
		Store:    func() assistant.Store { return st },
		Modules:  []modapi.Module{},
		RelayNow: clock.Now,
		Logf: func(format string, args ...any) {
			line := fmt.Sprintf(format, args...)
			failLogMu.Lock()
			for _, id := range []string{"conv_a", "conv_b"} {
				if strings.HasPrefix(line, "relay to "+id+":") {
					failLogs[id]++
				}
			}
			failLogMu.Unlock()
		},
	})
	ctx := context.Background()

	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
	waitUntil(t, "both conversations tried once and settled", func() bool {
		return hub.attemptCount("conv_a") == 1 && failLogsFor("conv_a") == 1 &&
			hub.attemptCount("conv_b") == 1 && failLogsFor("conv_b") == 1
	})
	waitUntil(t, "one push per conversation", func() bool { return len(hub.pushSnapshot()) == 2 })

	// Advance past first backoff on conv_a with the SAME error code -> no second push.
	clock.Advance(30 * time.Second)
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
	waitUntil(t, "conv_a second attempt settled", func() bool { return hub.attemptCount("conv_a") == 2 && failLogsFor("conv_a") == 2 })
	if got := len(hub.pushSnapshot()); got != 2 {
		t.Fatalf("repeated same code produced %d pushes, want 2", got)
	}

	// Switch conv_a to a DIFFERENT setup code -> notifies once for the new code.
	hub.setFail("conv_a", &rpc.Error{Code: proto.CodeNodeOutdated, Message: "node update required"})
	clock.Advance(time.Minute)
	svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
	waitUntil(t, "conv_a third attempt settled", func() bool { return hub.attemptCount("conv_a") == 3 && failLogsFor("conv_a") == 3 })
	waitUntil(t, "distinct code on same conversation notifies once", func() bool { return len(hub.pushSnapshot()) == 3 })

	// Resume hook 1: launchers.changed clears backoff immediately WITHOUT advancing clock.
	// While still failing with the already-notified code, it retries immediately without re-notifying.
	svc.NodeEvent("server", "launchers.changed", nil)
	waitUntil(t, "launchers.changed triggers immediate retry on conv_a", func() bool { return hub.attemptCount("conv_a") == 4 && failLogsFor("conv_a") == 4 })
	if got := len(hub.pushSnapshot()); got != 3 {
		t.Fatalf("launchers.changed retry while still broken re-notified owner: pushes=%d, want 3", got)
	}

	// Now fix conv_a's launcher and fire launchers.changed -> delivers immediately without waiting for backoff.
	hub.setFail("conv_a", nil)
	svc.NodeEvent("server", "launchers.changed", nil)
	waitUntil(t, "launchers.changed delivers conv_a immediately", func() bool {
		return len(hub.deliveredTo("conv_a")) == 1 && len(savedQueueHeads(st, "conv_a")) == 0
	})

	// Resume hook 2: changing conv_b's launcher/model pick via PUT /api/v1/assistant/conversations/{id}/model
	// immediately clears backoff and delivers conv_b without advancing fake clock.
	hub.setFail("conv_b", nil)
	rec := serveJSONRequest(t, svc, http.MethodPut, "/api/v1/assistant/conversations/conv_b/model",
		`{"launcher":"good-cli","machine_id":"server"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT model pick failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	waitUntil(t, "model pick change delivers conv_b immediately", func() bool {
		return len(hub.deliveredTo("conv_b")) == 1 && len(savedQueueHeads(st, "conv_b")) == 0
	})
}

func TestSupervisionRelayRetiredOnTaskTransferDeleteAndClose(t *testing.T) {
	newSupervisedFixture := func(t *testing.T, todoID string, withTried bool) (*assistant.Service, *setupTestStore, *setupTestHub, *fakeClock) {
		t.Helper()
		clock := newFakeClock(time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC))
		st := newSetupTestStore()
		hub := newSetupTestHub(clock)
		hub.sessions = []proto.Session{
			{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			{SessionID: "conv_old", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Broken Old Lead", Launcher: "missing-cli"},
			{SessionID: "conv_new", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Healthy New Lead", Launcher: "good-cli"},
			{SessionID: "worker-1", MachineID: "server", Assistant: false, Status: proto.StatusDone, Title: "Worker"},
		}
		hub.setFail("conv_old", &rpc.Error{
			Code:    proto.CodeLauncherMissing,
			Message: "missing-cli did not start: persona: missing-cli: command not found",
			Data:    json.RawMessage(`{"delivered":"none","launcher":"missing-cli"}`),
		})
		now := clock.Now()
		st.todos = []db.TodoRow{{
			ID:        todoID,
			Title:     "Fix relay retries",
			Origin:    "conv_old",
			CreatedAt: now.Add(-10 * time.Minute),
			UpdatedAt: now.Add(-5 * time.Minute),
		}}
		st.agents = []db.TodoAgentRow{{
			TodoID:    todoID,
			MachineID: "server",
			SessionID: "worker-1",
			Title:     "Worker",
			LinkedAt:  now.Add(-9 * time.Minute),
		}}
		st.supervision = []db.TodoSupervisionRow{{
			TodoID:           todoID,
			Supervisor:       "conv_old",
			SupervisorSource: "explicit",
			DoneWhen:         []string{"Tests pass"},
			State:            "pending_review",
			UpdatedAt:        now.Add(-3 * time.Minute),
		}}
		st.seedSetting("assistant", map[string]any{
			"machine_id":            "server",
			"main":                  "conv_main",
			"leaders":               []string{"conv_old", "conv_new"},
			"auto_supervision_mode": "all",
		})
		st.seedSetting("assistant.directions", map[string]any{
			"conv_old": map[string]any{"name": "Broken Old Lead", "machine_id": "server", "by": "user", "at": now},
			"conv_new": map[string]any{"name": "Healthy New Lead", "machine_id": "server", "by": "user", "at": now},
		})

		sigRaw, _ := json.Marshal([]map[string]any{{
			"todo":   todoID,
			"kind":   "review",
			"to":     "conv_old",
			"key":    "review-" + todoID,
			"detail": "Worker finished and needs review",
			"at":     now.Add(-2 * time.Minute),
		}})
		entry := map[string]any{
			"from":       "supervise",
			"from_title": "Supervision",
			"tool":       "supervise",
			"text":       "Supervision digest for " + todoID,
			"signals":    string(sigRaw),
			"at":         now.Add(-2 * time.Minute),
			"queued_at":  now.Add(-2 * time.Minute),
		}
		if withTried {
			entry["tried_at"] = now.Add(-time.Minute)
			entry["doubted_at"] = now.Add(-time.Minute)
			entry["looks"] = 2
		}
		st.seedSetting(relaySettingKey, map[string]any{
			"queue": map[string]any{
				"conv_old": []map[string]any{entry},
			},
		})

		svc := assistant.New(assistant.Options{
			Hub:      hub,
			Store:    func() assistant.Store { return st },
			Modules:  []modapi.Module{},
			RelayNow: clock.Now,
		})
		return svc, st, hub, clock
	}

	t.Run("supervisor_transfer_retires_old_queue_and_delivers_once_to_new_supervisor", func(t *testing.T) {
		svc, st, hub, clock := newSupervisedFixture(t, "todo_transfer_1", false)
		ctx := context.Background()

		// Initial drain hits launcher_missing on conv_old (starting backoff without setting TriedAt).
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		waitUntil(t, "conv_old first launcher_missing failure", func() bool { return hub.attemptCount("conv_old") == 1 })
		waitUntil(t, "conv_old has no tried_at after launcher_missing", func() bool {
			heads := savedQueueHeads(st, "conv_old")
			return len(heads) == 1 && heads[0]["tried_at"] == nil
		})

		// Transfer task supervision from conv_old to conv_new via the real HTTP supervisor route.
		rec := serveJSONRequest(t, svc, http.MethodPost, "/api/v1/assistant/agents/server/worker-1/supervisor",
			`{"supervisor":"conv_new"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("supervisor transfer failed: status=%d body=%s", rec.Code, rec.Body.String())
		}

		// Old conversation's queue head is retired immediately.
		waitUntil(t, "old conversation queue empty after transfer", func() bool {
			return len(savedQueueHeads(st, "conv_old")) == 0
		})
		// New supervisor receives the current supervision signal exactly once.
		waitUntil(t, "new supervisor receives signal", func() bool {
			return len(hub.deliveredTo("conv_new")) == 1
		})

		// Advancing clock well past backoff and firing session updates must NOT retry conv_old or duplicate to conv_new.
		clock.Advance(2 * time.Hour)
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		if got := hub.attemptCount("conv_old"); got != 1 {
			t.Fatalf("old conversation retried after transfer: attempts=%d, want 1", got)
		}
		if got := len(hub.deliveredTo("conv_new")); got != 1 {
			t.Fatalf("new supervisor received %d messages, want 1 (no duplicates)", got)
		}
	})

	t.Run("pre_upgrade_tried_supervision_on_moved_task_retires_without_duplicate", func(t *testing.T) {
		svc, st, hub, clock := newSupervisedFixture(t, "todo_transfer_tried", true)
		ctx := context.Background()

		// Simulate a task already reassigned in the store to conv_new (while conv_old still holds a tried queue head)
		// AND conv_new already has the review signal queued, so retiring conv_old must not enqueue a duplicate.
		_ = st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID:           "todo_transfer_tried",
			Supervisor:       "conv_new",
			SupervisorSource: "explicit",
			DoneWhen:         []string{"Tests pass"},
			State:            "pending_review",
			UpdatedAt:        clock.Now(),
		})
		sigNew, _ := json.Marshal([]map[string]any{{
			"todo":   "todo_transfer_tried",
			"kind":   "review",
			"to":     "conv_new",
			"key":    "review-todo_transfer_tried",
			"detail": "Worker finished and needs review",
			"at":     clock.Now().Add(-2 * time.Minute),
		}})
		oldHeads := savedQueueHeads(st, "conv_old")
		st.seedSetting(relaySettingKey, map[string]any{
			"queue": map[string]any{
				"conv_old": oldHeads,
				"conv_new": []map[string]any{{
					"from":       "supervise",
					"from_title": "Supervision",
					"tool":       "supervise",
					"text":       "Supervision digest for todo_transfer_tried",
					"signals":    string(sigNew),
					"at":         clock.Now().Add(-2 * time.Minute),
					"queued_at":  clock.Now().Add(-2 * time.Minute),
				}},
			},
		})

		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		waitUntil(t, "old tried head retired and new supervisor delivered once", func() bool {
			return len(savedQueueHeads(st, "conv_old")) == 0 &&
				len(savedQueueHeads(st, "conv_new")) == 0 &&
				len(hub.deliveredTo("conv_new")) == 1
		})
		if got := hub.attemptCount("conv_old"); got != 0 {
			t.Fatalf("moved task still attempted delivery to old conversation: attempts=%d, want 0", got)
		}
		if got := len(hub.deliveredTo("conv_new")); got != 1 {
			t.Fatalf("new supervisor got %d deliveries, want 1", got)
		}
	})

	t.Run("task_deleted_retires_old_supervision_queue", func(t *testing.T) {
		svc, st, hub, clock := newSupervisedFixture(t, "todo_delete_1", false)
		ctx := context.Background()

		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		waitUntil(t, "conv_old enters setup backoff", func() bool { return hub.attemptCount("conv_old") == 1 })

		rec := serveJSONRequest(t, svc, http.MethodDelete, "/api/v1/todos/todo_delete_1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("DELETE todo failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		waitUntil(t, "old conversation queue retired on task delete", func() bool {
			return len(savedQueueHeads(st, "conv_old")) == 0
		})
		clock.Advance(2 * time.Hour)
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		if got := hub.attemptCount("conv_old"); got != 1 {
			t.Fatalf("deleted task still retried on old conversation: attempts=%d, want 1", got)
		}
	})

	t.Run("task_closed_retires_old_supervision_queue", func(t *testing.T) {
		svc, st, hub, clock := newSupervisedFixture(t, "todo_close_1", false)
		ctx := context.Background()

		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		waitUntil(t, "conv_old enters setup backoff", func() bool { return hub.attemptCount("conv_old") == 1 })

		rec := serveJSONRequest(t, svc, http.MethodPatch, "/api/v1/todos/todo_close_1", `{"done":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH todo done failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
		waitUntil(t, "old conversation queue retired on task close", func() bool {
			return len(savedQueueHeads(st, "conv_old")) == 0
		})
		clock.Advance(2 * time.Hour)
		svc.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		if got := hub.attemptCount("conv_old"); got != 1 {
			t.Fatalf("closed task still retried on old conversation: attempts=%d, want 1", got)
		}
	})
}
