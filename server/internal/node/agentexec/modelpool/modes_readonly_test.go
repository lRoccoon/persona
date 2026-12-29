package modelpool

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func newReadonlyLiveFake() *liveModeUpdateFake {
	return &liveModeUpdateFake{
		assistantSession: true,
		runtimeAssistant: true,
		dispatchReadonly: true,
		enforcedMode:     proto.ModeDefault,
		belongs:          struct{}{},
		proc:             nil,
		lastAckMode:      proto.ModeBypass,
	}
}

func TestUpdateModesReadonlyEffortOnlyEscalationRefusedBeforeAck(t *testing.T) {
	refused := errors.New("modes unsupported")
	f := newReadonlyLiveFake()
	f.modesReply = proto.ModeBypass
	f.refuseErr = refused

	err := UpdateModes(context.Background(), "ro-agy-1", "", "high", nil, nil, nil, nil, f)
	if !errors.Is(err, refused) {
		t.Fatalf("UpdateModes error = %v, want the refusal", err)
	}
	if f.refuseCode != "modes_unsupported" {
		t.Fatalf("refusal code = %q, want modes_unsupported", f.refuseCode)
	}
	if f.modesCalls != 1 {
		t.Fatalf("CallSessionModes calls = %d, want 1", f.modesCalls)
	}
	if f.ackCalls != 1 || f.lastAckMode != "" {
		t.Fatalf("ack calls=%d last mode=%q, want one empty ack clearing the stale one", f.ackCalls, f.lastAckMode)
	}
	if f.nonEmptyAckCalls != 0 {
		t.Fatalf("non-empty ack calls = %d, want 0 after readonly refusal", f.nonEmptyAckCalls)
	}
	if f.clearPlanCalls != 1 {
		t.Fatalf("ClearPendingPlan calls = %d, want 1 after readonly refusal", f.clearPlanCalls)
	}
	if f.curMode != "" {
		t.Fatalf("cached mode = %q, want empty", f.curMode)
	}
	if len(f.events) != 0 {
		t.Fatalf("mode-preserve events = %v, want none after refusal", f.events)
	}
}

func TestUpdateModesReadonlyEffortOnlyDefaultReplyDoesNotCacheMode(t *testing.T) {
	f := newReadonlyLiveFake()
	f.modesReply = proto.ModeDefault

	if err := UpdateModes(context.Background(), "ro-agy-2", "", "high", nil, nil, nil, nil, f); err != nil {
		t.Fatalf("UpdateModes effort-only with default reply: %v", err)
	}
	if f.ackCalls != 1 || f.lastAckMode != "" {
		t.Fatalf("ack calls=%d last mode=%q, want one empty ack clearing the stale one", f.ackCalls, f.lastAckMode)
	}
	if f.nonEmptyAckCalls != 0 {
		t.Fatalf("non-empty ack calls = %d, want 0 for effort-only update", f.nonEmptyAckCalls)
	}
	if f.clearPlanCalls != 1 {
		t.Fatalf("ClearPendingPlan calls = %d, want 1 for effort-only update", f.clearPlanCalls)
	}
	if f.curMode != "" {
		t.Fatalf("NoteModes cached mode = %q, want empty so AppMode is not overwritten", f.curMode)
	}
}

func TestUpdateModesReadonlyReplyMatchesLauncher(t *testing.T) {
	for _, locked := range []string{proto.ModePlan, proto.ModeDefault} {
		for _, reply := range []string{"", proto.ModePlan, proto.ModeDefault, proto.ModeBypass, "unknown"} {
			f := newReadonlyLiveFake()
			f.enforcedMode, f.modesReply = locked, reply
			f.refuseErr = errors.New("mode change refused")
			err := UpdateModes(t.Context(), "locked", "", "high", nil, nil, nil, nil, f)
			if (err == nil) != (reply == "" || reply == locked) || f.ackCalls != 1 || f.nonEmptyAckCalls != 0 ||
				f.clearPlanCalls != 1 || f.curMode != "" || f.lastAckMode != "" {
				t.Fatalf("locked=%q reply=%q err=%v ack=%q cached=%q", locked, reply, err, f.lastAckMode, f.curMode)
			}
		}
	}
}

func TestReadonlyModeEchoRequiresRecognizedLock(t *testing.T) {
	for _, mode := range []string{proto.ModeBypass, "auto", "acceptEdits", "unknown"} {
		if ReadonlyModeAllowed(mode, mode, false) || ReadonlyModesReplyAllowed("", mode, mode) {
			t.Errorf("matching %q values cannot establish a read-only mode", mode)
		}
	}
}
