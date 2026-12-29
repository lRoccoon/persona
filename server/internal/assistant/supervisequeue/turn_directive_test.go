package supervisequeue

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

var (
	directiveDay = time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	agentA       = NewTurnAgent("box", "sess-a")
	agentB       = NewTurnAgent("box", "sess-b")
	wholeTask    = TurnAgent{}                   // a verdict, or anything of a task with one agent
	nobody       = ScopedTurnAgent(2, "box", "") // a signal without a session in a task with two agents
)

func directiveAt(seconds int) time.Time {
	return directiveDay.Add(time.Duration(seconds) * time.Second)
}

func TestScopedTurnAgent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agents  int
		session string
		want    TurnAgent
	}{
		{"the only agent stands for the whole task", 1, "sess-a", wholeTask},
		{"a task without a listed agent is the whole task", 0, "sess-a", wholeTask},
		{"and so does its signal without a session", 1, "", wholeTask},
		{"one of two is itself", 2, "sess-a", agentA},
		{"a signal without a session is nobody's", 2, "", TurnAgent{nobody: true}},
	} {
		if got := ScopedTurnAgent(tc.agents, "box", tc.session); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if NewTurnAgent("box", "").Known() || nobody.Known() || nobody == wholeTask || !agentA.Known() {
		t.Fatal("an agent is known by its session")
	}
}

// A directive to one agent moves that agent's cutoff and nobody else's; a signal nobody could place has the whole
// task's cutoff alone.
func TestTurnDirectiveCutoffIsByAgent(t *testing.T) {
	var whole map[string]time.Time
	var byAgent map[string]TurnDirectives
	if NoteTurnDirective(&whole, &byAgent, "", agentA, directiveAt(1)) || NoteTurnDirective(&whole, &byAgent, "todo", agentA, time.Time{}) {
		t.Fatal("a directive without a task or a time was recorded")
	}
	if !NoteTurnDirective(&whole, &byAgent, "todo", agentA, directiveAt(10)) {
		t.Fatal("the first directive to A was not recorded")
	}
	if NoteTurnDirective(&whole, &byAgent, "todo", agentA, directiveAt(10)) || NoteTurnDirective(&whole, &byAgent, "todo", agentA, directiveAt(5)) {
		t.Fatal("a directive no later than the kept one was recorded")
	}
	if whole != nil {
		t.Fatalf("a directive to one of the task's agents moved the whole task's cutoff: %v", whole)
	}
	cut := func(agent TurnAgent) time.Time { return TurnDirectiveCutoff(whole["todo"], byAgent["todo"], agent) }
	if got := cut(agentA); !got.Equal(directiveAt(10)) {
		t.Fatalf("A's cutoff = %v", got)
	}
	if got := cut(agentB); !got.IsZero() {
		t.Fatalf("a directive to A gave B a cutoff: %v", got)
	}
	if got := cut(nobody); !got.IsZero() {
		t.Fatalf("a directive to A gave a signal nobody could place a cutoff: %v", got)
	}
	if NoteTurnDirective(&whole, &byAgent, "todo", nobody, directiveAt(7)) {
		t.Fatal("a directive to nobody was kept")
	}
	if !NoteTurnDirective(&whole, &byAgent, "todo", wholeTask, directiveAt(7)) { // a verdict
		t.Fatal("the verdict was not recorded")
	}
	if got := cut(agentA); !got.Equal(directiveAt(10)) {
		t.Fatalf("an earlier verdict moved A's cutoff back: %v", got)
	}
	for _, agent := range []TurnAgent{agentB, nobody} {
		if got := cut(agent); !got.Equal(directiveAt(7)) {
			t.Fatalf("the verdict's cutoff for %+v = %v", agent, got)
		}
	}
	if got := cut(NewTurnAgent("other-box", "sess-a")); !got.Equal(directiveAt(7)) {
		t.Fatalf("the same session id on another computer got A's cutoff: %v", got)
	}
}

// What the ledger stored is pinned: the list of agents under agent_directives, and the handled mark's agent.
func TestTurnDirectivesStoredShape(t *testing.T) {
	d, _ := TurnDirectives{}.Noted(agentA, directiveAt(10))
	d, _ = d.Noted(agentB, directiveAt(20))
	before := d
	d, _ = d.Noted(agentA, directiveAt(30))
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"machine":"box","session":"sess-a","at":"2026-12-29T10:00:30Z"},{"machine":"box","session":"sess-b","at":"2026-12-29T10:00:20Z"}]`
	if string(raw) != want {
		t.Fatalf("stored\n got %s\nwant %s", raw, want)
	}
	if got := before.At(agentA); !got.Equal(directiveAt(10)) {
		t.Fatalf("a later directive changed a copy taken before it: %v", got)
	}
	var back TurnDirectives
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.At(agentA).Equal(directiveAt(30)) || !back.At(agentB).Equal(directiveAt(20)) {
		t.Fatalf("read back %+v", back)
	}
	if raw, _ := json.Marshal(TurnDirectives{}); string(raw) != "[]" {
		t.Fatalf("none stored as %s", raw)
	}
	// An entry that names nobody is not a cutoff for everybody.
	if err := json.Unmarshal([]byte(`[{"machine":"box","session":"","at":"2026-12-29T10:00:30Z"},{"machine":"box","session":"sess-b"}]`), &back); err != nil {
		t.Fatal(err)
	}
	if !back.At(agentB).IsZero() || !back.At(nobody).IsZero() {
		t.Fatalf("entries without a session or a time were read as cutoffs: %+v", back)
	}

	mark := map[string]TurnHandledMark{}
	stop := NewTurnScoped("todo", "work-1", false, true, directiveAt(1), directiveAt(2)).Of(agentA)
	RecordTurnHandled(&mark, []TurnScoped{stop}, scopedSelf, directiveAt(3))
	raw, _ = json.Marshal(mark["todo"])
	const wantMark = `{"idle_key":"work-1","idle_at":"2026-12-29T10:00:01Z","handled_at":"2026-12-29T10:00:03Z","machine":"box","session":"sess-a"}`
	if string(raw) != wantMark {
		t.Fatalf("stored mark\n got %s\nwant %s", raw, wantMark)
	}
	var read TurnHandledMark
	if err := json.Unmarshal(raw, &read); err != nil || read != mark["todo"] {
		t.Fatalf("mark read back %+v (%v), want %+v", read, err, mark["todo"])
	}
}

// A handled mark is about one agent's turn: it makes that agent's late sibling one, and never another agent's nor a
// signal nobody could place. A mark kept before marks named their agent is read as it was, so the upgrade tells
// nothing twice; nobody's signal leaves no mark at all.
func TestTurnHandledMarkIsByAgent(t *testing.T) {
	stopOf := func(agent TurnAgent) TurnScoped {
		return NewTurnScoped("todo", "work-1", false, true, directiveAt(1), directiveAt(2)).Of(agent)
	}
	reportOf := func(agent TurnAgent, key string, at int) TurnScoped {
		return NewTurnScoped("todo", key, true, false, directiveAt(at), directiveAt(at)).Of(agent)
	}
	marks := map[string]TurnHandledMark{}
	RecordTurnHandled(&marks, []TurnScoped{stopOf(agentA)}, scopedSelf, directiveAt(5))
	for _, tc := range []struct {
		name  string
		agent TurnAgent
		want  bool
	}{
		{"the same agent's older report", agentA, true},
		{"another agent's older report", agentB, false},
		{"a report nobody could place", nobody, false},
		{"a report of the task once it has one agent", wholeTask, false},
	} {
		if got := marks["todo"].Suppresses(reportOf(tc.agent, "rep", 3)); got != tc.want {
			t.Errorf("%s: suppressed = %v, want %v", tc.name, got, tc.want)
		}
	}
	var legacy TurnHandledMark
	if err := json.Unmarshal([]byte(`{"idle_key":"work-1","idle_at":"2026-12-29T10:00:01Z","handled_at":"2026-12-29T10:00:05Z"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []TurnAgent{agentA, agentB, wholeTask} {
		if !legacy.Suppresses(reportOf(agent, "rep", 3)) {
			t.Errorf("a mark stored before marks named their agent no longer covers %+v: told twice by the upgrade", agent)
		}
	}
	if legacy.Suppresses(reportOf(nobody, "rep", 3)) {
		t.Error("a report nobody could place was taken for a late sibling")
	}
	// B's signal handled next: the mark is B's from then on, and what it kept of A's turn is gone with it.
	RecordTurnHandled(&marks, []TurnScoped{reportOf(agentB, "rep-b", 6)}, scopedSelf, directiveAt(7))
	if marks["todo"].Suppresses(stopOf(agentA)) {
		t.Error("B's handled report made A's stop a late sibling")
	}
	if marks["todo"].Suppresses(reportOf(agentA, "rep", 3)) {
		t.Error("A's stop, handled before B's report, still made A's report a late sibling under B's mark")
	}
	before := marks["todo"]
	if _, _, changed := RecordTurnHandled(&marks, []TurnScoped{stopOf(nobody)}, scopedSelf, directiveAt(9)); changed || marks["todo"] != before {
		t.Errorf("nobody's stop left a mark: %+v", marks["todo"])
	}
}

// What a directive retired was handled when the directive was given. Its bookkeeping gets here later, and a report
// the agent's next turn made in between is no late sibling of the stop: it is told (#48903).
func TestWhatADirectiveRetiredWasHandledAtItsCutoff(t *testing.T) {
	var byAgent TurnDirectives
	byAgent, _ = byAgent.Noted(agentA, directiveAt(10))
	stop := NewTurnScoped("todo", "work-1", false, true, directiveAt(1), directiveAt(2)).Of(agentA).Under(time.Time{}, byAgent)
	old := NewTurnScoped("todo", "rep-old", true, false, directiveAt(3), directiveAt(3)).Of(agentA).Under(time.Time{}, byAgent)
	marks := map[string]TurnHandledMark{}
	RecordTurnHandled(&marks, []TurnScoped{stop, old}, scopedSelf, directiveAt(20)) // the bookkeeping, ten seconds late
	between := NewTurnScoped("todo", "rep-new", true, false, directiveAt(15), directiveAt(15)).Of(agentA).Under(time.Time{}, byAgent)
	if between.Suppressed(marks["todo"]) {
		t.Errorf("a report made after the directive and before its bookkeeping was taken for a late sibling: %+v", marks["todo"])
	}
	late := NewTurnScoped("todo", "rep-late", true, false, directiveAt(4), directiveAt(4)).Of(agentA).Under(time.Time{}, byAgent)
	if !late.Suppressed(marks["todo"]) {
		t.Error("a report of the turn the directive dealt with was not suppressed")
	}
	// Without a directive the mark is made when its signals are told, as before.
	plain := map[string]TurnHandledMark{}
	RecordTurnHandled(&plain, []TurnScoped{stop.Under(time.Time{}, TurnDirectives{})}, scopedSelf, directiveAt(20))
	if !plain["todo"].Suppresses(between.Under(time.Time{}, TurnDirectives{})) {
		t.Error("a stop that was told no longer makes the older report of its turn a late sibling")
	}
}

// The rest of a queued message is gathered again only when something was struck from it.
func TestStruckRest(t *testing.T) {
	even := func(n int) bool { return n%2 == 0 }
	if got := StruckRest([]int{1, 2, 3, 4}, even); len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Errorf("rest = %v, want what was not struck", got)
	}
	if got := StruckRest([]int{1, 3}, even); got != nil {
		t.Errorf("nothing was struck and the rest is %v: the message stays", got)
	}
	if got := StruckRest([]int{2, 4}, even); len(got) != 0 {
		t.Errorf("all was struck and the rest is %v", got)
	}
}

func TestTurnRetractionRetires(t *testing.T) {
	never := func() bool { t.Helper(); t.Fatal("kept was asked"); return false }
	stop := func(agent TurnAgent, at int) TurnScoped {
		return NewTurnScoped("todo", "work", false, true, directiveAt(at), directiveAt(at)).Of(agent)
	}
	report := func(agent TurnAgent, at int) TurnScoped {
		return NewTurnScoped("todo", "rep", true, false, directiveAt(at), directiveAt(at)).Of(agent)
	}
	other := NewTurnScoped("todo", "promise:1", false, false, directiveAt(1), directiveAt(1)).Of(agentA)
	toA, verdict := DirectiveRetraction(agentA, directiveAt(10)), DirectiveRetraction(wholeTask, directiveAt(10))
	if !toA.Directive() || StartRetraction(agentA).Directive() {
		t.Fatal("Directive")
	}
	for _, tc := range []struct {
		name           string
		r              TurnRetraction
		g              TurnScoped
		stop, followUp bool
		want           bool
	}{
		{"a directive retires its agent's earlier report", toA, report(agentA, 5), false, false, true},
		{"and its report of the same instant", toA, report(agentA, 10), false, false, true},
		{"not its later report", toA, report(agentA, 11), false, false, false},
		{"not another agent's earlier report", toA, report(agentB, 5), false, false, false},
		{"not a report nobody could place", toA, report(nobody, 5), false, false, false},
		{"a directive retires its agent's earlier stop", toA, stop(agentA, 5), true, false, true},
		{"not another agent's stop", toA, stop(agentB, 5), true, false, false},
		{"not a stop nobody could place", toA, stop(nobody, 5), true, false, false},
		{"not its agent's later stop", toA, stop(agentA, 11), true, false, false},
		{"not a follow-up stop", toA, stop(agentA, 5), true, true, false},
		{"not a signal that is neither", toA, other, false, false, false},
		{"a verdict retires every agent's earlier report", verdict, report(agentB, 5), false, false, true},
		{"and a stop nobody could place", verdict, stop(nobody, 5), true, false, true},
		{"not a later one", verdict, report(agentB, 11), false, false, false},
		{"a verdict without a time retires no report", DirectiveRetraction(wholeTask, time.Time{}), report(agentA, 5), false, false, false},
		{"a start retires its agent's stop", StartRetraction(agentA), stop(agentA, 5), true, false, true},
		{"and a stop nobody could place: the task works again", StartRetraction(agentA), stop(nobody, 5), true, false, true},
		{"and the stop of a task with one agent", StartRetraction(wholeTask), stop(wholeTask, 5), true, false, true},
		{"and any stop when nobody says who started", StartRetraction(wholeTask), stop(agentB, 5), true, false, true},
		{"and a follow-up stop", StartRetraction(agentA), stop(nobody, 5), true, true, true},
		{"not a stop known to be another agent's", StartRetraction(agentA), stop(agentB, 5), true, false, false},
		{"a start nobody could name retires every agent's stop", StartRetraction(nobody), stop(agentB, 5), true, false, true},
		{"a start leaves another agent's report", StartRetraction(agentA), report(agentB, 5), false, false, false},
		{"and a report nobody could place", StartRetraction(agentA), report(nobody, 5), false, false, false},
		{"and a signal that is neither", StartRetraction(agentA), other, false, false, false},
	} {
		if got := tc.r.Retires(tc.g, tc.stop, tc.followUp, never); got != tc.want {
			t.Errorf("%s: retires = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, kept := range []bool{true, false} {
		if got := StartRetraction(agentA).Retires(report(agentA, 5), false, false, func() bool { return kept }); got == kept {
			t.Errorf("a start retires its agent's report unless it is kept: kept %v, retires %v", kept, got)
		}
		if got := StartRetraction(nobody).Retires(report(agentA, 5), false, false, func() bool { return kept }); got == kept {
			t.Errorf("a start nobody could name retires any agent's report unless it is kept: kept %v, retires %v", kept, got)
		}
		if got := StartRetraction(wholeTask).Retires(report(agentB, 5), false, false, func() bool { return kept }); got == kept {
			t.Errorf("a start of the whole task retires any agent's report unless it is kept: kept %v, retires %v", kept, got)
		}
	}
}

func TestTurnEnded(t *testing.T) {
	for _, tc := range []struct {
		name      string
		turnAgent TurnAgent
		begun     bool
		at        int
		agent     TurnAgent
		want      bool
	}{
		{"the agent's own turn ended since", agentA, true, 6, agentA, true},
		{"at the same instant", agentA, true, 5, agentA, true},
		{"it ended before", agentA, true, 4, agentA, false},
		{"the ledger's turn is not past its start", agentA, false, 6, agentA, false},
		{"another agent's turn says nothing", agentB, true, 6, agentA, false},
		{"any turn counts for a report nobody could place", agentB, true, 6, nobody, true},
	} {
		if got := TurnEnded(tc.turnAgent, tc.begun, directiveAt(tc.at), tc.agent, directiveAt(5)); got != tc.want {
			t.Errorf("%s: ended = %v, want %v", tc.name, got, tc.want)
		}
	}
	if TurnEnded(agentA, true, directiveAt(6), agentA, time.Time{}) {
		t.Error("a turn ended since no time")
	}
}

// directiveEvent is one thing the property test below does to a task with two agents.
type directiveEvent struct {
	kind  string // "directive", "verdict", "restart"
	agent int    // 0: A, 1: B
	at    int
}

func (e directiveEvent) String() string { return fmt.Sprintf("%s(%d)@%d", e.kind, e.agent, e.at) }

// Whatever directives, verdicts and restarts a task with two agents sees, in whatever order, a signal is covered by
// the supervisor's directives exactly when a verdict, or a directive to its own agent, came at or after the turn it
// speaks of. The expected answer is computed from the list of events alone, never from what the ledger keeps.
func TestADirectiveCoversOnlyItsAgentsSignals(t *testing.T) {
	agents := []TurnAgent{agentA, agentB}
	rapid.Check(t, func(rt *rapid.T) {
		events := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) directiveEvent {
			return directiveEvent{
				kind:  rapid.SampledFrom([]string{"directive", "directive", "verdict", "restart"}).Draw(rt, "kind"),
				agent: rapid.IntRange(0, 1).Draw(rt, "agent"),
				at:    rapid.IntRange(1, 40).Draw(rt, "at"),
			}
		}), 0, 12).Draw(rt, "events")
		var whole map[string]time.Time
		var byAgent map[string]TurnDirectives
		for _, e := range events {
			switch e.kind {
			case "directive":
				NoteTurnDirective(&whole, &byAgent, "todo", agents[e.agent], directiveAt(e.at))
			case "verdict":
				NoteTurnDirective(&whole, &byAgent, "todo", wholeTask, directiveAt(e.at))
			case "restart": // what the ledger stored is all the next manager has
				raw, err := json.Marshal(struct {
					Whole   map[string]time.Time      `json:"directives,omitempty"`
					ByAgent map[string]TurnDirectives `json:"agent_directives,omitempty"`
				}{whole, byAgent})
				if err != nil {
					rt.Fatal(err)
				}
				whole, byAgent = nil, nil
				var doc struct {
					Whole   map[string]time.Time      `json:"directives,omitempty"`
					ByAgent map[string]TurnDirectives `json:"agent_directives,omitempty"`
				}
				if err := json.Unmarshal(raw, &doc); err != nil {
					rt.Fatal(err)
				}
				whole, byAgent = doc.Whole, doc.ByAgent
			}
		}
		turnAt := rapid.IntRange(0, 41).Draw(rt, "turnAt")
		who := rapid.IntRange(0, 2).Draw(rt, "who") // 2: a signal nobody could place
		report := rapid.Bool().Draw(rt, "report")
		signalAgent := nobody
		if who < 2 {
			signalAgent = agents[who]
		}
		want := false
		for _, e := range events {
			if e.at >= turnAt && (e.kind == "verdict" || e.kind == "directive" && who == e.agent) {
				want = true
			}
		}
		g := NewTurnScoped("todo", "key", report, !report, directiveAt(turnAt), directiveAt(turnAt)).Of(signalAgent)
		if got := g.Under(whole["todo"], byAgent["todo"]).Suppressed(TurnHandledMark{}); got != want {
			rt.Fatalf("after %v a signal of agent %d about the turn at %d: covered = %v, want %v", events, who, turnAt, got, want)
		}
		// The directive that arrives now retires what waits by the same rule.
		last := directiveEvent{kind: rapid.SampledFrom([]string{"directive", "verdict"}).Draw(rt, "lastKind"), agent: rapid.IntRange(0, 1).Draw(rt, "lastAgent"), at: rapid.IntRange(1, 40).Draw(rt, "lastAt")}
		r := DirectiveRetraction(wholeTask, directiveAt(last.at))
		if last.kind == "directive" {
			r = DirectiveRetraction(agents[last.agent], directiveAt(last.at))
		}
		wantRetired := turnAt <= last.at && (last.kind == "verdict" || who == last.agent)
		if got := r.Retires(g, !report, false, func() bool { rt.Fatal("kept was asked of a directive"); return false }); got != wantRetired {
			rt.Fatalf("%v retires a waiting signal of agent %d about the turn at %d: %v, want %v", last, who, turnAt, got, wantRetired)
		}
	})
}
