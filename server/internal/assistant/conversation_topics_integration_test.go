//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type conversationTopicIntegrationModel struct {
	mu       sync.Mutex
	results  []conversationTopicModelResult
	errs     []error
	requests []ai.Request
	fn       func(ai.Request) (conversationTopicModelResult, error)
	calls    int
}

func (m *conversationTopicIntegrationModel) JSONRequest(_ context.Context, req ai.Request, out any) error {
	m.mu.Lock()
	idx := m.calls
	m.calls++
	m.requests = append(m.requests, req)
	fn := m.fn
	var injectedErr error
	if idx < len(m.errs) {
		injectedErr = m.errs[idx]
	}
	var result conversationTopicModelResult
	if idx < len(m.results) {
		result = m.results[idx]
	}
	m.mu.Unlock()
	if fn != nil {
		var err error
		result, err = fn(req)
		if err != nil {
			return err
		}
	} else if injectedErr != nil {
		return injectedErr
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (m *conversationTopicIntegrationModel) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *conversationTopicIntegrationModel) LastRequest() ai.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.requests) == 0 {
		return ai.Request{}
	}
	return m.requests[len(m.requests)-1]
}

type conversationTopicReadFailureStore struct{ DB *db.DB }

func (s *conversationTopicReadFailureStore) AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, errors.New("synthetic conversation topic read failure")
}

func conversationTopicIntegrationFixture(t *testing.T) (*Service, *fakeHub, *db.DB, *historyRuntime, *conversationTopicIntegrationModel) {
	t.Helper()
	s, f, d, runtime := historyFixture(t)
	if err := d.AdoptConversation(t.Context(), "server", "side-chat", "one", "claude", "h1"); err != nil {
		t.Fatal(err)
	}
	if err := d.NoteConversationSpaces(t.Context(), []db.ConversationSpace{{MachineID: "server", SessionID: "side-chat", Space: ""}}); err != nil {
		t.Fatal(err)
	}
	model := &conversationTopicIntegrationModel{}
	s.conversationTopicJSON = model
	runtime.items = []proto.Item{{ID: "item-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Choose the release date"}}
	return s, f, d, runtime, model
}

func conversationTopicHTTP(t *testing.T, s *Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestConversationTopicsRealPostgresManagerEndToEnd(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	model.results = []conversationTopicModelResult{
		{Goal: "Plan the release", Topics: []conversationTopicModelTopic{{ID: "topic-a", Title: "Choose the release date", Status: "needs_action", SourceItemID: "item-1", Changed: "The release window changed.", EvidenceItemIDs: []assistantwire.ConversationItemID{"item-1"}}}},
		{Goal: "Plan the release", Topics: []conversationTopicModelTopic{{ID: "topic-b", Title: "Confirm the release owner", Status: "needs_action", SourceItemID: "item-2"}}},
		{Goal: "Late replacement", Topics: []conversationTopicModelTopic{{Title: "Late model wording", Status: "needs_action", SourceItemID: "item-1"}}},
		{Goal: "Late replacement", Topics: []conversationTopicModelTopic{{Title: "Resurrected", Status: "needs_action", SourceItemID: "item-1"}}},
		{Goal: "Plan the release", Topics: []conversationTopicModelTopic{{ID: "topic-c", Title: "Ask the release conversation", Status: "handed_off", TargetConversationID: "target-chat", SourceItemID: "call-1"}}},
	}
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	organize := func() {
		t.Helper()
		latest, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(ctx, latest); err != nil {
			t.Fatal(err)
		}
	}
	revision := int64(100)
	appendHistory := func(item proto.Item) {
		revision++
		runtime.mu.Lock()
		runtime.items = append(runtime.items, item)
		runtime.mu.Unlock()
		// A new source revision makes the durable page cache ask the runtime for the appended item.
		f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: revision})
	}
	organize()
	read := func() assistantwire.ConversationTopicsRead {
		rows, err := d.AssistantConversationTopicProgressForBriefing(ctx, "", db.AssistantConversationTopicProgressMost)
		if err != nil || len(rows) != 1 || rows[0].Payload.Changed != "The release window changed." {
			t.Fatalf("root organizer progress = %+v, %v", rows, err)
		}
		return platformtest.ReadConversationTopics(t, s)
	}()
	if read.Capability != assistantwire.ConversationTopicsAvailable || read.Board == nil || read.Board.Version != 1 || read.Board.Freshness != "fresh" ||
		read.Board.Counts.NeedsAction != 1 || len(read.Board.Topics) != 1 || read.Board.Topics[0].SourceState != "available" || read.Board.Topics[0].SourcePath == "" {
		t.Fatalf("first organization read = %+v", read)
	}
	organize() // an unchanged fresh board is idempotent: no model call, version bump or notification
	if read = platformtest.ReadConversationTopics(t, s); read.Board.Version != 1 || model.Calls() != 1 {
		t.Fatalf("unchanged refresh changed the board: %+v, calls=%d", read.Board, model.Calls())
	}

	appendHistory(proto.Item{ID: "item-2", Seq: 2, TS: time.Now().UTC(), Role: "assistant", Kind: proto.KindText, Text: "We still need a release owner"})
	organize()
	if read = platformtest.ReadConversationTopics(t, s); read.Board.Version != 2 || len(read.Board.Topics) != 2 || read.Board.Topics[0].Status != "needs_action" {
		raw, _ := json.Marshal(read.Board)
		runtime.mu.Lock()
		reads, after := runtime.reads, append([]int(nil), runtime.after...)
		runtime.mu.Unlock()
		t.Fatalf("incremental organization: version=%d topics=%d calls=%d reads=%d after=%v board=%s", read.Board.Version, len(read.Board.Topics), model.Calls(), reads, after, raw)
	}

	appendHistory(proto.Item{ID: "item-3", Seq: 3, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "The owner corrected the decision"})
	w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/topic-a",
		`{"expected_version":2,"status":"resolved","title":"Owner wording","resolution":"The owner decided not to proceed."}`)
	if w.Code != http.StatusOK {
		t.Fatalf("owner correction: %d %s", w.Code, w.Body)
	}
	organize()
	snapshot, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snapshot.Board.Version != 4 {
		t.Fatalf("late correction snapshot = %+v, %v", snapshot, err)
	}
	if snapshot.Topics[0].Title != "Owner wording" || snapshot.Topics[0].Status != "resolved" || !snapshot.Topics[0].UserOverride {
		t.Fatalf("late model write replaced the owner correction: %+v", snapshot.Topics[0])
	}

	appendHistory(proto.Item{ID: "item-4", Seq: 4, TS: time.Now().UTC(), Role: "assistant", Kind: proto.KindText, Text: "The deleted topic must stay deleted"})
	w = conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/topic-a", `{"expected_version":4,"deleted":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("owner deletion: %d %s", w.Code, w.Body)
	}
	organize()
	snapshot, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snapshot.Topics[0].DeletedAt == nil || snapshot.Topics[0].Title != "Owner wording" {
		t.Fatalf("late model write revived the tombstone: %+v, %v", snapshot, err)
	}

	appendHistory(proto.Item{ID: "call-1", Seq: 5, TS: time.Now().UTC(), Role: "assistant", Kind: proto.KindToolUse,
		ToolName: "mcp__persona__conversation_send", ToolInput: json.RawMessage(`{"id":"target-chat","text":"Please own the release","wake":false}`)})
	organize()
	snapshot, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	var queued db.AssistantConversationTopicRow
	for _, row := range snapshot.Topics {
		if row.ID == "topic-c" {
			queued = row
		}
	}
	if queued.Status != "needs_action" {
		t.Fatalf("wake:false handoff became %q", queued.Status)
	}
	before := snapshot.Board.Version
	s.conversationTopicsItems("server", json.RawMessage(`{"session_id":"side-chat"}`))
	snapshot, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snapshot.Board.Freshness != "stale" || snapshot.Board.Version != before+1 {
		t.Fatalf("raw new-message invalidation = %+v, %v", snapshot, err)
	}
	if model.Calls() != 5 {
		t.Fatalf("model calls = %d, want one for each of the five organization passes", model.Calls())
	}
}

func TestConversationTopicsUserHandoffRequiresVerifiedEvidence(t *testing.T) {
	s, _, _, _, model := conversationTopicIntegrationFixture(t)
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items",
		`{"expected_version":0,"title":"Unverified handoff","status":"handed_off","target_conversation_id":"target-chat"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "conversation_topics_unverified_handoff") {
		t.Fatalf("unverified user handoff = %d %s", w.Code, w.Body)
	}
	if read := platformtest.ReadConversationTopics(t, s); read.Board.Version != 0 || len(read.Board.Topics) != 0 || model.Calls() != 0 {
		t.Fatalf("refused handoff wrote state or called the model: %+v calls=%d", read.Board, model.Calls())
	}
}

func TestConversationTopicsMainConversationUsesBoundMachine(t *testing.T) {
	s, f, d, _, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "other", "remote-main", "remote-segment", "claude", "remote-history"); err != nil {
		t.Fatal(err)
	}
	if err := d.NoteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "other", SessionID: "remote-main", Space: ""}}); err != nil {
		t.Fatal(err)
	}
	f.setSessions("other", proto.Session{SessionID: "remote-main", MachineID: "other", Assistant: true, Archived: true, Rev: 100})
	setSettings(t, s, func(cfg *Settings) { cfg.MachineID, cfg.Main, cfg.MainMachineID = "server", "remote-main", "other" })
	resolved, err := s.conversationTopicsFromRequest(ctx, "remote-main")
	if err != nil || resolved.key.MachineID != "other" {
		t.Fatalf("main conversation resolved to %+v, %v", resolved.key, err)
	}
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/remote-main/topics/items",
		`{"expected_version":0,"title":"Owner-added topic","status":"needs_action"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("main conversation add: %d %s", w.Code, w.Body)
	}
	var read assistantwire.ConversationTopicsRead
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil || read.Board == nil || len(read.Board.Topics) != 1 || !read.Board.Persistent {
		t.Fatalf("main conversation add projection: %+v %v", read, err)
	}
	id := read.Board.Topics[0].ID
	w = conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/remote-main/topics/items/"+string(id),
		`{"expected_version":1,"title":"Updated on the bound machine"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("main conversation patch: %d %s", w.Code, w.Body)
	}
	w = conversationTopicHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/remote-main/topics", "")
	read = assistantwire.ConversationTopicsRead{}
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil || w.Code != http.StatusOK || read.Board == nil || !read.Board.Persistent || model.Calls() != 0 {
		t.Fatalf("main conversation read: %d %+v %v calls=%d", w.Code, read, err, model.Calls())
	}
}

func TestConversationTopicsUserTitleIsNormalizedBeforePersistence(t *testing.T) {
	s, _, _, _, _ := conversationTopicIntegrationFixture(t)
	title := strings.Repeat("界", 160)
	body, err := json.Marshal(assistantwire.ConversationTopicAddInput{Title: " \n" + title + "\t ", Status: assistantwire.ConversationTopicNeedsAction})
	if err != nil {
		t.Fatal(err)
	}
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("normalized title add: %d %s", w.Code, w.Body)
	}
	read := platformtest.ReadConversationTopics(t, s)
	if len(read.Board.Topics) != 1 || read.Board.Topics[0].Title != title {
		t.Fatalf("stored title was not normalized: %+v", read.Board.Topics)
	}
}

func TestConversationTopicsPatchReadFailureIsUnavailable(t *testing.T) {
	s, _, d, _, _ := conversationTopicIntegrationFixture(t)
	s.setStore(func() Store { return overrideDB(d, &conversationTopicReadFailureStore{DB: d}) })
	w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/topic-a",
		`{"expected_version":1,"title":"Must not be written"}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "conversation_topics_unavailable") {
		t.Fatalf("storage read failure = %d %s", w.Code, w.Body)
	}
}

func TestConversationTopicsPersistentIncludesMainAndLeaders(t *testing.T) {
	s, _, _, _, _ := conversationTopicIntegrationFixture(t)
	setSettings(t, s, func(cfg *Settings) { cfg.Main, cfg.Leaders = "main-chat", nil })
	if read := platformtest.ReadConversationTopics(t, s); read.Board.Persistent {
		t.Fatal("an ordinary side conversation was marked persistent")
	}
	setSettings(t, s, func(cfg *Settings) { cfg.Leaders = []string{"side-chat"} })
	if read := platformtest.ReadConversationTopics(t, s); !read.Board.Persistent {
		t.Fatal("a leader conversation was not marked persistent")
	}
	setSettings(t, s, func(cfg *Settings) { cfg.Main, cfg.Leaders = "side-chat", nil })
	if read := platformtest.ReadConversationTopics(t, s); !read.Board.Persistent {
		t.Fatal("the main conversation was not marked persistent")
	}
}

type conversationTopicsDeviceMemoStore struct {
	*memHistoryStore
	*memConversationTopicStore
}

func (m *conversationTopicsDeviceMemoStore) ApplyAssistantConversationTopicUserAdd(ctx context.Context, key db.AssistantConversationTopicKey,
	version int64, topic db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	snapshot, err := m.AssistantConversationTopics(ctx, key)
	if err != nil {
		return nil, err
	}
	return m.ApplyAssistantConversationTopicsAutomatic(ctx, key, version, snapshot.Board, append(snapshot.Topics, topic))
}

func TestConversationTopicsRequestDeviceMemo(t *testing.T) {
	const topicCount = 20
	const path = "/api/v1/assistant/conversations/main-chat/topics"
	var logical db.LogicalConversation
	if err := json.Unmarshal([]byte(`{"machine_id":"server","session_id":"main-chat","history":"h1","epoch":1,"projection_version":1,"segments":[{"id":"seg-1","ordinal":1,"machine_id":"server","session_id":"main-chat","source_history":"h1","state":"active"}]}`), &logical); err != nil {
		t.Fatal(err)
	}
	snapshot := &db.AssistantConversationTopicSnapshot{Board: db.AssistantConversationTopicBoardRow{Version: 1, Freshness: "fresh"}}
	items := make([]proto.Item, topicCount)
	for i := range items {
		items[i] = proto.Item{ID: fmt.Sprintf("item-%d", i+1), Seq: i + 1, TS: conversationTopicTestAt, Role: "user", Kind: proto.KindText, Text: "Discuss the release"}
		snapshot.Topics = append(snapshot.Topics, db.AssistantConversationTopicRow{
			LogicalConversationID: "main-chat", ID: fmt.Sprintf("topic-%d", i+1), Title: "Release topic",
			Status: "needs_action", SourceItemID: items[i].ID, UpdatedAt: conversationTopicTestAt,
		})
	}
	store := &conversationTopicsDeviceMemoStore{
		memHistoryStore:           newMemHistoryStore(),
		memConversationTopicStore: &memConversationTopicStore{logical: &logical, snapshot: snapshot},
	}
	// Durable history makes both checks of every source look up the machine's online state (#22794).
	if err := store.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 100,
		FromSeq: 1, ThroughSeq: len(items), Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	s := newServiceOn(t, f, store)
	if _, err := s.updateSettings(t.Context(), func(cfg *Settings) error { cfg.Main = "main-chat"; return nil }); err != nil {
		t.Fatal(err)
	}
	s.noteConversationSpaces(t.Context(), []db.ConversationSpace{{MachineID: "server", SessionID: "main-chat"}})

	for _, tc := range []struct {
		method, path, body string
		wantTopics         int
	}{
		{http.MethodGet, path, "", topicCount},
		{http.MethodPost, path + "/items", `{"expected_version":1,"id":"added","title":"Added topic","source_item_id":"item-1"}`, topicCount + 1},
	} {
		t.Run(tc.method, func(t *testing.T) {
			var calls []DeviceCall
			ctx := context.WithValue(t.Context(), deviceCallsForTest{}, &calls)
			r := httptest.NewRequestWithContext(ctx, tc.method, tc.path, strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			var read assistantwire.ConversationTopicsRead
			if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil || w.Code != http.StatusOK || read.Board == nil ||
				!read.Board.Persistent || len(read.Board.Topics) != tc.wantTopics {
				t.Fatalf("topic response = %d %s (decode: %v)", w.Code, w.Body, err)
			}
			for _, topic := range read.Board.Topics {
				wantPath := deeplink.At(deeplink.ConversationOf("main-chat", "server", s.id), string(topic.SourceItemID))
				if topic.SourceState != assistantwire.ConversationTopicSourceAvailable || topic.SourcePath != wantPath {
					t.Errorf("topic %s source = %s %q, want available %q", topic.ID, topic.SourceState, topic.SourcePath, wantPath)
				}
			}
			reads := 0
			for _, call := range calls {
				if call.Method == DeviceDevicesList {
					reads++
				}
			}
			if reads != 1 {
				t.Fatalf("devices.list calls = %d, want 1 for %d topics", reads, tc.wantTopics)
			}
		})
	}
}

func TestConversationTopicsManualAddAndRefresh(t *testing.T) {
	s, _, d, _, model := conversationTopicIntegrationFixture(t)
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items",
		`{"expected_version":0,"title":"Owner-added topic","status":"needs_action"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("manual add: %d %s", w.Code, w.Body)
	}
	read := platformtest.ReadConversationTopics(t, s)
	if read.Board.Version != 1 || read.Board.Freshness != "stale" || len(read.Board.Topics) != 1 || !read.Board.Topics[0].UserOverride || model.Calls() != 0 {
		t.Fatalf("manual add called the model or did not commit: %+v, calls=%d", read.Board, model.Calls())
	}
	w = conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/refresh", "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
	resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 10*time.Second, "asynchronous topic refresh", func() bool {
		snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
		return err == nil && snapshot != nil && snapshot.Board.Version == 2 && snapshot.Board.Freshness == "fresh" && model.Calls() == 1
	})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/refresh", nil)
	r.Header.Set(RoleHeader, roleScoped)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("read-only refresh = %d, want 403", w.Code)
	}
}

func TestConversationTopicsUnavailableReadHasNoBoard(t *testing.T) {
	s := newStorelessService(t, newFakeHub().withMachine())
	w := conversationTopicHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/side-chat/topics", "")
	if w.Code != http.StatusOK {
		t.Fatalf("unavailable GET: %d %s", w.Code, w.Body)
	}
	var read assistantwire.ConversationTopicsRead
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	if read.Capability != assistantwire.ConversationTopicsUnavailable || read.Board != nil {
		t.Fatalf("unavailable read fabricated a board: %+v", read)
	}
}

func TestConversationTopicsQuietFirstTurnsCreateNoBoard(t *testing.T) {
	t.Run("greeting judged empty", func(t *testing.T) {
		s, _, d, _, model := conversationTopicIntegrationFixture(t)
		resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
			t.Fatal(err)
		}
		snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
		if err != nil || snapshot != nil || model.Calls() != 1 {
			t.Fatalf("empty greeting created a board: %+v, calls=%d, err=%v", snapshot, model.Calls(), err)
		}
	})
	t.Run("silent supervision skips the model", func(t *testing.T) {
		s, _, d, runtime, model := conversationTopicIntegrationFixture(t)
		runtime.items = []proto.Item{
			{ID: "input", Seq: 1, Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText("Check the work", &proto.MessageSource{Kind: proto.SourceSupervision})},
			{ID: "finish", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp__persona__supervision_finish"},
			{ID: "receipt", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent","summary":"Handled."}`},
			{ID: "close", Seq: 4, Kind: "turn_duration", TS: time.Now().UTC()},
		}
		resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
			t.Fatal(err)
		}
		snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
		if err != nil || snapshot != nil || model.Calls() != 0 {
			t.Fatalf("silent supervision created noise: %+v, calls=%d, err=%v", snapshot, model.Calls(), err)
		}
	})
}

func TestConversationTopicsOrdinarySingleSegmentLifecycleAndSwitchInheritance(t *testing.T) {
	s, f, d, runtime := historyFixture(t)
	ctx := t.Context()
	model := &conversationTopicIntegrationModel{}
	s.conversationTopicJSON = model

	const (
		ordinaryID = "ordinary-single-seg-01"
		agentID    = "coding-pane-agent-01"
		seg2ID     = "ordinary-single-seg-02"
		topicsPath = "/api/v1/assistant/conversations/" + ordinaryID + "/topics"
	)
	seg1Items := []proto.Item{
		{ID: "ord-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Decide the rollout checklist"},
	}
	seg2Items := []proto.Item{
		{ID: "seg2-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Confirm the fallback plan"},
	}
	var segMu sync.Mutex
	seg1Rev := int64(10)
	seg2Rev := int64(1)
	f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		segMu.Lock()
		defer segMu.Unlock()
		switch p.SessionID {
		case ordinaryID:
			runtime.mu.Lock()
			runtime.items = append([]proto.Item(nil), seg1Items...)
			runtime.history = "ord-h1"
			runtime.mu.Unlock()
			return runtime.page(machine, raw)
		case seg2ID:
			runtime.mu.Lock()
			runtime.items = append([]proto.Item(nil), seg2Items...)
			runtime.history = "ord-h2"
			runtime.mu.Unlock()
			return runtime.page(machine, raw)
		default:
			return runtime.page(machine, raw)
		}
	})
	f.answerNode("session.item", func(_ string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		segMu.Lock()
		defer segMu.Unlock()
		var list []proto.Item
		switch p.SessionID {
		case ordinaryID:
			list = seg1Items
		case seg2ID:
			list = seg2Items
		}
		for _, it := range list {
			if it.ID == p.ItemID {
				return it, nil
			}
		}
		return nil, errors.New("fake source item not found")
	})
	f.setSessions("server",
		proto.Session{SessionID: ordinaryID, Assistant: true, Agent: "claude", Rev: seg1Rev},
		proto.Session{SessionID: agentID, Assistant: false, PaneID: "pane-1", Rev: 1},
	)

	readTopics := func() assistantwire.ConversationTopicsRead {
		t.Helper()
		w := conversationTopicHTTP(t, s, http.MethodGet, topicsPath, "")
		var read assistantwire.ConversationTopicsRead
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &read) != nil {
			t.Fatalf("GET /topics = %d %s", w.Code, w.Body)
		}
		return read
	}
	refresh := func() {
		t.Helper()
		if w := conversationTopicHTTP(t, s, http.MethodPost, topicsPath+"/refresh", ""); w.Code != http.StatusAccepted {
			t.Fatalf("POST /topics/refresh = %d %s", w.Code, w.Body)
		}
	}
	// Reading the board works before the ordinary conversation has a logical row.
	read := readTopics()
	if read.Capability != assistantwire.ConversationTopicsAvailable || read.Board == nil ||
		string(read.Board.LogicalConversationID) != ordinaryID || read.Board.Freshness != "unknown" ||
		read.Board.Persistent || len(read.Board.Topics) != 0 {
		t.Fatalf("unexpected empty ordinary read: %+v", read)
	}

	for _, id := range []string{agentID, "missing-conv-01"} {
		if w := conversationTopicHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/"+id+"/topics", ""); w.Code != http.StatusNotFound {
			t.Fatalf("GET topics for %s = %d, want 404", id, w.Code)
		}
	}
	for _, off := range []struct {
		name  string
		value *bool
	}{{"unset", nil}, {"false", new(false)}} {
		setSettings(t, s, func(v *Settings) { v.ConversationTopicsAuto = off.value })
		s.conversationTopicsTurnSettled(ctx, "server", ordinaryID)
		workers := &s.conversationTopicWorkers
		workers.mu.Lock()
		scheduled := workers.running != nil
		workers.mu.Unlock()
		logical, err := d.LogicalConversation(ctx, "server", ordinaryID)
		if scheduled || logical != nil || err != nil || model.Calls() != 0 {
			t.Fatalf("auto %s: scheduled=%t logical=%+v err=%v model calls=%d", off.name, scheduled, logical, err, model.Calls())
		}
	}

	// The first opted-in settle materializes the logical conversation and organizes the board.
	model.results = []conversationTopicModelResult{
		{Goal: "Roll out safely", Topics: []conversationTopicModelTopic{{ID: "ord-t1", Title: "Decide the rollout checklist", Status: "needs_action", SourceItemID: "ord-1"}}},
		{Goal: "Roll out safely", Topics: []conversationTopicModelTopic{{ID: "ord-t2", Title: "Review monitoring thresholds", Status: "needs_action", SourceItemID: "ord-2"}}},
		{Goal: "Roll out safely", Topics: []conversationTopicModelTopic{{ID: "ord-t3", Title: "Confirm the fallback plan", Status: "needs_action", SourceItemID: assistantwire.ConversationItemID(proto.SegmentItemID("seg-two", "seg2-1"))}}},
	}
	setSettings(t, s, func(v *Settings) { v.ConversationTopicsAuto = new(true) })
	s.conversationTopicsTurnSettled(ctx, "server", ordinaryID)
	waitForCondition(t, 10*time.Second, "ordinary conversation first automatic organization", func() bool {
		board := readTopics().Board
		return board != nil && board.Version == 1 && board.Freshness == "fresh" && len(board.Topics) == 1 && model.Calls() == 1
	})
	logicalBefore, err := d.LogicalConversation(ctx, "server", ordinaryID)
	if err != nil || logicalBefore == nil || len(logicalBefore.Segments) != 1 || logicalBefore.SessionID != ordinaryID {
		t.Fatalf("materialized single-segment logical row = %+v, %v", logicalBefore, err)
	}

	// Manual refresh still picks up appended history after auto is turned off again.
	setSettings(t, s, func(v *Settings) { v.ConversationTopicsAuto = new(false) })
	segMu.Lock()
	seg1Items = append(seg1Items, proto.Item{ID: "ord-2", Seq: 2, TS: time.Now().UTC(), Role: "assistant", Kind: proto.KindText, Text: "Review monitoring thresholds"})
	seg1Rev++
	segMu.Unlock()
	f.setSessions("server", proto.Session{SessionID: ordinaryID, Assistant: true, Agent: "claude", Rev: seg1Rev})
	refresh()
	waitForCondition(t, 10*time.Second, "ordinary conversation refresh", func() bool {
		board := readTopics().Board
		return board != nil && board.Version == 2 && len(board.Topics) == 2 && model.Calls() == 2
	})

	// A subsequent segment switch inherits the logical conversation ID and preserves its topics.
	activeSeg, ok := logicalBefore.Active()
	if !ok {
		t.Fatal("missing active segment before switch")
	}
	if err := d.BeginConversationSwitch(ctx, "server", ordinaryID, db.ConversationSwitch{
		OperationID: "switch-op-1", ExpectedEpoch: logicalBefore.Epoch, SourceSegment: activeSeg.ID, Request: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	var nextSeg conversationlog.Segment
	nextSeg.ID = "seg-two"
	nextSeg.Ordinal = 2
	nextSeg.MachineID = "server"
	nextSeg.SessionID = seg2ID
	nextSeg.Engine = "codex"
	nextSeg.SourceHistory = "ord-h2"
	nextSeg.Offset = 2
	nextSeg.State = "prepared"
	if err := d.PrepareConversationSegment(ctx, "server", ordinaryID, "switch-op-1", nextSeg, db.SegmentRoute{}, 2); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateConversationSegment(ctx, "server", ordinaryID, "switch-op-1", logicalBefore.Epoch); err != nil {
		t.Fatal(err)
	}
	s.logicalChanged()
	f.setSessions("server",
		proto.Session{SessionID: ordinaryID, Assistant: true, Agent: "claude", Rev: seg1Rev},
		proto.Session{SessionID: seg2ID, Assistant: true, Agent: "codex", Rev: seg2Rev},
	)
	logicalAfter, err := d.LogicalConversation(ctx, "server", ordinaryID)
	if err != nil || logicalAfter == nil || logicalAfter.SessionID != ordinaryID || len(logicalAfter.Segments) != 2 {
		t.Fatalf("switched logical row = %+v, %v", logicalAfter, err)
	}
	refresh()
	waitForCondition(t, 10*time.Second, "post-switch topic continuity", func() bool {
		board := readTopics().Board
		return board != nil && string(board.LogicalConversationID) == ordinaryID && board.Freshness == "fresh" && len(board.Topics) == 3
	})
}

func TestConversationTopicsAppendOnlyProgressionVsRewindAndContinuation(t *testing.T) {
	t.Run("append-only generation change continues from covered watermark without rescanning from zero", func(t *testing.T) {
		s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
		ctx := t.Context()
		runtime.items = []proto.Item{
			{ID: "item-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Choose the release date"},
			{ID: "item-2", Seq: 2, TS: time.Now().UTC(), Role: "assistant", Kind: proto.KindText, Text: "Proposed Friday"},
		}
		model.results = []conversationTopicModelResult{
			{Goal: "Ship release", Topics: []conversationTopicModelTopic{{ID: "topic-a", Title: "Choose the release date", Status: "needs_action", SourceItemID: "item-1"}}},
			{Goal: "Ship release", Topics: []conversationTopicModelTopic{{ID: "topic-b", Title: "Confirm release owner", Status: "needs_action", SourceItemID: "item-3"}}},
		}
		resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(ctx, resolved); err != nil {
			t.Fatal(err)
		}
		snap1, err := d.AssistantConversationTopics(ctx, resolved.key)
		if err != nil || snap1.Board.CoveredThroughSeq != 2 || snap1.Board.CoveredThroughItemID != "item-2" {
			t.Fatalf("initial board = %+v, %v", snap1, err)
		}

		// Simulate normal active growth: append item-3 AND change source history hash -> PV increments and logical history hash changes.
		runtime.mu.Lock()
		runtime.items = append(runtime.items, proto.Item{ID: "item-3", Seq: 3, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Confirm release owner"})
		runtime.history = "h2-appended"
		runtime.after = nil
		runtime.mu.Unlock()
		f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})
		if err := d.ObserveConversationSource(ctx, "server", "side-chat", "h2-appended"); err != nil {
			t.Fatal(err)
		}

		resolved2, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if resolved2.logical.History == snap1.Board.History || resolved2.logical.ProjectionVersion <= snap1.Board.ProjectionVersion {
			t.Fatalf("precondition failed: generation did not advance: old=(%s,%d) new=(%s,%d)",
				snap1.Board.History, snap1.Board.ProjectionVersion, resolved2.logical.History, resolved2.logical.ProjectionVersion)
		}
		if err := s.organizeConversationTopics(ctx, resolved2); err != nil {
			t.Fatal(err)
		}
		runtime.mu.Lock()
		afterCursors := append([]int(nil), runtime.after...)
		runtime.mu.Unlock()
		if len(afterCursors) == 0 || afterCursors[0] != 2 {
			t.Fatalf("append-only progression reset cursor instead of continuing from 2: after=%v", afterCursors)
		}
		for _, c := range afterCursors {
			if c == 0 {
				t.Fatalf("append-only progression unexpectedly rescanned from after=0: after=%v", afterCursors)
			}
		}
		snap2, err := d.AssistantConversationTopics(ctx, resolved2.key)
		if err != nil || snap2.Board.CoveredThroughSeq != 3 || snap2.Board.CoveredThroughItemID != "item-3" || len(snap2.Topics) != 2 {
			t.Fatalf("incremental board after PV change = %+v, %v", snap2, err)
		}
		// Verify the model only received the new item (seq 3) encoded with a short ref ("m1"),
		// while the persisted topic retained the canonical item ID ("item-3").
		var sentInput conversationTopicModelInput
		if err := json.Unmarshal([]byte(model.LastRequest().Messages[0].Content), &sentInput); err != nil {
			t.Fatal(err)
		}
		if len(sentInput.New) != 1 || sentInput.New[0].Seq != 3 || sentInput.New[0].ItemID != "m1" {
			t.Fatalf("incremental model input = %+v, want seq=3 ref=m1", sentInput.New)
		}
		if len(sentInput.Current) != 1 || sentInput.Current[0].SourceItemID != "c1" {
			t.Fatalf("current board model input = %+v, want source ref c1", sentInput.Current)
		}
		byID := map[string]db.AssistantConversationTopicRow{}
		for _, row := range snap2.Topics {
			byID[row.ID] = row
		}
		if byID["topic-b"].SourceItemID != "item-3" {
			t.Fatalf("persisted source_item_id = %q, want canonical item-3", byID["topic-b"].SourceItemID)
		}
	})

	t.Run("true rewind falls back to after=0 while preserving owner override and tombstone", func(t *testing.T) {
		s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
		ctx := t.Context()
		runtime.items = []proto.Item{
			{ID: "item-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Original topic A"},
			{ID: "item-2", Seq: 2, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Original topic B"},
		}
		model.results = []conversationTopicModelResult{
			{Goal: "Original", Topics: []conversationTopicModelTopic{
				{ID: "topic-a", Title: "Topic A", Status: "needs_action", SourceItemID: "item-1"},
				{ID: "topic-b", Title: "Topic B", Status: "needs_action", SourceItemID: "item-2"},
			}},
			{Goal: "Rewritten", Topics: []conversationTopicModelTopic{
				{ID: "topic-a", Title: "Model overwrite attempt", Status: "needs_action", SourceItemID: "rewound-1"},
				{ID: "topic-b", Title: "Model resurrect attempt", Status: "needs_action", SourceItemID: "rewound-1"},
				{ID: "topic-c", Title: "Rewound topic C", Status: "needs_action", SourceItemID: "rewound-1"},
			}},
		}
		resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(ctx, resolved); err != nil {
			t.Fatal(err)
		}
		// Owner overrides topic-a and deletes topic-b.
		if w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/topic-a",
			`{"expected_version":1,"status":"resolved","title":"Owner resolved A","resolution":"Owner decision."}`); w.Code != http.StatusOK {
			t.Fatalf("owner patch A: %d %s", w.Code, w.Body)
		}
		if w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/topic-b",
			`{"expected_version":2,"deleted":true}`); w.Code != http.StatusOK {
			t.Fatalf("owner delete B: %d %s", w.Code, w.Body)
		}

		// True rewind: history truncated/rewritten to a new item ID at seq 1.
		runtime.mu.Lock()
		runtime.items = []proto.Item{
			{ID: "rewound-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Rewound branch topic C"},
		}
		runtime.history = "h-rewound"
		runtime.after = nil
		runtime.mu.Unlock()
		f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 102})
		if err := d.ObserveConversationSource(ctx, "server", "side-chat", "h-rewound"); err != nil {
			t.Fatal(err)
		}
		resolved2, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(ctx, resolved2); err != nil {
			t.Fatal(err)
		}
		runtime.mu.Lock()
		afterCursors := append([]int(nil), runtime.after...)
		runtime.mu.Unlock()
		if len(afterCursors) == 0 || afterCursors[0] != 0 {
			t.Fatalf("true rewind did not fall back to after=0: after=%v", afterCursors)
		}
		snap, err := d.AssistantConversationTopics(ctx, resolved2.key)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Board.CoveredThroughSeq != 1 || snap.Board.CoveredThroughItemID != "rewound-1" || snap.Board.Freshness != "fresh" {
			t.Fatalf("rewound board = %+v", snap.Board)
		}
		byID := map[string]db.AssistantConversationTopicRow{}
		for _, row := range snap.Topics {
			byID[row.ID] = row
		}
		if byID["topic-a"].Title != "Owner resolved A" || !byID["topic-a"].UserOverride || byID["topic-a"].Status != "resolved" {
			t.Fatalf("rewind overwrote owner override: %+v", byID["topic-a"])
		}
		if byID["topic-b"].DeletedAt == nil {
			t.Fatalf("rewind resurrected owner tombstone: %+v", byID["topic-b"])
		}
		if byID["topic-c"].Title != "Rewound topic C" {
			t.Fatalf("rewind missed new branch topic: %+v", byID["topic-c"])
		}
	})

	t.Run("bounded continuation catches up across multi-batch rune cutoff to latest seq", func(t *testing.T) {
		s, _, d, runtime, model := conversationTopicIntegrationFixture(t)
		ctx := t.Context()
		const totalItems = 28 // 28 * 2000 = 56,000 runes -> 3 passes at 24,000-rune budget
		items := make([]proto.Item, totalItems)
		for i := range items {
			items[i] = proto.Item{
				ID:   fmt.Sprintf("chunk-%d", i+1),
				Seq:  i + 1,
				TS:   time.Now().UTC(),
				Role: "user",
				Kind: proto.KindText,
				Text: strings.Repeat("a", conversationTopicItemRunes),
			}
		}
		runtime.items = items
		model.fn = func(req ai.Request) (conversationTopicModelResult, error) {
			var in conversationTopicModelInput
			if err := json.Unmarshal([]byte(req.Messages[0].Content), &in); err != nil {
				return conversationTopicModelResult{}, err
			}
			last := in.New[len(in.New)-1]
			return conversationTopicModelResult{
				Goal: "Catch up multi-batch history",
				Topics: []conversationTopicModelTopic{{
					ID:           assistantwire.ConversationTopicID(fmt.Sprintf("topic-%d", last.Seq)),
					Title:        fmt.Sprintf("Topic from %d", last.Seq),
					Status:       "needs_action",
					SourceItemID: assistantwire.ConversationItemID(last.ItemID),
				}},
			}, nil
		}
		resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		s.scheduleConversationTopics(resolved)
		waitForCondition(t, 10*time.Second, "bounded continuation to reach final seq", func() bool {
			snap, err := d.AssistantConversationTopics(ctx, resolved.key)
			return err == nil && snap != nil && snap.Board.Freshness == "fresh" && snap.Board.CoveredThroughSeq == totalItems
		})
		if model.Calls() < 3 {
			t.Fatalf("expected at least 3 continuation passes, got %d", model.Calls())
		}
		snap, err := d.AssistantConversationTopics(ctx, resolved.key)
		if err != nil || snap.Board.CoveredThroughItemID != fmt.Sprintf("chunk-%d", totalItems) || len(snap.Topics) != 3 {
			t.Fatalf("final continued board = %+v, %v", snap, err)
		}
	})
}

func TestConversationTopicsSendReceiptsAndTargetNormalization(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()

	const (
		alphaFullID = "targetal-0000-4000-8000-000000000001"
		betaFullID  = "targetbe-0000-4000-8000-000000000002"
		betaPrefix  = "targetbe"
	)
	f.setSessions("server",
		proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 100},
		proto.Session{SessionID: alphaFullID, Assistant: true, Title: "Alpha", Rev: 50},
		proto.Session{SessionID: betaFullID, Assistant: true, Title: "Beta", Rev: 50},
	)
	// Simulate old historical handoffs: target sessions have moved far beyond 3 turns (no matching text in recent tail).
	f.answerNode(DeviceSessionItems, func(machine string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.SessionID == alphaFullID || p.SessionID == betaFullID {
			return map[string]any{
				"items":   []proto.Item{{ID: "unrelated-recent", Seq: 999, Role: "user", Kind: proto.KindText, Text: "Unrelated recent message"}},
				"history": "target-h1",
				"to_seq":  999,
			}, nil
		}
		return runtime.page(machine, raw)
	})

	now := time.Now().UTC()
	runtime.items = []proto.Item{
		// 1. Confirmed Sent with full target ID.
		{ID: "call-sent-full", Seq: 1, TS: now, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-1",
			ToolName: "mcp__persona__conversation_send", ToolInput: json.RawMessage(`{"id":"` + alphaFullID + `","text":"Please handle task 1"}`)},
		{ID: "res-sent-full", Seq: 2, TS: now, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-1",
			Text: "Sent to 「Alpha」 (" + alphaFullID + ")."},

		// 2. Queued (target busy) -> must remain needs_action.
		{ID: "call-queued", Seq: 3, TS: now, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-2",
			ToolName: "mcp__persona__conversation_send", ToolInput: json.RawMessage(`{"id":"` + alphaFullID + `","text":"Please handle task 2"}`)},
		{ID: "res-queued", Seq: 4, TS: now, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-2",
			Text: `"Alpha" is running: the message is queued (1 waiting) and goes in when its current turn ends.`},

		// 3. Confirmed Sent called with an 8-char prefix -> must become handed_off and normalize stored target to full ID.
		{ID: "call-sent-prefix", Seq: 5, TS: now, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-3",
			ToolName: "mcp__persona__conversation_send", ToolInput: json.RawMessage(`{"id":"` + betaPrefix + `","text":"Please handle task 3"}`)},
		{ID: "res-sent-prefix", Seq: 6, TS: now, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-3",
			Text: "Sent to 「Beta」 (" + betaFullID + ")."},

		// 4. Explicit wake:false (Kept for Later) -> must remain needs_action.
		{ID: "call-wake-false", Seq: 7, TS: now, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-4",
			ToolName: "mcp__persona__conversation_send", ToolInput: json.RawMessage(`{"id":"` + betaPrefix + `","text":"Quiet note","wake":false}`)},
		{ID: "res-wake-false", Seq: 8, TS: now, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-4",
			Text: `Kept for "Beta" without waking it (1 kept there): it goes in with the next message that conversation gets for anything else.`},

		// 5. Missing tool_result -> must remain needs_action.
		{ID: "call-no-result", Seq: 9, TS: now, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-5",
			ToolName: "mcp__persona__conversation_send", ToolInput: json.RawMessage(`{"id":"` + alphaFullID + `","text":"No receipt yet"}`)},
	}

	model.results = []conversationTopicModelResult{{
		Goal: "Coordinate handoffs",
		Topics: []conversationTopicModelTopic{
			{ID: "t-sent-full", Title: "Task 1 sent to Alpha", Status: "handed_off", TargetConversationID: alphaFullID, SourceItemID: "call-sent-full"},
			{ID: "t-queued", Title: "Task 2 queued for Alpha", Status: "handed_off", TargetConversationID: alphaFullID, SourceItemID: "call-queued"},
			{ID: "t-sent-prefix", Title: "Task 3 sent to Beta", Status: "handed_off", TargetConversationID: betaPrefix, SourceItemID: "call-sent-prefix"},
			{ID: "t-wake-false", Title: "Task 4 kept for Beta", Status: "handed_off", TargetConversationID: betaPrefix, SourceItemID: "call-wake-false"},
			{ID: "t-no-result", Title: "Task 5 without receipt", Status: "handed_off", TargetConversationID: alphaFullID, SourceItemID: "call-no-result"},
			{ID: "t-wrong-target", Title: "Task 6 mismatched target", Status: "handed_off", TargetConversationID: betaFullID, SourceItemID: "call-sent-full"},
		},
	}}

	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}

	// Verify model input included the Sent / queued tool_result receipts.
	rawIn := model.LastRequest().Messages[0].Content
	if !strings.Contains(rawIn, "Sent to 「Alpha」 ("+alphaFullID+").") || !strings.Contains(rawIn, "message is queued (1 waiting)") {
		t.Fatalf("model input omitted conversation_send receipts: %s", rawIn)
	}

	snap, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]db.AssistantConversationTopicRow{}
	for _, row := range snap.Topics {
		byID[row.ID] = row
	}
	want := []struct {
		id     string
		status string
		target string
	}{
		{"t-sent-full", "handed_off", alphaFullID},
		{"t-queued", "needs_action", alphaFullID},
		{"t-sent-prefix", "handed_off", betaFullID},
		{"t-wake-false", "needs_action", betaFullID},
		{"t-no-result", "needs_action", alphaFullID},
		{"t-wrong-target", "needs_action", betaFullID},
	}
	for _, tc := range want {
		got, ok := byID[tc.id]
		if !ok {
			t.Fatalf("missing topic %q", tc.id)
		}
		if got.Status != tc.status || got.TargetConversationID != tc.target {
			t.Errorf("topic %s = (status=%q, target=%q), want (status=%q, target=%q)",
				tc.id, got.Status, got.TargetConversationID, tc.status, tc.target)
		}
	}
}

func TestConversationTopicsShortRefsAndOwnerOverrideSourceProtection(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()

	const (
		longUUID   = "11111111-2222-4333-8444-555555555555#0"
		longSendID = "22222222-3333-4444-8555-666666666666#1"
		targetID   = "targetal-0000-4000-8000-000000000011"
	)
	f.setSessions("server",
		proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 100},
		proto.Session{SessionID: targetID, Assistant: true, Title: "Alpha", Rev: 50},
	)
	now := time.Now().UTC()
	runtime.items = []proto.Item{
		{ID: longUUID, Seq: 91, TS: now, Role: "user", Kind: proto.KindText, Text: "Confirm deployment window"},
		{ID: longSendID, Seq: 92, TS: now, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu-short",
			ToolName: "mcp__persona__conversation_send", ToolInput: json.RawMessage(`{"id":"` + targetID + `","text":"Take rollout"}`)},
		{ID: "res-short", Seq: 93, TS: now, Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu-short",
			Text: "Sent to 「Alpha」 (" + targetID + ")."},
	}

	// Owner adds a manual topic with no source_item_id before automatic organization runs.
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items",
		`{"expected_version":0,"id":"topic-owner","title":"Owner note without source","status":"needs_action"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("owner manual add: %d %s", w.Code, w.Body)
	}

	// Pass 1: Model uses short refs ("m1", "m2") and echoes the owner-overridden topic with a placeholder source.
	// The owner echo must be skipped cleanly instead of failing the batch with invalid_source.
	model.results = []conversationTopicModelResult{{
		Goal: "Coordinate rollout",
		Topics: []conversationTopicModelTopic{
			{ID: "topic-owner", Title: "Owner note without source", Status: "needs_action", SourceItemID: "1016-placeholder"},
			{ID: "t-window", Title: "Confirm deployment window", Status: "needs_action", SourceItemID: "m1"},
			{ID: "t-handoff", Title: "Rollout sent to Alpha", Status: "handed_off", TargetConversationID: targetID, SourceItemID: "m2"},
		},
	}}
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}

	// Model prompt must not contain the raw long UUIDs in item_id/source_item_id fields.
	var sentInput conversationTopicModelInput
	if err := json.Unmarshal([]byte(model.LastRequest().Messages[0].Content), &sentInput); err != nil {
		t.Fatal(err)
	}
	if len(sentInput.New) != 2 || sentInput.New[0].ItemID != "m1" || sentInput.New[1].ItemID != "m2" {
		t.Fatalf("model new_history refs = %+v", sentInput.New)
	}
	snap, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.Freshness != "fresh" || snap.Board.LastError != "" {
		t.Fatalf("pass 1 board = %+v, %v", snap, err)
	}
	byID := map[string]db.AssistantConversationTopicRow{}
	for _, row := range snap.Topics {
		byID[row.ID] = row
	}
	if byID["t-window"].SourceItemID != longUUID {
		t.Fatalf("t-window canonical source = %q, want %q", byID["t-window"].SourceItemID, longUUID)
	}
	if byID["t-handoff"].SourceItemID != longSendID || byID["t-handoff"].Status != "handed_off" {
		t.Fatalf("t-handoff = %+v, want handed_off with canonical %q", byID["t-handoff"], longSendID)
	}
	if !byID["topic-owner"].UserOverride || byID["topic-owner"].SourceItemID != "" {
		t.Fatalf("owner topic altered: %+v", byID["topic-owner"])
	}

	// Pass 2: A new topic with a genuinely unknown placeholder source fails closed with invalid_source,
	// preserving all existing topics and watermark without fabricating any source.
	runtime.mu.Lock()
	runtime.items = append(runtime.items, proto.Item{ID: "item-94", Seq: 94, TS: now, Role: "user", Kind: proto.KindText, Text: "Follow up"})
	runtime.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101},
		proto.Session{SessionID: targetID, Assistant: true, Title: "Alpha", Rev: 50},
	)
	model.results = append(model.results, conversationTopicModelResult{
		Goal: "Coordinate rollout",
		Topics: []conversationTopicModelTopic{
			{ID: "t-bad", Title: "Hallucinated source", Status: "needs_action", SourceItemID: "1016-placeholder"},
		},
	})
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap2, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if snap2.Board.Freshness != "error" || snap2.Board.LastError != string(assistantwire.ConversationTopicInvalidSource) ||
		snap2.Board.CoveredThroughSeq != 93 || len(snap2.Topics) != 3 {
		t.Fatalf("invalid_source did not fail closed cleanly: board=%+v topics=%d", snap2.Board, len(snap2.Topics))
	}
}

func TestConversationTopicsTransientHistoryNotReadyPreservesHealthyBoardAndRetries(t *testing.T) {
	t.Run("healthy board stays intact on missing_generation and recovers on bounded retry", func(t *testing.T) {
		s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
		ctx := t.Context()
		now := conversationTopicTestAt
		s.conversationTopicWorkers.now = func() time.Time { return now }

		var (
			timerMu    sync.Mutex
			delays     []time.Duration
			retryFuncs []func()
		)
		s.conversationTopicWorkers.after = func(delay time.Duration, fn func()) *time.Timer {
			timerMu.Lock()
			delays = append(delays, delay)
			retryFuncs = append(retryFuncs, fn)
			timerMu.Unlock()
			return nil
		}

		// Initial pass builds a healthy fresh board at seq 1.
		model.results = []conversationTopicModelResult{
			{Goal: "Ship release", Topics: []conversationTopicModelTopic{{ID: "topic-a", Title: "Choose release date", Status: "needs_action", SourceItemID: "m1"}}},
			{Goal: "Ship release", Topics: []conversationTopicModelTopic{{ID: "topic-b", Title: "Verify canary", Status: "needs_action", SourceItemID: "m1"}}},
		}
		resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(ctx, resolved); err != nil {
			t.Fatal(err)
		}
		snap1, err := d.AssistantConversationTopics(ctx, resolved.key)
		if err != nil || snap1.Board.Freshness != "fresh" || snap1.Board.Version != 1 || snap1.Board.CoveredThroughSeq != 1 {
			t.Fatalf("initial healthy board = %+v, %v", snap1, err)
		}

		// Simulate runtime transiently returning empty history generation (triggers missing_generation / 对话历史尚未就绪。).
		runtime.mu.Lock()
		runtime.history = ""
		runtime.items = append(runtime.items, proto.Item{ID: "item-2", Seq: 2, TS: now, Role: "user", Kind: proto.KindText, Text: "Verify canary"})
		runtime.mu.Unlock()
		f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})

		if err := s.organizeConversationTopics(ctx, resolved); err != nil {
			t.Fatal(err)
		}

		// Board must NOT be painted error/read_history; version, freshness, and topics remain untouched.
		snapAfterNotReady, err := d.AssistantConversationTopics(ctx, resolved.key)
		if err != nil {
			t.Fatal(err)
		}
		if snapAfterNotReady.Board.Freshness != "fresh" || snapAfterNotReady.Board.LastError != "" ||
			snapAfterNotReady.Board.Version != 1 || len(snapAfterNotReady.Topics) != 1 {
			t.Fatalf("transient missing_generation polluted healthy board: %+v", snapAfterNotReady.Board)
		}

		// Repeated trigger inside the 5s transient backoff window is skipped without re-reading runtime.
		runtime.mu.Lock()
		readsAfterFirst := runtime.reads
		runtime.mu.Unlock()
		now = now.Add(2 * time.Second)
		if err := s.organizeConversationTopics(ctx, resolved); err != nil {
			t.Fatal(err)
		}
		runtime.mu.Lock()
		readsDuringBackoff := runtime.reads
		runtime.mu.Unlock()
		if readsDuringBackoff != readsAfterFirst {
			t.Fatalf("transient backoff did not hold: reads went %d -> %d", readsAfterFirst, readsDuringBackoff)
		}

		// Exhausting retry cap escalates backoff (5s, 10s, 20s, 40s, 80s) and stops scheduling timers after max retries.
		for step := 1; step <= conversationTopicNotReadyMaxRetries; step++ {
			now = now.Add(10 * time.Minute)
			if err := s.organizeConversationTopics(ctx, resolved); err != nil {
				t.Fatal(err)
			}
		}
		timerMu.Lock()
		gotDelays := append([]time.Duration(nil), delays...)
		lastRetry := retryFuncs[len(retryFuncs)-1]
		timerMu.Unlock()
		wantDelays := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second}
		if len(gotDelays) != len(wantDelays) {
			t.Fatalf("scheduled retry delays = %v, want %v", gotDelays, wantDelays)
		}
		for i := range wantDelays {
			if gotDelays[i] != wantDelays[i] {
				t.Fatalf("retry delay[%d] = %s, want %s", i, gotDelays[i], wantDelays[i])
			}
		}

		// Once history generation becomes ready again, firing the retry timer (or a new message) recovers cleanly.
		runtime.mu.Lock()
		runtime.history = "h1"
		runtime.mu.Unlock()
		lastRetry()
		waitForCondition(t, 10*time.Second, "transient history-not-ready recovery", func() bool {
			snap, err := d.AssistantConversationTopics(ctx, resolved.key)
			return err == nil && snap != nil && snap.Board.Freshness == "fresh" && snap.Board.Version == 2 && len(snap.Topics) == 2
		})

		// By contrast, a genuine read failure (offline runtime) still records error/read_history.
		runtime.mu.Lock()
		runtime.offline = true
		runtime.mu.Unlock()
		f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 102})
		if err := s.organizeConversationTopics(ctx, resolved); err != nil {
			t.Fatal(err)
		}
		snapOffline, err := d.AssistantConversationTopics(ctx, resolved.key)
		if err != nil {
			t.Fatal(err)
		}
		if snapOffline.Board.Freshness != "error" || snapOffline.Board.LastError != string(assistantwire.ConversationTopicReadHistoryFailed) {
			t.Fatalf("genuine offline read failure did not commit read_history: %+v", snapOffline.Board)
		}
	})

	t.Run("missing_generation before any board exists does not create an error board", func(t *testing.T) {
		s, _, d, runtime, model := conversationTopicIntegrationFixture(t)
		ctx := t.Context()
		s.conversationTopicWorkers.after = func(time.Duration, func()) *time.Timer { return nil }
		runtime.mu.Lock()
		runtime.history = ""
		runtime.mu.Unlock()
		resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(ctx, resolved); err != nil {
			t.Fatal(err)
		}
		snap, err := d.AssistantConversationTopics(ctx, resolved.key)
		if err != nil || snap != nil || model.Calls() != 0 {
			t.Fatalf("missing_generation created an error board on empty conversation: snap=%+v calls=%d err=%v", snap, model.Calls(), err)
		}
	})
}

func TestConversationTopicsFullBoardAdvancesCompactsAndProtectsOverrides(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	now := conversationTopicTestAt

	runtime.items = []proto.Item{
		{ID: "item-1", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: "Initial batch"},
	}
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}

	// Seed a full 30-topic board: 10 automatic resolved + 20 automatic needs_action.
	seedTopics := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
	for i := range seedTopics {
		row := db.AssistantConversationTopicRow{
			LogicalConversationID: resolved.key.LogicalConversationID,
			ID:                    fmt.Sprintf("seed-%02d", i),
			Title:                 fmt.Sprintf("Seed topic %02d", i),
			Status:                "needs_action",
			SourceItemID:          "item-1",
			UpdatedAt:             now.Add(time.Duration(i) * time.Second),
		}
		if i < 10 {
			row.Status = "resolved"
			row.Resolution = fmt.Sprintf("Resolved #%d.", i)
		}
		seedTopics[i] = row
	}
	seedBoard := db.AssistantConversationTopicBoardRow{
		LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID:             resolved.key.MachineID,
		Space:                 resolved.key.Space,
		Goal:                  "Track long conversation",
		CoveredThroughItemID:  "item-1",
		CoveredThroughSeq:     1,
		History:               resolved.logical.History,
		Epoch:                 resolved.logical.Epoch,
		ProjectionVersion:     resolved.logical.ProjectionVersion,
		Freshness:             "fresh",
		UpdatedAt:             now,
	}
	snap, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, 0, seedBoard, seedTopics)
	if err != nil {
		t.Fatal(err)
	}

	// Owner overrides seed-00 (oldest resolved — must survive eviction) and deletes seed-01 (tombstone).
	if w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/seed-00",
		fmt.Sprintf(`{"expected_version":%d,"title":"Owner pinned resolved","status":"resolved","resolution":"Owner confirmed."}`, snap.Board.Version)); w.Code != http.StatusOK {
		t.Fatalf("owner patch seed-00: %d %s", w.Code, w.Body)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/seed-01",
		fmt.Sprintf(`{"expected_version":%d,"deleted":true}`, snap.Board.Version)); w.Code != http.StatusOK {
		t.Fatalf("owner delete seed-01: %d %s", w.Code, w.Body)
	}

	// Pass 1: Add 2 new history items; model proposes 3 new topics (29 live + 3 = 32 -> evicts 2 oldest automatic resolved: seed-02, seed-03).
	runtime.mu.Lock()
	runtime.items = append(runtime.items,
		proto.Item{ID: "item-2", Seq: 2, TS: now.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "New work item 2"},
		proto.Item{ID: "item-3", Seq: 3, TS: now.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "New work item 3"},
	)
	runtime.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})

	model.results = []conversationTopicModelResult{
		{
			Goal: "Track long conversation",
			Topics: []conversationTopicModelTopic{
				{ID: "fresh-1", Title: "Follow up on item 2", Status: "needs_action", SourceItemID: "m1"},
				{ID: "fresh-2", Title: "Follow up on item 3a", Status: "needs_action", SourceItemID: "m2"},
				{ID: "fresh-3", Title: "Follow up on item 3b", Status: "needs_action", SourceItemID: "m2"},
			},
		},
		// Pass 2: Model merges fresh-2 and fresh-3 into fresh-2 via removed_topic_ids, and also lists owner-pinned seed-00 (must be ignored).
		{
			Goal: "Track long conversation",
			Topics: []conversationTopicModelTopic{
				{ID: "fresh-2", Title: "Consolidated follow up on item 3", Status: "needs_action", SourceItemID: "m1"},
			},
			RemovedTopicIDs: []string{"fresh-3", "seed-00", "seed-01"},
		},
	}

	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	snap1, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if snap1.Board.Freshness != "fresh" || snap1.Board.LastError != "" || snap1.Board.CoveredThroughSeq != 3 {
		t.Fatalf("full board did not advance past 30-topic limit: %+v", snap1.Board)
	}
	byID1 := map[string]db.AssistantConversationTopicRow{}
	live1 := 0
	for _, row := range snap1.Topics {
		byID1[row.ID] = row
		if row.DeletedAt == nil {
			live1++
		}
	}
	if live1 != db.AssistantConversationTopicsMost {
		t.Fatalf("live count after pass 1 = %d, want %d", live1, db.AssistantConversationTopicsMost)
	}
	if !byID1["seed-00"].UserOverride || byID1["seed-00"].Title != "Owner pinned resolved" {
		t.Fatalf("owner override seed-00 was evicted or altered: %+v", byID1["seed-00"])
	}
	if byID1["seed-01"].DeletedAt == nil {
		t.Fatalf("tombstone seed-01 was lost: %+v", byID1["seed-01"])
	}
	for _, evicted := range []string{"seed-02", "seed-03"} {
		if _, exists := byID1[evicted]; exists {
			t.Fatalf("oldest automatic resolved %s should have been evicted", evicted)
		}
	}
	for _, added := range []string{"fresh-1", "fresh-2", "fresh-3"} {
		if _, exists := byID1[added]; !exists {
			t.Fatalf("new topic %s missing after pass 1", added)
		}
	}

	// Pass 2: Model merges fresh-3 into fresh-2 via removed_topic_ids -> board shrinks from 30 to 29 live topics in Postgres.
	runtime.mu.Lock()
	runtime.items = append(runtime.items,
		proto.Item{ID: "item-4", Seq: 4, TS: now.Add(3 * time.Minute), Role: "user", Kind: proto.KindText, Text: "Merge the two item 3 follow-ups"},
	)
	runtime.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 102})
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	read := platformtest.ReadConversationTopics(t, s)
	if read.Board.Freshness != "fresh" || read.Board.Counts.Total != db.AssistantConversationTopicsMost-1 {
		t.Fatalf("after model merge shrink: freshness=%q total=%d, want fresh and %d",
			read.Board.Freshness, read.Board.Counts.Total, db.AssistantConversationTopicsMost-1)
	}
	snap2, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	byID2 := map[string]db.AssistantConversationTopicRow{}
	for _, row := range snap2.Topics {
		byID2[row.ID] = row
	}
	if snap2.Board.CoveredThroughSeq != 4 {
		t.Fatalf("covered_through_seq = %d, want 4", snap2.Board.CoveredThroughSeq)
	}
	if _, exists := byID2["fresh-3"]; exists {
		t.Fatal("merged topic fresh-3 should have been pruned from Postgres")
	}
	if byID2["fresh-2"].Title != "Consolidated follow up on item 3" {
		t.Fatalf("merged topic fresh-2 not updated: %+v", byID2["fresh-2"])
	}
	if !byID2["seed-00"].UserOverride || byID2["seed-01"].DeletedAt == nil {
		t.Fatalf("protected rows were removed by removed_topic_ids: seed-00=%+v seed-01=%+v", byID2["seed-00"], byID2["seed-01"])
	}
}

func TestConversationTopicsLongConversationColdStartUsesRecentWindow(t *testing.T) {
	s, _, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	now := conversationTopicTestAt

	const totalItems = conversationTopicInitialWindowSeqs + 900 // 2500 items -> initial window starts at after=900
	items := make([]proto.Item, totalItems)
	for i := range items {
		items[i] = proto.Item{
			ID:   fmt.Sprintf("long-%d", i+1),
			Seq:  i + 1,
			TS:   now.Add(time.Duration(i) * time.Second),
			Role: "user",
			Kind: proto.KindText,
			Text: fmt.Sprintf("Turn %d", i+1),
		}
	}
	runtime.items = items
	runtime.after = nil

	model.fn = func(req ai.Request) (conversationTopicModelResult, error) {
		var in conversationTopicModelInput
		if err := json.Unmarshal([]byte(req.Messages[0].Content), &in); err != nil {
			return conversationTopicModelResult{}, err
		}
		if len(in.New) == 0 {
			return conversationTopicModelResult{}, errors.New("empty model input")
		}
		last := in.New[len(in.New)-1]
		return conversationTopicModelResult{
			Goal: "Cover recent window",
			Topics: []conversationTopicModelTopic{{
				ID:           assistantwire.ConversationTopicID(fmt.Sprintf("recent-%d", last.Seq)),
				Title:        fmt.Sprintf("Recent topic at %d", last.Seq),
				Status:       "needs_action",
				SourceItemID: assistantwire.ConversationItemID(last.ItemID),
			}},
		}, nil
	}

	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}

	runtime.mu.Lock()
	afterCursors := append([]int(nil), runtime.after...)
	runtime.mu.Unlock()
	wantStart := totalItems - conversationTopicInitialWindowSeqs
	if len(afterCursors) == 0 || afterCursors[0] != wantStart {
		t.Fatalf("cold-start forward cursors = %v, want first cursor %d (recent window instead of 0)", afterCursors, wantStart)
	}
	snap, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Board.Freshness != "fresh" || snap.Board.CoveredThroughSeq != totalItems || snap.Board.CoveredThroughItemID != fmt.Sprintf("long-%d", totalItems) {
		t.Fatalf("long conversation cold-start board = %+v", snap.Board)
	}
	var sentInput conversationTopicModelInput
	if err := json.Unmarshal([]byte(model.LastRequest().Messages[0].Content), &sentInput); err != nil {
		t.Fatal(err)
	}
	if len(sentInput.New) == 0 || sentInput.New[0].Seq != wantStart+1 {
		t.Fatalf("first model material seq = %d, want %d", sentInput.New[0].Seq, wantStart+1)
	}
}

// TestConversationTopicsRestoreAtCapIsRejected locks the HTTP contract for the restore-cap guard: with 30 live
// topics plus a tombstone, PATCH deleted:false on the tombstone is refused with the same 409
// conversation_topics_limit mapping as the add path, the board and tombstone are unchanged, and an ordinary
// PATCH of an already-live topic at the cap still succeeds.
func TestConversationTopicsRestoreAtCapIsRejected(t *testing.T) {
	s, _, d, _, _ := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	now := conversationTopicTestAt

	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}

	// Seed a full 30-live board of automatic topics.
	seedTopics := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
	for i := range seedTopics {
		seedTopics[i] = db.AssistantConversationTopicRow{
			LogicalConversationID: resolved.key.LogicalConversationID,
			ID:                    fmt.Sprintf("seed-%02d", i),
			Title:                 fmt.Sprintf("Seed topic %02d", i),
			Status:                "needs_action",
			SourceItemID:          "item-1",
			UpdatedAt:             now.Add(time.Duration(i) * time.Second),
		}
	}
	seedBoard := db.AssistantConversationTopicBoardRow{
		LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID:             resolved.key.MachineID,
		Space:                 resolved.key.Space,
		Goal:                  "Track long conversation",
		CoveredThroughItemID:  "item-1",
		CoveredThroughSeq:     1,
		History:               resolved.logical.History,
		Epoch:                 resolved.logical.Epoch,
		ProjectionVersion:     resolved.logical.ProjectionVersion,
		Freshness:             "fresh",
		UpdatedAt:             now,
	}
	snap, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, 0, seedBoard, seedTopics)
	if err != nil {
		t.Fatal(err)
	}
	versionAtSeed := snap.Board.Version

	// Owner deletes seed-01: 29 live plus one tombstone; the delete PATCH is the normal owner path.
	if w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/seed-01",
		fmt.Sprintf(`{"expected_version":%d,"deleted":true}`, versionAtSeed)); w.Code != http.StatusOK {
		t.Fatalf("owner delete seed-01: %d %s", w.Code, w.Body)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	versionAfterDelete := snap.Board.Version

	// An owner add refills the freed slot: 30 live again, seed-01 still a tombstone.
	if w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items",
		fmt.Sprintf(`{"expected_version":%d,"id":"owner-refill","title":"Owner refill","status":"needs_action"}`, versionAfterDelete)); w.Code != http.StatusOK {
		t.Fatalf("owner refill add: %d %s", w.Code, w.Body)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Board.Version != versionAfterDelete+1 {
		t.Fatalf("refill add version = %d, want %d", snap.Board.Version, versionAfterDelete+1)
	}
	versionAtCap := snap.Board.Version
	liveAtCap := 0
	for _, row := range snap.Topics {
		if row.DeletedAt == nil {
			liveAtCap++
		}
	}
	if liveAtCap != db.AssistantConversationTopicsMost {
		t.Fatalf("fixture live count = %d, want %d", liveAtCap, db.AssistantConversationTopicsMost)
	}

	// Restoring the tombstone at the cap must be refused with the established limit mapping (409 + code).
	w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/seed-01",
		fmt.Sprintf(`{"expected_version":%d,"deleted":false}`, versionAtCap))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "conversation_topics_limit") {
		t.Fatalf("restore at cap = %d %s, want 409 conversation_topics_limit", w.Code, w.Body)
	}

	// The refusal wrote nothing: version unchanged, seed-01 stays a tombstone, board still has 30 live.
	after, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if after.Board.Version != versionAtCap {
		t.Fatalf("refused restore changed version %d -> %d", versionAtCap, after.Board.Version)
	}
	byID := map[string]db.AssistantConversationTopicRow{}
	liveAfter := 0
	for _, row := range after.Topics {
		byID[row.ID] = row
		if row.DeletedAt == nil {
			liveAfter++
		}
	}
	if liveAfter != db.AssistantConversationTopicsMost {
		t.Fatalf("after refused restore live=%d, want %d", liveAfter, db.AssistantConversationTopicsMost)
	}
	if byID["seed-01"].DeletedAt == nil {
		t.Fatal("refused restore revived seed-01")
	}

	// An ordinary title PATCH of an already-live topic at the cap is not a restore and must succeed.
	w = conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/seed-02",
		fmt.Sprintf(`{"expected_version":%d,"title":"Seed 02 edited at cap"}`, versionAtCap))
	if w.Code != http.StatusOK {
		t.Fatalf("ordinary patch of live seed-02 at cap: %d %s", w.Code, w.Body)
	}
	var read assistantwire.ConversationTopicsRead
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, topic := range read.Board.Topics {
		if topic.ID == "seed-02" {
			found = true
			if topic.Title != "Seed 02 edited at cap" {
				t.Fatalf("live edit title = %q", topic.Title)
			}
		}
	}
	if !found {
		t.Fatalf("seed-02 missing from patch response: %+v", read.Board.Topics)
	}
}

func TestConversationTopicsFullBoardEchoedOverCapAdvancesInPostgres(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	now := conversationTopicTestAt

	runtime.items = []proto.Item{
		{ID: "item-1", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: "Initial batch"},
	}
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}

	// Seed 30 live topics (8 automatic resolved + 22 automatic needs_action).
	seedTopics := make([]db.AssistantConversationTopicRow, db.AssistantConversationTopicsMost)
	for i := range seedTopics {
		row := db.AssistantConversationTopicRow{
			LogicalConversationID: resolved.key.LogicalConversationID,
			ID:                    fmt.Sprintf("seed-%02d", i),
			Title:                 fmt.Sprintf("Seed topic %02d", i),
			Status:                "needs_action",
			SourceItemID:          "item-1",
			UpdatedAt:             now.Add(time.Duration(i) * time.Second),
		}
		if i < 8 {
			row.Status = "resolved"
			row.Resolution = fmt.Sprintf("Resolved #%d.", i)
		}
		seedTopics[i] = row
	}
	seedBoard := db.AssistantConversationTopicBoardRow{
		LogicalConversationID: resolved.key.LogicalConversationID,
		MachineID:             resolved.key.MachineID,
		Space:                 resolved.key.Space,
		Goal:                  "Track long conversation",
		CoveredThroughItemID:  "item-1",
		CoveredThroughSeq:     1,
		History:               resolved.logical.History,
		Epoch:                 resolved.logical.Epoch,
		ProjectionVersion:     resolved.logical.ProjectionVersion,
		Freshness:             "fresh",
		UpdatedAt:             now,
	}
	snap, err := d.ApplyAssistantConversationTopicsAutomatic(ctx, resolved.key, 0, seedBoard, seedTopics)
	if err != nil {
		t.Fatal(err)
	}

	// Owner overrides seed-00 (oldest resolved — must never be evicted), deletes seed-01 (tombstone), and adds one owner refill so live count is 30 again plus 1 tombstone.
	if w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/seed-00",
		fmt.Sprintf(`{"expected_version":%d,"title":"Owner pinned resolved","status":"resolved","resolution":"Owner confirmed."}`, snap.Board.Version)); w.Code != http.StatusOK {
		t.Fatalf("owner patch seed-00: %d %s", w.Code, w.Body)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/seed-01",
		fmt.Sprintf(`{"expected_version":%d,"deleted":true}`, snap.Board.Version)); w.Code != http.StatusOK {
		t.Fatalf("owner delete seed-01: %d %s", w.Code, w.Body)
	}
	snap, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items",
		fmt.Sprintf(`{"expected_version":%d,"id":"owner-refill","title":"Owner refill","status":"needs_action"}`, snap.Board.Version)); w.Code != http.StatusOK {
		t.Fatalf("owner refill add: %d %s", w.Code, w.Body)
	}

	// Append new history and have the model echo ALL 30 current live topics (updating one) plus 3 brand-new topics (33 total > 30).
	runtime.mu.Lock()
	runtime.items = append(runtime.items,
		proto.Item{ID: "item-2", Seq: 2, TS: now.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "New work item 2"},
		proto.Item{ID: "item-3", Seq: 3, TS: now.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "New work item 3"},
	)
	runtime.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})

	model.fn = func(req ai.Request) (conversationTopicModelResult, error) {
		var in conversationTopicModelInput
		if err := json.Unmarshal([]byte(req.Messages[0].Content), &in); err != nil {
			return conversationTopicModelResult{}, err
		}
		topics := make([]conversationTopicModelTopic, 0, len(in.Current)+3)
		for _, cur := range in.Current {
			if cur.ID == "seed-10" {
				cur.Title = "Updated seed topic 10"
			}
			topics = append(topics, cur)
		}
		topics = append(topics,
			conversationTopicModelTopic{ID: "fresh-1", Title: "Follow up on item 2", Status: "needs_action", SourceItemID: "m1"},
			conversationTopicModelTopic{ID: "fresh-2", Title: "Follow up on item 3a", Status: "needs_action", SourceItemID: "m2"},
			conversationTopicModelTopic{ID: "fresh-3", Title: "Follow up on item 3b", Status: "needs_action", SourceItemID: "m2"},
		)
		return conversationTopicModelResult{Goal: "Track long conversation", Topics: topics}, nil
	}

	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	after, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	if after.Board.Freshness != "fresh" || after.Board.LastError != "" || after.Board.CoveredThroughSeq != 3 || after.Board.CoveredThroughItemID != "item-3" {
		t.Fatalf("full-board echoed over-cap proposal stalled: %+v", after.Board)
	}
	byID := map[string]db.AssistantConversationTopicRow{}
	liveCount, tombstones := 0, 0
	for _, row := range after.Topics {
		byID[row.ID] = row
		if row.DeletedAt != nil {
			tombstones++
		} else {
			liveCount++
		}
	}
	if liveCount != db.AssistantConversationTopicsMost || tombstones != 1 {
		t.Fatalf("live=%d tombstones=%d, want 30 and 1", liveCount, tombstones)
	}
	for _, evicted := range []string{"seed-02", "seed-03", "seed-04"} {
		if _, exists := byID[evicted]; exists {
			t.Fatalf("oldest automatic resolved %s should have been evicted", evicted)
		}
	}
	if !byID["seed-00"].UserOverride || byID["seed-00"].Title != "Owner pinned resolved" {
		t.Fatalf("owner override seed-00 altered: %+v", byID["seed-00"])
	}
	if !byID["owner-refill"].UserOverride {
		t.Fatalf("owner override owner-refill missing or altered: %+v", byID["owner-refill"])
	}
	if byID["seed-01"].DeletedAt == nil {
		t.Fatalf("owner tombstone seed-01 lost: %+v", byID["seed-01"])
	}
	if byID["seed-10"].Title != "Updated seed topic 10" {
		t.Fatalf("updated seed-10 lost edit: %+v", byID["seed-10"])
	}
	for _, added := range []string{"fresh-1", "fresh-2", "fresh-3"} {
		if _, exists := byID[added]; !exists {
			t.Fatalf("new topic %s missing after eviction", added)
		}
	}
}

func TestConversationTopicsAllUserOverridesLimitBackoffAndOwnerRecovery(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	now := conversationTopicTestAt
	s.conversationTopicWorkers.now = func() time.Time { return now }

	runtime.items = []proto.Item{
		{ID: "item-1", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: "Initial batch"},
	}
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}

	// Owner fills all 30 live slots with user_override=true topics.
	for i := range db.AssistantConversationTopicsMost {
		w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items",
			fmt.Sprintf(`{"expected_version":%d,"id":"owner-%02d","title":"Owner topic %02d","status":"resolved","resolution":"Owner pinned."}`, i, i, i))
		if w.Code != http.StatusOK {
			t.Fatalf("seed owner-%02d: %d %s", i, w.Code, w.Body)
		}
	}

	// New history arrives and the model proposes 1 new topic against 30 user_override rows -> ErrAssistantConversationTopicLimit.
	runtime.mu.Lock()
	runtime.items = append(runtime.items,
		proto.Item{ID: "item-2", Seq: 2, TS: now.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "New decision"},
	)
	runtime.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 101})

	model.fn = func(req ai.Request) (conversationTopicModelResult, error) {
		var in conversationTopicModelInput
		if err := json.Unmarshal([]byte(req.Messages[0].Content), &in); err != nil {
			return conversationTopicModelResult{}, err
		}
		last := in.New[len(in.New)-1]
		return conversationTopicModelResult{
			Goal: "Pinned board",
			Topics: []conversationTopicModelTopic{{
				ID:           "auto-overflow",
				Title:        "Overflow automatic topic",
				Status:       "needs_action",
				SourceItemID: assistantwire.ConversationItemID(last.ItemID),
			}},
		}, nil
	}

	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 1 {
		t.Fatalf("calls = %d, want 1", model.Calls())
	}
	snap, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snap.Board.Freshness != "error" || snap.Board.LastError != string(assistantwire.ConversationTopicReconcileFailed) {
		t.Fatalf("pinned limit board = %+v, %v", snap, err)
	}

	// Deterministic limit failure jumps straight to conversationTopicErrorBackoffMax (15m), not 30s.
	now = now.Add(5 * time.Minute)
	if err := s.organizeConversationTopics(ctx, resolved); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 1 {
		t.Fatalf("pinned limit backoff did not hold past 30s (at 5m): calls = %d", model.Calls())
	}

	// Incoming messages and generation changes do not burn model calls while all 30 live slots remain user_override.
	runtime.mu.Lock()
	runtime.items = append(runtime.items,
		proto.Item{ID: "item-3", Seq: 3, TS: now.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "Another turn"},
	)
	runtime.history = "h2-pinned"
	runtime.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 102})
	if err := d.ObserveConversationSource(ctx, "server", "side-chat", "h2-pinned"); err != nil {
		t.Fatal(err)
	}
	s.conversationTopicsItems("server", json.RawMessage(`{"session_id":"side-chat"}`))
	snapStillError, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snapStillError.Board.Freshness != "error" || snapStillError.Board.LastError != string(assistantwire.ConversationTopicReconcileFailed) {
		t.Fatalf("session.items cleared pinned limit error prematurely: %+v, %v", snapStillError, err)
	}
	resolved2, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.organizeConversationTopics(ctx, resolved2); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 1 {
		t.Fatalf("pinned limit backoff did not hold across new items/generation: calls = %d", model.Calls())
	}

	// Manual force refresh wakes immediately even during pinned-limit backoff.
	if _, err := s.organizeConversationTopicsWithOptions(ctx, resolved2, true); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 2 {
		t.Fatalf("manual force refresh did not wake during pinned-limit backoff: calls = %d", model.Calls())
	}

	// Owner deletes one user_override topic to free a live slot -> backoff clears immediately and organization succeeds.
	snapBeforeDelete, err := d.AssistantConversationTopics(ctx, resolved2.key)
	if err != nil {
		t.Fatal(err)
	}
	if w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/owner-00",
		fmt.Sprintf(`{"expected_version":%d,"deleted":true}`, snapBeforeDelete.Board.Version)); w.Code != http.StatusOK {
		t.Fatalf("owner delete owner-00: %d %s", w.Code, w.Body)
	}
	if err := s.organizeConversationTopics(ctx, resolved2); err != nil {
		t.Fatal(err)
	}
	if model.Calls() != 3 {
		t.Fatalf("owner deletion did not clear pinned-limit backoff immediately: calls = %d", model.Calls())
	}
	recovered, err := d.AssistantConversationTopics(ctx, resolved2.key)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Board.Freshness != "fresh" || recovered.Board.LastError != "" || recovered.Board.CoveredThroughSeq != 3 {
		t.Fatalf("board did not recover after owner freed a slot: %+v", recovered.Board)
	}
	liveAfter, tombstonesAfter := 0, 0
	hasAuto := false
	for _, row := range recovered.Topics {
		if row.DeletedAt != nil {
			tombstonesAfter++
		} else {
			liveAfter++
		}
		if row.ID == "auto-overflow" {
			hasAuto = true
		}
	}
	if liveAfter != db.AssistantConversationTopicsMost || tombstonesAfter != 1 || !hasAuto {
		t.Fatalf("recovered topics live=%d tombstones=%d hasAuto=%v", liveAfter, tombstonesAfter, hasAuto)
	}
}
