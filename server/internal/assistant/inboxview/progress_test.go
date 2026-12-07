package inboxview_test

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

type stubTaskWorkspaceModule struct{}

func (stubTaskWorkspaceModule) Info() modapi.Info {
	return modapi.Info{
		ID:      "task-workspace",
		API:     modapi.API,
		Origin:  modapi.OriginBuiltin,
		Default: modapi.DefaultOn,
		Feature: "module.task-workspace",
	}
}

func (stubTaskWorkspaceModule) Register(modapi.Host) error { return nil }

func requestLang[T any](t *testing.T, s *assistant.Service, method, path, body, role, lang string, status int) T {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if lang != "" {
		req.Header.Set("Accept-Language", lang)
	}
	req.Header.Set(assistant.RoleHeader, role)
	res := httptest.NewRecorder()
	s.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s (lang=%q) returned %d, want %d: %s", method, path, lang, res.Code, status, res.Body)
	}
	var out T
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return out
}

func TestFormatTaskStatusLineTrilingualAndPureCore(t *testing.T) {
	wsRow := db.TaskWorkspaceProgressRow{
		TaskID:          "t1",
		ProgressState:   string(w.TaskProgressWorking),
		ProgressSummary: "Running regression suite\nacross auth",
		ProgressOn:      "auth tests",
	}
	workingTask := w.TaskSummary{ID: "t1", Title: "Fix auth", Phase: w.CoreTaskPhaseWorking}
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "Payments · Working · Running regression suite across auth"},
		{i18n.ZhHans, "Payments · 处理中 · Running regression suite across auth"},
		{i18n.Ja, "Payments · 作業中 · Running regression suite across auth"},
	} {
		if got := inboxview.FormatTaskStatusLine(tc.lang, workingTask, wsRow, "Payments"); got != tc.want {
			t.Errorf("workspace working (%s): got %q, want %q", tc.lang, got, tc.want)
		}
	}

	// ProgressOn fallback when ProgressSummary is empty.
	onOnly := db.TaskWorkspaceProgressRow{ProgressState: string(w.TaskProgressStuck), ProgressOn: "CI runner"}
	if got := inboxview.FormatTaskStatusLine(i18n.En, workingTask, onOnly, ""); got != "Stuck · CI runner" {
		t.Fatalf("progress_on fallback: got %q", got)
	}
	// Waiting-on-you and done-for-review workspace states.
	if got := inboxview.FormatTaskStatusLine(i18n.ZhHans, workingTask, db.TaskWorkspaceProgressRow{ProgressState: string(w.TaskProgressWaitingOnYou)}, ""); got != "等你确认" {
		t.Fatalf("waiting_on_you zh-Hans: got %q", got)
	}
	if got := inboxview.FormatTaskStatusLine(i18n.Ja, workingTask, db.TaskWorkspaceProgressRow{ProgressState: string(w.TaskProgressDoneForReview)}, ""); got != "確認待ち" {
		t.Fatalf("done_for_review ja: got %q", got)
	}

	// Terminal Core Task overrides stale open workspace progress.
	doneTask := w.TaskSummary{ID: "t1", Phase: w.CoreTaskPhaseDone}
	if got := inboxview.FormatTaskStatusLine(i18n.En, doneTask, wsRow, "Payments"); got != "Done" {
		t.Fatalf("terminal done should ignore stale workspace row, got %q", got)
	}
	cancelTask := w.TaskSummary{ID: "t1", Phase: w.CoreTaskPhaseCancelled}
	if got := inboxview.FormatTaskStatusLine(i18n.ZhHans, cancelTask, wsRow, "Payments"); got != "已取消" {
		t.Fatalf("terminal cancelled zh-Hans: got %q", got)
	}

	// Pure Core fallback across all phases, idle reasons, and wait kinds.
	pureCoreCases := []struct {
		name string
		lang i18n.Lang
		task w.TaskSummary
		want string
	}{
		{"idle bare en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseIdle}, "Idle"},
		{"idle not_started en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseIdle, Idle: &w.CoreTaskIdle{Reason: w.CoreTaskIdleReasonNotStarted}}, "Not started"},
		{"idle queued zh", i18n.ZhHans, w.TaskSummary{Phase: w.CoreTaskPhaseIdle, Idle: &w.CoreTaskIdle{Reason: w.CoreTaskIdleReasonQueued}}, "排队中"},
		{"idle start_failed ja", i18n.Ja, w.TaskSummary{Phase: w.CoreTaskPhaseIdle, Idle: &w.CoreTaskIdle{Reason: w.CoreTaskIdleReasonStartFailed}}, "開始できませんでした"},
		{"idle finished en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseIdle, Idle: &w.CoreTaskIdle{Reason: w.CoreTaskIdleReasonFinished}}, "Agent finished"},
		{"idle stopped en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseIdle, Idle: &w.CoreTaskIdle{Reason: w.CoreTaskIdleReasonStopped}}, "Stopped"},
		{"idle offline en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseIdle, Idle: &w.CoreTaskIdle{Reason: w.CoreTaskIdleReasonComputerOffline}}, "Computer offline"},
		{"working en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseWorking}, "Working"},
		{"pending_review en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhasePendingReview}, "Ready for review"},
		{"needs_you reason en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseNeedsYou, Wait: &w.CoreTaskWait{Kind: w.TaskWaitKindUser, Reason: "Confirm rollout"}}, "Needs you · Confirm rollout"},
		{"wait external en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseWaiting, Wait: &w.CoreTaskWait{Kind: w.TaskWaitKindExternal, Reason: "CI checks"}}, "Waiting externally · CI checks"},
		{"wait dep zh", i18n.ZhHans, w.TaskSummary{Phase: w.CoreTaskPhaseWaiting, Wait: &w.CoreTaskWait{Kind: w.TaskWaitKindDependency}}, "等待前置任务"},
		{"wait date ja", i18n.Ja, w.TaskSummary{Phase: w.CoreTaskPhaseWaiting, Wait: &w.CoreTaskWait{Kind: w.TaskWaitKindDate}}, "予定時刻待ち"},
		{"wait agent en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseWaiting, Wait: &w.CoreTaskWait{Kind: w.TaskWaitKindAgent}}, "Waiting on Agent"},
		{"wait usage_limit en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseWaiting, Wait: &w.CoreTaskWait{Kind: w.TaskWaitKindUsageLimit}}, "Paused by usage limit"},
		{"wait parked en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseWaiting, Wait: &w.CoreTaskWait{Kind: w.TaskWaitKindParked}}, "Paused"},
		{"wait bare en", i18n.En, w.TaskSummary{Phase: w.CoreTaskPhaseWaiting}, "Waiting"},
	}
	for _, tc := range pureCoreCases {
		if got := inboxview.FormatTaskStatusLine(tc.lang, tc.task, db.TaskWorkspaceProgressRow{}, ""); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOwnerDirectoryResolutionPriority(t *testing.T) {
	dir := inboxview.NewOwnerDirectory([]inboxview.DirectionRef{
		inboxview.NewDirectionRef("dir-pay", "Payments", "mac-pay", "dir-pay", false, false),
		inboxview.NewDirectionRef("dir-sup", "Core", "", "dir-sup", false, false),
		inboxview.NewDirectionRef("dir-out", "External", "mac-ext", "dir-out", true, false),
		inboxview.NewDirectionRef("dir-end", "Archived", "mac-end", "dir-end", false, true),
	}, "Persona", "mac-main", "main-sess")

	// 1. DirectionID wins over Supervisor and Origin.
	name, mid, sid := dir.Resolve(inboxview.NewTaskOwnerHints("dir-pay", "dir-sup", "main-sess", "mac-ag", "sess-ag"),
		db.TaskWorkspaceProgressRow{LaneMachineID: "mac-lane", LaneSessionID: "sess-lane"})
	if name != "Payments" || mid != "mac-pay" || sid != "dir-pay" {
		t.Fatalf("priority 1 (DirectionID): got (%q, %q, %q)", name, mid, sid)
	}

	// 2. Outside / ended directions are skipped; Supervisor wins next (inheriting mainMachineID when dir.machineID is empty).
	name, mid, sid = dir.Resolve(inboxview.NewTaskOwnerHints("dir-out", "dir-sup", "dir-end", "mac-ag", "sess-ag"),
		db.TaskWorkspaceProgressRow{LaneMachineID: "mac-lane", LaneSessionID: "sess-lane"})
	if name != "Core" || mid != "mac-main" || sid != "dir-sup" {
		t.Fatalf("priority 2 (Supervisor): got (%q, %q, %q)", name, mid, sid)
	}

	// 3. Origin matches active non-outside direction when DirectionID and Supervisor miss.
	name, mid, sid = dir.Resolve(inboxview.NewTaskOwnerHints("dir-end", "unknown", "dir-pay", "", ""), db.TaskWorkspaceProgressRow{})
	if name != "Payments" || mid != "mac-pay" || sid != "dir-pay" {
		t.Fatalf("priority 3 (Origin): got (%q, %q, %q)", name, mid, sid)
	}

	// 4. Fallback to task_workspace_tasks.(lane_machine_id, lane_session_id).
	name, mid, sid = dir.Resolve(inboxview.NewTaskOwnerHints("dir-out", "", "main-sess", "mac-ag", "sess-ag"),
		db.TaskWorkspaceProgressRow{LaneMachineID: "mac-lane", LaneSessionID: "sess-lane"})
	if name != "" || mid != "mac-lane" || sid != "sess-lane" {
		t.Fatalf("priority 4 (workspace lane): got (%q, %q, %q)", name, mid, sid)
	}

	// 5. Fallback to active non-failed task agent.
	name, mid, sid = dir.Resolve(inboxview.NewTaskOwnerHints("", "", "", "mac-ag", "sess-ag"), db.TaskWorkspaceProgressRow{})
	if name != "" || mid != "mac-ag" || sid != "sess-ag" {
		t.Fatalf("priority 5 (active agent): got (%q, %q, %q)", name, mid, sid)
	}

	// 6. Final fallback to cfg.Main.
	name, mid, sid = dir.Resolve(inboxview.NewTaskOwnerHints("", "", "", "", ""), db.TaskWorkspaceProgressRow{})
	if name != "Persona" || mid != "mac-main" || sid != "main-sess" {
		t.Fatalf("priority 6 (main): got (%q, %q, %q)", name, mid, sid)
	}

	// 7. Non-Main leader inherits defaultMachineID (cfg.MachineID) before mainMachineID.
	dirDefault := dir.WithDefaultMachine("mac-default")
	name, mid, sid = dirDefault.Resolve(inboxview.NewTaskOwnerHints("dir-sup", "", "", "", ""), db.TaskWorkspaceProgressRow{})
	if name != "Core" || mid != "mac-default" || sid != "dir-sup" {
		t.Fatalf("non-main default machine fallback: got (%q, %q, %q)", name, mid, sid)
	}

	// 8. Half-pair guard: workspace lane missing machine or session is skipped; direction with no machine clears routing pair.
	name, mid, sid = dir.Resolve(inboxview.NewTaskOwnerHints("", "", "", "", ""),
		db.TaskWorkspaceProgressRow{LaneSessionID: "sess-only"})
	if mid != "mac-main" || sid != "main-sess" {
		t.Fatalf("lane missing machine should be skipped to main, got (%q, %q, %q)", name, mid, sid)
	}
	name, mid, sid = dir.Resolve(inboxview.NewTaskOwnerHints("", "", "", "", ""),
		db.TaskWorkspaceProgressRow{LaneMachineID: "mac-only"})
	if mid != "mac-main" || sid != "main-sess" {
		t.Fatalf("lane missing session should be skipped to main, got (%q, %q, %q)", name, mid, sid)
	}
	noMachineDir := inboxview.NewOwnerDirectory([]inboxview.DirectionRef{
		inboxview.NewDirectionRef("dir-nomac", "NoMac", "", "dir-nomac", false, false),
	}, "Persona", "", "main-sess")
	name, mid, sid = noMachineDir.Resolve(inboxview.NewTaskOwnerHints("dir-nomac", "", "", "", ""), db.TaskWorkspaceProgressRow{})
	if name != "NoMac" || mid != "" || sid != "" {
		t.Fatalf("direction with no machine must clear both routing IDs, got (%q, %q, %q)", name, mid, sid)
	}
	name, mid, sid = noMachineDir.Resolve(inboxview.NewTaskOwnerHints("", "", "", "", ""), db.TaskWorkspaceProgressRow{})
	if mid != "" || sid != "" {
		t.Fatalf("main with no machine must not emit half-pair, got (%q, %q, %q)", name, mid, sid)
	}

	// 9. Outside, ended, archived, and machine-scoped deleted sessions are rejected in workspace lane & agent fallbacks.
	filtered := dir.WithInactive("archived-lane").WithInactivePair("mac-del", "deleted-lane")
	for _, lane := range []db.TaskWorkspaceProgressRow{
		{LaneMachineID: "mac-ext", LaneSessionID: "dir-out"},
		{LaneMachineID: "mac-end", LaneSessionID: "dir-end"},
		{LaneMachineID: "mac-any", LaneSessionID: "archived-lane"},
		{LaneMachineID: "mac-del", LaneSessionID: "deleted-lane"},
	} {
		name, mid, sid = filtered.Resolve(inboxview.NewTaskOwnerHints("", "", "", "", ""), lane)
		if sid == wireids.SessionID(lane.LaneSessionID) || mid != "mac-main" || sid != "main-sess" {
			t.Fatalf("inactive lane %+v must be skipped to main, got (%q, %q, %q)", lane, name, mid, sid)
		}
	}
	// Same session ID on a different machine is NOT evicted by a machine-scoped deletion.
	name, mid, sid = filtered.Resolve(inboxview.NewTaskOwnerHints("", "", "", "", ""),
		db.TaskWorkspaceProgressRow{LaneMachineID: "mac-alive", LaneSessionID: "deleted-lane"})
	if mid != "mac-alive" || sid != "deleted-lane" {
		t.Fatalf("live machine lane should remain routable, got (%q, %q, %q)", name, mid, sid)
	}
	// Workspace lane matching mainSessionID inherits mainName.
	name, mid, sid = dir.Resolve(inboxview.NewTaskOwnerHints("", "", "", "", ""),
		db.TaskWorkspaceProgressRow{LaneMachineID: "mac-main", LaneSessionID: "main-sess"})
	if name != "Persona" || mid != "mac-main" || sid != "main-sess" {
		t.Fatalf("main lane should inherit mainName, got (%q, %q, %q)", name, mid, sid)
	}
	// Inactive active-agent session is skipped cleanly.
	name, mid, sid = filtered.Resolve(inboxview.NewTaskOwnerHints("", "", "", "mac-any", "archived-lane"), db.TaskWorkspaceProgressRow{})
	if mid != "mac-main" || sid != "main-sess" {
		t.Fatalf("archived active-agent session must be skipped, got (%q, %q, %q)", name, mid, sid)
	}
}

func TestInboxProgressProjectionBatchAndLanguageDelta(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	progAt := now.Add(-2 * time.Minute)

	// Configure main conversation and one non-outside leader direction.
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":       "main-conv",
		"machine_id": "mac-hub",
		"leaders":    []string{"leader-pay"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.directions", map[string]any{
		"leader-pay": map[string]any{
			"machine_id": "mac-pay",
			"name":       "Payments",
			"by":         "user",
			"at":         now.Add(-time.Hour),
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Create two open tasks: one owned by leader-pay (with workspace progress), one suggested with lane fallback.
	for _, row := range []db.TodoRow{
		{ID: "t-confirmed", Title: "Fix checkout", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask, DirectionID: "leader-pay"},
		{ID: "t-suggested", Title: "Audit webhooks", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	// Seed task_workspace_tasks rolling progress via direct SQL-backed store method.
	if err := st.WriteProgress(ctx, db.ProgressWrite{
		TaskID: "t-confirmed",
		Progress: &db.TaskProgressRow{
			Summary: "Replaying payment retry tests",
			State:   string(w.TaskProgressWorking),
			On:      "PR #42",
			RunID:   "run-1",
			At:      progAt,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteProgress(ctx, db.ProgressWrite{
		TaskID: "t-suggested",
		Progress: &db.TaskProgressRow{
			Summary: "Waiting for webhook replay approval",
			State:   string(w.TaskProgressWaitingOnYou),
			On:      "deploy",
			RunID:   "run-2",
			At:      progAt,
		},
	}); err != nil {
		t.Fatal(err)
	}

	item1 := newItem("inbox-1", now)
	item1.Agent = &assistant.InboxAgent{TodoID: "t-confirmed"}
	item2 := newItem("inbox-2", now.Add(-time.Second))
	seedItems(t, st, item1, item2)
	if _, err := st.TaskLinks().CreateLink(ctx, db.TaskLinkRow{
		ID: "link-sugg-2", TaskID: "t-suggested", Kind: "inbox_item", ExternalRef: "inbox:inbox-2",
		TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"inbox-2"}`)},
		State:              db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	type page struct {
		Cursor string                `json:"cursor"`
		Delta  bool                  `json:"delta"`
		Items  []assistant.InboxItem `json:"items"`
	}

	// 1. Pure Core mode (task-workspace module NOT loaded): 0 progress DB queries, graceful degradation.
	coreSvc := newService(st)
	st.progressReads = 0
	coreList := requestLang[page](t, coreSvc, "GET", "/api/v1/inbox?since=0", "", "", "en", 200)
	if st.progressReads != 0 {
		t.Fatalf("Pure Core must issue 0 task_workspace_tasks queries, got %d", st.progressReads)
	}
	byID := map[string]assistant.InboxItem{}
	for _, it := range coreList.Items {
		byID[it.ID] = it
	}
	if got := byID["inbox-1"].LinkedTasks; len(got) != 1 || got[0].ProgressState != "" || got[0].LeaderName != "Payments" ||
		got[0].LeaderMachineID != wireids.MachineID("mac-pay") || got[0].LeaderSessionID != wireids.SessionID("leader-pay") ||
		got[0].StatusLine != "Payments · Not started" {
		t.Fatalf("Pure Core inbox-1 projection: %+v", got)
	}

	// 2. Task Workspace ON: exactly 1 batched query across both items (0 N+1), populates all 8 fields.
	wsSvc := assistant.New(assistant.Options{
		Hub:     testHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{stubTaskWorkspaceModule{}},
	})
	st.progressReads = 0
	enPage := requestLang[page](t, wsSvc, "GET", "/api/v1/inbox?since=0", "", "", "en", 200)
	if st.progressReads != 1 {
		t.Fatalf("Task Workspace ON must issue exactly 1 batch progress query, got %d", st.progressReads)
	}
	if enPage.Delta || enPage.Cursor == "" {
		t.Fatalf("initial since=0 page: delta=%v cursor=%q", enPage.Delta, enPage.Cursor)
	}
	byID = map[string]assistant.InboxItem{}
	for _, it := range enPage.Items {
		byID[it.ID] = it
	}
	cTask := byID["inbox-1"].LinkedTasks[0]
	if cTask.ProgressState != w.TaskProgressWorking || cTask.ProgressSummary != "Replaying payment retry tests" ||
		cTask.ProgressOn != "PR #42" || !cTask.ProgressAt.Equal(progAt) ||
		cTask.LeaderName != "Payments" || cTask.LeaderMachineID != "mac-pay" || cTask.LeaderSessionID != "leader-pay" ||
		cTask.StatusLine != "Payments · Working · Replaying payment retry tests" || cTask.LinkState != w.TaskLinkStateConfirmed {
		t.Fatalf("confirmed task workspace projection: %+v", cTask)
	}
	sTask := byID["inbox-2"].LinkedTasks[0]
	if sTask.LinkState != w.TaskLinkStateSuggested || sTask.ProgressState != w.TaskProgressWaitingOnYou ||
		sTask.LeaderName != "Persona" || sTask.LeaderMachineID != "mac-hub" || sTask.LeaderSessionID != "main-conv" ||
		sTask.StatusLine != "Persona · Waiting on you · Waiting for webhook replay approval" {
		t.Fatalf("suggested task workspace projection: %+v", sTask)
	}

	// 3. Language-aware delta cache: switching Accept-Language with the previous cursor must NOT reuse English snapshot.
	zhPage := requestLang[page](t, wsSvc, "GET", "/api/v1/inbox?since="+enPage.Cursor, "", "", "zh-Hans", 200)
	if zhPage.Delta || len(zhPage.Items) != 2 {
		t.Fatalf("language switch en->zh-Hans must return full snapshot, got delta=%v items=%d", zhPage.Delta, len(zhPage.Items))
	}
	zhByID := map[string]assistant.InboxItem{}
	for _, it := range zhPage.Items {
		zhByID[it.ID] = it
	}
	if got := zhByID["inbox-1"].LinkedTasks[0].StatusLine; got != "Payments · 处理中 · Replaying payment retry tests" {
		t.Fatalf("zh-Hans status_line: got %q", got)
	}
	jaPage := requestLang[page](t, wsSvc, "GET", "/api/v1/inbox?since="+zhPage.Cursor, "", "", "ja", 200)
	if jaPage.Delta || len(jaPage.Items) != 2 {
		t.Fatalf("language switch zh-Hans->ja must return full snapshot, got delta=%v items=%d", jaPage.Delta, len(jaPage.Items))
	}
	jaByID := map[string]assistant.InboxItem{}
	for _, it := range jaPage.Items {
		jaByID[it.ID] = it
	}
	if got := jaByID["inbox-1"].LinkedTasks[0].StatusLine; got != "Payments · 作業中 · Replaying payment retry tests" {
		t.Fatalf("ja status_line: got %q", got)
	}
	// Repeating the same language with the new cursor hits the delta cache cleanly.
	jaSame := requestLang[page](t, wsSvc, "GET", "/api/v1/inbox?since="+jaPage.Cursor, "", "", "ja", 200)
	if !jaSame.Delta || len(jaSame.Items) != 0 {
		t.Fatalf("same-language delta hit expected delta=true items=0, got delta=%v items=%d", jaSame.Delta, len(jaSame.Items))
	}

	// 4. Role guard: non-owner ("extension") role must receive zero projections.
	extDetail := requestLang[assistant.InboxItem](t, wsSvc, "GET", "/api/v1/inbox/inbox-1", "", "extension", "en", 200)
	if len(extDetail.LinkedTasks) != 0 {
		t.Fatalf("extension role must not receive task projections: %+v", extDetail.LinkedTasks)
	}

	// 5. Fail-open when ListTaskWorkspaceProgress returns an error: degrades cleanly to Core Task StatusLine.
	st.progressErr = errors.New("temporary db hiccup")
	defer func() { st.progressErr = nil }()
	degraded := requestLang[assistant.InboxItem](t, wsSvc, "GET", "/api/v1/inbox/inbox-1", "", "", "en", 200)
	if len(degraded.LinkedTasks) != 1 || degraded.LinkedTasks[0].ProgressState != "" || degraded.LinkedTasks[0].StatusLine != "Payments · Not started" {
		t.Fatalf("fail-open degradation mismatch: %+v", degraded.LinkedTasks)
	}
}

func TestInboxOwnerDirectoryFiltersArchivedAndDeletedLeaders(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":            "main-conv",
		"machine_id":      "mac-default",
		"main_machine_id": "mac-main",
		"leaders":         []string{"leader-archived", "leader-deleted", "leader-active"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.directions", map[string]any{
		"leader-archived": map[string]any{"machine_id": "mac-arc", "name": "Archived Team", "by": "user", "at": now.Add(-time.Hour)},
		"leader-deleted":  map[string]any{"machine_id": "mac-del", "name": "Deleted Team", "by": "user", "at": now.Add(-time.Hour)},
		"leader-active":   map[string]any{"name": "Active Team", "by": "user", "at": now.Add(-time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.archived", map[string]any{
		"leader-archived": map[string]any{"at": now.Add(-10 * time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.deleted_conversations", map[string]any{
		"mac-del:leader-deleted": map[string]any{"session_id": "leader-deleted", "machine_id": "mac-del", "at": now.Add(-10 * time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}

	for _, row := range []db.TodoRow{
		{ID: "t-arc", Title: "Task under archived", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask, DirectionID: "leader-archived"},
		{ID: "t-del", Title: "Task under deleted", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask, DirectionID: "leader-deleted"},
		{ID: "t-act", Title: "Task under active", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask, DirectionID: "leader-active"},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	itArc := newItem("inbox-arc", now)
	itArc.Agent = &assistant.InboxAgent{TodoID: "t-arc"}
	itDel := newItem("inbox-del", now.Add(-time.Second))
	itDel.Agent = &assistant.InboxAgent{TodoID: "t-del"}
	itAct := newItem("inbox-act", now.Add(-2*time.Second))
	itAct.Agent = &assistant.InboxAgent{TodoID: "t-act"}
	seedItems(t, st, itArc, itDel, itAct)

	svc := newService(st)
	gotArc := requestLang[assistant.InboxItem](t, svc, "GET", "/api/v1/inbox/inbox-arc", "", "", "en", 200)
	if len(gotArc.LinkedTasks) != 1 || gotArc.LinkedTasks[0].LeaderSessionID == "leader-archived" ||
		gotArc.LinkedTasks[0].LeaderMachineID != "mac-main" || gotArc.LinkedTasks[0].LeaderSessionID != "main-conv" {
		t.Fatalf("archived leader must be skipped to main: %+v", gotArc.LinkedTasks)
	}
	gotDel := requestLang[assistant.InboxItem](t, svc, "GET", "/api/v1/inbox/inbox-del", "", "", "en", 200)
	if len(gotDel.LinkedTasks) != 1 || gotDel.LinkedTasks[0].LeaderSessionID == "leader-deleted" ||
		gotDel.LinkedTasks[0].LeaderMachineID != "mac-main" || gotDel.LinkedTasks[0].LeaderSessionID != "main-conv" {
		t.Fatalf("deleted leader must be skipped to main: %+v", gotDel.LinkedTasks)
	}
	gotAct := requestLang[assistant.InboxItem](t, svc, "GET", "/api/v1/inbox/inbox-act", "", "", "en", 200)
	if len(gotAct.LinkedTasks) != 1 || gotAct.LinkedTasks[0].LeaderName != "Active Team" ||
		gotAct.LinkedTasks[0].LeaderMachineID != "mac-default" || gotAct.LinkedTasks[0].LeaderSessionID != "leader-active" {
		t.Fatalf("active non-main leader without machine_id must fall back to cfg.MachineID: %+v", gotAct.LinkedTasks)
	}
}
