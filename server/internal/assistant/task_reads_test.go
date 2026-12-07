//go:build !assistant_shard || assistant_task

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func enableCoreTaskReads(t *testing.T, s *Service) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.TasksKernel = labsPreference{state: labsOn} })
}

func createLegacyTask(t *testing.T, e *todoEnv, title string) Todo {
	t.Helper()
	body, err := json.Marshal(map[string]string{"title": title, "item_type": db.ItemTypeTask})
	mustDo(t, err)
	return decodeTaskReply[struct{ Todo Todo }](t, e.must(http.MethodPost, "/api/v1/todos", string(body))).Todo
}

func TestCoreTaskReadsShareTheTodoLedger(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		setSettings(t, e.s, func(v *Settings) { v.TasksKernel.state = labsOff })
		clock := newFakeClock()
		e.s.tpush.mu.Lock()
		e.s.tpush.after = clock.After
		e.s.tpush.mu.Unlock()
		e.s.tview.mu.Lock()
		e.s.tview.after = clock.After
		e.s.tview.mu.Unlock()
		old := createLegacyTask(t, e, "Old finished task")
		oldPath := "/api/v1/todos/" + old.ID
		e.must(http.MethodPatch, oldPath, `{"done":true}`)
		const listPath = "/api/v1/tasks?limit=1"
		if w := e.do(http.MethodGet, listPath, ""); w.Code != http.StatusConflict {
			t.Fatalf("disabled task list: %d %s", w.Code, w.Body)
		}
		enableCoreTaskReads(t, e.s)
		open := createLegacyTask(t, e, "Current task")
		legacyList := e.must(http.MethodGet, "/api/v1/todos?closed_limit=1", "")
		var oldList todosList
		if err := json.Unmarshal(legacyList.Body.Bytes(), &oldList); err != nil || oldList.Board == nil {
			t.Fatalf("legacy list did not carry its board: %v", err)
		}
		if legacyList.Header().Get(assistantwire.TodoRevisionHeader) == "" {
			t.Fatal("legacy list did not carry its revision header")
		}
		w := e.must(http.MethodGet, listPath, "")
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &keys); err != nil || len(keys) != 3 || keys["tasks"] == nil || keys["counts"] == nil || keys["next_cursor"] == nil {
			t.Fatalf("expected only the flat list contract, got %s (%v)", w.Body, err)
		}
		var first assistantwire.TaskList
		if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil || len(first.Tasks) != 1 || first.Tasks[0].ID.String() != open.ID || first.Tasks[0].Manager != assistantwire.AssistantID {
			t.Fatalf("first page = %+v (%v)", first, err)
		}
		if first.Counts.Open != 1 || first.Counts.Closed != 1 || first.Counts.NeedsYou != 0 || first.NextCursor == "" {
			t.Fatalf("counts or cursor: %+v", first)
		}
		const revisionHeader = "X-Persona-Tasks-Revision"
		etag, revision := w.Header().Get("ETag"), w.Header().Get(revisionHeader)
		if etag == "" || revision == "" || etag == revision {
			t.Fatalf("missing distinct list validators: ETag %q, revision %q", etag, revision)
		}
		for _, check := range []struct{ path, tag string }{{listPath, etag}, {"/api/v1/tasks/revision", revision}} {
			r := httptest.NewRequest(http.MethodGet, check.path, nil)
			r.Header.Set("If-None-Match", check.tag)
			fresh := httptest.NewRecorder()
			e.s.ServeHTTP(fresh, r)
			if fresh.Code != http.StatusNotModified || fresh.Body.Len() != 0 || fresh.Header().Get(revisionHeader) != revision {
				t.Fatalf("%s conditional read: %d %s (%v)", check.path, fresh.Code, fresh.Body, fresh.Header())
			}
		}
		w = e.must(http.MethodGet, listPath+"&cursor="+url.QueryEscape(first.NextCursor.String()), "")
		var second assistantwire.TaskList
		if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil || len(second.Tasks) != 1 || second.Tasks[0].ID.String() != old.ID || second.NextCursor != "" || second.Counts != first.Counts {
			t.Fatalf("second page = %+v (%v)", second, err)
		}

		newPath := "/api/v1/tasks/" + old.ID
		var core struct {
			Task struct {
				assistantwire.TaskSummary
				Notes  string
				DoneAt *time.Time `json:"done_at"`
			}
		}
		var legacy struct{ Todo Todo }
		if err := json.Unmarshal(e.must(http.MethodGet, oldPath, "").Body.Bytes(), &legacy); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(e.must(http.MethodGet, newPath, "").Body.Bytes(), &core); err != nil {
			t.Fatal(err)
		}
		if core.Task.Phase != assistantwire.CoreTaskPhaseDone || string(core.Task.Title) != legacy.Todo.Title || core.Task.Notes != legacy.Todo.Notes || core.Task.DoneAt == nil || legacy.Todo.DoneAt == nil || !core.Task.DoneAt.Equal(*legacy.Todo.DoneAt) {
			t.Fatalf("new and legacy detail disagree: %+v vs %+v", core.Task, legacy.Todo)
		}
		if got := e.must(http.MethodGet, "/api/v1/todos?closed_limit=1", ""); !bytes.Equal(legacyList.Body.Bytes(), got.Body.Bytes()) ||
			legacyList.Header().Get(assistantwire.TodoRevisionHeader) != got.Header().Get(assistantwire.TodoRevisionHeader) {
			t.Fatal("a Core read changed the legacy board list or its revision")
		}
		e.must(http.MethodPatch, oldPath, `{"done":false,"title":"Reopened task"}`)
		if err := json.Unmarshal(e.must(http.MethodGet, newPath, "").Body.Bytes(), &core); err != nil || core.Task.DoneAt != nil || core.Task.Title != "Reopened task" || core.Task.Phase == assistantwire.CoreTaskPhaseDone {
			t.Fatalf("old write is not visible in task detail: %+v (%v)", core.Task, err)
		}
		if w := e.must(http.MethodGet, "/api/v1/tasks/revision", ""); w.Header().Get(revisionHeader) == revision {
			t.Fatal("old write did not invalidate the task revision")
		}
		if w := e.do(http.MethodGet, "/api/v1/tasks/missing", ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":"task_not_found"`) {
			t.Fatalf("missing task: %d %s", w.Code, w.Body)
		}
	})
}

func TestCoreTaskReadsFilterBeforePagination(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		todoViewClock(e)
		enableCoreTaskReads(t, e.s)
		idle := createLegacyTask(t, e, "Next task")
		deferred := createLegacyTask(t, e, "Decision that can wait")
		quiet := createLegacyTask(t, e, "Quiet decision")
		e.must(http.MethodPut, "/api/v1/tasks/"+quiet.ID+"/quiet", `{"quiet":true}`)
		finished := createLegacyTask(t, e, "Finished task")
		e.must(http.MethodPatch, "/api/v1/todos/"+finished.ID, `{"done":true}`)
		recent := createLegacyTask(t, e, "Recently finished task")
		e.must(http.MethodPatch, "/api/v1/todos/"+recent.ID, `{"done":true}`)

		now := e.s.todoViewNow()
		asks := map[string]*acceptAsk{
			deferred.ID: {Conclusion: true, Outcome: outcomeDecide, AskedAt: now, Reason: "Choose a color", ForBriefing: true},
			quiet.ID:    {Conclusion: true, Outcome: outcomeDecide, AskedAt: now, Reason: "Review the draft"},
		}
		for id, ask := range asks {
			if _, _, err := e.s.updateSupervision(t.Context(), id, func(v *Supervision) bool {
				v.State = reviewNeedsUser
				return true
			}); err != nil {
				t.Fatal(err)
			}
			if database != nil {
				storeTodoViewState(t, database, id, db.TodoStateRecord{
					Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(now), CanWait: &ask.ForBriefing,
				})
			}
		}
		e.s.accept.mu.Lock()
		e.s.accept.loaded = true
		e.s.accept.asks = asks
		e.s.accept.mu.Unlock()

		legacy := decodeTaskReply[todosList](t, e.must(http.MethodGet, "/api/v1/todos", ""))
		i := slices.IndexFunc(legacy.Todos, func(todo listedTodo) bool { return todo.ID == deferred.ID })
		if i < 0 || legacy.Todos[i].View == nil || legacy.Todos[i].View.Section != assistantwire.TodoListSectionNeedsYou || legacy.Todos[i].View.Reason != assistantwire.TodoReasonCanWait {
			t.Fatal("the deferred decision fixture did not project to Needs you with the Can wait reason")
		}

		const listPath = "/api/v1/tasks?limit=1"
		unfiltered := e.must(http.MethodGet, listPath, "")
		explicitAll := e.must(http.MethodGet, listPath+"&filter=", "")
		if !bytes.Equal(unfiltered.Body.Bytes(), explicitAll.Body.Bytes()) ||
			unfiltered.Header().Get("ETag") != explicitAll.Header().Get("ETag") {
			t.Fatal("an explicit empty filter changed the default page")
		}
		revision := unfiltered.Header().Get(assistantwire.TaskRevisionHeader)
		if revision == "" {
			t.Fatal("the full list did not carry a revision")
		}
		wantCounts := assistantwire.TaskListCounts{Open: 3, NeedsYou: 2, Closed: 2}
		phases := map[string]assistantwire.CoreTaskPhase{
			idle.ID: assistantwire.CoreTaskPhaseIdle, deferred.ID: assistantwire.CoreTaskPhaseNeedsYou,
			quiet.ID: assistantwire.CoreTaskPhaseNeedsYou, finished.ID: assistantwire.CoreTaskPhaseDone, recent.ID: assistantwire.CoreTaskPhaseDone,
		}
		for _, tc := range []struct {
			filter string
			ids    []string
		}{
			{"", []string{recent.ID, finished.ID, quiet.ID, deferred.ID, idle.ID}},
			{"active", []string{quiet.ID, deferred.ID, idle.ID}},
			{"needs_you", []string{quiet.ID, deferred.ID}},
			{"closed", []string{recent.ID, finished.ID}},
		} {
			path := listPath + "&filter=" + tc.filter
			var cursor assistantwire.TaskPageCursor
			for i, id := range tc.ids {
				pagePath := path
				if cursor != "" {
					pagePath += "&cursor=" + url.QueryEscape(cursor.String())
				}
				w := e.must(http.MethodGet, pagePath, "")
				list := decodeTaskReply[assistantwire.TaskList](t, w)
				if len(list.Tasks) != 1 || list.Tasks[0].ID.String() != id || list.Tasks[0].Phase != phases[id] {
					t.Errorf("filter %q page %d = %+v, want task %s in phase %q", tc.filter, i, list.Tasks, id, phases[id])
				}
				if list.Counts != wantCounts {
					t.Errorf("filter %q page %d counts = %+v, want %+v", tc.filter, i, list.Counts, wantCounts)
				}
				if w.Header().Get(assistantwire.TaskRevisionHeader) != revision {
					t.Errorf("filter %q page %d changed the list revision", tc.filter, i)
				}
				cursor = list.NextCursor
				if (cursor != "") != (i < len(tc.ids)-1) {
					t.Errorf("filter %q page %d cursor = %q", tc.filter, i, cursor)
					break
				}
			}
		}

		closedTag := e.must(http.MethodGet, listPath+"&filter=closed", "").Header().Get("ETag")
		if closedTag == "" {
			t.Fatal("the closed page did not carry an ETag")
		}
		r := httptest.NewRequest(http.MethodGet, listPath+"&filter=active", nil)
		r.Header.Set("If-None-Match", closedTag)
		w := httptest.NewRecorder()
		e.s.ServeHTTP(w, r)
		if tag := w.Header().Get("ETag"); w.Code != http.StatusOK || tag == "" || tag == closedTag {
			t.Errorf("closed ETag %q matched the active page: %d, ETag %q", closedTag, w.Code, tag)
		}

		w = e.do(http.MethodGet, listPath+"&filter=working", "")
		failure := decodeTaskReply[struct{ Code string }](t, w)
		if w.Code != http.StatusBadRequest || failure.Code != "invalid_task_filter" {
			t.Errorf("invalid filter = %d %s", w.Code, w.Body)
		}
	})
}

func TestCoreTaskReadPhasesAndLegacyRollups(t *testing.T) {
	st := todoTestDB(t)
	e := newTodoEnv(t, st)
	todoViewClock(e)
	ctx := t.Context()
	parent := e.create("Prepare the release")
	decision := createRequestAndPiece(t, e.s, "", "Choose a release date", "", parent.ID, nil)
	verification := createRequestAndPiece(t, e.s, "", "Verify the package", "", parent.ID, nil)
	supervisor := createLegacyTask(t, e, "Review the release notes")
	accepted := createLegacyTask(t, e, "Publish the approved package")
	cancelled := createLegacyTask(t, e, "Publish another package")
	external := e.create("Run the external checks")
	for _, review := range []struct{ id, state string }{
		{decision.ID, reviewNeedsUser}, {verification.ID, reviewUserCheck}, {supervisor.ID, reviewPending},
	} {
		if _, _, err := e.s.updateSupervision(ctx, review.id, func(v *Supervision) bool {
			v.State = review.state
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	now := e.s.todoViewNow()
	canWait := false
	storeTodoViewState(t, st, decision.ID, db.TodoStateRecord{
		Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(now), CanWait: &canWait,
	})
	for _, id := range []string{verification.ID, supervisor.ID} {
		storeTodoViewState(t, st, id, db.TodoStateRecord{Lifecycle: "open", ExecutionState: "needs_review"})
	}
	for _, id := range []string{parent.ID, external.ID} {
		storeTodoViewState(t, st, id, db.TodoStateRecord{Lifecycle: "open", ExecutionState: "idle"})
	}
	for _, close := range []struct {
		id       string
		accepted bool
	}{{accepted.ID, true}, {cancelled.ID, false}} {
		if closed, err := e.s.reviewDoneTodoWithSupervision(ctx, close.id, "Reviewed the delivery", close.accepted, nil, true); err != nil || !closed {
			t.Fatalf("close %s: %t, %v", close.id, closed, err)
		}
	}
	record, err := st.ReadTodoState(ctx, accepted.ID)
	if err != nil || record.Legacy.DoneAt == nil || record.Legacy.SeenAt != nil || record.State.Lifecycle != "delivered" {
		t.Fatalf("expected an accepted, unseen delivery in the ledger: %+v (%v)", record, err)
	}
	e.must(http.MethodPut, "/api/v1/todos/"+external.ID+"/external-run", externalRunBody("workflow", "release-checks", assistantwire.TodoExternalRunStatusDone, now))
	enableCoreTaskReads(t, e.s)
	wantPhases := map[string]assistantwire.CoreTaskPhase{
		parent.ID: assistantwire.CoreTaskPhaseIdle, decision.ID: assistantwire.CoreTaskPhaseNeedsYou,
		verification.ID: assistantwire.CoreTaskPhasePendingReview, supervisor.ID: assistantwire.CoreTaskPhaseWorking,
		accepted.ID: assistantwire.CoreTaskPhaseDone, cancelled.ID: assistantwire.CoreTaskPhaseCancelled,
		external.ID: assistantwire.CoreTaskPhaseIdle,
	}
	wantCounts := assistantwire.TaskListCounts{Open: 5, NeedsYou: 2, Closed: 2}
	for _, tc := range []struct {
		name        string
		v2          bool
		parentPhase assistantwire.TodoPhase
	}{
		{"canonical", true, assistantwire.TodoPhaseWorking},
		{"legacy", false, assistantwire.TodoPhaseNeedsYou},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTodosV2Enabled(t, e.s, tc.v2)
			const legacyPath = "/api/v1/todos"
			const legacyRevisionPath = legacyPath + "/revision"
			before := e.must(http.MethodGet, legacyPath, "")
			legacy := decodeTaskReply[todosList](t, before)
			legacyViews := make(map[string]*assistantwire.TodoSummary, len(legacy.Todos))
			for _, row := range legacy.Todos {
				legacyViews[row.ID] = row.View
			}
			if legacyViews[parent.ID].Phase != tc.parentPhase || legacyViews[accepted.ID].Section != assistantwire.TodoListSectionJustFinished || legacy.Counts.NeedsYou != 1 {
				t.Fatalf("legacy parent = %q, accepted section = %q, needs_you = %d", legacyViews[parent.ID].Phase, legacyViews[accepted.ID].Section, legacy.Counts.NeedsYou)
			}
			if tc.v2 && legacyViews[external.ID].Phase != assistantwire.TodoPhaseReady {
				t.Fatalf("finished external run legacy phase = %q, want ready", legacyViews[external.ID].Phase)
			}
			legacyRevision := e.must(http.MethodGet, legacyRevisionPath, "").Header().Get("ETag")
			if legacyRevision == "" {
				t.Fatal("legacy revision endpoint did not return an ETag")
			}

			w := e.must(http.MethodGet, "/api/v1/tasks", "")
			list := decodeTaskReply[assistantwire.TaskList](t, w)
			if len(list.Tasks) != len(wantPhases) || list.Counts != wantCounts {
				t.Errorf("Core list has %d tasks and counts %+v, want %d and %+v", len(list.Tasks), list.Counts, len(wantPhases), wantCounts)
			}
			for _, row := range list.Tasks {
				if want := wantPhases[row.ID.String()]; row.Phase != want || row.Wait != nil {
					t.Errorf("%s list phase = %q, wait = %+v, want %q with no wait", row.Title, row.Phase, row.Wait, want)
				}
				detail := decodeTaskReply[taskDetails](t, e.must(http.MethodGet, "/api/v1/tasks/"+row.ID.String(), ""))
				if !bytes.Equal(mustJSON(detail.Task.TaskSummary), mustJSON(row)) { // by value: Idle is a pointer (#24352)
					t.Errorf("%s detail summary = %+v, list summary = %+v", row.Title, detail.Task.TaskSummary, row)
				}
			}
			for filter, count := range map[assistantwire.TaskListFilter]int{
				assistantwire.TaskListFilterActive: wantCounts.Open, assistantwire.TaskListFilterNeedsYou: wantCounts.NeedsYou,
				assistantwire.TaskListFilterClosed: wantCounts.Closed,
			} {
				path := "/api/v1/tasks?filter=" + string(filter)
				page := decodeTaskReply[assistantwire.TaskList](t, e.must(http.MethodGet, path, ""))
				if len(page.Tasks) != count || page.Counts != wantCounts {
					t.Errorf("filter %q got %d tasks and counts %+v, want %d and %+v", filter, len(page.Tasks), page.Counts, count, wantCounts)
				}
				for _, row := range page.Tasks {
					if phase := wantPhases[row.ID.String()]; !filter.Matches(phase) {
						t.Errorf("filter %q included %s (want phase %q)", filter, row.Title, phase)
					}
				}
			}
			if legacyTag := e.must(http.MethodGet, legacyRevisionPath, "").Header().Get("ETag"); legacyRevision != legacyTag {
				t.Fatalf("Core reads changed the legacy revision from %q to %q", legacyRevision, legacyTag)
			}
			if after := e.must(http.MethodGet, legacyPath, ""); !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
				t.Fatal("Core reads changed the legacy list")
			}

			revision := w.Header().Get(assistantwire.TaskRevisionHeader)
			r := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/revision", nil)
			r.Header.Set("If-None-Match", revision)
			conditional := httptest.NewRecorder()
			e.s.ServeHTTP(conditional, r)
			if revision == "" || conditional.Code != http.StatusNotModified {
				t.Fatalf("Core revision %q after a legacy read: %d %s", revision, conditional.Code, conditional.Body)
			}
		})
	}
}

func TestCoreTaskReadsUseTheStoredDetailAndLifecycle(t *testing.T) {
	dbase := todoTestDB(t)
	e := newTodoEnv(t, dbase)
	enableCoreTaskReads(t, e.s)
	ctx := t.Context()
	prerequisite := e.create("Prepare samples")
	task := e.create("Review samples")
	now := time.Now().UTC().Truncate(time.Microsecond)
	link := db.TaskLinkRow{
		ID: "link-samples", TaskID: task.ID, Kind: "kb_project", ExternalRef: "samples", CreatedAt: now, UpdatedAt: now,
		TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference(), Label: "Samples"},
	}
	if _, err := dbase.TaskLinks().CreateLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	gate := mustAddTodoBlocker(t, ctx, e.s, task.ID, todoBlockerKindTodoDone, prerequisite.ID, "{}")
	brief, err := e.s.putTaskBrief(ctx, briefRecord{Goal: task.Title, StartedBy: briefByOwner, DoneWhen: []string{"Record the results"}}, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbase.InsertTodoDecision(ctx, db.TodoDecisionRow{ID: "choice-samples", TodoID: task.ID, Question: "Which sample?", Choice: "First", Source: "manual", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.persistTodoContextHandoff(ctx, TodoContextHandoff{
		ID: "handoff-samples", OperationID: "op-samples", TodoID: task.ID, Summary: "Continue the checks", DeliveryStatus: handoffDeliveryRejected,
	}); err != nil {
		t.Fatal(err)
	}
	oldPath := "/api/v1/todos/" + task.ID
	e.must(http.MethodPut, oldPath+"/external-run", externalRunBody("workflow", "sample-run", assistantwire.TodoExternalRunStatusRunning, now))
	e.must(http.MethodPut, oldPath+"/external-run", externalRunBody("workflow", "sample-run", assistantwire.TodoExternalRunStatusDone, now.Add(time.Second)))
	newPath := "/api/v1/tasks/" + task.ID
	var detail taskDetails
	if err := json.Unmarshal(e.must(http.MethodGet, newPath, "").Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Task.Brief == nil || detail.Task.Brief.ID != brief.ID || len(detail.Criteria) != 1 || detail.Criteria[0].Criterion != "Record the results" {
		t.Fatalf("brief or criteria: %+v, %+v", detail.Task.Brief, detail.Criteria)
	}
	if len(detail.Decisions) != 1 || detail.Decisions[0].ID != "choice-samples" || len(detail.Rounds) == 0 {
		t.Fatalf("decision or round history: %+v, %+v", detail.Decisions, detail.Rounds)
	}
	if len(detail.Links) != 1 || detail.Links[0].Role != assistantwire.TaskLinkRoleReference || len(detail.Gates) != 1 || detail.Gates[0].ID != assistantwire.TodoBlockerID(gate.ID) ||
		len(detail.Handoffs) != 1 || detail.Handoffs[0].ID != "handoff-samples" {
		t.Fatalf("attached records: %+v, %+v, %+v", detail.Links, detail.Gates, detail.Handoffs)
	}
	if detail.Task.ExternalRun == nil || detail.Task.ExternalRun.RunID != "sample-run" || detail.Task.ExternalRun.Status != assistantwire.TaskExternalRunStatusDone {
		t.Fatalf("external run: %+v", detail.Task.ExternalRun)
	}
	var history assistantwire.TaskTimeline
	if err := json.Unmarshal(e.must(http.MethodGet, newPath+"/timeline", "").Body.Bytes(), &history); err != nil {
		t.Fatal(err)
	}
	if len(history.Events) != 2 || history.Events[0].Kind != assistantwire.TaskEventCreated || history.Events[0].CauseRef != nil ||
		history.Events[1].Kind != assistantwire.TaskEventDelivered || history.Events[1].CauseRef == nil ||
		*history.Events[1].CauseRef != (assistantwire.TaskCauseRef{Kind: assistantwire.TaskCauseExternalRun, ID: "workflow/sample-run"}) {
		t.Fatalf("unexpected lifecycle: %+v", history.Events)
	}
}

func TestCoreTaskDetailExposesOptionalStage(t *testing.T) {
	e := newTodoEnv(t, nil)
	todoViewClock(e)
	enableCoreTaskReads(t, e.s)
	task := createLegacyTask(t, e, "Example task")
	path := "/api/v1/tasks/" + task.ID
	readTask := func() map[string]json.RawMessage {
		t.Helper()
		return decodeTaskReply[struct {
			Task map[string]json.RawMessage `json:"task"`
		}](t, e.must(http.MethodGet, path, "")).Task
	}

	withoutStage := readTask()
	if withoutStage["stage"] != nil || withoutStage["stage_kind"] != nil {
		t.Fatalf("expected omitted stage fields, got stage=%s, stage_kind=%s", withoutStage["stage"], withoutStage["stage_kind"])
	}

	e.s.publishRuntimeStage(task.ID, todoStage{Stage: "develop", Kind: "code"})
	withStage := readTask()
	if string(withStage["stage"]) != `"develop"` || string(withStage["stage_kind"]) != `"code"` {
		t.Fatalf("expected stage=develop and stage_kind=code, got stage=%s, stage_kind=%s", withStage["stage"], withStage["stage_kind"])
	}
}

func TestCoreTaskReadsGateWaitsWithLegacyViewDisabled(t *testing.T) {
	e := newTodoEnv(t, todoTestDB(t))
	todoViewClock(e)
	prerequisite := createLegacyTask(t, e, "Prepare the samples")
	subject := createLegacyTask(t, e, "Review the samples")
	gate, err := e.s.AddTodoBlocker(t.Context(), subject.ID, todoBlockerKindTodoDone, prerequisite.ID, "{}")
	if err != nil || gate == nil {
		t.Fatalf("add gate: %v, %v", gate, err)
	}
	setTodosV2Enabled(t, e.s, false)
	legacyPath := "/api/v1/todos/" + subject.ID
	before := e.must(http.MethodGet, legacyPath, "")
	legacyList := e.must(http.MethodGet, "/api/v1/todos", "")
	var legacy struct{ Todo listedTodo }
	if err := json.Unmarshal(before.Body.Bytes(), &legacy); err != nil || legacy.Todo.View == nil ||
		legacy.Todo.Wait != nil || legacy.Todo.View.Phase != assistantwire.TodoPhaseTodo {
		t.Fatalf("expected the legacy idle view: %s (%v)", before.Body, err)
	}

	enableCoreTaskReads(t, e.s)
	first := e.must(http.MethodGet, "/api/v1/tasks", "")
	var list assistantwire.TaskList
	if err := json.Unmarshal(first.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	id := assistantwire.TaskID(subject.ID)
	i := slices.IndexFunc(list.Tasks, func(task assistantwire.TaskSummary) bool { return task.ID == id })
	if i < 0 || list.Tasks[i].Phase != assistantwire.CoreTaskPhaseWaiting || list.Tasks[i].Wait == nil ||
		list.Tasks[i].Wait.Kind != assistantwire.TaskWaitKindDependency {
		t.Fatalf("Core list dropped the gate wait: %s", first.Body)
	}
	var detail taskDetails
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/tasks/"+subject.ID, "").Body.Bytes(), &detail); err != nil ||
		detail.Task.Phase != assistantwire.CoreTaskPhaseWaiting || detail.Task.Wait == nil ||
		detail.Task.Wait.Kind != assistantwire.TaskWaitKindDependency || len(detail.Gates) != 1 ||
		detail.Gates[0].ID != assistantwire.TodoBlockerID(gate.ID) {
		t.Fatalf("Core detail dropped the gate wait: %+v (%v)", detail, err)
	}
	after := e.must(http.MethodGet, legacyPath, "")
	if !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
		t.Fatal("the legacy detail acquired a Core-only wait")
	}
	if after := e.must(http.MethodGet, "/api/v1/todos", ""); !bytes.Equal(legacyList.Body.Bytes(), after.Body.Bytes()) ||
		legacyList.Header().Get("ETag") != after.Header().Get("ETag") {
		t.Fatal("the Core-only gate changed the legacy list or its ETag")
	}
	tag := first.Header().Get(assistantwire.TaskRevisionHeader)
	if got := e.must(http.MethodGet, "/api/v1/tasks/revision", "").Header().Get(assistantwire.TaskRevisionHeader); tag == "" || got != tag {
		t.Fatalf("gate wait revision = %q, want %q", got, tag)
	}
}

func TestCoreTaskReadsTimelineKeepsEventsWithoutUsableCauses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		run    assistantwire.TodoExternalRunID
	}{
		{name: "missing source", run: "run-1"},
		{name: "blank run ID", source: "workflow", run: " \t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := manyTodos(1)
			t.Cleanup(s.todoViewsStop)
			enableCoreTaskReads(t, s)
			const id = "todo_bench000000"
			s.tbriefs.mu.Lock()
			link := s.tbriefs.links[id]
			link.Continues = " \t "
			s.tbriefs.links[id] = link
			s.tbriefs.mu.Unlock()
			s.todos.mu.Lock()
			task := s.todos.todos[id]
			task.ExternalRun = &assistantwire.TodoExternalRun{
				Source: tc.source, RunID: tc.run, Status: assistantwire.TodoExternalRunStatusDone,
				UpdatedAt: task.CreatedAt.Add(time.Minute),
			}
			s.todos.mu.Unlock()

			w := serve(s, http.MethodGet, "/api/v1/tasks/"+id+"/timeline", "")
			var timeline assistantwire.TaskTimeline
			if err := json.Unmarshal(w.Body.Bytes(), &timeline); w.Code != http.StatusOK || err != nil {
				t.Fatalf("timeline: %d %s (%v)", w.Code, w.Body, err)
			}
			var kinds []assistantwire.TaskEventKind
			for _, event := range timeline.Events {
				kinds = append(kinds, event.Kind)
				if event.CauseRef != nil {
					t.Errorf("%s emitted an invalid cause: %+v", event.Kind, event.CauseRef)
				}
			}
			if !slices.Contains(kinds, assistantwire.TaskEventCreated) || !slices.Contains(kinds, assistantwire.TaskEventDelivered) {
				t.Fatalf("timeline lost lifecycle facts: %v", kinds)
			}
		})
	}
}

func TestCoreTaskReadsOpenOlderClosedTasksWithoutAListRead(t *testing.T) {
	s := manyTodos(60)
	t.Cleanup(s.todoViewsStop)
	enableCoreTaskReads(t, s)
	const id = "todo_bench000000"
	resp := serve(s, http.MethodGet, "/api/v1/tasks/"+id, "")
	var detail taskDetails
	if err := json.Unmarshal(resp.Body.Bytes(), &detail); resp.Code != http.StatusOK || err != nil ||
		detail.Task.ID != id || detail.Task.Phase != assistantwire.CoreTaskPhaseDone || detail.Task.Brief == nil {
		t.Fatalf("cold detail: %d %+v (%v)", resp.Code, detail.Task, err)
	}
	for _, path := range []string{"/api/v1/tasks", "/api/v1/todos?closed_limit=50"} {
		resp := serve(s, http.MethodGet, path, "")
		var page struct {
			Tasks, Todos []struct{ ID assistantwire.TaskID }
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &page); resp.Code != http.StatusOK || err != nil {
			t.Fatalf("bounded list %s: %d, %v", path, resp.Code, err)
		}
		for _, item := range slices.Concat(page.Tasks, page.Todos) {
			if item.ID == id {
				t.Fatalf("old task appeared in the bounded list %s", path)
			}
		}
	}
}

func TestCoreTaskReadsScopeBeforeCountsAndPreserveImages(t *testing.T) {
	e := newTodoEnv(t, nil)
	enableCoreTaskReads(t, e.s)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	e.sessions("server", scopeListed()[:2]...)
	ctx := t.Context()
	visible, err := e.s.createTaskTodo(ctx, "Visible task", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := e.s.createTaskTodo(ctx, "Private task", "", "h0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) *httptest.ResponseRecorder {
		return e.doAs(roleExtension, http.MethodGet, path, "")
	}
	head := read("/api/v1/tasks?limit=1")
	var list assistantwire.TaskList
	if err := json.Unmarshal(head.Body.Bytes(), &list); head.Code != http.StatusOK || err != nil || len(list.Tasks) != 1 ||
		list.Tasks[0].ID.String() != visible.ID || list.Counts.Open != 1 || list.NextCursor != "" || head.Header().Get(assistantwire.TaskRevisionHeader) != "" {
		t.Fatalf("scoped list = %d %+v (%v), headers %v", head.Code, list, err, head.Header())
	}
	for _, suffix := range []string{"", "/timeline"} {
		missing := read("/api/v1/tasks/missing" + suffix)
		refused := read("/api/v1/tasks/" + hidden.ID + suffix)
		if refused.Code != http.StatusNotFound || missing.Code != refused.Code || !bytes.Equal(missing.Body.Bytes(), refused.Body.Bytes()) {
			t.Fatalf("hidden task can be distinguished from missing: %d %s vs %d %s", refused.Code, refused.Body, missing.Code, missing.Body)
		}
		if w := read("/api/v1/tasks/" + visible.ID + suffix); w.Code != http.StatusOK {
			t.Fatalf("visible task %s: %d %s", suffix, w.Code, w.Body)
		}
	}
	e.must(http.MethodPatch, "/api/v1/todos/"+hidden.ID, `{"title":"Private edit"}`)
	if got := read("/api/v1/tasks?limit=1"); got.Header().Get("ETag") != head.Header().Get("ETag") {
		t.Fatal("a private task changed the scoped validator")
	}

	const imageID = "d0000000-0000-4000-8000-000000000001"
	withImage := postTodoImages(t, e, "", "", map[string]any{
		"title": "Diagram", "images": []any{todoImageInput(imageID, "image/png", pngData(t, 2, 3))},
	})
	if withImage.Code != http.StatusOK {
		t.Fatalf("create image fixture: %d %s", withImage.Code, withImage.Body)
	}
	task := decodeTodoWithImages(t, withImage.Body.Bytes())
	var detail taskDetails
	if err := json.Unmarshal(e.must(http.MethodGet, "/api/v1/tasks/"+task.ID, "").Body.Bytes(), &detail); err != nil ||
		len(detail.Task.Images) != 1 || !strings.Contains(detail.Task.Images[0].URL, "/api/v1/tasks/") {
		t.Fatalf("missing Core image link: %+v (%v)", detail.Task.Images, err)
	}
	for _, role := range []string{"", "answer"} {
		old := e.doAs(role, http.MethodGet, "/api/v1/todos/"+task.ID+"/images/"+imageID, "")
		new := e.doAs(role, http.MethodGet, detail.Task.Images[0].URL, "")
		if old.Code != http.StatusOK || new.Code != old.Code || !bytes.Equal(new.Body.Bytes(), old.Body.Bytes()) {
			t.Fatalf("%q image differs: %d vs %d", role, new.Code, old.Code)
		}
		for _, name := range []string{"Content-Type", "X-Content-Type-Options", "Cache-Control"} {
			if !slices.Equal(new.Header().Values(name), old.Header().Values(name)) {
				t.Fatalf("%q image header %s differs: %v vs %v", role, name, new.Header(), old.Header())
			}
		}
	}
	if w := read(detail.Task.Images[0].URL); w.Code != http.StatusForbidden {
		t.Fatalf("extension image: %d %s", w.Code, w.Body)
	}
}

func TestCoreTaskReadsRetryIncompleteExtensionLists(t *testing.T) {
	e := newTodoEnv(t, nil)
	enableCoreTaskReads(t, e.s)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	e.sessions("server", scopeListed()[:1]...)
	if _, err := e.s.createTaskTodo(t.Context(), "Visible task", "", "conv1", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.createTaskTodo(t.Context(), "Awaiting visibility", "", "pending-origin", "", ""); err != nil {
		t.Fatal(err)
	}
	legacy := e.doAs(roleExtension, http.MethodGet, "/api/v1/todos", "")
	var oldList todosList
	if err := json.Unmarshal(legacy.Body.Bytes(), &oldList); legacy.Code != http.StatusOK || err != nil ||
		!oldList.Partial || len(oldList.Todos) != 1 {
		t.Fatalf("legacy extension partial list: %d %s (%v)", legacy.Code, legacy.Body, err)
	}
	w := e.doAs(roleExtension, http.MethodGet, "/api/v1/tasks?limit=1", "")
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "30" ||
		!strings.Contains(w.Body.String(), `"code":"todo_not_told_yet"`) || w.Header().Get("ETag") != "" ||
		w.Header().Get(assistantwire.TaskRevisionHeader) != "" {
		t.Fatalf("incomplete Core list: %d %s %v", w.Code, w.Body, w.Header())
	}
}

type coreTaskDetailTestStore struct{ *memStore }

func (*coreTaskDetailTestStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

func TestCoreTaskDetailExposesDecisionReviewDismissal(t *testing.T) {
	st := &coreTaskDetailTestStore{memStore: &memStore{}}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	e := newTodoEnv(t, st)
	e.s.todos.loaded = true
	e.s.todos.todos = map[string]*Todo{"task": {ID: "task", Title: "Example task", Supervision: &Supervision{
		State: reviewNeedsUser, Reviews: []TaskReview{{At: at, Verdict: reviewNeedsUser, Note: "Original explanation"}},
	}}}
	e.s.accept.loaded = true
	e.s.accept.asks = map[string]*acceptAsk{"task": {
		AskedAt: at.Add(time.Second), Conclusion: true, Outcome: outcomeDecide,
		Reason: "Which option?", Recommend: "Option A",
		Options:  []DecisionOption{{Label: "Option A"}, {Label: "Option B"}},
		Deadline: at.Add(-time.Minute), Reversible: true,
	}}
	enableCoreTaskReads(t, e.s)

	readDetail := func() taskDetails {
		t.Helper()
		var detail taskDetails
		w := e.must(http.MethodGet, "/api/v1/tasks/task", "")
		if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode task detail: %v (%s)", err, w.Body)
		}
		return detail
	}

	before := readDetail()
	if before.Task.Ask == nil || before.Task.DecisionReview == nil || !before.Task.DecisionReview.ReviewAt.Equal(at) || before.Task.DecisionReview.DismissalID != "" {
		t.Fatalf("before dismiss: ask=%+v decision_review=%+v", before.Task.Ask, before.Task.DecisionReview)
	}

	dismissed := e.must(http.MethodPost, "/api/v1/tasks/task/decision-dismiss", dismissalBody(at, ""))
	var receipt decisionReview
	if err := json.Unmarshal(dismissed.Body.Bytes(), &receipt); err != nil || receipt.DismissalID == "" || !receipt.ReviewAt.Equal(at) {
		t.Fatalf("dismiss receipt: %s (%v)", dismissed.Body, err)
	}

	afterDismiss := readDetail()
	if afterDismiss.Task.Ask == nil || afterDismiss.Task.DecisionReview == nil ||
		afterDismiss.Task.DecisionReview.DismissalID != receipt.DismissalID || !afterDismiss.Task.DecisionReview.ReviewAt.Equal(at) {
		t.Fatalf("after dismiss detail: ask=%+v decision_review=%+v", afterDismiss.Task.Ask, afterDismiss.Task.DecisionReview)
	}

	e.must(http.MethodPost, "/api/v1/tasks/task/decision-undo-dismiss", dismissalBody(at, receipt.DismissalID))
	afterUndo := readDetail()
	if afterUndo.Task.DecisionReview == nil || afterUndo.Task.DecisionReview.DismissalID != "" || !afterUndo.Task.DecisionReview.ReviewAt.Equal(at) {
		t.Fatalf("after undo detail: decision_review=%+v", afterUndo.Task.DecisionReview)
	}
}
