package triage_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/triage"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The window the window tests sort: a fortnight long ago, as a backfill fills it.
var (
	since = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	until = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
)

// putAt stores a pending conversation line written at at; its id.
func (w *world) putAt(at time.Time, session, text string) int64 {
	return w.st.Put(db.OwnerUtteranceRow{At: at, Channel: db.UtteranceChannelPersona, MachineID: "mac-1", SessionID: session,
		ItemID: "item-" + at.Format(time.RFC3339Nano) + "-" + session, Text: text, Source: db.UtteranceSourceOwnerApp,
		Evidence: []byte(`{"rule":"` + chat + `"}`)})
}

// window starts a window run and waits for it to end; the run as it ended, with its rows.
func (w *world) window(t *testing.T, maxNew int) modapi.OwnerUtteranceWindowRun {
	t.Helper()
	if _, err := w.t.Window(t.Context(), modapi.OwnerUtteranceWindow{Since: since, Until: until, MaxNew: maxNew}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-triage.WindowDone(w.t):
	case <-time.After(10 * time.Second):
		t.Fatal("the window run did not end")
	}
	run, ok := w.t.LatestWindow(true)
	if !ok {
		t.Fatal("no latest window run")
	}
	return run
}

// each answers every line of a batch as outcome says.
func each(outcome func(i int, l prompts.OwnerWordsTriageLine) string) func(prompts.OwnerWordsTriageInput) string {
	return func(in prompts.OwnerWordsTriageInput) string {
		var out []string
		for i, l := range in.Lines {
			out = append(out, outcome(i, l))
		}
		return rows(out...)
	}
}

func notTask(_ int, l prompts.OwnerWordsTriageLine) string {
	return `{"id":"` + l.ID + `","outcome":"not_task","reason":"Chat."}`
}

func lineID(id int64) string { return strconv.FormatInt(id, 10) }

// A window run sorts the window's pending lines the owner has not corrected, and only those: from its start on, up to
// but not including its end, oldest first in batches of 20, each batch offered the tasks the batches before it
// opened; lines outside it, lines a triage sorted and lines the owner corrected are left as they are. It answers what
// each line became, its words masked and cut short.
func TestAWindowRunSortsOnlyItsWindowOldestFirst(t *testing.T) {
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		var out []string
		for i, l := range in.Lines {
			switch {
			case len(in.Tasks) == 0 && i == 0:
				out = append(out, `{"id":"`+l.ID+`","outcome":"new","title":"Plan the coast trip","project":"","reason":"New work."}`)
			case len(in.Tasks) > 0 && i == 0:
				out = append(out, `{"id":"`+l.ID+`","outcome":"attach","task":"`+in.Tasks[0].ID+`","reason":"The trip again."}`)
			default:
				out = append(out, notTask(i, l))
			}
		}
		return rows(out...)
	})
	w.run(t)
	before := w.putAt(since.Add(-time.Second), "s", "Just before the window.")
	first := w.putAt(since, "s", "Plan a trip to the coast. "+strings.Repeat("x", 400))
	var in []int64
	for i := range 24 {
		in = append(in, w.putAt(since.Add(time.Duration(i+1)*time.Hour), "s", fmt.Sprintf("line %d", i)))
	}
	corrected := w.putAt(since.Add(30*time.Minute), "s", "The owner sorted this one.")
	w.st.Correct(corrected, "not_task")
	sorted := w.putAt(since.Add(40*time.Minute), "s", "A round sorted this one.")
	if err := w.st.SortOwnerUtterance(t.Context(), db.OwnerUtteranceTriage{ID: sorted, State: db.UtteranceStateSorted,
		Triage: "not_task", Reason: "earlier", Model: "m", PromptVersion: 1, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	atEnd := w.putAt(until, "s", "At the window's end.")
	recent := w.put(time.Minute, "s", "A line of today.", chat)

	run := w.window(t, 0)
	if run.State != modapi.OwnerUtteranceWindowDone || run.Window.MaxNew != modapi.OwnerUtteranceWindowDefaultNew || run.Batches != 2 ||
		run.Finished.IsZero() {
		t.Fatalf("run = %+v, want done in 2 batches with the default limit", run)
	}
	if want := (modapi.OwnerUtteranceTriageReport{Attached: 1, Opened: 1, NotTask: 23}); run.Report != want {
		t.Errorf("report = %+v, want %+v", run.Report, want)
	}
	calls := w.model.calls()
	if len(calls) != 2 || len(calls[0].in.Lines) != 20 || len(calls[1].in.Lines) != 5 {
		t.Fatalf("%d calls, want batches of 20 and 5", len(calls))
	}
	if calls[0].in.Lines[0].ID != fmt.Sprintf("m%d", first) || calls[0].in.Lines[19].ID != fmt.Sprintf("m%d", in[18]) ||
		calls[1].in.Lines[4].ID != fmt.Sprintf("m%d", in[23]) {
		t.Errorf("the batches are not the window's lines oldest first")
	}
	// The first batch suggests a task and creates none (#25296); the second is offered the suggestion and joins it.
	if c := w.host.Created(); len(c) != 0 {
		t.Fatalf("a window run created tasks: %+v", c)
	}
	if len(calls[1].in.Tasks) != 1 || calls[1].in.Tasks[0].Title != "Plan the coast trip" || !calls[1].in.Tasks[0].Suggested ||
		calls[1].in.Tasks[0].ID != "t1" {
		t.Fatalf("the second batch was not offered the task the first suggested: %+v", calls[1].in.Tasks)
	}
	if w.row(in[19]).Triage != "joins:"+lineID(first) || w.row(first).Triage != "suggest:Plan the coast trip" {
		t.Errorf("lines %q and %q", w.row(first).Triage, w.row(in[19]).Triage)
	}
	for name, id := range map[string]int64{"before": before, "at the end": atEnd, "today": recent, "corrected": corrected} {
		if r := w.row(id); r.TriageState != db.UtteranceStatePending || r.Triage != "" {
			t.Errorf("the line %s was sorted: %s %q", name, r.TriageState, r.Triage)
		}
	}
	if r := w.row(sorted); r.Triage != "not_task" || r.TriageReason != "earlier" {
		t.Errorf("a sorted line was sorted again: %+v", r)
	}
	if len(run.Opened) != 1 || run.Opened[0].Task != "" || run.Opened[0].Title != "Plan the coast trip" {
		t.Errorf("opened = %+v", run.Opened)
	}
	if run.Calls != 2 || run.InputTokens != 2000 || run.OutputTokens != 200 {
		t.Errorf("calls %d, tokens %d/%d, want 2 calls of 1000/100", run.Calls, run.InputTokens, run.OutputTokens)
	}
	if len(run.Rows) != 25 {
		t.Fatalf("%d rows, want one per line written", len(run.Rows))
	}
	r0 := run.Rows[0]
	if r0.Line != modapi.OwnerUtteranceID(lineID(first)) || !r0.At.Equal(since) || r0.Verdict != modapi.OwnerUtteranceVerdictNewTask ||
		r0.Task != "" || r0.Title != "Plan the coast trip" || r0.Rule != modapi.OwnerUtteranceRuleChatSearch ||
		r0.Channel != modapi.OwnerUtteranceChannelPersona || r0.Reason != "New work." || len([]rune(r0.Text)) != 301 || !strings.HasSuffix(r0.Text, "x…") ||
		!strings.HasPrefix(r0.Text, "Plan a trip to the coast.") {
		t.Errorf("the first row = %+v", r0)
	}
	if r := run.Rows[20]; r.Line != modapi.OwnerUtteranceID(lineID(in[19])) || r.Verdict != modapi.OwnerUtteranceVerdictTask ||
		r.Title != "Plan the coast trip" {
		t.Errorf("the attached row = %+v", r)
	}
	if run.Report.Left != 0 {
		t.Errorf("left %d, want none of the window", run.Report.Left)
	}
	if bare, _ := w.t.LatestWindow(false); bare.Rows != nil {
		t.Error("the run's rows came without being asked for")
	}
}

// A rerun of the same window sorts nothing again: the lines it sorted are no longer pending, so no model call is made
// and no task is opened twice.
func TestAWindowRunIsIdempotent(t *testing.T) {
	w := newWorld(t, each(func(i int, l prompts.OwnerWordsTriageLine) string {
		return `{"id":"` + l.ID + `","outcome":"new","title":"Task ` + l.ID + `","reason":"New."}`
	}))
	w.run(t)
	for i := range 3 {
		w.putAt(since.Add(time.Duration(i)*time.Hour), "s", fmt.Sprintf("Do thing %d.", i))
	}
	if run := w.window(t, 0); run.State != modapi.OwnerUtteranceWindowDone || run.Report.Opened != 3 {
		t.Fatalf("first run = %+v", run)
	}
	again := w.window(t, 0)
	if again.State != modapi.OwnerUtteranceWindowDone || again.Report != (modapi.OwnerUtteranceTriageReport{}) || again.Batches != 0 ||
		len(again.Rows) != 0 {
		t.Errorf("rerun = %+v, want nothing to do", again)
	}
	if n := len(w.model.calls()); n != 1 {
		t.Errorf("%d model calls, want 1", n)
	}
	if n := len(w.host.Created()); n != 0 {
		t.Errorf("%d tasks created, want none: they are suggestions", n)
	}
}

// A window run stops before it would open one task more than its limit: the line that would have opened it and every
// line after it stay pending (the rest of its batch and the batches after), and a rerun goes on from there.
func TestAWindowRunStopsBeforeOneTaskTooMany(t *testing.T) {
	w := newWorld(t, each(func(i int, l prompts.OwnerWordsTriageLine) string {
		if i%2 == 1 {
			return notTask(i, l)
		}
		return `{"id":"` + l.ID + `","outcome":"new","title":"Task ` + l.ID + `","reason":"New."}`
	}))
	w.run(t)
	var ids []int64
	for i := range 25 {
		ids = append(ids, w.putAt(since.Add(time.Duration(i)*time.Hour), "s", fmt.Sprintf("Do thing %d.", i)))
	}
	run := w.window(t, 2)
	if run.State != modapi.OwnerUtteranceWindowMaxNew || run.Report.Opened != 2 || run.Report.NotTask != 2 || run.Batches != 1 {
		t.Fatalf("run = %+v, want stopped at the third task after one batch", run)
	}
	if n := len(w.host.Created()); n != 0 {
		t.Fatalf("%d tasks created, want none: the two are suggestions", n)
	}
	for i, id := range ids {
		if want := i < 4; (w.row(id).TriageState == db.UtteranceStateSorted) != want {
			t.Errorf("line %d: %s, want sorted %v", i, w.row(id).TriageState, want)
		}
	}
	if run.Report.Left != 21 || len(run.Rows) != 4 || len(run.Opened) != 2 {
		t.Errorf("left %d, rows %d, opened %d; want 21, 4, 2", run.Report.Left, len(run.Rows), len(run.Opened))
	}
	next := w.window(t, 2)
	if next.State != modapi.OwnerUtteranceWindowMaxNew || next.Report.Opened != 2 || next.Report.Left != 17 {
		t.Errorf("the rerun = %+v, want the next two tasks", next)
	}
	if calls := w.model.calls(); len(calls) != 2 || calls[1].in.Lines[0].ID != fmt.Sprintf("m%d", ids[4]) {
		t.Errorf("the rerun did not go on from the line that stopped the first")
	}
}

// A window run holds the triage's lease under a holder of its own for its whole run, renewed while it runs: a round
// meanwhile sorts nothing, and the lease is free again when it ends. A lease another holds refuses it; one it loses
// ends it with the rest pending.
func TestAWindowRunHoldsTheTriagesLease(t *testing.T) {
	answer, release := make(chan struct{}), make(chan struct{})
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		if len(in.Lines) == 1 && strings.HasPrefix(in.Lines[0].Text, "Old") {
			close(answer)
			<-release
		}
		var out []string
		for i, l := range in.Lines {
			out = append(out, notTask(i, l))
		}
		return rows(out...)
	})
	triage.RenewEvery(w.t, time.Millisecond)
	w.run(t)

	w.st.SetBusy(true)
	if _, err := w.t.Window(t.Context(), modapi.OwnerUtteranceWindow{Since: since, Until: until}); !errors.Is(err, modapi.ErrOwnerUtteranceTriageBusy) {
		t.Fatalf("Window while another holds the lease = %v, want busy", err)
	}
	if _, ok := w.t.LatestWindow(false); ok || len(w.model.calls()) != 0 {
		t.Fatal("a refused window run started")
	}
	w.st.SetBusy(false)

	old := w.putAt(since.Add(time.Hour), "s", "Old work.")
	recent := w.put(time.Minute, "s", "New work.", chat)
	started, err := w.t.Window(t.Context(), modapi.OwnerUtteranceWindow{Since: since, Until: until})
	if err != nil || started.State != modapi.OwnerUtteranceWindowRunning {
		t.Fatalf("Window = %+v, %v", started, err)
	}
	<-answer
	renewals := w.st.Renewals()
	for w.st.Renewals() < renewals+2 {
		runtime.Gosched()
	}
	if report, err := w.t.Now(t.Context()); err != nil || report != (modapi.OwnerUtteranceTriageReport{}) || w.row(recent).TriageState != db.UtteranceStatePending {
		t.Fatalf("a round while the window run held the lease: %+v, %v", report, err)
	}
	if _, err := w.t.Window(t.Context(), modapi.OwnerUtteranceWindow{Since: since, Until: until}); !errors.Is(err, modapi.ErrOwnerUtteranceWindowRunning) {
		t.Errorf("a second window run = %v, want running", err)
	}
	close(release)
	<-triage.WindowDone(w.t)
	if run, _ := w.t.LatestWindow(false); run.State != modapi.OwnerUtteranceWindowDone || w.row(old).TriageState != db.UtteranceStateSorted {
		t.Fatalf("run = %+v", run)
	}
	if report, err := w.t.Now(t.Context()); err != nil || report.NotTask != 1 || w.row(recent).TriageState != db.UtteranceStateSorted {
		t.Errorf("a round after the window run: %+v, %v; the lease was not let go", report, err)
	}
}

// A window run whose lease another holder took over ends at once, leaving the lines it had not written pending.
func TestAWindowRunEndsWhenItsLeaseIsLost(t *testing.T) {
	answered := make(chan struct{})
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		<-answered
		return rows(notTask(0, in.Lines[0]))
	})
	w.run(t)
	w.st.OnRenew = func() error { return db.ErrConversationLeaseLost }
	triage.RenewEvery(w.t, time.Millisecond)
	id := w.putAt(since.Add(time.Hour), "s", "Old work.")
	t.Cleanup(func() { close(answered) })
	run := w.window(t, 0)
	if run.State != modapi.OwnerUtteranceWindowLeaseLost || w.row(id).TriageState != db.UtteranceStatePending || run.Report.Left != 1 {
		t.Errorf("run = %+v, line %s; want the lease lost and the line pending", run, w.row(id).TriageState)
	}
}

// A window run needs the triage's loop and the Task Kernel, but not the automatic triage's opt-in (the owner asks for
// this one run); it refuses a window that is not one; a failed model call ends it with the rest pending and says why;
// and it ends when the loop ends.
func TestWhatAWindowRunNeeds(t *testing.T) {
	w := newWorld(t, each(notTask))
	ok := modapi.OwnerUtteranceWindow{Since: since, Until: until}
	if _, err := w.t.Window(t.Context(), ok); !errors.Is(err, modapi.ErrOwnerUtteranceTriageUnavailable) {
		t.Fatalf("Window without the loop = %v, want unavailable", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	before := w.st.Counts()
	go func() { done <- w.t.Run(ctx) }()
	for w.st.Counts() == before {
		runtime.Gosched()
	}
	w.host.SetKernelOff(true)
	if _, err := w.t.Window(t.Context(), ok); !errors.Is(err, modapi.ErrOwnerUtteranceTriageUnavailable) {
		t.Errorf("Window with the Task Kernel off = %v, want unavailable", err)
	}
	w.host.SetKernelOff(false)
	for name, bad := range map[string]modapi.OwnerUtteranceWindow{
		"no start":          {Until: until},
		"end before start":  {Since: until, Until: since},
		"an empty window":   {Since: since, Until: since},
		"a negative limit":  {Since: since, Until: until, MaxNew: -1},
		"a limit too large": {Since: since, Until: until, MaxNew: modapi.OwnerUtteranceWindowMostNew + 1},
	} {
		if _, err := w.t.Window(t.Context(), bad); !errors.Is(err, modapi.ErrOwnerUtteranceInvalid) {
			t.Errorf("%s: %v, want invalid", name, err)
		}
	}
	w.host.SetTriageSetting("false")
	id := w.putAt(since.Add(time.Hour), "s", "Old work.")
	w.model.mu.Lock()
	w.model.failing = true
	w.model.mu.Unlock()
	run := w.window(t, 0)
	if run.State != modapi.OwnerUtteranceWindowFailed || run.Detail == "" || w.row(id).TriageState != db.UtteranceStatePending || run.Report.Left != 1 {
		t.Errorf("a failed call: %+v", run)
	}
	w.model.mu.Lock()
	w.model.failing = false
	w.model.mu.Unlock()
	if run := w.window(t, 0); run.State != modapi.OwnerUtteranceWindowDone || w.row(id).TriageState != db.UtteranceStateSorted {
		t.Errorf("with the automatic triage off: %+v, line %s", run, w.row(id).TriageState)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := w.t.Window(t.Context(), ok); !errors.Is(err, modapi.ErrOwnerUtteranceTriageUnavailable) {
		t.Errorf("Window after the loop ended = %v, want unavailable", err)
	}
}

// A window run ends when the triage's loop ends (the manager stops, the module is switched off), with the rest pending.
func TestAWindowRunEndsWithTheLoop(t *testing.T) {
	answered, release := make(chan struct{}), make(chan struct{})
	w := newWorld(t, func(in prompts.OwnerWordsTriageInput) string {
		close(answered)
		<-release
		return rows(notTask(0, in.Lines[0]))
	})
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	before := w.st.Counts()
	go func() { done <- w.t.Run(ctx) }()
	for w.st.Counts() == before {
		runtime.Gosched()
	}
	id := w.putAt(since.Add(time.Hour), "s", "Old work.")
	if _, err := w.t.Window(t.Context(), modapi.OwnerUtteranceWindow{Since: since, Until: until}); err != nil {
		t.Fatal(err)
	}
	<-answered
	cancel()
	<-triage.WindowDone(w.t)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if run, _ := w.t.LatestWindow(false); run.State != modapi.OwnerUtteranceWindowStopped || w.row(id).TriageState != db.UtteranceStatePending {
		t.Errorf("run = %+v, line %s; want stopped with the line pending", run, w.row(id).TriageState)
	}
}
