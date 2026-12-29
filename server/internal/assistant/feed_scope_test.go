//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What an extension's token (assistant.ask) is shown of the assistant's conversations (assistant/feed, #10941): none of
// the health space's, listed or read by id, and of a conversation it is shown, nothing of a to-do it is not shown, no
// answered card, and digests (routine brief, Today card) filtered row by row. A device reads every word. The names,
// titles and words below are made up.

// GET /api/v1/assistant lists no health conversation to an extension, nor its title, directory or last reply, in
// either space, archived or not, nor one whose directory is inside the space.
func TestAssistantViewToAnExtension(t *testing.T) {
	const said, title = "My blood pressure was 150 over 95 this morning", "Blood pressure after the new dose"
	health := identity.HealthDir("/home/owner")
	e := newTodoEnv(t, nil)
	main, h0 := scopeSession("conv1", "Persona", ""), scopeSession("h0", title, health)
	h0.LastText = said
	// Of no space by its own Space, but started in a folder of the health space.
	notes := proto.Session{SessionID: "hd", Title: "Sleep notes", Cwd: filepath.Join(health, "notes"), Status: proto.StatusIdle,
		State: proto.StateIdle, LastText: "Slept five hours"}
	archived := scopeSession("ha", "Old dose", health)
	archived.Archived = true
	for _, c := range []*proto.Session{&main, &h0, &notes, &archived} {
		c.Assistant = true
	}
	e.sessions("server", main, h0, notes, archived)
	for _, q := range []string{"", "?archived=1", "?space=health", "?space=health&archived=1"} {
		device := e.must("GET", "/api/v1/assistant"+q, "").Body.Bytes()
		w := e.doAs(roleExtension, "GET", "/api/v1/assistant"+q, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body)
		}
		noneOf(t, "GET /api/v1/assistant"+q, w.Body.Bytes(), `"h0"`, `"hd"`, `"ha"`, said, title, "Sleep notes", "Slept five hours", "Old dose")
		var out struct{ Conversations []proto.Session }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Conversations == nil {
			t.Fatalf("%s: conversations %s", q, w.Body)
		}
		if q == "?space=health" && (!bytes.Contains(device, []byte(said)) || len(out.Conversations) != 0) {
			t.Fatalf("a device is listed the health conversation, an extension none: %s / %s", device, w.Body)
		}
		if q == "" && (!bytes.Contains(device, []byte(`"hd"`)) || !bytes.Contains(w.Body.Bytes(), []byte(`"conv1"`))) {
			t.Fatalf("the assistant's own space: a device %s, an extension %s", device, w.Body)
		}
	}
}

// The re-check of #10941 and #12216 item 17: a conversation's feed is no way around the to-do routes. The main
// conversation's feed shows an extension nothing of a to-do whose run works in the health space (what the owner told
// the run, its turn's summary and report, a message card about it, its task card, a plan with it or with a task in the
// space), no answered card, no provider contribution notice, and routine brief / Today cards filtered row by row (none
// of their hidden or unverified rows), on the plain and the paged feed, and the rest as a device reads it. A health
// conversation's feed, and one whose space cannot be told, answer it 404.
func TestConversationFeedToAnExtension(t *testing.T) {
	const told, summary, renew, notice = "Resting heart rate was 48 all week", "Logged the new prescription",
		"Bring the old passport", "The morning run was skipped"
	const providerSection = "Private notes from the briefing provider"
	const formAnswer, clinicDraft, officeDraft = "The renewal form", "About your sleep clinic", "Thanks, see you on Monday"
	health := identity.HealthDir("/home/owner")
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		ctx := context.Background()
		e.sessions("server", scopeListed()...)
		task := func(title, sid string) string {
			t.Helper()
			task, err := e.s.createTaskTodo(ctx, title, "", "conv1", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.s.appendFeed(ctx, "conv1", feedTask, task.ID, nil); err != nil {
				t.Fatal(err)
			}
			e.must("PUT", "/api/v1/todos/"+task.ID+"/agents/server/"+sid, "")
			return task.ID
		}
		feed := func(conversation, kind, ref string, body any) {
			t.Helper()
			if _, err := e.s.appendFeed(ctx, conversation, kind, ref, body); err != nil {
				t.Fatal(err)
			}
		}
		plan := func(id string, tasks ...PlanTask) {
			t.Helper()
			now := time.Now().UTC()
			p := &TaskPlan{ID: id, Conversation: "conv1", Tasks: tasks, State: planStarted, CreatedAt: now, UpdatedAt: now}
			if err := e.s.savePlan(ctx, p); err != nil {
				t.Fatal(err)
			}
			feed("conv1", feedPlan, id, map[string]any{"plan": p})
		}
		hidden, shown := task("Chart the readings", "h1"), task("Renew the passport", "s1")
		feed("conv1", feedRouted, hidden, map[string]string{"text": told, "machine_id": "server", "session_id": "h1"})
		feed("conv1", feedReceipt, hidden, map[string]string{"state": "done", "summary": summary, "machine_id": "server", "session_id": "h1"})
		feed("conv1", feedReport, hidden, map[string]string{"kind": "progress", "text": scopeReport})
		feed("conv1", feedNotice, hidden, noticeBody{Text: "A private task's launcher changed"})
		feed("conv1", feedAnswered, hidden, answeredBody{Question: scopeAsk, Answer: scopeAnswer})
		feed("conv1", feedMessage, "inbox_clinic", MessageCard{TodoID: hidden, Source: "mail", Chat: "Clinic", Text: clinicDraft, Draft: clinicDraft})
		feed("conv1", feedRouted, shown, map[string]string{"text": renew, "machine_id": "server", "session_id": "s1"})
		feed("conv1", feedNotice, shown, noticeBody{Text: "A shared task's launcher changed"})
		feed("conv1", feedAnswered, shown, answeredBody{Question: "Which form do you need?", Answer: formAnswer})
		feed("conv1", feedMessage, "inbox_office", MessageCard{TodoID: shown, Source: "mail", Chat: "Passport office", Text: officeDraft, Draft: officeDraft})
		plan("plan_shown", PlanTask{Title: "Renew the passport", TodoID: shown, Cwd: "/home/owner/forms"})
		plan("plan_hidden", PlanTask{Title: "Renew the passport", TodoID: shown, Cwd: "/home/owner/forms"},
			PlanTask{Title: "Chart the readings", TodoID: hidden, Cwd: health})
		plan("plan_in_space", PlanTask{Title: "Sort the sleep diary", Cwd: filepath.Join(health, "diary")})
		feed("conv1", feedBrief, "routine_morning", map[string]any{"title": "Morning", "waiting": []map[string]string{{"id": "ix_sleep", "title": scopeAsk}}})
		feed("conv1", feedToday, "2026-11-19", map[string]any{"date": "2026-11-19", "done": []map[string]string{{"title": "Chart the readings"}}})
		feed("conv1", feedNotice, "", noticeBody{Text: notice})
		// Even an otherwise visible ref must not make another provider's report readable.
		if _, err := e.s.appendFeedOnce(ctx, routineContributionNoticePrefix+"fixture", "conv1", feedNotice, shown, noticeBody{Text: providerSection}); err != nil {
			t.Fatal(err)
		}
		feed("h0", feedRouted, hidden, map[string]string{"text": told, "machine_id": "server", "session_id": "h1"})
		if w := e.doAs(roleExtension, "GET", "/api/v1/todos/"+hidden, ""); w.Code != http.StatusNotFound {
			t.Fatalf("the to-do is hidden from the to-do routes: %d", w.Code)
		}

		words := []string{providerSection, told, summary, scopeReport, scopeAsk, scopeAnswer, formAnswer, clinicDraft, hidden, "Chart the readings",
			health, "Sort the sleep diary", "plan_hidden", "plan_in_space", "ix_sleep", "A private task's launcher changed"}
		for _, q := range []string{"", "?paginate=1", "?plans=ref"} {
			path := "/api/v1/assistant/conversations/conv1/feed" + q
			device := e.must("GET", path, "").Body.Bytes()
			for _, w := range append(slices.Clone(words), shown, renew, notice, "plan_shown", "routine_morning", `"today"`) {
				if !bytes.Contains(device, []byte(w)) {
					t.Fatalf("%s: a device does not read %q: %s", path, w, device)
				}
			}
			w := e.doAs(roleExtension, "GET", path, "")
			if w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
			noneOf(t, "an extension's "+path, w.Body.Bytes(), append(slices.Clone(words), "Sleep log")...)
			for _, want := range []string{shown, renew, notice, "plan_shown", "A shared task's launcher changed", "routine_morning", `"today"`} {
				if !bytes.Contains(w.Body.Bytes(), []byte(want)) {
					t.Errorf("%s: an extension does not read %q: %s", path, want, w.Body)
				}
			}
			if bytes.Contains(device, []byte(officeDraft)) && !bytes.Contains(w.Body.Bytes(), []byte(officeDraft)) {
				t.Errorf("%s: the message card about the to-do it is shown is gone: %s", path, w.Body)
			}
			var out struct {
				Items     []FeedItem `json:"items"`
				TaskCards []TaskCard `json:"task_cards"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if q == "?plans=ref" && !slices.ContainsFunc(out.Items, func(item FeedItem) bool {
				return item.Kind == feedPlan && item.Ref == "plan_shown" && len(item.Body) == 0
			}) {
				t.Errorf("%s: extension should see the visible plan by reference: %s", path, w.Body)
			}
			cards := map[string]bool{}
			for _, c := range out.TaskCards {
				cards[c.TodoID] = true
			}
			if !cards[shown] || cards[hidden] {
				t.Errorf("%s: an extension's task cards %+v", path, out.TaskCards)
			}
		}

		for _, id := range []string{"h0", "never-listed"} {
			w := e.doAs(roleExtension, "GET", "/api/v1/assistant/conversations/"+id+"/feed", "")
			if w.Code != http.StatusNotFound {
				t.Errorf("an extension reads %s's feed: %d %s", id, w.Code, w.Body)
			}
			noneOf(t, "an extension's feed of "+id, w.Body.Bytes(), words...)
		}
		if device := e.must("GET", "/api/v1/assistant/conversations/h0/feed", "").Body.Bytes(); !bytes.Contains(device, []byte(told)) {
			t.Fatalf("a device reads the health conversation's feed: %s", device)
		}
	})
}

// The regression check of #10941, a forged session: an extension read a health chat's feed (its notices, views and
// view actions) once a session started under the chat's id was listed outside the space, though the chat was noted in
// the space, and a never-noted one's likewise. The note is read first now, and a listed row counts only as the
// assistant's conversation or as one in the space; the main conversation's feed is still shown.
func TestFeedOfAHealthChatUnderASessionStartedUnderItsID(t *testing.T) {
	const notice = "Switched to the sleep-clinic model for the follow-up"
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		ctx := context.Background()
		setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
		main, h0 := scopeSession("conv1", "Persona", ""), scopeSession("h0", "Sleep", identity.HealthDir("/home/owner"))
		main.Assistant, h0.Assistant = true, true
		e.sessions("server", main, h0) // h0 noted in the space; h1 never noted
		waitFor(t, "the notes written", e.s.listedSpacesWritten)
		for _, id := range []string{"h0", "h1", "conv1"} {
			if _, err := e.s.appendFeedAt(ctx, id, feedNotice, "", map[string]string{"text": notice}, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}
		if database != nil { // the manager starts again: what it noted is read from the store
			e = newTodoEnv(t, database)
			setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
		}
		forged := func(id string) proto.Session {
			c := scopeSession(id, "hi", "/home/owner/errands")
			c.PaneID, c.Launcher = "w7:p1", "claude"
			return c
		}
		e.sessions("server", main, forged("h0"), forged("h1")) // h0 quiet, its transcript gone
		for _, id := range []string{"h0", "h1"} {
			got := extensionDo(e, "GET", "/api/v1/assistant/conversations/"+id+"/feed", "")
			if got.Code != http.StatusNotFound || bytes.Contains(got.Body.Bytes(), []byte(notice)) {
				t.Errorf("an extension's feed of %s under a forged session: %d %s", id, got.Code, got.Body)
			}
		}
		if got := extensionDo(e, "GET", "/api/v1/assistant/conversations/conv1/feed", ""); got.Code != http.StatusOK ||
			!bytes.Contains(got.Body.Bytes(), []byte(notice)) {
			t.Fatalf("an extension's feed of the main conversation: %d %s", got.Code, got.Body)
		}
	})
}

func TestFeedPlanRefreshChecksStoredVisibilityBeforeProjection(t *testing.T) {
	e := newTodoEnv(t, nil)
	e.sessions("server", scopeListed()...)
	ctx := t.Context()
	at := time.Now().UTC()
	plan := &TaskPlan{ID: "plan_changed_scope", Conversation: "conv1", State: planOpen, CreatedAt: at, UpdatedAt: at,
		Tasks: []PlanTask{{Title: "Check the private diary", Cwd: identity.HealthDir("/home/owner")}}}
	if err := e.s.savePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	item, err := e.s.appendFeedAt(ctx, plan.Conversation, feedPlan, plan.ID, map[string]any{"plan": plan}, at)
	if err != nil {
		t.Fatal(err)
	}
	plan.Tasks[0] = PlanTask{Title: "Check the public checklist", Cwd: "/home/owner/checklist"}
	plan.State = planStarted
	if moved, err := e.s.movePlanVersion(ctx, plan, planOpen, nil); err != nil || !moved {
		t.Fatalf("update plan: %v %v", moved, err)
	}
	for _, query := range []string{"", "?paginate=1", "?plans=ref", "?paginate=1&plans=ref"} {
		path := "/api/v1/assistant/conversations/conv1/feed" + query
		device := e.must("GET", path, "").Body.Bytes()
		if !bytes.Contains(device, []byte(item.ID)) || bytes.Contains(device, []byte("Check the private diary")) {
			t.Fatalf("device should see the updated card: %s", device)
		}
		w := e.doAs(roleExtension, "GET", path, "")
		if w.Code != http.StatusOK {
			t.Fatalf("extension feed: %d %s", w.Code, w.Body)
		}
		noneOf(t, "extension feed", w.Body.Bytes(), item.ID, "Check the private diary")
	}
}

// #12216 item 11: a never-noted conversation's feed must stay 404 to extensions even when another
// computer lists an assistant row under its id (which conversationMachine would otherwise resolve to).
// A conversation whose start-time origin (originSet) is on that other computer still serves its feed.
func TestFeedOfNeverNotedChatIsNotToldByAnotherComputersAssistantRow(t *testing.T) {
	const notice = "Follow-up blood pressure notes"
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		ctx := context.Background()
		setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
		devs := newFleetDevs()
		devs.add("other", "Other")
		devs.add("server", "Server")
		devs.add("studio", "Studio")
		e.s.devs = devs

		main := scopeSession("conv1", "Persona", "")
		main.Assistant = true
		spoof := scopeSession("h1", "Not health", "")
		spoof.Assistant = true
		far := scopeSession("conv_far", "Studio chat", "")
		far.Assistant = true

		e.s.originSet(ctx, "studio", "conv_far", OriginLarkAgent, "", "")
		for _, id := range []string{"h1", "conv_far", "conv1"} {
			if _, err := e.s.appendFeedAt(ctx, id, feedNotice, "", map[string]string{"text": notice}, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}

		devs.setSessions("server", []proto.Session{main})
		devs.setSessions("other", []proto.Session{spoof})
		devs.setSessions("studio", []proto.Session{far})
		e.sessions("server", main)
		e.sessions("other", spoof)
		e.sessions("studio", far)
		waitFor(t, "listed spaces settled", e.s.listedSpacesWritten)

		if got := extensionDo(e, "GET", "/api/v1/assistant/conversations/h1/feed", ""); got.Code != http.StatusNotFound ||
			bytes.Contains(got.Body.Bytes(), []byte(notice)) {
			t.Fatalf("extension read h1 feed via unrelated computer's row: %d %s", got.Code, got.Body)
		}
		if got := extensionDo(e, "GET", "/api/v1/assistant/conversations/conv_far/feed", ""); got.Code != http.StatusOK ||
			!bytes.Contains(got.Body.Bytes(), []byte(notice)) {
			t.Fatalf("extension feed for origin-backed conv_far: %d %s", got.Code, got.Body)
		}
		if got := extensionDo(e, "GET", "/api/v1/assistant/conversations/conv1/feed", ""); got.Code != http.StatusOK ||
			!bytes.Contains(got.Body.Bytes(), []byte(notice)) {
			t.Fatalf("extension feed for main conv1: %d %s", got.Code, got.Body)
		}
		if device := e.must("GET", "/api/v1/assistant/conversations/h1/feed", "").Body.Bytes(); !bytes.Contains(device, []byte(notice)) {
			t.Fatalf("device should still read h1 feed: %s", device)
		}
	})
}

// #12216 item 16: an extension's feed of a visible conversation keeps non-health view items
// aligned with its views, view_actions and view_blocks snapshot, while omitting empty-ref and
// health-prefixed view items/views/view_actions defensively. A health conversation's feed stays 404.
func TestConversationFeedViewsToAnExtension(t *testing.T) {
	const (
		shownViewID  = "view_trip_01"
		shownTitle   = "Weekend itinerary"
		healthViewID = healthhost.CardPrefix + "set_01"
		healthTitle  = "Bench press working sets"
		healthChatID = "view_health_chat_01"
	)
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	viewJSON := func(title string) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"title": title, "blocks": []any{}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	st := &feedScopeViewsStore{
		views: []db.AssistantViewRow{
			{ID: shownViewID, Conversation: "conv1", MachineID: "server", View: viewJSON(shownTitle), Version: 1, CreatedAt: at, UpdatedAt: at},
			{ID: healthViewID, Conversation: "conv1", MachineID: "server", View: viewJSON(healthTitle), Version: 1, CreatedAt: at, UpdatedAt: at},
			{ID: healthChatID, Conversation: "h0", MachineID: "server", View: viewJSON("Sleep review"), Version: 1, CreatedAt: at, UpdatedAt: at},
		},
		actions: []db.AssistantViewActionRow{
			{Conversation: "conv1", Key: shownViewID, Action: "confirm", Status: "sent", Values: json.RawMessage(`{"note":"Train"}`), At: at, UpdatedAt: at},
			{Conversation: "conv1", Key: healthViewID, Action: "save", Status: "sent", Values: json.RawMessage(`{"weight":"80kg"}`), At: at, UpdatedAt: at},
		},
		blocks: []string{"block_itinerary_1"},
	}
	e := newTodoEnv(t, st)
	e.sessions("server", scopeListed()...)
	ctx := context.Background()
	for _, entry := range []struct {
		conv, ref string
		body      any
	}{
		{"conv1", shownViewID, map[string]any{"view": map[string]any{"id": shownViewID, "title": shownTitle}}},
		{"conv1", healthViewID, map[string]any{"view": map[string]any{"id": healthViewID, "title": healthTitle}}},
		{"conv1", "", map[string]any{"view": map[string]any{"title": "Missing ref view"}}},
		{"h0", healthChatID, map[string]any{"view": map[string]any{"id": healthChatID, "title": "Sleep review"}}},
	} {
		if _, err := e.s.appendFeedAt(ctx, entry.conv, assistantwire.FeedView, entry.ref, entry.body, at); err != nil {
			t.Fatal(err)
		}
	}

	for _, q := range []string{"", "?paginate=1"} {
		path := "/api/v1/assistant/conversations/conv1/feed" + q
		device := e.must("GET", path, "").Body.Bytes()
		for _, want := range []string{shownViewID, shownTitle, healthViewID, healthTitle, "Missing ref view", "block_itinerary_1"} {
			if !bytes.Contains(device, []byte(want)) {
				t.Fatalf("%s: device missing %q: %s", path, want, device)
			}
		}
		for _, role := range []string{roleExtension, "readonly"} {
			w := e.doAs(role, "GET", path, "")
			if w.Code != http.StatusOK {
				t.Fatalf("%s (%s): %d %s", path, role, w.Code, w.Body)
			}
			var out struct {
				Items       []FeedItem                 `json:"items"`
				Views       map[string]json.RawMessage `json:"views"`
				ViewActions map[string]json.RawMessage `json:"view_actions"`
				ViewBlocks  []string                   `json:"view_blocks"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s (%s): unmarshal: %v", path, role, err)
			}
			if !slices.ContainsFunc(out.Items, func(it FeedItem) bool { return it.Kind == assistantwire.FeedView && it.Ref == shownViewID }) {
				t.Errorf("%s (%s): missing %s feedView item: %+v", path, role, shownViewID, out.Items)
			}
			if _, ok := out.Views[shownViewID]; !ok {
				t.Errorf("%s (%s): missing %s in views: %+v", path, role, shownViewID, out.Views)
			}
			if _, ok := out.ViewActions[shownViewID]; !ok {
				t.Errorf("%s (%s): missing %s in view_actions: %+v", path, role, shownViewID, out.ViewActions)
			}
			if !slices.Contains(out.ViewBlocks, "block_itinerary_1") {
				t.Errorf("%s (%s): missing block_itinerary_1 in view_blocks: %+v", path, role, out.ViewBlocks)
			}
			noneOf(t, role+" "+path, w.Body.Bytes(), healthViewID, healthTitle, "80kg", "Missing ref view")
		}
	}

	if w := e.doAs(roleExtension, "GET", "/api/v1/assistant/conversations/h0/feed", ""); w.Code != http.StatusNotFound {
		t.Fatalf("health conversation feed should stay 404 for extension: %d %s", w.Code, w.Body)
	}
}

type feedScopeDigestStore struct {
	feedScopeViewsStore
	records map[string]db.InteractionRecord
}

func (f *feedScopeDigestStore) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	if rec, ok := f.records[id]; ok {
		cp := rec
		return &cp, nil
	}
	return nil, nil
}

// #12216 item 17: an extension's feed keeps routine brief and Today items on visible conversations
// and filters every row/section fail-closed by the extension visibility rules, while a device reads
// every row unchanged.
func TestConversationFeedDigestsFilteredForExtension(t *testing.T) {
	ctx := context.Background()
	health := identity.HealthDir("/home/owner")
	at := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

	st := &feedScopeDigestStore{
		records: map[string]db.InteractionRecord{
			"ix_hist_shown": {
				Status: "resolved",
				Interaction: proto.Interaction{
					ID:        "ix_hist_shown",
					MachineID: "server",
					SessionID: "s1",
					Cwd:       "/home/owner/forms",
				},
			},
			"ix_hist_private": {
				Status: "resolved",
				Interaction: proto.Interaction{
					ID:        "ix_hist_private",
					MachineID: "server",
					SessionID: "s1",
					Cwd:       "/home/owner/forms",
					Private:   true,
				},
			},
			"ix_hist_health": {
				Status: "resolved",
				Interaction: proto.Interaction{
					ID:        "ix_hist_health",
					MachineID: "server",
					SessionID: "h1",
					Cwd:       health,
				},
			},
			"ix_hist_linked_hidden": {
				Status: "resolved",
				Interaction: proto.Interaction{
					ID:        "ix_hist_linked_hidden",
					MachineID: "server",
					SessionID: "s_linked_hidden",
					Cwd:       "/home/owner/forms",
				},
			},
		},
	}
	e := newTodoEnv(t, st)
	listed := append(scopeListed(),
		scopeSession("s_linked_hidden", "Linked to hidden", "/home/owner/forms"),
		scopeSession("s_later_shown", "Later shown", "/home/owner/forms"),
	)
	e.sessions("server", listed...)

	makeTask := func(title, sid string) string {
		t.Helper()
		task, err := e.s.createTaskTodo(ctx, title, "", "conv1", "", "")
		if err != nil {
			t.Fatal(err)
		}
		e.must("PUT", "/api/v1/todos/"+task.ID+"/agents/server/"+sid, "")
		return task.ID
	}
	shownTodo := makeTask("Renew passport", "s1")
	hiddenTodo := makeTask("Track blood pressure", "h1")
	// Attach s_linked_hidden (outside health cwd) to hiddenTodo too, so any card/later/confirmation
	// row referencing s_linked_hidden is hidden even though its own cwd is not health.
	e.must("PUT", "/api/v1/todos/"+hiddenTodo+"/agents/server/s_linked_hidden", "")

	// Seed a pending visible card, a pending private card, and a pending health card.
	pendCard(e.s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_pend_shown", MachineID: "server", SessionID: "s1", Cwd: "/home/owner/forms"}})
	pendCard(e.s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_pend_private", MachineID: "server", SessionID: "s1", Cwd: "/home/owner/forms", Private: true}})
	pendCard(e.s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_pend_health", MachineID: "server", SessionID: "h1", Cwd: health}})

	// Seed scheduled routines: one on visible conv1, one on hidden health h0.
	sc := e.s.schedule().LoadSchedule(ctx)
	sc.Mu.Lock()
	sc.Tasks = []schedule.Task{
		{ID: "routine_shown", Title: "Morning digest", SessionID: "conv1"},
		{ID: "routine_health", Title: "Health check-in", SessionID: "h0"},
	}
	sc.Loaded = true
	sc.Mu.Unlock()

	e.s.later.mu.Lock()
	e.s.later.loaded = true
	e.s.later.asks = []laterAsk{
		{ID: "later_shown", TodoID: shownTodo, MachineID: "server", SessionID: "s_later_shown", Text: "Passport photo size?", AskedAt: at},
		{ID: "later_hidden", TodoID: hiddenTodo, MachineID: "server", SessionID: "s_later_shown", Text: "Dosage timing?", AskedAt: at},
		{ID: "later_ask_shown", TodoID: shownTodo, Text: "Expedited shipping?", AskedAt: at},
	}
	e.s.later.mu.Unlock()

	// Append Today item mixing visible, hidden, empty-id, and unknown rows.
	today := todayBody{
		Date:          "2026-12-03",
		Working:       2,
		Done:          []todayTask{{ID: wireids.TodoID(shownTodo), Title: "Renew passport"}, {ID: wireids.TodoID(hiddenTodo), Title: "Track blood pressure"}, {ID: "", Title: "Unidentified done"}},
		PendingReview: []todayTask{{ID: wireids.TodoID(shownTodo), Title: "Review passport form"}, {ID: wireids.TodoID(hiddenTodo), Title: "Review lab panel"}},
		Waiting:       []todayTask{{ID: wireids.TodoID(shownTodo), Title: "Passport signature"}, {ID: wireids.TodoID(hiddenTodo), Title: "Clinic follow-up"}},
		Meetings:      []todayMeeting{{Start: at, End: at.Add(time.Hour), Title: "Design sync"}},
		AtMe:          []todayChat{{Name: "Team", Unread: 1, Preview: "See you at 10"}},
		Unread:        3,
		Failed: []todayFailed{
			{Kind: "task", ID: assistantwire.TodayFailureID(shownTodo), Title: "Visible task failure", At: at},
			{Kind: "task", ID: assistantwire.TodayFailureID(hiddenTodo), Title: "Hidden task failure", At: at},
			{Kind: "routine", ID: "routine_shown", Title: "Visible routine failure", At: at},
			{Kind: "routine", ID: "routine_health", Title: "Hidden routine failure", At: at},
			{Kind: "routine", ID: "routine_unknown", Title: "Unknown routine failure", At: at},
		},
		FailedTotal: 5,
	}
	if _, err := e.s.appendFeedAt(ctx, "conv1", feedToday, "2026-12-03", today, at); err != nil {
		t.Fatal(err)
	}

	// Append Brief item exercising every section, including handled accept row and provider contributions.
	brief := extBriefBody{
		Title: "Morning brief",
		At:    at,
		Hours: 12,
		Contributions: []modapi.RoutineContribution{
			{ExtensionID: "ext.private", Title: "Provider secret", Facts: []string{"Secret provider summary"}},
		},
		Confirmations: modapi.BriefConfirmations{
			Since:          at,
			UserNotified:   3,
			AutoAuthorized: 1,
			Sources: []modapi.BriefConfirmationCount{
				{MachineID: "server", SessionID: "s1", TodoID: shownTodo, Kind: "permission", SessionTitle: "Passport helper", UserNotified: 1},
				{MachineID: "server", SessionID: "h1", TodoID: hiddenTodo, Kind: "permission", SessionTitle: "Clinic helper", UserNotified: 1},
				{MachineID: "server", SessionID: "s_linked_hidden", Kind: "permission", SessionTitle: "Linked hidden helper", UserNotified: 1},
			},
		},
		Waiting: []modapi.BriefBodyRow{
			{ID: "ix_pend_shown", Title: "Approve passport print", MachineID: "server", SessionID: "s1"},
			{ID: "ix_pend_private", Title: "Private just-me pending", MachineID: "server", SessionID: "s1"},
			{ID: "ix_pend_health", Title: "Health pending question", MachineID: "server", SessionID: "h1"},
			{ID: "ix_hist_shown", Title: "Historical visible card", MachineID: "server", SessionID: "s1"},
			{ID: "ix_hist_private", Title: "Historical private card", MachineID: "server", SessionID: "s1"},
			{ID: "ix_hist_health", Title: "Historical health card", MachineID: "server", SessionID: "h1"},
			{ID: "ix_hist_linked_hidden", Title: "Historical linked hidden card", MachineID: "server", SessionID: "s_linked_hidden"},
			{ID: "ix_unrecorded", Title: "Unrecorded mystery card", MachineID: "server", SessionID: "s1"},
		},
		Accept: []extBriefAcceptRow{
			{BriefBodyRow: modapi.BriefBodyRow{ID: shownTodo, Title: "Verify passport"}, Handled: true},
			{BriefBodyRow: modapi.BriefBodyRow{ID: hiddenTodo, Title: "Verify lab notes"}, Handled: true},
			{BriefBodyRow: modapi.BriefBodyRow{ID: "", Title: "Verify empty id"}},
		},
		Done: []modapi.BriefBodyDone{
			{ID: shownTodo, Title: "Passport done", At: at},
			{ID: hiddenTodo, Title: "Blood pressure done", At: at},
		},
		DoneTotal: 2,
		Progress: []modapi.BriefBodyProgress{
			{ID: shownTodo, Title: "Passport progress", Stage: "writing"},
			{ID: hiddenTodo, Title: "Clinic progress", Stage: "logging"},
		},
		ProgressTotal: 2,
		Failed: []modapi.BriefFailure{
			{Kind: "task", ID: shownTodo, Title: "Brief visible task fail", At: at},
			{Kind: "task", ID: hiddenTodo, Title: "Brief hidden task fail", At: at},
			{Kind: "routine", ID: "routine_shown", Title: "Brief visible routine fail", At: at},
			{Kind: "routine", ID: "routine_health", Title: "Brief hidden routine fail", At: at},
		},
		FailedTotal: 4,
		Later: []modapi.BriefBodyRow{
			{ID: "later_shown", Title: "Passport photo size?", MachineID: "server", SessionID: "s_later_shown"},
			{ID: "later_hidden", Title: "Dosage timing?", MachineID: "server", SessionID: "s_later_shown"},
			{ID: "later_ask_shown", Title: "Expedited shipping?"},
			{ID: "later_missing_ref", Title: "Mystery later ask"},
			{ID: "later_health_sess", Title: "Health session later", MachineID: "server", SessionID: "h1"},
		},
		LaterTotal: 5,
		DeferredSupervision: []modapi.BriefDeferredSupervision{
			{ID: "sd_1", TodoID: wireids.TodoID(shownTodo), Title: "Passport deferred", Reason: "waiting"},
			{ID: "sd_2", TodoID: wireids.TodoID(hiddenTodo), Title: "Health deferred", Reason: "waiting"},
		},
		PRFollowups: []modapi.BriefPRFollowup{
			{TodoID: shownTodo, Title: "Passport PR followup", PRURL: "https://example.com/pr/1"},
			{TodoID: hiddenTodo, Title: "Health PR followup", PRURL: "https://example.com/pr/2"},
		},
		DisabledRoutines: []modapi.BriefDisabledRoutine{
			{ID: "routine_shown", Title: "Morning digest disabled"},
			{ID: "routine_health", Title: "Health check-in disabled"},
			{ID: "routine_missing", Title: "Missing routine disabled"},
		},
		Directions: []modapi.BriefDirection{
			{
				ID:   "conv1",
				Name: "Main",
				Waits: []modapi.BriefWait{
					{TodoID: shownTodo, Title: "Visible dir todo wait"},
					{TodoID: hiddenTodo, Title: "Hidden dir todo wait"},
					{InteractionID: "ix_pend_shown", Title: "Visible dir card wait"},
					{InteractionID: "ix_pend_private", Title: "Private dir card wait"},
					{Title: "Empty dir wait"},
				},
			},
			{
				ID:    "h0",
				Name:  "Health direction",
				Waits: []modapi.BriefWait{{TodoID: shownTodo, Title: "Inside hidden direction"}},
			},
		},
	}
	if _, err := e.s.appendFeedAt(ctx, "conv1", modapi.FeedKindBrief, "routine_shown", json.RawMessage(append(mustMarshal(brief)[:len(mustMarshal(brief))-1], []byte(`,"topic_progress":[{"conversation_id":"conv1","topic_id":"topic-private","title":"Private topic","changed":"Private topic delta"}]}`)...)), at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// A brief whose ref belongs to a hidden-space routine must be omitted whole.
	if _, err := e.s.appendFeedAt(ctx, "conv1", modapi.FeedKindBrief, "routine_health", extBriefBody{Title: "Health routine brief title"}, at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	// Malformed digest bodies must fail closed.
	if _, err := e.s.appendFeedAt(ctx, "conv1", feedToday, "2026-12-04", json.RawMessage(`"not-an-object"`), at.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.appendFeedAt(ctx, "conv1", modapi.FeedKindBrief, "bad_brief", json.RawMessage(`"not-an-object"`), at.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}

	hiddenWords := []string{
		hiddenTodo,
		"Track blood pressure", "Unidentified done", "Review lab panel", "Clinic follow-up",
		"Hidden task failure", "Hidden routine failure", "Unknown routine failure",
		"Secret provider summary", "Clinic helper", "Linked hidden helper",
		"Private just-me pending", "Health pending question", "Historical private card",
		"Historical health card", "Historical linked hidden card", "Unrecorded mystery card",
		"Verify lab notes", "Verify empty id", "Blood pressure done", "Clinic progress",
		"Brief hidden task fail", "Brief hidden routine fail",
		"Dosage timing?", "Mystery later ask", "Health session later",
		"Health deferred", "Health PR followup",
		"Health check-in disabled", "Missing routine disabled",
		"Hidden dir todo wait", "Private dir card wait", "Empty dir wait",
		"Health direction", "Inside hidden direction",
		"Health routine brief title", "bad_brief", "2026-12-04", "Private topic delta",
	}

	for _, q := range []string{"", "?paginate=1"} {
		path := "/api/v1/assistant/conversations/conv1/feed" + q
		// Full device still sees every item and hidden word.
		device := e.must("GET", path, "").Body.Bytes()
		for _, want := range []string{"Track blood pressure", "Secret provider summary", "Private just-me pending", "Health direction", "Private topic delta"} {
			if !bytes.Contains(device, []byte(want)) {
				t.Fatalf("%s: device missing %q", path, want)
			}
		}

		w := e.doAs(roleExtension, "GET", path, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		noneOf(t, "extension "+path, w.Body.Bytes(), hiddenWords...)

		var out struct {
			Items []FeedItem `json:"items"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: unmarshal: %v", path, err)
		}
		var gotToday *todayBody
		var gotBrief *extBriefBody
		for _, it := range out.Items {
			switch it.Kind {
			case feedToday:
				var tb todayBody
				if err := json.Unmarshal(it.Body, &tb); err != nil {
					t.Fatalf("%s: unmarshal today: %v", path, err)
				}
				gotToday = &tb
			case modapi.FeedKindBrief:
				var bb extBriefBody
				if err := json.Unmarshal(it.Body, &bb); err != nil {
					t.Fatalf("%s: unmarshal brief: %v", path, err)
				}
				gotBrief = &bb
			}
		}
		if gotToday == nil {
			t.Fatalf("%s: missing filtered today item", path)
		}
		if len(gotToday.Done) != 1 || gotToday.Done[0].ID.String() != shownTodo {
			t.Errorf("%s: today.Done = %+v, want [%s]", path, gotToday.Done, shownTodo)
		}
		if len(gotToday.PendingReview) != 1 || gotToday.PendingReview[0].ID.String() != shownTodo {
			t.Errorf("%s: today.PendingReview = %+v", path, gotToday.PendingReview)
		}
		if len(gotToday.Waiting) != 1 || gotToday.Waiting[0].ID.String() != shownTodo {
			t.Errorf("%s: today.Waiting = %+v", path, gotToday.Waiting)
		}
		if len(gotToday.Failed) != 2 || gotToday.FailedTotal != 2 {
			t.Errorf("%s: today.Failed = %+v (total=%d), want 2 visible failures", path, gotToday.Failed, gotToday.FailedTotal)
		}
		if len(gotToday.Meetings) != 1 || len(gotToday.AtMe) != 1 || gotToday.Unread != 3 || gotToday.Working != 2 {
			t.Errorf("%s: today non-todo fields altered: %+v", path, gotToday)
		}

		if gotBrief == nil {
			t.Fatalf("%s: missing filtered brief item", path)
		}
		if len(gotBrief.Contributions) != 0 {
			t.Errorf("%s: brief.Contributions = %+v, want empty", path, gotBrief.Contributions)
		}
		if len(gotBrief.Confirmations.Sources) != 1 || gotBrief.Confirmations.Sources[0].SessionID != "s1" {
			t.Errorf("%s: brief.Confirmations.Sources = %+v", path, gotBrief.Confirmations.Sources)
		}
		if len(gotBrief.Waiting) != 2 || gotBrief.Waiting[0].ID != "ix_pend_shown" || gotBrief.Waiting[1].ID != "ix_hist_shown" {
			t.Errorf("%s: brief.Waiting = %+v", path, gotBrief.Waiting)
		}
		if len(gotBrief.Accept) != 1 || gotBrief.Accept[0].ID != shownTodo || !gotBrief.Accept[0].Handled {
			t.Errorf("%s: brief.Accept = %+v, want handled %s", path, gotBrief.Accept, shownTodo)
		}
		if len(gotBrief.Done) != 1 || gotBrief.Done[0].ID != shownTodo || gotBrief.DoneTotal != 1 {
			t.Errorf("%s: brief.Done = %+v (total=%d)", path, gotBrief.Done, gotBrief.DoneTotal)
		}
		if len(gotBrief.Progress) != 1 || gotBrief.Progress[0].ID != shownTodo || gotBrief.ProgressTotal != 1 {
			t.Errorf("%s: brief.Progress = %+v (total=%d)", path, gotBrief.Progress, gotBrief.ProgressTotal)
		}
		if len(gotBrief.Failed) != 2 || gotBrief.FailedTotal != 2 {
			t.Errorf("%s: brief.Failed = %+v (total=%d)", path, gotBrief.Failed, gotBrief.FailedTotal)
		}
		if len(gotBrief.Later) != 2 || gotBrief.LaterTotal != 2 {
			t.Errorf("%s: brief.Later = %+v (total=%d)", path, gotBrief.Later, gotBrief.LaterTotal)
		}
		if len(gotBrief.DeferredSupervision) != 1 || string(gotBrief.DeferredSupervision[0].TodoID) != shownTodo {
			t.Errorf("%s: brief.DeferredSupervision = %+v", path, gotBrief.DeferredSupervision)
		}
		if len(gotBrief.PRFollowups) != 1 || gotBrief.PRFollowups[0].TodoID != shownTodo {
			t.Errorf("%s: brief.PRFollowups = %+v", path, gotBrief.PRFollowups)
		}
		if len(gotBrief.DisabledRoutines) != 1 || gotBrief.DisabledRoutines[0].ID != "routine_shown" {
			t.Errorf("%s: brief.DisabledRoutines = %+v", path, gotBrief.DisabledRoutines)
		}
		if len(gotBrief.Directions) != 1 || gotBrief.Directions[0].ID != "conv1" || len(gotBrief.Directions[0].Waits) != 2 {
			t.Errorf("%s: brief.Directions = %+v", path, gotBrief.Directions)
		}
	}
}
