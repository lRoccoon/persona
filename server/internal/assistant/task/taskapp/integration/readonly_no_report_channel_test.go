package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type noReportChannelHub struct {
	*readonlyFollowupHub
	launchers []proto.Launcher
	nodeExec  string
	// startHost overrides the host reported on newly started sessions when non-empty.
	startHost string
	// readonlyChannelVerified, when non-nil, is returned as readonly_report_channel_verified on session.start.
	readonlyChannelVerified *bool
	// failing is the computer whose launchers fail their health check. Empty: none was told to.
	failing string
}

func (h *noReportChannelHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case "node.info":
		return json.Marshal(proto.NodeInfo{Executable: h.nodeExec})
	case assistantwire.DeviceLaunchersCheck:
		if h.failing != "" {
			return json.Marshal(proto.LauncherCheck{OK: p.Device != h.failing, Error: "503 upstream unavailable"})
		}
	case "fs.stat": // asked when a task gets its computer only after planning
		return json.RawMessage(`{"stats":[{"path":"/code/app","kind":"dir"}]}`), nil
	case assistantwire.DeviceLaunchersList:
		var in struct {
			Host   string `json:"host"`
			Source string `json:"source"`
		}
		_ = json.Unmarshal(p.Params, &in)
		if len(h.launchers) > 0 {
			// An engine host asks for its ordinary directory: T3 Code's bridge declares no exclusive launcher list, so
			// the node echoes the host with the same shell launchers and host_runtime stays false.
			reply := map[string]any{"launchers": h.launchers}
			if in.Host != "" {
				reply["host"] = in.Host
			}
			return json.Marshal(reply)
		}
	case assistantwire.DeviceLaunchersProbe:
		var args map[string]any
		_ = json.Unmarshal(p.Params, &args)
		name, _ := args["name"].(string)
		for _, l := range h.launchers {
			if l.Name == name {
				return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: l.Agent}})
			}
		}
		return json.Marshal(map[string]any{"detail": proto.LauncherDetail{Agent: name}})
	case assistantwire.DeviceSessionStart, devicewire.MethodStartBackendSession:
		raw, err := h.readonlyFollowupHub.DeviceCall(ctx, p)
		if err != nil {
			return raw, err
		}
		var req map[string]any
		_ = json.Unmarshal(p.Params, &req)
		perm, _ := req["permission_mode"].(string)
		launcher, _ := req["launcher"].(string)
		host, _ := req["host"].(string)
		if host == "" {
			host = h.startHost
		}
		var resp struct {
			Session                       proto.Session `json:"session"`
			ReadonlyReportChannelVerified *bool         `json:"readonly_report_channel_verified,omitempty"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Session.SessionID != "" {
			resp.ReadonlyReportChannelVerified = h.readonlyChannelVerified
			if perm != "" {
				resp.Session.PermissionMode = perm
			}
			if launcher != "" {
				resp.Session.Launcher = launcher
				for _, l := range h.launchers {
					if l.Name == launcher {
						resp.Session.Agent = l.Agent
						break
					}
				}
				if resp.Session.Agent == "" {
					resp.Session.Agent = launcher
				}
			}
			if host != "" {
				resp.Session.Host = host
			}
			listed := resp.Session.SessionID
			h.resumeFakeHub.mu.Lock()
			if id, _ := req["resume_session_id"].(string); id != "" { // the session itself goes on, as on a real computer
				h.resumeFakeHub.sessions[p.Device] = slices.DeleteFunc(h.resumeFakeHub.sessions[p.Device], func(c proto.Session) bool {
					if c.SessionID == id {
						resp.Session.SessionID, resp.Session.Launcher, resp.Session.Agent = id, c.Launcher, c.Agent
						resp.Session.PermissionMode = cmp.Or(perm, c.PermissionMode)
					}
					return c.SessionID == id
				})
			}
			for i := range h.resumeFakeHub.sessions[p.Device] {
				if h.resumeFakeHub.sessions[p.Device][i].SessionID == listed {
					h.resumeFakeHub.sessions[p.Device][i] = resp.Session
				}
			}
			h.resumeFakeHub.mu.Unlock()
			return json.Marshal(resp)
		}
		return raw, nil
	}
	return h.readonlyFollowupHub.DeviceCall(ctx, p)
}

type noReportChannelDevices struct {
	*legacyFindingsDevices
	hub *noReportChannelHub
}

func (d *noReportChannelDevices) Summary(id string) (devices.Summary, bool) {
	if !d.Has(id) {
		return devices.Summary{}, false
	}
	s := devices.Summary{ID: id, Name: id, Online: true, Reachable: true}
	if id == "box" {
		s.Executable = d.hub.nodeExec
	}
	return s, true
}

func (d *noReportChannelDevices) Call(ctx context.Context, id, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: raw})
}

func newNoReportChannelEnv(t *testing.T, launchers []proto.Launcher, nodeExec, engine string) (*assistant.Service, *noReportChannelHub, *legacyFindingsStore) {
	t.Helper()
	store := &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()}
	base := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{"conv1": {{Role: "user", Kind: proto.KindText, Text: "Proceed"}}},
	}
	base.devices = []assistant.Device{
		{ID: "server", Name: "Server", Home: "/home/server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Home: "/example/home", Online: true, Reachable: true, ClaudeVersion: "2.1.0", Engine: engine},
	}
	base.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	hub := &noReportChannelHub{
		readonlyFollowupHub: base,
		launchers:           launchers,
		nodeExec:            nodeExec,
		startHost:           engine,
	}
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv1",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	mkService := func() *assistant.Service {
		return newService(assistant.Options{
			Hub:     hub,
			Devices: &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: base}, hub: hub},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
	}
	return mkService(), hub, store
}

func dispatchReadonlyTask(t *testing.T, s *assistant.Service, h *noReportChannelHub, title, launcher string, extra map[string]any) (todoID, sessionID string) {
	t.Helper()
	startsBefore := h.cleanupStarts()
	task := map[string]any{
		"title":      title,
		"goal":       "Audit the target without modifying files",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/app",
		"workspace":  "none",
		"why":        "box has the repository",
		"prompt":     "Inspect the repository read-only and summarize findings.",
		"done_when":  []string{"Audit summary reported"},
		"readonly":   true,
		"capability": "readonly",
	}
	if launcher != "" {
		task["launcher"] = launcher
	}
	for k, v := range extra {
		task[k] = v
	}
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		t.Fatalf("readonly task_plan failed: %v (%s)", err, out)
	}
	return waitReadonlyWorker(t, s, h, title, startsBefore)
}

// waitReadonlyWorker waits until the task titled title started its Agent, after startsBefore others, and links it.
func waitReadonlyWorker(t *testing.T, s *assistant.Service, h *noReportChannelHub, title string, startsBefore int) (todoID, sessionID string) {
	t.Helper()
	waitWorkspaceCond(t, "readonly worker to start and link", func() bool {
		if h.cleanupStarts() <= startsBefore {
			return false
		}
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			return false
		}
		var resp struct {
			Todos []struct {
				ID     string `json:"id"`
				Title  string `json:"title"`
				Agents []struct {
					SessionID string `json:"session_id"`
				} `json:"agents"`
			} `json:"todos"`
		}
		if json.Unmarshal(body, &resp) != nil {
			return false
		}
		for _, td := range resp.Todos {
			if td.Title == title && len(td.Agents) == 1 && td.Agents[0].SessionID != "" {
				todoID = td.ID
				sessionID = td.Agents[0].SessionID
				return true
			}
		}
		return false
	})
	return todoID, sessionID
}

func assertNoReportChannelSession(t *testing.T, store *legacyFindingsStore, todoID, sessionID string) {
	t.Helper()
	var stages map[string]struct {
		Readonly                bool     `json:"readonly"`
		NoReportChannelSessions []string `json:"no_report_channel_sessions"`
	}
	ok, err := store.Setting(t.Context(), db.TodoStagesKey, &stages)
	if err != nil || !ok || !stages[todoID].Readonly ||
		len(stages[todoID].NoReportChannelSessions) != 1 ||
		stages[todoID].NoReportChannelSessions[0] != "box/"+sessionID {
		t.Fatalf("persisted todo stages = %+v (ok=%v, err=%v), want readonly + [box/%s]", stages[todoID], ok, err, sessionID)
	}
}

func finishWorkerSession(h *noReportChannelHub, sessionID, reportText string) {
	// Place the completed turn strictly after the linked timestamp and match the task's prompt so
	// attributedTaskTurn attributes this closeout turn to the dispatched task.
	now := time.Now().UTC().Add(5 * time.Second).Truncate(time.Second)
	h.resumeFakeHub.mu.Lock()
	for i := range h.resumeFakeHub.sessions["box"] {
		if h.resumeFakeHub.sessions["box"][i].SessionID == sessionID {
			h.resumeFakeHub.sessions["box"][i].Status = proto.StatusDone
			h.resumeFakeHub.sessions["box"][i].State = proto.StateIdle
			h.resumeFakeHub.sessions["box"][i].LastText = reportText
			h.resumeFakeHub.sessions["box"][i].UpdatedAt = now
		}
	}
	h.resumeFakeHub.mu.Unlock()
	h.setConvItems(sessionID,
		proto.Item{Role: "user", Kind: proto.KindText, Text: "Inspect the repository read-only and summarize findings.", TS: now.Add(-2 * time.Second)},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: reportText, TS: now},
	)
}

func TestReadonlyAcceptanceWithoutVerifiedReportChannel(t *testing.T) {
	const cleanReport = "Read-only audit complete. No issues were found in the repository."

	t.Run("codex_on_t3_code_accepts_without_findings_required_and_survives_hub_restart", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", DisplayName: "Codex", PromptOptional: true, RunHere: true}},
			"",
			proto.EngineT3Code,
		)
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Audit on T3 Codex", "codex", nil)
		finishWorkerSession(hub, sid, cleanReport)

		// Verify persisted stage recorded no_report_channel_sessions for this worker.
		var stages map[string]struct {
			Readonly                bool     `json:"readonly"`
			NoReportChannelSessions []string `json:"no_report_channel_sessions"`
		}
		ok, err := store.Setting(t.Context(), db.TodoStagesKey, &stages)
		if err != nil || !ok || !stages[todoID].Readonly || len(stages[todoID].NoReportChannelSessions) != 1 || stages[todoID].NoReportChannelSessions[0] != "box/"+sid {
			t.Fatalf("persisted todo stages = %+v (ok=%v, err=%v), want readonly + [box/%s]", stages[todoID], ok, err, sid)
		}

		// Simulate a hub restart: reload a brand-new assistant.Service from the same store.
		restarted := newService(assistant.Options{
			Hub:     hub,
			Devices: &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: hub.readonlyFollowupHub}, hub: hub},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})

		// First confirm user_check:true also avoids findings_required deadlock.
		ucOut, ucErr := runToolJSON(t, restarted, "conv1", "task_review", map[string]any{
			"todo_id":    todoID,
			"verdict":    "accepted",
			"user_check": true,
			"note":       "Audit findings verified and ready for owner check.",
			"checks":     []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		})
		if ucErr != nil {
			t.Fatalf("task_review(user_check=true) after restart failed: %v (%s)", ucErr, ucOut)
		}

		// Bare accepted closes the task cleanly without hitting findings_required.
		out, err := runToolJSON(t, restarted, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Audit verified cleanly.",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		})
		if err != nil {
			t.Fatalf("task_review(accepted) after restart failed: %v (%s)", err, out)
		}
		row, err := store.GetTodo(t.Context(), todoID)
		if err != nil || row.DoneAt == nil {
			t.Fatalf("expected closed to-do after acceptance, row=%+v err=%v", row, err)
		}
	})

	t.Run("cli_worker_without_node_executable_accepts_but_cli_worker_with_executable_enforces_findings_required", func(t *testing.T) {
		// Case 1: Codex CLI on a node with NO absolute Executable -> no verified channel -> acceptance unblocked.
		sNoExe, hubNoExe, storeNoExe := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}},
			"",
			"",
		)
		todoNoExe, sidNoExe := dispatchReadonlyTask(t, sNoExe, hubNoExe, "Audit without executable", "codex", nil)
		finishWorkerSession(hubNoExe, sidNoExe, cleanReport)

		if out, err := runToolJSON(t, sNoExe, "conv1", "task_review", map[string]any{
			"todo_id": todoNoExe,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Audit verified cleanly.",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		}); err != nil {
			t.Fatalf("task_review on CLI worker without node executable failed: %v (%s)", err, out)
		}
		if row, err := storeNoExe.GetTodo(t.Context(), todoNoExe); err != nil || row.DoneAt == nil {
			t.Fatalf("expected closed to-do, row=%+v err=%v", row, err)
		}

		// Case 2: Codex CLI on a node WITH an absolute Executable -> verified CLI channel -> findings_required stays enforced.
		sWithExe, hubWithExe, storeWithExe := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}},
			"/usr/local/bin/personad",
			"",
		)
		todoWithExe, sidWithExe := dispatchReadonlyTask(t, sWithExe, hubWithExe, "Audit with executable", "codex", nil)
		finishWorkerSession(hubWithExe, sidWithExe, cleanReport)

		out, err := runToolJSON(t, sWithExe, "conv1", "task_review", map[string]any{
			"todo_id": todoWithExe,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Audit verified cleanly.",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		})
		if err == nil || !strings.Contains(err.Error(), "findings_required") {
			t.Fatalf("expected findings_required when CLI executable is verified, got err=%v out=%s", err, out)
		}

		// Calling report_to_supervisor(kind=done, findings=[]) unblocks acceptance as before.
		rep := callAgentTool(t, sWithExe, "box", sidWithExe, "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"Audit clean.","findings":[]}`))
		if rep.IsError {
			t.Fatalf("report_to_supervisor failed: %+v", rep)
		}
		if out, err := runToolJSON(t, sWithExe, "conv1", "task_review", map[string]any{
			"todo_id": todoWithExe,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Audit verified after structured report.",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		}); err != nil {
			t.Fatalf("task_review after report_to_supervisor failed: %v (%s)", err, out)
		}
		if row, err := storeWithExe.GetTodo(t.Context(), todoWithExe); err != nil || row.DoneAt == nil {
			t.Fatalf("expected closed to-do after report_to_supervisor, row=%+v err=%v", row, err)
		}
	})

	t.Run("verified_mcp_claude_worker_strictly_enforces_findings_required_on_bare_and_user_check", func(t *testing.T) {
		s, hub, _ := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "claude", Agent: "claude", Source: "zshrc"}},
			"/usr/local/bin/personad",
			"",
		)
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Audit with Claude MCP", "claude", nil)
		finishWorkerSession(hub, sid, cleanReport)

		for _, userCheck := range []bool{false, true} {
			out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
				"todo_id":    todoID,
				"verdict":    "accepted",
				"user_check": userCheck,
				"note":       "Attempt accept without findings",
				"checks":     []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
			})
			if err == nil || !strings.Contains(err.Error(), "findings_required") {
				t.Fatalf("user_check=%v: expected findings_required for MCP Claude worker, got err=%v out=%s", userCheck, err, out)
			}
		}
	})

	t.Run("channel_capable_or_unmarked_worker_restores_fail_closed_gate", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", DisplayName: "Codex", PromptOptional: true, RunHere: true}},
			"",
			proto.EngineT3Code,
		)
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Audit mixed workers", "codex", nil)
		assertNoReportChannelSession(t, store, todoID, sid)
		finishWorkerSession(hub, sid, cleanReport)

		// Link an additional active worker that is NOT confirmed no-report-channel (e.g., manual link or channel-capable worker).
		now := time.Now().UTC().Truncate(time.Second)
		if _, err := store.LinkTodoAgentWithSource(t.Context(), todoID, "box", "claude-extra", "Follow-up Claude", "/code/app", "claude", "", "manual", "", now); err != nil {
			t.Fatal(err)
		}
		hub.resumeFakeHub.mu.Lock()
		hub.resumeFakeHub.sessions["box"] = append(hub.resumeFakeHub.sessions["box"], proto.Session{
			SessionID: "claude-extra", MachineID: "box", Agent: "claude", Status: proto.StatusDone, State: proto.StateIdle, LastText: cleanReport, UpdatedAt: now,
		})
		hub.resumeFakeHub.mu.Unlock()
		hub.setConvItems("claude-extra",
			proto.Item{Role: "user", Kind: proto.KindText, Text: "Follow up", TS: now.Add(-time.Minute)},
			proto.Item{Role: "assistant", Kind: proto.KindText, Text: cleanReport, TS: now},
		)

		// Reload so Service sees the newly linked worker from the store.
		reloaded := newService(assistant.Options{
			Hub:     hub,
			Devices: &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: hub.readonlyFollowupHub}, hub: hub},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
		out, err := runToolJSON(t, reloaded, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Attempt accept with mixed workers",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		})
		if err == nil || !strings.Contains(err.Error(), "findings_required") {
			t.Fatalf("expected fail-closed findings_required when an unmarked/channel-capable worker is active, got err=%v out=%s", err, out)
		}
	})

	t.Run("multi_issue_report_stays_strictly_gated_even_without_verified_report_channel", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", DisplayName: "Codex", PromptOptional: true, RunHere: true}},
			"",
			proto.EngineT3Code,
		)
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Multi-issue audit on T3 Codex", "codex", map[string]any{
			"multi_issue_report": true,
		})
		assertNoReportChannelSession(t, store, todoID, sid)
		finishWorkerSession(hub, sid, cleanReport)

		out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Attempt accept on multi_issue_report",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		})
		if err == nil {
			t.Fatalf("expected multi_issue_report task to remain blocked without structured investigation report, got out=%s", out)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "investigation") {
			t.Fatalf("expected investigation findings gate error, got: %v", err)
		}
	})

	t.Run("acceptgap_still_blocks_no_channel_readonly_worker_with_unclosed_missing_items", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", DisplayName: "Codex", PromptOptional: true, RunHere: true}},
			"",
			proto.EngineT3Code,
		)
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Audit with missing scope", "codex", nil)
		assertNoReportChannelSession(t, store, todoID, sid)
		finishWorkerSession(hub, sid, closeoutReport("Missing", "Database migration scripts were not inspected."))

		out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Accepted despite missing items.",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": "Summary read"}},
		})
		if err == nil {
			t.Fatalf("expected acceptgap to block acceptance when Closeout Missing is unresolved, got out=%s", out)
		}
		if strings.Contains(err.Error(), "findings_required") {
			t.Fatalf("expected acceptgap error rather than findings_required, got: %v", err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "missing") && !strings.Contains(strings.ToLower(err.Error()), "gap") && !strings.Contains(strings.ToLower(err.Error()), "deferred") {
			t.Fatalf("unexpected error from acceptgap check: %v", err)
		}
	})

	t.Run("leader_review_unblocks_confirmed_no_channel_readonly_worker_and_keeps_unmarked_fail_closed", func(t *testing.T) {
		fx, store := newLegacyFindingsFixture(t)
		now := time.Now().UTC().Truncate(time.Second)

		// Seed leader task and two read-only child tasks supervised by the leader.
		for _, row := range []db.TodoRow{
			{ID: "todo_lead", Title: "Lead audit", Origin: "conv1", ItemType: db.ItemTypeTask, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
			{ID: "todo_ro_nochan", Title: "Child no-channel audit", Origin: "box/lead_sess", ItemType: db.ItemTypeTask, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)},
			{ID: "todo_ro_unmarked", Title: "Child unmarked audit", Origin: "box/lead_sess", ItemType: db.ItemTypeTask, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)},
		} {
			if err := store.CreateTodo(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		for _, sup := range []db.TodoSupervisionRow{
			{TodoID: "todo_lead", Supervisor: "conv1", SupervisorSource: "manual", Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-2 * time.Hour)},
			{TodoID: "todo_ro_nochan", Supervisor: "box/lead_sess", SupervisorSource: "manual", State: "pending_review", DoneWhen: []string{"Audit summary reported"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-30 * time.Minute)},
			{TodoID: "todo_ro_unmarked", Supervisor: "box/lead_sess", SupervisorSource: "manual", State: "pending_review", DoneWhen: []string{"Audit summary reported"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-30 * time.Minute)},
		} {
			if err := store.PutTodoSupervision(t.Context(), sup); err != nil {
				t.Fatal(err)
			}
		}
		store.mu.Lock()
		store.agents = append(store.agents,
			db.TodoAgentRow{TodoID: "todo_lead", MachineID: "box", SessionID: "lead_sess", Source: "leader", LinkedAt: now.Add(-2 * time.Hour)},
			db.TodoAgentRow{TodoID: "todo_ro_nochan", MachineID: "box", SessionID: "worker_nochan", Source: "worker", Via: "todo_lead", LinkedAt: now.Add(-30 * time.Minute)},
			db.TodoAgentRow{TodoID: "todo_ro_unmarked", MachineID: "box", SessionID: "worker_unmarked", Source: "worker", Via: "todo_lead", LinkedAt: now.Add(-30 * time.Minute)},
		)
		store.mu.Unlock()
		if err := store.PutSetting(t.Context(), db.TodoStagesKey, map[string]any{
			"todo_ro_nochan":   map[string]any{"readonly": true, "no_report_channel_sessions": []string{"box/worker_nochan"}},
			"todo_ro_unmarked": map[string]any{"readonly": true},
		}); err != nil {
			t.Fatal(err)
		}
		fx.hub.setSessions("box",
			proto.Session{SessionID: "lead_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
			proto.Session{SessionID: "worker_nochan", MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app", LastText: cleanReport},
			proto.Session{SessionID: "worker_unmarked", MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app", LastText: cleanReport},
		)
		fx.hub.setConvItems("worker_nochan",
			proto.Item{Role: "user", Kind: proto.KindText, Text: "Audit", TS: now.Add(-time.Minute)},
			proto.Item{Role: "assistant", Kind: proto.KindText, Text: cleanReport, TS: now},
		)
		fx.hub.setConvItems("worker_unmarked",
			proto.Item{Role: "user", Kind: proto.KindText, Text: "Audit", TS: now.Add(-time.Minute)},
			proto.Item{Role: "assistant", Kind: proto.KindText, Text: cleanReport, TS: now},
		)

		// Confirmed no-channel child accepts cleanly under leader review.
		okRes := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
			`{"todo_id":"todo_ro_nochan","verdict":"accepted","note":"Verified no-channel audit","checks":[{"criterion":"Audit summary reported","met":true,"evidence":"Audit complete"}]}`))
		if okRes.IsError {
			t.Fatalf("leader task_review on confirmed no-channel read-only child failed: %s", toolResultText(okRes))
		}
		if row, err := store.GetTodo(t.Context(), "todo_ro_nochan"); err != nil || row.DoneAt == nil {
			t.Fatalf("expected closed confirmed no-channel child, row=%+v err=%v", row, err)
		}

		// Unmarked child stays fail-closed under leader review.
		refused := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
			`{"todo_id":"todo_ro_unmarked","verdict":"accepted","note":"Attempt accept unmarked child","checks":[{"criterion":"Audit summary reported","met":true,"evidence":"Audit complete"}]}`))
		if !refused.IsError || !strings.Contains(toolResultText(refused), "findings_required") {
			t.Fatalf("expected leader task_review on unmarked read-only child to fail closed with findings_required, got: %+v", refused)
		}

		// Leader can also record controlled supervisor-verified findings when its stopped read-only worker had no report channel.
		supRes := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
			`{"todo_id":"todo_ro_unmarked","verdict":"findings","findings_review":{"report_channel_unavailable_reason":"Worker sandbox blocked report_to_supervisor CLI at runtime","findings":[]}}`))
		if supRes.IsError {
			t.Fatalf("leader supervisor findings supplement failed: %s", toolResultText(supRes))
		}
		okAfterSup := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
			`{"todo_id":"todo_ro_unmarked","verdict":"accepted","note":"Accepted after supervisor-verified clean findings","checks":[{"criterion":"Audit summary reported","met":true,"evidence":"Audit complete"}]}`))
		if okAfterSup.IsError {
			t.Fatalf("leader task_review after supplement failed: %s", toolResultText(okAfterSup))
		}
		if row, err := store.GetTodo(t.Context(), "todo_ro_unmarked"); err != nil || row.DoneAt == nil {
			t.Fatalf("expected closed leader child after supplement, row=%+v err=%v", row, err)
		}
	})

	t.Run("released_no_report_channel_worker_accepts_when_active_workers_zero", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", DisplayName: "Codex", PromptOptional: true, RunHere: true}},
			"",
			proto.EngineT3Code,
		)
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Audit released worker", "codex", nil)
		finishWorkerSession(hub, sid, cleanReport)

		// Release the confirmed no-report-channel worker so active non-review workers == 0 (#39513).
		releasedAt := time.Now().UTC().Add(6 * time.Second).Truncate(time.Second)
		store.mu.Lock()
		for i := range store.agents {
			if store.agents[i].TodoID == todoID && store.agents[i].SessionID == sid {
				store.agents[i].ReleasedAt = &releasedAt
			}
		}
		store.mu.Unlock()

		reloaded := newService(assistant.Options{
			Hub:     hub,
			Devices: &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: hub.readonlyFollowupHub}, hub: hub},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
		if out, err := runToolJSON(t, reloaded, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Audit verified after worker exited and was released.",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		}); err != nil {
			t.Fatalf("task_review(accepted) after confirmed no-channel worker release failed: %v (%s)", err, out)
		}
		if row, err := store.GetTodo(t.Context(), todoID); err != nil || row.DoneAt == nil {
			t.Fatalf("expected closed to-do after released worker acceptance, row=%+v err=%v", row, err)
		}
	})

	t.Run("released_mixed_or_dismissed_workers_stay_fail_closed", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc", DisplayName: "Codex", PromptOptional: true, RunHere: true}},
			"",
			proto.EngineT3Code,
		)
		todoMixed, sidMixed := dispatchReadonlyTask(t, s, hub, "Audit mixed released", "codex", nil)
		assertNoReportChannelSession(t, store, todoMixed, sidMixed)
		finishWorkerSession(hub, sidMixed, cleanReport)

		todoDismissed, sidDismissed := dispatchReadonlyTask(t, s, hub, "Audit dismissed worker", "codex", nil)
		assertNoReportChannelSession(t, store, todoDismissed, sidDismissed)
		finishWorkerSession(hub, sidDismissed, cleanReport)

		releasedAt := time.Now().UTC().Add(6 * time.Second).Truncate(time.Second)
		store.mu.Lock()
		for i := range store.agents {
			switch {
			case store.agents[i].TodoID == todoMixed && store.agents[i].SessionID == sidMixed:
				store.agents[i].ReleasedAt = &releasedAt
			case store.agents[i].TodoID == todoDismissed && store.agents[i].SessionID == sidDismissed:
				store.agents[i].DismissedAt = &releasedAt
			}
		}
		// Add an unmarked released worker to todoMixed.
		store.agents = append(store.agents, db.TodoAgentRow{
			TodoID: todoMixed, MachineID: "box", SessionID: "claude-released-unmarked",
			Agent: "claude", Source: "manual", LinkedAt: releasedAt.Add(-time.Minute), ReleasedAt: &releasedAt,
		})
		store.mu.Unlock()

		reloaded := newService(assistant.Options{
			Hub:     hub,
			Devices: &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: hub.readonlyFollowupHub}, hub: hub},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
		for _, id := range []string{todoMixed, todoDismissed} {
			out, err := runToolJSON(t, reloaded, "conv1", "task_review", map[string]any{
				"todo_id": id,
				"verdict": "accepted",
				"outcome": "done",
				"note":    "Attempt accept",
				"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
			})
			if err == nil || !strings.Contains(err.Error(), "findings_required") {
				t.Fatalf("todo %s: expected fail-closed findings_required, got err=%v out=%s", id, err, out)
			}
		}
	})

	t.Run("outcome_cannot_exempts_unreported_readonly_task_but_preserves_reported_findings", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "claude", Agent: "claude", Source: "zshrc"}},
			"/usr/local/bin/personad",
			"",
		)
		// 1. Unreported read-only task: outcome=done fails with findings_required, outcome=cannot succeeds.
		todoBlocked, sidBlocked := dispatchReadonlyTask(t, s, hub, "Blocked readonly audit", "claude", nil)
		finishWorkerSession(hub, sidBlocked, "Target environment credentials are unavailable; audit cannot complete.")

		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoBlocked,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Attempt done without findings",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": "none"}},
		}); err == nil || !strings.Contains(err.Error(), "findings_required") {
			t.Fatalf("outcome=done expected findings_required, got err=%v out=%s", err, out)
		}

		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoBlocked,
			"verdict": "accepted",
			"outcome": "cannot",
			"reason":  "Target environment is inaccessible from this host.",
			"note":    "Could not complete audit due to missing environment access.",
		}); err != nil {
			t.Fatalf("outcome=cannot on unreported read-only task failed: %v (%s)", err, out)
		}
		if row, err := store.GetTodo(t.Context(), todoBlocked); err != nil || row.DoneAt == nil {
			t.Fatalf("expected closed to-do after outcome=cannot, row=%+v err=%v", row, err)
		}

		// 2. Read-only task with ALREADY REPORTED findings: outcome=cannot MUST still enforce findings review.
		todoReported, sidReported := dispatchReadonlyTask(t, s, hub, "Blocked audit with finding", "claude", nil)
		finishWorkerSession(hub, sidReported, "Found an open issue before hitting blocker.")
		rep := callAgentTool(t, s, "box", sidReported, "report_to_supervisor", json.RawMessage(
			`{"kind":"done","text":"Partial audit found a critical bug before hitting access wall.","findings":[{"id":"f1","summary":"Auth bypass on admin route","next":"Restrict admin route to authenticated owners","source":"server/admin.go:12"}]}`))
		if rep.IsError {
			t.Fatalf("report_to_supervisor failed: %+v", rep)
		}
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoReported,
			"verdict": "accepted",
			"outcome": "cannot",
			"reason":  "Remaining endpoints inaccessible.",
			"note":    "Attempt cannot without disposing reported finding",
		}); err == nil {
			t.Fatalf("expected outcome=cannot to remain blocked when reported findings are unreviewed, got out=%s", out)
		}
	})

	t.Run("supervisor_findings_supplement_unblocks_runtime_blocked_readonly_worker", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}},
			"/usr/local/bin/personad",
			"",
		)
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Codex runtime-blocked sandbox audit", "codex", nil)

		// While the worker is still actively executing, supervisor supplement must be refused.
		hub.resumeFakeHub.mu.Lock()
		for i := range hub.resumeFakeHub.sessions["box"] {
			if hub.resumeFakeHub.sessions["box"][i].SessionID == sid {
				hub.resumeFakeHub.sessions["box"][i].Status = proto.StatusWorking
				hub.resumeFakeHub.sessions["box"][i].State = proto.StateWorking
			}
		}
		hub.resumeFakeHub.mu.Unlock()
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "findings",
			"findings_review": map[string]any{
				"report_channel_unavailable_reason": "Worker sandbox blocked CLI report channel",
				"findings":                          []any{},
			},
		}); err == nil || !strings.Contains(err.Error(), "still executing") {
			t.Fatalf("expected supplement refusal while worker is still executing, got err=%v out=%s", err, out)
		}

		// Once the worker stops/finishes, bare acceptance still fails closed with findings_required
		// and advertises the supervisor supplement path.
		finishWorkerSession(hub, sid, cleanReport)
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Attempt bare accept",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		}); err == nil || !strings.Contains(err.Error(), "findings_required") || !strings.Contains(err.Error(), "report_channel_unavailable_reason") {
			t.Fatalf("expected findings_required with supplement guidance, got err=%v out=%s", err, out)
		}

		// Explicit supervisor supplement records auditable clean findings v1 (accepting version: 1 per pinned schema) and unblocks acceptance.
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "findings",
			"findings_review": map[string]any{
				"version":                           1,
				"report_channel_unavailable_reason": "Codex read-only sandbox blocked persona_reports CLI at runtime",
				"findings":                          []any{},
			},
		}); err != nil || !strings.Contains(out, "version 1") {
			t.Fatalf("supervisor clean findings supplement failed: err=%v out=%s", err, out)
		}

		// Re-supplementing over an existing report must be refused.
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "findings",
			"findings_review": map[string]any{
				"report_channel_unavailable_reason": "Duplicate attempt",
				"findings":                          []any{},
			},
		}); err == nil || !strings.Contains(err.Error(), "already has a findings report") {
			t.Fatalf("expected refusal when overwriting existing findings report, got err=%v out=%s", err, out)
		}

		// Acceptance now succeeds cleanly.
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Verified clean audit after supervisor findings confirmation.",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		}); err != nil {
			t.Fatalf("task_review(accepted) after supervisor supplement failed: %v (%s)", err, out)
		}
		if row, err := store.GetTodo(t.Context(), todoID); err != nil || row.DoneAt == nil {
			t.Fatalf("expected closed to-do after supplement acceptance, row=%+v err=%v", row, err)
		}
	})

	t.Run("supervisor_nonempty_findings_supplement_still_enforces_disposition_gate", func(t *testing.T) {
		s, hub, _ := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}},
			"/usr/local/bin/personad",
			"",
		)
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Codex runtime-blocked audit with finding", "codex", nil)
		finishWorkerSession(hub, sid, "Found 1 issue: missing timeout on HTTP client.")

		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "findings",
			"findings_review": map[string]any{
				"report_channel_unavailable_reason": "Worker sandbox blocked CLI report channel",
				"findings": []map[string]any{{
					"id":      "f1",
					"summary": "Missing timeout on outbound HTTP client",
					"next":    "Add a 30s timeout to the outbound HTTP client",
					"source":  "server/client.go:42",
				}},
			},
		}); err != nil || !strings.Contains(out, "Recorded 1 supervisor-verified finding") {
			t.Fatalf("supervisor non-empty findings supplement failed: err=%v out=%s", err, out)
		}

		// Acceptance MUST stay blocked until the recorded finding is explicitly reviewed and disposed.
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Attempt accept before disposing supplemented finding",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": "Found 1 issue"}},
		}); err == nil {
			t.Fatalf("expected acceptance to stay blocked until supplemented finding is disposed, got out=%s", out)
		}
	})

	t.Run("direct_terminal_codex_unverified_channel_does_not_optimistically_mark_verified", func(t *testing.T) {
		s, hub, store := newNoReportChannelEnv(t,
			[]proto.Launcher{{Name: "codex", Agent: "codex", Source: "zshrc"}},
			"/usr/local/bin/personad",
			"",
		)
		unverified := false
		hub.readonlyChannelVerified = &unverified
		todoID, sid := dispatchReadonlyTask(t, s, hub, "Direct terminal Codex unverified channel", "codex", nil)
		finishWorkerSession(hub, sid, cleanReport)

		var stages map[string]struct {
			Readonly                bool     `json:"readonly"`
			NoReportChannelSessions []string `json:"no_report_channel_sessions"`
		}
		ok, err := store.Setting(t.Context(), db.TodoStagesKey, &stages)
		if err != nil || !ok || !stages[todoID].Readonly || len(stages[todoID].NoReportChannelSessions) != 1 || stages[todoID].NoReportChannelSessions[0] != "box/"+sid {
			t.Fatalf("unverified direct terminal did not record no_report_channel_sessions: %+v (ok=%v, err=%v)", stages[todoID], ok, err)
		}
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoID,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Verified clean audit without verified direct terminal channel.",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		}); err != nil {
			t.Fatalf("acceptance blocked despite readonly_report_channel_verified=false: %v (%s)", err, out)
		}

		// When the node reports readonly_report_channel_verified=true, findings_required stays enforced.
		verified := true
		hub.readonlyChannelVerified = &verified
		todoVerified, sidVerified := dispatchReadonlyTask(t, s, hub, "Direct terminal Codex verified channel", "codex", nil)
		finishWorkerSession(hub, sidVerified, cleanReport)
		if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todoVerified,
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Attempt bare accept on verified channel",
			"checks":  []map[string]any{{"criterion": "Audit summary reported", "met": true, "evidence": cleanReport}},
		}); err == nil || !strings.Contains(err.Error(), "findings_required") {
			t.Fatalf("expected findings_required when readonly_report_channel_verified=true, got err=%v out=%s", err, out)
		}
	})
}
