package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// memTodoStore extends g.CompositeStore with in-memory todos, agents, supervision, and feed storage
// so end-to-end direction handoff integration tests run both with and without Postgres.
type memTodoStore struct {
	g.CompositeStore
	tmu             sync.Mutex
	todos           map[string]db.TodoRow
	agents          []db.TodoAgentRow
	sups            map[string]db.TodoSupervisionRow
	feeds           []db.FeedRow
	afterEdit       func(id string, e db.TodoEdit)
	beforeCreate    func(t db.TodoRow)
	afterPutSetting func(key string)
	onSetting       func(key string) error
}

func newMemTodoStore() *memTodoStore {
	return &memTodoStore{
		todos: map[string]db.TodoRow{},
		sups:  map[string]db.TodoSupervisionRow{},
	}
}

func (m *memTodoStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	m.tmu.Lock()
	hook := m.onSetting
	m.tmu.Unlock()
	if hook != nil {
		if err := hook(key); err != nil {
			return false, err
		}
	}
	return m.CompositeStore.Setting(ctx, key, out)
}
func (m *memTodoStore) PutSetting(ctx context.Context, key string, v any) error {
	if err := m.CompositeStore.PutSetting(ctx, key, v); err != nil {
		return err
	}
	m.tmu.Lock()
	hook := m.afterPutSetting
	m.tmu.Unlock()
	if hook != nil {
		hook(key)
	}
	return nil
}
func (m *memTodoStore) PutSettings(ctx context.Context, values map[string]any) error {
	if err := m.CompositeStore.PutSettings(ctx, values); err != nil {
		return err
	}
	m.tmu.Lock()
	hook := m.afterPutSetting
	m.tmu.Unlock()
	if hook != nil {
		for k := range values {
			hook(k)
		}
	}
	return nil
}
func (m *memTodoStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	return m.CompositeStore.SettingWithRevision(ctx, key, out)
}
func (m *memTodoStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	return m.CompositeStore.CompareSettingsRevisions(ctx, expected, values)
}
func (m *memTodoStore) SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	return m.CompositeStore.SettingsPrefix(ctx, prefix)
}
func (m *memTodoStore) CompareSetting(ctx context.Context, key string, revision int64, v any) (bool, error) {
	return m.CompositeStore.CompareSetting(ctx, key, revision, v)
}
func (m *memTodoStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	return m.CompositeStore.UpdateSetting(ctx, key, edit)
}
func (m *memTodoStore) TakeSetting(ctx context.Context, key string, out any) (bool, error) {
	return m.CompositeStore.TakeSetting(ctx, key, out)
}
func (m *memTodoStore) PutPlacement(ctx context.Context, p db.PlacementRow) error {
	return m.CompositeStore.PutPlacement(ctx, p)
}
func (m *memTodoStore) PutModelRouting(ctx context.Context, r db.ModelRoutingRow) error {
	return m.CompositeStore.PutModelRouting(ctx, r)
}
func (m *memTodoStore) CreateTaskPlan(ctx context.Context, r db.TaskPlanRow) error {
	return m.CompositeStore.CreateTaskPlan(ctx, r)
}
func (m *memTodoStore) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	return m.CompositeStore.TaskPlan(ctx, id)
}
func (m *memTodoStore) TaskPlansByID(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	return m.CompositeStore.TaskPlansByID(ctx, ids)
}
func (m *memTodoStore) TaskPlans(ctx context.Context, conv string) ([]db.TaskPlanRow, error) {
	return m.CompositeStore.TaskPlans(ctx, conv)
}
func (m *memTodoStore) UpdateTaskPlan(ctx context.Context, id, state, msg string, tasks json.RawMessage, at time.Time) (bool, error) {
	return m.CompositeStore.UpdateTaskPlan(ctx, id, state, msg, tasks, at)
}
func (m *memTodoStore) AppendFeed(_ context.Context, r db.FeedRow) error {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	m.feeds = append(m.feeds, r)
	return nil
}
func (m *memTodoStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}
func (m *memTodoStore) FeedItem(context.Context, string) (*db.FeedRow, error) { return nil, nil }
func (m *memTodoStore) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}
func (m *memTodoStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}
func (m *memTodoStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	out := make([]db.TodoRow, 0, len(m.todos))
	for _, r := range m.todos {
		out = append(out, r)
	}
	return out, nil
}
func (m *memTodoStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (m *memTodoStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	return slices.Clone(m.agents), nil
}
func (m *memTodoStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return map[string]db.TodoThread{}, nil
}
func (m *memTodoStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return map[string]db.TodoSource{}, nil
}
func (m *memTodoStore) CreateTodo(_ context.Context, t db.TodoRow) error {
	m.tmu.Lock()
	hook := m.beforeCreate
	m.tmu.Unlock()
	if hook != nil {
		hook(t)
	}
	m.tmu.Lock()
	defer m.tmu.Unlock()
	m.todos[t.ID] = t
	return nil
}
func (m *memTodoStore) GetTodo(_ context.Context, id string) (*db.TodoRow, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	return &r, nil
}
func (m *memTodoStore) EditTodo(_ context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	m.tmu.Lock()
	r, ok := m.todos[id]
	if !ok {
		m.tmu.Unlock()
		return nil, db.ErrTodoNotFound
	}
	if e.Origin != nil {
		r.Origin = *e.Origin
	}
	if e.DirectionID != nil {
		r.DirectionID = *e.DirectionID
		r.DirectionStored = true
	}
	if e.ConversationID != nil {
		r.ConversationID = *e.ConversationID
	}
	r.UpdatedAt = updatedAt
	m.todos[id] = r
	hook := m.afterEdit
	m.tmu.Unlock()
	if hook != nil {
		hook(id, e)
	}
	return &r, nil
}
func (m *memTodoStore) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, _ ...*db.TodoRun) ([]string, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	m.agents = append(m.agents, db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID, Title: title, Cwd: cwd,
		Agent: agent, StartError: startError, Source: source, Via: via, LinkedAt: linkedAt,
	})
	return nil, nil
}
func (m *memTodoStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(m.sups))
	for _, r := range m.sups {
		out = append(out, r)
	}
	return out, nil
}
func (m *memTodoStore) PutTodoSupervision(_ context.Context, r db.TodoSupervisionRow) error {
	m.tmu.Lock()
	defer m.tmu.Unlock()
	m.sups[r.TodoID] = r
	if r.StateGuard.DirectionID != nil {
		if t, ok := m.todos[r.TodoID]; ok {
			t.DirectionID = *r.StateGuard.DirectionID
			t.DirectionStored = true
			m.todos[r.TodoID] = t
		}
	}
	return nil
}
func (m *memTodoStore) ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (m *memTodoStore) LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error {
	return nil
}
func (m *memTodoStore) UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (m *memTodoStore) SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (m *memTodoStore) AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (m *memTodoStore) RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (m *memTodoStore) SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (m *memTodoStore) ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, nil
}
func (m *memTodoStore) RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (m *memTodoStore) FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error) {
	return nil, nil
}
func (m *memTodoStore) AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (m *memTodoStore) RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	return nil, nil, nil
}
func (m *memTodoStore) DeleteTodo(context.Context, string) error { return nil }
func (m *memTodoStore) LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error) {
	return "", nil
}
func (m *memTodoStore) UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error {
	return nil
}
func (m *memTodoStore) RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error) {
	return false, nil
}
func (m *memTodoStore) LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (m *memTodoStore) AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error) {
	return false, nil, nil
}
func (m *memTodoStore) UnlinkTodoAgent(context.Context, string, string, string) error { return nil }
func (m *memTodoStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}
func (m *memTodoStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (m *memTodoStore) InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error) {
	return false, nil
}
func (m *memTodoStore) CommitTodoAnswer(ctx context.Context, id string, decisions []db.TodoDecisionRow, settings map[string]any, at time.Time) (*db.TodoRow, []db.TodoDecisionRow, error) {
	if len(settings) > 0 {
		if err := m.PutSettings(ctx, settings); err != nil {
			return nil, nil, err
		}
	}
	m.tmu.Lock()
	defer m.tmu.Unlock()
	r, ok := m.todos[id]
	if !ok {
		return nil, nil, db.ErrTodoNotFound
	}
	r.UpdatedAt = at
	m.todos[id] = r
	return &r, decisions, nil
}
func (m *memTodoStore) SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, error) {
	return nil, nil
}
func (m *memTodoStore) ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (m *memTodoStore) SetTodoThread(context.Context, string, db.TodoThread, time.Time) error {
	return nil
}
func (m *memTodoStore) ClearTodoThread(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (m *memTodoStore) SetTodoExternalRun(context.Context, string, w.TodoExternalRun, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (m *memTodoStore) CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error) {
	return nil, nil
}
func (m *memTodoStore) ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (m *memTodoStore) SetTodoSource(context.Context, string, db.TodoSource) error { return nil }
func (m *memTodoStore) StopTodoSourceReport(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (m *memTodoStore) PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error) {
	return false, nil
}
func (m *memTodoStore) ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error) {
	return 0, "", false, false, nil
}
func (m *memTodoStore) ReleaseTodoSourceReport(context.Context, string) error { return nil }
func (m *memTodoStore) ClearTodoSourcePlan(context.Context, string) (bool, error) {
	return false, nil
}

type handoffNode struct {
	*g.Node
	mu             sync.Mutex
	handoffSummary string
	handoffRecent  []map[string]string
	nextStartID    string
	beforeStart    func()
	startErr       error
	startedParams  []map[string]any
	cacheCleared   []string
	sentTo         []string
}

func (n *handoffNode) DeviceCall(ctx context.Context, p w.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case w.DeviceAssistantHandoff:
		n.mu.Lock()
		summary := n.handoffSummary
		recent := slices.Clone(n.handoffRecent)
		n.mu.Unlock()
		return json.Marshal(map[string]any{"summary": summary, "recent": recent})
	case w.DeviceAssistantPrepare:
		return json.RawMessage(`{"cwd":"/home/u/.persona/assistant"}`), nil
	case w.DeviceAssistantSend:
		if n.beforeStart != nil {
			n.beforeStart()
		}
		var params map[string]any
		_ = json.Unmarshal(p.Params, &params)
		n.mu.Lock()
		if n.startErr != nil {
			err := n.startErr
			n.mu.Unlock()
			return nil, err
		}
		n.startedParams = append(n.startedParams, params)
		sid, _ := params["session_id"].(string)
		if sid == "" {
			sid = n.nextStartID
			if sid == "" {
				sid = "dir-next-0001"
			}
			n.Rows = append(n.Rows, proto.Session{
				MachineID: n.Machine, SessionID: sid, Cwd: "/home/u/.persona/assistant",
				Title: sid, Status: proto.StatusIdle, Assistant: true, Launcher: "claude", Agent: "claude",
			})
		} else {
			n.sentTo = append(n.sentTo, sid)
		}
		n.mu.Unlock()
		return json.Marshal(map[string]any{"session_id": sid, "permission_mode": proto.ModeBypass})
	case "assistant.cache_clear":
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &in)
		n.mu.Lock()
		n.cacheCleared = append(n.cacheCleared, in.SessionID)
		n.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil
	}
	return n.Node.DeviceCall(ctx, p)
}

type handoffDevices struct {
	node *handoffNode
}

var _ assistant.Devices = (*handoffDevices)(nil)

func (d *handoffDevices) Hello(json.RawMessage)              {}
func (d *handoffDevices) BusUp()                             {}
func (d *handoffDevices) SetKeep(map[string][]string)        {}
func (d *handoffDevices) Event(string, json.RawMessage) bool { return false }
func (d *handoffDevices) Handler(next http.Handler) http.Handler {
	return next
}
func (d *handoffDevices) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}
func (d *handoffDevices) Has(id string) bool           { return id == d.node.Machine }
func (d *handoffDevices) Canonical(id string) string   { return id }
func (d *handoffDevices) ConnectedNodeIDs() []string   { return []string{d.node.Machine} }
func (d *handoffDevices) ConnectedAt(string) time.Time { return time.Time{} }
func (d *handoffDevices) Watched(string, string) bool  { return false }
func (d *handoffDevices) MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool) {
	return nil, nil, nil
}
func (d *handoffDevices) Usage() w.UsageSummary { return w.UsageSummary{} }
func (d *handoffDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}
func (d *handoffDevices) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (d *handoffDevices) UsageGatewayAccounts() proto.GatewayAccounts {
	return proto.GatewayAccounts{}
}
func (d *handoffDevices) UsageGatewaySourceForURL(string) (string, bool)     { return "", false }
func (d *handoffDevices) GatewayRetryAt(string, string, time.Time) time.Time { return time.Time{} }
func (d *handoffDevices) Follow(context.Context, string, string, bool) error { return nil }
func (d *handoffDevices) SetAttention(link.Attention)                        {}
func (d *handoffDevices) LinkRang(context.Context, string, time.Duration) bool {
	return false
}
func (d *handoffDevices) HeldMessages(string, i18n.Lang) map[string][]proto.UndeliveredMessage {
	return nil
}
func (d *handoffDevices) HeldRetry(context.Context, string, string) (bool, error)  { return false, nil }
func (d *handoffDevices) HeldDelete(context.Context, string, string) (bool, error) { return false, nil }
func (d *handoffDevices) AgentTransfer(context.Context, devices.AgentTransfer) (devices.AgentTransferResult, error) {
	return devices.AgentTransferResult{}, errors.New("unused")
}
func (d *handoffDevices) Shown(string) (devices.Shown, bool) { return devices.Shown{}, false }
func (d *handoffDevices) List() []devices.Summary {
	return []devices.Summary{{ID: d.node.Machine, Name: "Mac", Home: "/home/u", Online: true, Reachable: true}}
}
func (d *handoffDevices) Summary(id string) (devices.Summary, bool) {
	if id != d.node.Machine {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: d.node.Machine, Name: "Mac", Home: "/home/u", Online: true, Reachable: true}, true
}
func (d *handoffDevices) Sessions(id string) ([]proto.Session, bool) {
	if id != d.node.Machine {
		return nil, false
	}
	d.node.mu.Lock()
	defer d.node.mu.Unlock()
	return slices.Clone(d.node.Rows), true
}
func (d *handoffDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	return append(dst, rows...), ok
}
func (d *handoffDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	rows, ok := d.Sessions(id)
	out := rows[:0]
	for i := range rows {
		if keep(&rows[i]) {
			out = append(out, rows[i])
		}
	}
	return out, ok
}
func (d *handoffDevices) Session(id, session string) (proto.Session, bool) {
	rows, ok := d.Sessions(id)
	if !ok {
		return proto.Session{}, false
	}
	for _, row := range rows {
		if row.SessionID == session {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *handoffDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.node.DeviceCall(ctx, w.DeviceCall{Device: id, Method: method, Params: params})
}

func newHandoffService(t *testing.T, store assistant.Store, sessions ...proto.Session) (*assistant.Service, *handoffNode) {
	t.Helper()
	base := g.Inventory("mac")
	base.Rows = sessions
	hn := &handoffNode{Node: base}
	svc := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return store },
		Hub:     hn,
		Devices: &handoffDevices{node: hn},
		Modules: []modapi.Module{},
	})
	return svc, hn
}

func idleAssistant(id string) proto.Session {
	return proto.Session{
		MachineID: "mac", SessionID: id, Cwd: "/home/u/.persona/assistant",
		Title: id, Status: proto.StatusIdle, Assistant: true, Launcher: "claude", Agent: "claude",
	}
}

func codingAgent(id, status string) proto.Session {
	return proto.Session{
		MachineID: "mac", SessionID: id, Cwd: "/home/u/work/repo",
		Title: id, Status: status, Assistant: false, Launcher: "claude", Agent: "claude",
	}
}

func seedProfileRaw(t *testing.T, store assistant.Store, mainID string, leaders []string) {
	t.Helper()
	g.Put(t, store, settings.ProfileKey, map[string]any{
		"machine_id": "mac",
		"main":       mainID,
		"leaders":    leaders,
	})
}

func readLeaderIDs(t *testing.T, store assistant.Store) []string {
	t.Helper()
	raw := g.Read[map[string]any](t, store, settings.ProfileKey)
	items, _ := raw["leaders"].([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func postHandoff(t *testing.T, svc http.Handler, oldID string, req w.DirectionHandoffRequest, wantCode int) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/directions/"+oldID+"/handoff", bytes.NewReader(body))
	httpReq.Header.Set(w.RoleHeader, "full")
	httpReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httpReq)
	if rec.Code != wantCode {
		t.Fatalf("POST handoff %s: status %d, want %d; body: %s", oldID, rec.Code, wantCode, rec.Body.String())
	}
	return rec
}

func getLeadersView(t *testing.T, svc http.Handler) []map[string]any {
	t.Helper()
	httpReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/leaders", nil)
	httpReq.Header.Set(w.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET leaders: status %d; body: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Items []map[string]any `json:"leaders"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode leaders: %v", err)
	}
	return out.Items
}

func TestDirectionHandoffContextMetadataAndSlotAtomicity(t *testing.T) {
	ctx := t.Context()

	t.Run("fresh replacement with prompt carries context, metadata, pin, and slot", func(t *testing.T) {
		store := newMemTodoStore()
		seedProfileRaw(t, store, "main-0001", []string{"dir-a", "dir-c"})
		now := time.Now().UTC().Truncate(time.Second)
		g.Put(t, store, settings.DirectionsKey, map[string]any{
			"dir-a": map[string]any{
				"machine_id":         "mac",
				"project":            "persona",
				"by":                 "user",
				"at":                 now.Add(-time.Hour),
				"name":               "Release Ops",
				"name_by":            "user",
				"notes":              "Verify signed artifacts before promoting.",
				"notes_at":           now.Add(-30 * time.Minute),
				"auto_review_policy": w.AutoReviewPolicyBeforeLeader,
				"progress": map[string]any{
					"at":      now.Add(-10 * time.Minute),
					"summary": "RC2 built and waiting on soak.",
				},
			},
			"dir-c": map[string]any{
				"machine_id": "mac",
				"project":    "other",
				"by":         "user",
				"at":         now.Add(-time.Hour),
				"name":       "Other Track",
				"name_by":    "user",
			},
		})
		g.Put(t, store, models.DirectionPinsKey, map[string]w.ModelDirectionPin{
			"dir-a": {DirectionID: "dir-a", Provider: "launcher.claude", Model: "claude-sonnet-4-6"},
		})

		svc, hn := newHandoffService(t, store, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-c"))
		hn.handoffSummary = "Compaction summary: RC2 passed smoke tests; waiting on MR #42."
		hn.handoffRecent = []map[string]string{
			{"role": "user", "text": "Keep watching MR #42."},
			{"role": "assistant", "text": "Parked on MR #42 merge."},
		}
		hn.nextStartID = "dir-a-v2"

		rec := postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{
			Prompt: "Continue supervising the release.",
		}, http.StatusOK)
		var resp w.DirectionHandoffResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.OK || resp.OldConversationID != "dir-a" || resp.NewConversationID != "dir-a-v2" ||
			!resp.Carried || !resp.Archived || resp.DirectionName != "Release Ops" || resp.Project != "persona" {
			t.Fatalf("unexpected handoff response: %+v", resp)
		}

		// Verify replacement slot order: dir-a replaced in-place at index 0, dir-c stays at index 1.
		gotLeaders := readLeaderIDs(t, store)
		if !slices.Equal(gotLeaders, []string{"dir-a-v2", "dir-c"}) {
			t.Fatalf("leaders = %v, want [dir-a-v2 dir-c]", gotLeaders)
		}

		// Verify assistant.send received rendered handoff context and leader supervision role.
		hn.mu.Lock()
		if len(hn.startedParams) != 1 {
			hn.mu.Unlock()
			t.Fatalf("expected 1 assistant.send start, got %d", len(hn.startedParams))
		}
		startParams := hn.startedParams[0]
		cleared := slices.Clone(hn.cacheCleared)
		hn.mu.Unlock()
		text, _ := startParams["text"].(string)
		if !strings.Contains(text, "Compaction summary: RC2 passed smoke tests") ||
			!strings.Contains(text, "Keep watching MR #42.") ||
			!strings.Contains(text, "Release Ops") ||
			!strings.Contains(text, "Continue supervising the release.") {
			t.Fatalf("start prompt missing carried handoff context:\n%s", text)
		}
		if role, _ := startParams["supervision_role"].(string); role != "leader" {
			t.Fatalf("expected replacement started with supervision_role=leader, got %q", role)
		}
		if !slices.Contains(cleared, "dir-a") {
			t.Fatalf("expected cache_clear for archived dir-a, got %v", cleared)
		}

		// Verify direction metadata preserved on dir-a-v2 and old dir-a ended + archived.
		dirs := g.Read[map[string]map[string]any](t, store, settings.DirectionsKey)
		newDir := dirs["dir-a-v2"]
		oldDir := dirs["dir-a"]
		if newDir == nil || newDir["name"] != "Release Ops" || newDir["project"] != "persona" ||
			newDir["notes"] != "Verify signed artifacts before promoting." ||
			newDir["auto_review_policy"] != string(w.AutoReviewPolicyBeforeLeader) ||
			newDir["ended_at"] != nil {
			t.Fatalf("new direction metadata not preserved: %+v", newDir)
		}
		if oldDir == nil || oldDir["ended_at"] == nil {
			t.Fatalf("old direction should be marked ended: %+v", oldDir)
		}
		archived := g.Read[map[string]any](t, store, archive.Key)
		if archived["dir-a"] == nil {
			t.Fatalf("old direction dir-a should be archived: %+v", archived)
		}

		// Verify direction model pin migrated from dir-a to dir-a-v2.
		pins := g.Read[map[string]w.ModelDirectionPin](t, store, models.DirectionPinsKey)
		if _, oldHas := pins["dir-a"]; oldHas {
			t.Fatalf("old direction pin should have been removed: %+v", pins)
		}
		if pin := pins["dir-a-v2"]; pin.Provider != "launcher.claude" || pin.Model != "claude-sonnet-4-6" || pin.DirectionID != "dir-a-v2" {
			t.Fatalf("direction model pin not migrated: %+v", pin)
		}
	})

	t.Run("existing target conversation receives pending handoff context on first SendParams", func(t *testing.T) {
		store := newMemTodoStore()
		seedProfileRaw(t, store, "main-0001", []string{"dir-a"})
		g.Put(t, store, settings.DirectionsKey, map[string]any{
			"dir-a": map[string]any{"machine_id": "mac", "project": "persona", "by": "user", "at": time.Now().UTC(), "name": "Backend"},
		})

		svc, hn := newHandoffService(t, store, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("conv-b"))
		hn.handoffSummary = "Summary from old backend direction"
		hn.handoffRecent = []map[string]string{{"role": "user", "text": "Finish API migration."}}

		rec := postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{
			TargetConversationID: "conv-b",
		}, http.StatusOK)
		var resp w.DirectionHandoffResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.NewConversationID != "conv-b" || !resp.Carried {
			t.Fatalf("unexpected response: %+v", resp)
		}
		firstParams, err := svc.SendParams(ctx, assistant.SendParams{
			MachineID: "mac", SessionID: "conv-b",
			Params: map[string]any{"text": "Pick up the migration"},
		})
		if err != nil {
			t.Fatalf("first SendParams failed: %v", err)
		}
		firstText, _ := firstParams["text"].(string)
		if !strings.Contains(firstText, "Summary from old backend direction") ||
			!strings.Contains(firstText, "Finish API migration.") ||
			!strings.Contains(firstText, "Pick up the migration") {
			t.Fatalf("first message to replacement missing handoff context:\n%s", firstText)
		}
		secondParams, err := svc.SendParams(ctx, assistant.SendParams{
			MachineID: "mac", SessionID: "conv-b",
			Params: map[string]any{"text": "Second message"},
		})
		if err != nil {
			t.Fatalf("second SendParams failed: %v", err)
		}
		if secondText, _ := secondParams["text"].(string); strings.Contains(secondText, "Summary from old backend direction") || secondText != "Second message" {
			t.Fatalf("second message should not replay handoff context: %q", secondText)
		}
	})
	t.Run("old_conversation keep swaps slot without archiving old direction", func(t *testing.T) {
		store := newMemTodoStore()
		seedProfileRaw(t, store, "main-0001", []string{"dir-a"})
		g.Put(t, store, settings.DirectionsKey, map[string]any{
			"dir-a": map[string]any{"machine_id": "mac", "project": "persona", "by": "user", "at": time.Now().UTC(), "name": "KeepOld"},
		})
		svc, hn := newHandoffService(t, store, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("conv-b"))
		rec := postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{
			TargetConversationID: "conv-b",
			Carry:                w.DirectionHandoffCarryNone,
			OldConversation:      w.DirectionHandoffOldKeep,
		}, http.StatusOK)
		var resp w.DirectionHandoffResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.OK || resp.Archived || resp.Carried {
			t.Fatalf("expected archived=false carried=false, got %+v", resp)
		}
		if got := readLeaderIDs(t, store); !slices.Equal(got, []string{"conv-b"}) {
			t.Fatalf("leaders = %v, want [conv-b]", got)
		}
		var archived map[string]any
		if ok, _ := store.Setting(ctx, archive.Key, &archived); ok && archived["dir-a"] != nil {
			t.Fatalf("dir-a should not be archived when old_conversation=keep: %+v", archived)
		}
		wantPins(t, profile(t, store), "dir-a")
		hn.mu.Lock()
		cleared := slices.Clone(hn.cacheCleared)
		hn.mu.Unlock()
		if slices.Contains(cleared, "dir-a") {
			t.Fatalf("cache_clear should not run when old_conversation=keep: %v", cleared)
		}
	})
}

func TestDirectionHandoffTransfersOpenTodosAndPreservesClosedHistory(t *testing.T) {
	ctx := t.Context()
	store := newMemTodoStore()
	seedProfileRaw(t, store, "main-0001", []string{"dir-a", "dir-c"})
	now := time.Now().UTC().Truncate(time.Second)
	closedAt := now.Add(-2 * time.Hour)
	g.Put(t, store, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "project": "persona", "by": "user", "at": now.Add(-time.Hour), "name": "Release"},
		"dir-c": map[string]any{"machine_id": "mac", "project": "other", "by": "user", "at": now.Add(-time.Hour), "name": "Other"},
	})

	todos := []db.TodoRow{
		{ID: "todo_working", Title: "Watch release pipeline", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_parked", Title: "Wait on MR #42", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_review", Title: "Review patch", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_needs_user", Title: "Choose rollout window", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_idle_failed", Title: "Retry failed start", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, StartError: "node offline", DoneAt: &now, CreatedAt: now},
		{ID: "todo_planned", Title: "Follow-up deploy", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, ConversationID: "dir-a", CreatedAt: now},
		{ID: "todo_labeled_no_origin", Title: "Manual direction-labeled task", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_closed", Title: "Historical completed task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, DoneAt: &closedAt, CreatedAt: closedAt.Add(-time.Hour)},
		{ID: "todo_dir_c", Title: "Other direction task", Origin: "dir-c", DirectionID: "dir-c", DirectionStored: true, CreatedAt: now},
		{ID: "todo_main", Title: "Main task", Origin: "main-0001", CreatedAt: now},
	}
	for _, row := range todos {
		if err := store.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range [][2]string{
		{"todo_working", "agent-working"},
		{"todo_parked", "agent-parked"},
		{"todo_review", "agent-review"},
		{"todo_needs_user", "agent-decide"},
	} {
		if _, err := store.LinkTodoAgentWithSource(ctx, link[0], "mac", link[1], link[1], "/home/u/work/repo", "claude", "", "", "", now); err != nil {
			t.Fatal(err)
		}
	}
	parkUntil := now.Add(time.Hour)
	parkedReviews, _ := json.Marshal([]map[string]any{{
		"at": now.Add(-5 * time.Minute), "verdict": "parked", "reason": "Waiting on MR #42",
		"waiting_on": "external_event", "until": parkUntil, "parks": 1,
	}})
	sups := []db.TodoSupervisionRow{
		{TodoID: "todo_working", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_parked", Supervisor: "dir-a", SupervisorSource: "plan", State: "parked", Reviews: parkedReviews, UpdatedAt: now},
		{TodoID: "todo_review", Supervisor: "dir-a", SupervisorSource: "plan", State: "pending_review", UpdatedAt: now},
		{TodoID: "todo_needs_user", Supervisor: "dir-a", SupervisorSource: "plan", State: "needs_user", UpdatedAt: now},
		{TodoID: "todo_idle_failed", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_closed", Supervisor: "dir-a", SupervisorSource: "plan", State: "accepted", UpdatedAt: closedAt},
		{TodoID: "todo_dir_c", Supervisor: "dir-c", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_main", Supervisor: "main-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
	}
	for _, sup := range sups {
		if err := store.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}

	svc, _ := newHandoffService(t, store,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"), idleAssistant("dir-c"),
		codingAgent("agent-working", proto.StatusWorking),
		codingAgent("agent-parked", proto.StatusIdle),
		codingAgent("agent-review", proto.StatusIdle),
		codingAgent("agent-decide", proto.StatusIdle),
	)

	rec := postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{
		TargetConversationID: "dir-b",
	}, http.StatusOK)
	var resp w.DirectionHandoffResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TransferredTodos != 7 {
		t.Fatalf("TransferredTodos = %d, want 7", resp.TransferredTodos)
	}

	loadedTodos, _ := store.ListTodos(ctx)
	byID := map[string]db.TodoRow{}
	for _, row := range loadedTodos {
		byID[row.ID] = row
	}
	loadedSups, _ := store.ListTodoSupervision(ctx)
	supByID := map[string]db.TodoSupervisionRow{}
	for _, sup := range loadedSups {
		supByID[sup.TodoID] = sup
	}

	for _, id := range []string{"todo_working", "todo_parked", "todo_review", "todo_needs_user", "todo_idle_failed"} {
		sup := supByID[id]
		if sup.Supervisor != "dir-b" || sup.SupervisorSource != "explicit" {
			t.Errorf("%s supervision = (%q, %q), want (dir-b, explicit)", id, sup.Supervisor, sup.SupervisorSource)
		}
		row := byID[id]
		if row.Origin != "dir-b" || row.DirectionID != "dir-b" {
			t.Errorf("%s row origin/direction = (%q, %q), want (dir-b, dir-b)", id, row.Origin, row.DirectionID)
		}
	}
	if supByID["todo_parked"].State != "parked" {
		t.Fatalf("parked todo lost parked state: %q", supByID["todo_parked"].State)
	}
	// Unstarted planned todo and manual no-origin direction-labeled todo moved cleanly to dir-b.
	if p := byID["todo_planned"]; p.Origin != "dir-b" || p.DirectionID != "dir-b" || p.ConversationID != "dir-b" {
		t.Fatalf("planned todo not updated: origin=%q dir=%q conv=%q", p.Origin, p.DirectionID, p.ConversationID)
	}
	if m := byID["todo_labeled_no_origin"]; m.DirectionID != "dir-b" || m.Origin != "" {
		t.Fatalf("no-origin direction-labeled todo not updated: origin=%q dir=%q", m.Origin, m.DirectionID)
	}
	// Verify zero fallback to main: no handover feed card was written to main-0001 or dir-a.
	store.tmu.Lock()
	feeds := slices.Clone(store.feeds)
	store.tmu.Unlock()
	for _, f := range feeds {
		if f.Conversation == "main-0001" || f.Conversation == "dir-a" {
			t.Fatalf("unexpected feed write to %q during handoff: %+v", f.Conversation, f)
		}
	}
	// Historical closed todo stays completely untouched on dir-a.
	if c := byID["todo_closed"]; c.Origin != "dir-a" || c.DirectionID != "dir-a" {
		t.Fatalf("closed historical todo should remain on dir-a: origin=%q dir=%q", c.Origin, c.DirectionID)
	}
	if cs := supByID["todo_closed"]; cs.Supervisor != "dir-a" {
		t.Fatalf("closed historical todo supervision should remain dir-a, got %q", cs.Supervisor)
	}
	// Sibling direction C and main todos stay untouched.
	if supByID["todo_dir_c"].Supervisor != "dir-c" || supByID["todo_main"].Supervisor != "main-0001" {
		t.Fatalf("unrelated supervisors changed: dir_c=%q main=%q", supByID["todo_dir_c"].Supervisor, supByID["todo_main"].Supervisor)
	}

	// Bound live and parked Agents stay attached and new direction dir-b can immediately govern them
	// (no permission-denied when calling agent_transfer!).
	res := svc.Tool(ctx, assistant.ToolCall{
		MachineID: "mac", SessionID: "dir-b", Name: "agent_transfer",
		Arguments: json.RawMessage(`{"machine":"mac","session_id":"agent-working","supervisor":"dir-c"}`),
	})
	if res.IsError {
		t.Fatalf("new direction dir-b should own transferred task, got agent_transfer error: %s", res.Content)
	}
	loadedSups, _ = store.ListTodoSupervision(ctx)
	for _, sup := range loadedSups {
		if sup.TodoID == "todo_working" && sup.Supervisor != "dir-c" {
			t.Fatalf("expected agent_transfer by dir-b to move todo_working to dir-c, got %q", sup.Supervisor)
		}
	}
}

func TestDirectionHandoffRoutesPendingNeedsUserSignalsAndParkedWakeups(t *testing.T) {
	ctx := t.Context()
	store := newMemTodoStore()
	seedProfileRaw(t, store, "main-0001", []string{"dir-a"})
	now := time.Now().UTC().Truncate(time.Second)
	g.Put(t, store, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "project": "persona", "by": "user", "at": now.Add(-time.Hour), "name": "Ops"},
	})

	for _, row := range []db.TodoRow{
		{ID: "todo_park_due", Title: "Parked due task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_pr_merged", Title: "PR merged task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_wake_on", Title: "Wake on reply task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_needs_user", Title: "Needs user decision", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
		{ID: "todo_working", Title: "Working agent task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now},
	} {
		if err := store.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, "todo_working", "mac", "agent-live", "agent-live", "/home/u/work/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}
	for _, sup := range []db.TodoSupervisionRow{
		{TodoID: "todo_park_due", Supervisor: "dir-a", SupervisorSource: "plan", State: "parked", UpdatedAt: now},
		{TodoID: "todo_pr_merged", Supervisor: "dir-a", SupervisorSource: "plan", State: "parked", UpdatedAt: now},
		{TodoID: "todo_wake_on", Supervisor: "dir-a", SupervisorSource: "plan", State: "pending_review", UpdatedAt: now},
		{TodoID: "todo_needs_user", Supervisor: "dir-a", SupervisorSource: "plan", State: "needs_user", UpdatedAt: now},
		{TodoID: "todo_working", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: now},
	} {
		if err := store.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}

	// Seed an open needs_user acceptance ask raised by dir-a.
	g.Put(t, store, "assistant.acceptance", map[string]any{
		"todo_needs_user": map[string]any{
			"conclusion":   true,
			"outcome":      "decide",
			"reason":       "Pick deploy window",
			"recommend":    "Tonight",
			"asked_at":     now.Add(-5 * time.Minute),
			"for_briefing": true,
			"raised_by":    "dir-a",
			"options": []map[string]any{
				{"label": "Tonight", "leads_to": "Deploy tonight"},
				{"label": "Tomorrow", "leads_to": "Deploy tomorrow"},
			},
		},
	})

	// Seed untried supervision signals queued on old direction dir-a covering parked_due, pr_merged,
	// wake_on/watch review wake, needs_user decision_reply, agent report, and agent_send reply wait.
	queuedSignals := []map[string]any{
		{"todo": "todo_park_due", "kind": "parked_due", "key": "parked@1", "to": "dir-a"},
		{"todo": "todo_pr_merged", "kind": "pr_merged", "key": "pr#42@merged", "to": "dir-a"},
		{"todo": "todo_wake_on", "kind": "review", "key": "rev@1", "to": "dir-a", "recipient": "dir-a", "park_wake": true},
		{"todo": "todo_needs_user", "kind": "decision_reply", "key": "reply@1", "to": "dir-a"},
		{"todo": "todo_working", "kind": "report", "key": "report@1", "to": "dir-a"},
		{"todo": "todo_working", "kind": "agent_send_replies", "key": "send@1", "to": "dir-a"},
	}
	signalsJSON, _ := json.Marshal(queuedSignals)
	g.Put(t, store, "assistant.relay", map[string]any{
		"queue": map[string]any{
			"dir-a": []map[string]any{{
				"from":    "supervise",
				"tool":    "supervise",
				"text":    "queued supervision digest",
				"signals": string(signalsJSON),
				"at":      now,
			}},
		},
		"supervise_pending": map[string]any{},
	})

	// Seed a pending scheduled one-off wake_on follow-up bound to dir-a.
	g.Put(t, store, schedule.TasksKey, []schedule.Task{{
		ID:        "sched_wake_1",
		Title:     "Wait for reviewer reply",
		Prompt:    "Check reply and resume task",
		Repeat:    schedule.RepeatOnce,
		At:        now.Add(2 * time.Hour),
		Enabled:   true,
		MachineID: "mac",
		SessionID: "dir-a",
		WakeOn:    &schedule.TaskWakeOn{Source: "lark", Chat: "oc_123"},
	}})

	svc, _ := newHandoffService(t, store,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"),
		codingAgent("agent-live", proto.StatusWorking),
	)

	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{
		TargetConversationID: "dir-b",
	}, http.StatusOK)

	// 1. All queued signals on dir-a must be cleared from dir-a's queue and retargeted in supervise_pending to dir-b.
	relays := g.Read[struct {
		Queue            map[string][]json.RawMessage `json:"queue"`
		SupervisePending map[string]struct {
			Todo      string `json:"todo"`
			Kind      string `json:"kind"`
			To        string `json:"to"`
			Recipient string `json:"recipient"`
		} `json:"supervise_pending"`
	}](t, store, "assistant.relay")
	if len(relays.Queue["dir-a"]) != 0 {
		t.Fatalf("archived dir-a still has queued supervision relays: %v", relays.Queue["dir-a"])
	}
	wantKinds := map[[2]string]string{
		{"todo_park_due", "parked_due"}:        "dir-b",
		{"todo_pr_merged", "pr_merged"}:        "dir-b",
		{"todo_wake_on", "review"}:             "dir-b",
		{"todo_needs_user", "decision_reply"}:  "dir-b",
		{"todo_working", "report"}:             "dir-b",
		{"todo_working", "agent_send_replies"}: "dir-b",
	}
	seen := map[[2]string]struct {
		To        string
		Recipient string
	}{}
	for _, sig := range relays.SupervisePending {
		if sig.To == "dir-a" || sig.To == "main-0001" || sig.Recipient == "dir-a" || sig.Recipient == "main-0001" {
			t.Errorf("signal %+v leaked to old direction or main", sig)
		}
		seen[[2]string{sig.Todo, sig.Kind}] = struct {
			To        string
			Recipient string
		}{To: sig.To, Recipient: sig.Recipient}
	}
	for key, wantTo := range wantKinds {
		got, ok := seen[key]
		if !ok {
			t.Errorf("missing retargeted signal %v in supervise_pending (have: %+v)", key, relays.SupervisePending)
			continue
		}
		if got.To != wantTo {
			t.Errorf("signal %v routed to %q, want %q", key, got.To, wantTo)
		}
		if key[1] == "review" && got.Recipient != wantTo {
			t.Errorf("review signal %v recipient = %q, want %q", key, got.Recipient, wantTo)
		}
	}

	// 2. Ask.RaisedBy updated from dir-a to dir-b.
	asks := g.Read[map[string]map[string]any](t, store, "assistant.acceptance")
	if got := asks["todo_needs_user"]["raised_by"]; got != "dir-b" {
		t.Fatalf("acceptAsk.raised_by = %v, want dir-b", got)
	}

	// 3. Pending scheduled wake_on follow-up migrated from dir-a to dir-b.
	schedTasks := g.Read[[]schedule.Task](t, store, schedule.TasksKey)
	if len(schedTasks) != 1 || schedTasks[0].SessionID != "dir-b" {
		t.Fatalf("scheduled wake_on follow-up not migrated to dir-b: %+v", schedTasks)
	}

	// 4. Post-handoff: live agent report_to_supervisor via NodeRequest("mcp.call") routes to dir-b, never dir-a or main-0001.
	g.Put(t, store, "assistant.relay", map[string]any{"queue": map[string]any{}, "supervise_pending": map[string]any{}})
	svc2, hn2 := newHandoffService(t, store,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"),
		codingAgent("agent-live", proto.StatusWorking),
	)
	mcpParams, _ := json.Marshal(map[string]any{
		"session_id": "agent-live",
		"name":       "report_to_supervisor",
		"args":       map[string]any{"kind": "question", "text": "Release build green — ready to tag RC3?"},
		"assistant":  false,
	})
	rawRes, handled, err := svc2.NodeRequest(ctx, "mac", "mcp.call", mcpParams)
	if err != nil || !handled {
		t.Fatalf("post-handoff report_to_supervisor NodeRequest failed: handled=%v err=%v", handled, err)
	}
	if reportRes, ok := rawRes.(proto.ToolResult); !ok || reportRes.IsError {
		t.Fatalf("post-handoff report_to_supervisor tool error: %#v", rawRes)
	}

	// 5. Post-handoff: owner responding to the needs_user decision card via POST /api/v1/todos/{id}/accept
	// routes the resulting owner_cannot_answer signal to dir-b, never dir-a or main-0001.
	acceptBody, _ := json.Marshal(map[string]any{"response": "decide_yourself", "asked_at": now.Add(-5 * time.Minute)})
	acceptReq := httptest.NewRequest(http.MethodPost, "/api/v1/todos/todo_needs_user/accept",
		bytes.NewReader(acceptBody))
	acceptReq.Header.Set(w.RoleHeader, "full")
	acceptReq.Header.Set("Content-Type", "application/json")
	acceptRec := httptest.NewRecorder()
	svc2.ServeHTTP(acceptRec, acceptReq)
	if acceptRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/todos/todo_needs_user/accept: status %d; body: %s", acceptRec.Code, acceptRec.Body.String())
	}

	// 6. Post-handoff: agent idle signal (TurnEnded) never falls back to dir-a or main-0001.
	svc2.TurnEnded(ctx, assistant.SessionRef{MachineID: "mac", SessionID: "agent-live"})

	// Verify pending signals and any immediate deliveries all target dir-b (never dir-a or main-0001).
	relaysAfter := g.Read[struct {
		Queue            map[string][]json.RawMessage `json:"queue"`
		SupervisePending map[string]struct {
			Todo string `json:"todo"`
			Kind string `json:"kind"`
			To   string `json:"to"`
		} `json:"supervise_pending"`
	}](t, store, "assistant.relay")
	if len(relaysAfter.Queue["dir-a"]) != 0 || len(relaysAfter.Queue["main-0001"]) != 0 {
		t.Fatalf("post-handoff relays leaked to dir-a or main: %+v", relaysAfter.Queue)
	}
	foundReport, foundDecision := false, false
	for _, sig := range relaysAfter.SupervisePending {
		if sig.To == "dir-a" || sig.To == "main-0001" {
			t.Fatalf("post-handoff signal leaked to %q: %+v", sig.To, sig)
		}
		if sig.Todo == "todo_working" && sig.Kind == "report" && sig.To == "dir-b" {
			foundReport = true
		}
		if sig.Todo == "todo_needs_user" && sig.Kind == "owner_cannot_answer" && sig.To == "dir-b" {
			foundDecision = true
		}
	}
	hn2.mu.Lock()
	sentAfter := slices.Clone(hn2.sentTo)
	hn2.mu.Unlock()
	for _, sid := range sentAfter {
		if sid == "dir-a" || sid == "main-0001" {
			t.Fatalf("post-handoff delivery went to %q (sentTo=%v)", sid, sentAfter)
		}
	}
	if !foundReport && !slices.Contains(sentAfter, "dir-b") {
		t.Fatalf("post-handoff report_to_supervisor neither pending nor delivered to dir-b (pending=%+v sent=%v)", relaysAfter.SupervisePending, sentAfter)
	}
	if !foundDecision && !slices.Contains(sentAfter, "dir-b") {
		t.Fatalf("post-handoff needs_user response neither pending nor delivered to dir-b (pending=%+v sent=%v)", relaysAfter.SupervisePending, sentAfter)
	}
}

func TestDirectionHandoffRefusalsLeaveOldDirectionIntact(t *testing.T) {
	ctx := t.Context()
	store := newMemTodoStore()
	seedProfileRaw(t, store, "main-0001", []string{"dir-a", "dir-c"})
	now := time.Now().UTC().Truncate(time.Second)
	g.Put(t, store, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "project": "persona", "by": "user", "at": now, "name": "Ops"},
		"dir-c": map[string]any{"machine_id": "mac", "project": "other", "by": "user", "at": now, "name": "Other"},
	})
	if err := store.CreateTodo(ctx, db.TodoRow{ID: "todo_keep", Title: "Stay with dir-a", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: "todo_keep", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	workingDirA := idleAssistant("dir-a")
	workingDirA.Status = proto.StatusWorking
	svc, hn := newHandoffService(t, store, idleAssistant("main-0001"), workingDirA, idleAssistant("dir-b"), idleAssistant("dir-c"))

	// Busy old direction refused with 409.
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "dir-b"}, http.StatusConflict)

	// Make dir-a idle again; test non-direction 404 and ineligible targets 409.
	hn.mu.Lock()
	hn.Rows[1].Status = proto.StatusIdle
	hn.mu.Unlock()
	postHandoff(t, svc, "dir-b", w.DirectionHandoffRequest{TargetConversationID: "dir-c"}, http.StatusNotFound)
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "main-0001"}, http.StatusConflict)
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "dir-c"}, http.StatusConflict)

	// Failed fresh start leaves dir-a active and todo untouched.
	hn.mu.Lock()
	hn.startErr = errors.New("node start failed")
	hn.mu.Unlock()
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{Prompt: "Continue"}, http.StatusBadGateway)

	if got := readLeaderIDs(t, store); !slices.Equal(got, []string{"dir-a", "dir-c"}) {
		t.Fatalf("leaders mutated after refused handoffs: %v", got)
	}
	sups, _ := store.ListTodoSupervision(ctx)
	if len(sups) != 1 || sups[0].Supervisor != "dir-a" {
		t.Fatalf("todo supervision mutated after refused handoffs: %+v", sups)
	}
}

func TestDirectionHandoffPostgresAtomicity(t *testing.T) {
	store, _, _ := postgres(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	seedProfileRaw(t, store, "main-0001", []string{"dir-a", "dir-c"})
	g.Put(t, store, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "project": "persona", "by": "user", "at": now, "name": "Release Ops", "name_by": "user"},
		"dir-c": map[string]any{"machine_id": "mac", "project": "other", "by": "user", "at": now, "name": "Other", "name_by": "user"},
	})
	if err := store.CreateTodo(ctx, db.TodoRow{ID: "todo_pg_open", Title: "PG open task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: "todo_pg_open", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	closedAt := now.Add(-time.Hour)
	if err := store.CreateTodo(ctx, db.TodoRow{ID: "todo_pg_closed", Title: "PG closed task", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, DoneAt: &closedAt, CreatedAt: closedAt}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: "todo_pg_closed", Supervisor: "dir-a", SupervisorSource: "plan", State: "accepted", UpdatedAt: closedAt}); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, store, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"), idleAssistant("dir-c"))
	wantPins(t, view(t, svc, "full", true, true), "dir-a", "dir-c")
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "dir-b"}, http.StatusOK)
	wantPins(t, profile(t, store), "dir-c")

	if got := readLeaderIDs(t, store); !slices.Equal(got, []string{"dir-b", "dir-c"}) {
		t.Fatalf("postgres leaders = %v, want [dir-b dir-c]", got)
	}
	leaders := getLeadersView(t, svc)
	var activeIDs []string
	var foundNew bool
	for _, l := range leaders {
		if ended, _ := l["ended"].(bool); !ended {
			id, _ := l["id"].(string)
			activeIDs = append(activeIDs, id)
			if id == "dir-b" {
				foundNew = l["name"] == "Release Ops" && l["project"] == "persona"
			}
		}
	}
	if !slices.Equal(activeIDs, []string{"dir-b", "dir-c"}) || !foundNew {
		t.Fatalf("postgres GET /leaders mismatch: active=%v foundNew=%v full=%+v", activeIDs, foundNew, leaders)
	}
	sups, err := store.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	supMap := map[string]string{}
	for _, s := range sups {
		supMap[s.TodoID] = s.Supervisor
	}
	if supMap["todo_pg_open"] != "dir-b" || supMap["todo_pg_closed"] != "dir-a" {
		t.Fatalf("postgres supervision mismatch: %+v", supMap)
	}
}

// A handoff commits one of the three places the records are kept in. What the others hold is still there after it, and
// after the save that follows it.
func TestDirectionHandoffKeepsTheOtherRecords(t *testing.T) {
	store, _, _ := postgres(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedProfileRaw(t, store, "main-0001", []string{"dir-a", "dir_out"})
	const conversations = "assistant.conversation_directions"
	g.Put(t, store, conversations, map[string]any{
		"side-0001": map[string]any{"machine_id": "mac", "by": "user", "at": now, "notes": "Side rules.", "conversation_only": true},
	})
	if err := store.CreateOutsideDirection(t.Context(), "dir_out", db.OutsideDirection{MachineID: "mac", SessionID: "agent-1"}, map[string]any{
		settings.DirectionsKey: map[string]any{
			"dir-a":   map[string]any{"machine_id": "mac", "project": "persona", "by": "assistant", "at": now, "name": "Release Ops", "name_by": "user"},
			"dir_out": map[string]any{"by": "user", "at": now, "name": "Outside", "name_by": "user"},
		}}); err != nil {
		t.Fatal(err)
	}
	svc, _ := newHandoffService(t, store, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"), idleAssistant("side-0001"))
	getLeadersView(t, svc) // the records are read before the handoff
	check := func(when, name string) {
		t.Helper()
		found := map[string]map[string]any{}
		for _, l := range getLeadersView(t, svc) {
			found[l["id"].(string)] = l
		}
		if got := found["dir-b"]; got["name"] != name || got["by"] != "assistant" {
			t.Fatalf("%s: the new conversation's direction: %+v", when, got)
		}
		if got := found["dir_out"]; got["external"] != true || got["session_id"] != "agent-1" {
			t.Fatalf("%s: the outside direction lost its Agent: %+v", when, got)
		}
		rows := g.Read[map[string]map[string]any](t, store, conversations)
		if rows["side-0001"]["notes"] != "Side rules." {
			t.Fatalf("%s: the side conversation's notes: %+v", when, rows)
		}
	}
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "dir-b"}, http.StatusOK)
	check("after the handoff", "Release Ops")
	req := httptest.NewRequest(http.MethodPut, "/api/v1/assistant/directions/dir-b/name", strings.NewReader(`{"name":"Releases"}`))
	req.Header.Set(w.RoleHeader, "full")
	rec := httptest.NewRecorder()
	if svc.ServeHTTP(rec, req); rec.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body)
	}
	check("after the next save", "Releases")
}
