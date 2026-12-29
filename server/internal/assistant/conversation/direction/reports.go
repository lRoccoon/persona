package direction

import (
	"context"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const leaderReportsKey = "assistant.leader_reports"

const (
	// leaderStuckRepeat limits repeat notifications independently of the estimate-based detection threshold.
	leaderStuckRepeat = 24 * time.Hour
	// leaderReportsKeep: how long a told review is remembered (a review older than this is never told again either).
	leaderReportsKeep = 30 * 24 * time.Hour
)

// leaderReportBook is what was told: review reports by key (kind, to-do, review time), and each to-do's last stuck
// report. A key the book has is never told again.
type leaderReportBook struct {
	mu     sync.Mutex
	loaded bool
	told   leaderReportsTold
	// plansDue: a leader's plan was just made; the next sync reads the waiting plans even when it is not the loop's.
	plansDue atomic.Bool
}

type leaderReportsTold struct {
	Progress map[string]assistantwire.LeaderProgressSnapshot `json:"space_progress,omitempty"`
	Reviews  map[string]time.Time                            `json:"reviews"`
	Stuck    map[string]time.Time                            `json:"stuck"`
	// Since: when reports started on this hub; a review from before it is history, not news.
	Since time.Time `json:"since"`
}

// loadReports reads the book once; its lock is held.
func (o *Owner) loadReports(ctx context.Context) bool {
	b := &o.reports
	if b.loaded {
		return true
	}
	var told leaderReportsTold
	found := false
	if st := o.core.Store(); st != nil {
		var err error
		if found, err = st.Setting(ctx, leaderReportsKey, &told); err != nil {
			o.core.Logf("load leader reports: %v", err)
			return false
		}
	}
	fresh := !found || told.Since.IsZero()
	if fresh {
		told.Since = o.now().UTC()
	}
	if told.Reviews == nil {
		told.Reviews = map[string]time.Time{}
	}
	if told.Stuck == nil {
		told.Stuck = map[string]time.Time{}
	}
	b.told, b.loaded = told, true
	if fresh { // kept at once: from now on is news, whatever happens before the first report
		if err := o.saveReports(ctx); err != nil {
			o.core.Logf("save leader reports: %v", err)
		}
	}
	return true
}

func (o *Owner) saveReports(ctx context.Context) error {
	st := o.core.Store()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	return st.PutSetting(ctx, leaderReportsKey, o.reports.told)
}

// PlanMade has the next reports look at the plans waiting for Start; PlansDue says once that one was made.
func (o *Owner) PlanMade()      { o.reports.plansDue.Store(true) }
func (o *Owner) PlansDue() bool { return o.reports.plansDue.Swap(false) }

// ReportsFrom is the time before which no review is reported any more at now, starting the reports when they never ran;
// false while the book cannot be read.
func (o *Owner) ReportsFrom(ctx context.Context, now time.Time) (time.Time, bool) {
	b := &o.reports
	b.mu.Lock()
	defer b.mu.Unlock()
	if !o.loadReports(ctx) {
		return time.Time{}, false
	}
	if kept := now.Add(-leaderReportsKeep); kept.After(b.told.Since) {
		return kept, true
	}
	return b.told.Since, true
}

// Reported is what the briefings show of the reports: when each to-do was last told as stuck, and each space supervisor's
// latest progress; both empty while the book cannot be read.
func (o *Owner) Reported(ctx context.Context) (stuck map[string]time.Time, progress map[string]assistantwire.LeaderProgressSnapshot) {
	b := &o.reports
	b.mu.Lock()
	defer b.mu.Unlock()
	if !o.loadReports(ctx) {
		return nil, nil
	}
	return maps.Clone(b.told.Stuck), maps.Clone(b.told.Progress)
}

// SpaceProgress is the latest progress of a space's supervisor, by key.
func (o *Owner) SpaceProgress(ctx context.Context, key string) (assistantwire.LeaderProgressSnapshot, bool) {
	b := &o.reports
	b.mu.Lock()
	defer b.mu.Unlock()
	if !o.loadReports(ctx) {
		return assistantwire.LeaderProgressSnapshot{}, false
	}
	p, ok := b.told.Progress[key]
	return p, ok
}

// LeaderReport is one thing a leader's task or plan reached or needs, which may have been told already.
type LeaderReport struct {
	kind, task, plan string
	at               time.Time
	key              string // set once it is told
}

// ReviewReport is task's review of at, which reached its goal or needs the owner (kind).
func ReviewReport(kind, task string, at time.Time) LeaderReport {
	return LeaderReport{kind: kind, task: task, at: at}
}

// StuckReport is task being stuck now.
func StuckReport(task string) LeaderReport {
	return LeaderReport{kind: assistantwire.LeaderStuck, task: task}
}

// PlanReport is plan, made at at, waiting for the owner's Start.
func PlanReport(plan string, at time.Time) LeaderReport {
	return LeaderReport{kind: assistantwire.LeaderDecision, plan: plan, at: at}
}

func (r LeaderReport) Kind() string  { return r.kind }
func (r LeaderReport) Task() string  { return r.task }
func (r LeaderReport) Plan() string  { return r.plan }
func (r LeaderReport) At() time.Time { return r.at }

// Key names the report for good.
func (r LeaderReport) Key() string { return r.key }

// TellReports is which of found, in its order, were not told yet and are news at now. They count as told once it
// returns: the book is saved first, so a restart or a replay of the same ledger tells nothing again. When the save
// fails nothing is told, and the next look reads the book as it is in the store. ErrUnread: the book cannot be read.
func (o *Owner) TellReports(ctx context.Context, now time.Time, found []LeaderReport) ([]LeaderReport, error) {
	b := &o.reports
	b.mu.Lock()
	defer b.mu.Unlock()
	if !o.loadReports(ctx) {
		return nil, ErrUnread
	}
	var out []LeaderReport
	for _, r := range found {
		if b.told.tell(&r, now) {
			out = append(out, r)
		}
	}
	// Forget what can no longer be told again: reviews past keeping, stuck marks of to-dos gone or no longer stuck long.
	past := func(_ string, at time.Time) bool { return now.Sub(at) > leaderReportsKeep }
	maps.DeleteFunc(b.told.Reviews, past)
	maps.DeleteFunc(b.told.Stuck, past)
	if len(out) == 0 {
		return nil, nil
	}
	if err := o.saveReports(ctx); err != nil {
		o.core.Logf("save leader reports: %v (not told: they would be told again)", err)
		b.loaded = false // read the book again next time, as it is in the store
		return nil, err
	}
	return out, nil
}

// tell marks r told at now, keyed, unless it was before or is no news.
func (told *leaderReportsTold) tell(r *LeaderReport, now time.Time) bool {
	switch {
	case r.plan != "":
		r.key = "plan|" + r.plan
		if r.at.Before(told.Since) {
			return false
		}
	case r.kind == assistantwire.LeaderStuck:
		if last, ok := told.Stuck[r.task]; ok && now.Sub(last) < leaderStuckRepeat {
			return false
		}
		r.at, r.key = now, "stuck|"+r.task+"|"+now.UTC().Format(time.RFC3339Nano)
		told.Stuck[r.task] = now
		return true
	default:
		r.key = r.kind + "|" + r.task + "|" + r.at.UTC().Format(time.RFC3339Nano)
		if r.at.Before(told.Since) || now.Sub(r.at) >= leaderReportsKeep {
			return false
		}
	}
	if _, done := told.Reviews[r.key]; done {
		return false
	}
	told.Reviews[r.key] = now
	return true
}
