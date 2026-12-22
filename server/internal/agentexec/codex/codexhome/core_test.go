package codexhome

import (
	"strings"
	"testing"
	"time"
)

func TestBudget(t *testing.T) {
	if got := Budget(0, DefaultScanWait); got != DefaultScanWait {
		t.Fatalf("zero budget = %v, want default %v", got, DefaultScanWait)
	}
	if got := Budget(5*time.Second, DefaultScanWait); got != 5*time.Second {
		t.Fatalf("positive budget = %v, want 5s", got)
	}
}

func TestAbsentBackoff(t *testing.T) {
	cases := []struct {
		sameDefault bool
		misses      int
		want        time.Duration
	}{
		{true, 5, time.Second},
		{false, 0, time.Second},
		{false, 1, time.Second},
		{false, 2, 5 * time.Second},
		{false, 3, 15 * time.Second},
		{false, 4, 60 * time.Second},
	}
	for _, c := range cases {
		if got := AbsentBackoff(c.sameDefault, c.misses); got != c.want {
			t.Fatalf("AbsentBackoff(%v,%d) = %v, want %v", c.sameDefault, c.misses, got, c.want)
		}
	}
}

func TestCompletedAndWaitReason(t *testing.T) {
	if CompletedReason(true) != "" {
		t.Fatal("completed ok must carry no reason")
	}
	if CompletedReason(false) != ReasonError {
		t.Fatalf("failed completed reason = %q", CompletedReason(false))
	}
	started := time.Unix(1_700_000_000, 0)
	deadlineSpent := started.Add(50 * time.Millisecond)
	if got := WaitReason(started, deadlineSpent, DefaultScanWait); got != ReasonListBudgetSpent {
		t.Fatalf("spent deadline reason = %q", got)
	}
	deadlineOK := started.Add(time.Second)
	if got := WaitReason(started, deadlineOK, DefaultScanWait); got != ReasonStall {
		t.Fatalf("overrun reason = %q, want %q", got, ReasonStall)
	}
	if !Overdue(started, started.Add(2*time.Second), time.Second) {
		t.Fatal("expected overdue")
	}
	if Overdue(time.Time{}, time.Now(), time.Second) {
		t.Fatal("zero start must not be overdue")
	}
}

func TestVersionAtLeast(t *testing.T) {
	min := [3]int{0, 169, 0}
	cases := map[string]bool{
		"0.169.0":      true,
		"0.172.3":      true,
		"0.168.9":      false,
		"0.169":        false,
		"not-a-ver":    false,
		"1.0.0-beta.1": true,
	}
	for v, want := range cases {
		if got := VersionAtLeast(v, min); got != want {
			t.Fatalf("VersionAtLeast(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestTextGoalAllowed(t *testing.T) {
	if !TextGoalAllowed("run the tests") {
		t.Fatal("plain text must be allowed")
	}
	if TextGoalAllowed("/goal something") {
		t.Fatal("leading slash must be rejected")
	}
}

func TestDirection(t *testing.T) {
	if Direction(true) != "pause" || Direction(false) != "resume" {
		t.Fatal("direction mismatch")
	}
}

func TestPlanTerminalGoal(t *testing.T) {
	min := [3]int{0, 172, 0}
	plan, ok := PlanTerminalGoal("pause", "0.172.0", min)
	if !ok || plan.Command() != "/goal pause" || plan.Want() != "paused" || plan.Result() != "paused" {
		t.Fatalf("pause plan = %+v ok=%v", plan, ok)
	}
	plan, ok = PlanTerminalGoal("resume", "0.173.0", min)
	if !ok || plan.Want() != "active" || plan.Result() != "resumed" {
		t.Fatalf("resume plan = %+v ok=%v", plan, ok)
	}
	if _, ok := PlanTerminalGoal("pause", "0.171.0", min); ok {
		t.Fatal("old Codex must be unsupported")
	}
}

func TestGoalUpdateMatches(t *testing.T) {
	typedAt := time.Unix(1_700_000_100, 0)
	u := NewGoalUpdate("paused", typedAt.Unix(), "digest")
	if !GoalUpdateMatches(u, "paused", typedAt.Add(500*time.Millisecond)) {
		t.Fatal("within tolerance must match")
	}
	if GoalUpdateMatches(u, "active", typedAt) {
		t.Fatal("different status must not match")
	}
	old := NewGoalUpdate("paused", typedAt.Add(-10*time.Second).Unix(), "digest")
	if GoalUpdateMatches(old, "paused", typedAt) {
		t.Fatal("old update outside tolerance must not match")
	}
}

func TestVerifiedHomeAndGates(t *testing.T) {
	if !VerifiedHome(true, false, false) {
		t.Fatal("completed present home without probe must verify")
	}
	if VerifiedHome(true, true, false) || VerifiedHome(true, false, true) || VerifiedHome(false, false, false) {
		t.Fatal("absent/probe/failed home must not verify")
	}
	if !CanUseSnapshotForScan(true, true, time.Second, 15*time.Second) {
		t.Fatal("fresh verified same run must be usable")
	}
	if CanUseSnapshotForScan(true, false, time.Second, 15*time.Second) {
		t.Fatal("different run must not be usable")
	}
	if CanUseSnapshotForScan(true, true, 20*time.Second, 15*time.Second) {
		t.Fatal("run past grace must not be usable")
	}
	if !CanUseSnapshotForBusyCache(true, time.Second, time.Second, 15*time.Second, true) {
		t.Fatal("brief contention within grace must be usable")
	}
	if CanUseSnapshotForBusyCache(true, 20*time.Second, time.Second, 15*time.Second, true) {
		t.Fatal("contention past grace must not be usable")
	}
}

func TestClassifySnapshotFailureOrder(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	// Refresh past grace wins over every later condition.
	f := NewSnapshotFacts(now, now.Add(-time.Minute), 15*time.Second, 100*time.Millisecond,
		false, false, false, time.Time{}, false, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != ReasonRefreshPastGrace {
		t.Fatalf("past grace = %q", got)
	}
	// No scan at all.
	f = NewSnapshotFacts(now, now, 15*time.Second, 100*time.Millisecond,
		false, false, false, time.Time{}, false, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != ReasonNoIndexSnapshot {
		t.Fatalf("no scan = %q", got)
	}
	// Failed scan.
	f = NewSnapshotFacts(now, now, 15*time.Second, 100*time.Millisecond,
		true, false, false, time.Time{}, false, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != ReasonSnapshotFailed {
		t.Fatalf("failed scan = %q", got)
	}
	// Absent scan.
	f = NewSnapshotFacts(now, now, 15*time.Second, 100*time.Millisecond,
		true, true, true, now.Add(time.Minute), false, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != ReasonSnapshotAbsent {
		t.Fatalf("absent = %q", got)
	}
	// Probe running.
	f = NewSnapshotFacts(now, now, 15*time.Second, 100*time.Millisecond,
		true, true, false, now.Add(time.Minute), true, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != ReasonProbeRunning {
		t.Fatalf("probe = %q", got)
	}
	// No run and a verification far past its fresh window.
	f = NewSnapshotFacts(now, now, 15*time.Second, 100*time.Millisecond,
		true, true, false, now.Add(-5*time.Minute), false, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != ReasonSnapshotExpired {
		t.Fatalf("expired = %q", got)
	}
	// No run but still fresh: usable.
	f = NewSnapshotFacts(now, now, 15*time.Second, 100*time.Millisecond,
		true, true, false, now.Add(time.Minute), false, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != "" {
		t.Fatalf("fresh snapshot must classify usable, got %q", got)
	}
}

func TestResolveHerdrOwnerPrecedence(t *testing.T) {
	// Pane map wins and is verified.
	d := ResolveHerdrOwner(NewHerdrOwnerFacts("/pane-home", "", false, false, nil, true, false, false, "/def"))
	if d.Home() != "/pane-home" || !d.Verified() {
		t.Fatalf("pane map decision = %+v", d)
	}
	// Bound usable thread.
	d = ResolveHerdrOwner(NewHerdrOwnerFacts("", "/bound", true, true, nil, true, false, false, "/def"))
	if d.Home() != "/bound" || !d.Verified() {
		t.Fatalf("bound decision = %+v", d)
	}
	// Unique reported match is unverified until revalidated.
	matches := []OwnerThread{NewOwnerThread("/a", "t1", "/a/t1.jsonl")}
	d = ResolveHerdrOwner(NewHerdrOwnerFacts("", "", false, false, matches, false, false, false, "/def"))
	if d.Home() != "/a" || d.Verified() {
		t.Fatalf("reported match decision = %+v (want unverified)", d)
	}
	// No evidence falls back to the default home, unverified.
	d = ResolveHerdrOwner(NewHerdrOwnerFacts("", "", false, false, nil, true, false, false, "/def"))
	if d.Home() != "/def" || d.Verified() {
		t.Fatalf("default decision = %+v", d)
	}
}

// TestResolveHerdrOwnerReportedIDSkipsTitleGuard restores the pre-Wave-4
// precedence: the named-title ambiguity guard fires only when no reported id was
// supplied. A non-empty reported id that the registry has not indexed yet must
// still fall back to the default home so mainThreadRollout can resolve the
// precise rollout and bind the live Herdr/Core pane.
func TestResolveHerdrOwnerReportedIDSkipsTitleGuard(t *testing.T) {
	const defaultHome = "/default-home"

	// Multiple homes, a named title and a non-empty reported id the registry
	// missed: do not claim ambiguity; fall back to the default home, unverified
	// so the node revalidates the rollout before binding.
	d := ResolveHerdrOwner(NewHerdrOwnerFacts(
		"", "", false, false, nil, false, true, true, defaultHome))
	if d.Home() != defaultHome {
		t.Fatalf("reported id with registry miss home = %q, want default %q", d.Home(), defaultHome)
	}
	if d.Verified() {
		t.Fatalf("default-home fallback must stay unverified, got %+v", d)
	}

	// The same multi-home named title with no reported id stays ambiguous.
	d = ResolveHerdrOwner(NewHerdrOwnerFacts(
		"", "", false, false, nil, true, true, true, defaultHome))
	if d.Home() != "" {
		t.Fatalf("empty reported id under a named multi-home title home = %q, want empty", d.Home())
	}
	if d.Verified() {
		t.Fatalf("ambiguous title decision must be unverified, got %+v", d)
	}
}

func TestRewriteCandidate(t *testing.T) {
	if !RewriteCandidate("pub-hook", "hook", "") {
		t.Fatal("a distinct nonempty hook id is a candidate")
	}
	if RewriteCandidate("same", "same", "same") {
		t.Fatal("all-equal ids should not be a rewrite candidate")
	}
	if !RewriteCandidate("pub", "hook", "bound") {
		t.Fatal("distinct ids should be a candidate")
	}
	if RewriteCandidate("pub", "", "") {
		t.Fatal("empty hook and bound are not candidates")
	}
}

func TestRolloutVersion(t *testing.T) {
	r := strings.NewReader("{\"type\":\"session_meta\",\"payload\":{\"cli_version\":\"0.172.0\"}}\n")
	if got := RolloutVersion(r); got != "0.172.0" {
		t.Fatalf("RolloutVersion = %q", got)
	}
	if got := RolloutVersion(strings.NewReader("no meta here\n")); got != "" {
		t.Fatalf("missing version = %q", got)
	}
}

func TestStartOutcomeAccessors(t *testing.T) {
	ts := time.Unix(1, 0)
	o := NewStartOutcome(true, false, "/p", ts)
	if !o.Set() || o.Fallback() || o.Path() != "/p" || !o.TypedAt().Equal(ts) {
		t.Fatalf("outcome accessors wrong: %+v", o)
	}
}
