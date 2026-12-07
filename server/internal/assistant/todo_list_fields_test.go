//go:build !assistant_shard || assistant_todo

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func todoListJSON[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func readTodoListJSON(t *testing.T, s *Service, query string) ([]json.RawMessage, map[string]json.RawMessage) {
	t.Helper()
	w := serve(s, http.MethodGet, "/api/v1/todos"+query, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos%s: %d %s", query, w.Code, w.Body)
	}
	fields := todoListJSON[map[string]json.RawMessage](t, w.Body.Bytes())
	rows := todoListJSON[[]json.RawMessage](t, fields["todos"])
	delete(fields, "todos")
	return rows, fields
}

func assertTodoListField(t *testing.T, row map[string]json.RawMessage, key string, want any) {
	t.Helper()
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if got := row[key]; !reflect.DeepEqual(todoListJSON[any](t, got), todoListJSON[any](t, raw)) {
		t.Errorf("%s = %s, want %s", key, got, raw)
	}
}

func TestTodosListFieldsKeepsLegacyBytes(t *testing.T) {
	s := manyTodos(4)
	snapshot, err := s.readTodoList(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "?fields=", "?closed_limit=2", "?limit=2"} {
		rows, _ := readTodoListJSON(t, s, query)
		want := snapshot.rows
		if query == "?closed_limit=2" || query == "?limit=2" {
			want = want[:2]
		}
		if len(rows) != len(want) {
			t.Fatalf("%s: got %d rows, want %d", query, len(rows), len(want))
		}
		for i, raw := range rows {
			legacy, err := json.Marshal(want[i])
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(raw, legacy) {
				t.Errorf("%s: row %d changed from the full encoding\ngot  %s\nwant %s", query, i, raw, legacy)
			}
		}
	}
}

func TestTodosListFieldsNotesPreservesFullTextAndWindow(t *testing.T) {
	const latestID, earlierID = "todo_bench000002", "todo_bench000001"
	notes := "  " + strings.Repeat("draft ", 40) + "  \r\n\nThe final paragraph.\n"
	wantNotes := map[string]string{latestID: notes, earlierID: ""}
	s := manyTodos(3)
	s.todos.mu.Lock()
	for id, text := range wantNotes {
		s.todos.todos[id].Notes = text
	}
	s.todos.mu.Unlock()

	for _, query := range []string{"?closed_limit=2", "?limit=2"} {
		t.Run(query, func(t *testing.T) {
			full, fullEnvelope := readTodoListJSON(t, s, query)
			list, listEnvelope := readTodoListJSON(t, s, query+"&fields=list")
			projected, envelope := readTodoListJSON(t, s, query+"&fields=notes")
			if len(full) != 2 || len(list) != 2 || len(projected) != 2 {
				t.Fatalf("row counts: full=%d list=%d notes=%d", len(full), len(list), len(projected))
			}
			if !reflect.DeepEqual(envelope, fullEnvelope) || !reflect.DeepEqual(envelope, listEnvelope) {
				t.Fatal("fields=notes changed the list envelope")
			}
			for i, id := range []string{latestID, earlierID} {
				got := todoListJSON[map[string]string](t, projected[i])
				want := map[string]string{"id": id, "notes": wantNotes[id]}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("row %d: got %v, want %v", i, got, want)
				}
				fullRow := todoListJSON[map[string]json.RawMessage](t, full[i])
				listRow := todoListJSON[map[string]json.RawMessage](t, list[i])
				if !bytes.Equal(fullRow["id"], listRow["id"]) || todoListJSON[string](t, fullRow["id"]) != id ||
					todoListJSON[string](t, fullRow["notes"]) != got["notes"] || listRow["notes"] != nil {
					t.Fatalf("row %s differs between representations", id)
				}
				if preview, has := listRow["notes_preview"]; has != (got["notes"] != "") ||
					has && !strings.HasPrefix(strings.TrimSpace(got["notes"]), todoListJSON[string](t, preview)) {
					t.Fatalf("row %s has a mismatched notes preview: %s", id, preview)
				}
			}
		})
	}
}

func TestTodosListFieldsProjectsRowsAfterRead(t *testing.T) {
	const parkedID, acceptedID, decisionID, plainID = "todo_bench000003", "todo_bench000002", "todo_bench000001", "todo_bench000000"
	prefix := strings.Repeat("界", 160) // i18n-ignore
	long := prefix + strings.Repeat(" later text", 250)
	notes := " \r\n\t\n  " + long + "  \r\nOriginal request quote in the middle\nEnd of notes"
	at := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	last := at.Add(2 * time.Minute)
	until := time.Date(2035, 10, 1, 10, 0, 0, 0, time.UTC)
	s := manyTodos(4)
	s.todos.mu.Lock()
	parked := s.todos.todos[parkedID]
	parked.DoneAt, parked.DoneBy, parked.DoneReason, parked.Agents = nil, "", "", nil
	parked.Notes = notes
	ledger := parked.Supervision
	ledger.State, ledger.Round, ledger.UpdatedAt = reviewParked, 4, last
	ledger.AutoReview, ledger.Waits, ledger.Investigation = &AutoReview{Judged: long}, &OwnerWait{Reason: long}, &investigationFindings{Version: 1}
	ledger.Progress = &TaskProgress{At: at, Kind: "progress", Step: 2, Steps: 5, Line: long, Text: "Agent's own wording", Detail: long, Evidence: []string{long}}
	ledger.Reviews = []TaskReview{
		{At: at.Add(-time.Minute), Verdict: reviewNeedsUser, Reason: "older owner question"},
		{At: at, Verdict: reviewNeedsUser, Reason: long, Note: long, Checks: []ReviewCheck{{Criterion: "PR merged to main", Evidence: long}}},
		{At: at.Add(time.Minute), Verdict: reviewRework, Note: "intermediate round"},
		{At: last, Verdict: reviewParked, Reason: "Waiting for a response", Note: long, Until: until, WaitingOn: "external_event", Parks: 3,
			Evidence: &ParkEvidence{Kind: "external_event", Target: "Response", URL: "https://example.com/status", Wake: "Response arrives",
				Ready: true, InteractionID: "interaction_fixture", RecordedBy: "conv1"}},
	}
	accepted := s.todos.todos[acceptedID].Supervision
	acceptedAskAt := accepted.UpdatedAt.Add(-time.Minute)
	accepted.Reviews = append([]TaskReview{{At: acceptedAskAt, Verdict: reviewNeedsUser, Reason: "Confirm the result"}}, accepted.Reviews...)
	accepted.Progress = &TaskProgress{At: at, Kind: "done", Text: "Tests passed", Detail: long}
	decision := s.todos.todos[decisionID]
	decision.DoneAt, decision.DoneBy, decision.DoneReason = nil, "", ""
	decision.Supervision.State, decision.Supervision.DoneWhen = reviewNeedsUser, nil
	decision.Supervision.Reviews = []TaskReview{{At: at, Verdict: reviewNeedsUser, Note: "Choose a destination",
		Checks: []ReviewCheck{{Criterion: "Deliver the report", Met: true, Evidence: "Report is ready"}}}}
	plain := s.todos.todos[plainID]
	plain.Supervision, plain.Notes = nil, " \r\n\t"
	s.todos.mu.Unlock()
	s.tbriefs.mu.Lock()
	brief := s.tbriefs.briefs[s.tbriefs.links[parkedID].Brief]
	brief.rec.Request = &BriefRequest{Text: long, At: at, Conversation: "conv1", MessageID: "message_fixture"}
	brief.st.Log = []BriefEvent{{Kind: briefEventScope, At: at, Why: long, DoneWhen: []string{"PR merged to main"}}}
	brief.st.Result = &BriefResult{At: at, AlsoDone: []string{long}}
	decisionBrief := s.tbriefs.briefs[s.tbriefs.links[decisionID].Brief]
	decisionBrief.rec.Goal, decisionBrief.rec.DoneWhen, decisionBrief.rec.Request = "Deliver the report", nil, nil
	delete(s.tbriefs.links, plainID)
	s.tbriefs.mu.Unlock()
	s.accept.mu.Lock()
	s.accept.loaded = true
	s.accept.asks = map[string]*acceptAsk{decisionID: {AskedAt: at, Conclusion: true, Outcome: outcomeDecide,
		Reason: "Where should the report go?", Recommend: "Inbox", Options: []DecisionOption{{Label: "Inbox"}, {Label: "Archive"}}}}
	s.accept.mu.Unlock()

	full, fullEnvelope := readTodoListJSON(t, s, "")
	projected, projectedEnvelope := readTodoListJSON(t, s, "?fields=list")
	if len(full) != 4 || len(projected) != len(full) || fullEnvelope["board"] == nil || fullEnvelope["counts"] == nil {
		t.Fatal("fixture must have four list rows, counts and a board")
	}
	if !reflect.DeepEqual(fullEnvelope, projectedEnvelope) {
		t.Fatal("projection changed the list envelope")
	}
	projectionKeys := []string{"notes", "notes_preview", "brief", "supervision", "lineage"}
	for i, raw := range projected {
		f := todoListJSON[map[string]json.RawMessage](t, full[i])
		p := todoListJSON[map[string]json.RawMessage](t, raw)
		if p["notes"] != nil {
			t.Error("a projected row carries full notes")
		}
		for _, key := range projectionKeys {
			delete(f, key)
			delete(p, key)
		}
		if !reflect.DeepEqual(f, p) {
			t.Errorf("row %d changed fields outside the projection", i)
		}
	}
	row := todoListJSON[map[string]json.RawMessage](t, projected[0])
	assertTodoListField(t, row, "id", parkedID)
	for _, key := range []string{"view", "wait", "primary_wait"} {
		if row[key] == nil {
			t.Errorf("fixture must have %s on the parked row", key)
		}
	}
	assertTodoListField(t, row, "notes_preview", prefix)
	assertTodoListField(t, row, "brief", map[string]any{"request": map[string]any{"at": at, "text": prefix}})
	assertTodoListField(t, row, "lineage", []map[string]any{{"current": true}})
	assertTodoListField(t, row, "supervision", map[string]any{
		"supervisor": "conv1", "state": reviewParked, "round": 4, "updated_at": last,
		"done_when": []string{"PR merged to main", "a test covers landscape"},
		"criteria": []map[string]any{
			{"criterion": "PR merged to main", "state": "pending"},
			{"criterion": "a test covers landscape", "state": "pending"},
		},
		"progress": map[string]any{"at": at, "kind": "progress", "step": 2, "steps": 5, "text": prefix},
		"reviews": []map[string]any{
			{"at": at, "verdict": reviewNeedsUser, "reason": prefix, "note": prefix,
				"checks": []map[string]any{{"criterion": "PR merged to main", "met": false}}},
			{"at": last, "verdict": reviewParked, "reason": "Waiting for a response", "note": prefix},
		},
		"parked": map[string]any{"reason": "Waiting for a response", "until": until, "waiting_on": "external_event", "count": 3,
			"evidence": map[string]any{"kind": "external_event", "target": "Response", "url": "https://example.com/status",
				"wake": "Response arrives", "ready": true, "interaction_id": "interaction_fixture"}},
	})
	acceptedRow := todoListJSON[map[string]json.RawMessage](t, projected[1])
	assertTodoListField(t, acceptedRow, "lineage", []map[string]any{{"current": true, "machine": "box", "session_id": "s000002", "agent": "claude"}})
	acceptedSup := todoListJSON[map[string]json.RawMessage](t, acceptedRow["supervision"])
	assertTodoListField(t, acceptedSup, "progress", map[string]any{"at": at, "kind": "done", "text": "Tests passed"})
	assertTodoListField(t, acceptedSup, "reviews", []map[string]any{
		{"at": acceptedAskAt, "verdict": reviewNeedsUser, "reason": "Confirm the result"},
		{"at": accepted.UpdatedAt, "verdict": reviewAccepted, "note": "merged and covered by a UI test",
			"checks": []map[string]any{{"criterion": "PR merged to main", "met": true}, {"criterion": "a test covers landscape", "met": true}}},
	})
	decisionRow := todoListJSON[map[string]json.RawMessage](t, projected[2])
	for _, key := range []string{"decision_review", "ask"} {
		if decisionRow[key] == nil {
			t.Errorf("fixture must have %s on the decision row", key)
		}
	}
	assertTodoListField(t, decisionRow, "brief", map[string]any{})
	goal := todoListJSON[map[string]any](t, decisionRow["goal_review"])
	if goal["text"] != "Deliver the report" || goal["checked"] != true || goal["evidence"] != "Report is ready" {
		t.Errorf("goal review did not use the full brief and ledger: %v", goal)
	}
	decisionSup := todoListJSON[map[string]json.RawMessage](t, decisionRow["supervision"])
	// The goal check is already represented in goal_review before this projection runs.
	assertTodoListField(t, decisionSup, "reviews", []map[string]any{{"at": at, "verdict": reviewNeedsUser, "note": "Choose a destination"}})
	plainRow := todoListJSON[map[string]json.RawMessage](t, projected[3])
	for _, key := range projectionKeys {
		if plainRow[key] != nil {
			t.Errorf("plain row unexpectedly has %s", key)
		}
	}
	t.Logf("parked row JSON: %d bytes full, %d bytes projected", len(full[0]), len(projected[0]))

	window, windowEnvelope := readTodoListJSON(t, s, "?closed_limit=1")
	compactWindow, compactWindowEnvelope := readTodoListJSON(t, s, "?closed_limit=1&fields=list")
	if len(window) != 3 || windowEnvelope["closed_next_cursor"] == nil || string(windowEnvelope["closed_has_more"]) != "true" ||
		!reflect.DeepEqual(windowEnvelope, compactWindowEnvelope) || !reflect.DeepEqual(compactWindow, projected[:3]) {
		t.Fatal("closed history projection changed the window, cursor or list metadata")
	}
	_, fullPageEnvelope := readTodoListJSON(t, s, "?limit=2")
	page, pageEnvelope := readTodoListJSON(t, s, "?limit=2&fields=list")
	if !reflect.DeepEqual(fullPageEnvelope, pageEnvelope) || !reflect.DeepEqual(page, projected[:2]) {
		t.Fatal("first projected page differs from the corresponding list rows or full page metadata")
	}
	cursor := todoListJSON[string](t, pageEnvelope["next_cursor"])
	query := "?cursor=" + url.QueryEscape(cursor)
	_, fullTailEnvelope := readTodoListJSON(t, s, query)
	tail, tailEnvelope := readTodoListJSON(t, s, query+"&fields=list")
	if !reflect.DeepEqual(fullTailEnvelope, tailEnvelope) || !reflect.DeepEqual(tail, projected[2:]) {
		t.Fatal("the same cursor must continue in either representation")
	}

	detail := serve(s, http.MethodGet, "/api/v1/todos/"+parkedID+"?fields=list", "")
	if detail.Code != http.StatusOK {
		t.Fatalf("detail: %d %s", detail.Code, detail.Body)
	}
	item := todoListJSON[struct{ Todo listedTodo }](t, detail.Body.Bytes()).Todo
	if item.Notes != notes || item.Brief == nil || item.Brief.Request.Text != long || len(item.Brief.Log) == 0 ||
		item.Brief.Result == nil || len(item.Lineage) != 2 || item.Supervision == nil || len(item.Supervision.Reviews) != 4 ||
		len(item.Supervision.Criteria) == 0 || item.Supervision.AutoReview == nil || item.Supervision.Progress.Detail != long ||
		len(item.Supervision.Progress.Evidence) != 1 || item.Supervision.Waits == nil || item.Supervision.Investigation == nil {
		t.Fatal("detail lost full row data after a list read")
	}
}

// Count the marks the same way as checklist and checkCount in web/src/lib/supervision.ts (#22450).
func todoListChecklistCount(v *Supervision) (met, total int) {
	latest := make(map[string]bool)
	current := len(v.DoneWhen) > 0 && v.Criteria != nil
	if current {
		for _, c := range v.Criteria {
			latest[c.Criterion] = c.State == "met" && !slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale })
		}
	} else {
		for _, review := range v.Reviews {
			for _, check := range review.Checks {
				latest[check.Criterion] = check.Met
			}
		}
	}
	settled := !current && v.State == reviewAccepted && len(v.Reviews) > 0 && v.Reviews[len(v.Reviews)-1].Verdict == reviewAccepted
	for _, criterion := range v.DoneWhen {
		if passed, checked := latest[criterion]; checked || !settled {
			total++
			if passed {
				met++
			}
		}
	}
	if !current {
		for criterion, passed := range latest {
			if !slices.Contains(v.DoneWhen, criterion) {
				total++
				if passed {
					met++
				}
			}
		}
	}
	return met, total
}

func TestTodosListFieldsKeepsChecklistCounts(t *testing.T) {
	const currentID, legacyID = "todo_bench000001", "todo_bench000000"
	prefix := strings.Repeat("界", 160) // i18n-ignore
	passed, stale, missing := prefix+" passes", prefix+" needs fresh evidence", "Release notes are ready"
	s := manyTodos(2)
	s.todos.mu.Lock()
	current, legacy := s.todos.todos[currentID], s.todos.todos[legacyID]
	at := current.UpdatedAt
	current.PRStatus = &TodoPRStatus{URL: current.PRURL, HeadOID: "current", State: "open", CheckedAt: at}
	current.Supervision.DoneWhen = []string{passed, stale, missing}
	current.Supervision.Criteria = []db.TodoCriterion{
		{Criterion: passed, State: "met", Evidence: "Tests passed",
			Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindFile, Path: "report.txt"}}},
		{Criterion: stale, State: "met", At: &at,
			Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: current.PRURL, HeadOid: "previous"}}},
		{Criterion: missing, State: "not_met", Evidence: "Still in draft"},
	}
	legacy.Supervision.DoneWhen = nil
	legacy.Supervision.Reviews = []TaskReview{
		{At: at.Add(-3 * time.Minute), Verdict: reviewRework, Checks: []ReviewCheck{{Criterion: "Send summary", Met: true}}},
		{At: at.Add(-2 * time.Minute), Verdict: reviewNeedsUser, Checks: []ReviewCheck{
			{Criterion: "Confirm numbers", Met: true}, {Criterion: "Publish report", Met: false, Evidence: "Awaiting a decision"},
		}},
		{At: at.Add(-time.Minute), Verdict: reviewRework, Checks: []ReviewCheck{{Criterion: "Confirm numbers", Met: false}}},
		{At: at, Verdict: reviewAccepted, Checks: []ReviewCheck{{Criterion: "Publish report", Met: true, Evidence: "Report is ready"}}},
	}
	s.todos.mu.Unlock()

	full, _ := readTodoListJSON(t, s, "")
	projected, _ := readTodoListJSON(t, s, "?fields=list")
	if len(full) != 2 || len(projected) != 2 {
		t.Fatalf("got %d full and %d projected rows, want two each", len(full), len(projected))
	}
	for i, want := range []struct {
		id  string
		met int
	}{{currentID, 1}, {legacyID, 2}} {
		p := todoListJSON[map[string]json.RawMessage](t, projected[i])
		f := todoListJSON[map[string]json.RawMessage](t, full[i])
		assertTodoListField(t, p, "id", want.id)
		assertTodoListField(t, f, "id", want.id)
		fullMet, fullTotal := todoListChecklistCount(todoListJSON[*Supervision](t, f["supervision"]))
		projMet, projTotal := todoListChecklistCount(todoListJSON[*Supervision](t, p["supervision"]))
		if fullMet != want.met || fullTotal != 3 || projMet != fullMet || projTotal != fullTotal {
			t.Errorf("%s: projected count %d/%d, full count %d/%d, want both %d/3",
				want.id, projMet, projTotal, fullMet, fullTotal, want.met)
		}
	}

	currentRow := todoListJSON[map[string]json.RawMessage](t, projected[0])
	currentSup := todoListJSON[map[string]json.RawMessage](t, currentRow["supervision"])
	assertTodoListField(t, currentSup, "done_when", []string{passed, stale, missing})
	assertTodoListField(t, currentSup, "criteria", []map[string]any{
		{"criterion": passed, "state": "met"},
		{"criterion": stale, "state": "pending", "artifacts": []map[string]any{{"stale": true}}},
		{"criterion": missing, "state": "not_met"},
	})
	legacyRow := todoListJSON[map[string]json.RawMessage](t, projected[1])
	legacySup := todoListJSON[map[string]json.RawMessage](t, legacyRow["supervision"])
	if legacySup["done_when"] != nil || legacySup["criteria"] != nil {
		t.Error("legacy review checks should be the only source of criteria")
	}
	assertTodoListField(t, legacySup, "reviews", []map[string]any{
		{"at": at.Add(-2 * time.Minute), "verdict": reviewNeedsUser, "checks": []map[string]any{
			{"criterion": "Confirm numbers", "met": true}, {"criterion": "Publish report", "met": false},
		}},
		{"at": at, "verdict": reviewAccepted, "checks": []map[string]any{
			{"criterion": "Publish report", "met": true}, {"criterion": "Send summary", "met": true}, {"criterion": "Confirm numbers", "met": false},
		}},
	})
}

func TestTodosListFieldsPageBudgetUsesProjectedBytes(t *testing.T) {
	s := manyTodos(4)
	s.todos.mu.Lock()
	for _, row := range s.todos.todos {
		row.Notes = strings.Repeat("<", todoPageBudgetBytes/4) // JSON escaping makes even one full row oversized.
	}
	s.todos.mu.Unlock()
	full, fullEnvelope := readTodoListJSON(t, s, "?limit=4")
	if len(full) != 1 || string(fullEnvelope["oversized"]) != "true" {
		t.Fatal("the full row should exceed the page budget")
	}
	rows, envelope := readTodoListJSON(t, s, "?limit=4&fields=list")
	if len(rows) != 4 || envelope["oversized"] != nil || string(envelope["has_more"]) != "false" {
		t.Fatalf("projected rows did not fit: %d rows, metadata %v", len(rows), envelope)
	}

	// Large fields that survive projection still count at their JSON-encoded size.
	title := strings.Repeat("<", todoPageBudgetBytes/9)
	s.todos.mu.Lock()
	for _, row := range s.todos.todos {
		row.Title = title
	}
	s.todos.mu.Unlock()
	rows, envelope = readTodoListJSON(t, s, "?limit=4&fields=list")
	if len(rows) != 1 || len(rows[0]) < 2<<20 || len(rows[0]) >= todoPageBudgetBytes || envelope["oversized"] != nil ||
		string(envelope["has_more"]) != "true" || envelope["next_cursor"] == nil {
		t.Fatalf("projected page did not respect the encoded budget: %d rows, metadata %v", len(rows), envelope)
	}
}

func TestTodosListFieldsRejectsInvalidValues(t *testing.T) {
	s := manyTodos(0)
	for _, query := range []string{"?fields=full", "?closed_limit=1&fields=List", "?limit=1&fields=list&fields=unknown", "?fields=list&fields=notes"} {
		w := serve(s, http.MethodGet, "/api/v1/todos"+query, "")
		body := todoListJSON[struct{ Code string }](t, w.Body.Bytes())
		if w.Code != http.StatusBadRequest || body.Code != "invalid_todo_fields" {
			t.Errorf("%s: %d %s", query, w.Code, w.Body)
		}
	}
}

func TestTodosListFieldsKeepsExtensionScope(t *testing.T) {
	const shown, hidden = "todo_bench000000", "todo_bench000001"
	s := manyTodos(2)
	s.noteConversationSpaces(context.Background(), []db.ConversationSpace{
		{MachineID: "box", SessionID: "conv1"},
		{MachineID: "box", SessionID: "h0", Space: SpaceHealth},
	})
	s.tbriefs.mu.Lock()
	brief := s.tbriefs.briefs[s.tbriefs.links[hidden].Brief]
	brief.st.Log = []BriefEvent{{Kind: briefEventScope, By: "h0", Todo: hidden}}
	s.tbriefs.mu.Unlock()
	for _, query := range []string{"?fields=list", "?closed_limit=1&fields=list", "?limit=2&fields=list", "?fields=notes"} {
		w := serveAs(s, roleExtension, http.MethodGet, "/api/v1/todos"+query, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, w.Code, w.Body)
		}
		out := todoListJSON[todosList](t, w.Body.Bytes())
		if out.Partial || len(out.Todos) != 1 || out.Todos[0].ID != shown {
			t.Errorf("%s: the projected list must still hide a to-do whose brief log names a hidden conversation: %s", query, w.Body)
		}
	}
}
