package permconfirm

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Whatever the owner sets while a task goes on, an Agent without the guard never does more than an approved card named:
// it runs in the plan mode of that card. The setting alone decides for work nobody approved, and under sandbox no
// approval is looked up (#46122).
func TestRapidReadonlyModeStaysWithinTheApproval(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		setting := rapid.SampledFrom([]string{"sandbox", "prompt"}).Draw(t, "setting")
		approved := rapid.Bool().Draw(t, "approved")
		card := rapid.SampledFrom([]string{"", proto.ModePlan, proto.ModeDefault, "acceptEdits", proto.ModeBypass}).Draw(t, "card")
		runtime := rapid.SampledFrom([]string{"claude", "codex", "cursor", ""}).Draw(t, "runtime")

		// A start knows its card, and an Agent that goes on with the work does not.
		start, looked := rapid.Bool().Draw(t, "start"), false
		mode := FollowupReadonlyMode(setting, func() bool { looked = true; return approved })
		if start {
			mode = StartReadonlyMode(setting, true, approved, &assistantwire.TaskPermissionPreview{Effective: card})
		}
		launch := assistantwire.ResolvedLaunchWire{Runtime: runtime, Capability: "readonly"}.WithReadonlyMode(mode)
		if launch.PromptOnlyReadonly() && approved && !(start && card == proto.ModePlan) {
			t.Fatalf("an Agent on instructions alone passes a card that named %q", card)
		}
		if !approved && mode != setting {
			t.Fatalf("nobody approved the work, but it follows %q instead of the setting %q", mode, setting)
		}
		if setting == "sandbox" && (looked || !launch.EnforcesReadonly()) {
			t.Fatalf("the setting enforces read-only work: looked up the approval %t, launch %+v", looked, launch)
		}
	})
}

// Going on from another Agent never widens a read-only task. After plan it is held at plan, which the escalation check
// then accepts. A task already bound to a mode, or one that follows any other mode, reaches that check as it was.
func TestRapidReadonlyCeilingOnlyNarrows(t *testing.T) {
	modes := []string{"", proto.ModePlan, proto.ModeDefault, "acceptEdits", "auto", "dontAsk", proto.ModeBypass}
	allowed := func(predecessor, mode string) bool {
		return ContinuationPermissionAllowed(predecessor, mode, true, true, false, "one", "two", false, db.TodoDecisionRow{})
	}

	// The start that was refused: a read-only task in the mode that instructions alone give it.
	if mode, bound := ReadonlyCeiling(proto.ModePlan, proto.ModeDefault, false); allowed(proto.ModePlan, proto.ModeDefault) || !bound || !allowed(proto.ModePlan, mode) {
		t.Fatalf("read-only work after plan starts in %q (bound %t), want plan", mode, bound)
	}

	rapid.Check(t, func(t *rapid.T) {
		predecessor := rapid.SampledFrom(modes).Draw(t, "predecessor")
		asked := rapid.SampledFrom(modes).Draw(t, "asked")
		wasBound := rapid.Bool().Draw(t, "bound")
		mode, bound := ReadonlyCeiling(predecessor, asked, wasBound)

		if taskapp.PermissionRank(mode, true) > taskapp.PermissionRank(asked, true) {
			t.Fatalf("after %q the task goes from %q to the wider %q", predecessor, asked, mode)
		}
		if predecessor == proto.ModePlan && !wasBound {
			if mode != proto.ModePlan || !allowed(predecessor, mode) {
				t.Fatalf("a task that asked for %q after plan starts in %q", asked, mode)
			}
			requested, allowAll := rapid.SampledFrom(modes).Draw(t, "requested"), rapid.Bool().Draw(t, "allow all")
			if !InheritsPredecessorMode(predecessor, asked, requested, true, allowAll) {
				t.Fatalf("task_plan does not hold a task that asked for %q to plan, but its start does", requested)
			}
		} else if mode != asked || bound != wasBound {
			t.Fatalf("after %q the task changed from %q (bound %t) to %q (bound %t)", predecessor, asked, wasBound, mode, bound)
		}
	})
}

// Whatever mode the launcher on the computer a task landed on settles for it, the task goes on within its predecessor's:
// the escalation check accepts it, and it never gets more than was settled. That check alone judges work that may write
// in a mode asked for by name.
func TestRapidPlacedContinuationStaysWithinItsPredecessor(t *testing.T) {
	modes := []string{"", proto.ModePlan, proto.ModeDefault, "acceptEdits", "auto", "dontAsk", proto.ModeBypass}
	// Read-only work on Claude Code settles in full access, and a launcher that takes no modes in none.
	if mode := PlacedContinuationMode(proto.ModePlan, proto.ModeBypass, nil, true); mode != proto.ModePlan {
		t.Fatalf("read-only work after plan goes on in %q, want plan", mode)
	}
	if mode := PlacedContinuationMode(proto.ModePlan, "", &modes[2], false); mode != "" {
		t.Fatalf("a launcher that takes no modes gets %q", mode)
	}
	rapid.Check(t, func(t *rapid.T) {
		predecessor := rapid.SampledFrom(modes).Draw(t, "predecessor")
		settled := rapid.SampledFrom(modes).Draw(t, "settled")
		readonly := rapid.Bool().Draw(t, "readonly")
		allowed := func(mode string) bool {
			return ContinuationPermissionAllowed(predecessor, mode, readonly, readonly, false, "one", "two", false, db.TodoDecisionRow{})
		}
		var asked *string
		if rapid.Bool().Draw(t, "caller recorded") {
			name := rapid.SampledFrom(modes).Draw(t, "asked")
			asked = &name
		}
		mode := PlacedContinuationMode(predecessor, settled, asked, readonly)

		if settled != "" && !readonly && asked != nil && *asked != "" {
			if mode != *asked {
				t.Fatalf("work that may write asked for %q and is judged by %q", *asked, mode)
			}
			return
		}
		if !allowed(mode) || taskapp.PermissionRank(mode, readonly) > taskapp.PermissionRank(settled, readonly) {
			t.Fatalf("after %q a task (read-only %t) settled at %q goes on in %q", predecessor, readonly, settled, mode)
		}
		if allowed(settled) && mode != settled {
			t.Fatalf("after %q a task (read-only %t) loses the mode it may have: %q, not %q", predecessor, readonly, mode, settled)
		}
		if readonly && mode != settled && mode != proto.ModePlan && mode != proto.ModeDefault {
			t.Fatalf("after %q read-only work is narrowed to %q", predecessor, mode)
		}
	})
}

// Until its role is resolved, only a read-only task that names the predecessor's own role counts as staying on the
// predecessor's launcher. Any other task is compared by the launcher it named, or else the default one.
func TestSameRoleLauncher(t *testing.T) {
	for _, tc := range []struct {
		readonly          bool
		role, predecessor string
		want              string
	}{
		{true, "audit", "audit", "codex"},
		{true, "audit", "build", ""},
		{true, "audit", "", ""},
		{true, "", "", ""},
		{false, "audit", "audit", ""},
	} {
		if got := SameRoleLauncher(tc.readonly, tc.role, tc.predecessor, "codex"); got != tc.want {
			t.Errorf("read-only %t, role %q after %q: launcher %q, want %q", tc.readonly, tc.role, tc.predecessor, got, tc.want)
		}
	}
}
