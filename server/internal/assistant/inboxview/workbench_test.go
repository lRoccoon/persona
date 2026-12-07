package inboxview_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/modapi"
)

var (
	wbSpyMu   sync.Mutex
	wbSpyHost func(larkhost.Host)
)

func init() {
	larkhost.Provide(larkhost.ModuleID, func(h larkhost.Host) larkhost.Layer {
		wbSpyMu.Lock()
		cb := wbSpyHost
		wbSpyMu.Unlock()
		if cb != nil {
			cb(h)
		}
		return larkhost.None{}
	})
}

func captureLarkHost(t *testing.T, svc *assistant.Service) larkhost.Host {
	t.Helper()
	var captured larkhost.Host
	wbSpyMu.Lock()
	wbSpyHost = func(h larkhost.Host) { captured = h }
	wbSpyMu.Unlock()
	t.Cleanup(func() {
		wbSpyMu.Lock()
		wbSpyHost = nil
		wbSpyMu.Unlock()
	})
	_ = svc.FeishuView(t.Context())
	if captured == nil {
		t.Fatal("failed to capture larkhost.Host from assistant.Service")
	}
	return captured
}

func TestPrimaryConfirmedTaskStatusLine(t *testing.T) {
	t1 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Minute)

	cases := []struct {
		name  string
		tasks []w.InboxLinkedTask
		want  string
	}{
		{
			name:  "empty slice returns empty",
			tasks: nil,
			want:  "",
		},
		{
			name: "strictly skips suggested and unknown link states and blank status lines",
			tasks: []w.InboxLinkedTask{
				{ID: "t-sugg", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateSuggested, ProgressState: w.TaskProgressWaitingOnYou, Following: true, ProgressAt: t2, StatusLine: "Suggested urgent"},
				{ID: "t-unk", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkState("rejected"), ProgressState: w.TaskProgressWaitingOnYou, Following: true, ProgressAt: t2, StatusLine: "Unknown state"},
				{ID: "t-ws-state", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkState(" "), ProgressState: w.TaskProgressWaitingOnYou, StatusLine: "Whitespace state"},
				{ID: "t-blank", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWaitingOnYou, StatusLine: "   \n\t  "},
			},
			want: "",
		},
		{
			name: "accepts N-1 omitted empty link_state as confirmed while still skipping suggested",
			tasks: []w.InboxLinkedTask{
				{ID: "t-sugg", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateSuggested, ProgressState: w.TaskProgressWaitingOnYou, StatusLine: "Suggested"},
				{ID: "t-legacy", Phase: w.CoreTaskPhaseWorking, LinkState: "", ProgressState: w.TaskProgressWorking, StatusLine: "  Legacy confirmed  "},
			},
			want: "Legacy confirmed",
		},
		{
			name: "non-terminal beats terminal even if terminal is following and newer",
			tasks: []w.InboxLinkedTask{
				{ID: "t-done", Phase: w.CoreTaskPhaseDone, LinkState: w.TaskLinkStateConfirmed, Following: true, ProgressAt: t2, StatusLine: "Done"},
				{ID: "t-cancel", Phase: w.CoreTaskPhaseCancelled, LinkState: w.TaskLinkStateConfirmed, Following: true, ProgressAt: t2, StatusLine: "Cancelled"},
				{ID: "t-open", Phase: w.CoreTaskPhaseIdle, LinkState: w.TaskLinkStateConfirmed, Following: false, StatusLine: "Idle"},
			},
			want: "Idle",
		},
		{
			name: "terminal status line still returned when all confirmed tasks are terminal",
			tasks: []w.InboxLinkedTask{
				{ID: "t-sugg", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateSuggested, ProgressState: w.TaskProgressWaitingOnYou, StatusLine: "Suggested open"},
				{ID: "t-done", Phase: w.CoreTaskPhaseDone, LinkState: w.TaskLinkStateConfirmed, StatusLine: "Done"},
			},
			want: "Done",
		},
		{
			name: "urgency waiting_on_you beats stuck",
			tasks: []w.InboxLinkedTask{
				{ID: "t-stuck", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressStuck, Following: true, ProgressAt: t2, StatusLine: "Stuck line"},
				{ID: "t-wait", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWaitingOnYou, Following: false, ProgressAt: t1, StatusLine: "Waiting line"},
			},
			want: "Waiting line",
		},
		{
			name: "urgency stuck beats done_for_review",
			tasks: []w.InboxLinkedTask{
				{ID: "t-review", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressDoneForReview, Following: true, ProgressAt: t2, StatusLine: "Review line"},
				{ID: "t-stuck", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressStuck, Following: false, ProgressAt: t1, StatusLine: "Stuck line"},
			},
			want: "Stuck line",
		},
		{
			name: "urgency done_for_review beats working",
			tasks: []w.InboxLinkedTask{
				{ID: "t-work", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: true, ProgressAt: t2, StatusLine: "Working line"},
				{ID: "t-review", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressDoneForReview, Following: false, ProgressAt: t1, StatusLine: "Review line"},
			},
			want: "Review line",
		},
		{
			name: "urgency working beats empty or unknown progress state",
			tasks: []w.InboxLinkedTask{
				{ID: "t-none", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: "", Following: true, ProgressAt: t2, StatusLine: "No progress state"},
				{ID: "t-unknown", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressState("custom"), Following: true, ProgressAt: t2, StatusLine: "Unknown progress state"},
				{ID: "t-work", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: false, ProgressAt: t1, StatusLine: "Working line"},
			},
			want: "Working line",
		},
		{
			name: "following beats non-following on equal phase and urgency",
			tasks: []w.InboxLinkedTask{
				{ID: "t-plain", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: false, ProgressAt: t2, StatusLine: "Plain newer"},
				{ID: "t-follow", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: true, ProgressAt: t1, StatusLine: "Following older"},
			},
			want: "Following older",
		},
		{
			name: "newer progress_at beats older and zero on equal phase urgency and following",
			tasks: []w.InboxLinkedTask{
				{ID: "t-zero", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: true, StatusLine: "Zero timestamp"},
				{ID: "t-old", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: true, ProgressAt: t1, StatusLine: "Older"},
				{ID: "t-new", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: true, ProgressAt: t2, StatusLine: "Newer"},
			},
			want: "Newer",
		},
		{
			name: "ties preserve original slice order stably",
			tasks: []w.InboxLinkedTask{
				{ID: "t-first", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: true, ProgressAt: t2, StatusLine: "First in order"},
				{ID: "t-second", Phase: w.CoreTaskPhaseWorking, LinkState: w.TaskLinkStateConfirmed, ProgressState: w.TaskProgressWorking, Following: true, ProgressAt: t2, StatusLine: "Second in order"},
			},
			want: "First in order",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := inboxview.PrimaryConfirmedTaskStatusLine(tc.tasks); got != tc.want {
				t.Fatalf("PrimaryConfirmedTaskStatusLine() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProjectWorkbenchStatusLinesBatchAndTrilingual(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	tOld := now.Add(-10 * time.Minute)
	tNew := now.Add(-2 * time.Minute)
	rows := []db.InboxTodoLink{
		{InboxItem: "ib-1", Todo: "task-sugg", LinkID: "l-sugg", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge},
		{InboxItem: "ib-1", Todo: "task-work", LinkID: "l-work", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
		{InboxItem: "ib-1", Todo: "task-stuck", LinkID: "l-stuck", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceURL},
		{InboxItem: "ib-2", Todo: "task-sugg-only", LinkID: "l-sugg2", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge},
		// Deliberately included by a misbehaving link reader even though "ib-excluded" is absent from ids:
		// ProjectWorkbenchStatusLines must still refuse write-back via its ids allowlist.
		{InboxItem: "ib-excluded", Todo: "task-stuck", LinkID: "l-excl", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
	}
	summaries := map[string]w.TaskSummary{
		"task-sugg":      {ID: "task-sugg", Title: "Suggested", Phase: w.CoreTaskPhaseWorking},
		"task-work":      {ID: "task-work", Title: "Working", Phase: w.CoreTaskPhaseWorking},
		"task-stuck":     {ID: "task-stuck", Title: "Stuck", Phase: w.CoreTaskPhaseWorking},
		"task-sugg-only": {ID: "task-sugg-only", Title: "Only suggested", Phase: w.CoreTaskPhaseWorking},
	}
	wsProgress := map[string]db.TaskWorkspaceProgressRow{
		"task-sugg":      {TaskID: "task-sugg", ProgressState: string(w.TaskProgressWaitingOnYou), ProgressSummary: "Needs decision", ProgressAt: tNew},
		"task-work":      {TaskID: "task-work", ProgressState: string(w.TaskProgressWorking), ProgressSummary: "Running tests", ProgressAt: tNew},
		"task-stuck":     {TaskID: "task-stuck", ProgressState: string(w.TaskProgressStuck), ProgressSummary: "CI blocked", ProgressAt: tOld},
		"task-sugg-only": {TaskID: "task-sugg-only", ProgressState: string(w.TaskProgressWaitingOnYou), ProgressSummary: "Suggested wait", ProgressAt: tNew},
	}

	for _, tc := range []struct {
		lang     i18n.Lang
		wantLine string
	}{
		{i18n.En, "Stuck · CI blocked"},
		{i18n.ZhHans, "卡住了 · CI blocked"},
		{i18n.Ja, "停止中 · CI blocked"},
	} {
		items := []w.WorkbenchItem{{ID: "ib-1"}, {ID: "ib-2"}, {ID: "ib-excluded"}}
		linkCalls, summaryCalls := 0, 0
		err := inboxview.ProjectWorkbenchStatusLines(
			t.Context(),
			tc.lang,
			items,
			[]string{"ib-1", "ib-2"},
			nil,
			func(_ context.Context, ids []string) ([]db.InboxTodoLink, error) {
				linkCalls++
				return rows, nil
			},
			nil,
			func(_ context.Context, ids, _ map[string]bool) (inboxview.TaskBatch, error) {
				summaryCalls++
				return inboxview.NewTaskBatch(summaries, nil).WithProgress(wsProgress, nil, inboxview.OwnerDirectory{}), nil
			},
		)
		if err != nil {
			t.Fatalf("lang=%s: %v", tc.lang, err)
		}
		if linkCalls != 1 || summaryCalls != 1 {
			t.Fatalf("lang=%s: expected single batch (linkCalls=1, summaryCalls=1), got (%d, %d)", tc.lang, linkCalls, summaryCalls)
		}
		if items[0].TaskStatusLine != tc.wantLine {
			t.Fatalf("lang=%s: ib-1 TaskStatusLine = %q, want %q", tc.lang, items[0].TaskStatusLine, tc.wantLine)
		}
		if items[1].TaskStatusLine != "" {
			t.Fatalf("lang=%s: suggested-only ib-2 must stay empty, got %q", tc.lang, items[1].TaskStatusLine)
		}
		if items[2].TaskStatusLine != "" {
			t.Fatalf("lang=%s: excluded ib-excluded must stay empty, got %q", tc.lang, items[2].TaskStatusLine)
		}
	}

	// Pure Core graceful degradation: no workspace progress rows -> Core Task phase status line.
	coreItems := []w.WorkbenchItem{{ID: "ib-1"}}
	if err := inboxview.ProjectWorkbenchStatusLines(
		t.Context(),
		i18n.En,
		coreItems,
		[]string{"ib-1"},
		nil,
		func(context.Context, []string) ([]db.InboxTodoLink, error) { return rows[:2], nil },
		nil,
		func(context.Context, map[string]bool, map[string]bool) (inboxview.TaskBatch, error) {
			return inboxview.NewTaskBatch(summaries, nil), nil
		},
	); err != nil {
		t.Fatal(err)
	}
	if coreItems[0].TaskStatusLine != "Working" {
		t.Fatalf("Pure Core TaskStatusLine = %q, want %q", coreItems[0].TaskStatusLine, "Working")
	}

	// Store error is propagated to caller so caller can fail open.
	if err := inboxview.ProjectWorkbenchStatusLines(
		t.Context(),
		i18n.En,
		coreItems,
		[]string{"ib-1"},
		nil,
		func(context.Context, []string) ([]db.InboxTodoLink, error) { return nil, errors.New("boom") },
		nil,
		nil,
	); err == nil {
		t.Fatal("expected error from failing link reader")
	}

	// WorkbenchProjectLimit boundaries: 0 skips, >0 caps at total, <0 projects all.
	for _, tc := range []struct {
		total, limit, want int
	}{
		{0, 6, 0},
		{5, 0, 0},
		{5, 3, 3},
		{5, 6, 5},
		{5, -1, 5},
	} {
		if got := inboxview.WorkbenchProjectLimit(tc.total, tc.limit); got != tc.want {
			t.Fatalf("WorkbenchProjectLimit(%d, %d) = %d, want %d", tc.total, tc.limit, got, tc.want)
		}
	}
}

func TestWorkbenchInboxSingleBatchProjectionServiceIntegration(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	progAt := now.Add(-2 * time.Minute)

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

	for _, row := range []db.TodoRow{
		{ID: "t-working", Title: "Fix checkout", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask, DirectionID: "leader-pay"},
		{ID: "t-waiting", Title: "Approve deploy", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask, DirectionID: "leader-pay"},
		{ID: "t-sugg", Title: "Suggested candidate", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask},
		{ID: "t-secret", Title: "Quarantined task", CreatedAt: now, UpdatedAt: now, ItemType: db.ItemTypeTask, DirectionID: "leader-pay"},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, pw := range []db.ProgressWrite{
		{TaskID: "t-working", Progress: &db.TaskProgressRow{Summary: "Running suite", State: string(w.TaskProgressWorking), RunID: "r1", At: progAt}},
		{TaskID: "t-waiting", Progress: &db.TaskProgressRow{Summary: "Confirm canary", State: string(w.TaskProgressWaitingOnYou), RunID: "r2", At: progAt}},
		{TaskID: "t-sugg", Progress: &db.TaskProgressRow{Summary: "Suggested blocker", State: string(w.TaskProgressWaitingOnYou), RunID: "r3", At: progAt}},
		{TaskID: "t-secret", Progress: &db.TaskProgressRow{Summary: "Private progress", State: string(w.TaskProgressStuck), RunID: "r4", At: progAt}},
	} {
		if err := st.WriteProgress(ctx, pw); err != nil {
			t.Fatal(err)
		}
	}

	itemConfirmed := newItem("wb-confirmed", now)
	itemConfirmed.Agent = &assistant.InboxAgent{TodoID: "t-working"}
	itemSuggested := newItem("wb-suggested", now.Add(-time.Second))
	itemExcluded := newItem("wb-excluded", now.Add(-2*time.Second))
	itemExcluded.VisibilityExcluded = true
	itemExcluded.Agent = &assistant.InboxAgent{TodoID: "t-secret"}
	seedItems(t, st, itemConfirmed, itemSuggested, itemExcluded)

	// Attach a second confirmed higher-urgency task to wb-confirmed, a suggested-only link to wb-suggested,
	// and a confirmed link to wb-excluded (which must never be queried or surfaced due to VisibilityExcluded).
	for _, link := range []db.TaskLinkRow{
		{
			ID: "lnk-wait", TaskID: "t-waiting", Kind: "inbox_item", ExternalRef: "inbox:wb-confirmed",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"wb-confirmed"}`)},
			State:              db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "lnk-sugg", TaskID: "t-sugg", Kind: "inbox_item", ExternalRef: "inbox:wb-suggested",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"wb-suggested"}`)},
			State:              db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "lnk-excl", TaskID: "t-secret", Kind: "inbox_item", ExternalRef: "inbox:wb-excluded",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"wb-excluded"}`)},
			State:              db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual, CreatedAt: now, UpdatedAt: now,
		},
	} {
		if _, err := st.TaskLinks().CreateLink(ctx, link); err != nil {
			t.Fatal(err)
		}
	}

	byID := func(items []w.WorkbenchItem) map[string]w.WorkbenchItem {
		m := make(map[string]w.WorkbenchItem, len(items))
		for _, it := range items {
			m[it.ID] = it
		}
		return m
	}

	// 1. Pure Core mode (task-workspace module NOT loaded): 0 progress DB queries, graceful degradation.
	coreSvc := newService(st)
	coreHost := captureLarkHost(t, coreSvc)
	st.linkReads, st.progressReads = 0, 0
	coreItems := byID(coreHost.WorkbenchInbox(ctx, i18n.En, -1))
	if st.linkReads != 1 || st.progressReads != 0 {
		t.Fatalf("Pure Core must issue 1 link batch and 0 progress queries, got linkReads=%d progressReads=%d", st.linkReads, st.progressReads)
	}
	if got := coreItems["wb-confirmed"].TaskStatusLine; got != "Payments · Not started" {
		t.Fatalf("Pure Core wb-confirmed TaskStatusLine = %q, want %q", got, "Payments · Not started")
	}
	if got := coreItems["wb-suggested"].TaskStatusLine; got != "" {
		t.Fatalf("Pure Core suggested-only wb-suggested must be empty, got %q", got)
	}
	if got := coreItems["wb-excluded"].TaskStatusLine; got != "" {
		t.Fatalf("VisibilityExcluded wb-excluded must not leak TaskStatusLine, got %q", got)
	}

	// 2. Task Workspace ON: exactly 1 link batch + 1 progress batch (0 N+1), trilingual status lines,
	// deterministic 5-tier selection (waiting_on_you beats working), and strict VisibilityExcluded isolation.
	wsSvc := assistant.New(assistant.Options{
		Hub:     testHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{stubTaskWorkspaceModule{}},
	})
	wsHost := captureLarkHost(t, wsSvc)
	st.linkReads, st.progressReads = 0, 0
	noProj := byID(wsHost.WorkbenchInbox(ctx, i18n.En, 0))
	if st.linkReads != 0 || st.progressReads != 0 || noProj["wb-confirmed"].TaskStatusLine != "" {
		t.Fatalf("projectLimit=0 must skip projection, got linkReads=%d progressReads=%d status=%q", st.linkReads, st.progressReads, noProj["wb-confirmed"].TaskStatusLine)
	}
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "Payments · Waiting on you · Confirm canary"},
		{i18n.ZhHans, "Payments · 等你确认 · Confirm canary"},
		{i18n.Ja, "Payments · あなたの確認待ち · Confirm canary"},
	} {
		st.linkReads, st.progressReads = 0, 0
		got := byID(wsHost.WorkbenchInbox(ctx, tc.lang, 6))
		if st.linkReads != 1 || st.progressReads != 1 {
			t.Fatalf("lang=%s: expected 1 link batch and 1 progress batch (0 N+1), got linkReads=%d progressReads=%d", tc.lang, st.linkReads, st.progressReads)
		}
		if got["wb-confirmed"].TaskStatusLine != tc.want {
			t.Fatalf("lang=%s: wb-confirmed TaskStatusLine = %q, want %q", tc.lang, got["wb-confirmed"].TaskStatusLine, tc.want)
		}
		if got["wb-suggested"].TaskStatusLine != "" {
			t.Fatalf("lang=%s: suggested-only wb-suggested must be empty, got %q", tc.lang, got["wb-suggested"].TaskStatusLine)
		}
		if got["wb-excluded"].TaskStatusLine != "" {
			t.Fatalf("lang=%s: VisibilityExcluded wb-excluded must stay empty, got %q", tc.lang, got["wb-excluded"].TaskStatusLine)
		}
	}

	// 3. Fail-open when Task Workspace progress query errors: degrades to Core Task status line.
	st.progressErr = errors.New("temporary progress failure")
	defer func() { st.progressErr = nil }()
	degraded := byID(wsHost.WorkbenchInbox(ctx, i18n.ZhHans, 6))
	if got := degraded["wb-confirmed"].TaskStatusLine; got != "Payments · 未开始" {
		t.Fatalf("fail-open zh-Hans wb-confirmed TaskStatusLine = %q, want %q", got, "Payments · 未开始")
	}
}

type workbenchTestHub struct {
	testHub
	mu            sync.Mutex
	inboxCfgJSON  json.RawMessage
	inboxCfgErr   error
	inboxCfgCalls int
}

func (h *workbenchTestHub) AppCall(ctx context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod {
		h.mu.Lock()
		h.inboxCfgCalls++
		raw, err := h.inboxCfgJSON, h.inboxCfgErr
		h.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return json.RawMessage(`{}`), nil
		}
		return raw, nil
	}
	return h.testHub.AppCall(ctx, call)
}

func (h *workbenchTestHub) setInboxConfig(raw string, err error) {
	h.mu.Lock()
	h.inboxCfgJSON = json.RawMessage(raw)
	h.inboxCfgErr = err
	h.mu.Unlock()
}

func (h *workbenchTestHub) resetConfigCalls() {
	h.mu.Lock()
	h.inboxCfgCalls = 0
	h.mu.Unlock()
}

func (h *workbenchTestHub) configCalls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inboxCfgCalls
}

// memWorkbenchStore backs an in-memory assistant.Service so WorkbenchInbox integration
// runs on every `go test` invocation even without PERSONA_TEST_DATABASE_URL.
type memWorkbenchStore struct {
	mu            sync.Mutex
	settings      map[string]json.RawMessage
	items         map[string][]byte
	itemsErr      error
	links         []db.InboxTodoLink
	progress      map[string]db.TaskWorkspaceProgressRow
	linkReads     int
	progressReads int
	linkErr       error
	progressErr   error
	seenLinkIDs   []string
}

func newMemWorkbenchStore() *memWorkbenchStore {
	return &memWorkbenchStore{
		settings: map[string]json.RawMessage{},
		items:    map[string][]byte{},
		progress: map[string]db.TaskWorkspaceProgressRow{},
	}
}

func (m *memWorkbenchStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	raw, ok := m.settings[key]
	m.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memWorkbenchStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.settings[key] = raw
	m.mu.Unlock()
	return nil
}

func (m *memWorkbenchStore) PutPlacement(context.Context, db.PlacementRow) error       { return nil }
func (m *memWorkbenchStore) PutModelRouting(context.Context, db.ModelRoutingRow) error { return nil }
func (m *memWorkbenchStore) CreateTaskPlan(context.Context, db.TaskPlanRow) error      { return nil }
func (m *memWorkbenchStore) TaskPlan(context.Context, string) (*db.TaskPlanRow, error) {
	return nil, db.ErrTaskPlanNotFound
}
func (m *memWorkbenchStore) TaskPlansByID(context.Context, []string) ([]db.TaskPlanRow, error) {
	return nil, nil
}
func (m *memWorkbenchStore) TaskPlans(context.Context, string) ([]db.TaskPlanRow, error) {
	return nil, nil
}
func (m *memWorkbenchStore) UpdateTaskPlan(context.Context, string, string, string, json.RawMessage, time.Time) (bool, error) {
	return false, nil
}
func (m *memWorkbenchStore) AppendFeed(context.Context, db.FeedRow) error { return nil }
func (m *memWorkbenchStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}
func (m *memWorkbenchStore) FeedItem(context.Context, string) (*db.FeedRow, error) { return nil, nil }
func (m *memWorkbenchStore) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}
func (m *memWorkbenchStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

// inboxStore methods so Service.inboxReady loads seeded items from memWorkbenchStore.
func (m *memWorkbenchStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, _ *time.Time) error {
	m.mu.Lock()
	m.items[id] = append([]byte(nil), data...)
	m.mu.Unlock()
	return nil
}
func (m *memWorkbenchStore) InboxItems(_ context.Context, _ time.Time, each func(raw []byte) error) error {
	m.mu.Lock()
	if m.itemsErr != nil {
		err := m.itemsErr
		m.mu.Unlock()
		return err
	}
	snapshot := make([][]byte, 0, len(m.items))
	for _, raw := range m.items {
		snapshot = append(snapshot, append([]byte(nil), raw...))
	}
	m.mu.Unlock()
	for _, raw := range snapshot {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}
func (m *memWorkbenchStore) StoredInboxSources(context.Context) ([]string, error) { return nil, nil }
func (m *memWorkbenchStore) DoneInboxItems(context.Context, db.InboxDoneQuery) ([]db.InboxRow, error) {
	return nil, nil
}
func (m *memWorkbenchStore) DoneInboxDays(context.Context, string, bool) ([]db.InboxDay, error) {
	return nil, nil
}
func (m *memWorkbenchStore) DoneInboxItemsByID(context.Context, []string) ([][]byte, error) {
	return nil, nil
}
func (m *memWorkbenchStore) PurgeInboxItems(context.Context, time.Time) (int64, error) { return 0, nil }
func (m *memWorkbenchStore) DeleteInboxSource(context.Context, string, []string) ([]string, error) {
	return nil, nil
}

// inboxview.TodoLinkStore
func (m *memWorkbenchStore) InboxTodoLinks(_ context.Context, ids []string) ([]db.InboxTodoLink, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.linkReads++
	m.seenLinkIDs = append([]string(nil), ids...)
	if m.linkErr != nil {
		return nil, m.linkErr
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var out []db.InboxTodoLink
	for _, row := range m.links {
		if want[row.InboxItem] {
			out = append(out, row)
		}
	}
	return out, nil
}

// inboxview.TaskWorkspaceProgressStore
func (m *memWorkbenchStore) ListTaskWorkspaceProgress(_ context.Context, ids []string) (map[string]db.TaskWorkspaceProgressRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.progressReads++
	if m.progressErr != nil {
		return nil, m.progressErr
	}
	out := make(map[string]db.TaskWorkspaceProgressRow, len(ids))
	for _, id := range ids {
		if row, ok := m.progress[id]; ok {
			out[id] = row
		}
	}
	return out, nil
}

func TestWorkbenchInboxServiceMemoryIntegration(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	progAt := now.Add(-2 * time.Minute)

	st := newMemWorkbenchStore()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":       "main-conv",
		"machine_id": "mac-hub",
	}); err != nil {
		t.Fatal(err)
	}

	seedMem := func(items ...assistant.InboxItem) {
		for _, it := range items {
			raw, err := json.Marshal(it)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.PutInboxItem(ctx, it.ID, raw, it.UpdatedAt, it.DoneAt); err != nil {
				t.Fatal(err)
			}
		}
	}

	createTask := func(svc *assistant.Service, title string) string {
		t.Helper()
		type created struct {
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		res := requestLang[created](t, svc, "POST", "/api/v1/todos", `{"title":"`+title+`","item_type":"task"}`, "", "en", 200)
		if res.Todo.ID == "" {
			t.Fatalf("POST /api/v1/todos returned empty id for %q", title)
		}
		return res.Todo.ID
	}

	byID := func(items []w.WorkbenchItem) map[string]w.WorkbenchItem {
		m := make(map[string]w.WorkbenchItem, len(items))
		for _, it := range items {
			m[it.ID] = it
		}
		return m
	}

	// Build Pure Core service (task-workspace OFF) and Task Workspace ON service over the same store.
	// Capture larkhost.Host right after construction before HTTP calls initialize s.larkModule().
	coreHub := &workbenchTestHub{}
	coreSvc := assistant.New(assistant.Options{
		Hub:     coreHub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})
	coreHost := captureLarkHost(t, coreSvc)
	wsHub := &workbenchTestHub{}
	wsSvc := assistant.New(assistant.Options{
		Hub:     wsHub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{stubTaskWorkspaceModule{}},
	})
	wsHost := captureLarkHost(t, wsSvc)

	coreWorkID := createTask(coreSvc, "Core checkout fix")
	wsWorkID := createTask(wsSvc, "Fix checkout")
	wsWaitID := createTask(wsSvc, "Approve canary")
	wsSuggID := createTask(wsSvc, "Suggested audit")
	wsSecondID := createTask(wsSvc, "Second item task")
	wsSecretID := createTask(wsSvc, "Quarantined secret")

	st.progress[wsWorkID] = db.TaskWorkspaceProgressRow{TaskID: wsWorkID, ProgressState: string(w.TaskProgressWorking), ProgressSummary: "Running suite", ProgressAt: progAt}
	st.progress[wsWaitID] = db.TaskWorkspaceProgressRow{TaskID: wsWaitID, ProgressState: string(w.TaskProgressWaitingOnYou), ProgressSummary: "Confirm canary", ProgressAt: progAt}
	st.progress[wsSuggID] = db.TaskWorkspaceProgressRow{TaskID: wsSuggID, ProgressState: string(w.TaskProgressWaitingOnYou), ProgressSummary: "Suggested wait", ProgressAt: progAt}
	st.progress[wsSecondID] = db.TaskWorkspaceProgressRow{TaskID: wsSecondID, ProgressState: string(w.TaskProgressStuck), ProgressSummary: "Blocked on review", ProgressAt: progAt}
	st.progress[wsSecretID] = db.TaskWorkspaceProgressRow{TaskID: wsSecretID, ProgressState: string(w.TaskProgressStuck), ProgressSummary: "Private secret", ProgressAt: progAt}
	st.progress[coreWorkID] = db.TaskWorkspaceProgressRow{TaskID: coreWorkID, ProgressState: string(w.TaskProgressWorking), ProgressSummary: "Should not be queried in Pure Core", ProgressAt: progAt}

	itemConfirmed := newItem("mem-confirmed", now)
	itemSecond := newItem("mem-second", now.Add(-500*time.Millisecond))
	itemSuggested := newItem("mem-suggested", now.Add(-time.Second))
	itemExcluded := newItem("mem-excluded", now.Add(-2*time.Second))
	itemExcluded.VisibilityExcluded = true
	itemExcluded.Agent = &assistant.InboxAgent{TodoID: wsSecretID}
	itemNoise := newItem("mem-noise", now.Add(-3*time.Second))
	itemNoise.Tier = assistant.TierNoise
	seedMem(itemConfirmed, itemSecond, itemSuggested, itemExcluded, itemNoise)

	st.links = []db.InboxTodoLink{
		{InboxItem: "mem-confirmed", Todo: coreWorkID, LinkID: "l-core", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
		{InboxItem: "mem-confirmed", Todo: wsWorkID, LinkID: "l-work", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
		{InboxItem: "mem-confirmed", Todo: wsWaitID, LinkID: "l-wait", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceURL},
		{InboxItem: "mem-second", Todo: wsSecondID, LinkID: "l-second", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
		{InboxItem: "mem-suggested", Todo: wsSuggID, LinkID: "l-sugg", State: db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh},
		{InboxItem: "mem-excluded", Todo: wsSecretID, LinkID: "l-excl", State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual},
	}

	// 1. Pure Core mode: 0 progress queries, graceful Core Task status line.
	st.linkReads, st.progressReads = 0, 0
	coreGot := byID(coreHost.WorkbenchInbox(ctx, i18n.En, -1))
	if st.linkReads != 1 || st.progressReads != 0 {
		t.Fatalf("Pure Core must issue 1 link batch and 0 progress queries, got linkReads=%d progressReads=%d", st.linkReads, st.progressReads)
	}
	if _, hasNoise := coreGot["mem-noise"]; hasNoise {
		t.Fatal("noise item must be filtered out of WorkbenchInbox")
	}
	if coreGot["mem-confirmed"].TaskStatusLine != "Persona · Not started" {
		t.Fatalf("Pure Core mem-confirmed TaskStatusLine = %q, want %q", coreGot["mem-confirmed"].TaskStatusLine, "Persona · Not started")
	}
	if coreGot["mem-excluded"].TaskStatusLine != "" {
		t.Fatalf("VisibilityExcluded mem-excluded leaked TaskStatusLine = %q", coreGot["mem-excluded"].TaskStatusLine)
	}
	for _, seen := range st.seenLinkIDs {
		if seen == "mem-excluded" {
			t.Fatal("VisibilityExcluded item ID must never be sent to InboxTodoLinks")
		}
	}

	// 2. Task Workspace ON:
	// 2a. projectLimit=0 (homeCard/todayCard path): 0 config RPCs, 0 DB link/progress queries.
	// Warm inbox load first so cold-load config call is excluded from the steady-state assertion.
	_ = wsHost.WorkbenchInbox(ctx, i18n.En, 0)
	wsHub.resetConfigCalls()
	st.linkReads, st.progressReads = 0, 0
	noProjList := wsHost.WorkbenchInbox(ctx, i18n.En, 0)
	if wsHub.configCalls() != 0 || st.linkReads != 0 || st.progressReads != 0 {
		t.Fatalf("projectLimit=0 must issue 0 RPC/DB calls, got cfg=%d links=%d progress=%d", wsHub.configCalls(), st.linkReads, st.progressReads)
	}
	if len(noProjList) != 4 || noProjList[0].ID != "mem-confirmed" || noProjList[0].TaskStatusLine != "" {
		t.Fatalf("projectLimit=0 unexpected items: %+v", noProjList)
	}

	// 2b. projectLimit=1: projects strictly the top 1 sorted item, leaving item #2 unprojected.
	st.linkReads, st.progressReads, st.seenLinkIDs = 0, 0, nil
	topOne := wsHost.WorkbenchInbox(ctx, i18n.En, 1)
	if st.linkReads != 1 || st.progressReads != 1 {
		t.Fatalf("projectLimit=1 expected 1 link batch and 1 progress batch, got (%d, %d)", st.linkReads, st.progressReads)
	}
	if len(st.seenLinkIDs) != 1 || st.seenLinkIDs[0] != "mem-confirmed" {
		t.Fatalf("projectLimit=1 queried unexpected ids: %v", st.seenLinkIDs)
	}
	if topOne[0].TaskStatusLine != "Persona · Waiting on you · Confirm canary" || topOne[1].TaskStatusLine != "" {
		t.Fatalf("projectLimit=1 projection mismatch: [0]=%q [1]=%q", topOne[0].TaskStatusLine, topOne[1].TaskStatusLine)
	}

	// 2c. Full trilingual batch (projectLimit=6): 1 link batch + 1 progress batch (0 N+1),
	// waiting_on_you beats working, suggested-only stays empty, VisibilityExcluded stays empty.
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "Persona · Waiting on you · Confirm canary"},
		{i18n.ZhHans, "Persona · 等你确认 · Confirm canary"},
		{i18n.Ja, "Persona · あなたの確認待ち · Confirm canary"},
	} {
		st.linkReads, st.progressReads = 0, 0
		got := byID(wsHost.WorkbenchInbox(ctx, tc.lang, 6))
		if st.linkReads != 1 || st.progressReads != 1 {
			t.Fatalf("lang=%s: expected 1 link batch and 1 progress batch, got (%d, %d)", tc.lang, st.linkReads, st.progressReads)
		}
		if got["mem-confirmed"].TaskStatusLine != tc.want {
			t.Fatalf("lang=%s: mem-confirmed TaskStatusLine = %q, want %q", tc.lang, got["mem-confirmed"].TaskStatusLine, tc.want)
		}
		if got["mem-suggested"].TaskStatusLine != "" {
			t.Fatalf("lang=%s: suggested-only mem-suggested must be empty, got %q", tc.lang, got["mem-suggested"].TaskStatusLine)
		}
		if got["mem-excluded"].TaskStatusLine != "" {
			t.Fatalf("lang=%s: VisibilityExcluded mem-excluded must be empty, got %q", tc.lang, got["mem-excluded"].TaskStatusLine)
		}
	}

	// 3. Fail-open on Task Workspace progress error -> degrades cleanly to Core Task StatusLine.
	st.progressErr = errors.New("progress store down")
	degraded := byID(wsHost.WorkbenchInbox(ctx, i18n.ZhHans, 6))
	st.progressErr = nil
	if degraded["mem-confirmed"].TaskStatusLine != "Persona · 未开始" {
		t.Fatalf("fail-open progress error zh-Hans = %q, want %q", degraded["mem-confirmed"].TaskStatusLine, "Persona · 未开始")
	}

	// 4. Fail-open on link store error -> still returns WorkbenchItems with empty TaskStatusLine.
	st.linkErr = errors.New("links store down")
	fallback := byID(wsHost.WorkbenchInbox(ctx, i18n.En, 6))
	st.linkErr = nil
	if len(fallback) != 4 || fallback["mem-confirmed"].TaskStatusLine != "" {
		t.Fatalf("fail-open link error returned %+v", fallback)
	}
}

func TestWorkbenchInboxVisibilityFailClosed(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	progAt := now.Add(-time.Minute)

	st := newMemWorkbenchStore()
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":       "main-conv",
		"machine_id": "mac-hub",
	}); err != nil {
		t.Fatal(err)
	}

	hub := &workbenchTestHub{}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{stubTaskWorkspaceModule{}},
	})
	host := captureLarkHost(t, svc)

	createTask := func(title string) string {
		t.Helper()
		type created struct {
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		res := requestLang[created](t, svc, "POST", "/api/v1/todos", `{"title":"`+title+`","item_type":"task"}`, "", "en", 200)
		return res.Todo.ID
	}

	taskID := createTask("Shared active task")
	st.progress[taskID] = db.TaskWorkspaceProgressRow{
		TaskID:          taskID,
		ProgressState:   string(w.TaskProgressWorking),
		ProgressSummary: "Deploying build",
		ProgressAt:      progAt,
	}

	seedMem := func(items ...assistant.InboxItem) {
		for _, it := range items {
			raw, err := json.Marshal(it)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.PutInboxItem(ctx, it.ID, raw, it.UpdatedAt, it.DoneAt); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Allowed Lark group (stays eligible unless explicitly named in Chats).
	grpOpen := assistant.InboxItem{
		ID: "vis-grp-open", Source: "lark", Kind: assistant.KindGroup, Tier: assistant.TierAction,
		Title: "Allowed Group", StartedAt: now, UpdatedAt: now,
		Lark: &assistant.InboxLark{FeedID: "oc_open", IsGroup: true},
	}
	// Lark DM (VisibilityExcluded == false on disk; excluded dynamically when DirectChats == true).
	larkDM := assistant.InboxItem{
		ID: "vis-lark-dm", Source: "lark", Kind: assistant.KindDM, Tier: assistant.TierAction,
		Title: "Private DM", StartedAt: now, UpdatedAt: now.Add(-time.Second),
		Lark: &assistant.InboxLark{FeedID: "dm_priv", IsGroup: false},
	}
	// Explicit-chat Lark group (VisibilityExcluded == false on disk; excluded dynamically when Chats names oc_secret).
	grpSecret := assistant.InboxItem{
		ID: "vis-grp-secret", Source: "lark", Kind: assistant.KindGroup, Tier: assistant.TierAction,
		Title: "Secret Group", StartedAt: now, UpdatedAt: now.Add(-2 * time.Second),
		Lark: &assistant.InboxLark{FeedID: "oc_secret", IsGroup: true},
	}
	// Merged survivor whose hidden MergedFrom member is VisibilityExcluded == true.
	hiddenExclMember := assistant.InboxItem{
		ID: "vis-hidden-member", Source: "lark", Kind: assistant.KindDM, Tier: assistant.TierAction,
		MergedInto: "vis-merged-survivor", VisibilityExcluded: true,
		StartedAt: now, UpdatedAt: now.Add(-3 * time.Second),
		Lark: &assistant.InboxLark{FeedID: "dm_hidden", IsGroup: false},
	}
	mergedSurvivor := assistant.InboxItem{
		ID: "vis-merged-survivor", Source: "lark", Kind: assistant.KindGroup, Tier: assistant.TierAction,
		Title: "Merged Survivor", StartedAt: now, UpdatedAt: now.Add(-3 * time.Second),
		Lark:       &assistant.InboxLark{FeedID: "oc_open", IsGroup: true},
		MergedFrom: []assistant.InboxMergeRef{{ID: "vis-hidden-member", Source: "lark"}},
	}
	// Survivor holding VisibilityContentRefs to a purged Lark contributor (must fail closed when Lark boundary is active).
	contentRefSurvivor := assistant.InboxItem{
		ID: "vis-content-ref", Source: "mail", Kind: assistant.KindMail, Tier: assistant.TierAction,
		Title: "Mail with purged Lark ref", StartedAt: now, UpdatedAt: now.Add(-4 * time.Second),
		VisibilityContentRefs: []assistant.InboxMergeRef{{ID: "purged-lark-row", Source: "lark"}},
	}
	// Third-party provider item without CapInboxVisibility declaration (must fail closed when boundary applies to it).
	thirdParty := assistant.InboxItem{
		ID: "vis-third-party", Source: "custom_chat", Kind: assistant.KindGroup, Tier: assistant.TierAction,
		Title: "Third-party chat", StartedAt: now, UpdatedAt: now.Add(-5 * time.Second),
	}

	seedMem(grpOpen, larkDM, grpSecret, hiddenExclMember, mergedSurvivor, contentRefSurvivor, thirdParty)
	for _, id := range []string{grpOpen.ID, larkDM.ID, grpSecret.ID, mergedSurvivor.ID, contentRefSurvivor.ID, thirdParty.ID} {
		st.links = append(st.links, db.InboxTodoLink{
			InboxItem: id, Todo: taskID, LinkID: "lnk-" + id,
			State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual,
		})
	}

	byID := func(items []w.WorkbenchItem) map[string]w.WorkbenchItem {
		m := make(map[string]w.WorkbenchItem, len(items))
		for _, it := range items {
			m[it.ID] = it
		}
		return m
	}
	seenContains := func(id string) bool {
		for _, s := range st.seenLinkIDs {
			if s == id {
				return true
			}
		}
		return false
	}

	// 1. Dynamic inboxConfigFresh with DirectChats + explicit Chats + unverified third-party source:
	// only vis-grp-open is eligible; every other item fails closed and is never queried in InboxTodoLinks.
	hub.setInboxConfig(`{"visibility":{"sources":["lark","custom_chat"],"direct_chats":true,"chats":["oc_secret"]}}`, nil)
	st.linkReads, st.progressReads, st.seenLinkIDs = 0, 0, nil
	got := byID(host.WorkbenchInbox(ctx, i18n.En, -1))
	if st.linkReads != 1 || st.progressReads != 1 {
		t.Fatalf("expected 1 link batch and 1 progress batch for open item, got (%d, %d)", st.linkReads, st.progressReads)
	}
	if got[grpOpen.ID].TaskStatusLine != "Persona · Working · Deploying build" {
		t.Fatalf("open group must project normally, got %q", got[grpOpen.ID].TaskStatusLine)
	}
	for _, blocked := range []string{larkDM.ID, grpSecret.ID, mergedSurvivor.ID, contentRefSurvivor.ID, thirdParty.ID} {
		if got[blocked].TaskStatusLine != "" {
			t.Fatalf("item %s must fail closed with empty TaskStatusLine, got %q", blocked, got[blocked].TaskStatusLine)
		}
		if seenContains(blocked) {
			t.Fatalf("item %s must never be sent to InboxTodoLinks", blocked)
		}
	}

	// 2. inboxConfigFresh returns an error -> strict fail-closed: 0 DB queries, basic list returned with empty TaskStatusLine.
	hub.setInboxConfig("", errors.New("hub unavailable"))
	st.linkReads, st.progressReads, st.seenLinkIDs = 0, 0, nil
	closed := byID(host.WorkbenchInbox(ctx, i18n.En, -1))
	if st.linkReads != 0 || st.progressReads != 0 {
		t.Fatalf("inboxConfigFresh error must issue 0 DB queries, got links=%d progress=%d", st.linkReads, st.progressReads)
	}
	if len(closed) != 6 {
		t.Fatalf("inboxConfigFresh error must still return open items, got %d", len(closed))
	}
	for id, it := range closed {
		if it.TaskStatusLine != "" {
			t.Fatalf("inboxConfigFresh error must leave %s TaskStatusLine empty, got %q", id, it.TaskStatusLine)
		}
	}

	// 3. Cold-start inboxReady failure -> fail-closed: returns nil and issues 0 config RPCs and 0 DB projection queries.
	coldStore := newMemWorkbenchStore()
	coldStore.itemsErr = errors.New("inbox store unreachable")
	coldHub := &workbenchTestHub{}
	coldSvc := assistant.New(assistant.Options{
		Hub:     coldHub,
		Store:   func() assistant.Store { return coldStore },
		Modules: []modapi.Module{stubTaskWorkspaceModule{}},
	})
	coldHost := captureLarkHost(t, coldSvc)
	coldGot := coldHost.WorkbenchInbox(ctx, i18n.En, 6)
	if len(coldGot) != 0 || coldHub.configCalls() != 0 || coldStore.linkReads != 0 || coldStore.progressReads != 0 {
		t.Fatalf("cold-start inboxReady error must fail closed: items=%d cfg=%d links=%d progress=%d",
			len(coldGot), coldHub.configCalls(), coldStore.linkReads, coldStore.progressReads)
	}
}
