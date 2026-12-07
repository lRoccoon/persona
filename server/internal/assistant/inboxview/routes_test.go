package inboxview_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

type observedStore struct {
	*repositorystore.Store
	linkReads, bindingReads, requestedRefs, progressReads int
	progressErr                                           error
}

func (s *observedStore) ListTaskWorkspaceProgress(ctx context.Context, ids []string) (map[string]db.TaskWorkspaceProgressRow, error) {
	s.progressReads++
	if s.progressErr != nil {
		return nil, s.progressErr
	}
	return s.Store.ListTaskWorkspaceProgress(ctx, ids)
}

func (s *observedStore) InboxTodoLinks(ctx context.Context, ids []string) ([]db.InboxTodoLink, error) {
	s.linkReads++
	return s.Store.InboxTodoLinks(ctx, ids)
}

func (s *observedStore) InboxTodoBindings(ctx context.Context, refs []w.ExternalRef) ([]w.ExternalBindingMatch, error) {
	s.bindingReads++
	s.requestedRefs = len(refs)
	return s.Store.InboxTodoBindings(ctx, refs)
}

func openStore(t *testing.T) *observedStore {
	t.Helper()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return &observedStore{Store: repositorystore.New(database)}
}

func newItem(id string, now time.Time) assistant.InboxItem {
	return assistant.InboxItem{ID: id, Title: "Prepare the examples", Source: "mail", StartedAt: now, UpdatedAt: now, Tier: assistant.TierAction}
}

func seedItems(t *testing.T, st *observedStore, items ...assistant.InboxItem) {
	t.Helper()
	for _, item := range items {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutInboxItem(t.Context(), item.ID, raw, item.UpdatedAt, item.DoneAt); err != nil {
			t.Fatal(err)
		}
	}
}

func newService(st *observedStore) *assistant.Service {
	return newServiceWithHub(st, testHub{})
}

func newServiceWithHub(st *observedStore, hub testHub) *assistant.Service {
	return assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
}

type testHub struct {
	onInboxChanged func(w.InboxChanged)
}

func (testHub) Hello(context.Context) (assistant.Hello, error) { return assistant.Hello{}, nil }
func (testHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	if call.Method == w.InboxConfigMethod {
		return json.RawMessage(`{}`), nil
	}
	return nil, fmt.Errorf("unexpected app call %s", call.Method)
}
func (testHub) Tell(string, any) error                         { return nil }
func (testHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h testHub) InboxChanged(_ context.Context, change w.InboxChanged) {
	if h.onInboxChanged != nil {
		h.onInboxChanged(change)
	}
}
func (testHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (testHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return nil, errors.New("no devices in Inbox test")
}
func (testHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (testHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func request[T any](t *testing.T, s *assistant.Service, method, path, body, role string, status int) T {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Accept-Language", "en")
	req.Header.Set(assistant.RoleHeader, role)
	res := httptest.NewRecorder()
	s.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, res.Code, status, res.Body)
	}
	var out T
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return out
}

// This decodes the original iPhone object-only shape, then sends the original undo envelope back verbatim.
func TestInboxPersonalTodoAndUndo(t *testing.T) {
	st := openStore(t)
	now := time.Now().UTC()
	seedItems(t, st, newItem("manual", now), newItem("stale", now), newItem("legacy", now))
	s := newService(st)
	const path = "/api/v1/inbox/todo"
	request[json.RawMessage](t, s, "POST", path, `{"items":[{"id":"manual"}],"section":"bad\u0000section"}`, "", 400)
	type ref struct {
		ID string `json:"id"`
	}
	type reply struct {
		Todos []struct {
			Item ref `json:"item"`
			Todo ref `json:"todo"`
		} `json:"todos"`
		Undo json.RawMessage `json:"undo"`
	}
	made := request[reply](t, s, "POST", path, `{"items":[{"id":"manual"},{"id":"manual"},{"id":"stale","version":"old"}],"due_date":"2026-12-05","section":"  Home  "}`, "", 200)
	legacy := request[reply](t, s, "POST", path, `{"items":[{"id":"legacy"}]}`, "", 200)
	if len(made.Todos) != 1 || made.Todos[0].Item.ID != "manual" || made.Todos[0].Todo.ID == "" || len(legacy.Todos) != 1 {
		t.Fatalf("iPhone creation response: %+v, %+v", made, legacy)
	}
	todoID := made.Todos[0].Todo.ID
	rows, err := st.ListTodos(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatalf("duplicate or stale request left a to-do: %v, %v", rows, err)
	}
	checkPersonal(t, st, todoID, "manual", "Home")
	checkPersonal(t, st, legacy.Todos[0].Todo.ID, "legacy", "")
	item := request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/manual", "", "", 200)
	if len(item.LinkedPersonalTodos) != 1 || string(item.LinkedPersonalTodos[0].ID) != todoID || item.DoneBy != "todo" {
		t.Fatalf("filed Inbox item: %+v", item)
	}
	result := request[struct {
		Changed []assistant.InboxItem `json:"changed"`
	}](t, s, "POST", path+"/undo", string(made.Undo), "", 200)
	if len(result.Changed) != 1 || result.Changed[0].ID != "manual" || result.Changed[0].DoneAt != nil {
		t.Fatalf("undo did not reopen the row: %+v", result)
	}
	if _, err := st.GetTodo(t.Context(), todoID); !errors.Is(err, db.ErrTodoNotFound) {
		t.Fatalf("to-do after undo: %v", err)
	}
	if details, err := st.PersonalTodoDetails(t.Context(), []string{todoID}); err != nil || len(details) != 0 {
		t.Fatalf("extension row after undo: %+v, %v", details, err)
	}
	item = request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/manual", "", "", 200)
	if len(item.LinkedPersonalTodos) != 0 {
		t.Fatalf("undo left a projected link: %+v", item.LinkedPersonalTodos)
	}
}

func checkPersonal(t *testing.T, st *observedStore, id, inboxID, section string) {
	t.Helper()
	todo, err := st.GetTodo(t.Context(), id)
	if err != nil || todo.ItemType != db.ItemTypePersonal || todo.InboxItem != inboxID {
		t.Fatalf("personal ledger row: %+v, %v", todo, err)
	}
	details, err := st.PersonalTodoDetails(t.Context(), []string{id})
	if got, ok := details[id]; err != nil || !ok || got.Section != section {
		t.Fatalf("personal extension row: %+v, %v", details, err)
	}
}

func TestInboxConfirmPersonalTodoPreservesPromiseID(t *testing.T) {
	st := openStore(t)
	now := time.Now().UTC()
	item := newItem("promise", now)
	item.Source, item.Last = "larkcli", "om_example"
	item.Connector = &assistant.InboxConnector{OwnerPromise: &connectorwire.OwnerPromise{ChatID: "oc_example", TopicID: "omt_example"}}
	item.Suggestion = &assistant.InboxSuggestion{Version: 1, Kind: assistant.SuggestTodo, Text: "Check the example import", At: now}
	item.SuggestSeq = 1
	seedItems(t, st, item)
	s := newService(st)
	const path = "/api/v1/inbox/promise/suggestion"
	bad := fmt.Sprintf(`{"version":1,"action":"confirm","section":%q}`, strings.Repeat("a", 65))
	request[json.RawMessage](t, s, "POST", path, bad, "", 400)
	const body = `{"version":1,"action":"confirm","section":"Follow up"}`
	request[assistant.InboxItem](t, s, "POST", path, body, "", 200)
	digest := sha256.Sum256([]byte("owner-promise-todo\npromise"))
	checkPersonal(t, st, fmt.Sprintf("todo_%x", digest[:8]), item.ID, "Follow up")
	request[json.RawMessage](t, newService(st), "POST", path, body, "", 409)
	rows, err := st.ListTodos(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("replayed promise: %+v, %v", rows, err)
	}
}

func TestInboxListAndDetailProjectLiveAssociations(t *testing.T) {
	st := openStore(t)
	ctx, now := t.Context(), time.Now().UTC()
	chat := w.ExternalRef{Provider: "lark", Channel: "2", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_example"}}
	thread := chat
	thread.Item = w.ExternalRefNode{Kind: "thread", ID: "omt_example"}
	path, err := externalbindingadapt.Path(thread)
	if err != nil {
		t.Fatal(err)
	}
	item, history := newItem("inbox-live", now), newItem("inbox-history", now)
	item.ExternalPath, history.ExternalPath, history.DoneAt = path, path, &now
	history.Parent = &assistant.InboxParent{Kind: assistant.ParentInbox, ID: item.ID}
	item.Agent = &assistant.InboxAgent{TodoID: "agent"}
	item.TodoForward = &assistant.InboxTodoForward{TodoID: "forward"}
	seedItems(t, st, item, history, newItem("plain", now), newItem("17", now))
	create := func(id, item, itemType string, doneAt *time.Time) {
		t.Helper()
		if err := st.CreateTodo(ctx, db.TodoRow{ID: id, InboxItem: item, ItemType: itemType, Title: id + " title", CreatedAt: now, UpdatedAt: now, DoneAt: doneAt}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"follow", "forward", "agent", "unrelated"} {
		create(id, "", db.ItemTypeTask, nil)
	}
	create("closed", "", db.ItemTypeTask, &now)
	create("backlink", item.ID, db.ItemTypeTask, nil)
	create("personal", item.ID, db.ItemTypePersonal, &now)
	create("legacy", item.ID, "", nil)
	for _, link := range []db.TaskLinkRow{
		{ID: "inbox-follow", TaskID: "follow", Kind: "inbox_item", ExternalRef: item.ID, TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference(), MetaJSON: json.RawMessage(`{"inbox_item_id":"inbox-live"}`)}, CreatedAt: now, UpdatedAt: now},
		{ID: "not-a-string", TaskID: "unrelated", Kind: "inbox_item", ExternalRef: "17", TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkReference(), MetaJSON: json.RawMessage(`{"inbox_item_id":17}`)}, CreatedAt: now, UpdatedAt: now},
	} {
		if _, err := st.TaskLinks().CreateLink(ctx, link); err != nil {
			t.Fatal(err)
		}
	}
	bind := func(ref w.ExternalRef, kind w.ExternalTargetKind, id w.ExternalTargetID) w.ExternalBindingID {
		t.Helper()
		binding, err := st.CreateExternalBinding(ctx, w.ExternalBindingInput{ExternalRef: ref, TargetKind: kind, TargetID: id})
		if err != nil {
			t.Fatal(err)
		}
		return binding.ID
	}
	specific := bind(thread, w.ExternalTargetTodo, "follow")
	bind(chat, w.ExternalTargetTodo, "follow")
	bind(thread, w.ExternalTargetTodo, "closed")
	bind(thread, w.ExternalTargetDirection, "unrelated")
	s := newService(st)
	type page struct {
		Cursor string                `json:"cursor"`
		Delta  bool                  `json:"delta"`
		Items  []assistant.InboxItem `json:"items"`
	}
	first := request[page](t, s, "GET", "/api/v1/inbox?chain=last&since=0", "", "", 200)
	if st.linkReads != 1 || st.bindingReads != 1 || st.requestedRefs != len(path) {
		t.Fatalf("batch reads: links %d, bindings %d, refs %d", st.linkReads, st.bindingReads, st.requestedRefs)
	}
	detail := request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/inbox-live", "", "", 200)
	regular := request[page](t, s, "GET", "/api/v1/inbox", "", "", 200)
	for _, list := range []page{first, regular} {
		found := false
		for _, listed := range list.Items {
			if listed.ID == item.ID {
				found = reflect.DeepEqual(listed.InboxItemProjection, detail.InboxItemProjection)
			}
		}
		if !found {
			t.Fatalf("list did not project the same links as detail: list=%+v detail=%+v", list.Items, detail.InboxItemProjection)
		}
	}
	want := []w.InboxLinkedTask{
		{ID: "agent", Title: "agent title", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaAgent, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceManual, StatusLine: "Not started"},
		{ID: "backlink", Title: "backlink title", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourcePlan, StatusLine: "Not started"},
		{ID: "follow", Title: "follow title", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaEntity, Following: true, BindingID: specific, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceBinding, StatusLine: "Not started"},
		{ID: "forward", Title: "forward title", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaForward, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceForward, StatusLine: "Not started"},
	}
	if !reflect.DeepEqual(detail.LinkedTasks, want) {
		t.Fatalf("linked_tasks: got %+v, want %+v", detail.LinkedTasks, want)
	}
	if got := detail.LinkedPersonalTodos; len(got) != 2 || got[0].ID != "legacy" || got[0].Done || got[1].ID != "personal" || !got[1].Done {
		t.Fatalf("linked_personal_todos: %+v", got)
	}
	if e := detail.ExternalEntities; len(e) != 2 || e[0].Ref != thread || e[1].Ref != chat || e[0].DefaultBind || e[1].DefaultBind || e[0].DeliveryRoute != w.InboxEntitySupervisorFirst || e[1].DeliveryRoute != w.InboxEntitySupervisorFirst {
		t.Fatalf("external_entities: %+v", e)
	}
	for _, id := range []string{"plain", "17"} {
		raw := request[json.RawMessage](t, s, "GET", "/api/v1/inbox/"+id, "", "", 200)
		for _, key := range []string{`"linked_tasks"`, `"linked_personal_todos"`, `"external_entities"`} {
			if bytes.Contains(raw, []byte(key)) {
				t.Fatalf("ordinary Inbox row carries an empty projection: %s", raw)
			}
		}
	}
	if got := request[page](t, s, "GET", "/api/v1/inbox/done", "", "", 200); len(got.Items) != 1 || len(got.Items[0].LinkedTasks) != 1 ||
		got.Items[0].LinkedTasks[0].BindingID != specific || got.Items[0].LinkedTasks[0].LinkState != w.TaskLinkStateConfirmed ||
		got.Items[0].LinkedTasks[0].SourceKind != w.TaskLinkSourceBinding {
		t.Fatalf("history projection: %+v", got.Items)
	}
	if got := request[assistant.InboxTree](t, s, "GET", "/api/v1/inbox/tree/inbox/inbox-live", "", "", 200); got.Item == nil ||
		!reflect.DeepEqual(got.Item.LinkedTasks, want) || len(got.Children) != 1 || len(got.Children[0].LinkedTasks) != 1 ||
		got.Children[0].LinkedTasks[0].LinkState != w.TaskLinkStateConfirmed {
		t.Fatalf("tree projection: %+v", got)
	}
	s.SetExtensions(testScopeExt{scope: modapi.InboxScope{ID: "mail-scope", Name: "Mail"}, channels: []modapi.InboxScopeChannel{{Source: "mail"}}})
	beforeScopeReads := st.linkReads
	scoped := request[page](t, s, "GET", "/api/v1/inbox?scope=mail-scope", "", "", 200)
	if st.linkReads-beforeScopeReads != 1 {
		t.Fatalf("scoped list should issue exactly 1 batch link query, got %d", st.linkReads-beforeScopeReads)
	}
	foundScoped := false
	for _, it := range scoped.Items {
		if it.ID == item.ID {
			foundScoped = reflect.DeepEqual(it.LinkedTasks, want)
		}
	}
	if !foundScoped {
		t.Fatalf("scoped list did not project full linked_tasks metadata: %+v", scoped.Items)
	}
	if got := request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/inbox-live", "", "extension", 200); len(got.LinkedTasks) != 0 || len(got.LinkedPersonalTodos) != 0 {
		t.Fatalf("extension received private task summaries: %+v", got.InboxItemProjection)
	}
	request[json.RawMessage](t, s, "PATCH", "/api/v1/todos/follow", `{"title":"Updated title","done":true}`, "", 200)
	delta := request[page](t, s, "GET", "/api/v1/inbox?chain=last&since="+first.Cursor, "", "", 200)
	if !delta.Delta || len(delta.Items) != 2 {
		t.Fatalf("a task-only change did not update its Inbox rows: %+v", delta)
	}
	detail = request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/inbox-live", "", "", 200)
	if got := detail.LinkedTasks[2]; got.ID != "follow" || got.Title != "Updated title" || got.Phase != w.CoreTaskPhaseDone ||
		got.Via != w.InboxTaskViaLink || got.Following || got.BindingID != "" ||
		got.LinkID != "inbox-follow" || got.LinkState != w.TaskLinkStateConfirmed || got.SourceKind != w.TaskLinkSourceManual {
		t.Fatalf("closed task should keep its static link metadata: %+v", got)
	}
	var stored json.RawMessage
	if err := st.QueryRow(ctx, `SELECT data FROM inbox_items WHERE id = $1`, item.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(`"linked_tasks"`)) || bytes.Contains(stored, []byte(`"external_entities"`)) || bytes.Contains(stored, []byte(`"linked_personal_todos"`)) {
		t.Fatalf("response projection leaked into durable storage: %s", stored)
	}
}

func TestInboxProjectionSuppressesRejectedTombstonesAndShowsSuggested(t *testing.T) {
	st := openStore(t)
	ctx, now := t.Context(), time.Now().UTC()
	thread := w.ExternalRef{Provider: "lark", Channel: "2",
		Container: w.ExternalRefNode{Kind: "chat", ID: "oc_gov"},
		Item:      w.ExternalRefNode{Kind: "thread", ID: "omt_gov"}}
	path, err := externalbindingadapt.Path(thread)
	if err != nil {
		t.Fatal(err)
	}
	item := newItem("inbox-gov", now)
	item.ExternalPath = path
	item.Agent = &assistant.InboxAgent{TodoID: "rejected-agent"}
	item.TodoForward = &assistant.InboxTodoForward{TodoID: "rejected-forward"}
	seedItems(t, st, item)
	create := func(id, backlink string) {
		t.Helper()
		if err := st.CreateTodo(ctx, db.TodoRow{ID: id, InboxItem: backlink, ItemType: db.ItemTypeTask, Title: id + " title", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	create("confirmed-keep", "")
	create("entity-follow", "")
	create("suggested-show", "")
	create("rejected-backlink", item.ID)
	create("rejected-agent", "")
	create("rejected-forward", "")
	binding, err := st.CreateExternalBinding(ctx, w.ExternalBindingInput{ExternalRef: thread, TargetKind: w.ExternalTargetTodo, TargetID: "entity-follow"})
	if err != nil {
		t.Fatal(err)
	}
	rejectedAt := now
	for _, row := range []db.TaskLinkRow{
		{ID: "l-confirmed", TaskID: "confirmed-keep", Kind: "inbox_item", ExternalRef: "inbox:inbox-gov",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"inbox-gov"}`)},
			State:              db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourceManual, CreatedAt: now, UpdatedAt: now},
		{ID: "l-rej-entity", TaskID: "entity-follow", Kind: "inbox_item", ExternalRef: "inbox:inbox-gov",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"inbox-gov"}`)},
			State:              db.TaskLinkStateRejected, SourceKind: db.TaskLinkSourceManual, RejectedAt: &rejectedAt, CreatedAt: now, UpdatedAt: now},
		{ID: "l-suggested", TaskID: "suggested-show", Kind: "inbox_item", ExternalRef: "inbox:inbox-gov",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"inbox-gov"}`)},
			State:              db.TaskLinkStateSuggested, SourceKind: db.TaskLinkSourceJudge, Confidence: db.TaskLinkConfidenceHigh, CreatedAt: now, UpdatedAt: now},
		{ID: "l-rej-backlink", TaskID: "rejected-backlink", Kind: "inbox_item", ExternalRef: "inbox:inbox-gov",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"inbox-gov"}`)},
			State:              db.TaskLinkStateRejected, SourceKind: db.TaskLinkSourceManual, RejectedAt: &rejectedAt, CreatedAt: now, UpdatedAt: now},
		{ID: "l-rej-agent", TaskID: "rejected-agent", Kind: "inbox_item", ExternalRef: "inbox:inbox-gov",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"inbox-gov"}`)},
			State:              db.TaskLinkStateRejected, SourceKind: db.TaskLinkSourceManual, RejectedAt: &rejectedAt, CreatedAt: now, UpdatedAt: now},
		{ID: "l-rej-forward", TaskID: "rejected-forward", Kind: "inbox_item", ExternalRef: "inbox:inbox-gov",
			TaskLinkAttributes: db.TaskLinkAttributes{Role: db.TaskLinkContext(), MetaJSON: json.RawMessage(`{"inbox_item_id":"inbox-gov"}`)},
			State:              db.TaskLinkStateRejected, SourceKind: db.TaskLinkSourceManual, RejectedAt: &rejectedAt, CreatedAt: now, UpdatedAt: now},
	} {
		if _, err := st.TaskLinks().CreateLink(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	s := newService(st)
	detail := request[assistant.InboxItem](t, s, "GET", "/api/v1/inbox/inbox-gov", "", "", 200)
	want := []w.InboxLinkedTask{
		{ID: "confirmed-keep", Title: "confirmed-keep title", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkID: "l-confirmed", LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceManual, StatusLine: "Not started"},
		{ID: "entity-follow", Title: "entity-follow title", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaEntity, Following: true, BindingID: binding.ID, LinkState: w.TaskLinkStateConfirmed, SourceKind: w.TaskLinkSourceBinding, StatusLine: "Not started"},
		{ID: "suggested-show", Title: "suggested-show title", Phase: w.CoreTaskPhaseIdle, Via: w.InboxTaskViaLink, LinkID: "l-suggested", LinkState: w.TaskLinkStateSuggested, SourceKind: w.TaskLinkSourceJudge, Confidence: w.TaskLinkConfidenceHigh, StatusLine: "Not started"},
	}
	if !reflect.DeepEqual(detail.LinkedTasks, want) {
		t.Fatalf("linked_tasks with tombstones: got %+v, want %+v", detail.LinkedTasks, want)
	}
	type page struct {
		Items []assistant.InboxItem `json:"items"`
	}
	beforeReads := st.linkReads
	listed := request[page](t, s, "GET", "/api/v1/inbox?chain=last&since=0", "", "", 200)
	if st.linkReads-beforeReads != 1 {
		t.Fatalf("list projection should issue 1 batch link query, got %d", st.linkReads-beforeReads)
	}
	if len(listed.Items) != 1 || !reflect.DeepEqual(listed.Items[0].LinkedTasks, want) {
		t.Fatalf("list projection mismatch with tombstones: %+v", listed.Items)
	}
}

type testScopeExt struct {
	scope    modapi.InboxScope
	channels []modapi.InboxScopeChannel
}

func (testScopeExt) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) { return nil, nil }
func (testScopeExt) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (testScopeExt) ConnectorTool(string) bool      { return false }
func (testScopeExt) ToolAccess(string) (bool, bool) { return false, false }
func (testScopeExt) AssistantSummary(context.Context, string, string) (string, bool) {
	return "", false
}
func (testScopeExt) AssistantLark(context.Context) (proto.AssistantLark, error) {
	return proto.AssistantLark{}, nil
}
func (testScopeExt) AnswerComputerElicit(context.Context, string, json.RawMessage) (map[string]any, error) {
	return nil, nil
}
func (testScopeExt) RecordNodeSent(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}
func (testScopeExt) MailAttachment(context.Context, proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	return proto.MailAttachment{}, nil
}
func (e testScopeExt) InboxScopes(context.Context) ([]modapi.InboxScope, []modapi.InboxScopeProvider) {
	return []modapi.InboxScope{e.scope}, nil
}
func (e testScopeExt) InboxScopeChannels(_ context.Context, id modapi.InboxScopeID) (modapi.InboxScope, []modapi.InboxScopeChannel, error) {
	if id != e.scope.ID {
		return modapi.InboxScope{}, nil, modapi.ErrInboxScopeUnknown
	}
	return e.scope, e.channels, nil
}
