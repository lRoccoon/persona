package startfailure

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// task_plan refuses exactly when NextStep says retry or wait. Every state it sends to task_retry is one task_retry takes:
// a start with its key kept or in line for its computer, or one being remedied with retries left.
func TestNextStep(t *testing.T) {
	const most = 3
	for bits := range 1 << 6 {
		on := func(i int) bool { return bits>>i&1 == 1 }
		inFlight, gated, keyed, reconnect, remedied, queued := on(0), on(1), on(2), on(3), on(4), on(5)
		for retries := range most + 1 {
			retry, wait := NextStep(inFlight, gated, keyed, reconnect, remedied, queued, retries, most)
			taken := keyed || reconnect || remedied && retries < most
			why := PlanRefusal(inFlight, gated, keyed, reconnect, remedied, queued, retries, most)
			switch {
			case (why != "") != (retry || wait), strings.Contains(why, "use task_retry") != retry, wait && why != StartingAgain:
				t.Errorf("%06b, %d retries: retry %v, wait %v, but a plan is refused with %q", bits, retries, retry, wait, why)
			case retry && wait:
				t.Errorf("%06b, %d retries: both retry and wait", bits, retries)
			case retry && (!taken || inFlight || gated):
				t.Errorf("%06b, %d retries: sent to task_retry, which refuses it", bits, retries)
			case wait && !inFlight && !queued:
				t.Errorf("%06b, %d retries: waits for a start that is neither running nor queued", bits, retries)
			case !retry && !wait && taken && !gated:
				t.Errorf("%06b, %d retries: a plan would start a second Agent", bits, retries)
			}
		}
	}
}

func TestKeptTab(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	kept := map[string]string{"pane": "w1:p2", "kept_until": now.Add(time.Minute).Format(time.RFC3339)}
	for _, code := range []string{proto.CodeShellWaiting, proto.CodeAgentStartStalled} {
		if pane, until := KeptTab(code, kept, now); pane != "w1:p2" || !until.Equal(now.Add(time.Minute)) {
			t.Errorf("%s keeps %q until %v", code, pane, until)
		}
		if pane, _ := KeptTab(code, kept, now.Add(time.Minute)); pane != "" {
			t.Errorf("%s: %q is kept past its time", code, pane)
		}
	}
	kept["reason"] = "hooks_review"
	if pane, _ := KeptTab(proto.CodeAgentStartStalled, kept, now); pane != "" {
		t.Error("an owner-only review entered general terminal recovery")
	}
	delete(kept, "reason")
	if pane, _ := KeptTab(proto.CodeStartLineRejected, kept, now); pane != "" {
		t.Errorf("a start that keeps no tab has %q", pane)
	}
	if pane, _ := KeptTab(proto.CodeShellWaiting, map[string]string{"pane": "w1:p2"}, now); pane != "" {
		t.Errorf("a tab with no time is kept: %q", pane)
	}
}

func TestRemedyReason(t *testing.T) {
	if got, err := RemedyReason("  try again "); err != nil || got != "try again" {
		t.Errorf("reason = %q, %v", got, err)
	}
	for _, bad := range []string{" ", strings.Repeat("字", remedyReasonMax+1)} { // i18n-ignore: counted in characters, not bytes
		if _, err := RemedyReason(bad); err == nil {
			t.Errorf("%d bytes accepted", len(bad))
		}
	}
}

func TestNextStepInFlightAlwaysWaits(t *testing.T) {
	retry, wait := NextStep(true, false, false, false, false, false, 0, 3)
	if retry || !wait {
		t.Fatalf("NextStep(inFlight=true, unkeyed) = (retry=%v, wait=%v), want (false, true)", retry, wait)
	}
	if why := PlanRefusal(true, false, false, false, false, false, 0, 3); why != StartingAgain {
		t.Fatalf("PlanRefusal(inFlight=true, unkeyed) = %q, want %q", why, StartingAgain)
	}
	if got := ReuseStartPendingReason(false, false, false, true, StartingAgain, true); got != "another plan is starting an agent on it" {
		t.Fatalf("ReuseStartPendingReason(reusing=true) = %q, want reusing reason", got)
	}
	if got := ReuseStartPendingReason(false, false, false, false, "", true); got != StartingAgain {
		t.Fatalf("ReuseStartPendingReason(inFlight=true) = %q, want %q", got, StartingAgain)
	}
}

func TestWithDefaultLauncher(t *testing.T) {
	if got := WithDefaultLauncher(nil, "codex"); got["launcher"] != "codex" {
		t.Fatalf("WithDefaultLauncher(nil) = %v, want launcher=codex", got)
	}
	if got := WithDefaultLauncher(map[string]string{"launcher": "claude"}, "codex"); got["launcher"] != "claude" {
		t.Fatalf("WithDefaultLauncher(existing) = %v, want launcher=claude", got)
	}
}
