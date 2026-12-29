//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTimelineHighlightsSettingsLifecycle(t *testing.T) {
	s, f, _ := briefService(t, "Track timeline highlights")

	put := func(manager, role, body string, status int) string {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", manager, role, body)
		if w.Code != status {
			t.Fatalf("PUT %s (manager=%q role=%q): got %d, want %d: %s", body, manager, role, w.Code, status, w.Body.String())
		}
		return w.Body.String()
	}

	// Default is false.
	w, state := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || state.TimelineHighlights {
		t.Fatalf("GET default: code=%d timeline_highlights=%t", w.Code, state.TimelineHighlights)
	}

	// Cross-manager and read-only role are rejected with 403; missing manager target returns 400.
	put("another", "full", `{"timeline_highlights":true}`, http.StatusForbidden)
	put("", "full", `{"timeline_highlights":true}`, http.StatusBadRequest)
	put(s.managerIdentity(), "read", `{"timeline_highlights":true}`, http.StatusForbidden)

	// Enable with matching optimistic lock.
	f.events = nil
	put(s.managerIdentity(), "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`, http.StatusOK)
	w, state = permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || !state.TimelineHighlights {
		t.Fatalf("GET after enable: code=%d timeline_highlights=%t", w.Code, state.TimelineHighlights)
	}
	if !slices.Contains(f.events, string(assistantwire.SettingsChangedEventType)) {
		t.Fatalf("expected %s broadcast on timeline_highlights toggle, got %+v", assistantwire.SettingsChangedEventType, f.events)
	}

	// Stale expected_timeline_highlights returns 409 configuration_conflict without changing state.
	conflictBody := put(s.managerIdentity(), "full", `{"timeline_highlights":false,"expected_timeline_highlights":false}`, http.StatusConflict)
	var errResp struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(conflictBody), &errResp); err != nil || errResp.Code != "configuration_conflict" {
		t.Fatalf("unexpected conflict response: %s", conflictBody)
	}

	// Lossless rollback to false with matching optimistic lock.
	put(s.managerIdentity(), "full", `{"timeline_highlights":false,"expected_timeline_highlights":true}`, http.StatusOK)
	w, state = permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || state.TimelineHighlights {
		t.Fatalf("GET after rollback: code=%d timeline_highlights=%t", w.Code, state.TimelineHighlights)
	}
}

func TestTimelineHighlightsPersistsForSelectedManager(t *testing.T) {
	st := &memStore{}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, st)
	s.id = "example-manager"

	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", s.id, "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`)
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}

	reloaded := newServiceOn(t, f, st)
	reloaded.id = s.id
	w, view := permissionSettingsRequest(t, reloaded, "GET", "/api/v1/assistant", s.id, "full", "")
	if w.Code != http.StatusOK || view.Manager != s.id || !view.TimelineHighlights {
		t.Fatalf("lost manager preference on reload: code=%d manager=%q timeline_highlights=%t", w.Code, view.Manager, view.TimelineHighlights)
	}
}

type highlightRichStore struct {
	*memHistoryStore
	interactions []db.InteractionRecord
	feed         []db.FeedRow
	plans        []db.TaskPlanRow

	judgeMu   sync.Mutex
	judgments map[string]db.TimelineTurnJudgment // key: machine\x00session\x00history\x00item
}

func judgeStoreKey(m wireids.MachineID, s wireids.SessionID, h string, id proto.UserInputItemID) string {
	return string(m) + "\x00" + string(s) + "\x00" + h + "\x00" + string(id)
}

func (m *highlightRichStore) TimelineTurnJudgments(_ context.Context, machine wireids.MachineID, session wireids.SessionID, history string) (map[proto.UserInputItemID]db.TimelineTurnJudgment, error) {
	m.judgeMu.Lock()
	defer m.judgeMu.Unlock()
	out := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	for _, r := range m.judgments {
		if r.MachineID == machine && r.SessionID == session && r.History == history {
			copyRow := r
			copyRow.Marks = slices.Clone(r.Marks)
			out[r.ItemID] = copyRow
		}
	}
	return out, nil
}

func (m *highlightRichStore) UpsertTimelineTurnJudgments(_ context.Context, rows []db.TimelineTurnJudgment) error {
	m.judgeMu.Lock()
	defer m.judgeMu.Unlock()
	if m.judgments == nil {
		m.judgments = map[string]db.TimelineTurnJudgment{}
	}
	for _, r := range rows {
		copyRow := r
		copyRow.Marks = slices.Clone(r.Marks)
		m.judgments[judgeStoreKey(r.MachineID, r.SessionID, r.History, r.ItemID)] = copyRow
	}
	return nil
}

func (m *highlightRichStore) PruneTimelineTurnJudgments(_ context.Context, cutoff time.Time) (int64, error) {
	m.judgeMu.Lock()
	defer m.judgeMu.Unlock()
	var n int64
	for k, r := range m.judgments {
		if r.JudgedAt.Before(cutoff) {
			delete(m.judgments, k)
			n++
		}
	}
	return n, nil
}

func (m *highlightRichStore) Interactions(_ context.Context, machine, session string, _ int) ([]db.InteractionRecord, error) {
	var out []db.InteractionRecord
	for _, r := range m.interactions {
		if r.Interaction.MachineID == machine && r.Interaction.SessionID == session {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *highlightRichStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	var out []db.FeedRow
	for _, r := range m.feed {
		if r.Conversation == conversation {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *highlightRichStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	var out []db.TaskPlanRow
	for _, p := range m.plans {
		if p.Conversation == conversation {
			out = append(out, p)
		}
	}
	return out, nil
}

func TestTimelineHighlightsBusOverlayDurableAndOldNodeCompat(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	s := newServiceOn(t, f, rich)

	// Populate durable conversation items across 4 turns:
	// Turn 1 (t0): ordinary user question whose ASSISTANT reply a1#0 is starred.
	// Turn 2 (t0+10m): user question with a resolved historical interaction and a feed report.
	// Turn 3 (t0+20m): user question with a remembered (Always-allow) interaction (must NOT mark decision)
	//                  and a withdrawn interaction (must NOT mark decision), plus an open TaskPlan (must mark needs_you).
	// Turn 4 (t0+30m): visible supervision round with active pending ask_user card (tool_use_id=call_sup_live).
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Summarize Q4 metrics"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Revenue grew 22%.", SourceFingerprint: "0123456789abcdef0123456789abcdef"},
		{ID: "u2#0", Seq: 3, TS: t0.Add(10 * time.Minute), Role: "user", Kind: proto.KindText, Text: "Prepare release notes"},
		{ID: "a2#0", Seq: 4, TS: t0.Add(11 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Release notes drafted."},
		{ID: "u3#0", Seq: 5, TS: t0.Add(20 * time.Minute), Role: "user", Kind: proto.KindText, Text: "Plan migration"},
		{ID: "line4#0", Seq: 6, TS: t0.Add(21 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Migration plan ready.", SourceFingerprint: "deadbeefdeadbeefdeadbeefdeadbeef"},
		{ID: "sup#0", Seq: 7, TS: t0.Add(30 * time.Minute), Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Deploy check"}, Text: "Verify deploy"},
		{ID: "t_sup#0", Seq: 8, TS: t0.Add(31 * time.Minute), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_sup_live", ToolName: "mcp__persona__ask_user"},
	}
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 8, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}

	// Starred assistant reply a1#0 on turn 1.
	if err := rich.PutSetting(ctx, saved.StarredKey, map[string]any{
		"revision": 1,
		"stars": []saved.Star{
			{
				ID: "sm1",
				StarInput: saved.StarInput{
					StarSource: saved.StarSource{Machine: "server", Session: "main-chat", Item: "a1#0", Conversation: "assistant"},
					Role:       "assistant",
					Text:       "Revenue grew 22%.",
				},
			},
			// Positional ID without fingerprint or with mismatched fingerprint must be skipped.
			{
				ID: "sm_bad",
				StarInput: saved.StarInput{
					StarSource: saved.StarSource{Machine: "server", Session: "main-chat", Item: "line4#0", Conversation: "assistant"},
					Role:       "assistant",
					Text:       "Stale positional",
				},
			},
			{
				ID: "sm_mismatch",
				StarInput: saved.StarInput{
					StarSource: saved.StarSource{Machine: "server", Session: "main-chat", Item: "line4#0", Conversation: "assistant", SourceFingerprint: "00000000000000000000000000000000"},
					Role:       "assistant",
					Text:       "Mismatched positional",
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Historical interactions:
	// - Resolved IxQuestion on turn 2 -> decision.
	// - Resolved IxPermission on turn 1 (even non-remembered!) -> must NOT mark decision.
	// - Remembered IxPermission + withdrawn IxQuestion on turn 3 -> must NOT mark decision.
	allowPerm := true
	rich.interactions = []db.InteractionRecord{
		{
			Interaction: proto.Interaction{ID: "ix_hist_perm_allow", MachineID: "server", SessionID: "main-chat", Kind: proto.IxPermission, CreatedAt: t0.Add(30 * time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Allow: &allowPerm},
		},
		{
			Interaction: proto.Interaction{ID: "ix_hist_ok", MachineID: "server", SessionID: "main-chat", Kind: proto.IxQuestion, CreatedAt: t0.Add(10*time.Minute + 30*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Answers: map[string]string{"Confirm": "Yes"}},
		},
		{
			Interaction: proto.Interaction{ID: "ix_hist_remembered", MachineID: "server", SessionID: "main-chat", Kind: proto.IxPermission, CreatedAt: t0.Add(20*time.Minute + 15*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Remembered: true},
		},
		{
			Interaction: proto.Interaction{ID: "ix_hist_withdrawn", MachineID: "server", SessionID: "main-chat", Kind: proto.IxQuestion, CreatedAt: t0.Add(20*time.Minute + 30*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn},
		},
	}

	// Assistant feed items (plan dispatch, assistant-answered, report) must NOT produce decision or delivered.
	rich.feed = []db.FeedRow{
		{ID: "fd1", Conversation: "main-chat", At: t0.Add(11*time.Minute + 10*time.Second), Kind: "report"},
		{ID: "fd_plan", Conversation: "main-chat", At: t0.Add(30 * time.Second), Kind: "plan"},
		{ID: "fd_ans", Conversation: "main-chat", At: t0.Add(40 * time.Second), Kind: "answered", Body: json.RawMessage(`{"by":"assistant","question":"Branch?","answer":"main"}`)},
	}

	// Cached background model conclusion on turn 2.
	if err := rich.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{{
		MachineID:     "server",
		SessionID:     "main-chat",
		History:       "h1",
		ItemID:        "u2#0",
		Seq:           3,
		ContentHash:   "hash-u2",
		PromptVersion: views.TimelineImportancePromptVer,
		Marks:         []string{proto.MarkConclusion},
		Reason:        "Final release notes summary delivered.",
		JudgedAt:      t0.Add(12 * time.Minute),
	}}); err != nil {
		t.Fatal(err)
	}

	// Open TaskPlan on turn 3.
	rich.plans = []db.TaskPlanRow{
		{ID: "plan1", Conversation: "main-chat", State: "open", CreatedAt: t0.Add(20*time.Minute + 45*time.Second)},
	}

	// Live pending interaction on turn 4 (supervision ask_user) + a folded child card that must be ignored!
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_live_sup", MachineID: "server", SessionID: "main-chat", Kind: proto.IxQuestion,
		ToolName: "ask_user", ToolUseID: "call_sup_live", CreatedAt: t0.Add(31 * time.Minute),
	}})
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_folded_child", MachineID: "server", SessionID: "child-sub", Kind: proto.IxPermission,
		FoldedUnder: "main-chat", CreatedAt: t0.Add(time.Minute),
	}})

	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s

	// A. Request WITHOUT highlights=true: plain index, no marks, no non-user supervision turn.
	plainReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"main-chat","user_inputs":true,"meta_only":true}`),
	})
	plainOut, err := b.request(ctx, devicewire.MethodReadCall, plainReq)
	if err != nil {
		t.Fatalf("plain bus request failed: %v", err)
	}
	var plainIdx proto.UserInputIndex
	plainRaw, _ := json.Marshal(plainOut)
	if err := json.Unmarshal(plainRaw, &plainIdx); err != nil {
		t.Fatal(err)
	}
	wantPlain := []proto.UserInputPosition{{ID: "u1#0", Seq: 1}, {ID: "u2#0", Seq: 3}, {ID: "u3#0", Seq: 5}}
	if plainIdx.Total != 3 || !slices.EqualFunc(plainIdx.Inputs, wantPlain, proto.UserInputPosition.Equal) {
		t.Fatalf("plain index mismatch: got %+v, want %+v", plainIdx.Inputs, wantPlain)
	}

	// B. Request WITH highlights=true: durable DB + full manager overlay.
	hiReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"main-chat","user_inputs":true,"meta_only":true,"highlights":true}`),
	})
	hiOut, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("highlights bus request failed: %v", err)
	}
	var hiIdx proto.UserInputIndex
	hiRaw, _ := json.Marshal(hiOut)
	if err := json.Unmarshal(hiRaw, &hiIdx); err != nil {
		t.Fatal(err)
	}
	wantHi := []proto.UserInputPosition{
		{ID: "u1#0", Seq: 1, Marks: []string{proto.MarkStarred}},
		{ID: "u2#0", Seq: 3, Marks: []string{proto.MarkDecision, proto.MarkConclusion}},
		{ID: "u3#0", Seq: 5, Marks: []string{proto.MarkNeedsYou}},
		{ID: "sup#0", Seq: 7, Marks: []string{proto.MarkNeedsYou}, Origin: proto.OriginSupervision},
	}
	if hiIdx.Total != 4 || !slices.EqualFunc(hiIdx.Inputs, wantHi, proto.UserInputPosition.Equal) {
		gotJSON, _ := json.Marshal(hiIdx.Inputs)
		wantJSON, _ := json.Marshal(wantHi)
		t.Fatalf("highlights index mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}

	// C. Older-node compatibility & rolling-upgrade sanitization:
	// Simulate an un-upgraded Phase 1 node returning legacy error/interrupted/delivered/changed_files
	// plus an error-only scheduled_task non-user turn. Manager must strip all legacy noise marks,
	// clear changed_files, drop the now-unmarked non-user turn, and still overlay current marks.
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 101})
	oldNodeSeenParams := map[string]any{}
	oldNodeDevs := &timelineOldNodeDevices{
		reply: proto.UserInputIndex{
			History: "h1",
			Total:   4,
			Inputs: []proto.UserInputPosition{
				{ID: "u1#0", Seq: 1, Marks: []string{proto.MarkError, proto.MarkDelivered}, ChangedFiles: 3},
				{ID: "u2#0", Seq: 3, Marks: []string{proto.MarkInterrupted}},
				{ID: "u3#0", Seq: 5},
				{ID: "sched_old#0", Seq: 9, Marks: []string{proto.MarkError}, Origin: proto.OriginScheduledTask},
			},
		},
		onCall: func(raw json.RawMessage) {
			_ = json.Unmarshal(raw, &oldNodeSeenParams)
		},
	}
	bOld := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: oldNodeDevs})
	bOld.helloOnce.Do(func() { close(bOld.helloed) })
	bOld.svc = s

	// A supervisor pending_review todo on turn 2 waits for the supervisor, NOT the owner, so it must NOT mark needs_you.
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos["todo_pr"] = &Todo{
		ID: "todo_pr", Title: "Review patch", Origin: "main-chat",
		Supervision: &Supervision{State: reviewPending, UpdatedAt: t0.Add(11 * time.Minute)},
	}
	s.todos.mu.Unlock()

	oldOut, err := bOld.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("old-node highlights bus request failed: %v", err)
	}
	if oldNodeSeenParams["highlights"] != true {
		t.Fatalf("expected highlights=true forwarded to node, got %+v", oldNodeSeenParams)
	}
	var oldIdx proto.UserInputIndex
	oldRaw, _ := json.Marshal(oldOut)
	if err := json.Unmarshal(oldRaw, &oldIdx); err != nil {
		t.Fatal(err)
	}
	wantOld := []proto.UserInputPosition{
		{ID: "u1#0", Seq: 1, Marks: []string{proto.MarkStarred}},
		{ID: "u2#0", Seq: 3, Marks: []string{proto.MarkDecision, proto.MarkConclusion}},
		{ID: "u3#0", Seq: 5, Marks: []string{proto.MarkNeedsYou}},
	}
	if oldIdx.Total != 3 || !reflect.DeepEqual(oldIdx.Inputs, wantOld) {
		gotJSON, _ := json.Marshal(oldIdx.Inputs)
		wantJSON, _ := json.Marshal(wantOld)
		t.Fatalf("old-node overlaid index mismatch (total=%d):\ngot:  %s\nwant: %s", oldIdx.Total, gotJSON, wantJSON)
	}
}

type timelineOldNodeDevices struct {
	fakeDevices
	reply  proto.UserInputIndex
	onCall func(json.RawMessage)
}

func (d *timelineOldNodeDevices) Request(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method == devicewire.MethodCall || method == devicewire.MethodReadCall {
		var p devicewire.NodeCall
		_ = json.Unmarshal(params, &p)
		if d.onCall != nil {
			d.onCall(p.Params)
		}
		raw, err := json.Marshal(d.reply)
		return json.RawMessage(raw), true, err
	}
	return nil, false, nil
}

func TestTimelineHighlightsColdNonPersistedNodeStarSeqAndFixtures(t *testing.T) {
	ctx := t.Context()

	// 1. Verify all shared cross-client star-seq fixtures against OverlayTimelineHighlights
	// simulating an older cold node with zero durable rows in Postgres conversation_items.
	fixturePath := filepath.Join("..", "..", "..", "spec", "fixtures", "timeline-highlights", "star-seq-cases.json")
	rawFixture, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture %s: %v", fixturePath, err)
	}
	var doc struct {
		Version int `json:"version"`
		Cases   []struct {
			Name  string `json:"name"`
			Input struct {
				Inputs []proto.UserInputPosition `json:"inputs"`
				Stars  []saved.Star              `json:"stars"`
			} `json:"input"`
			Expected struct {
				Inputs []proto.UserInputPosition `json:"inputs"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(rawFixture, &doc); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	if len(doc.Cases) < 3 {
		t.Fatalf("expected at least 3 star-seq fixture cases, got %d", len(doc.Cases))
	}

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if len(tc.Input.Stars) == 0 {
				t.Fatal("fixture case has no stars")
			}
			machine := tc.Input.Stars[0].Machine
			session := tc.Input.Stars[0].Session

			rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
			f := newFakeHub().withMachine()
			s := newServiceOn(t, f, rich)
			if err := rich.PutSetting(ctx, saved.StarredKey, map[string]any{
				"revision": 1,
				"stars":    tc.Input.Stars,
			}); err != nil {
				t.Fatal(err)
			}

			oldNode := &timelineOldNodeDevices{
				reply: proto.UserInputIndex{
					History: "cold-h1",
					Total:   len(tc.Input.Inputs),
					Inputs:  tc.Input.Inputs,
				},
			}
			b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: oldNode})
			b.helloOnce.Do(func() { close(b.helloed) })
			b.svc = s

			req, _ := json.Marshal(devicewire.NodeCall{
				MachineID: machine,
				Method:    DeviceSessionItems,
				Params:    json.RawMessage(`{"session_id":"` + session + `","user_inputs":true,"meta_only":true,"highlights":true}`),
			})
			out, err := b.request(ctx, devicewire.MethodReadCall, req)
			if err != nil {
				t.Fatalf("bus request failed: %v", err)
			}
			var got proto.UserInputIndex
			rawOut, _ := json.Marshal(out)
			if err := json.Unmarshal(rawOut, &got); err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(got.Inputs, tc.Expected.Inputs, proto.UserInputPosition.Equal) {
				gotJSON, _ := json.Marshal(got.Inputs)
				wantJSON, _ := json.Marshal(tc.Expected.Inputs)
				t.Fatalf("cold star-seq overlay mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
			}
		})
	}

	// 2. Durable guardrails:
	// - A positional star with mismatched source_fingerprint MUST NOT fall back to star.Seq.
	// - A non-positional star absent from a fully persisted turn (rewound) MUST NOT falsely mark that turn.
	t.Run("durable_fingerprint_and_rewound_guardrails", func(t *testing.T) {
		rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
		f := newFakeHub().withMachine()
		f.setSessions("server", proto.Session{SessionID: "durable-chat", Assistant: true, Rev: 10})
		s := newServiceOn(t, f, rich)
		t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

		items := []proto.Item{
			{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "First turn"},
			{ID: "line2#0", Seq: 2, TS: t0.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Rewritten line", SourceFingerprint: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			{ID: "u2#0", Seq: 3, TS: t0.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "Second turn"},
			{ID: "a2#0", Seq: 4, TS: t0.Add(3 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Second reply"},
		}
		if err := rich.PutConversationPage(ctx, db.ConversationPage{
			MachineID: "server", SessionID: "durable-chat", History: "h-durable", Revision: 10,
			FromSeq: 0, ThroughSeq: 4, Tail: true, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
		if err := rich.PutSetting(ctx, saved.StarredKey, map[string]any{
			"revision": 1,
			"stars": []saved.Star{
				{
					ID: "sm_mismatch_with_seq",
					StarInput: saved.StarInput{
						StarSource: saved.StarSource{
							Machine: "server", Session: "durable-chat", Item: "line2#0",
							Conversation: "assistant", SourceFingerprint: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
						},
						Role: "assistant", Text: "Old line", Seq: 2,
					},
				},
				{
					ID: "sm_rewound_with_seq",
					StarInput: saved.StarInput{
						StarSource: saved.StarSource{
							Machine: "server", Session: "durable-chat", Item: "a1_rewound#0",
							Conversation: "assistant",
						},
						Role: "assistant", Text: "Rewound reply", Seq: 2,
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		rawIn, _ := json.Marshal(proto.UserInputIndex{
			History: "h-durable",
			Total:   2,
			Inputs:  []proto.UserInputPosition{{ID: "u1#0", Seq: 1}, {ID: "u2#0", Seq: 3}},
		})
		rawOut := s.viewsComp().OverlayTimelineHighlights(ctx, "server", "durable-chat", rawIn)
		var got proto.UserInputIndex
		if err := json.Unmarshal(rawOut, &got); err != nil {
			t.Fatal(err)
		}
		want := []proto.UserInputPosition{{ID: "u1#0", Seq: 1}, {ID: "u2#0", Seq: 3}}
		if !slices.EqualFunc(got.Inputs, want, proto.UserInputPosition.Equal) {
			gotJSON, _ := json.Marshal(got.Inputs)
			t.Fatalf("durable guardrails failed; expected no starred marks, got %s", gotJSON)
		}
	})
}

func TestTimelineHighlightsStrictDecisionAndNeedsYouRules(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "main-sup", Assistant: true, Rev: 200})
	s := newServiceOn(t, f, rich)
	s.mainPlansWait = false
	if err := rich.PutSetting(ctx, settingsKey, Settings{Main: "main-sup", MachineID: "server"}); err != nil {
		t.Fatal(err)
	}

	// 30 user turns so 10% cap = 3 (testing 3 valid owner decisions + 2 valid needs_you alongside all excluded signals).
	var items []proto.Item
	seq := 0
	for i := 1; i <= 30; i++ {
		ts := t0.Add(time.Duration(i*10) * time.Minute)
		seq++
		items = append(items, proto.Item{
			ID: fmt.Sprintf("u%d#0", i), Seq: seq, TS: ts, Role: "user", Kind: proto.KindText,
			Text: fmt.Sprintf("Turn %d user message", i),
		})
		switch i {
		case 2:
			// task_plan auto-dispatch: must NOT mark decision.
			seq++
			items = append(items, proto.Item{ID: "tp2#0", Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_tp2", ToolName: "mcp__persona__task_plan"})
			seq++
			items = append(items, proto.Item{ID: "tpr2#0", Seq: seq, TS: ts.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_tp2", Text: "Queued 1 task(s) for dispatch without asking (plan plan_auto)."})
		case 4:
			// AskUserQuestion answered by supervisor/assistant via hook (transcript looks normal, DB interaction has AnsweredBy="assistant"):
			// manager overlay must strip the transcript-emitted decision mark!
			seq++
			items = append(items, proto.Item{ID: "au4#0", Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_au4", ToolName: "AskUserQuestion"})
			seq++
			items = append(items, proto.Item{ID: "aur4#0", Seq: seq, TS: ts.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_au4", Text: `{"answers":{"Branch":"main"}}`})
		case 6:
			// ask_user answered by supervisor in transcript text: must NOT mark decision.
			seq++
			items = append(items, proto.Item{ID: "as6#0", Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_as6", ToolName: "mcp__persona__ask_user"})
			seq++
			items = append(items, proto.Item{ID: "asr6#0", Seq: seq, TS: ts.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_as6", Text: "The designated supervisor answered as the assistant:\n- Option → A\n"})
		case 8:
			// ask_user defaulted at deadline: must NOT mark decision.
			seq++
			items = append(items, proto.Item{ID: "ad8#0", Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_ad8", ToolName: "mcp__persona__ask_user"})
			seq++
			items = append(items, proto.Item{ID: "adr8#0", Seq: seq, TS: ts.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_ad8", Text: "Nobody answered by the deadline (09:30). You said this can be undone, so your recommended options were taken by default."})
		case 13:
			// AskUserQuestion answered directly by owner in computer terminal: transcript proves owner answer,
			// while phone card was dismissed with AnsweredByTerminal — must preserve transcript decision.
			seq++
			items = append(items, proto.Item{ID: "au13#0", Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_au13", ToolName: "AskUserQuestion"})
			seq++
			items = append(items, proto.Item{ID: "aur13#0", Seq: seq, TS: ts.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_au13", Text: `User has answered your questions: "Env"="Staging"`})
		case 18:
			// Live owner-facing ask_user card: MUST mark needs_you.
			seq++
			items = append(items, proto.Item{ID: "live18#0", Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_live_owner", ToolName: "mcp__persona__ask_user"})
		case 19:
			// Supervisor-held Delegating card: must NOT mark needs_you.
			seq++
			items = append(items, proto.Item{ID: "del19#0", Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_delegating", ToolName: "mcp__persona__ask_user"})
		case 20:
			// Internal decision_scope="internal" card: must NOT mark needs_you.
			seq++
			items = append(items, proto.Item{ID: "int20#0", Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_internal", ToolName: "mcp__persona__ask_user"})
		default:
			seq++
			items = append(items, proto.Item{ID: fmt.Sprintf("a%d#0", i), Seq: seq, TS: ts.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("Turn %d reply", i)})
		}
	}
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "main-sup", History: "h-strict", Revision: 200,
		FromSeq: 0, ThroughSeq: seq, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}

	// Historical interactions across turns:
	// - Turn 4: AnsweredByAssistant -> MUST NOT mark decision (and strips transcript decision).
	// - Turn 8: Expired + Late + AnsweredByDefault -> MUST NOT mark decision.
	// - Turn 10: Expired + Late + AnsweredBy="" (owner answered late on question to-do) -> MUST mark decision.
	// - Turn 12: Cancelled, DismissedInChat, AnsweredByTerminal (no transcript answer) -> MUST NOT mark decision.
	// - Turn 13: AnsweredByTerminal alongside transcript owner answer -> preserves transcript decision.
	// - Turn 14: Owner-answered IxQuestion -> MUST mark decision.
	rich.interactions = []db.InteractionRecord{
		{
			Interaction: proto.Interaction{ID: "ix_sup_4", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion, ToolUseID: "call_au4", CreatedAt: t0.Add(40*time.Minute + 5*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Answers: map[string]string{"Branch": "main"}, AnsweredBy: proto.AnsweredByAssistant, Reason: "Standing rule"},
		},
		{
			Interaction: proto.Interaction{ID: "ix_def_8", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion, CreatedAt: t0.Add(80*time.Minute + 5*time.Second)},
			Status:      "expired",
			Resolution:  &proto.Resolution{Answers: map[string]string{"Format": "PDF"}, AnsweredBy: proto.AnsweredByDefault, Late: true},
		},
		{
			Interaction: proto.Interaction{ID: "ix_late_owner_10", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion, CreatedAt: t0.Add(100*time.Minute + 5*time.Second)},
			Status:      "expired",
			Resolution:  &proto.Resolution{Answers: map[string]string{"Budget": "$500"}, Late: true},
		},
		{
			Interaction: proto.Interaction{ID: "ix_cancel_12", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion, CreatedAt: t0.Add(120*time.Minute + 5*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Cancel: true},
		},
		{
			Interaction: proto.Interaction{ID: "ix_inchat_12", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion, CreatedAt: t0.Add(120*time.Minute + 10*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Dismiss: true, Reason: proto.DismissedInChat},
		},
		{
			Interaction: proto.Interaction{ID: "ix_term_12", MachineID: "server", SessionID: "main-sup", Kind: proto.IxPlan, CreatedAt: t0.Add(120*time.Minute + 15*time.Second)},
			Status:      "dismissed",
			Resolution:  &proto.Resolution{Dismiss: true, AnsweredBy: proto.AnsweredByTerminal},
		},
		{
			Interaction: proto.Interaction{ID: "ix_term_13", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion, ToolUseID: "call_au13", CreatedAt: t0.Add(130*time.Minute + 5*time.Second)},
			Status:      "dismissed",
			Resolution:  &proto.Resolution{Dismiss: true, AnsweredBy: proto.AnsweredByTerminal},
		},
		{
			Interaction: proto.Interaction{ID: "ix_owner_14", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion, CreatedAt: t0.Add(140*time.Minute + 5*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Answers: map[string]string{"Deploy": "Canary first"}},
		},
	}

	// Plan & answered feeds on turns 2, 3, 5: must NEVER mark decision.
	rich.feed = []db.FeedRow{
		{ID: "f_plan2", Conversation: "main-sup", At: t0.Add(20*time.Minute + 10*time.Second), Kind: "plan"},
		{ID: "f_ans3", Conversation: "main-sup", At: t0.Add(30*time.Minute + 10*time.Second), Kind: "answered", Body: json.RawMessage(`{"by":"assistant"}`)},
		{ID: "f_ans5", Conversation: "main-sup", At: t0.Add(50*time.Minute + 10*time.Second), Kind: "answered", Body: json.RawMessage(`{"question":"Use Bash","answer":"Approved"}`)},
	}

	// Task plans:
	// - Turn 15: already auto-started (State="started") -> NOT needs_you, NOT decision.
	// - Turn 16: supervisor auto-start plan mid-admission (State="open", confirm_outbound=false, no owner gate) -> NOT needs_you.
	// - Turn 17: already has todo_id set -> NOT needs_you.
	// - Turn 24: leader-spawned worker plan (Parent != "") -> NOT needs_you.
	// - Turn 22: genuinely waiting on owner (State="open", owner_step="outward") -> MUST mark needs_you.
	noOutbound := false
	rich.plans = []db.TaskPlanRow{
		{
			ID: "plan_started_15", Conversation: "main-sup", State: planStarted,
			CreatedAt: t0.Add(150*time.Minute + 10*time.Second),
			Tasks:     marshalPlanTasks([]PlanTask{{Title: "Auto task", TodoID: "todo_15", ConfirmOutbound: &noOutbound}}),
		},
		{
			ID: "plan_autostart_mid_16", Conversation: "main-sup", State: planOpen,
			CreatedAt: t0.Add(160*time.Minute + 10*time.Second),
			Tasks:     marshalPlanTasks([]PlanTask{{Title: "Auto releasing", ConfirmOutbound: &noOutbound}}),
		},
		{
			ID: "plan_has_todo_17", Conversation: "main-sup", State: planOpen,
			CreatedAt: t0.Add(170*time.Minute + 10*time.Second),
			Tasks:     marshalPlanTasks([]PlanTask{{Title: "Already started", TodoID: "todo_17"}}),
		},
		{
			ID: "plan_worker_24", Conversation: "main-sup", State: planOpen,
			CreatedAt: t0.Add(240*time.Minute + 10*time.Second),
			Tasks:     marshalPlanTasks([]PlanTask{{Title: "Worker subtask", Parent: "todo_lead"}}),
		},
		{
			ID: "plan_owner_wait_22", Conversation: "main-sup", State: planOpen,
			CreatedAt: t0.Add(220*time.Minute + 10*time.Second),
			Tasks:     marshalPlanTasks([]PlanTask{{Title: "Send public announcement", OwnerStep: "outward", ConfirmOutbound: &noOutbound}}),
		},
	}

	// Supervisor pending_review to-do on turn 23: must NOT mark needs_you.
	s.todos.mu.Lock()
	s.todos.todos = map[string]*Todo{
		"todo_sup_review": {
			ID: "todo_sup_review", Title: "Verify PR", Origin: "main-sup",
			Supervision: &Supervision{State: reviewPending, UpdatedAt: t0.Add(230*time.Minute + 10*time.Second)},
		},
	}
	s.todos.mu.Unlock()

	// Pending interactions:
	// - Turn 18: live owner-facing ask_user -> MUST mark needs_you.
	// - Turn 19: Delegating=true (supervisor-held) -> must NOT mark needs_you.
	// - Turn 20: decision_scope="internal" -> must NOT mark needs_you.
	// - Turn 21: claimed=true (resolution already in flight) -> must NOT mark needs_you.
	// - Turn 25: MirrorOf != "" (display copy of another conversation's card) -> must NOT mark needs_you.
	// - Turn 26: route != nil (still climbing supervisor ladder) -> must NOT mark needs_you.
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_owner_live", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion,
		ToolName: "ask_user", ToolUseID: "call_live_owner",
		ToolInput: json.RawMessage(`{"why_owner":"priority"}`),
		CreatedAt: t0.Add(180*time.Minute + 5*time.Second),
	}})
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_delegating", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion,
		ToolName: "ask_user", ToolUseID: "call_delegating", Delegating: true,
		CreatedAt: t0.Add(190*time.Minute + 5*time.Second),
	}})
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_internal", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion,
		ToolName: "ask_user", ToolUseID: "call_internal",
		ToolInput: json.RawMessage(`{"decision_scope":"internal"}`),
		CreatedAt: t0.Add(200*time.Minute + 5*time.Second),
	}})
	pendCard(s, cardbooktest.Card{
		Claimed: true,
		Ix: proto.Interaction{
			ID: "ix_claimed", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion,
			ToolName: "ask_user", CreatedAt: t0.Add(210*time.Minute + 5*time.Second),
		},
	})
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_mirror", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion,
		MirrorOf: "ix_child_orig", CreatedAt: t0.Add(250*time.Minute + 5*time.Second),
	}})
	pendCard(s, cardbooktest.Card{
		Route: cardbooktest.HeldBy("", "", nil, nil, time.Time{}),
		Ix: proto.Interaction{
			ID: "ix_routed", MachineID: "server", SessionID: "main-sup", Kind: proto.IxQuestion,
			ToolName: "ask_user", CreatedAt: t0.Add(260*time.Minute + 5*time.Second),
		},
	})

	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s

	hiReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"main-sup","user_inputs":true,"meta_only":true,"highlights":true}`),
	})
	out, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("bus request failed: %v", err)
	}
	var idx proto.UserInputIndex
	rawOut, _ := json.Marshal(out)
	if err := json.Unmarshal(rawOut, &idx); err != nil {
		t.Fatal(err)
	}

	marksByID := map[string][]string{}
	for _, pos := range idx.Inputs {
		if len(pos.Marks) > 0 {
			marksByID[pos.ID] = pos.Marks
		}
	}
	wantMarks := map[string][]string{
		"u10#0": {proto.MarkDecision}, // late owner answer on expired question
		"u13#0": {proto.MarkDecision}, // terminal owner answer verified in transcript
		"u14#0": {proto.MarkDecision}, // direct owner answer on question card
		"u18#0": {proto.MarkNeedsYou}, // live owner-facing ask_user card
		"u22#0": {proto.MarkNeedsYou}, // open owner-waiting task plan (owner_step="outward")
	}
	if !reflect.DeepEqual(marksByID, wantMarks) {
		t.Fatalf("strict decision/needs_you marks mismatch:\ngot:  %v\nwant: %v", marksByID, wantMarks)
	}
}

func TestTimelineHighlightsDensityCap120TurnSupervisorFixture(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "sup-120", Assistant: true, Rev: 900})
	s := newServiceOn(t, f, rich)
	s.mainPlansWait = false
	if err := rich.PutSetting(ctx, settingsKey, Settings{Main: "sup-120", MachineID: "server"}); err != nil {
		t.Fatal(err)
	}

	const totalUserTurns = 120
	var items []proto.Item
	var feed []db.FeedRow
	var interactions []db.InteractionRecord
	var plans []db.TaskPlanRow
	var judgments []db.TimelineTurnJudgment
	var stars []saved.Star
	noOutbound := false

	seq := 0
	for i := 1; i <= totalUserTurns; i++ {
		ts := t0.Add(time.Duration(i*5) * time.Minute)
		uid := fmt.Sprintf("u%03d#0", i)
		aid := fmt.Sprintf("a%03d#0", i)
		seq++
		items = append(items, proto.Item{
			ID: uid, Seq: seq, TS: ts, Role: "user", Kind: proto.KindText,
			Text: fmt.Sprintf("Supervisor turn %d instruction", i),
		})
		// Every 3rd turn dispatches a task via task_plan + plan feed + auto-started TaskPlan (40 dispatches).
		if i%3 == 0 {
			callID := fmt.Sprintf("call_plan_%03d", i)
			seq++
			items = append(items, proto.Item{ID: fmt.Sprintf("tp%03d#0", i), Seq: seq, TS: ts.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: callID, ToolName: "mcp__persona__task_plan"})
			seq++
			items = append(items, proto.Item{ID: fmt.Sprintf("tpr%03d#0", i), Seq: seq, TS: ts.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: callID, Text: "Queued 1 task(s) for dispatch without asking."})
			feed = append(feed, db.FeedRow{ID: fmt.Sprintf("fp_%03d", i), Conversation: "sup-120", At: ts.Add(3 * time.Second), Kind: "plan"})
			plans = append(plans, db.TaskPlanRow{
				ID: fmt.Sprintf("plan_auto_%03d", i), Conversation: "sup-120", State: planStarted, CreatedAt: ts.Add(3 * time.Second),
				Tasks: marshalPlanTasks([]PlanTask{{Title: fmt.Sprintf("Task %d", i), TodoID: fmt.Sprintf("todo_%03d", i), ConfirmOutbound: &noOutbound}}),
			})
		}
		// Every 5th turn has a supervisor-answered card + answered feed (24 occurrences).
		if i%5 == 0 {
			callID := fmt.Sprintf("call_sup_%03d", i)
			seq++
			items = append(items, proto.Item{ID: fmt.Sprintf("sa%03d#0", i), Seq: seq, TS: ts.Add(4 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: callID, ToolName: "mcp__persona__ask_user"})
			seq++
			items = append(items, proto.Item{ID: fmt.Sprintf("sar%03d#0", i), Seq: seq, TS: ts.Add(5 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: callID, Text: "The designated supervisor answered as the assistant:\n- Proceed → Yes\n"})
			interactions = append(interactions, db.InteractionRecord{
				Interaction: proto.Interaction{ID: fmt.Sprintf("ix_sup_%03d", i), MachineID: "server", SessionID: "sup-120", Kind: proto.IxQuestion, ToolUseID: callID, CreatedAt: ts.Add(4 * time.Second)},
				Status:      "resolved",
				Resolution:  &proto.Resolution{Answers: map[string]string{"Proceed": "Yes"}, AnsweredBy: proto.AnsweredByAssistant},
			})
			feed = append(feed, db.FeedRow{ID: fmt.Sprintf("fa_%03d", i), Conversation: "sup-120", At: ts.Add(6 * time.Second), Kind: "answered", Body: json.RawMessage(`{"by":"assistant"}`)})
		}
		// Every 12th turn has a deadline-defaulted card (10 occurrences).
		if i%12 == 0 {
			interactions = append(interactions, db.InteractionRecord{
				Interaction: proto.Interaction{ID: fmt.Sprintf("ix_def_%03d", i), MachineID: "server", SessionID: "sup-120", Kind: proto.IxQuestion, CreatedAt: ts.Add(7 * time.Second)},
				Status:      "expired",
				Resolution:  &proto.Resolution{Answers: map[string]string{"Default": "Recommended"}, AnsweredBy: proto.AnsweredByDefault, Late: true},
			})
		}
		// Interleave task_review(needs_user) supervision wake-ups every 10th turn.
		if i%10 == 0 {
			seq++
			items = append(items, proto.Item{
				ID: fmt.Sprintf("sup_rev_%03d#0", i), Seq: seq, TS: ts.Add(20 * time.Second), Role: "user", Kind: proto.KindText,
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Review task"}, Text: "Supervision wake",
			})
			callID := fmt.Sprintf("call_rev_%03d", i)
			seq++
			items = append(items, proto.Item{ID: fmt.Sprintf("tr%03d#0", i), Seq: seq, TS: ts.Add(21 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: callID, ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"needs_user"}`)})
			seq++
			items = append(items, proto.Item{ID: fmt.Sprintf("trr%03d#0", i), Seq: seq, TS: ts.Add(22 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: callID, Text: `{"ok":true}`})
		}
		seq++
		items = append(items, proto.Item{ID: aid, Seq: seq, TS: ts.Add(30 * time.Second), Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("Supervisor reply %d", i)})

		// 4 genuine owner-answered decision cards on turns 11, 41, 71, 101.
		if i == 11 || i == 41 || i == 71 || i == 101 {
			interactions = append(interactions, db.InteractionRecord{
				Interaction: proto.Interaction{ID: fmt.Sprintf("ix_owner_%03d", i), MachineID: "server", SessionID: "sup-120", Kind: proto.IxQuestion, CreatedAt: ts.Add(10 * time.Second)},
				Status:      "resolved",
				Resolution:  &proto.Resolution{Answers: map[string]string{"Direction": fmt.Sprintf("Choice %d", i)}},
			})
		}
		// 5 manual stars (exempt from 10% cap).
		if i == 7 || i == 27 || i == 57 || i == 87 || i == 117 {
			stars = append(stars, saved.Star{
				ID: fmt.Sprintf("star_%03d", i),
				StarInput: saved.StarInput{
					StarSource: saved.StarSource{Machine: "server", Session: "sup-120", Item: aid, Conversation: "assistant"},
					Role:       "assistant", Text: "Starred reply",
				},
			})
		}
		// Simulate an over-eager model marking 26 turns (21.7%) as decision/conclusion.
		switch {
		case i%13 == 2:
			judgments = append(judgments, db.TimelineTurnJudgment{
				MachineID: "server", SessionID: "sup-120", History: "h-120", ItemID: proto.UserInputItemID(uid),
				Seq: seq - 1, ContentHash: "h", PromptVersion: views.TimelineImportancePromptVer,
				Marks: []string{proto.MarkDecision, proto.MarkConclusion}, JudgedAt: ts.Add(time.Minute),
			})
		case i%11 == 4:
			judgments = append(judgments, db.TimelineTurnJudgment{
				MachineID: "server", SessionID: "sup-120", History: "h-120", ItemID: proto.UserInputItemID(uid),
				Seq: seq - 1, ContentHash: "h", PromptVersion: views.TimelineImportancePromptVer,
				Marks: []string{proto.MarkDecision}, JudgedAt: ts.Add(time.Minute),
			})
		case i%17 == 1:
			judgments = append(judgments, db.TimelineTurnJudgment{
				MachineID: "server", SessionID: "sup-120", History: "h-120", ItemID: proto.UserInputItemID(uid),
				Seq: seq - 1, ContentHash: "h", PromptVersion: views.TimelineImportancePromptVer,
				Marks: []string{proto.MarkConclusion}, JudgedAt: ts.Add(time.Minute),
			})
		}
	}

	// Add 1 genuinely open owner-waiting plan (turn 118) + 1 live owner ask_user (turn 120) + 1 Delegating card (turn 119).
	plans = append(plans, db.TaskPlanRow{
		ID: "plan_owner_118", Conversation: "sup-120", State: planOpen,
		CreatedAt: t0.Add(118*5*time.Minute + 15*time.Second),
		Tasks:     marshalPlanTasks([]PlanTask{{Title: "Publish release", OwnerStep: "outward", ConfirmOutbound: &noOutbound}}),
	})
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_del_119", MachineID: "server", SessionID: "sup-120", Kind: proto.IxQuestion,
		ToolName: "ask_user", Delegating: true, CreatedAt: t0.Add(119*5*time.Minute + 15*time.Second),
	}})
	pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix_live_120", MachineID: "server", SessionID: "sup-120", Kind: proto.IxQuestion,
		ToolName: "ask_user", ToolInput: json.RawMessage(`{"why_owner":"priority"}`),
		CreatedAt: t0.Add(120*5*time.Minute + 15*time.Second),
	}})

	// Add 8 supervisor pending_review to-dos: none may mark needs_you.
	s.todos.mu.Lock()
	s.todos.todos = map[string]*Todo{}
	for k := 1; k <= 8; k++ {
		s.todos.todos[fmt.Sprintf("todo_pr_%d", k)] = &Todo{
			ID: fmt.Sprintf("todo_pr_%d", k), Title: "Pending supervisor review", Origin: "sup-120",
			Supervision: &Supervision{State: reviewPending, UpdatedAt: t0.Add(time.Duration(k*12*5) * time.Minute)},
		}
	}
	s.todos.mu.Unlock()

	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "sup-120", History: "h-120", Revision: 900,
		FromSeq: 0, ThroughSeq: seq, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
	rich.feed = feed
	rich.interactions = interactions
	rich.plans = plans
	if err := rich.UpsertTimelineTurnJudgments(ctx, judgments); err != nil {
		t.Fatal(err)
	}
	if err := rich.PutSetting(ctx, saved.StarredKey, map[string]any{"revision": 1, "stars": stars}); err != nil {
		t.Fatal(err)
	}

	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s

	hiReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"sup-120","user_inputs":true,"meta_only":true,"highlights":true}`),
	})
	out, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("120-turn bus request failed: %v", err)
	}
	var idx proto.UserInputIndex
	rawOut, _ := json.Marshal(out)
	if err := json.Unmarshal(rawOut, &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Inputs) < 120 {
		t.Fatalf("expected >=120 turns in fixture, got %d", len(idx.Inputs))
	}

	var decConCount, needsYouCount, starredCount int
	byID := map[string][]string{}
	for _, pos := range idx.Inputs {
		byID[pos.ID] = pos.Marks
		if slices.Contains(pos.Marks, proto.MarkDecision) || slices.Contains(pos.Marks, proto.MarkConclusion) {
			decConCount++
		}
		if slices.Contains(pos.Marks, proto.MarkNeedsYou) {
			needsYouCount++
		}
		if slices.Contains(pos.Marks, proto.MarkStarred) {
			starredCount++
		}
	}

	density := float64(decConCount) / float64(len(idx.Inputs))
	if density > 0.10 || decConCount != 12 {
		t.Fatalf("decision/conclusion density = %.4f (%d/%d), want <= 0.10 (12/%d)", density, decConCount, len(idx.Inputs), len(idx.Inputs))
	}
	// All 4 owner-answered decision cards must be preserved as Tier 4 priority.
	for _, ownerTurn := range []string{"u011#0", "u041#0", "u071#0", "u101#0"} {
		if !slices.Contains(byID[ownerTurn], proto.MarkDecision) {
			t.Fatalf("owner-answered decision turn %s lost decision mark: %v", ownerTurn, byID[ownerTurn])
		}
	}
	// Exempt categories: all 5 stars and exactly 2 live owner-facing needs_you turns must remain intact.
	if starredCount != 5 {
		t.Fatalf("starred count = %d, want 5 (exempt from cap)", starredCount)
	}
	if needsYouCount != 2 || !slices.Contains(byID["u118#0"], proto.MarkNeedsYou) || !slices.Contains(byID["u120#0"], proto.MarkNeedsYou) {
		t.Fatalf("needs_you count = %d (u118=%v u119=%v u120=%v), want exactly 2 on u118 and u120",
			needsYouCount, byID["u118#0"], byID["u119#0"], byID["u120#0"])
	}
}
