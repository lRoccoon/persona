package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const directionTreePath = "/api/v1/assistant/directions/tree"
const conversationTreePath = directionTreePath + "?conversation_homes=1"

type directionTreeStore struct {
	*platformtest.MemStore
	directionTodoWrites
	todos       []db.TodoRow
	agents      []db.TodoAgentRow
	supervision []db.TodoSupervisionRow
	states      map[string]db.TodoStateRow
	lifecycle   []db.TodoLifecycleColumns
}

func newDirectionTreeStore(t *testing.T, settings assistant.Settings) *directionTreeStore {
	t.Helper()
	store := &directionTreeStore{MemStore: &platformtest.MemStore{}}
	if err := store.PutSetting(t.Context(), "assistant", settings); err != nil {
		t.Fatal(err)
	}
	return store
}

func (s *directionTreeStore) ListTodos(context.Context) ([]db.TodoRow, error) { return s.todos, nil }
func (s *directionTreeStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (s *directionTreeStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return s.agents, nil
}
func (s *directionTreeStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return s.supervision, nil
}
func (s *directionTreeStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}
func (s *directionTreeStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}
func (s *directionTreeStore) ListTodoStates(_ context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	out := make(map[string]db.TodoStateRow, len(ids))
	for _, id := range ids {
		if row, ok := s.states[id]; ok {
			out[id] = row
		}
	}
	return out, nil
}

func (s *directionTreeStore) ListOpenTodoLifecycle(context.Context) ([]db.TodoLifecycleColumns, error) {
	return append([]db.TodoLifecycleColumns(nil), s.lifecycle...), nil
}

func (s *directionTreeStore) ListOpenTodoLifecycleByID(_ context.Context, ids []string) ([]db.TodoLifecycleColumns, error) {
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var out []db.TodoLifecycleColumns
	for _, row := range s.lifecycle {
		if want[row.ID] {
			out = append(out, row)
		}
	}
	return out, nil
}

func newDirectionTreeService(t *testing.T, store *directionTreeStore, h assistant.Hub) *assistant.Service {
	t.Helper()
	return assistant.New(assistant.Options{
		ID: "assistant", Hub: h, Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
	})
}

type directionTreeHub struct {
	*hub
	rowsByMachine map[string][]proto.Session
	deviceLists   atomic.Int64
}

func (h *directionTreeHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string][]proto.Session{"sessions": h.rowsByMachine[call.Device]})
	case assistant.DeviceDevicesList:
		h.deviceLists.Add(1)
	}
	return h.hub.DeviceCall(ctx, call)
}

type directionTreeNode struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Secretary bool   `json:"secretary"`
	Counts    struct {
		Planned  int `json:"planned"`
		NeedsYou int `json:"needs_you"`
		Working  int `json:"working"`
		Waiting  int `json:"waiting"`
		Stuck    int `json:"stuck"`
		Review   int `json:"review"`
	} `json:"counts"`
	Tasks []struct {
		ID     string `json:"id"`
		State  string `json:"state"`
		Agents []struct {
			SessionID string `json:"session_id"`
		} `json:"agents"`
	} `json:"tasks"`
}

func (n directionTreeNode) taskIDs() []string {
	ids := make([]string, 0, len(n.Tasks))
	for _, task := range n.Tasks {
		ids = append(ids, task.ID)
	}
	return ids
}

func directionTreeGET[T any](t *testing.T, svc *assistant.Service, path string) T {
	t.Helper()
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s: %d %s (%v)", path, w.Code, w.Body, err)
	}
	return out
}

func TestDirectionTreePlacesTasksWithTheirLiveConversation(t *testing.T) {
	for _, mode := range []struct {
		name string
		v2   bool
	}{{"legacy task projection", false}, {"current task projection", true}} {
		t.Run(mode.name, func(t *testing.T) {
			store := newDirectionTreeStore(t, assistant.Settings{
				MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"pinned"}, TodosV2: &mode.v2,
			})
			now := time.Now().UTC()
			endedAt := now.Add(-time.Hour)
			if err := store.PutSetting(t.Context(), "assistant.directions", map[string]any{
				"ended": map[string]any{"machine_id": "box", "by": "user", "at": endedAt.Add(-time.Hour), "ended_at": endedAt},
			}); err != nil {
				t.Fatal(err)
			}
			// The node can still list these rows while the assistant's archive and deletion records take effect.
			store.SetRaw("assistant.archived", []byte(`{"archived":{"machine_id":"box","by":"user","at":"2025-01-01T12:00:00Z"}}`))
			store.SetRaw(db.ConversationDeletionsKey, []byte(`{"[\"box\",\"deleted\"]":{"machine_id":"box","session_id":"deleted","at":"2025-01-01T12:00:00Z"}}`))
			for _, row := range []struct{ id, conversation, origin, direction string }{
				{"linked", "garden", "painting", ""},
				{"legacy", "", "painting", ""},
				{"pinned-work", "garden", "", "pinned"},
				{"ended-work", "ended", "ended", "ended"},
				{"main-work", "main", "", ""},
				{"archive-work", "archived", "", ""},
				{"deleted-work", "deleted", "", ""},
				{"missing-work", "missing", "", ""},
				{"agent-work", "agent-only", "", ""},
				{"manual-work", "", "", ""},
			} {
				store.todos = append(store.todos, db.TodoRow{
					ID: row.id, Title: "Sort the supplies", ConversationID: row.conversation, Origin: row.origin,
					DirectionID: row.direction, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now,
				})
			}
			store.supervision = []db.TodoSupervisionRow{
				{TodoID: "linked", Supervisor: "main"},
				{TodoID: "pinned-work", Supervisor: "pinned"},
				{TodoID: "ended-work", Supervisor: "main"},
			}
			h := &hub{rows: []proto.Session{
				{SessionID: "main", Assistant: true, Title: "Main"},
				{SessionID: "pinned", Assistant: true, Title: "Reading list"},
				{SessionID: "ended", Assistant: true, Title: "Old plans"},
				{SessionID: "garden", Assistant: true, Title: "Garden ideas"},
				{SessionID: "painting", Assistant: true, Title: "Painting classes"},
				{SessionID: "agent-only", Title: "Standalone Agent"},
				{SessionID: "archived", Assistant: true, Title: "Old garden ideas"},
				{SessionID: "deleted", Assistant: true, Title: "Old art supplies"},
			}}
			svc := newDirectionTreeService(t, store, h)
			legacy := directionTreeGET[struct {
				Directions    []directionTreeNode `json:"directions"`
				Conversations json.RawMessage     `json:"conversations"`
			}](t, svc, directionTreePath)
			if legacy.Conversations != nil || len(legacy.Directions) != 2 {
				t.Fatalf("legacy tree changed shape: %+v", legacy)
			}
			fallback := []string{"agent-work", "archive-work", "deleted-work", "ended-work", "main-work", "manual-work", "missing-work"}
			legacyFallback := slices.Sorted(slices.Values(append(slices.Clone(fallback), "legacy", "linked")))
			sec := legacy.Directions[1]
			if got := slices.Sorted(slices.Values(sec.taskIDs())); !sec.Secretary || !slices.Equal(got, legacyFallback) || sec.Counts.Planned != len(got) {
				t.Fatalf("legacy secretary tasks: got %v, want %v (%+v)", got, legacyFallback, sec)
			}

			tree := directionTreeGET[struct {
				Directions    []directionTreeNode `json:"directions"`
				Conversations []directionTreeNode `json:"conversations"`
			}](t, svc, conversationTreePath)
			if len(tree.Directions) != 2 || len(tree.Conversations) != 2 {
				t.Fatalf("modern tree groups: %+v", tree)
			}
			if pinned := tree.Directions[0]; pinned.ID != "pinned" || !slices.Equal(pinned.taskIDs(), []string{"pinned-work"}) {
				t.Fatalf("pinned direction: %+v", pinned)
			}
			sec = tree.Directions[1]
			if got := slices.Sorted(slices.Values(sec.taskIDs())); !sec.Secretary || !slices.Equal(got, fallback) {
				t.Fatalf("modern secretary tasks: got %v, want %v", got, fallback)
			}
			for i, want := range []struct{ id, name, task string }{
				{"garden", "Garden ideas", "linked"}, {"painting", "Painting classes", "legacy"},
			} {
				got := tree.Conversations[i]
				if got.ID != want.id || got.Name != want.name || !slices.Equal(got.taskIDs(), []string{want.task}) || got.Counts.Planned != 1 {
					t.Fatalf("conversation %d: %+v, want %+v", i, got, want)
				}
			}
			item := directionTreeGET[struct {
				Todo struct {
					Supervision struct {
						Supervisor string `json:"supervisor"`
					} `json:"supervision"`
				} `json:"todo"`
			}](t, svc, "/api/v1/todos/linked")
			if got := item.Todo.Supervision.Supervisor; got != "main" {
				t.Fatalf("display placement changed supervision: %q", got)
			}
		})
	}
}

func TestDirectionTreeUsesRecordedConversationHostWithoutDeviceProbe(t *testing.T) {
	store := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"})
	store.SetRaw("assistant.origins", []byte(`{"chat-herbs":{"machine_id":"remote","origin":"user","by":"start"}}`))
	now := time.Now().UTC()
	store.todos = []db.TodoRow{{ID: "herbs", Title: "Compare herbs for shade", ConversationID: "chat-herbs", CreatedAt: now, UpdatedAt: now}}
	h := &directionTreeHub{hub: &hub{}, rowsByMachine: map[string][]proto.Session{
		"box":    {{SessionID: "main", Assistant: true}},
		"remote": {{SessionID: "chat-herbs", Assistant: true, Title: "Kitchen garden"}},
	}}
	tree := directionTreeGET[struct {
		Conversations []directionTreeNode `json:"conversations"`
	}](t, newDirectionTreeService(t, store, h), conversationTreePath)
	if len(tree.Conversations) != 1 || tree.Conversations[0].ID != "chat-herbs" ||
		!slices.Equal(tree.Conversations[0].taskIDs(), []string{"herbs"}) {
		t.Fatalf("recorded conversation host was not used: %+v", tree.Conversations)
	}
	if got := h.deviceLists.Load(); got != 0 {
		t.Fatalf("tree performed %d remote device discovery calls", got)
	}

	emptyStore := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", Main: "main"})
	empty := directionTreeGET[map[string]json.RawMessage](t, newDirectionTreeService(t, emptyStore, h), conversationTreePath)
	if empty["conversations"] != nil {
		t.Fatalf("empty conversations must be omitted: %s", empty["conversations"])
	}
}

func TestDirectionTreePlacesHeldForBriefingDecisionsOutOfConversationAttention(t *testing.T) {
	for _, mode := range []struct {
		name string
		v2   bool
	}{{"legacy task projection", false}, {"current task projection", true}} {
		t.Run(mode.name, func(t *testing.T) {
			ctx := t.Context()
			store := newDirectionTreeStore(t, assistant.Settings{
				MachineID: "box", MainMachineID: "box", Main: "main", TodosV2: &mode.v2,
			})
			now := time.Now().UTC()
			asked := now.Add(-time.Hour)
			store.todos = []db.TodoRow{
				{ID: "held", Title: "Pick the release window", ConversationID: "main", CreatedAt: asked, UpdatedAt: now},
				{ID: "immediate", Title: "Choose the rollout", ConversationID: "main", CreatedAt: asked, UpdatedAt: now},
			}
			store.supervision = []db.TodoSupervisionRow{
				{TodoID: "held", Supervisor: "main", State: "needs_user"},
				{TodoID: "immediate", Supervisor: "main", State: "needs_user"},
			}
			canWait, cannotWait := true, false
			if mode.v2 {
				store.states = map[string]db.TodoStateRow{
					"held":      {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(asked), CanWait: &canWait}, Legacy: db.TodoStateLegacy{UpdatedAt: now}},
					"immediate": {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(asked), CanWait: &cannotWait}, Legacy: db.TodoStateLegacy{UpdatedAt: now}},
				}
			}
			ask := func(forBriefing bool) map[string]any {
				return map[string]any{
					"message_id": "", "machine_id": "box", "session_id": "", "changed": "", "how": "",
					"asked_at": asked.Format(time.RFC3339Nano), "conclusion": true, "outcome": "decide",
					"recommend": "Wednesday", "why_owner": "timing", "for_briefing": forBriefing,
				}
			}
			if err := store.PutSetting(ctx, "assistant.acceptance", map[string]any{
				"held": ask(true), "immediate": ask(false),
			}); err != nil {
				t.Fatal(err)
			}
			h := &hub{rows: []proto.Session{{SessionID: "main", Assistant: true, Title: "Main"}}}
			svc := newDirectionTreeService(t, store, h)
			tree := directionTreeGET[struct {
				Directions []directionTreeNode `json:"directions"`
			}](t, svc, conversationTreePath)
			if len(tree.Directions) != 1 || !tree.Directions[0].Secretary {
				t.Fatalf("secretary group: %+v", tree.Directions)
			}
			sec := tree.Directions[0]
			if got := slices.Sorted(slices.Values(sec.taskIDs())); !slices.Equal(got, []string{"immediate"}) {
				t.Fatalf("conversation attention tasks: got %v, want only the immediate decision", got)
			}
			if sec.Counts.NeedsYou != 1 || sec.Counts.Working != 0 {
				t.Fatalf("conversation attention counts: %+v, want needs_you=1 working=0", sec.Counts)
			}
		})
	}
}

func TestDirectionTreeReleasesCanonicalHeldDecisionAfterBriefingClearsAndSLAExpiry(t *testing.T) {
	ctx := t.Context()
	store := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"})
	now := time.Now().UTC()
	asked := now.Add(-time.Hour)
	expired := now.Add(-49 * time.Hour)
	canWait := true
	store.todos = []db.TodoRow{{ID: "decision", Title: "Choose the rollout", ConversationID: "main", CreatedAt: asked, UpdatedAt: now}}
	store.supervision = []db.TodoSupervisionRow{{TodoID: "decision", Supervisor: "main", State: "needs_user"}}
	task := func(at time.Time, forBriefing bool) map[string]any {
		return map[string]any{
			"message_id": "", "machine_id": "box", "session_id": "", "changed": "", "how": "",
			"asked_at": at.Format(time.RFC3339Nano), "conclusion": true, "outcome": "decide",
			"recommend": "Wednesday", "why_owner": "timing", "for_briefing": forBriefing,
		}
	}
	setAcceptance := func(at time.Time, forBriefing bool) {
		t.Helper()
		if err := store.PutSetting(ctx, "assistant.acceptance", map[string]any{"decision": task(at, forBriefing)}); err != nil {
			t.Fatal(err)
		}
		store.states = map[string]db.TodoStateRow{
			"decision": {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(at), CanWait: &canWait}, Legacy: db.TodoStateLegacy{UpdatedAt: now}},
		}
	}
	h := &hub{rows: []proto.Session{{SessionID: "main", Assistant: true, Title: "Main"}}}
	read := func() directionTreeNode {
		t.Helper()
		tree := directionTreeGET[struct {
			Directions []directionTreeNode `json:"directions"`
		}](t, newDirectionTreeService(t, store, h), conversationTreePath)
		if len(tree.Directions) != 1 {
			t.Fatalf("secretary group: %+v", tree.Directions)
		}
		return tree.Directions[0]
	}
	// Phase 1: the canonical decision is held and absent from conversation attention.
	setAcceptance(asked, true)
	if sec := read(); len(sec.taskIDs()) != 0 || sec.Counts.NeedsYou != 0 {
		t.Fatalf("held canonical decision: tasks=%v counts=%+v, want hidden", sec.taskIDs(), sec.Counts)
	}
	// Phase 2: the persisted briefing clear takes effect on the next read.
	setAcceptance(asked, false)
	if sec := read(); !slices.Equal(sec.taskIDs(), []string{"decision"}) || sec.Counts.NeedsYou != 1 {
		t.Fatalf("cleared canonical decision: tasks=%v counts=%+v, want visible needs_you=1", sec.taskIDs(), sec.Counts)
	}
	// Phase 3: with ForBriefing set again, the SLA expiry makes the same task visible on the next read.
	setAcceptance(expired, true)
	if sec := read(); !slices.Equal(sec.taskIDs(), []string{"decision"}) || sec.Counts.NeedsYou != 1 {
		t.Fatalf("SLA-expired canonical decision: tasks=%v counts=%+v, want visible needs_you=1", sec.taskIDs(), sec.Counts)
	}
}

func TestDirectionTreeKeepsHeldDecisionWithRunningAgentInWorking(t *testing.T) {
	ctx := t.Context()
	for _, canonical := range []bool{false, true} {
		name := "legacy"
		if canonical {
			name = "canonical"
		}
		t.Run(name, func(t *testing.T) {
			store := newDirectionTreeStore(t, assistant.Settings{MachineID: "box", MainMachineID: "box", Main: "main"})
			now := time.Now().UTC()
			asked := now.Add(-time.Hour)
			store.todos = []db.TodoRow{{ID: "working", Title: "Run the migration", ConversationID: "main", CreatedAt: asked, UpdatedAt: now}}
			store.supervision = []db.TodoSupervisionRow{{TodoID: "working", Supervisor: "main", State: "needs_user"}}
			store.agents = []db.TodoAgentRow{{TodoID: "working", MachineID: "box", SessionID: "worker", LinkedAt: asked}}
			if err := store.PutSetting(ctx, "assistant.acceptance", map[string]any{"working": map[string]any{
				"message_id": "", "machine_id": "box", "session_id": "", "changed": "", "how": "",
				"asked_at": asked.Format(time.RFC3339Nano), "conclusion": true, "outcome": "decide",
				"recommend": "Wednesday", "why_owner": "timing", "for_briefing": true,
			}}); err != nil {
				t.Fatal(err)
			}
			if canonical {
				canWait := true
				store.states = map[string]db.TodoStateRow{"working": {State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(asked), CanWait: &canWait}, Legacy: db.TodoStateLegacy{UpdatedAt: now}}}
			}
			h := &directionTreeHub{hub: &hub{}, rowsByMachine: map[string][]proto.Session{
				"box": {{MachineID: "box", SessionID: "worker", Title: "Worker", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: now}},
			}}
			tree := directionTreeGET[struct {
				Directions []directionTreeNode `json:"directions"`
			}](t, newDirectionTreeService(t, store, h), conversationTreePath)
			if len(tree.Directions) != 1 {
				t.Fatalf("secretary group: %+v", tree.Directions)
			}
			sec := tree.Directions[0]
			if got := sec.taskIDs(); !slices.Equal(got, []string{"working"}) {
				t.Fatalf("running task with held decision: got %v, want the working task preserved", got)
			}
			if sec.Counts.Working != 1 || sec.Counts.NeedsYou != 0 {
				t.Fatalf("running task counts: %+v, want working=1 needs_you=0", sec.Counts)
			}
		})
	}
}

func TestDirectionTreeExcludesRecheckDecisionsAndPreservesIndependentRequests(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-30 * time.Minute)
	needsRecheckAt := now.Add(-49 * time.Hour)
	agedAt := now.Add(-8 * 24 * time.Hour)
	expiredAt := now.Add(-5 * time.Minute)
	waitUntil := now.Add(2 * time.Hour)

	store := newDirectionTreeStore(t, assistant.Settings{
		MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"dir-a"},
	})
	mustJSON := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	store.todos = []db.TodoRow{
		{ID: "recheck-aged", Title: "Standing aged decision", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: agedAt, UpdatedAt: agedAt},
		{ID: "recheck-lifecycle", Title: "Lifecycle needs_recheck decision", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: needsRecheckAt, UpdatedAt: needsRecheckAt},
		{ID: "recheck-expired-idle", Title: "Expired decision with idle agent", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: recent, UpdatedAt: recent},
		{ID: "recheck-runtime-wait", Title: "Recheck with runtime wait", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: agedAt, UpdatedAt: agedAt},
		{ID: "recheck-running", Title: "Recheck with running agent", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: agedAt, UpdatedAt: agedAt},
		{ID: "recheck-live-ask", Title: "Recheck with live agent ask", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: agedAt, UpdatedAt: agedAt},
		{ID: "recheck-delivery", Title: "Recheck with delivery approval", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: agedAt, UpdatedAt: agedAt},
		{ID: "current-decision", Title: "Current owner decision", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: recent, UpdatedAt: recent},
	}
	if err := store.PutSetting(ctx, db.TodoStagesKey, map[string]any{
		"recheck-runtime-wait": map[string]any{
			"phase": assistantwire.TaskPhaseWaiting,
			"wait_state": assistantwire.TaskWaitState{
				WaitingOn: assistantwire.WaitDate,
				Reason:    "scheduled check",
				Until:     waitUntil,
			},
			"runtime_at": recent.Format(time.RFC3339),
		},
		"recheck-delivery": map[string]any{
			"delivery": map[string]any{
				"state":   "pr",
				"unblock": "user",
				"gate":    "merge",
				"at":      recent.Format(time.RFC3339),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	store.supervision = []db.TodoSupervisionRow{
		{TodoID: "recheck-aged", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": agedAt.Format(time.RFC3339), "verdict": "needs_user", "reason": "Choose rollout"}}), UpdatedAt: agedAt},
		{TodoID: "recheck-lifecycle", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": needsRecheckAt.Format(time.RFC3339), "verdict": "needs_user", "reason": "Pick window"}}), UpdatedAt: needsRecheckAt},
		{TodoID: "recheck-expired-idle", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": recent.Format(time.RFC3339), "verdict": "needs_user", "reason": "Confirm option"}}), UpdatedAt: recent},
		{TodoID: "recheck-runtime-wait", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": agedAt.Format(time.RFC3339), "verdict": "needs_user", "reason": "Old choice"}}), UpdatedAt: agedAt},
		{TodoID: "recheck-running", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": agedAt.Format(time.RFC3339), "verdict": "needs_user", "reason": "Old choice"}}), UpdatedAt: agedAt},
		{TodoID: "recheck-live-ask", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": agedAt.Format(time.RFC3339), "verdict": "needs_user", "reason": "Old choice"}}), UpdatedAt: agedAt},
		{TodoID: "recheck-delivery", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": agedAt.Format(time.RFC3339), "verdict": "needs_user", "reason": "Old choice"}}), UpdatedAt: agedAt},
		{TodoID: "current-decision", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": recent.Format(time.RFC3339), "verdict": "needs_user", "reason": "Active choice"}}), UpdatedAt: recent},
	}
	store.agents = []db.TodoAgentRow{
		{TodoID: "recheck-aged", MachineID: "box", SessionID: "s-idle", LinkedAt: agedAt},
		{TodoID: "recheck-expired-idle", MachineID: "box", SessionID: "s-idle", LinkedAt: recent},
		{TodoID: "recheck-runtime-wait", MachineID: "box", SessionID: "s-idle", LinkedAt: agedAt},
		{TodoID: "recheck-running", MachineID: "box", SessionID: "s-working", LinkedAt: agedAt},
		{TodoID: "recheck-live-ask", MachineID: "box", SessionID: "s-asking", LinkedAt: agedAt},
	}
	store.lifecycle = []db.TodoLifecycleColumns{
		{ID: "recheck-lifecycle", LifecycleState: db.ItemLifecycleNeedsRecheck},
		{ID: "recheck-expired-idle", LifecycleState: db.ItemLifecycleActive, ExpiresAt: &expiredAt},
	}
	if err := store.PutSetting(ctx, "assistant.acceptance", map[string]any{
		"recheck-aged": map[string]any{
			"machine_id": "box", "asked_at": agedAt.Format(time.RFC3339Nano),
			"conclusion": true, "outcome": "decide", "recommend": "Option A", "why_owner": "scope",
		},
		"recheck-lifecycle": map[string]any{
			"machine_id": "box", "asked_at": needsRecheckAt.Format(time.RFC3339Nano),
			"conclusion": true, "outcome": "decide", "recommend": "Option B", "why_owner": "timing",
		},
		"recheck-expired-idle": map[string]any{
			"machine_id": "box", "asked_at": recent.Format(time.RFC3339Nano),
			"conclusion": true, "outcome": "decide", "recommend": "Option C", "why_owner": "timing",
		},
		"current-decision": map[string]any{
			"machine_id": "box", "asked_at": recent.Format(time.RFC3339Nano),
			"conclusion": true, "outcome": "decide", "recommend": "Option D", "why_owner": "timing",
		},
	}); err != nil {
		t.Fatal(err)
	}

	h := &directionTreeHub{hub: &hub{}, rowsByMachine: map[string][]proto.Session{
		"box": {
			{MachineID: "box", SessionID: "s-idle", Title: "Idle run", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: recent, StateSince: recent},
			{MachineID: "box", SessionID: "s-working", Title: "Working run", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: recent, StateSince: recent},
			{MachineID: "box", SessionID: "s-asking", Title: "Asking run", State: proto.StateNeedsYou, Status: proto.StatusBlocked, PendingInteractions: 1, UpdatedAt: recent, StateSince: recent},
		},
	}}
	svc := newDirectionTreeService(t, store, h)
	tree := directionTreeGET[struct {
		Directions []directionTreeNode `json:"directions"`
	}](t, svc, conversationTreePath)
	var dirA *directionTreeNode
	for i := range tree.Directions {
		if tree.Directions[i].ID == "dir-a" {
			dirA = &tree.Directions[i]
			break
		}
	}
	if dirA == nil {
		t.Fatalf("dir-a missing from tree: %+v", tree.Directions)
	}
	stateByID := map[string]string{}
	for _, tk := range dirA.Tasks {
		stateByID[tk.ID] = tk.State
	}
	wantStates := map[string]string{
		"recheck-aged":         "waiting",
		"recheck-lifecycle":    "waiting",
		"recheck-expired-idle": "waiting",
		"recheck-runtime-wait": "waiting",
		"recheck-running":      "working",
		"recheck-live-ask":     "needs_you",
		"recheck-delivery":     "needs_you",
		"current-decision":     "needs_you",
	}
	for id, want := range wantStates {
		if got := stateByID[id]; got != want {
			t.Errorf("task %s state = %q, want %q (all=%v)", id, got, want, stateByID)
		}
	}
	if dirA.Counts.NeedsYou != 3 || dirA.Counts.Working != 1 || dirA.Counts.Waiting != 4 || dirA.Counts.Stuck != 0 {
		t.Fatalf("dir-a counts = %+v, want needs_you=3 working=1 waiting=4 stuck=0", dirA.Counts)
	}
	// Cross-surface parity: GET /api/v1/todos counts.needs_you must match direction tree needs_you.
	todosResp := directionTreeGET[struct {
		Counts struct {
			NeedsYou int `json:"needs_you"`
		} `json:"counts"`
	}](t, svc, "/api/v1/todos")
	if todosResp.Counts.NeedsYou != dirA.Counts.NeedsYou {
		t.Fatalf("todos counts.needs_you = %d, direction tree counts.needs_you = %d (must match)", todosResp.Counts.NeedsYou, dirA.Counts.NeedsYou)
	}
}

func TestDirectionTreeRefreshesAcrossDecisionFreshnessBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		asked := now.Add(-time.Hour)
		expires := now.Add(time.Second)

		store := newDirectionTreeStore(t, assistant.Settings{
			MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"dir-a"},
		})
		store.todos = []db.TodoRow{{
			ID: "expiring-decision", Title: "Expiring owner decision",
			DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: asked, UpdatedAt: asked,
		}}
		store.supervision = []db.TodoSupervisionRow{{
			TodoID: "expiring-decision", Supervisor: "dir-a", State: "needs_user",
			Reviews:   json.RawMessage(`[{"at":"` + asked.Format(time.RFC3339Nano) + `","verdict":"needs_user","reason":"Pick target"}]`),
			UpdatedAt: asked,
		}}
		store.lifecycle = []db.TodoLifecycleColumns{{
			ID: "expiring-decision", LifecycleState: db.ItemLifecycleActive, ExpiresAt: &expires,
		}}
		if err := store.PutSetting(ctx, "assistant.acceptance", map[string]any{
			"expiring-decision": map[string]any{
				"machine_id": "box", "asked_at": asked.Format(time.RFC3339Nano),
				"conclusion": true, "outcome": "decide", "recommend": "Option A", "why_owner": "timing",
			},
		}); err != nil {
			t.Fatal(err)
		}

		svc := newDirectionTreeService(t, store, &directionTreeHub{hub: &hub{}})
		readDir := func() directionTreeNode {
			t.Helper()
			tree := directionTreeGET[struct {
				Directions []directionTreeNode `json:"directions"`
			}](t, svc, conversationTreePath)
			for _, d := range tree.Directions {
				if d.ID == "dir-a" {
					return d
				}
			}
			t.Fatalf("dir-a missing from tree: %+v", tree.Directions)
			return directionTreeNode{}
		}

		before := readDir()
		if before.Counts.NeedsYou != 1 || len(before.Tasks) != 1 || before.Tasks[0].State != "needs_you" {
			t.Fatalf("before freshness expiry: counts=%+v tasks=%+v, want needs_you=1", before.Counts, before.Tasks)
		}

		<-time.After(time.Second)

		after := readDir()
		if after.Counts.NeedsYou != 0 || len(after.Tasks) != 1 || after.Tasks[0].State != "waiting" {
			t.Fatalf("at freshness expiry without write: counts=%+v tasks=%+v, want needs_you=0 state=waiting", after.Counts, after.Tasks)
		}
	})
}

func TestDirectionTreeCarriedStepRecheckAndCurrentParity(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-15 * time.Minute)
	aged := now.Add(-8 * 24 * time.Hour)
	mustJSON := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	store := newDirectionTreeStore(t, assistant.Settings{
		MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"dir-a", "dir-b"},
	})
	store.todos = []db.TodoRow{
		// dir-a: non-canonical recheck parent carrying a current decision child step -> must count 1.
		{ID: "parent-recheck", Title: "Recheck parent", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: aged, UpdatedAt: aged},
		{ID: "step-current", Title: "Current step", PartOf: "parent-recheck", DirectionID: "dir-a", ConversationID: "dir-a", CreatedAt: recent, UpdatedAt: recent},
		// dir-b: non-canonical plain parent (with idle agent) carrying a recheck-only child step -> must count 0 and stay waiting.
		{ID: "parent-plain", Title: "Plain parent", DirectionID: "dir-b", ConversationID: "dir-b", CreatedAt: aged, UpdatedAt: aged},
		{ID: "step-recheck", Title: "Recheck step", PartOf: "parent-plain", DirectionID: "dir-b", ConversationID: "dir-b", CreatedAt: aged, UpdatedAt: aged},
	}
	store.supervision = []db.TodoSupervisionRow{
		{TodoID: "parent-recheck", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": aged.Format(time.RFC3339), "verdict": "needs_user", "reason": "Aged parent"}}), UpdatedAt: aged},
		{TodoID: "step-current", Supervisor: "dir-a", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": recent.Format(time.RFC3339), "verdict": "needs_user", "reason": "Active step"}}), UpdatedAt: recent},
		{TodoID: "parent-plain", Supervisor: "dir-b", UpdatedAt: aged},
		{TodoID: "step-recheck", Supervisor: "dir-b", State: "needs_user", Reviews: mustJSON([]map[string]any{{"at": aged.Format(time.RFC3339), "verdict": "needs_user", "reason": "Aged step"}}), UpdatedAt: aged},
	}
	store.agents = []db.TodoAgentRow{
		{TodoID: "parent-plain", MachineID: "box", SessionID: "s-idle", LinkedAt: aged},
	}
	if err := store.PutSetting(ctx, "assistant.acceptance", map[string]any{
		"parent-recheck": map[string]any{
			"machine_id": "box", "asked_at": aged.Format(time.RFC3339Nano),
			"conclusion": true, "outcome": "decide", "recommend": "Option A", "why_owner": "scope",
		},
		"step-current": map[string]any{
			"machine_id": "box", "asked_at": recent.Format(time.RFC3339Nano),
			"conclusion": true, "outcome": "decide", "recommend": "Option B", "why_owner": "timing",
		},
		"step-recheck": map[string]any{
			"machine_id": "box", "asked_at": aged.Format(time.RFC3339Nano),
			"conclusion": true, "outcome": "decide", "recommend": "Option C", "why_owner": "timing",
		},
	}); err != nil {
		t.Fatal(err)
	}

	h := &directionTreeHub{hub: &hub{}, rowsByMachine: map[string][]proto.Session{
		"box": {{MachineID: "box", SessionID: "s-idle", Title: "Idle run", State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: recent, StateSince: recent}},
	}}
	svc := newDirectionTreeService(t, store, h)
	tree := directionTreeGET[struct {
		Directions []directionTreeNode `json:"directions"`
	}](t, svc, conversationTreePath)

	byDir := map[string]directionTreeNode{}
	for _, d := range tree.Directions {
		byDir[d.ID] = d
	}
	dirA, dirB := byDir["dir-a"], byDir["dir-b"]
	stateOf := func(d directionTreeNode) map[string]string {
		m := map[string]string{}
		for _, tk := range d.Tasks {
			m[tk.ID] = tk.State
		}
		return m
	}
	if stA := stateOf(dirA); dirA.Counts.NeedsYou != 1 || stA["parent-recheck"] != "needs_you" {
		t.Fatalf("dir-a (recheck parent + current step): counts=%+v states=%v, want needs_you=1 parent-recheck=needs_you", dirA.Counts, stA)
	}
	if stB := stateOf(dirB); dirB.Counts.NeedsYou != 0 || dirB.Counts.Working != 0 || stB["parent-plain"] != "waiting" {
		t.Fatalf("dir-b (plain parent + recheck step): counts=%+v states=%v, want needs_you=0 working=0 parent-plain=waiting", dirB.Counts, stB)
	}
	todosResp := directionTreeGET[struct {
		Counts struct {
			NeedsYou int `json:"needs_you"`
		} `json:"counts"`
	}](t, svc, "/api/v1/todos")
	if todosResp.Counts.NeedsYou != 1 {
		t.Fatalf("todos counts.needs_you = %d, want 1 (matching dir-a=1 + dir-b=0)", todosResp.Counts.NeedsYou)
	}
}

func TestDirectionTreeOmitsArchivedAndDeletedAgents(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := newDirectionTreeStore(t, assistant.Settings{
		MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"dir-a"},
	})
	store.todos = []db.TodoRow{
		{ID: "t-archived", Title: "Archived worker task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "t-deleted", Title: "Deleted worker task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "t-offline", Title: "Offline computer task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "t-leader", Title: "Archived leader task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "t-worker", Title: "Worker under archived leader", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
	}
	store.supervision = []db.TodoSupervisionRow{
		{TodoID: "t-archived", Supervisor: "dir-a", SupervisorSource: "plan", State: "needs_user", UpdatedAt: now},
		{TodoID: "t-deleted", Supervisor: "dir-a", SupervisorSource: "plan", State: "needs_user", UpdatedAt: now},
		{TodoID: "t-offline", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "t-leader", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "t-worker", Supervisor: "box/s-leader", SupervisorSource: "plan", State: "working", UpdatedAt: now},
	}
	store.agents = []db.TodoAgentRow{
		{TodoID: "t-archived", MachineID: "box", SessionID: "s-archived", Title: "Archived worker", Agent: "claude", LinkedAt: now},
		{TodoID: "t-archived", MachineID: "box", SessionID: "s-spawned", Title: "Live child", Agent: "claude", Source: "spawned", Via: "box/s-archived", LinkedAt: now},
		{TodoID: "t-deleted", MachineID: "box", SessionID: "s-deleted", Title: "Deleted worker", Agent: "claude", LinkedAt: now},
		{TodoID: "t-offline", MachineID: "offline-box", SessionID: "s-offline", Title: "Offline worker", Agent: "claude", LinkedAt: now},
		{TodoID: "t-leader", MachineID: "box", SessionID: "s-leader", Title: "Leader agent", Agent: "claude", Source: "leader", LinkedAt: now},
		{TodoID: "t-worker", MachineID: "box", SessionID: "s-live-worker", Title: "Live worker", Agent: "claude", Source: "worker", Via: "t-leader", LinkedAt: now},
	}

	deletedRow := proto.Session{MachineID: "box", SessionID: "s-deleted", Title: "Deleted worker", Status: proto.StatusIdle, State: proto.StateIdle}
	deletedRow.SetDeleted(true)
	h := &directionTreeHub{hub: &hub{}, rowsByMachine: map[string][]proto.Session{
		"box": {
			{MachineID: "box", SessionID: "main", Assistant: true, Title: "Main"},
			{MachineID: "box", SessionID: "dir-a", Assistant: true, Title: "Dir A"},
			{MachineID: "box", SessionID: "s-archived", Title: "Archived worker", Status: proto.StatusIdle, State: proto.StateIdle, Archived: true},
			{MachineID: "box", SessionID: "s-spawned", Title: "Live child", Status: proto.StatusWorking, State: proto.StateWorking},
			deletedRow,
			{MachineID: "box", SessionID: "s-leader", Title: "Leader agent", Status: proto.StatusIdle, State: proto.StateIdle, Archived: true},
			{MachineID: "box", SessionID: "s-live-worker", Title: "Live worker", Status: proto.StatusWorking, State: proto.StateWorking},
		},
	}}
	svc := newDirectionTreeService(t, store, h)
	tree := directionTreeGET[struct {
		Directions []directionTreeNode `json:"directions"`
	}](t, svc, conversationTreePath)

	var dirA directionTreeNode
	for _, d := range tree.Directions {
		if d.ID == "dir-a" {
			dirA = d
		}
	}
	agentsByTask := map[string][]string{}
	for _, tk := range dirA.Tasks {
		ids := make([]string, 0, len(tk.Agents))
		for _, ag := range tk.Agents {
			ids = append(ids, ag.SessionID)
		}
		agentsByTask[tk.ID] = ids
	}

	// Archived parent omitted while its live spawned child promotes cleanly.
	if got := agentsByTask["t-archived"]; !slices.Equal(got, []string{"s-spawned"}) {
		t.Fatalf("t-archived agents = %v, want [s-spawned]", got)
	}
	// Deleted worker omitted while the open task row itself remains tracked.
	if got, ok := agentsByTask["t-deleted"]; !ok || len(got) != 0 {
		t.Fatalf("t-deleted agents = (ok=%v, %v), want empty slice on open task", ok, got)
	}
	// Unarchived/undeleted worker on an offline machine stays visible.
	if got := agentsByTask["t-offline"]; !slices.Equal(got, []string{"s-offline"}) {
		t.Fatalf("t-offline agents = %v, want [s-offline]", got)
	}
	// Archiving a leader agent omits the leader from t-leader and keeps t-worker visible at top level.
	if got, ok := agentsByTask["t-leader"]; !ok || len(got) != 0 {
		t.Fatalf("t-leader agents = (ok=%v, %v), want empty slice", ok, got)
	}
	if got := agentsByTask["t-worker"]; !slices.Equal(got, []string{"s-live-worker"}) {
		t.Fatalf("t-worker agents = %v, want [s-live-worker] promoted to top level", got)
	}
}

func TestDirectionTreeRefreshesOnLiveAgentArchiveUnarchiveAndHubDeletion(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := newDirectionTreeStore(t, assistant.Settings{
		MachineID: "box", MainMachineID: "box", Main: "main", Leaders: []string{"dir-a"},
	})
	store.todos = []db.TodoRow{
		{ID: "t-one", Title: "Needs decision", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
	}
	store.supervision = []db.TodoSupervisionRow{
		{TodoID: "t-one", Supervisor: "dir-a", SupervisorSource: "plan", State: "needs_user", UpdatedAt: now},
	}
	store.agents = []db.TodoAgentRow{
		{TodoID: "t-one", MachineID: "box", SessionID: "w-1", Title: "Worker 1", Agent: "claude", LinkedAt: now},
	}
	d := &inventory{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{
		"box": {
			{MachineID: "box", SessionID: "main", Assistant: true, Title: "Main"},
			{MachineID: "box", SessionID: "dir-a", Assistant: true, Title: "Dir A"},
			{MachineID: "box", SessionID: "w-1", Title: "Worker 1", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now.Add(-time.Minute)},
		},
	}}
	svc := assistant.New(assistant.Options{
		ID: "assistant", Hub: &hub{}, Devices: d, Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
	})

	agentIDs := func() []string {
		tree := directionTreeGET[struct {
			Directions []directionTreeNode `json:"directions"`
		}](t, svc, conversationTreePath)
		for _, dir := range tree.Directions {
			if dir.ID == "dir-a" && len(dir.Tasks) == 1 {
				out := make([]string, 0, len(dir.Tasks[0].Agents))
				for _, ag := range dir.Tasks[0].Agents {
					out = append(out, ag.SessionID)
				}
				return out
			}
		}
		return nil
	}

	if got := agentIDs(); !slices.Equal(got, []string{"w-1"}) {
		t.Fatalf("initial agents = %v, want [w-1]", got)
	}

	// Archive w-1 through the real HTTP endpoint -> direction tree omits it.
	archiveReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/sessions/box/w-1/archive", nil)
	archiveReq.Header.Set(assistant.RoleHeader, "full")
	archiveRec := httptest.NewRecorder()
	svc.ServeHTTP(archiveRec, archiveReq)
	if archiveRec.Code != http.StatusOK {
		t.Fatalf("archive w-1: %d %s", archiveRec.Code, archiveRec.Body.String())
	}
	if got := agentIDs(); len(got) != 0 {
		t.Fatalf("agents after archive = %v, want empty", got)
	}

	// Unarchive w-1 -> direction tree restores it.
	unarchiveReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/sessions/box/w-1/unarchive", nil)
	unarchiveReq.Header.Set(assistant.RoleHeader, "full")
	unarchiveRec := httptest.NewRecorder()
	svc.ServeHTTP(unarchiveRec, unarchiveReq)
	if unarchiveRec.Code != http.StatusOK {
		t.Fatalf("unarchive w-1: %d %s", unarchiveRec.Code, unarchiveRec.Body.String())
	}
	if got := agentIDs(); !slices.Equal(got, []string{"w-1"}) {
		t.Fatalf("agents after unarchive = %v, want [w-1]", got)
	}

	// Hub-delete w-1 via fleet.deleted_sessions (after unarchive) -> direction tree omits it even though w-1 stays linked on the todo.
	deletedAt := time.Now().UTC().Add(time.Second)
	delParams, err := json.Marshal(assistantwire.FleetDeletedSessions{
		Deleted: &assistantwire.DeletedSessions{
			Sessions: []assistantwire.DeletedSession{{MachineID: "box", SessionID: "w-1", DeletedAt: deletedAt}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.FleetEvent(t.Context(), assistantwire.EventDeletedSessions, delParams)
	if got := agentIDs(); len(got) != 0 {
		t.Fatalf("agents after hub deletion = %v, want empty", got)
	}

	// New activity after deletion revives w-1 in the direction tree.
	d.mu.Lock()
	d.rows["box"][2].UpdatedAt = deletedAt.Add(time.Minute)
	revived := slices.Clone(d.rows["box"])
	d.mu.Unlock()
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "box", Sessions: revived})
	if got := agentIDs(); !slices.Equal(got, []string{"w-1"}) {
		t.Fatalf("agents after revival = %v, want [w-1]", got)
	}
}

// directionTodoWrites satisfies the todo store seam without allowing this fixture to mutate its seeded rows.
type directionTodoWrites interface {
	CreateTodo(context.Context, db.TodoRow) error
	UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error)
	EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error)
	SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error)
	AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error)
	RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error)
	ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error)
	RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error)
	FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error)
	AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error)
	RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error)
	DeleteTodo(context.Context, string) error
	LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error)
	UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error
	RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error)
	LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error)
	UnlinkTodoAgent(context.Context, string, string, string) error
	UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
	CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
	SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, error)
	ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error)
	SetTodoThread(context.Context, string, db.TodoThread, time.Time) error
	ClearTodoThread(context.Context, string, time.Time) (bool, error)
	SetTodoExternalRun(context.Context, string, assistantwire.TodoExternalRun, time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	GetTodo(context.Context, string) (*db.TodoRow, error)
	ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSource(context.Context, string, db.TodoSource) error
	StopTodoSourceReport(context.Context, string, time.Time) (bool, error)
	PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error)
	ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(context.Context, string) error
	ClearTodoSourcePlan(context.Context, string) (bool, error)
	PutTodoSupervision(context.Context, db.TodoSupervisionRow) error
	ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error)
	LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error
}
