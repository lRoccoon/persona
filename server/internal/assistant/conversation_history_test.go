//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyHistoryTestSession = "agy-11111111-2222-4333-8444-555555555555"

func TestDurableHistoryDefaultOnAssistantScopeAndOfflineRestart(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	if s.historyDB(t.Context()) == nil {
		t.Fatal("missing setting must enable database-first history")
	}
	s.historySweep(t.Context(), database) // no UI watch or subscription
	stats, err := database.ConversationHistoryStats(t.Context())
	if err != nil || stats.Conversations != 3 || stats.Items != 18 {
		t.Fatalf("assistant scope %+v %v", stats, err)
	}
	if h, err := database.ConversationHistory(t.Context(), "server", "coding-agent"); err != nil || h != nil {
		t.Fatalf("coding Agent enrolled: %+v %v", h, err)
	}
	rt.mu.Lock()
	rt.offline = true
	reads := rt.reads
	rt.mu.Unlock()
	for _, sid := range []string{"main-chat", "lead-chat", "side-chat"} {
		p := readHistory(t, s, sid, map[string]any{"turns": 2, "lazy_images": true})
		if len(p.Items) != 4 || p.Items[0].ID != "u2" || p.Items[2].ID != "u3" {
			t.Fatalf("recent rounds/dedup: %+v", p)
		}
		var h mainHandoff
		if err := s.call(t.Context(), "server", DeviceAssistantHandoff, map[string]any{"session_id": sid}, &h); err != nil || h.Summary != "source engine compaction" || len(h.Recent) != 6 {
			t.Fatalf("offline handoff %+v %v", h, err)
		}
	}
	rt.mu.Lock()
	after := rt.reads
	rt.mu.Unlock()
	if after != reads {
		t.Fatalf("covered history queried offline runtime: %d -> %d", reads, after)
	}
	restarted := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return database }, Logf: testLogf(t)}))
	p := readHistory(t, restarted, "main-chat", map[string]any{"limit": 100, "lazy_images": true})
	if len(p.Items) != 6 || p.HasMore == nil || *p.HasMore || p.Partial {
		t.Fatalf("restart history %+v", p)
	}
}

func TestInlineViewSourceReadBypassesDurableHistory(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	ctx := t.Context()
	const sid = "side-chat"
	if err := s.historySync(ctx, database, "server", proto.Session{SessionID: sid, Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	// Native export can replace a provisional item ID without changing the session revision.
	rt.mu.Lock()
	rt.items[len(rt.items)-1].ID = "exported#0"
	rt.mu.Unlock()
	params := map[string]any{"session_id": sid, "turns": 1, "lazy_images": true}
	for _, tt := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{name: "normal read", ctx: ctx, want: "a3"},
		{name: "inline view source read", ctx: context.WithValue(ctx, histguard.InlineViewSourceKey{}, true), want: "exported#0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var page historyPage
			if err := s.call(tt.ctx, "server", DeviceSessionItems, params, &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != 2 || page.Items[1].ID != tt.want {
				t.Fatalf("read returned %+v, want last item %q", page.Items, tt.want)
			}
		})
	}
}

func TestDurableHistoryIncrementalGenerationAndRollback(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	c := proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.items = append(rt.items, proto.Item{ID: "a4", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "new words"})
	rt.mu.Unlock()
	c.Rev = 200
	f.setSessions("server", c)
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	cursor := append([]int(nil), rt.after...)
	rt.mu.Unlock()
	if fmt.Sprint(cursor) != "[0 6 6]" {
		t.Fatalf("not incremental: %v", cursor)
	}
	if p := readHistory(t, s, "main-chat", map[string]any{"after_seq": 6, "lazy_images": true}); len(p.Items) != 1 || p.Items[0].ID != "a4" {
		t.Fatalf("catch-up %+v", p)
	}
	if r := request(s, "PUT", "/api/v1/assistant/history", `{"enabled":false}`); r.Code != 200 {
		t.Fatalf("rollback %d %s", r.Code, r.Body.String())
	}
	if s.historyDB(t.Context()) != nil {
		t.Fatal("rollback did not disable reads/sync")
	}
	rt.mu.Lock()
	rt.history = "h2"
	rt.items = []proto.Item{{ID: "replacement", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "rewound"}}
	rt.mu.Unlock()
	if p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true}); len(p.Items) != 1 || p.Items[0].ID != "replacement" {
		t.Fatalf("rollback runtime path %+v", p)
	}
	if r := request(s, "PUT", "/api/v1/assistant/history", `{"enabled":true}`); r.Code != 200 {
		t.Fatal(r.Code)
	}
	c.Rev = 50
	f.setSessions("server", c)
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h.History != "h2" {
		t.Fatalf("re-enable generation %+v %v", h, err)
	}
	rt.mu.Lock()
	rt.offline = true
	rt.mu.Unlock()
	if p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true}); len(p.Items) != 1 || p.Items[0].ID != "replacement" {
		t.Fatalf("stale generation mixed %+v", p)
	}
}

func TestDurableHistoryLegacyTailCoverageAndIncompleteReferences(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.items[5].Text = strings.Repeat("x", 100000)
	rt.items[5].FullSize = 100000
	rt.mu.Unlock()
	p := readHistory(t, s, "side-chat", map[string]any{"turns": 1, "lazy_images": true})
	if len(p.Items) != 2 {
		t.Fatalf("legacy source %+v", p)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "side-chat")
	if err != nil || h == nil || logread.Covers(h.Coverage, 0, 6) {
		t.Fatalf("partial tail misrepresented %+v %v", h, err)
	}
	rt.mu.Lock()
	rt.offline = true
	rt.mu.Unlock()
	p = readHistory(t, s, "side-chat", map[string]any{"turns": 1, "lazy_images": true})
	if !p.Partial || p.HasMore == nil || !*p.HasMore || len(p.Items) != 2 || p.Items[1].Stored == nil || p.Items[1].Stored.Complete {
		t.Fatalf("missing incomplete/coverage metadata %+v", p)
	}
	for _, method := range []string{"session.item", DeviceSessionItems} {
		params := map[string]any{"session_id": "side-chat", "item_id": "a3", "strict_read": true}
		if err := s.call(t.Context(), "server", method, params, &map[string]any{}); err == nil {
			t.Fatalf("strict source read %s fabricated complete content", method)
		}
	}
	if err := s.call(t.Context(), "server", DeviceSessionItems, map[string]any{"session_id": "side-chat", "before_seq": 5, "lazy_images": true}, &historyPage{}); err == nil {
		t.Fatal("uncovered older page must not claim empty complete history")
	}
}

type failedHistoryStore struct{}

func (failedHistoryStore) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return nil, errors.New("fake database failure")
}

func TestDurableHistoryDatabaseFailureFallsBackToRuntime(t *testing.T) {
	_, f, database, rt := historyFixture(t)
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return overrideDB(database, failedHistoryStore{}) }, Logf: testLogf(t)}))
	p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true})
	if len(p.Items) != 6 {
		t.Fatalf("runtime fallback %+v", p)
	}
	rt.mu.Lock()
	reads := rt.reads
	rt.mu.Unlock()
	if reads == 0 {
		t.Fatal("database failure did not use runtime")
	}
}

func TestDurableHistoryHubNodeCallReadsDatabase(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	if err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.offline = true
	rt.mu.Unlock()
	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s
	p, _ := json.Marshal(devicewire.NodeCall{MachineID: "server", Method: DeviceSessionItems, Params: json.RawMessage(`{"session_id":"main-chat","lazy_images":true}`)})
	out, err := b.request(t.Context(), devicewire.MethodCall, p)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var page historyPage
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 6 {
		t.Fatalf("hub relay did not use durable history: %s %v", raw, err)
	}
}

type gatedHistoryStore struct {
	DB               *db.DB
	entered, release chan struct{}
}

func (st gatedHistoryStore) ConversationItems(ctx context.Context, machine, sid, history string, after, through, limit int, newest bool) ([]logwire.Item, error) {
	rows, err := st.DB.ConversationItems(ctx, machine, sid, history, after, through, limit, newest)
	close(st.entered)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-st.release:
	}
	return rows, err
}

func TestDurableHistoryDeletionDuringCachedReadDropsContent(t *testing.T) {
	s, f, database, _ := historyFixture(t)
	if err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "side-chat", Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	st := gatedHistoryStore{database, make(chan struct{}), make(chan struct{})}
	reader := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return overrideDB(st.DB, st) }, Logf: testLogf(t)}))
	type result struct {
		raw json.RawMessage
		err error
	}
	done := make(chan result, 1)
	go func() {
		raw, _, err := reader.historyCall(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"side-chat","lazy_images":true}`))
		done <- result{raw, err}
	}()
	select {
	case <-st.entered:
	case early := <-done:
		t.Fatalf("read ended before gate: %v", early.err)
	case <-time.After(5 * time.Second):
		t.Fatal("cached read did not reach gate")
	}
	if err := database.PutConversationDeletion(t.Context(), "server", "side-chat", json.RawMessage(`{"session_id":"side-chat"}`)); err != nil {
		t.Fatal(err)
	}
	close(st.release)
	got := <-done
	if got.err == nil || len(got.raw) != 0 {
		t.Fatalf("deleted content escaped cached read: %s %v", got.raw, got.err)
	}
}

func TestDurableHistoryUsesNormalizedContractAcrossEngines(t *testing.T) {
	s, _, database, _ := historyFixture(t)
	for _, engine := range []string{"claude", "codex", "pi", "omp", "dsh", "agy", "cursor", "traex", "opencode", "grok"} {
		c := proto.Session{SessionID: "engine-" + engine, Agent: engine, Assistant: true, Rev: 100}
		if err := s.historySync(t.Context(), database, "server", c); err != nil {
			t.Fatalf("%s: %v", engine, err)
		}
		h, err := database.ConversationHistory(t.Context(), "server", c.SessionID)
		if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 6 {
			t.Fatalf("%s normalized coverage %+v %v", engine, h, err)
		}
	}
}

func TestDurableHistorySameRevisionRewriteAndLateNotification(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	c := proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.history = "h2"
	rt.items = []proto.Item{{ID: "replaced", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "rewritten"}}
	rt.mu.Unlock()
	f.setSessions("server", c)
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"main-chat","history":"h2","items":[]}`))
	if p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true}); len(p.Items) != 1 || p.Items[0].ID != "replaced" {
		t.Fatalf("same-revision stale cache %+v", p)
	}
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"main-chat","history":"h1","items":[{"id":"old-event","seq":8}]}`))
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h.History != "h2" {
		t.Fatalf("late notification resurrected old generation %+v %v", h, err)
	}
	rows, err := database.ConversationItems(t.Context(), "server", "main-chat", "h2", 0, 100, 100, false)
	if err != nil || len(rows) != 1 || rows[0].Item.ID != "replaced" {
		t.Fatalf("late event was stored %+v %v", rows, err)
	}
}

// A source answers a cursor past its end (one from an earlier numbering of it) with that end, as the runtime SDK
// does. The durable history keeps the source's end: stored at the reader's cursor, the tail claimed lines the
// source never had.
func TestDurableHistoryKeepsTheSourceEndForACursorPastIt(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.sdkEnd = true
	rt.mu.Unlock()
	if p := readHistory(t, s, "main-chat", map[string]any{"after_seq": 0, "lazy_images": true}); len(p.Items) != 6 {
		t.Fatalf("first read %+v", p)
	}
	if p := readHistory(t, s, "main-chat", map[string]any{"after_seq": 9, "lazy_images": true}); len(p.Items) != 0 || intValue(p.ToSeq) != 6 {
		t.Fatalf("read past the end %+v", p)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 6 || fmt.Sprint(h.Coverage) != "[{0 6}]" {
		t.Fatalf("stored end %+v %v", h, err)
	}
}

func TestDurableHistoryDoesNotHydrateFromAnotherGeneration(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	f.setSessions("server", proto.Session{SessionID: agyHistoryTestSession, Assistant: true, Rev: 100})
	rt.mu.Lock()
	rt.items[5].Text = "preview"
	rt.items[5].FullSize = 100
	rt.mu.Unlock()
	f.answerNode("session.item", func(_ string, _ json.RawMessage) (any, error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		rt.history = "h2"
		rt.items = []proto.Item{{ID: "replacement", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "current generation"}}
		return proto.Item{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "wrong generation hydration"}, nil
	})
	c := proto.Session{SessionID: agyHistoryTestSession, Assistant: true, Rev: 100}
	if err := s.historySync(t.Context(), database, "server", c); !errors.Is(err, db.ErrConversationHistoryChanged) {
		t.Fatalf("mixed-generation hydration accepted: %v", err)
	}
	if h, err := database.ConversationHistory(t.Context(), "server", c.SessionID); err != nil || h != nil {
		t.Fatalf("invalid hydrated page was committed %+v %v", h, err)
	}
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	rows, err := database.ConversationItems(t.Context(), "server", c.SessionID, "h2", 0, 100, 100, false)
	if err != nil || len(rows) != 1 || rows[0].Item.ID != "replacement" {
		t.Fatalf("retry mixed source generations %+v %v", rows, err)
	}
}

func TestDurableHistoryBacksOffUnsupportedSourcesUntilNewActivity(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.history = ""
	rt.mu.Unlock()
	s.historySweep(t.Context(), database)
	rt.mu.Lock()
	first := rt.reads
	rt.mu.Unlock()
	s.historySweep(t.Context(), database)
	rt.mu.Lock()
	second := rt.reads
	rt.history = "h1"
	rt.mu.Unlock()
	if first != 3 || second != first {
		t.Fatalf("legacy source polled repeatedly: %d -> %d", first, second)
	}
	s.NodeEvent("server", "sessions.revs", json.RawMessage(`{"revs":{"main-chat":100}}`))
	s.historySweep(t.Context(), database)
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h == nil || h.History != "h1" {
		t.Fatalf("new activity did not release source backoff %+v %v", h, err)
	}
}

func TestDurableHistoryObservationLockContentionDoesNotBackOff(t *testing.T) {
	active := placeholderSegment("main-segment", 0, "server", "main-chat", "", "active")
	active.SourceHistory = "h1"
	st := newLogicalHistoryMemStore(db.LogicalConversation{
		MachineID: "server", SessionID: "main-chat", Epoch: 1, History: "h1",
		Segments: []logwire.Segment{active},
	})
	observations, revisionErr := 0, db.ErrConversationSwitchBusy
	st.observe = func() error { observations++; return revisionErr }
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: func(string, ...any) {}}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat" })
	f.known["main-chat"] = true
	rt := &historyRuntime{history: "h1", items: []proto.Item{{ID: "a1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "answer"}}}
	f.answerNode(DeviceSessionItems, rt.page)
	f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"summary": "summary"}, nil
	})
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	durablehistory.UseClock(s.durableHistory(), func() time.Time { return now })

	s.historySweep(t.Context(), st)
	if observations != 1 {
		t.Fatalf("fixture did not reach revision observation: %d calls", observations)
	}
	if backedOff := durablehistory.Retrying(s.durableHistory(), "server", "main-chat"); backedOff {
		t.Fatal("transient observation lock contention installed a retry backoff")
	}

	// Once contention clears, the ordinary next sweep retries the observation.
	revisionErr = nil
	s.historySweep(t.Context(), st)
	if observations != 2 {
		t.Fatalf("contention suppressed the next normal observation: %d calls", observations)
	}
}

func TestDurableHistoryMissingGenerationKeepsLegacyRuntimeFallback(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.history = ""
	rt.mu.Unlock()
	if page := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true}); len(page.Items) != 6 {
		t.Fatalf("legacy runtime fallback %+v", page)
	}
	if h, err := database.ConversationHistory(t.Context(), "server", "main-chat"); err != nil || h != nil {
		t.Fatalf("invented coverage without source identity %+v %v", h, err)
	}
}

func TestDurableHistorySummaryReadCannotCrossARewrite(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	f.setSessions("server", proto.Session{SessionID: agyHistoryTestSession, Assistant: true, Rev: 100})
	f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		rt.history = "h2"
		rt.items = []proto.Item{{ID: "replacement", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "new generation"}}
		return map[string]any{"summary": "summary after the rewrite"}, nil
	})
	err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: agyHistoryTestSession, Assistant: true, Rev: 100})
	if !errors.Is(err, db.ErrConversationHistoryChanged) {
		t.Fatalf("cross-generation summary accepted: %v", err)
	}
	h, err := database.ConversationHistory(t.Context(), "server", agyHistoryTestSession)
	if err != nil || h == nil || h.History != "h1" || h.SummaryKnown || h.Summary != "" {
		t.Fatalf("summary leaked across generation %+v %v", h, err)
	}
}

func TestDurableHistoryKeepsLatestNarrationAndUnfoldedCatchup(t *testing.T) {
	s, _, _, rt := historyFixture(t)
	rt.mu.Lock()
	rt.items = []proto.Item{
		{ID: "question", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check progress"},
		{ID: "thinking", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "checking"},
		{ID: "tool", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-1", ToolName: "Read"},
		{ID: "result", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1", Text: "result"},
		{ID: "narration", Seq: 5, Role: "assistant", Kind: proto.KindText, Narration: true, Text: "current progress"},
	}
	rt.mu.Unlock()
	for range 2 {
		p := readHistory(t, s, "side-chat", map[string]any{"fold_work": true, "lazy_images": true})
		if len(p.Items) < 2 || p.Items[len(p.Items)-1].ID != "narration" {
			t.Fatalf("latest commentary disappeared %+v", p.Items)
		}
	}
	p := readHistory(t, s, "side-chat", map[string]any{"after_seq": 0, "fold_work": true, "lazy_images": true})
	if len(p.Items) != 5 || p.HasMore != nil {
		t.Fatalf("catch-up folded or made an older-page claim %+v", p)
	}
}

func TestDurableHistoryPagingRetainsSourceLimits(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.items = nil
	for seq := 1; seq <= 200; seq++ {
		role := "assistant"
		if seq%2 == 1 {
			role = "user"
		}
		rt.items = append(rt.items, proto.Item{ID: fmt.Sprintf("i%d", seq), Seq: seq, Role: role, Kind: proto.KindText, Text: "words"})
	}
	rt.mu.Unlock()
	if err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true})
	if len(p.Items) != 80 || p.Items[0].Seq != 121 || p.HasMore == nil || !*p.HasMore {
		t.Fatalf("default latest-page contract %+v", p)
	}
	p = readHistory(t, s, "main-chat", map[string]any{"turns": 50, "lazy_images": true})
	if len(p.Items) != 20 || p.Items[0].Seq != 181 {
		t.Fatalf("turn cap changed %+v", p)
	}
	p = readHistory(t, s, "main-chat", map[string]any{"after_seq": 0, "lazy_images": true})
	if len(p.Items) != 200 || p.MoreAfter || p.HasMore != nil {
		t.Fatalf("catch-up cursor contract %+v", p)
	}
}

func TestDurableHistoryPartialTailFillsLargerOnlineWindow(t *testing.T) {
	for _, params := range []map[string]any{
		{"turns": 3, "lazy_images": true},
		{"limit": 80, "lazy_images": true},
	} {
		t.Run(fmt.Sprint(params), func(t *testing.T) {
			s, _, _, rt := historyFixture(t)
			if p := readHistory(t, s, "side-chat", map[string]any{"turns": 1, "lazy_images": true}); len(p.Items) != 2 {
				t.Fatalf("seed tail %+v", p)
			}
			rt.mu.Lock()
			before := rt.reads
			rt.mu.Unlock()
			p := readHistory(t, s, "side-chat", params)
			rt.mu.Lock()
			after := rt.reads
			rt.mu.Unlock()
			if len(p.Items) != 6 || p.Items[0].ID != "u1" || after <= before {
				t.Fatalf("partial cache hid available source: %+v, reads %d -> %d", p, before, after)
			}
		})
	}
}

func TestDurableHistoryPartialHandoffPrefersSourceAndMarksOfflineFallback(t *testing.T) {
	s, _, _, rt := historyFixture(t)
	readHistory(t, s, "side-chat", map[string]any{"turns": 1, "lazy_images": true})
	var handoff mainHandoff
	params := map[string]any{"session_id": "side-chat"}
	if err := s.call(t.Context(), "server", DeviceAssistantHandoff, params, &handoff); err != nil || handoff.Summary != "source engine compaction" {
		t.Fatalf("partial cache hid source handoff: %+v %v", handoff, err)
	}
	rt.mu.Lock()
	rt.offline = true
	rt.mu.Unlock()
	handoff = mainHandoff{}
	if err := s.call(t.Context(), "server", DeviceAssistantHandoff, params, &handoff); err != nil || !handoff.Partial || len(handoff.Recent) != 2 {
		t.Fatalf("partial offline handoff misrepresented: %+v %v", handoff, err)
	}
}

func TestConversationHistoryOfflineIdleProbeBackoff(t *testing.T) {
	st := newMemHistoryStore()
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat"; cfg.Leaders = []string{"lead-chat"} })
	for _, id := range []string{"main-chat", "lead-chat", "side-chat"} {
		f.known[id] = true
	}
	rt := &historyRuntime{history: "h1", items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question one"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer one"},
		{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "question two"},
		{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "answer two"},
		{ID: "u3", Seq: 5, Role: "user", Kind: proto.KindText, Text: "question three"},
		{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "answer three"},
	}}
	f.answerNode(DeviceSessionItems, rt.page)
	f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"summary": "compacted summary"}, nil
	})

	now := time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)
	durablehistory.UseClock(s.durableHistory(), func() time.Time { return now })

	offlineSess := proto.Session{SessionID: "side-chat", Assistant: true, Status: proto.StatusOffline, Rev: 100}
	activeSess := proto.Session{SessionID: "main-chat", Assistant: true, Status: proto.StatusIdle, Rev: 100}
	partialSess := proto.Session{SessionID: "lead-chat", Assistant: true, Status: proto.StatusOffline, Rev: 100}
	f.setSessions("server", offlineSess, activeSess)

	reads := func() int {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return rt.reads
	}

	// Initial sweep covers both conversations and records their first probe time.
	s.historySweep(t.Context(), st)
	afterInitial := reads()
	if afterInitial == 0 {
		t.Fatal("initial sweep did not probe sessions")
	}

	// Between 30s and 10m: fully covered idle offline conversation skips redundant forced probe,
	// while an active conversation still re-probes at 30s.
	now = now.Add(45 * time.Second)
	beforeOffline := reads()
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got != beforeOffline {
		t.Fatalf("idle covered offline session re-probed after 45s: reads %d -> %d", beforeOffline, got)
	}
	if err := s.historySync(t.Context(), st, "server", activeSess); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got <= beforeOffline {
		t.Fatalf("active session did not re-probe after 45s: reads %d -> %d", beforeOffline, got)
	}

	// Just under 10m: still skips forced probe for idle covered offline session.
	now = now.Add(9*time.Minute + 14*time.Second) // 9m59s since initial probe
	beforeNearLimit := reads()
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got != beforeNearLimit {
		t.Fatalf("idle covered offline session re-probed before 10m: reads %d -> %d", beforeNearLimit, got)
	}

	// Once 10m elapses, the periodic verification probe runs again.
	now = now.Add(2 * time.Second) // 10m01s since initial probe
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	afterPeriodic := reads()
	if afterPeriodic <= beforeNearLimit {
		t.Fatalf("idle covered offline session did not re-probe after 10m: reads %d -> %d", beforeNearLimit, afterPeriodic)
	}

	// Within the next 10m window, a revision change still syncs immediately.
	now = now.Add(2 * time.Minute)
	rt.mu.Lock()
	rt.items = append(rt.items, proto.Item{ID: "a4", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "appended"})
	rt.mu.Unlock()
	offlineSess.Rev = 101
	f.setSessions("server", offlineSess, activeSess)
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	afterRevBump := reads()
	if afterRevBump <= afterPeriodic {
		t.Fatalf("offline session revision change did not sync immediately: reads %d -> %d", afterPeriodic, afterRevBump)
	}
	h, err := st.ConversationHistory(t.Context(), "server", offlineSess.SessionID)
	if err != nil || h == nil || h.Revision != 101 || h.TailSeq == nil || *h.TailSeq != 7 {
		t.Fatalf("revision change not persisted: %+v %v", h, err)
	}

	// Within the 10m window, an explicit session signal still triggers immediate sync.
	now = now.Add(time.Minute)
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"side-chat","history":"h1","items":[]}`))
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	afterSignal := reads()
	if afterSignal <= afterRevBump {
		t.Fatalf("explicit signal did not sync offline session immediately: reads %d -> %d", afterRevBump, afterSignal)
	}

	// An offline session whose durable coverage is still partial must sync immediately
	// even if probed recently.
	f.setSessions("server", offlineSess, activeSess, partialSess)
	readHistory(t, s, partialSess.SessionID, map[string]any{"turns": 1, "lazy_images": true})
	partialBefore, err := st.ConversationHistory(t.Context(), "server", partialSess.SessionID)
	if err != nil || partialBefore == nil || partialBefore.TailSeq == nil || logread.Covers(partialBefore.Coverage, 0, *partialBefore.TailSeq) {
		t.Fatalf("expected partial coverage seed, got %+v %v", partialBefore, err)
	}
	durablehistory.MarkProbed(s.durableHistory(), "server", partialSess.SessionID, now.Add(-2*time.Minute))
	beforePartial := reads()
	if err := s.historySync(t.Context(), st, "server", partialSess); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got <= beforePartial {
		t.Fatalf("uncovered offline session did not sync immediately: reads %d -> %d", beforePartial, got)
	}
	partialAfter, err := st.ConversationHistory(t.Context(), "server", partialSess.SessionID)
	if err != nil || partialAfter == nil || partialAfter.TailSeq == nil || !logread.Covers(partialAfter.Coverage, 0, *partialAfter.TailSeq) {
		t.Fatalf("uncovered offline session was not fully backfilled: %+v %v", partialAfter, err)
	}
}

type deadlineHistoryStore struct {
	mu    sync.Mutex
	pages []db.ConversationPage
}

func (m *deadlineHistoryStore) ConversationHistory(ctx context.Context, _, _ string) (*db.ConversationHistory, error) {
	return nil, ctx.Err()
}

func (m *deadlineHistoryStore) PutConversationPage(ctx context.Context, page db.ConversationPage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pages = append(m.pages, page)
	return nil
}

func (m *deadlineHistoryStore) ConversationItems(ctx context.Context, _, _, _ string, _, _, _ int, _ bool) ([]logwire.Item, error) {
	return nil, ctx.Err()
}

func (m *deadlineHistoryStore) ConversationItem(ctx context.Context, _, _, _, _ string) (*logwire.Item, error) {
	return nil, ctx.Err()
}

func (m *deadlineHistoryStore) PutConversationSummary(ctx context.Context, _, _, _ string, _ int64, _ string) error {
	return ctx.Err()
}

func (m *deadlineHistoryStore) ConversationHistoryStats(ctx context.Context) (db.ConversationHistoryStats, error) {
	return db.ConversationHistoryStats{}, ctx.Err()
}

func TestHistoryRememberPersistsWhenCallerContextNearlyExpired(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	s := New(Options{
		Hub: &hubOver{Hub: f, deviceCall: func(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
			if p.Method == "session.item" {
				select {
				case <-time.After(40 * time.Millisecond):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return f.DeviceCall(ctx, p)
		}},
		Logf: func(string, ...any) {},
	})
	st := &deadlineHistoryStore{}

	fullText := strings.Repeat("recovered-full-item-", 20)

	f.answerNode("session.item", func(_ string, _ json.RawMessage) (any, error) {
		return proto.Item{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: fullText}, nil
	})
	f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{}, "history": "h1", "from_seq": 1, "to_seq": 1}, nil
	})

	fromSeq, toSeq := 0, 1
	page := historyPage{
		Items: []proto.Item{
			{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "truncated", FullSize: len(fullText)},
		},
		History: "h1",
		FromSeq: &fromSeq,
		ToSeq:   &toSeq,
	}

	// Simulate an HTTP request context with only 10ms left after a slow session.items call.
	callerCtx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	if err := s.durableHistory().Remember(callerCtx, st, "server", "main-chat", nil, historyParams{SessionID: "main-chat"}, page, 7); err != nil {
		t.Fatalf("Remember failed under short caller deadline: %v", err)
	}
	if !errors.Is(callerCtx.Err(), context.DeadlineExceeded) {
		t.Fatalf("expected caller context to have expired during the 40ms upgrade, got %v", callerCtx.Err())
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.pages) != 1 || len(st.pages[0].Items) != 1 {
		t.Fatalf("expected 1 persisted page with 1 item, got %+v", st.pages)
	}
	if got := st.pages[0].Items[0]; got.ID != "i1" || got.Text != fullText {
		t.Fatalf("expected upgraded full item to be persisted, got %+v", got)
	}
}

func TestHistoryRememberHonorsServiceShutdown(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	st := &deadlineHistoryStore{}

	runCtx, cancelRun := context.WithCancel(t.Context())
	cancelRun()
	s.running.Store(&runCtx)

	fromSeq, toSeq := 0, 1
	page := historyPage{
		Items:   []proto.Item{{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "ok"}},
		History: "h1",
		FromSeq: &fromSeq,
		ToSeq:   &toSeq,
	}
	err := s.durableHistory().Remember(t.Context(), st, "server", "main-chat", nil, historyParams{SessionID: "main-chat"}, page, 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled when service runCtx is canceled, got %v", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.pages) != 0 {
		t.Fatalf("expected no page persisted after service shutdown, got %d", len(st.pages))
	}
}

func TestHistoryPageOmitsFromSeqOnNewestAndBeforePages(t *testing.T) {
	st := newMemHistoryStore()
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat" })
	f.known["main-chat"] = true
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		return nil, fmt.Errorf("unexpected live fallback read: %s", raw)
	})

	err := st.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 6, Tail: true,
		Items: []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "q1"},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "a1"},
			{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "q2"},
			{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "a2"},
			{ID: "u3", Seq: 5, Role: "user", Kind: proto.KindText, Text: "q3"},
			{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "a3"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	newest := readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true})
	if newest.FromSeq != nil {
		t.Fatalf("newest page must omit from_seq, got %d", *newest.FromSeq)
	}
	if newest.ToSeq == nil || *newest.ToSeq != 6 || newest.HasMore == nil || !*newest.HasMore || len(newest.Items) != 4 {
		t.Fatalf("unexpected newest page: %+v", newest)
	}

	older := readHistory(t, s, "main-chat", map[string]any{"before_seq": 3, "limit": 80, "lazy_images": true})
	if older.FromSeq != nil {
		t.Fatalf("before_seq page must omit from_seq, got %d", *older.FromSeq)
	}
	if older.ToSeq == nil || *older.ToSeq != 2 || older.HasMore == nil || *older.HasMore || len(older.Items) != 2 {
		t.Fatalf("unexpected older page: %+v", older)
	}

	catchUp := readHistory(t, s, "main-chat", map[string]any{"after_seq": 2, "lazy_images": true})
	if catchUp.FromSeq == nil || *catchUp.FromSeq != 2 || catchUp.ToSeq == nil || *catchUp.ToSeq != 6 || catchUp.HasMore != nil || len(catchUp.Items) != 4 {
		t.Fatalf("unexpected after_seq page: %+v", catchUp)
	}

	foldRange := readHistory(t, s, "main-chat", map[string]any{"from_seq": 2, "through_seq": 4, "lazy_images": true})
	if foldRange.FromSeq == nil || *foldRange.FromSeq != 1 || foldRange.ToSeq == nil || *foldRange.ToSeq != 4 || foldRange.HasMore != nil {
		t.Fatalf("unexpected through_seq page: %+v", foldRange)
	}
}

func TestDurableHistoryOnlineSourceFailureRejectsStaleOrDirtyFallback(t *testing.T) {
	seedStore := func(t *testing.T, st *memHistoryStore, fromSeq, throughSeq int, revision int64, history string) {
		t.Helper()
		items := make([]proto.Item, 0, throughSeq-fromSeq)
		for seq := fromSeq + 1; seq <= throughSeq; seq++ {
			role := "assistant"
			if seq%2 == 1 {
				role = "user"
			}
			items = append(items, proto.Item{ID: fmt.Sprintf("%s-%d", history, seq), Seq: seq, Role: role, Kind: proto.KindText, Text: fmt.Sprintf("msg %d", seq)})
		}
		if err := st.PutConversationPage(t.Context(), db.ConversationPage{
			MachineID: "server", SessionID: "main-chat", History: history, Revision: revision,
			FromSeq: fromSeq, ThroughSeq: throughSeq, Tail: true, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
	}

	setup := func(t *testing.T) (*Service, *fakeHub, *memHistoryStore) {
		t.Helper()
		st := newMemHistoryStore()
		f := newFakeHub().withMachine()
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat" })
		f.mu.Lock()
		f.known["main-chat"] = true
		f.mu.Unlock()
		return s, f, st
	}

	t.Run("online node timeout with stale revision returns RPC error and wakes sync", func(t *testing.T) {
		s, f, st := setup(t)
		seedStore(t, st, 0, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 250})
		rpcErr := errors.New("node rpc timed out")
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, rpcErr
		})

		raw, handled, err := s.historyCall(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"main-chat","turns":2,"lazy_images":true}`))
		if !handled || err == nil || len(raw) != 0 {
			t.Fatalf("expected RPC error instead of stale Postgres fallback: raw=%s handled=%v err=%v", raw, handled, err)
		}
		if wake := s.durableHistory().Wakes(); wake == nil || len(wake) == 0 {
			t.Fatal("expected stale fallback refusal to wake background history sync")
		}
	})

	t.Run("online node timeout with dirty history returns RPC error", func(t *testing.T) {
		s, f, st := setup(t)
		seedStore(t, st, 0, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
		s.historySignal("server", "session.items", json.RawMessage(`{"session_id":"main-chat"}`))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("node rpc timed out")
		})

		raw, handled, err := s.historyCall(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"main-chat","turns":2,"lazy_images":true}`))
		if !handled || err == nil || len(raw) != 0 {
			t.Fatalf("expected RPC error instead of dirty Postgres fallback: raw=%s handled=%v err=%v", raw, handled, err)
		}
	})

	t.Run("fresh durable page with a clipped item has complete coverage", func(t *testing.T) {
		s, f, st := setup(t)
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			t.Error("fresh durable page should not need a source read")
			return nil, errors.New("unexpected source read")
		})
		if err := st.PutConversationPage(t.Context(), db.ConversationPage{
			MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 100,
			FromSeq: 0, ThroughSeq: 2, Tail: true,
			Items: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question"},
				{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "clipped answer", FullSize: 100000},
			},
		}); err != nil {
			t.Fatal(err)
		}

		p := readHistory(t, s, "main-chat", map[string]any{"turns": 1, "lazy_images": true})
		if p.Partial || p.Fallback || len(p.Items) != 2 || p.Items[1].Stored == nil || p.Items[1].Stored.Complete || p.Items[1].FullSize != 100000 {
			t.Fatalf("expected complete coverage with an incomplete item: %+v", p)
		}
	})

	t.Run("online node timeout with fresh partial tail still degrades to partial durable page", func(t *testing.T) {
		s, f, st := setup(t)
		// Seed only partial tail coverage (seq 3..4, missing 0..2) at the exact live revision.
		seedStore(t, st, 2, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("runtime unavailable")
		})

		p := readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true})
		if !p.Partial || !p.Fallback || len(p.Items) != 2 || p.History != "h1" {
			t.Fatalf("fresh partial durable fallback failed: %+v", p)
		}
	})

	t.Run("offline machine still serves durable partial page even when revision lags or dirty", func(t *testing.T) {
		s, f, st := setup(t)
		seedStore(t, st, 0, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 250})
		s.historySignal("server", "session.items", json.RawMessage(`{"session_id":"main-chat"}`))
		f.mu.Lock()
		if f.down == nil {
			f.down = map[string]bool{}
		}
		f.down["server"] = true
		f.mu.Unlock()
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("machine offline")
		})

		p := readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true})
		if !p.Partial || !p.Fallback || len(p.Items) != 4 || p.History != "h1" {
			t.Fatalf("offline durable fallback failed: %+v", p)
		}
	})

	t.Run("concurrent historyCall and historySignal are race-free", func(t *testing.T) {
		s, f, st := setup(t)
		seedStore(t, st, 0, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 250})
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("node rpc timed out")
		})

		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 4 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				for range 8 {
					s.historySignal("server", "session.items", json.RawMessage(`{"session_id":"main-chat"}`))
				}
			}()
			go func() {
				defer wg.Done()
				<-start
				for range 8 {
					raw, handled, err := s.historyCall(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"main-chat","turns":2,"lazy_images":true}`))
					if !handled || err == nil || len(raw) != 0 {
						t.Errorf("concurrent stale fallback escaped: raw=%s handled=%v err=%v", raw, handled, err)
					}
				}
			}()
		}
		close(start)
		wg.Wait()
	})
}

// stalledItemsStore is a database whose item reads never finish on their own, as a query with a bad plan behaves:
// it answers only when its context ends, as Postgres cancels the statement then.
type stalledItemsStore struct {
	DB      *db.DB
	stalled atomic.Int32
}

func (st *stalledItemsStore) stall(ctx context.Context) error {
	st.stalled.Add(1)
	<-ctx.Done()
	return ctx.Err()
}
func (st *stalledItemsStore) ConversationItems(ctx context.Context, _, _, _ string, _, _, _ int, _ bool) ([]logwire.Item, error) {
	return nil, st.stall(ctx)
}
func (st *stalledItemsStore) ConversationNavigationIndex(ctx context.Context, _, _, _ string, _ int, _, _ bool, _, _ []string) (db.NavigationIndexResult, error) {
	return db.NavigationIndexResult{}, st.stall(ctx)
}

// A slow durable read must not spend the reader's whole deadline: it gives up at its own bound and the source
// answers with the time left. A logical conversation's /items used to wait out the hub's 29.5 s in a stalled
// conversation_items query and then reach the node with nothing left (result=deadline took=0s sent=false).
func TestDurableHistorySlowDatabaseReadFallsBackToSourceInTime(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	if err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	st := &stalledItemsStore{DB: database}
	reader := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return overrideDB(st.DB, st) }, Logf: testLogf(t)}))
	durablehistory.BoundDurableReads(reader.durableHistory(), 20*time.Millisecond)
	for _, read := range []struct {
		name   string
		params string
		check  func(json.RawMessage) error
	}{
		{"page", `{"session_id":"main-chat","lazy_images":true}`, func(raw json.RawMessage) error {
			var page historyPage
			if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 6 {
				return fmt.Errorf("source page %s: %v", raw, err)
			}
			return nil
		}},
		// The fake runtime answers any read with its page: what counts is that the source answered in time.
		{"user inputs", `{"session_id":"main-chat","user_inputs":true}`, func(raw json.RawMessage) error {
			if len(raw) == 0 || string(raw) == "null" {
				return errors.New("no answer from the source")
			}
			return nil
		}},
	} {
		rt.mu.Lock()
		before := rt.reads
		rt.mu.Unlock()
		// The reader's own deadline stands in for the hub's: the durable bound is far inside it.
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		var raw json.RawMessage
		err := reader.call(ctx, "server", DeviceSessionItems, json.RawMessage(read.params), &raw)
		ctxErr := ctx.Err()
		cancel()
		if err != nil || ctxErr != nil {
			t.Fatalf("%s: a stalled database read spent the reader's deadline: %v (reader %v)", read.name, err, ctxErr)
		}
		if err := read.check(raw); err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		rt.mu.Lock()
		after := rt.reads
		rt.mu.Unlock()
		if after == before {
			t.Fatalf("%s: answered without reading the source", read.name)
		}
	}
	if stalled := st.stalled.Load(); stalled < 2 {
		t.Fatalf("the durable path was not tried: %d stalled reads", stalled)
	}
}

func TestStaleExternalTruncatedToolResultBypassesCompleteCacheAndExposesFullSize(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	ctx := t.Context()
	notice := "The tool's output was truncated due to being too long. You can find the full output in a file at file:///tmp/brain/.system_generated/steps/5/output.txt.\n\nPreview..."
	fullOut := "FULL_HYDRATED_TOOL_OUTPUT_" + strings.Repeat("A", 12000)

	rt.mu.Lock()
	rt.items = []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "run"},
		{ID: "t1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "c1", ToolInput: json.RawMessage(`{"command":"ls"}`)},
		{ID: "tr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: notice},
	}
	rt.mu.Unlock()
	f.answerNode("session.item", func(_ string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.ItemID == "tr1" {
			return proto.Item{ID: "tr1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: fullOut}, nil
		}
		return nil, errors.New("not found")
	})

	// Seed a poisoned complete=true durable row from an older unpatched runtime.
	if err := database.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 3, Tail: true, Items: rt.items,
	}); err != nil {
		t.Fatal(err)
	}

	page := readHistory(t, s, "main-chat", map[string]any{"limit": 10, "lazy_images": true})
	var tr proto.Item
	for _, it := range page.Items {
		if it.ID == "tr1" {
			tr = it
			break
		}
	}
	if tr.FullSize == 0 || tr.Stored == nil || tr.Stored.Complete {
		t.Fatalf("stale external truncation row must expose full_size and stored.complete=false, got %+v", tr)
	}

	var got proto.Item
	if err := s.call(ctx, "server", "session.item", map[string]any{"session_id": "main-chat", "item_id": "tr1"}, &got); err != nil {
		t.Fatalf("session.item failed: %v", err)
	}
	if got.Text != fullOut || got.FullSize != 0 {
		t.Fatalf("session.item served stale notice instead of node output: len=%d full_size=%d", len(got.Text), got.FullSize)
	}
}

func TestHistoryGenerationProbeDoesNotReturnAnIncrementalPage(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: agyHistoryTestSession, Assistant: true, Rev: 100})
	s := New(Options{Hub: f, Logf: testLogf(t)})
	st := &deadlineHistoryStore{}
	f.answerNode("session.item", func(_ string, _ json.RawMessage) (any, error) {
		return proto.Item{ID: "first", Seq: 1, Text: "recovered full text"}, nil
	})

	var probeBytes, probes int
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		// Match the released runtime SDK: after_seq pages ignore limit and
		// return up to 500 rows. before_seq is exclusive and retains history.
		items := []proto.Item{}
		if p.After != nil {
			text := strings.Repeat("x", 17340)
			for i := 2; i <= 501; i++ {
				if i > *p.After {
					items = append(items, proto.Item{ID: fmt.Sprint(i), Seq: i, Kind: proto.KindText, Text: text})
				}
			}
		}
		out, err := json.Marshal(map[string]any{"items": items, "history": "h1", "to_seq": 501})
		probes++
		probeBytes += len(out)
		return json.RawMessage(out), err
	})

	end := 1
	page := historyPage{History: "h1", ToSeq: &end, Items: []proto.Item{{ID: "first", Seq: 1, Text: "preview", FullSize: 19}}}
	if err := s.durableHistory().Remember(t.Context(), st, "server", agyHistoryTestSession, nil, historyParams{}, page, 100); err != nil {
		t.Fatal(err)
	}
	t.Logf("generation probe: %d bytes in %d responses", probeBytes, probes)
	if probes != 1 || probeBytes > 4<<10 {
		t.Fatalf("generation probe used %d responses and %d bytes, want one response at most 4 KiB", probes, probeBytes)
	}
	if len(st.pages) != 1 || len(st.pages[0].Items) != 1 || st.pages[0].Items[0].Text != "recovered full text" {
		t.Fatalf("hydrated page was not persisted: %+v", st.pages)
	}
}

func TestAgyHistoryGenerationProbeKeepsLegacyFallback(t *testing.T) {
	for _, tc := range []struct {
		name      string
		beforeErr error
	}{
		{name: "missing token"},
		{name: "unsupported older page", beforeErr: errors.New("unsupported older page")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.setSessions("server", proto.Session{SessionID: agyHistoryTestSession, Assistant: true, Rev: 100})
			s := New(Options{Hub: f, Logf: testLogf(t)})
			var older, after int
			f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
				var p historyParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				if p.Before != nil && *p.Before == 1 {
					older++
					return map[string]any{"items": []proto.Item{}}, tc.beforeErr
				}
				if p.After != nil && *p.After == 7 && p.Limit == 1 && p.LazyImages {
					after++
					return map[string]any{"items": []proto.Item{}, "history": "replacement"}, nil
				}
				return nil, fmt.Errorf("unexpected probe: %s", raw)
			})
			generation, err := s.durableHistory().Generation(t.Context(), "server", agyHistoryTestSession, 7)
			if err != nil || generation != "replacement" || older != 1 || after != 1 {
				t.Fatalf("generation %q error %v, older %d after %d", generation, err, older, after)
			}
		})
	}
}

// An active conversation's durable copy is behind on every read. The reader gets the source's page as soon as it is
// read; storing it (here held up in a full-text upgrade, as a slow node holds it for seconds) happens after the answer.
func TestStaleHistoryReadAnswersBeforeStoring(t *testing.T) {
	gate := make(chan struct{})
	var upgrades atomic.Int64
	// The fake hub answers node calls under its own lock, so a slow node is held up in front of it.
	s, _, database, rt := historyFixtureWithHub(t, testLogf(t), func(inner Hub) Hub {
		return &hubOver{Hub: inner, deviceCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
			if call.Method != "session.item" {
				return inner.DeviceCall(ctx, call)
			}
			upgrades.Add(1)
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return json.Marshal(proto.Item{ID: "a4", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "the whole answer"})
		}}
	})
	s.historySweep(t.Context(), database)

	rt.mu.Lock()
	rt.items = append(rt.items, proto.Item{ID: "a4", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "cut", FullSize: 4096})
	rt.mu.Unlock()
	s.historySignal("server", "session.items", json.RawMessage(`{"session_id":"main-chat"}`)) // the durable copy is stale

	stored := make(chan error, 4)
	durablehistory.OnStored(s.durableHistory(), func(err error) { stored <- err })

	answered := make(chan historyPage, 1)
	go func() { answered <- readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true}) }()
	select {
	case page := <-answered:
		if n := len(page.Items); n == 0 || page.Items[n-1].ID != "a4" {
			t.Fatalf("stale read did not answer from the source: %+v", page.Items)
		}
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("the read waited for its page to be stored")
	}
	waitFor(t, "the upgrade", func() bool { return upgrades.Load() == 1 })

	// A second read while the first page is still being stored does not start another store.
	_ = readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true})
	if n := upgrades.Load(); n != 1 {
		t.Fatalf("%d upgrades with one store running, want 1", n)
	}

	close(gate)
	select {
	case err := <-stored:
		if err != nil {
			t.Fatalf("background store: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the page was never stored")
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h == nil {
		t.Fatalf("history: %+v %v", h, err)
	}
	row, err := database.ConversationItem(t.Context(), "server", "main-chat", h.History, "a4")
	if err != nil || row == nil || !row.Complete || row.Item.Text != "the whole answer" {
		t.Fatalf("stored row: %+v %v", row, err)
	}
	if persisting := durablehistory.Storing(s.durableHistory()); persisting != 0 {
		t.Fatalf("%d stores still marked running", persisting)
	}
}

// Readers asking for the same page at once share one source read; each still gets its own copy.
func TestHistorySharedReadReadsOnce(t *testing.T) {
	gate := make(chan struct{})
	var reads atomic.Int64
	s, _, _, _ := historyFixtureWithHub(t, testLogf(t), func(inner Hub) Hub {
		return &hubOver{Hub: inner, deviceCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
			if call.Method == DeviceSessionItems {
				reads.Add(1)
				select {
				case <-gate:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return inner.DeviceCall(ctx, call)
		}}
	})
	params := map[string]any{"session_id": "main-chat", "turns": 2, "lazy_images": true}
	var wg sync.WaitGroup
	pages := make([]historyPage, 4)
	errs := make([]error, 4)
	for i := range pages {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pages[i], errs[i] = s.historySharedRead(t.Context(), "server", params)
		}()
	}
	waitFor(t, "the first read", func() bool { return reads.Load() == 1 })
	waitFor(t, "every reader waiting for it", func() bool { return sharedReadersWaiting() == len(pages) })
	close(gate)
	wg.Wait()
	if n := reads.Load(); n != 1 {
		t.Fatalf("%d source reads for one page asked four times, want 1", n)
	}
	for i := range pages {
		if errs[i] != nil || len(pages[i].Items) != 4 {
			t.Fatalf("reader %d: %+v %v", i, pages[i], errs[i])
		}
	}
	pages[0].Items[0].Text = "changed by one reader"
	if pages[1].Items[0].Text == "changed by one reader" {
		t.Fatal("readers share one page's items")
	}
}

// sharedReadersWaiting counts the goroutines parked in historySharedRead's select, each waiting for the read in
// flight: once all of them are, none can start a read of its own. It reads the goroutine list, as pushesUnderWay does
// (docs/lessons/testing.md), instead of guessing with a fixed sleep how long the others take to join.
func sharedReadersWaiting() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	waiting := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "[select") && strings.Contains(g, ").historySharedRead(") {
			waiting++
		}
	}
	return waiting
}

func TestLogicalHighlightItemMetaProjectsFrozenSegment(t *testing.T) {
	const digest = "abcdef0123456789abcdef0123456789"
	const prefix = "segment:TwO:"
	end := 3
	conv := &db.LogicalConversation{Segments: []logwire.Segment{
		{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "first", State: "retired"},
		{ID: "TwO", Ordinal: 2, MachineID: "server", SessionID: "second", State: "retired", Offset: 10, FrozenEnd: &end},
	}}
	st := newMemHistoryStore()
	for sid, items := range map[string][]proto.Item{
		"first": {{ID: "line1#0", Role: "user", Kind: proto.KindText, Seq: 1, SourceFingerprint: digest}},
		"second": {
			{ID: "line1#0", Role: "user", Kind: proto.KindText, Seq: 1, SourceFingerprint: prefix + digest},
			{ID: "stable", Role: "user", Kind: proto.KindText, Seq: 2},
			{ID: "line3#0", Role: "user", Kind: proto.KindText, Seq: 3, SourceFingerprint: digest},
			{ID: "line4#0", Role: "user", Kind: proto.KindText, Seq: 4, SourceFingerprint: digest},
		},
	} {
		if err := st.PutConversationPage(t.Context(), db.ConversationPage{
			MachineID: "server", SessionID: sid, History: "history", Revision: 1, ThroughSeq: len(items), Tail: true, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
	}
	inputs := []proto.UserInputPosition{{ID: "line1#0"}, {ID: prefix + "line1#0"}, {ID: prefix + "stable"}, {ID: prefix + "line3#0"}, {ID: prefix + "line4#0"}}
	got := new(Service).loadLogicalHighlightItemMeta(t.Context(), st, conv, inputs, nil)
	if len(got) != 4 || got["line1#0"].SourceFingerprint != digest || got[prefix+"line1#0"].SourceFingerprint != prefix+digest ||
		got[prefix+"stable"].Seq != 12 || got[prefix+"stable"].SourceFingerprint != "" ||
		got[prefix+"line3#0"].Seq != 13 || got[prefix+"line3#0"].SourceFingerprint != prefix+digest {
		t.Fatalf("incorrect projected highlight metadata or visible range: %+v", got)
	}
}
