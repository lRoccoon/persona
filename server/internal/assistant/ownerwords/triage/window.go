package triage

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A window run (docs/assistant/owner-utterances.md "Sorting a past window"): the one-off triage of the lines that
// arrived in a fixed window [since, until), for a backfill the rounds cannot reach (they take the last 48 hours). It
// runs inside the running manager, in the background of the triage's loop (so it ends with the loop: the manager
// stops, or the module is switched off), and sorts as a round does, with the same input, prompt, model, checks and
// writes, but:
//
//   - it takes the pending lines the owner has not corrected that arrived in the window, oldest first, in batches of
//     batchSize one after another, so a later batch is offered the tasks earlier ones opened (as the dry run does);
//     a session's hint counts its lines of the day before the batch, not of the day before now;
//   - it holds the rounds' own lease (owner-words-triage) under a holder of its own for its whole run, renewed as a
//     round renews it: while it runs no round sorts, and a round that holds the lease keeps it from starting;
//   - it stops before it would open one task more than its limit: that line and every line after it stay pending, for
//     the main chat to look at what it opened first and run it again;
//   - it keeps, for the caller, what it did and what each line it wrote became (the owner's words masked and cut short,
//     never logged), in the manager's memory until the next window run or a restart.
//
// A rerun of the same window is idempotent: the lines it sorted are no longer pending, and a task's id comes from its
// line, so one it opened is found, not made again.

// windowHolderPrefix names a window run's holder of the lease: one of its own, so a round of the same manager (whose
// holder takes the lease over, as a holder may take its own) never shares it.
const windowHolderPrefix = "owner-words-triage-window-"

// window is a window run as the caller sees it: the run and its rows (oldest first once it ends), and done, closed when
// it ends. Triage.wmu guards it.
type window struct {
	run  modapi.OwnerUtteranceWindowRun
	rows []modapi.OwnerUtteranceWindowRow
	done chan struct{}
}

// snapshot is a copy of the run, with its rows when rows is true.
func (w *window) snapshot(rows bool) modapi.OwnerUtteranceWindowRun {
	out := w.run
	out.Opened = slices.Clone(w.run.Opened)
	out.Rows = nil
	if rows {
		out.Rows = slices.Clone(w.rows)
	}
	return out
}

// Window starts a window run of w (MaxNew 0: the default limit) in the background of the triage's loop and answers it
// as it starts; see modapi.OwnerUtterancePort.TriageOwnerUtteranceWindow for what it refuses.
func (t *Triage) Window(ctx context.Context, w modapi.OwnerUtteranceWindow) (modapi.OwnerUtteranceWindowRun, error) {
	w.MaxNew = cmp.Or(w.MaxNew, modapi.OwnerUtteranceWindowDefaultNew)
	if w.Since.IsZero() || !w.Since.Before(w.Until) || w.MaxNew < 1 || w.MaxNew > modapi.OwnerUtteranceWindowMostNew {
		return modapi.OwnerUtteranceWindowRun{}, fmt.Errorf("%w: a window needs a start before its end, and a limit of 1 to %d new tasks",
			modapi.ErrOwnerUtteranceInvalid, modapi.OwnerUtteranceWindowMostNew)
	}
	w.Since, w.Until = w.Since.UTC(), w.Until.UTC()
	t.wmu.Lock()
	defer t.wmu.Unlock()
	loop := t.loop
	if loop == nil || loop.Err() != nil {
		return modapi.OwnerUtteranceWindowRun{}, modapi.ErrOwnerUtteranceTriageUnavailable
	}
	if t.win != nil && t.win.run.State == modapi.OwnerUtteranceWindowRunning {
		return t.win.snapshot(false), modapi.ErrOwnerUtteranceWindowRunning
	}
	if !t.host.TasksKernelOn(ctx) {
		return modapi.OwnerUtteranceWindowRun{}, fmt.Errorf("%w: the Task Kernel experiment (tasks_kernel) is off",
			modapi.ErrOwnerUtteranceTriageUnavailable)
	}
	st := t.store()
	if st == nil {
		return modapi.OwnerUtteranceWindowRun{}, errNoStore
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	holder := windowHolderPrefix + hex.EncodeToString(b)
	lease, err := withTimeout(ctx, func(ctx context.Context) (*db.ManagerBackgroundLease, error) {
		return st.AcquireManagerBackgroundLease(ctx, leaseName, holder, leaseTTL)
	})
	if err != nil {
		return modapi.OwnerUtteranceWindowRun{}, err
	}
	if lease == nil {
		return modapi.OwnerUtteranceWindowRun{}, modapi.ErrOwnerUtteranceTriageBusy
	}
	win := &window{run: modapi.OwnerUtteranceWindowRun{Window: w, State: modapi.OwnerUtteranceWindowRunning,
		Started: time.Now().UTC()}, done: make(chan struct{})}
	t.win = win
	go t.sortWindow(loop, st, lease, win)
	return win.snapshot(false), nil
}

// LatestWindow is the latest window run since this manager started, with its rows when rows is true, and whether
// there is one.
func (t *Triage) LatestWindow(rows bool) (modapi.OwnerUtteranceWindowRun, bool) {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	if t.win == nil {
		return modapi.OwnerUtteranceWindowRun{}, false
	}
	return t.win.snapshot(rows), true
}

// sortWindow is a window run's work, holding lease until it ends: batch after batch of the window's pending lines,
// oldest first, until none is left, its limit stops it, a call fails, or loop ends.
func (t *Triage) sortWindow(loop context.Context, st Store, lease *db.ManagerBackgroundLease, win *window) {
	defer close(win.done)
	w := win.run.Window
	ctx, stop := context.WithCancelCause(loop)
	kept := make(chan struct{})
	go t.keep(ctx, st, lease, stop, kept)
	g := &windowGround{liveGround: liveGround{st: st, host: t.host}, started: time.Now().Add(-time.Minute), lines: map[int64]db.OwnerUtteranceRow{},
		titles: map[string]string{}, projects: map[string]string{},
		suggestTitles: map[string]string{}, since: w.Since}
	j := judge{model: t.host.PurposeModel(Purpose), lang: t.host.Lang(ctx), spent: &spending{}, limit: &newLimit{left: w.MaxNew}}
	var report modapi.OwnerUtteranceTriageReport
	batches := 0
	// publish shows the caller what the run did so far, and with end how it ended, in one step.
	publish := func(end func(r *modapi.OwnerUtteranceWindowRun)) {
		rows := slices.Clone(g.rows)
		slices.SortFunc(rows, func(a, b modapi.OwnerUtteranceWindowRow) int {
			return cmp.Or(a.At.Compare(b.At), cmp.Compare(len(a.Line), len(b.Line)), cmp.Compare(a.Line, b.Line))
		})
		t.wmu.Lock()
		defer t.wmu.Unlock()
		win.run.Batches, win.run.Report, win.run.Opened, win.rows = batches, report, slices.Clone(g.opened), rows
		win.run.Calls, win.run.InputTokens = j.spent.calls, j.spent.usage.InputTokens
		win.run.CacheReadTokens, win.run.OutputTokens = j.spent.usage.CacheReadInputTokens, j.spent.usage.OutputTokens
		if end != nil {
			end(&win.run)
		}
	}
	err := func() error {
		if _, err := withTimeout(ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, st.PruneTaskWords(ctx) }); err != nil {
			t.host.Logf("assistant: owner words window triage: prune: %v", err)
		}
		var cursor windowCursor
		for {
			lines, err := windowLines(ctx, st, w, &cursor)
			if err != nil || len(lines) == 0 {
				return err
			}
			g.batch(lines)
			got, err := sortBatch(ctx, g, j, lines)
			add(&report, got)
			batches++
			publish(nil)
			if err != nil || j.limit.reached {
				return err
			}
		}
	}()
	stop(nil)
	<-kept // no renewal after the release below
	end := context.WithoutCancel(loop)
	rctx, cancel := context.WithTimeout(end, storeTimeout)
	if rerr := st.ReleaseManagerBackgroundLease(rctx, lease); rerr != nil {
		t.host.Logf("assistant: owner words window triage: release: %v", rerr)
	}
	cancel()
	state, detail := modapi.OwnerUtteranceWindowDone, ""
	switch {
	case errors.Is(context.Cause(ctx), errLeaseLost):
		state = modapi.OwnerUtteranceWindowLeaseLost
	case loop.Err() != nil:
		state = modapi.OwnerUtteranceWindowStopped
	case err != nil:
		state, detail = modapi.OwnerUtteranceWindowFailed, err.Error()
		t.host.Logf("assistant: owner words window triage: %v", err)
	case j.limit.reached:
		state = modapi.OwnerUtteranceWindowMaxNew
	}
	lctx, cancel := context.WithTimeout(end, storeTimeout)
	left, lerr := windowLeft(lctx, st, w)
	cancel()
	if lerr != nil {
		t.host.Logf("assistant: owner words window triage: count what is left: %v", lerr)
	}
	report.Left = left
	publish(func(r *modapi.OwnerUtteranceWindowRun) {
		r.State, r.Detail, r.Finished = state, detail, time.Now().UTC()
	})
}

// windowCursor is where a window run has read to: the last line it read, by (at, id); the zero cursor is the start.
type windowCursor struct {
	at time.Time
	id int64
}

// windowLines are the next batch of the window's pending lines the owner has not corrected, oldest first by (at,
// id), after c, which moves past each line read (a line left pending by its batch is not read again by this run).
func windowLines(ctx context.Context, st Store, w modapi.OwnerUtteranceWindow, c *windowCursor) ([]db.OwnerUtteranceRow, error) {
	var out []db.OwnerUtteranceRow
	for {
		page, err := withTimeout(ctx, func(ctx context.Context) ([]db.OwnerUtteranceRow, error) {
			return st.OwnerUtterances(ctx, db.OwnerUtteranceQuery{Since: w.Since, Until: w.Until,
				States: []string{db.UtteranceStatePending}, AfterAt: c.at, AfterID: c.id, Limit: batchSize})
		})
		if err != nil {
			return nil, err
		}
		for _, r := range page {
			c.at, c.id = r.At, r.ID
			if r.Corrected != "" {
				continue // the owner sorted it: never the triage's again
			}
			if out = append(out, r); len(out) == batchSize {
				return out, nil
			}
		}
		if len(page) < batchSize {
			return out, nil
		}
	}
}

// windowLeft is how many of the window's lines are pending and not corrected by the owner.
func windowLeft(ctx context.Context, st Store, w modapi.OwnerUtteranceWindow) (int, error) {
	var c windowCursor
	n := 0
	for {
		page, err := st.OwnerUtterances(ctx, db.OwnerUtteranceQuery{Since: w.Since, Until: w.Until,
			States: []string{db.UtteranceStatePending}, AfterAt: c.at, AfterID: c.id, Limit: windowCountPage})
		if err != nil {
			return n, err
		}
		for _, r := range page {
			c.at, c.id = r.At, r.ID
			if r.Corrected == "" {
				n++
			}
		}
		if len(page) < windowCountPage {
			return n, nil
		}
	}
}

// windowCountPage is how many lines windowLeft reads at a time (the most a page of owner_utterances takes).
const windowCountPage = 500

// windowGround is a window run's ground: the manager's database and the Task Kernel's create path as a round's, with
// a session's hint counted from the day before the batch in hand (the window is in the past), and, for the caller,
// the tasks the run opened and what each line it wrote became.
type windowGround struct {
	liveGround
	now      time.Time // the latest line of the batch in hand
	started  time.Time // when the run began: the tasks it opens are made after it
	lines    map[int64]db.OwnerUtteranceRow
	titles   map[string]string // the tasks offered and opened, by id
	projects map[string]string
	// suggestTitles are the titles of the tasks this run suggested, by the suggesting line's id
	suggestTitles map[string]string
	since         time.Time // the window's start: its suggestions are as old as its lines
	opened        []modapi.OwnerUtteranceWindowTask
	rows          []modapi.OwnerUtteranceWindowRow
}

// batch takes in the lines of the batch about to be sorted.
func (g *windowGround) batch(lines []db.OwnerUtteranceRow) {
	for _, l := range lines {
		g.lines[l.ID] = l
		if l.At.After(g.now) {
			g.now = l.At
		}
	}
}

// openTasks are the tasks open while the batch's lines were written, those done since included, and the ones this
// run opened.
func (g *windowGround) openTasks(ctx context.Context, from, to time.Time) ([]db.TriageTask, error) {
	tasks, err := g.liveGround.tasksOf(ctx, db.TriageTaskSpan{From: from, To: to.Add(taskMadeAfter), OpenedSince: g.started})
	for _, t := range tasks {
		g.titles[t.ID], g.projects[t.ID] = t.Title, t.Project
	}
	return tasks, err
}

// suggestions are the unsettled suggestions from the window's start on: the ones this run left included, however old
// its lines.
func (g *windowGround) suggestions(ctx context.Context) ([]db.OwnerUtteranceRow, error) {
	rows, err := withTimeout(ctx, func(ctx context.Context) ([]db.OwnerUtteranceRow, error) {
		return g.st.SuggestedOwnerUtterances(ctx, minTime(g.since, time.Now().Add(-suggestionsSince)), 4*suggestionsMost)
	})
	return openers(rows), err
}

// hints are where each session's lines went from the day before the batch on.
func (g *windowGround) hints(ctx context.Context, _ time.Time) ([]db.SessionTaskWords, error) {
	return g.liveGround.hints(ctx, g.now.Add(-hintSince))
}

// sorted writes the line's verdict as a round does, then keeps its row for the caller.
func (g *windowGround) sorted(ctx context.Context, s db.OwnerUtteranceSorting) error {
	if err := g.liveGround.sorted(ctx, s); err != nil {
		return err
	}
	r := g.lines[s.Triage.ID]
	row := modapi.OwnerUtteranceWindowRow{Line: modapi.OwnerUtteranceID(strconv.FormatInt(r.ID, 10)), At: r.At.UTC(),
		Channel: modapi.OwnerUtteranceChannel(r.Channel), Rule: modapi.OwnerUtteranceRule(evidenceRule(r.Evidence)),
		Text: strings.Join(strings.Fields(textfmt.Clip(r.Text, dryTextMax)), " "), Reason: s.Triage.Reason}
	kind, task := verdictOf(s.Triage.Triage)
	if title, ok := strings.CutPrefix(s.Triage.Triage, storedSuggest); ok { // a suggestion: no task yet (#25296)
		g.opened = append(g.opened, modapi.OwnerUtteranceWindowTask{Title: title})
		g.suggestTitles[strconv.FormatInt(r.ID, 10)] = title
		row.Title = title
	} else if line, ok := strings.CutPrefix(s.Triage.Triage, storedJoins); ok {
		row.Title = g.suggestTitles[line]
	}
	switch kind {
	case "attach":
		row.Verdict = modapi.OwnerUtteranceVerdictTask
	case "new":
		row.Verdict = modapi.OwnerUtteranceVerdictNewTask
	default:
		row.Verdict = modapi.OwnerUtteranceVerdict(kind)
	}
	if task != "" {
		row.Task, row.Title, row.Project = assistantwire.TaskID(task), g.titles[task], g.projects[task]
	}
	g.rows = append(g.rows, row)
	return nil
}
