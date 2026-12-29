package assistant

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/northstarweekly"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

type weeklyNorthStar struct {
	ReadingDay string            `json:"reading_day"`
	TimeZone   string            `json:"time_zone"`
	Weeks      []northStarWeek   `json:"weeks"`
	Rows       []northStarRowOut `json:"rows"`
}

type northStarWeek struct {
	Start string `json:"start"`
	End   string `json:"end"`

	since time.Time
	until time.Time // exclusive: the reading day's midnight
}

type northStarRowOut struct {
	ID       string `json:"id"`
	Cells    []any  `json:"cells,omitempty"`
	Snapshot any    `json:"snapshot,omitempty"`
}

// NorthStarWeeklyAt assembles the weekly readout with an explicit clock. NorthStarCommand passes time.Now; the
// integration tests use fixed readings and inspect the same typed cells and week boundaries as the command.
func NorthStarWeeklyAt(ctx context.Context, manager, hub *db.DB, date, tz string, now time.Time) (northstarweekly.Report, error) {
	var stored struct {
		Timezone string `json:"timezone"`
	}
	if _, err := manager.Setting(ctx, settingsKey, &stored); err != nil {
		return northstarweekly.Report{}, err
	}
	loc := zoneOf(stored.Timezone)
	if tz != "" {
		l, err := time.LoadLocation(tz)
		if err != nil {
			return northstarweekly.Report{}, err
		}
		loc = l
	}
	in, err := northstarweekly.NewInput(loc, date, now).Calendar()
	if err != nil {
		return northstarweekly.Report{}, err
	}
	days, err := northstarweekly.DailyReadouts(ctx, manager, hub, in)
	if err != nil {
		return northstarweekly.Report{}, err
	}
	finished := make([][]string, len(in.Weeks()))
	finishedReady := true
	for i, week := range in.Weeks() {
		ids, ready, err := manager.NorthStarWeeklyFinishedTodos(ctx, week.Since(), week.Until())
		if err != nil {
			return northstarweekly.Report{}, err
		}
		if !ready {
			finishedReady = false
			break
		}
		finished[i] = ids
	}
	plans, plansReady, err := manager.NorthStarWeeklyTaskPlans(ctx)
	if err != nil {
		return northstarweekly.Report{}, err
	}
	own, ownErr := ownconfig.Read(managerconf.DefaultFile(identity.HomeDir()), maxSupervisionBatchMinutes)
	reviewOn, dispatchOn := false, false
	if own.Agents != nil {
		reviewOn = own.Agents.Review.On()
		dispatchOn = own.Agents.Dispatch.On()
	}
	reviews, reviewsReady, err := manager.NorthStarWeeklyAutoReviews(ctx)
	if err != nil {
		return northstarweekly.Report{}, err
	}
	agents, agentsReady, err := manager.NorthStarWeeklyTodoAgents(ctx)
	if err != nil {
		return northstarweekly.Report{}, err
	}
	dispatched, err := storedDispatched(ctx, manager)
	if err != nil {
		return northstarweekly.Report{}, err
	}
	continuations, continuationsReady, err := manager.NorthStarWeeklyContinuations(ctx)
	if err != nil {
		return northstarweekly.Report{}, err
	}
	archives := map[string]agentArchive{}
	if _, err := manager.Setting(ctx, agentArchivesKey, &archives); err != nil {
		return northstarweekly.Report{}, err
	}

	in = in.Finished(finished, finishedReady).
		Plans(weeklyPlanTasks(plans), plansReady).
		Reviews(reviews, reviewsReady).
		Agents(agents, agentsReady).
		Dispatched(weeklyDispatchTimes(dispatched), dispatchOn).
		Continuations(continuations, continuationsReady).
		Archives(weeklyArchivedTimes(archives)).
		Features(reviewOn, ownErr == nil)

	report, err := northstarweekly.Build(ctx, manager, in, days)
	if err != nil {
		return northstarweekly.Report{}, err
	}
	return report, nil
}

func northStarWeeklyCommand(ctx context.Context, manager, hub *db.DB, date, tz string, now time.Time) (weeklyNorthStar, error) {
	report, err := NorthStarWeeklyAt(ctx, manager, hub, date, tz, now)
	if err != nil {
		return weeklyNorthStar{}, err
	}
	out := weeklyNorthStar{
		ReadingDay: report.ReadingDay(),
		TimeZone:   report.TimeZone(),
		Weeks:      make([]northStarWeek, len(report.Weeks())),
		Rows:       make([]northStarRowOut, len(report.Rows())),
	}
	for i, week := range report.Weeks() {
		out.Weeks[i] = northStarWeek{Start: week.Start(), End: week.End(), since: week.Since(), until: week.Until()}
	}
	for i, row := range report.Rows() {
		out.Rows[i] = northStarRowOut{ID: row.ID(), Cells: row.Cells(), Snapshot: row.Snapshot()}
	}
	return out, nil
}

func weeklyPlanTasks(rows []db.TaskPlanRow) []northstarweekly.PlanTask {
	var tasks []northstarweekly.PlanTask
	for _, raw := range rows {
		for _, task := range planFromRow(raw).Tasks {
			resolved := ""
			if task.WorkspaceResolved != nil {
				resolved = "resolved"
				switch {
				case task.WorkspaceResolved.Created:
					resolved = "created"
				case task.WorkspaceResolved.Reused:
					resolved = "reused"
				case task.WorkspaceResolved.Shared:
					resolved = "shared"
				}
			}
			mode := ""
			if task.Workspace != nil {
				mode = task.Workspace.Mode
			}
			tasks = append(tasks, northstarweekly.NewPlanTask(task.TodoID, task.ReuseTodo, task.ReservedTodoID, mode, resolved))
		}
	}
	return tasks
}

func weeklyDispatchTimes(tasks []dispatchTask) []time.Time {
	at := make([]time.Time, len(tasks))
	for i, task := range tasks {
		at[i] = task.At
	}
	return at
}

func weeklyArchivedTimes(records map[string]agentArchive) map[string]time.Time {
	out := map[string]time.Time{}
	for id, record := range records {
		if record.Archived {
			out[id] = record.Session.UpdatedAt
		}
	}
	return out
}

// weeklyIndependentReview keeps the existing root-package unit test's call shape for its single synthetic week.
func weeklyIndependentReview(weeks []northStarWeek, rawReviews []json.RawMessage, agents []db.TodoAgentRow, ready, enabled, configUnknown bool) northStarRowOut {
	var since, until time.Time
	if len(weeks) > 0 {
		since, until = weeks[0].since, weeks[0].until
	}
	return northStarRowOut{
		ID:    "independent_review",
		Cells: northstarweekly.IndependentReview(rawReviews, agents, since, until, ready, enabled, configUnknown),
	}
}

func (s *Service) northStar() *northstar.Component {
	if c := s.northstarComponent.Load(); c != nil {
		return c
	}
	s.northstarComponent.CompareAndSwap(nil, assembly.NewNorthStar(s, s, assembly.NorthStarPorts{
		Build:          func() string { return s.build },
		HistoryTimeout: func() time.Duration { return historyTimeout },
		SessionTodo: func(ctx context.Context, machine, session string) (string, bool) {
			t, ok := s.todoOfSession(ctx, machine, session)
			return t.ID, ok
		},
		StartEventWrite: s.startEventWrite,
		WorkEvent:       s.workEvent,
		WorkEventNow:    s.workEventNow,
	}))
	return s.northstarComponent.Load()
}

// NorthStar is the readout (northstar.Readout): the workspace pure-core test and the hub's notify-delivery test decode
// one.
type NorthStar = northstar.Readout

// northStarStore is what the readout reads (northstar.ReadoutStore): self_check.go and self_check_throughput.go.
type northStarStore = northstar.ReadoutStore

// percent is northstar.Percent: self_check.go.
func percent(r float64) string { return northstar.Percent(r) }

// probeDir is northstar.ProbeDir: self_check.go and self_check_throughput.go.
func probeDir(cwd string) bool { return northstar.ProbeDir(cwd) }

// errCode is northstar.ErrCode: supervise_placeholder_resume.go and tasks_start.go.
func errCode(err error) string { return northstar.ErrCode(err) }

// NorthStarCommand is `personad assistant north-star` (northstar/north_star_cli.go) on this machine's hub.json, with the weekly
// readout the root keeps (north_star_weekly.go).
func NorthStarCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return northstar.Command(ctx, args, stdout, stderr, northStarCommandRoot{})
}

// northStarCommandRoot answers the command from the root: hub.json's database and the weekly readout.
type northStarCommandRoot struct{}

func (northStarCommandRoot) HubDatabaseURL() (string, error) {
	cfg, err := readHubConfig()
	return cfg.DatabaseURL, err
}

func (northStarCommandRoot) Weekly(ctx context.Context, manager, hub *db.DB, date, tz string, now time.Time) (any, error) {
	return northStarWeeklyCommand(ctx, manager, hub, date, tz, now)
}
