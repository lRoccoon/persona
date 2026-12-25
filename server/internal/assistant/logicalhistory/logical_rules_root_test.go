//go:build !assistant_shard || assistant_fleet

package logicalhistory_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func logicalNodeOperation(c *db.LogicalConversation, operation string) string {
	return logicalhistory.LogicalNodeOperation(c, operation)
}

func logicalHandoffExecution(row proto.Session, c *db.LogicalConversation, items []proto.Item) (string, string) {
	return logicalhistory.HandoffExecution(row, c, items)
}

func logicalNotTaken(err error) bool { return logicalhistory.LogicalNotTaken(err) }

func TestLogicalOperationReceiptIsScopedToConversation(t *testing.T) {
	first := &db.LogicalConversation{MachineID: "m", SessionID: "first"}
	second := &db.LogicalConversation{MachineID: "m", SessionID: "second"}
	if logicalNodeOperation(first, "same-id") == logicalNodeOperation(second, "same-id") {
		t.Fatal("two conversations shared a physical start receipt")
	}
	if logicalNodeOperation(first, "same-id") != logicalNodeOperation(first, "same-id") {
		t.Fatal("receipt changed after restart")
	}
}

func TestLogicalHandoffExecution(t *testing.T) {
	items := []proto.Item{{Role: "assistant", Kind: proto.KindText, Model: "model-alpha"}}
	c := &db.LogicalConversation{MachineID: "server", SessionID: "side-chat", Epoch: 1}
	launcher, model := logicalHandoffExecution(proto.Session{MachineID: "server", SessionID: "side-chat", Launcher: "primary-launcher"}, c, items)
	if launcher != "primary-launcher" || model != "model-alpha" {
		t.Fatalf("execution = (%q, %q), want (primary-launcher, model-alpha)", launcher, model)
	}

	// Epoch 1 row.Model polluted by a trailing supervision turn falls back to the last non-supervision model.
	supItems := []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, Model: "gemini-4-neon-xhigh"},
		{Seq: 3, Role: "user", Kind: proto.KindText, Text: "supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{Seq: 4, Role: "assistant", Kind: proto.KindText, Model: "gemini-helium-high", SupervisionUser: true},
	}
	_, model = logicalHandoffExecution(proto.Session{MachineID: "server", SessionID: "side-chat", Launcher: "agy", Model: "gemini-helium-high"}, c, supItems)
	if model != "gemini-4-neon-xhigh" {
		t.Fatalf("Epoch 1 handoff inherited supervision model: got %q, want gemini-4-neon-xhigh", model)
	}
	_, model = logicalHandoffExecution(proto.Session{MachineID: "server", SessionID: "side-chat", Launcher: "agy", Model: "gemini-helium-high"}, c, supItems[2:])
	if model != "" {
		t.Fatalf("supervision-only handoff leaked supervision model: got %q, want empty", model)
	}

	// EarlyHandoffTailLimit requires ProbeItemsLimit on unpinned epoch-1 sessions with row.Model so
	// fast-path handoffs (persisted/runtime summary or reference carry) still inspect trailing supervision turns.
	if got := logicalhistory.EarlyHandoffTailLimit(proto.Session{Launcher: "agy", Model: "gemini-helium-high"}, c); got == 0 {
		t.Fatalf("unpinned epoch-1 row.Model should require tail probe, got 0")
	}
	// Default-following Persona-started sessions report non-nil RequestedModel == &"" from decorateState / SetStartModel.
	emptyReq := ""
	defaultFollowRow := proto.Session{MachineID: "server", SessionID: "side-chat", Launcher: "claude", Model: "gemini-helium-high", RequestedModel: &emptyReq}
	if got := logicalhistory.EarlyHandoffTailLimit(defaultFollowRow, c); got == 0 {
		t.Fatalf("default-following epoch-1 session (RequestedModel=&\"\") should require tail probe, got 0")
	}
	_, model = logicalHandoffExecution(defaultFollowRow, c, supItems)
	if model != "gemini-4-neon-xhigh" {
		t.Fatalf("default-following epoch-1 handoff with trailing supervision got %q, want gemini-4-neon-xhigh", model)
	}
	_, model = logicalHandoffExecution(defaultFollowRow, c, supItems[2:])
	if model != "" {
		t.Fatalf("default-following epoch-1 handoff with supervision-only tail got %q, want empty", model)
	}
	pinned := "gemini-4-neon-xhigh"
	if got := logicalhistory.EarlyHandoffTailLimit(proto.Session{Launcher: "agy", Model: "gemini-helium-high", RequestedModel: &pinned}, c); got != 0 {
		t.Fatalf("explicit RequestedModel does not need supervision tail probe, got %d", got)
	}
	c2 := &db.LogicalConversation{MachineID: "server", SessionID: "side-chat", Epoch: 2}
	if got := logicalhistory.EarlyHandoffTailLimit(proto.Session{Launcher: "agy", Model: "gemini-helium-high"}, c2); got != 0 {
		t.Fatalf("epoch-2 segment does not need supervision tail probe, got %d", got)
	}
}

func TestLogicalPhysicalDeliveryRequiresPositiveRefusalEvidence(t *testing.T) {
	for _, tc := range []struct {
		err     error
		refused bool
	}{
		{errors.New("connection lost after physical dispatch"), false},
		{&rpc.Error{Message: "the process is gone after physical dispatch"}, false},
		{context.DeadlineExceeded, false},
		{rpc.ErrClosed, false},
		{apierr.ErrOffline, true},
		{rpc.ErrNotSent, true},
		{&rpc.Error{Code: "assistant_supervision_runtime", Message: "policy refused", Data: json.RawMessage(`{"delivered":"none"}`)}, true},
	} {
		if got := logicalNotTaken(tc.err); got != tc.refused {
			t.Fatalf("%v: refused=%v want=%v", tc.err, got, tc.refused)
		}
	}
}
