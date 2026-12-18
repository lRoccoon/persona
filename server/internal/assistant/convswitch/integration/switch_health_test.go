package integration_test

import (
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
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// switchHealthMemStore extends handoffTestStore with full in-memory logical switch preparation,
// queued-input deduplication, delivery resolution, and history-store methods so end-to-end
// switch regression tests run completely offline without Postgres.
type switchHealthMemStore struct {
	*handoffTestStore
	swMu          sync.Mutex
	handoffs      map[string]json.RawMessage
	claimed       map[string]bool
	prepared      map[string]logwire.Segment
	routes        map[string]db.SegmentRoute
	dispatched    map[string]bool
	opHistory     map[[3]string]db.ConversationSwitch
	inputs        map[[2]string][]db.ConversationInput
	receipts      map[[3]string]string
	rejectedCh    chan string
	drainedCh     chan string
	healthSavedCh chan struct{}
}

func newSwitchHealthMemStore() *switchHealthMemStore {
	return &switchHealthMemStore{
		handoffTestStore: newHandoffTestStore(),
		handoffs:         map[string]json.RawMessage{},
		claimed:          map[string]bool{},
		prepared:         map[string]logwire.Segment{},
		routes:           map[string]db.SegmentRoute{},
		dispatched:       map[string]bool{},
		opHistory:        map[[3]string]db.ConversationSwitch{},
		inputs:           map[[2]string][]db.ConversationInput{},
		receipts:         map[[3]string]string{},
		rejectedCh:       make(chan string, 16),
		drainedCh:        make(chan string, 16),
		healthSavedCh:    make(chan struct{}, 16),
	}
}

func (s *switchHealthMemStore) PutSetting(ctx context.Context, key string, val any) error {
	if err := s.handoffTestStore.PutSetting(ctx, key, val); err != nil {
		return err
	}
	if key == models.LaunchersHealthKey {
		select {
		case s.healthSavedCh <- struct{}{}:
		default:
		}
	}
	return nil
}

func (s *switchHealthMemStore) BeginConversationSwitch(ctx context.Context, machine, sid string, sw db.ConversationSwitch) error {
	if sw.CreatedAt.IsZero() {
		sw.CreatedAt = time.Now()
	}
	if err := s.handoffTestStore.BeginConversationSwitch(ctx, machine, sid, sw); err != nil {
		return err
	}
	s.mu.Lock()
	if c := s.convs[[2]string{machine, sid}]; c != nil && c.Switch != nil && c.Switch.OperationID == sw.OperationID {
		c.Switch.CreatedAt = sw.CreatedAt
	}
	s.mu.Unlock()
	s.swMu.Lock()
	sw.Phase = "preparing"
	s.opHistory[[3]string{machine, sid, sw.OperationID}] = sw
	s.swMu.Unlock()
	return nil
}

func (s *switchHealthMemStore) setSwitchCreatedAt(machine, sid, opID string, at time.Time) {
	s.mu.Lock()
	if c := s.convs[[2]string{machine, sid}]; c != nil && c.Switch != nil && c.Switch.OperationID == opID {
		c.Switch.CreatedAt = at
	}
	s.mu.Unlock()
	s.swMu.Lock()
	key := [3]string{machine, sid, opID}
	if sw, ok := s.opHistory[key]; ok {
		sw.CreatedAt = at
		s.opHistory[key] = sw
	}
	s.swMu.Unlock()
}

func (s *switchHealthMemStore) ConversationSwitch(ctx context.Context, machine, sid, opID string) (*db.ConversationSwitch, error) {
	if sw, err := s.handoffTestStore.ConversationSwitch(ctx, machine, sid, opID); err != nil || sw != nil {
		return sw, err
	}
	s.swMu.Lock()
	defer s.swMu.Unlock()
	if sw, ok := s.opHistory[[3]string{machine, sid, opID}]; ok {
		cp := sw
		return &cp, nil
	}
	return nil, nil
}

func (s *switchHealthMemStore) AcquireConversationLease(ctx context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	c, err := s.LogicalConversation(ctx, req.Machine, req.Session)
	if err != nil {
		return nil, nil, err
	}
	if c == nil || c.Epoch != req.Epoch {
		return nil, nil, db.ErrConversationEpoch
	}
	return &db.ConversationLease{
		ID: "lease-" + req.Purpose, Token: "tok-" + req.Purpose,
		Machine: req.Machine, Session: req.Session, Epoch: c.Epoch,
		Kind: req.Kind, InputMsgID: req.InputMsgID, ExpiresAt: time.Now().Add(time.Minute),
	}, c, nil
}

func (s *switchHealthMemStore) PutConversationHandoff(_ context.Context, _, _, opID string, handoff json.RawMessage) error {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	s.handoffs[opID] = append(json.RawMessage(nil), handoff...)
	return nil
}

func (s *switchHealthMemStore) ConversationPreparation(_ context.Context, _, _, opID string) (json.RawMessage, bool, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	return append(json.RawMessage(nil), s.handoffs[opID]...), s.claimed[opID], nil
}

func (s *switchHealthMemStore) ClaimConversationPreparation(_ context.Context, _, _, opID, _ string) (bool, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	if s.claimed[opID] {
		return false, nil
	}
	s.claimed[opID] = true
	return true, nil
}

func (s *switchHealthMemStore) PrepareConversationSegment(_ context.Context, machine, sid, opID string, seg logwire.Segment, route db.SegmentRoute, _ int) error {
	s.mu.Lock()
	c := s.convs[[2]string{machine, sid}]
	if c == nil || c.Switch == nil || c.Switch.OperationID != opID {
		s.mu.Unlock()
		return db.ErrConversationEpoch
	}
	seg.Ordinal = len(c.Segments) + 1
	seg.State = "prepared"
	c.Segments = append(c.Segments, seg)
	c.Switch.Phase = "prepared"
	c.Switch.TargetSegment = seg.ID
	swCopy := *c.Switch
	s.mu.Unlock()

	s.swMu.Lock()
	s.prepared[opID] = seg
	s.routes[seg.ID] = route
	s.opHistory[[3]string{machine, sid, opID}] = swCopy
	s.swMu.Unlock()
	return nil
}

func (s *switchHealthMemStore) ActivateConversationSegment(_ context.Context, machine, sid, opID string, expectedEpoch int64) error {
	s.mu.Lock()
	c := s.convs[[2]string{machine, sid}]
	if c == nil || c.Epoch != expectedEpoch || c.Switch == nil || c.Switch.OperationID != opID {
		s.mu.Unlock()
		return db.ErrConversationEpoch
	}
	for i := range c.Segments {
		if c.Segments[i].ID == c.Switch.TargetSegment {
			c.Segments[i].State = "active"
		} else if c.Segments[i].State == "active" {
			c.Segments[i].State = "retired"
		}
	}
	c.Epoch++
	c.Switch.Phase = "active"
	swCopy := *c.Switch
	s.mu.Unlock()

	s.swMu.Lock()
	s.opHistory[[3]string{machine, sid, opID}] = swCopy
	s.swMu.Unlock()
	return nil
}

func (s *switchHealthMemStore) ResolveConversationPreparation(_ context.Context, machine, sid, opID, phase, reason string) error {
	return s.resolvePreparation(machine, sid, opID, phase, reason, false)
}

func (s *switchHealthMemStore) RejectUnclaimedConversationPreparation(_ context.Context, machine, sid, opID, reason string) error {
	return s.resolvePreparation(machine, sid, opID, "rejected", reason, true)
}

func (s *switchHealthMemStore) resolvePreparation(machine, sid, opID, phase, reason string, unclaimedOnly bool) error {
	s.mu.Lock()
	s.swMu.Lock()
	c := s.convs[[2]string{machine, sid}]
	if c == nil || c.Switch == nil || c.Switch.OperationID != opID || c.Epoch != c.Switch.ExpectedEpoch ||
		(c.Switch.Phase != "preparing" && c.Switch.Phase != "in_doubt") {
		s.swMu.Unlock()
		s.mu.Unlock()
		return db.ErrConversationEpoch
	}
	if unclaimedOnly && s.claimed[opID] {
		s.swMu.Unlock()
		s.mu.Unlock()
		return db.ErrConversationEpoch
	}
	sw := *c.Switch
	sw.Phase = phase
	sw.Error = reason
	if phase == "rejected" {
		c.Switch = nil
	} else {
		c.Switch = &sw
	}
	s.opHistory[[3]string{machine, sid, opID}] = sw
	s.swMu.Unlock()
	s.mu.Unlock()
	if phase == "rejected" {
		select {
		case s.rejectedCh <- opID:
		default:
		}
	}
	return nil
}

func (s *switchHealthMemStore) CancelConversationSwitch(_ context.Context, machine, sid, opID string, expectedEpoch int64, reason string) (bool, error) {
	s.mu.Lock()
	c := s.convs[[2]string{machine, sid}]
	if c == nil || c.Epoch != expectedEpoch || c.Switch == nil || c.Switch.OperationID != opID ||
		(c.Switch.Phase != "preparing" && c.Switch.Phase != "prepared" && c.Switch.Phase != "in_doubt") {
		s.mu.Unlock()
		return false, nil
	}
	sw := *c.Switch
	sw.Phase = "rejected"
	sw.Error = reason
	c.Switch = nil
	s.mu.Unlock()

	s.swMu.Lock()
	s.opHistory[[3]string{machine, sid, opID}] = sw
	s.swMu.Unlock()
	select {
	case s.rejectedCh <- opID:
	default:
	}
	return true, nil
}

func (s *switchHealthMemStore) ConversationInputReceipt(_ context.Context, machine, sid, clientID string, _ json.RawMessage) (string, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	return s.receipts[[3]string{machine, sid, clientID}], nil
}

func (s *switchHealthMemStore) EnqueueConversationInput(_ context.Context, machine, sid, clientID string, epoch int64, payload json.RawMessage) error {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	key := [3]string{machine, sid, clientID}
	if s.receipts[key] != "" {
		return nil
	}
	s.receipts[key] = "queued"
	k := [2]string{machine, sid}
	s.inputs[k] = append(s.inputs[k], db.ConversationInput{
		ClientMsgID: clientID, Epoch: epoch,
		State: "queued", Payload: append(json.RawMessage(nil), payload...),
		DispatchEpoch: epoch,
	})
	return nil
}

func (s *switchHealthMemStore) ConversationInputPending(_ context.Context, machine, sid string) (bool, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	for _, in := range s.inputs[[2]string{machine, sid}] {
		if in.State == "queued" {
			return true, nil
		}
	}
	return false, nil
}

func (s *switchHealthMemStore) ConversationsWithPendingInput(context.Context) (map[[2]string]bool, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	out := map[[2]string]bool{}
	for k, list := range s.inputs {
		for _, in := range list {
			if in.State == "queued" {
				out[k] = true
				break
			}
		}
	}
	return out, nil
}

func (s *switchHealthMemStore) ClaimConversationInput(_ context.Context, machine, sid string, epoch int64) (*db.ConversationInput, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	k := [2]string{machine, sid}
	list := s.inputs[k]
	for i := range list {
		if list[i].State == "queued" {
			list[i].State = "claimed"
			list[i].DispatchEpoch = epoch
			s.inputs[k] = list
			cp := list[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *switchHealthMemStore) ConversationInputClaimCurrent(_ context.Context, machine, sid string, _ int64, input db.ConversationInput) (bool, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	for _, in := range s.inputs[[2]string{machine, sid}] {
		if in.ClientMsgID == input.ClientMsgID && in.State == "claimed" {
			return true, nil
		}
	}
	return false, nil
}

func (s *switchHealthMemStore) RequeueClaimedConversationInput(_ context.Context, machine, sid string, _ int64, input db.ConversationInput, _ string) error {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	k := [2]string{machine, sid}
	for i := range s.inputs[k] {
		if s.inputs[k][i].ClientMsgID == input.ClientMsgID {
			s.inputs[k][i].State = "queued"
		}
	}
	return nil
}

func (s *switchHealthMemStore) ResolveClaimedConversationDelivery(_ context.Context, machine, sid string, _ int64, input db.ConversationInput, operation, outcome string) error {
	s.swMu.Lock()
	k := [2]string{machine, sid}
	for i := range s.inputs[k] {
		if s.inputs[k][i].ClientMsgID == input.ClientMsgID {
			s.inputs[k][i].State = outcome
		}
	}
	s.receipts[[3]string{machine, sid, input.ClientMsgID}] = outcome
	s.swMu.Unlock()

	if operation != "" && outcome == "accepted" {
		s.mu.Lock()
		if c := s.convs[k]; c != nil && c.Switch != nil && c.Switch.OperationID == operation {
			sw := *c.Switch
			sw.Phase = "accepted"
			c.Switch = nil
			s.mu.Unlock()
			s.swMu.Lock()
			s.opHistory[[3]string{machine, sid, operation}] = sw
			s.swMu.Unlock()
		} else {
			s.mu.Unlock()
		}
	}
	select {
	case s.drainedCh <- input.ClientMsgID:
	default:
	}
	return nil
}

func (s *switchHealthMemStore) ResolveHistoricalConversationDelivery(context.Context, string, string, int64, db.ConversationInput, string) error {
	return nil
}
func (s *switchHealthMemStore) NoteConversationInputBlocked(context.Context, string, string, int64, db.ConversationInput, string) error {
	return nil
}
func (s *switchHealthMemStore) ResolveConversationInputManually(context.Context, string, string, string, db.ConversationInputResolution) error {
	return nil
}
func (s *switchHealthMemStore) ConversationSegmentDispatched(_ context.Context, _, _, segID string) (bool, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	return s.dispatched[segID], nil
}
func (s *switchHealthMemStore) MarkConversationSegmentDispatched(_ context.Context, _, _, segID string) error {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	s.dispatched[segID] = true
	return nil
}

// conversationHistoryStore stubs so Service.Run starts historyLoop (which runs logicalSweep).
func (s *switchHealthMemStore) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return nil, nil
}
func (s *switchHealthMemStore) PutConversationPage(context.Context, db.ConversationPage) error {
	return nil
}
func (s *switchHealthMemStore) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error) {
	return nil, nil
}
func (s *switchHealthMemStore) ConversationItem(context.Context, string, string, string, string) (*logwire.Item, error) {
	return nil, nil
}
func (s *switchHealthMemStore) PutConversationSummary(context.Context, string, string, string, int64, string) error {
	return nil
}
func (s *switchHealthMemStore) ConversationHistoryStats(context.Context) (db.ConversationHistoryStats, error) {
	return db.ConversationHistoryStats{}, nil
}

type recordedSend struct {
	SessionID   string
	ClientMsgID string
	Text        string
}

type switchHealthTestHub struct {
	*handoffTestHub
	callMu      sync.Mutex
	checkResp   proto.LauncherCheck
	checkWait   func(ctx context.Context) error
	handoffWait func(ctx context.Context) error
	receiptResp map[string]any
	receiptErr  error
	checkCount  int
	prepares    int
	receipts    int
	retires     int
	sends       []recordedSend
	sendCh      chan recordedSend
	activateCh  chan string
	receiptCh   chan struct{}
}

func newSwitchHealthTestHub(checkResp proto.LauncherCheck, sessions ...string) *switchHealthTestHub {
	base := newHandoffTestHub()
	if len(sessions) == 0 {
		sessions = []string{"chat"}
	}
	for _, sid := range sessions {
		base.sessions[[2]string{"server", sid}] = proto.Session{
			MachineID: "server", SessionID: sid, Assistant: true, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle,
		}
	}
	return &switchHealthTestHub{
		handoffTestHub: base,
		checkResp:      checkResp,
		sendCh:         make(chan recordedSend, 16),
		activateCh:     make(chan string, 16),
		receiptCh:      make(chan struct{}, 16),
	}
}

func (h *switchHealthTestHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.handoffTestHub.Hello(ctx)
	hello.DoneDelayMS = 1
	return hello, err
}

func (h *switchHealthTestHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceLaunchersCheck:
		h.callMu.Lock()
		h.checkCount++
		wait := h.checkWait
		resp := h.checkResp
		h.callMu.Unlock()
		if wait != nil {
			if err := wait(ctx); err != nil {
				return nil, err
			}
		}
		return json.Marshal(resp)
	case "assistant.segment.prepare":
		h.callMu.Lock()
		h.prepares++
		n := h.prepares
		h.callMu.Unlock()
		segID := "target-seg"
		if n > 1 {
			segID = "target-seg-2"
		}
		return json.Marshal(map[string]any{"session_id": segID, "prepared": true})
	case "assistant.segment.receipt":
		h.callMu.Lock()
		h.receipts++
		resp := h.receiptResp
		err := h.receiptErr
		h.callMu.Unlock()
		select {
		case h.receiptCh <- struct{}{}:
		default:
		}
		if err != nil {
			return nil, err
		}
		if resp != nil {
			return json.Marshal(resp)
		}
		return json.Marshal(map[string]any{"prepared": false})
	case "assistant.segment.retire":
		h.callMu.Lock()
		h.retires++
		h.callMu.Unlock()
		var req struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &req)
		select {
		case h.activateCh <- req.SessionID:
		default:
		}
		return json.RawMessage(`{"ok":true}`), nil
	case "assistant.segment.restore":
		return json.RawMessage(`{"ok":true}`), nil
	case assistant.DeviceAssistantHandoff:
		h.callMu.Lock()
		wait := h.handoffWait
		h.callMu.Unlock()
		if wait != nil {
			if err := wait(ctx); err != nil {
				return nil, err
			}
		}
		return json.Marshal(map[string]any{"summary": "prior context summary"})
	case assistant.DeviceAssistantSend, assistant.DeviceSessionSend:
		var req struct {
			SessionID   string `json:"session_id"`
			ClientMsgID string `json:"client_msg_id"`
			Text        string `json:"text"`
		}
		_ = json.Unmarshal(p.Params, &req)
		rec := recordedSend{SessionID: req.SessionID, ClientMsgID: req.ClientMsgID, Text: req.Text}
		h.callMu.Lock()
		h.sends = append(h.sends, rec)
		h.callMu.Unlock()
		select {
		case h.sendCh <- rec:
		default:
		}
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return h.handoffTestHub.DeviceCall(ctx, p)
	}
}

func (h *switchHealthTestHub) stats() (checks, prepares, retires int, sends []recordedSend) {
	h.callMu.Lock()
	defer h.callMu.Unlock()
	return h.checkCount, h.prepares, h.retires, slices.Clone(h.sends)
}

func (h *switchHealthTestHub) receiptStats() int {
	h.callMu.Lock()
	defer h.callMu.Unlock()
	return h.receipts
}

func setupSwitchHealthService(t *testing.T, hub *switchHealthTestHub, recs []models.LauncherHealth, signedOut map[string]time.Time) (*assistant.Service, *switchHealthMemStore) {
	t.Helper()
	ctx := t.Context()
	store := newSwitchHealthMemStore()
	if err := store.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"machine_id":      "server",
		"main":            "main-chat",
		"main_machine_id": "server",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, "assistant.segments", map[string]bool{"enabled": true}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "work-gateway", Agent: "claude", BaseURL: "https://gateway.example.test"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, models.LaunchersHealthKey, models.HealthStore{
		Records:   recs,
		SignedOut: signedOut,
	}); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
	})
	return svc, store
}

func postSwitch(ctx context.Context, svc *assistant.Service, sid, opID, launcher string, epoch int64) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{
		"operation_id":      opID,
		"expected_epoch":    epoch,
		"source_machine_id": "server",
		"machine_id":        "server",
		"launcher":          launcher,
	})
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations/"+sid+"/switch", strings.NewReader(string(body))))
	return w
}

func getSwitchPhase(t *testing.T, ctx context.Context, svc *assistant.Service, sid, opID string) (string, string) {
	t.Helper()
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assistant/conversations/"+sid+"/switch/"+opID+"?machine_id=server", nil))
	if w.Code != http.StatusOK {
		return "", ""
	}
	var out struct {
		Phase string `json:"phase"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode switch status: %v (%s)", err, w.Body)
	}
	return out.Phase, out.Error
}

func TestSwitchAgedTransientTimeoutRecoversAsyncAndDeliversQueuedOnce(t *testing.T) {
	ctx := t.Context()
	hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"})
	entered, release := make(chan struct{}), make(chan struct{})
	var enterOnce sync.Once
	hub.checkWait = func(wctx context.Context) error {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-wctx.Done():
			return wctx.Err()
		}
	}
	svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
		{
			Machine:     "server",
			Launcher:    "codex",
			Channel:     proto.NativeChannel("codex"),
			ChannelKind: proto.ChannelNative,
			Agent:       "codex",
			State:       models.HealthFailing,
			Kind:        models.ErrKindTimeout,
			Error:       "workspace routing discovery timed out",
			Source:      models.HealthSourceStart,
			Fails:       1,
			CheckedAt:   time.Now().UTC().Add(-4 * time.Hour),
		},
		{
			Machine:     "server",
			Launcher:    "claude",
			Channel:     proto.NativeChannel("claude"),
			ChannelKind: proto.ChannelNative,
			Agent:       "claude",
			State:       models.HealthOK,
			CheckedAt:   time.Now().UTC(),
		},
	}, nil)

	// POST /switch returns immediately in preparing with zero synchronous model probes.
	w := postSwitch(ctx, svc, "chat", "op-recover-1", "codex", 1)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
		t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
	}
	if checks, _, _, _ := hub.stats(); checks != 0 {
		t.Fatalf("POST /switch ran %d synchronous probes, want 0", checks)
	}

	// Queue a message while preparing and replay the exact same client_msg_id to confirm dedup.
	var firstReply, dupReply struct {
		OK        bool   `json:"ok"`
		Queued    bool   `json:"queued"`
		Duplicate bool   `json:"duplicate"`
		Delivered string `json:"delivered"`
	}
	if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
		"session_id": "chat", "text": "check status", "client_msg_id": "msg-recover-1",
	}, &firstReply); err != nil {
		t.Fatalf("queue first send: %v", err)
	}
	if !firstReply.OK || !firstReply.Queued || firstReply.Duplicate || firstReply.Delivered != "later" {
		t.Fatalf("unexpected first queued reply: %+v", firstReply)
	}
	if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
		"session_id": "chat", "text": "check status", "client_msg_id": "msg-recover-1",
	}, &dupReply); err != nil {
		t.Fatalf("queue duplicate send: %v", err)
	}
	if !dupReply.OK || !dupReply.Duplicate {
		t.Fatalf("expected duplicate=true on replay, got %+v", dupReply)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() { cancelRun(); <-runDone })

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("async prepare health recheck did not start")
	}
	close(release)

	select {
	case msgID := <-store.drainedCh:
		if msgID != "msg-recover-1" {
			t.Fatalf("drained msg = %q, want msg-recover-1", msgID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for switch activation and queued delivery")
	}

	checks, prepares, retires, sends := hub.stats()
	if checks != 1 || prepares != 1 || retires < 1 || len(sends) != 1 {
		t.Fatalf("stats checks=%d prepares=%d retires=%d sends=%d, want 1/1/>=1/1", checks, prepares, retires, len(sends))
	}
	if sends[0].SessionID != "target-seg" || sends[0].ClientMsgID != "msg-recover-1" {
		t.Fatalf("delivered send = %+v, want target-seg/msg-recover-1", sends[0])
	}
	c, err := store.LogicalConversation(ctx, "server", "chat")
	if err != nil || c == nil || c.Epoch != 2 {
		t.Fatalf("conversation after recovery = %+v, %v; want epoch=2", c, err)
	}
}

func TestSwitchAgedTransientStillFailingRejectsAndDrainsQueuedToSourceOnceWithCooldown(t *testing.T) {
	ctx := t.Context()
	hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: false, Agent: "codex", Error: "request timed out"})
	entered, release := make(chan struct{}), make(chan struct{})
	var enterOnce sync.Once
	hub.checkWait = func(wctx context.Context) error {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-wctx.Done():
			return wctx.Err()
		}
	}
	svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
		{
			Machine:     "server",
			Launcher:    "codex",
			Channel:     proto.NativeChannel("codex"),
			ChannelKind: proto.ChannelNative,
			Agent:       "codex",
			State:       models.HealthFailing,
			Kind:        models.ErrKindTimeout,
			Error:       "workspace routing discovery timed out",
			Source:      models.HealthSourceStart,
			Fails:       1,
			CheckedAt:   time.Now().UTC().Add(-4 * time.Hour),
		},
		{
			Machine:     "server",
			Launcher:    "claude",
			Channel:     proto.NativeChannel("claude"),
			ChannelKind: proto.ChannelNative,
			Agent:       "claude",
			State:       models.HealthOK,
			CheckedAt:   time.Now().UTC(),
		},
	}, nil)

	w := postSwitch(ctx, svc, "chat", "op-reject-1", "codex", 1)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
		t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
	}

	var queued, dup struct {
		OK        bool   `json:"ok"`
		Queued    bool   `json:"queued"`
		Duplicate bool   `json:"duplicate"`
		Delivered string `json:"delivered"`
	}
	if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
		"session_id": "chat", "text": "still on source", "client_msg_id": "msg-reject-1",
	}, &queued); err != nil {
		t.Fatalf("queue send: %v", err)
	}
	if !queued.OK || !queued.Queued || queued.Delivered != "later" {
		t.Fatalf("unexpected queued reply: %+v", queued)
	}
	if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
		"session_id": "chat", "text": "still on source", "client_msg_id": "msg-reject-1",
	}, &dup); err != nil {
		t.Fatalf("duplicate send: %v", err)
	}
	if !dup.Duplicate {
		t.Fatalf("expected duplicate=true, got %+v", dup)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() { cancelRun(); <-runDone })

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("async prepare health recheck did not start")
	}
	close(release)

	select {
	case opID := <-store.rejectedCh:
		if opID != "op-reject-1" {
			t.Fatalf("rejected op = %q, want op-reject-1", opID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for switch rejection")
	}
	select {
	case msgID := <-store.drainedCh:
		if msgID != "msg-reject-1" {
			t.Fatalf("drained msg = %q, want msg-reject-1", msgID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for queued input drain to source")
	}

	phase, _ := getSwitchPhase(t, ctx, svc, "chat", "op-reject-1")
	if phase != "rejected" {
		t.Fatalf("switch phase = %q, want rejected", phase)
	}
	checks, prepares, retires, sends := hub.stats()
	if checks != 1 || prepares != 0 || retires != 0 || len(sends) != 1 {
		t.Fatalf("stats checks=%d prepares=%d retires=%d sends=%d, want 1/0/0/1", checks, prepares, retires, len(sends))
	}
	if sends[0].SessionID != "chat" || sends[0].ClientMsgID != "msg-reject-1" {
		t.Fatalf("drained send = %+v, want source chat/msg-reject-1", sends[0])
	}
	c, err := store.LogicalConversation(ctx, "server", "chat")
	if err != nil || c == nil || c.Epoch != 1 || c.Switch != nil {
		t.Fatalf("conversation after rejected switch = %+v, %v; want epoch=1, switch=nil", c, err)
	}

	// Immediate follow-up switch click within cooldown is refused synchronously with 409 and zero extra probes.
	w2 := postSwitch(ctx, svc, "chat", "op-reject-2", "codex", 1)
	if w2.Code != http.StatusConflict || !strings.Contains(w2.Body.String(), "launcher_unhealthy") || !strings.Contains(w2.Body.String(), `"delivered":"none"`) {
		t.Fatalf("cooldown retry = %d %s, want 409 launcher_unhealthy delivered=none", w2.Code, w2.Body)
	}
	if checksAfter, _, _, _ := hub.stats(); checksAfter != 1 {
		t.Fatalf("cooldown retry triggered extra probe: checks=%d, want 1", checksAfter)
	}
}

func TestSwitchConcurrentAgedTransientJoinsSingleInFlightProbe(t *testing.T) {
	ctx := t.Context()
	hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"}, "chat", "chat-2")
	entered, release := make(chan struct{}), make(chan struct{})
	var enterOnce sync.Once
	hub.checkWait = func(wctx context.Context) error {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-wctx.Done():
			return wctx.Err()
		}
	}
	svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
		{
			Machine:     "server",
			Launcher:    "codex",
			Channel:     proto.NativeChannel("codex"),
			ChannelKind: proto.ChannelNative,
			Agent:       "codex",
			State:       models.HealthFailing,
			Kind:        models.ErrKindTimeout,
			Error:       "workspace routing discovery timed out",
			Source:      models.HealthSourceStart,
			Fails:       1,
			CheckedAt:   time.Now().UTC().Add(-4 * time.Hour),
		},
	}, nil)

	if w := postSwitch(ctx, svc, "chat", "op-concurrent-1", "codex", 1); w.Code != http.StatusOK {
		t.Fatalf("first POST /switch = %d %s", w.Code, w.Body)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() { cancelRun(); <-runDone })

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first in-flight probe did not start")
	}

	// Second conversation switches to the same aged-timeout launcher while the probe is in flight.
	if w := postSwitch(ctx, svc, "chat-2", "op-concurrent-2", "codex", 1); w.Code != http.StatusOK {
		t.Fatalf("second POST /switch during in-flight probe = %d %s", w.Code, w.Body)
	}
	close(release)

	activated := map[string]bool{}
	for len(activated) < 2 {
		select {
		case sid := <-hub.activateCh:
			activated[sid] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for both switches to activate; activated=%v", activated)
		}
	}
	checks, prepares, _, _ := hub.stats()
	if checks != 1 || prepares != 2 {
		t.Fatalf("concurrent switches ran checks=%d prepares=%d, want 1 probe and 2 prepares", checks, prepares)
	}
	for _, sid := range []string{"chat", "chat-2"} {
		c, err := store.LogicalConversation(ctx, "server", sid)
		if err != nil || c == nil || c.Epoch != 2 {
			t.Fatalf("%s after concurrent recovery = %+v, %v; want epoch=2", sid, c, err)
		}
	}
}

func TestSwitchRefusesFreshAndNonTransientHealthSynchronouslyWithZeroProbes(t *testing.T) {
	future := time.Now().UTC().Add(2 * time.Hour)
	cases := []struct {
		name      string
		rec       models.LauncherHealth
		signedOut map[string]time.Time
	}{
		{
			name: "fresh_timeout",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindTimeout, Error: "request timed out",
				Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-time.Minute),
			},
		},
		{
			name: "fresh_other",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "TLS EOF",
				Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-time.Minute),
			},
		},
		{
			name: "aged_other_failing",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "unexpected launcher failure",
				Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_blocked",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthBlocked, Kind: models.ErrKindOther, Error: "persistent launcher error",
				Source: models.HealthSourceCheck, Fails: 2, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_empty",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "",
				Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_http_404",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "HTTP 404 Not Found",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_permanent_mixed_with_transient",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "work-gateway", Channel: "work-gateway", ChannelKind: proto.ChannelManaged,
				Agent: "claude", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "401 Unauthorized: connection reset by peer",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_missing_file_mixed_with_connection_reset",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "open /usr/local/bin/codex: no such file or directory: connection reset by peer",
				Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_missing_dir_mixed_with_connection_reset",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "directory /workspace/demo does not exist: connection reset by peer",
				Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_command_not_found_mixed_with_connection_reset",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "command not found: codex (connection reset by peer)",
				Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_not_installed_mixed_with_socket_hang_up",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthBlocked, Kind: models.ErrKindOther, Error: "codex not installed: socket hang up",
				Source: models.HealthSourceCheck, Fails: 2, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_quota_429",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "HTTP 429 quota exceeded",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_other_incompatible_runtime_mixed",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOther, Error: "agy is not compatible with this Persona (503 Service Unavailable)",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_usage_limit_known_reset",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindUsageLimit, Error: "You've hit your usage limit",
				Source: models.HealthSourceSession, ResetsAt: &future, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_usage_limit_unknown_reset",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindUsageLimit, Error: "usage limit reached",
				Source: models.HealthSourceSession, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_auth",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "work-gateway", Channel: "work-gateway", ChannelKind: proto.ChannelManaged,
				Agent: "claude", State: models.HealthFailing, Kind: models.ErrKindAuth, Error: "401 invalid API key",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "signed_out_native",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthNotLoggedIn, Kind: models.ErrKindNotLoggedIn, Error: "Not logged in",
				Source: models.HealthSourceCheck, CheckedAt: time.Now().UTC().Add(-10 * time.Minute),
			},
			signedOut: map[string]time.Time{
				models.ChannelHealthKey("server", proto.NativeChannel("codex")): time.Now().UTC().Add(-5 * time.Minute),
			},
		},
		{
			name: "aged_not_in_terminal",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthBlocked, Kind: models.ErrKindNotInTerminal, Error: "command not found: codex",
				Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_model_route",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindModelRoute, Error: "no account match",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_cli_outdated",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindCLIOutdated, Error: "CLI version too old",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_onboarding",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindOnboarding, Error: "first-run setup unfinished",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_upstream",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindUpstream, Error: "no eligible upstream",
				Source: models.HealthSourceCheck, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
		{
			name: "aged_timeout_repairing",
			rec: models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthRepairing, Kind: models.ErrKindTimeout, Error: "request timed out",
				Source: models.HealthSourceCheck, Fails: 2, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"})
			hub.launchers = append(hub.launchers, proto.Launcher{Name: "work-gateway", Source: "persona", Agent: "claude", Assistant: true, SupervisionPolicy: true})
			hub.engines["work-gateway"] = "claude"
			svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
				tc.rec,
				{
					Machine: "server", Launcher: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative,
					Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC(),
				},
			}, tc.signedOut)

			w := postSwitch(ctx, svc, "chat", "op-refuse-"+tc.name, tc.rec.Launcher, 1)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "launcher_unhealthy") || !strings.Contains(w.Body.String(), `"delivered":"none"`) {
				hw := httptest.NewRecorder()
				svc.ServeHTTP(hw, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/launchers/health", nil))
				t.Fatalf("%s: POST /switch = %d %s, want 409 launcher_unhealthy delivered=none; health=%s", tc.name, w.Code, w.Body, hw.Body)
			}
			if checks, prepares, retires, _ := hub.stats(); checks != 0 || prepares != 0 || retires != 0 {
				t.Fatalf("%s: unexpected side effects checks=%d prepares=%d retires=%d", tc.name, checks, prepares, retires)
			}
			if c, err := store.LogicalConversation(ctx, "server", "chat"); err != nil || (c != nil && c.Switch != nil) {
				t.Fatalf("%s: switch should not have started: %+v, %v", tc.name, c, err)
			}
		})
	}
}

func TestSwitchConcurrentUsageLimitRejectsAndDrainsQueuedToSourceOnce(t *testing.T) {
	for _, timing := range []string{"pre_prepare", "in_flight"} {
		t.Run(timing, func(t *testing.T) {
			ctx := t.Context()
			hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"})
			entered, release := make(chan struct{}), make(chan struct{})
			var enterOnce sync.Once
			if timing == "in_flight" {
				hub.checkWait = func(wctx context.Context) error {
					enterOnce.Do(func() { close(entered) })
					select {
					case <-release:
						return nil
					case <-wctx.Done():
						return wctx.Err()
					}
				}
			}
			svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
				{
					Machine:     "server",
					Launcher:    "codex",
					Channel:     proto.NativeChannel("codex"),
					ChannelKind: proto.ChannelNative,
					Agent:       "codex",
					State:       models.HealthFailing,
					Kind:        models.ErrKindTimeout,
					Error:       "workspace routing discovery timed out",
					Source:      models.HealthSourceStart,
					Fails:       1,
					CheckedAt:   time.Now().UTC().Add(-4 * time.Hour),
				},
				{
					Machine:     "server",
					Launcher:    "claude",
					Channel:     proto.NativeChannel("claude"),
					ChannelKind: proto.ChannelNative,
					Agent:       "claude",
					State:       models.HealthOK,
					CheckedAt:   time.Now().UTC(),
				},
			}, nil)

			opID := "op-limit-" + timing
			msgID := "msg-limit-" + timing
			if w := postSwitch(ctx, svc, "chat", opID, "codex", 1); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
				t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
			}

			var queued, dup struct {
				OK        bool   `json:"ok"`
				Queued    bool   `json:"queued"`
				Duplicate bool   `json:"duplicate"`
				Delivered string `json:"delivered"`
			}
			if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
				"session_id": "chat", "text": "preserve source delivery", "client_msg_id": msgID,
			}, &queued); err != nil {
				t.Fatalf("queue send: %v", err)
			}
			if !queued.OK || !queued.Queued || queued.Delivered != "later" {
				t.Fatalf("unexpected queued reply: %+v", queued)
			}
			if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
				"session_id": "chat", "text": "preserve source delivery", "client_msg_id": msgID,
			}, &dup); err != nil {
				t.Fatalf("duplicate send: %v", err)
			}
			if !dup.Duplicate {
				t.Fatalf("expected duplicate=true, got %+v", dup)
			}

			recordUsageLimit := func() {
				// Drain any prior health-save signals from test setup.
				for {
					select {
					case <-store.healthSavedCh:
					default:
						goto drained
					}
				}
			drained:
				reset := time.Now().UTC().Add(2 * time.Hour)
				hub.mu.Lock()
				hub.sessions[[2]string{"server", "other-codex"}] = proto.Session{
					MachineID:         "server",
					SessionID:         "other-codex",
					Agent:             "codex",
					Launcher:          "codex",
					Status:            proto.StatusIdle,
					TurnErrorKind:     proto.TurnErrorUsageLimit,
					TurnError:         "You've hit your usage limit",
					TurnErrorResetsAt: &reset,
					UpdatedAt:         time.Now().UTC(),
				}
				hub.mu.Unlock()
				svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "server", SessionID: "other-codex"})
				select {
				case <-store.healthSavedCh:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for usage_limit health save")
				}
			}

			if timing == "pre_prepare" {
				recordUsageLimit()
			}

			runCtx, cancelRun := context.WithCancel(ctx)
			runDone := make(chan struct{})
			go func() {
				defer close(runDone)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() { cancelRun(); <-runDone })

			if timing == "in_flight" {
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("in-flight probe did not start")
				}
				recordUsageLimit()
				close(release)
			}

			select {
			case gotOp := <-store.rejectedCh:
				if gotOp != opID {
					t.Fatalf("rejected op = %q, want %q", gotOp, opID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for switch rejection")
			}
			select {
			case gotMsg := <-store.drainedCh:
				if gotMsg != msgID {
					t.Fatalf("drained msg = %q, want %q", gotMsg, msgID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for queued input drain to source")
			}

			checks, prepares, retires, sends := hub.stats()
			wantChecks := 0
			if timing == "in_flight" {
				wantChecks = 1
			}
			if checks != wantChecks || prepares != 0 || retires != 0 || len(sends) != 1 {
				t.Fatalf("stats checks=%d prepares=%d retires=%d sends=%d, want %d/0/0/1",
					checks, prepares, retires, len(sends), wantChecks)
			}
			if sends[0].SessionID != "chat" || sends[0].ClientMsgID != msgID {
				t.Fatalf("drained send = %+v, want source chat/%s", sends[0], msgID)
			}
			if phase, _ := getSwitchPhase(t, ctx, svc, "chat", opID); phase != "rejected" {
				t.Fatalf("switch phase = %q, want rejected", phase)
			}
			if c, err := store.LogicalConversation(ctx, "server", "chat"); err != nil || c == nil || c.Epoch != 1 || c.Switch != nil {
				t.Fatalf("conversation after rejected switch = %+v, %v; want epoch=1, switch=nil", c, err)
			}

			// Health record must stay usage_limit (not overwritten by stale OK probe).
			hw := httptest.NewRecorder()
			svc.ServeHTTP(hw, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/launchers/health?machine=server", nil))
			if hw.Code != http.StatusOK || !strings.Contains(hw.Body.String(), `"kind":"usage_limit"`) {
				t.Fatalf("health after %s = %d %s, want usage_limit preserved", timing, hw.Code, hw.Body)
			}
		})
	}
}

func TestSwitchAgedExplicitTransientOtherRecoversAsync(t *testing.T) {
	cases := []struct {
		name  string
		state string
		err   string
	}{
		{name: "tls_eof", state: models.HealthFailing, err: "TLS EOF"},
		{name: "connection_reset", state: models.HealthFailing, err: "rpc: connection reset by peer"},
		{name: "socket_hang_up", state: models.HealthFailing, err: "socket hang up"},
		{name: "broken_pipe", state: models.HealthFailing, err: "write tcp 127.0.0.1:443: broken pipe"},
		{name: "http_503_blocked", state: models.HealthBlocked, err: "HTTP 503 Service Unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"})
			svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
				{
					Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
					Agent: "codex", State: tc.state, Kind: models.ErrKindOther, Error: tc.err,
					Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
				},
				{
					Machine: "server", Launcher: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative,
					Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC(),
				},
			}, nil)

			opID := "op-other-" + tc.name
			msgID := "msg-other-" + tc.name
			if w := postSwitch(ctx, svc, "chat", opID, "codex", 1); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
				t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
			}
			if checks, _, _, _ := hub.stats(); checks != 0 {
				t.Fatalf("POST /switch ran %d synchronous probes, want 0", checks)
			}
			var queued struct {
				OK     bool `json:"ok"`
				Queued bool `json:"queued"`
			}
			if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
				"session_id": "chat", "text": "deliver once", "client_msg_id": msgID,
			}, &queued); err != nil || !queued.OK || !queued.Queued {
				t.Fatalf("queue send = (%+v, %v), want ok+queued", queued, err)
			}

			runCtx, cancelRun := context.WithCancel(ctx)
			runDone := make(chan struct{})
			go func() {
				defer close(runDone)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() { cancelRun(); <-runDone })

			select {
			case gotMsg := <-store.drainedCh:
				if gotMsg != msgID {
					t.Fatalf("drained msg = %q, want %q", gotMsg, msgID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for transient other recovery")
			}

			checks, prepares, _, sends := hub.stats()
			if checks != 1 || prepares != 1 || len(sends) != 1 || sends[0].SessionID != "target-seg" || sends[0].ClientMsgID != msgID {
				t.Fatalf("stats checks=%d prepares=%d sends=%+v, want 1/1/[target-seg/%s]", checks, prepares, sends, msgID)
			}
			if c, err := store.LogicalConversation(ctx, "server", "chat"); err != nil || c == nil || c.Epoch != 2 {
				t.Fatalf("conversation after recovery = %+v, %v; want epoch=2", c, err)
			}
		})
	}
}

func TestSwitchAgedTransientExpiresDuringFailedOrUnansweredProbeStaysRejected(t *testing.T) {
	cases := []struct {
		name      string
		probeResp proto.LauncherCheck
		probeErr  error
		expire    bool
	}{
		{
			name:      "failed_probe_cache_expired",
			probeResp: proto.LauncherCheck{OK: false, Agent: "codex", Error: "request timed out"},
			expire:    true,
		},
		{
			name:     "unanswered_probe_no_reply",
			probeErr: errors.New("node probe failed: no reply"),
			expire:   false,
		},
		{
			name:     "unanswered_probe_cache_expired",
			probeErr: errors.New("node probe failed: no reply"),
			expire:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			hub := newSwitchHealthTestHub(tc.probeResp)
			checkedAt := time.Now().UTC().Add(-4 * time.Hour)
			if tc.expire {
				// Still within HealthStale during POST /switch and probe claim, then crosses HealthStale while probe runs.
				checkedAt = time.Now().UTC().Add(-models.HealthStale + 400*time.Millisecond)
			}
			entered := make(chan struct{})
			var enterOnce sync.Once
			hub.checkWait = func(wctx context.Context) error {
				enterOnce.Do(func() { close(entered) })
				if tc.expire {
					if wait := time.Until(checkedAt.Add(models.HealthStale)) + 25*time.Millisecond; wait > 0 {
						timer := time.NewTimer(wait)
						defer timer.Stop()
						select {
						case <-timer.C:
						case <-wctx.Done():
							return wctx.Err()
						}
					}
				}
				return tc.probeErr
			}

			svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
				{
					Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
					Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindTimeout, Error: "workspace routing discovery timed out",
					Source: models.HealthSourceStart, Fails: 1, CheckedAt: checkedAt,
				},
				{
					Machine: "server", Launcher: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative,
					Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC(),
				},
			}, nil)

			opID := "op-expire-" + tc.name
			msgID := "msg-expire-" + tc.name
			if w := postSwitch(ctx, svc, "chat", opID, "codex", 1); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
				t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
			}
			var queued struct {
				OK     bool `json:"ok"`
				Queued bool `json:"queued"`
			}
			if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
				"session_id": "chat", "text": "stay on source", "client_msg_id": msgID,
			}, &queued); err != nil || !queued.OK || !queued.Queued {
				t.Fatalf("queue send = (%+v, %v), want ok+queued", queued, err)
			}

			runCtx, cancelRun := context.WithCancel(ctx)
			runDone := make(chan struct{})
			go func() {
				defer close(runDone)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() { cancelRun(); <-runDone })

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("probe did not start")
			}
			select {
			case gotOp := <-store.rejectedCh:
				if gotOp != opID {
					t.Fatalf("rejected op = %q, want %q", gotOp, opID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for switch rejection")
			}
			select {
			case gotMsg := <-store.drainedCh:
				if gotMsg != msgID {
					t.Fatalf("drained msg = %q, want %q", gotMsg, msgID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for queued input drain to source")
			}

			checks, prepares, retires, sends := hub.stats()
			if checks != 1 || prepares != 0 || retires != 0 || len(sends) != 1 || sends[0].SessionID != "chat" || sends[0].ClientMsgID != msgID {
				t.Fatalf("stats checks=%d prepares=%d retires=%d sends=%+v, want 1/0/0/[chat/%s]", checks, prepares, retires, sends, msgID)
			}
			if phase, _ := getSwitchPhase(t, ctx, svc, "chat", opID); phase != "rejected" {
				t.Fatalf("switch phase = %q, want rejected", phase)
			}
			if c, err := store.LogicalConversation(ctx, "server", "chat"); err != nil || c == nil || c.Epoch != 1 || c.Switch != nil {
				t.Fatalf("conversation = %+v, %v; want epoch=1, switch=nil", c, err)
			}
		})
	}
}

func TestSwitchRecheckPersistsGatewayAuthAndStopsFutureProbesAfterCooldown(t *testing.T) {
	ctx := t.Context()
	hub := newSwitchHealthTestHub(proto.LauncherCheck{
		OK:    false,
		Agent: "claude",
		Error: `API Error: 401 {"error":"invalid or missing API key"}`,
	})
	hub.launchers = append(hub.launchers, proto.Launcher{Name: "work-gateway", Source: "persona", Agent: "claude", Assistant: true, SupervisionPolicy: true})
	hub.engines["work-gateway"] = "claude"
	svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
		{
			Machine: "server", Launcher: "work-gateway", Channel: "work-gateway", ChannelKind: proto.ChannelManaged,
			Agent: "claude", State: models.HealthFailing, Kind: models.ErrKindTimeout, Error: "request timed out",
			Source: models.HealthSourceStart, Fails: 4, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
		},
		{
			Machine: "server", Launcher: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative,
			Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC(),
		},
	}, nil)

	if w := postSwitch(ctx, svc, "chat", "op-gw-auth-1", "work-gateway", 1); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
		t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()

	select {
	case gotOp := <-store.rejectedCh:
		if gotOp != "op-gw-auth-1" {
			t.Fatalf("rejected op = %q, want op-gw-auth-1", gotOp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for gateway auth switch rejection")
	}
	cancelRun()
	<-runDone

	if checks, prepares, _, _ := hub.stats(); checks != 1 || prepares != 0 {
		t.Fatalf("after first switch: checks=%d prepares=%d, want 1/0", checks, prepares)
	}

	// Verify ErrKindAuth was persisted in store, then age CheckedAt past 5m and construct a fresh service
	// (empty in-memory RecheckAt cooldown) to prove future clicks after cooldown still refuse with zero probes.
	var saved models.HealthStore
	if ok, err := store.Setting(ctx, models.LaunchersHealthKey, &saved); err != nil || !ok {
		t.Fatalf("read persisted health: ok=%v err=%v", ok, err)
	}
	foundAuth := false
	for i := range saved.Records {
		if saved.Records[i].Launcher == "work-gateway" {
			if saved.Records[i].State != models.HealthFailing || saved.Records[i].Kind != models.ErrKindAuth {
				t.Fatalf("persisted work-gateway health = %+v, want HealthFailing/ErrKindAuth", saved.Records[i])
			}
			saved.Records[i].CheckedAt = time.Now().UTC().Add(-10 * time.Minute)
			foundAuth = true
		}
	}
	if !foundAuth {
		t.Fatalf("work-gateway missing from persisted health records: %+v", saved.Records)
	}
	if err := store.PutSetting(ctx, models.LaunchersHealthKey, saved); err != nil {
		t.Fatal(err)
	}

	svcAfterCooldown := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
	})
	w2 := postSwitch(ctx, svcAfterCooldown, "chat", "op-gw-auth-2", "work-gateway", 1)
	if w2.Code != http.StatusConflict || !strings.Contains(w2.Body.String(), "launcher_unhealthy") || !strings.Contains(w2.Body.String(), `"delivered":"none"`) {
		t.Fatalf("post-cooldown switch after auth = %d %s, want 409 launcher_unhealthy delivered=none", w2.Code, w2.Body)
	}
	if checks, prepares, _, _ := hub.stats(); checks != 1 || prepares != 0 {
		t.Fatalf("post-cooldown switch triggered extra probe: checks=%d prepares=%d, want 1/0", checks, prepares)
	}
}

func TestSwitchPreClaimHealthRejectRaceAgainstConcurrentClaimOnlyQueriesReceipt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		receiptResp map[string]any
		receiptErr  error
	}{
		{
			name:        "receipt_confirmed",
			receiptResp: map[string]any{"session_id": "other-executor-seg", "prepared": true},
		},
		{
			name:       "receipt_unknown_error",
			receiptErr: errors.New("temporary receipt timeout"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: false, Agent: "codex", Error: "request timed out"})
			hub.receiptResp = tc.receiptResp
			hub.receiptErr = tc.receiptErr
			entered, release := make(chan struct{}), make(chan struct{})
			var enterOnce sync.Once
			hub.checkWait = func(wctx context.Context) error {
				enterOnce.Do(func() { close(entered) })
				select {
				case <-release:
					return nil
				case <-wctx.Done():
					return wctx.Err()
				}
			}

			svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
				{
					Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
					Agent: "codex", State: models.HealthFailing, Kind: models.ErrKindTimeout, Error: "workspace routing discovery timed out",
					Source: models.HealthSourceStart, Fails: 1, CheckedAt: time.Now().UTC().Add(-4 * time.Hour),
				},
				{
					Machine: "server", Launcher: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative,
					Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC(),
				},
			}, nil)

			opID := "op-claim-race-" + tc.name
			msgID := "msg-claim-race-" + tc.name
			if w := postSwitch(ctx, svc, "chat", opID, "codex", 1); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
				t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
			}
			var queued struct {
				OK     bool `json:"ok"`
				Queued bool `json:"queued"`
			}
			if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
				"session_id": "chat", "text": "never duplicate", "client_msg_id": msgID,
			}, &queued); err != nil || !queued.OK || !queued.Queued {
				t.Fatalf("queue send = (%+v, %v)", queued, err)
			}

			runCtx, cancelRun := context.WithCancel(ctx)
			runDone := make(chan struct{})
			go func() {
				defer close(runDone)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() { cancelRun(); <-runDone })

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("probe did not start")
			}

			// Simulate another executor writing handoff and claiming start_claimed while our probe is in flight.
			if err := store.PutConversationHandoff(ctx, "server", "chat", opID, json.RawMessage(`{"summary":"other executor"}`)); err != nil {
				t.Fatal(err)
			}
			if won, err := store.ClaimConversationPreparation(ctx, "server", "chat", opID, ""); err != nil || !won {
				t.Fatalf("concurrent claim = (%v, %v), want (true, nil)", won, err)
			}
			close(release)

			select {
			case <-hub.receiptCh:
			case <-time.After(5 * time.Second):
				t.Fatal("executor did not fall through to assistant.segment.receipt")
			}

			if tc.receiptErr == nil {
				select {
				case gotMsg := <-store.drainedCh:
					if gotMsg != msgID {
						t.Fatalf("drained msg = %q, want %q", gotMsg, msgID)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for confirmed receipt activation and delivery")
				}
				checks, prepares, _, sends := hub.stats()
				if checks != 1 || prepares != 0 || hub.receiptStats() < 1 || len(sends) != 1 || sends[0].SessionID != "other-executor-seg" {
					t.Fatalf("receipt_confirmed stats checks=%d prepares=%d receipts=%d sends=%+v", checks, prepares, hub.receiptStats(), sends)
				}
			} else {
				// Wait for in_doubt settlement; switch must NOT be rejected and must NEVER send assistant.segment.prepare.
				deadline := time.Now().Add(5 * time.Second)
				for {
					phase, _ := getSwitchPhase(t, ctx, svc, "chat", opID)
					if phase == "in_doubt" {
						break
					}
					if phase == "rejected" {
						t.Fatal("already-claimed switch was wrongly rolled back to rejected")
					}
					if time.Now().After(deadline) {
						t.Fatalf("timed out waiting for in_doubt phase; last=%q", phase)
					}
					timer := time.NewTimer(10 * time.Millisecond)
					<-timer.C
				}
				checks, prepares, retires, sends := hub.stats()
				if checks != 1 || prepares != 0 || retires != 0 || hub.receiptStats() < 1 || len(sends) != 0 {
					t.Fatalf("receipt_unknown stats checks=%d prepares=%d retires=%d receipts=%d sends=%+v", checks, prepares, retires, hub.receiptStats(), sends)
				}
			}
			select {
			case badOp := <-store.rejectedCh:
				t.Fatalf("claimed preparation %q was unexpectedly rejected", badOp)
			default:
			}
		})
	}
}

func TestSwitchHandoffBlockedReChecksCachedHealthAndDeadlineBeforePrepare(t *testing.T) {
	for _, mode := range []string{"usage_limit_during_handoff", "gateway_auth_during_handoff", "deadline_expired_during_handoff"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			targetLauncher := "codex"
			initialRec := models.LauncherHealth{
				Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative,
				Agent: "codex", State: models.HealthOK, CheckedAt: time.Now().UTC(),
			}
			probeResp := proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"}
			if mode == "gateway_auth_during_handoff" {
				targetLauncher = "work-gateway"
				initialRec = models.LauncherHealth{
					Machine: "server", Launcher: "work-gateway", Channel: "work-gateway", ChannelKind: proto.ChannelManaged,
					Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC(),
				}
				probeResp = proto.LauncherCheck{
					OK:    false,
					Agent: "claude",
					Error: `API Error: 401 {"error":"invalid or missing API key"}`,
				}
			}
			hub := newSwitchHealthTestHub(probeResp)
			hub.launchers = append(hub.launchers, proto.Launcher{Name: "work-gateway", Source: "persona", Agent: "claude", Assistant: true, SupervisionPolicy: true})
			hub.engines["work-gateway"] = "claude"

			handoffEntered, handoffRelease := make(chan struct{}), make(chan struct{})
			var enterOnce sync.Once
			hub.handoffWait = func(wctx context.Context) error {
				enterOnce.Do(func() { close(handoffEntered) })
				select {
				case <-handoffRelease:
					return nil
				case <-wctx.Done():
					return wctx.Err()
				}
			}

			svc, store := setupSwitchHealthService(t, hub, []models.LauncherHealth{
				initialRec,
				{
					Machine: "server", Launcher: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative,
					Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC(),
				},
			}, nil)

			opID := "op-handoff-" + mode
			msgID := "msg-handoff-" + mode
			if w := postSwitch(ctx, svc, "chat", opID, targetLauncher, 1); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
				t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
			}
			var expiredAt time.Time
			if mode == "deadline_expired_during_handoff" {
				createdAt := time.Now().Add(-5*time.Minute + 350*time.Millisecond)
				expiredAt = createdAt.Add(5 * time.Minute)
				store.setSwitchCreatedAt("server", "chat", opID, createdAt)
			}
			var queued struct {
				OK     bool `json:"ok"`
				Queued bool `json:"queued"`
			}
			if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
				"session_id": "chat", "text": "return to source", "client_msg_id": msgID,
			}, &queued); err != nil || !queued.OK || !queued.Queued {
				t.Fatalf("queue send = (%+v, %v)", queued, err)
			}

			runCtx, cancelRun := context.WithCancel(ctx)
			runDone := make(chan struct{})
			go func() {
				defer close(runDone)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() { cancelRun(); <-runDone })

			select {
			case <-handoffEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("handoff did not start")
			}

			switch mode {
			case "usage_limit_during_handoff":
				for {
					select {
					case <-store.healthSavedCh:
					default:
						goto readyLimit
					}
				}
			readyLimit:
				reset := time.Now().UTC().Add(2 * time.Hour)
				hub.mu.Lock()
				hub.sessions[[2]string{"server", "other-codex"}] = proto.Session{
					MachineID: "server", SessionID: "other-codex", Agent: "codex", Launcher: "codex",
					Status: proto.StatusIdle, TurnErrorKind: proto.TurnErrorUsageLimit,
					TurnError: "You've hit your usage limit", TurnErrorResetsAt: &reset, UpdatedAt: time.Now().UTC(),
				}
				hub.mu.Unlock()
				svc.TurnEnded(ctx, assistant.SessionRef{MachineID: "server", SessionID: "other-codex"})
				select {
				case <-store.healthSavedCh:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for usage_limit save")
				}
			case "gateway_auth_during_handoff":
				hw := httptest.NewRecorder()
				svc.ServeHTTP(hw, httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/launchers/health/check?machine=server&launcher=work-gateway", nil))
				if hw.Code != http.StatusOK {
					t.Fatalf("health check trigger = %d %s", hw.Code, hw.Body)
				}
			case "deadline_expired_during_handoff":
				if wait := time.Until(expiredAt) + 25*time.Millisecond; wait > 0 {
					timer := time.NewTimer(wait)
					<-timer.C
				}
			}

			close(handoffRelease)

			select {
			case gotOp := <-store.rejectedCh:
				if gotOp != opID {
					t.Fatalf("rejected op = %q, want %q", gotOp, opID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for switch rejection before prepare")
			}
			select {
			case gotMsg := <-store.drainedCh:
				if gotMsg != msgID {
					t.Fatalf("drained msg = %q, want %q", gotMsg, msgID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for queued input drain to source")
			}

			checks, prepares, retires, sends := hub.stats()
			wantChecks := 0
			if mode == "gateway_auth_during_handoff" {
				wantChecks = 1 // the explicit health/check call that injected the auth failure
			}
			if checks != wantChecks || prepares != 0 || retires != 0 || len(sends) != 1 || sends[0].SessionID != "chat" || sends[0].ClientMsgID != msgID {
				t.Fatalf("%s stats checks=%d prepares=%d retires=%d sends=%+v, want %d/0/0/[chat/%s]",
					mode, checks, prepares, retires, sends, wantChecks, msgID)
			}
			if phase, _ := getSwitchPhase(t, ctx, svc, "chat", opID); phase != "rejected" {
				t.Fatalf("switch phase = %q, want rejected", phase)
			}
			if c, err := store.LogicalConversation(ctx, "server", "chat"); err != nil || c == nil || c.Epoch != 1 || c.Switch != nil {
				t.Fatalf("conversation after %s = %+v, %v; want epoch=1, switch=nil", mode, c, err)
			}
		})
	}
}
