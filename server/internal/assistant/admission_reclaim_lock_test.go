package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAdmissionMemoryPressureActiveReclaim(t *testing.T) {
	s, f, d := admissionHub(t)
	healthyIdle(d)
	m := admissionMachine(8)
	m.OS = "darwin"
	d.machines["busy"] = m
	const totalRAM = 16 * 1024 * 1024 * 1024
	const usedLowRAM = 15 * 1024 * 1024 * 1024
	const usedFreedRAM = 10 * 1024 * 1024 * 1024
	d.samples["busy"] = admissionSample(1.0, totalRAM, usedLowRAM, 2)

	now := time.Now().UTC()
	doneAt := now.Add(-10 * time.Second) // well inside passive 10m taskCloseIdle window
	parkUntil := now.Add(time.Hour)

	for _, td := range []Todo{
		{
			ID:        "todo_done",
			Title:     "Finished job",
			Origin:    "conv1",
			DoneAt:    &doneAt,
			CreatedAt: doneAt,
			UpdatedAt: doneAt,
			Agents:    []TodoAgent{{MachineID: "busy", SessionID: "done-idle", LinkedAt: doneAt}},
		},
		{
			ID:        "todo_parked",
			Title:     "Parked job",
			Origin:    "conv1",
			CreatedAt: now,
			UpdatedAt: now,
			Agents:    []TodoAgent{{MachineID: "busy", SessionID: "parked-idle", LinkedAt: now}},
			Supervision: &Supervision{
				Round:      1,
				Supervisor: "conv1",
				State:      reviewParked,
				Reviews:    []TaskReview{{At: now, Verdict: reviewParked, Until: parkUntil, Reason: "waiting"}},
			},
		},
		{
			ID:        "todo_active",
			Title:     "Active job",
			Origin:    "conv1",
			CreatedAt: now,
			UpdatedAt: now,
			Agents:    []TodoAgent{{MachineID: "busy", SessionID: "active-working", LinkedAt: now}},
			Supervision: &Supervision{
				Round:      1,
				Supervisor: "conv1",
			},
		},
		{
			ID:        "todo_user_check",
			Title:     "User check job",
			Origin:    "conv1",
			CreatedAt: now,
			UpdatedAt: now,
			Agents:    []TodoAgent{{MachineID: "busy", SessionID: "user-check", LinkedAt: now}},
			Supervision: &Supervision{
				Round:      1,
				Supervisor: "conv1",
				State:      reviewUserCheck,
			},
		},
	} {
		putTodo(s, td)
	}
	s.todos.mu.Lock()
	s.todos.loaded = true
	s.todos.mu.Unlock()
	s.taskActivity.mu.Lock()
	s.taskActivity.loaded = true
	s.taskActivity.mu.Unlock()

	recent := now.Add(-15 * time.Second)
	sessions := []proto.Session{
		{SessionID: "done-idle", MachineID: "busy", PaneID: "%1", StartedByPersona: true, Status: proto.StatusIdle, UpdatedAt: recent},
		{SessionID: "parked-idle", MachineID: "busy", PaneID: "%2", StartedByPersona: true, Status: proto.StatusIdle, UpdatedAt: recent},
		{SessionID: "active-working", MachineID: "busy", PaneID: "%3", StartedByPersona: true, Status: proto.StatusWorking, UpdatedAt: recent},
		{SessionID: "pending-ix", MachineID: "busy", PaneID: "%4", StartedByPersona: true, Status: proto.StatusIdle, PendingInteractions: 1, UpdatedAt: recent},
		{SessionID: "bg-running", MachineID: "busy", PaneID: "%5", StartedByPersona: true, Status: proto.StatusIdle, BackgroundWorking: true,
			Subagents: []proto.Subagent{{ID: "sub1", SessionID: "bg-running@sub1", Running: true}}, UpdatedAt: recent},
		{SessionID: "user-check", MachineID: "busy", PaneID: "%6", StartedByPersona: true, Status: proto.StatusIdle, UpdatedAt: recent},
	}
	pendCard(s, cardbooktest.Card{
		Ix: proto.Interaction{ID: "ix-pending-1", MachineID: "busy", SessionID: "pending-ix", Kind: proto.IxPermission, ExpiresAt: parkUntil},
	})
	t.Cleanup(func() { s.fleet.cards.TakeID("ix-pending-1") })
	f.sessions["busy"] = sessions
	d.setSessions("busy", sessions)
	s.setSessions("busy", sessions)

	var mu sync.Mutex
	var stopped []string
	f.answerNode(nodeproto.StopIfIdle, func(_ string, params json.RawMessage) (any, error) {
		var req struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		stopped = append(stopped, req.SessionID)
		if len(stopped) >= 2 {
			d.samples["busy"] = admissionSample(1.0, totalRAM, usedFreedRAM, 2)
		}
		mu.Unlock()
		return map[string]any{"stopped": true, "closed": true}, nil
	})

	release, err := s.admitTaskStart(context.Background(), admissionPlanTask("busy", machineFixed))
	if err != nil {
		t.Fatalf("admitTaskStart after active memory reclaim failed: %v", err)
	}
	release()

	mu.Lock()
	defer mu.Unlock()
	slices.Sort(stopped)
	want := []string{"done-idle", "parked-idle"}
	if !slices.Equal(stopped, want) {
		t.Fatalf("reclaimed sessions = %v, want %v", stopped, want)
	}
}

func TestAdmissionHostResourceLockSerialization(t *testing.T) {
	s, _, d := admissionHub(t)
	healthyIdle(d)
	d.machines["busy"] = admissionMachine(8)
	d.samples["busy"] = admissionSample(1.0, 32*1024*1024*1024, 8*1024*1024*1024, 0)
	ctx := context.Background()

	pgBusy := admissionPlanTask("busy", machineFixed)
	pgBusy.PlacementConstraints = &assistantwire.PlacementConstraints{ResourceLock: "docker-pg16"}
	rel1, err := s.admitTaskStart(ctx, pgBusy)
	if err != nil {
		t.Fatalf("first docker-pg16 on busy: %v", err)
	}

	pgBusy2 := admissionPlanTask("busy", machineFixed)
	pgBusy2.PlacementConstraints = &assistantwire.PlacementConstraints{ResourceLock: "docker-pg16"}
	_, err2 := s.admitTaskStart(ctx, pgBusy2)
	var denied *admissionDeniedError
	if !errors.As(err2, &denied) || denied.reason == nil || denied.reason.Key != admissionline.ResourceLockBusyKey {
		t.Fatalf("second docker-pg16 on busy = %v, want key %s", err2, admissionline.ResourceLockBusyKey)
	}

	q := &TaskQueue{Key: admissionline.ResourceLockBusyKey}
	if s.admissionLineClear(ctx, time.Now(), PlanTask{Machine: "busy", PlacementConstraints: &assistantwire.PlacementConstraints{
		ResourceLock: "docker-pg16",
	}, Queue: q}, q) {
		t.Fatal("admissionLineClear returned true while resource_lock claim is held")
	}

	// Same lock on a different host runs concurrently.
	pgIdle := admissionPlanTask("idle", machineFixed)
	pgIdle.PlacementConstraints = &assistantwire.PlacementConstraints{ResourceLock: "docker-pg16"}
	relIdle, err := s.admitTaskStart(ctx, pgIdle)
	if err != nil {
		t.Fatalf("docker-pg16 on idle host failed: %v", err)
	}
	relIdle()

	// Different lock on the same host runs concurrently.
	redisBusy := admissionPlanTask("busy", machineFixed)
	redisBusy.PlacementConstraints = &assistantwire.PlacementConstraints{ResourceLock: "redis-7"}
	relRedis, err := s.admitTaskStart(ctx, redisBusy)
	if err != nil {
		t.Fatalf("redis-7 on busy host failed: %v", err)
	}
	relRedis()

	// Releasing the first claim unblocks the second task on busy.
	rel1()
	if !s.admissionLineClear(ctx, time.Now(), PlanTask{Machine: "busy", PlacementConstraints: &assistantwire.PlacementConstraints{
		ResourceLock: "docker-pg16",
	}, Queue: q}, q) {
		t.Fatal("admissionLineClear returned false after resource_lock claim released")
	}
	rel2, err := s.admitTaskStart(ctx, pgBusy2)
	if err != nil {
		t.Fatalf("second docker-pg16 on busy after release: %v", err)
	}
	rel2()

	// Linked open Todo holding ResourceLock also blocks the host until done.
	now := time.Now().UTC()
	putTodo(s, Todo{
		ID:           "todo_lock",
		ResourceLock: "docker-pg16",
		Agents:       []TodoAgent{{MachineID: "busy", SessionID: "lock-worker", LinkedAt: now}},
	})
	if _, err := s.admitTaskStart(ctx, pgBusy2); !errors.As(err, &denied) || denied.reason.Key != admissionline.ResourceLockBusyKey {
		t.Fatalf("expected active todo resource_lock denial, got %v", err)
	}
	doneAt := now
	s.todos.mu.Lock()
	s.todos.todos["todo_lock"].DoneAt = &doneAt
	s.todos.mu.Unlock()
	relAfterTodo, err := s.admitTaskStart(ctx, pgBusy2)
	if err != nil {
		t.Fatalf("admitTaskStart after todo finished: %v", err)
	}
	relAfterTodo()
}

func TestPerTaskToolEnvIsolationAndContinuation(t *testing.T) {
	pt := PlanTask{ToolEnv: map[string]string{"YCT_DEVELOPER_BIN": "/opt/tools/yct-dev-v2/yct-developer"}}
	if err := pt.normalizeToolEnv(); err != nil {
		t.Fatalf("normalizeToolEnv valid: %v", err)
	}
	if pt.ToolEnv["YCT_DEVELOPER_BIN"] != "/opt/tools/yct-dev-v2/yct-developer" {
		t.Fatalf("ToolEnv lost YCT_DEVELOPER_BIN: %+v", pt.ToolEnv)
	}

	for _, badKey := range []string{"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "PATH", "PERSONA_HOME", "OP_SERVICE_ACCOUNT_TOKEN"} {
		bad := PlanTask{ToolEnv: map[string]string{badKey: "/tmp/evil"}}
		if err := bad.normalizeToolEnv(); err == nil || !strings.Contains(err.Error(), "invalid or restricted") {
			t.Fatalf("expected restricted rejection for %s, got %v", badKey, err)
		}
	}

	prev := Todo{
		ID:           "todo_env",
		ResourceLock: "docker-pg16",
		ToolEnv:      map[string]string{"YCT_DEVELOPER_BIN": "/opt/tools/yct-dev-v2/yct-developer", "BASE_FLAG": "1"},
	}
	next := PlanTask{ToolEnv: map[string]string{"EXTRA_FLAG": "2"}}
	inheritTodoDispatchIsolation(prev, &next)
	wantEnv := map[string]string{
		"YCT_DEVELOPER_BIN": "/opt/tools/yct-dev-v2/yct-developer",
		"BASE_FLAG":         "1",
		"EXTRA_FLAG":        "2",
	}
	if !maps.Equal(next.ToolEnv, wantEnv) {
		t.Fatalf("inherited ToolEnv = %+v, want %+v", next.ToolEnv, wantEnv)
	}
	if next.PlacementConstraints == nil || next.PlacementConstraints.ResourceLock != "docker-pg16" {
		t.Fatalf("inherited ResourceLock = %+v, want docker-pg16", next.PlacementConstraints)
	}
}
