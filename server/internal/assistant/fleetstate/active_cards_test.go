package fleetstate_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestActiveCardSnapshotRulesAndTerminalReconciled(t *testing.T) {
	t0 := time.Now().UTC().Truncate(time.Second)
	t1 := t0.Add(time.Second)
	t2 := t0.Add(2 * time.Second)

	views := []fleetstate.ActiveCardView{
		fleetstate.NewActiveCardView(
			proto.Interaction{ID: "ix-2", CreatedAt: t2, ToolName: "Bash"},
			proto.Interaction{ID: "ix-2", CreatedAt: t2, ToolName: "Bash"},
			t2, false, true, false, false, false, false, false, false, 0,
		),
		fleetstate.NewActiveCardView(
			proto.Interaction{ID: "ix-stale-review", CreatedAt: t1, ToolName: "session_review"},
			proto.Interaction{ID: "ix-stale-review", CreatedAt: t1, ToolName: "session_review"},
			t1, true, false, false, false, false, false, false, false, 0,
		),
	}
	reviewCards := []proto.Interaction{{ID: "ix-review-live", CreatedAt: t0, ToolName: "session_review"}}

	out, told, receivedAt := fleetstate.BuildPendingCardsSnapshot(views, reviewCards, "session_review", func(ix proto.Interaction) proto.Interaction {
		ix.TaskTitle = "decorated"
		return ix
	})
	if len(out) != 2 || out[0].ID != "ix-review-live" || out[1].ID != "ix-2" || out[1].TaskTitle != "decorated" {
		t.Fatalf("BuildPendingCardsSnapshot out = %+v", out)
	}
	if !told["ix-2"] || told["ix-stale-review"] {
		t.Fatalf("told = %+v", told)
	}
	if !receivedAt["ix-2"].Equal(t2) {
		t.Fatalf("receivedAt = %+v", receivedAt)
	}
	if unclaimed := fleetstate.UnclaimedDisplayCards(views, true); len(unclaimed) != 1 || unclaimed[0].ID != "ix-2" {
		t.Fatalf("UnclaimedDisplayCards = %+v", unclaimed)
	}
	if raw := fleetstate.UnclaimedRawCards(views); len(raw) != 1 || raw[0].ID != "ix-2" {
		t.Fatalf("UnclaimedRawCards = %+v", raw)
	}

	planIx := proto.Interaction{Kind: proto.IxPlan, ToolName: "ExitPlanMode"}
	if !fleetstate.TerminalReconciled(planIx, false, false, false) {
		t.Fatal("ExitPlanMode unclaimed hook card must be terminal reconciled")
	}
	if fleetstate.TerminalReconciled(planIx, false, true, false) || fleetstate.TerminalReconciled(planIx, false, false, true) {
		t.Fatal("prepared or claimed card must not be terminal reconciled")
	}

	if !fleetstate.ExpectationMatches(&t1, nil, proto.Interaction{CreatedAt: t1}, nil) {
		t.Fatal("matching createdAt must pass ExpectationMatches")
	}
	if fleetstate.ExpectationMatches(&t1, nil, proto.Interaction{CreatedAt: t2}, nil) {
		t.Fatal("mismatched createdAt must fail ExpectationMatches")
	}

	status, r, ended := fleetstate.StoredOutcome("expired", nil, nil)
	if !ended || status != "expired" || !r.Dismiss || r.Reason != proto.DismissedExpired {
		t.Fatalf("StoredOutcome(expired) = (%q, %+v, %v)", status, r, ended)
	}
}

// A view is one moment's copy: what it says of the end and the route stays, and what it hands out is the reader's own.
func TestActiveCardViewEndingAndRoute(t *testing.T) {
	seen := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ix := proto.Interaction{ID: "ix", MachineID: "mac", SessionID: "run", ToolInput: json.RawMessage(`{"a":1}`), SeenAt: &seen}
	plain := fleetstate.NewActiveCardView(ix, ix, seen, false, false, false, false, false, false, false, false, 0)
	if plain.GraceEnded() || plain.Expired() || plain.Routed() || plain.RouteWaking() || plain.RouteTodo()+plain.RouteWork() != "" {
		t.Fatalf("a card with no route and no end: %+v", plain)
	}
	routed := plain.WithEnding(true, false).WithRoute("todo", "work", true)
	if !routed.GraceEnded() || routed.Expired() || !routed.Routed() || !routed.RouteWaking() || routed.RouteTodo() != "todo" || routed.RouteWork() != "work" {
		t.Fatalf("routed view: %+v", routed)
	}
	if plain.Routed() || plain.GraceEnded() {
		t.Fatal("adding facts changed the view they were added to")
	}
	if routed.ID() != "ix" || routed.MachineID() != "mac" || routed.SessionID() != "run" {
		t.Fatalf("identity: %s %s %s", routed.ID(), routed.MachineID(), routed.SessionID())
	}
	ix.ToolInput[2], *ix.SeenAt = 'b', seen.Add(time.Hour)
	routed.Ix().ToolInput[2] = 'c'
	if got := string(routed.Ix().ToolInput); got != `{"a":1}` || !routed.Ix().SeenAt.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the view shares the live card's memory: %s %v", got, routed.Ix().SeenAt)
	}
}

func TestPermissionReconciledOnlyWithACallIdentity(t *testing.T) {
	permission := proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, ToolUseID: "c", Resumable: true}
	exactInput := permission
	exactInput.ToolUseID, exactInput.ToolName, exactInput.ToolInput = "", "Bash", json.RawMessage(`{"command":"synthetic"}`)
	if !fleetstate.TerminalReconciled(exactInput, false, false, false) {
		t.Fatal("a Claude Code permission with exact input was not eligible for reconciliation")
	}
	codex, notResumable, noIdentity := permission, permission, permission
	codex.Agent, notResumable.Resumable, noIdentity.ToolUseID = "codex", false, ""
	for _, ix := range []proto.Interaction{codex, notResumable, noIdentity} {
		if fleetstate.TerminalReconciled(ix, false, false, false) {
			t.Fatalf("a permission without a safe Claude Code call identity was reconciled: %+v", ix)
		}
	}
	if fleetstate.TerminalReconciled(permission, false, true, false) {
		t.Fatal("a prepared approval's permission was reconciled")
	}
}
