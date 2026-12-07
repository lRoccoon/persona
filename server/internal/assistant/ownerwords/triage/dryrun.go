package triage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The triage's measurement (`personad assistant owner-utterances triage --dry-run`, docs/assistant/owner-utterances.md
// "Triage"): the lines of a fixed window sorted as a round sorts them, with the same input, prompt, model call, check
// and verdicts, but nothing written. The lines go oldest first in batches of batchSize, the window's arrival order;
// the tasks a batch would open and the links it would make are kept in memory, so later batches are offered them and
// see where each session's lines went, as they would.
//
// Each batch is offered the tasks open while its lines were written, those done since included (db.TriageTasks), as
// a window run's. What it cannot see as the live triage would: a task's notes and sessions as they are now, not as
// they were then, and links and corrections made before the run are read only when the queue's tables are there.

// DryStore is what a dry run reads of the manager's database, read-only.
type DryStore interface {
	TriageTasks(ctx context.Context, span db.TriageTaskSpan, limit int) ([]db.TriageTask, error)
	SearchTurnReply(ctx context.Context, machine, session, item string, before, replies int) ([]db.SearchItemRow, []db.SearchItemRow, error)
	SearchLaterTurns(ctx context.Context, machine, session, item string, exchanges int) ([]db.SearchItemRow, error)
	OwnerUtteranceCorrections(ctx context.Context, limit int) ([]db.OwnerUtteranceRow, error)
	Tables(ctx context.Context) ([]string, error)
}

var _ DryStore = (*db.DB)(nil)

// dryRow is what a dry run prints for one line: the line (its id, time, channel and rule, its words masked and cut
// short), what it became (the triage's form: task:<id>, new:<id>, not_task, unsure) with the task's title, project and
// lane, and why.
type dryRow struct {
	Line    string `json:"line"`
	At      string `json:"at"`
	Channel string `json:"channel"`
	Rule    string `json:"rule"`
	Text    string `json:"text"`
	Triage  string `json:"triage"`
	Title   string `json:"title,omitempty"`
	Project string `json:"project,omitempty"`
	Lane    bool   `json:"lane,omitempty"`
	Reason  string `json:"reason"`
	Doubt   string `json:"doubt,omitempty"`  // why the triage was not sure, when the model's answer did not hold
	Answer  string `json:"answer,omitempty"` // what the model wrote for the line then, as written ("" for no row)
}

// dryTextMax is how much of a line's words a dry run's row shows, in characters.
const dryTextMax = 300

// DryRun sorts lines with model, writing nothing to st, and prints to out the counts per outcome, the model calls it
// made and what they spent, and, with rows, one JSON object per line saying what it became (for a hand check: it
// holds the owner's words, masked and cut short). A failed model call leaves its batch's lines unsorted, counted as
// left; one after another, the run stops at dryStopAfter failed calls in a row (an unhealthy provider is not retried
// into the ground), leaving the rest unsorted. Each batch's time and result is printed as it finishes; a run cut off
// (ctx done) still prints the counts, calls and rows of the batches that finished, then returns ctx's error.
//
// concurrency is how many batches it sorts at once (at least 1). With 1, the batches go one after another, each seeing
// the tasks the batches before it would open and where their lines went, as rounds do. With more, the run is that many
// times faster but each batch sees only what the database holds: a later batch is not offered the tasks an earlier one
// would open, so a matter that spans two batches opens two tasks, and the session hints start empty in every batch.
func DryRun(ctx context.Context, st DryStore, model *ai.Client, lang i18n.Lang, lines []db.OwnerUtteranceRow, out io.Writer, rows bool, concurrency int) error {
	tables, err := st.Tables(ctx)
	if err != nil {
		return fmt.Errorf("the manager's database: %w", err)
	}
	ordered := slices.Clone(lines)
	slices.SortStableFunc(ordered, func(a, b db.OwnerUtteranceRow) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	if len(ordered) > 0 { // each batch reads its own tasks (dryGround.openTasks); fail early when they can't be read
		if _, err := st.TriageTasks(ctx, db.TriageTaskSpan{From: ordered[0].At, To: ordered[len(ordered)-1].At}, 1); err != nil {
			return fmt.Errorf("read the tasks: %w", err)
		}
	}
	var batches [][]db.OwnerUtteranceRow
	for from := 0; from < len(ordered); from += batchSize {
		batches = append(batches, ordered[from:min(from+batchSize, len(ordered))])
	}
	ground := func() *dryGround {
		g := &dryGround{st: st, queue: slices.Contains(tables, "owner_utterances"),
			links: map[int64]db.TaskWordsLink{}, lines: map[int64]db.OwnerUtteranceRow{}, titles: map[string]string{},
			opened: map[string]bool{}, logw: &bytes.Buffer{}}
		for _, l := range ordered {
			g.lines[l.ID] = l
		}
		return g
	}
	// Each batch's outcome, in order: one ground for all of them one after another, one each when several run at once.
	type done struct {
		ran     bool
		elapsed time.Duration
		report  modapi.OwnerUtteranceTriageReport
		rows    []dryRow
		notes   string
		spent   spending
		err     error
	}
	results := make([]done, len(batches))
	// settle prints a batch's line the moment it is done and adds it to the totals, so a run cut off by a timeout
	// still shows each call it finished, its time and whether it failed. Rows are collected in order at the end.
	var (
		mu       sync.Mutex
		report   modapi.OwnerUtteranceTriageReport
		spent    spending
		failures int
	)
	settle := func(i int) {
		mu.Lock()
		defer mu.Unlock()
		r := results[i]
		fmt.Fprintf(out, "batch %d: %d lines, %.1f s, %s\n", i+1, len(batches[i]), r.elapsed.Seconds(), map[bool]string{true: "failed", false: "ok"}[r.err != nil])
		failures += boolInt(r.err != nil)
		fmt.Fprint(out, r.notes)
		add(&report, r.report)
		if r.err != nil {
			report.Left += len(batches[i])
			fmt.Fprintf(out, "batch %d: the model call failed, its %d lines left unsorted: %v\n", i+1, len(batches[i]), r.err)
		}
		spent.calls += r.spent.calls
		spent.usage = spent.usage.Add(r.spent.usage)
	}
	sortOne := func(i int, g *dryGround) {
		part := batches[i]
		g.now, g.rows, g.logw = part[len(part)-1].At, nil, &bytes.Buffer{}
		j := judge{model: model, lang: lang, spent: &spending{}}
		start := time.Now()
		got, err := sortBatch(ctx, g, j, part)
		if ctx.Err() != nil {
			return // cut off: the batch in hand is left unsorted, not counted as a failed call
		}
		results[i] = done{ran: true, elapsed: time.Since(start), report: got, rows: g.rows, notes: g.logw.(*bytes.Buffer).String(), spent: *j.spent, err: err}
		settle(i)
	}
	if concurrency <= 1 {
		g, inARow := ground(), 0
		for i := range batches {
			if sortOne(i, g); ctx.Err() != nil {
				break
			}
			if results[i].err == nil {
				inARow = 0
			} else if inARow++; inARow >= dryStopAfter {
				fmt.Fprintf(out, "stopped after %d failed model calls in a row: the rest is left unsorted\n", inARow)
				break
			}
		}
	} else {
		var wg sync.WaitGroup
		slots := make(chan struct{}, concurrency)
		for i := range batches {
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				if ctx.Err() == nil {
					sortOne(i, ground())
				}
			})
		}
		wg.Wait()
	}
	cut := ctx.Err()
	if cut != nil {
		fmt.Fprintf(out, "cut off (%v): what is below covers the batches that finished; the rest is left unsorted\n", cut)
	}
	var all []dryRow
	for i, r := range results {
		if !r.ran {
			report.Left += len(batches[i])
			continue
		}
		all = append(all, r.rows...)
	}
	mode := "one batch after another"
	if concurrency > 1 {
		mode = fmt.Sprintf("%d batches at once: later batches do not see the tasks earlier ones would open", concurrency)
	}
	fmt.Fprintf(out, "triage of %d lines (dry run: read-only, nothing written; prompt version %d; %s)\n", len(lines), PromptVersion, mode)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "attached\topened\tnot a task\tnot sure\tof those, answer did not hold\tleft unsorted")
	fmt.Fprintf(w, "%d\t%d\t%d\t%d\t%d\t%d\n", report.Attached, report.Opened, report.NotTask, report.Unsure, report.Invalid, report.Left)
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(out, "failed model calls: %d\n", failures)
	fmt.Fprintf(out, "model calls: %d, input tokens %d (cache read %d), output tokens %d\n", spent.calls,
		spent.usage.InputTokens, spent.usage.CacheReadInputTokens, spent.usage.OutputTokens)
	if !rows {
		return cut
	}
	fmt.Fprintf(out, "\nrows: one per line, oldest first (words masked, cut to %d characters)\n", dryTextMax)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	for _, r := range all {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return cut
}

// dryGround is a dry run's ground: the database read-only, and what the run would have written kept in memory.
type dryGround struct {
	st    DryStore
	queue bool            // the database has the queue's tables
	tasks []db.TriageTask // the tasks the run would open
	// suggested are the lines the run would leave suggesting a task, for the batches after (it reads none stored)
	suggested []db.OwnerUtteranceRow
	titles    map[string]string
	opened    map[string]bool
	links     map[int64]db.TaskWordsLink
	lines     map[int64]db.OwnerUtteranceRow
	now       time.Time // the latest line of the batch in hand
	rows      []dryRow
	kept      map[int64][2]string // by line: the doubt and the model's answer, for a line whose answer did not hold
	logw      io.Writer
}

// openTasks are the tasks the run would have opened, the latest first, then the database's tasks open while the
// batch's lines were written, as a window run's (windowGround.openTasks).
func (g *dryGround) openTasks(ctx context.Context, from, to time.Time) ([]db.TriageTask, error) {
	stored, err := g.st.TriageTasks(ctx, db.TriageTaskSpan{From: from, To: to.Add(taskMadeAfter)}, taskOffer)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(g.tasks)
	slices.Reverse(out)
	for _, t := range stored {
		g.titles[t.ID] = t.Title
		out = append(out, t)
	}
	return out[:min(len(out), taskOffer)], nil
}

func (g *dryGround) latest(_ context.Context, tasks []string) ([]db.TaskWordsLine, error) {
	var out []db.TaskWordsLine
	for _, task := range tasks {
		var lines []db.TaskWordsLine
		for id, l := range g.links {
			if l.TaskID == task {
				lines = append(lines, db.TaskWordsLine{TaskID: task, At: g.lines[id].At, Text: g.lines[id].Text})
			}
		}
		slices.SortFunc(lines, func(a, b db.TaskWordsLine) int { return b.At.Compare(a.At) })
		out = append(out, lines[:min(len(lines), latestPerTask)]...)
	}
	return out, nil
}

// hints are where each session's lines of the day before the batch went, by the run's own links.
func (g *dryGround) hints(context.Context, time.Time) ([]db.SessionTaskWords, error) {
	since := g.now.Add(-hintSince)
	latest := map[[2]string]db.SessionTaskWords{}
	ids := make([]int64, 0, len(g.links))
	for id := range g.links {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		r := g.lines[id]
		if r.At.Before(since) {
			continue
		}
		key := [2]string{r.MachineID, r.SessionID}
		if h, ok := latest[key]; !ok || !r.At.Before(h.Last) {
			latest[key] = db.SessionTaskWords{MachineID: r.MachineID, SessionID: r.SessionID, TaskID: g.links[id].TaskID, Last: r.At}
		}
	}
	var out []db.SessionTaskWords
	for _, h := range latest {
		for _, id := range ids {
			r := g.lines[id]
			if !r.At.Before(since) && r.MachineID == h.MachineID && r.SessionID == h.SessionID && g.links[id].TaskID == h.TaskID {
				h.Lines++
			}
		}
		out = append(out, h)
	}
	return out, nil
}

func (g *dryGround) corrections(ctx context.Context) ([]db.OwnerUtteranceRow, error) {
	if !g.queue {
		return nil, nil
	}
	return g.st.OwnerUtteranceCorrections(ctx, correctionsShown)
}

func (g *dryGround) around(ctx context.Context, machine, session, item string) ([]db.SearchItemRow, []db.SearchItemRow, error) {
	return g.st.SearchTurnReply(ctx, machine, session, item, turnsBefore, replyItems)
}

func (g *dryGround) later(ctx context.Context, machine, session, item string) ([]db.SearchItemRow, error) {
	return g.st.SearchLaterTurns(ctx, machine, session, item, laterExchanges)
}

// suggestions are the ones the run would have left.
func (g *dryGround) suggestions(context.Context) ([]db.OwnerUtteranceRow, error) {
	return openers(g.suggested), nil
}

// sorted keeps the line's link and its row.
func (g *dryGround) sorted(_ context.Context, s db.OwnerUtteranceSorting) error {
	r := g.lines[s.Triage.ID]
	suggestTitle := ""
	if title, ok := strings.CutPrefix(s.Triage.Triage, storedSuggest); ok {
		x := r
		x.Triage = s.Triage.Triage
		g.suggested = append(g.suggested, x)
		suggestTitle = title
	} else if line, ok := strings.CutPrefix(s.Triage.Triage, storedJoins); ok {
		for _, x := range g.suggested {
			if strconv.FormatInt(x.ID, 10) == line {
				suggestTitle = strings.TrimPrefix(x.Triage, storedSuggest)
			}
		}
	}
	if s.Link != nil {
		g.links[s.Triage.ID] = *s.Link
	}
	row := dryRow{Line: lineIDPrefix + strconv.FormatInt(r.ID, 10), At: r.At.UTC().Format(time.RFC3339), Channel: r.Channel,
		Rule: evidenceRule(r.Evidence), Text: strings.Join(strings.Fields(textfmt.Clip(r.Text, dryTextMax)), " "),
		Triage: s.Triage.Triage, Reason: s.Triage.Reason}
	if s.Link != nil {
		row.Title = g.titles[s.Link.TaskID]
	}
	if suggestTitle != "" {
		row.Title = suggestTitle
	}
	if k, ok := g.kept[r.ID]; ok {
		row.Doubt, row.Answer = k[0], k[1]
	}
	if s.Opened != nil {
		row.Lane = s.Opened.LaneSession != ""
		for _, t := range g.tasks {
			if t.ID == s.Opened.TaskID {
				row.Project = t.Project
			}
		}
	}
	g.rows = append(g.rows, row)
	return nil
}

func (g *dryGround) keepAnswer(id int64, doubt, raw string) {
	if g.kept == nil {
		g.kept = map[int64][2]string{}
	}
	g.kept[id] = [2]string{doubt, raw}
}

func (g *dryGround) logf(format string, args ...any) {
	fmt.Fprintf(g.logw, "note: "+format+"\n", args...)
}

// dryStopAfter is how many failed model calls in a row stop a dry run that sorts one batch after another.
const dryStopAfter = 3

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
