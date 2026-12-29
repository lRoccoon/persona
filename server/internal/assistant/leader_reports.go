package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/directionidle"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// What the leaders report up (docs/design/proposals/owner-at-a-glance.md "Leaders report up", #3485): for each task a
// leader supervises, the hub tells the extensions granted leaders.read (leader.report) when it
//
//   - reached its goal: its latest review accepted it;
//   - needs the owner's decision: its latest review says needs_user;
//   - needs the owner's decision on a plan: a plan the leader handed out, or the main conversation handed to it
//     (task_plan supervisor), waits for the owner's Start (#3608; told once per plan, with its id and no to-do);
//   - is stuck: by the To-dos SOP (todo_triage.go) it sits in Waiting on you, or stopped unfinished (PR to merge, Other
//     open, Shelved), and nothing of it moved for the task estimate × 1.5 (at least 2 hours).
//
// They are read off the ledger (reviews, the to-dos, their agents' sessions), never asked of a model, and progress is
// never reported. Each is told once: what was told is kept in the assistant's store (assistant.leader_reports), saved
// before the report is queued, so a restart or a replay of the same ledger tells nothing again. A review is told by its
// time; a stuck task at most once per leaderStuckRepeat. Only tasks of a current leader are reported: once a direction
// ended, its tasks' signals are the main conversation's again, as before.

// leaderReportsEvery: how often the ledger is read for stuck tasks besides after each change.
const leaderReportsEvery = 10 * time.Minute

// leaderReportRun is one reading of the ledger at a time, and what lets one skip a ledger that did not change. What was
// told is the directions' (conversation/direction).
type leaderReportRun struct {
	mu   sync.Mutex
	gate directionidle.ReportGate
}

// leaderReportsLoop reads the ledger every leaderReportsEvery for tasks that got stuck meanwhile (the changes of the
// to-dos are read as they come: directionsSync runs it).
func (s *Service) leaderReportsLoop(ctx context.Context) {
	t := time.NewTicker(leaderReportsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.leaderReportsSync(ctx, time.Now(), true)
			s.refreshDirectionTree(false) // a task of the tree may be stuck now with nothing else changing (direction_tree.go)
		}
	}
}

// leaderReportsSync tells what the leaders' tasks reached or need since the ledger was last read, and with stuckToo
// which are stuck (that asks the agents' machines for their sessions: the loop's, not each change's).
func (s *Service) leaderReportsSync(ctx context.Context, now time.Time, stuckToo bool) {
	if !s.todosLoaded() {
		return
	}
	b := &s.leaderReportRun
	b.mu.Lock()
	defer b.mu.Unlock()
	// #33595 B: direction-level idle sweep, serialized by b.mu so its own settings-key book
	// read-modify-write needs no mutex. Placed before the task/plan empty early return so a
	// direction with no task or plan is still checked.
	directionidle.RunIf(stuckToo, func() { s.directionIdleSync(ctx, now) })
	from, ok := s.directions().ReportsFrom(ctx, now) // read (and started) before anything else
	if !ok {
		return
	}
	cfg := s.settings(ctx)
	seats, _ := s.supervisors(ctx).ActiveSupervisors(ctx)
	leads, spaces := make([]string, 0, len(seats)), make(map[string]string, len(seats))
	for _, v := range seats {
		leads, spaces[v.ID] = append(leads, v.ID), v.Space
	}
	if len(leads) == 0 {
		return
	}
	plansDue := stuckToo || s.directions().PlansDue() // a plan waits rarely: the loop's, or right after task_plan made one
	s.todos.mu.RLock()
	todoGen := s.todos.gen.Load()
	if !plansDue && b.gate.Unchanged(todoGen, leads) {
		s.todos.mu.RUnlock()
		return
	}
	var tasks []Todo
	for _, t := range s.todos.todos {
		if t.Supervision != nil && slices.Contains(leads, t.Supervision.Supervisor) {
			if r := triageLatestReview(t.Supervision); stuckToo || r != nil && !r.At.Before(from) {
				tasks = append(tasks, copyTodoLocked(t))
			}
		}
	}
	s.todos.mu.RUnlock()
	var plans []leaderPlan
	if plansDue {
		plans = s.leaderPlans(ctx, cfg.Main, leads, now)
	}
	if len(tasks) == 0 && len(plans) == 0 {
		b.gate.Mark(todoGen, leads)
		return
	}
	slices.SortFunc(tasks, func(a, b Todo) int { return a.CreatedAt.Compare(b.CreatedAt) })
	var reached map[string]bool
	var projByID map[string]todoTriage
	l := s.lang(ctx)
	if stuckToo && len(tasks) > 0 {
		asks := s.todoAsks(ctx)
		lists, reachedTasks := s.agentSessionLists(ctx, tasks)
		reached = reachedTasks
		loc := s.location(ctx)
		listed := make([]listedTodo, len(tasks))
		sessions := fleetinventory.IndexReportSessions(lists)
		wantCards := map[string]map[string]bool{}
		for i, t := range tasks {
			listed[i] = listedTodo{Todo: t}
			if a, ok := asks[t.ID]; ok {
				listed[i].Ask = &a
			}
			if t.DoneAt == nil || t.StartError != "" {
				linked := hasParkInteractionLink(t.Supervision)
				for _, a := range t.Agents {
					if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
						continue
					}
					m := s.canonical(a.MachineID)
					if wantCards[m] == nil {
						wantCards[m] = map[string]bool{}
					}
					wantCards[m][a.SessionID] = true
				}
			}
		}
		if err := s.listDecisionReviews(ctx, listed); err != nil {
			s.logf("leader reports decision reviews: %v", err)
		}
		s.populateTodoActiveBlockers(ctx, listed)
		cards := s.todoRunCards(wantCards)
		facts := make([]projection.Facts, len(listed))
		for i := range listed {
			f := projectionFacts(listed[i], sessions, loc)
			applyTodoProjectionSettings(&f, cfg)
			if listed[i].DoneAt == nil || listed[i].StartError != "" {
				f.Unreached = !reached[listed[i].ID]
				linked := hasParkInteractionLink(listed[i].Supervision)
				for _, a := range listed[i].Agents {
					if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
						continue
					}
					f.Interactions = append(f.Interactions, cards[[2]string{s.canonical(a.MachineID), a.SessionID}]...)
				}
			}
			facts[i] = f
		}
		views := projection.Views(facts, now)
		projByID = make(map[string]todoTriage, len(listed))
		for i := range listed {
			projByID[listed[i].ID] = todoTriageFromProjectionView(listed[i], views[i], sessions.Lookup)
		}
	}

	taskOf, planOf := make(map[string]Todo, len(tasks)), make(map[string]leaderPlan, len(plans))
	found := make([]directionowner.LeaderReport, 0, len(tasks)+len(plans))
	for _, t := range tasks {
		taskOf[t.ID] = t
		if r := triageLatestReview(t.Supervision); r != nil {
			switch {
			case r.Verdict == reviewAccepted && t.Supervision.State == reviewAccepted:
				found = append(found, directionowner.ReviewReport(assistantwire.LeaderReached, t.ID, r.At))
			case r.Verdict == reviewNeedsUser && t.Supervision.State == reviewNeedsUser && t.DoneAt == nil:
				found = append(found, directionowner.ReviewReport(assistantwire.LeaderDecision, t.ID, r.At))
			}
		}
		// Not reached: an agent's machine could not be asked, so it may be running, not stuck.
		if reached[t.ID] && taskStuck(t, projByID[t.ID], true, now) {
			found = append(found, directionowner.StuckReport(t.ID))
		}
	}
	for _, p := range plans {
		planOf[p.plan.ID] = p
		found = append(found, directionowner.PlanReport(p.plan.ID, p.plan.CreatedAt))
	}
	news, err := s.directions().TellReports(ctx, now, found)
	if errors.Is(err, directionowner.ErrUnread) {
		return
	} else if err != nil {
		b.gate.Invalidate()
		return
	}
	b.gate.Mark(todoGen, leads)
	if len(news) == 0 {
		return
	}
	out := make([]assistantwire.LeaderReportEvent, 0, len(news))
	var stuckSigs []superviseSignal // the main conversation's one line for each (sigLeaderStuck)
	for _, r := range news {
		if p, ok := planOf[r.Plan()]; ok {
			out = append(out, leaderPlanReport(l, r, p))
			continue
		}
		t := taskOf[r.Task()]
		lead, note := t.Supervision.Supervisor, ""
		if latest := triageLatestReview(t.Supervision); latest != nil {
			note = latest.Note
		}
		text := leaderReportText(l, r.Kind(), t, note, projByID[t.ID].Section)
		out = append(out, assistantwire.LeaderReportEvent{ID: directionidle.ReportID(r.Key()), Leader: lead, Kind: r.Kind(), Todo: t.ID,
			Text: clip(text, assistantwire.LeaderReportTextMost), Link: t.PRURL, At: r.At().UTC()})
		if r.Kind() == assistantwire.LeaderStuck {
			stuckSigs = append(stuckSigs, superviseSignal{To: cfg.Main, RaisedBy: lead, SpaceSlug: spaces[lead], Todo: t.ID, Kind: sigLeaderStuck, Key: r.Key(), Detail: text})
		}
	}
	var private directionidle.LazyLookup // so is a direction's space, read from its conversation (#34853)
	isPrivate := func(lead string) bool {
		return private.Get(lead, func() bool { return s.noticePrivate(ctx, spaces[lead], lead) })
	}
	for _, r := range out {
		if !s.todoEventsOn() {
			break
		}
		if slug := spaces[r.Leader]; slug != "" {
			r.Scope, r.SpaceSlug = "space", slug
		}
		if isPrivate(r.Leader) {
			r.Text, r.Link = r.Kind, ""
		}
		r.Level = s.leaderReportLevel(ctx, r.Kind)
		if r.Plan != "" && r.Level == assistantwire.LevelP0 {
			r.Level = assistantwire.LevelP1 // a plan waiting for Start is P1, as its own push (tasks_plan.go)
		}
		s.todoQueue(todoNotice{assistantwire.EventLeaderReport, r})
	}
	if len(stuckSigs) > 0 {
		names := s.leaderNames(ctx, leads) // outside the book's lock: it reads the titles and the knowledge base
		for i := range stuckSigs {
			// a direction's name is its conversation's title (leaderNames hides a space seat's only)
			stuckSigs[i].Detail = directionidle.MaskStuckDetail(names[stuckSigs[i].RaisedBy], oneLine(stuckSigs[i].Detail), isPrivate(stuckSigs[i].RaisedBy), func() string { return s.privateSpaceName(ctx) }, sigLeaderStuck, clip)
		}
		go func() { // not under the book's lock
			for _, g := range stuckSigs {
				s.signal(g)
			}
		}()
	}
}

// leaderPlan is a plan waiting for the owner's Start and the leader it is of.
type leaderPlan struct {
	plan *TaskPlan
	lead string
}

// leaderPlans are the plans of the last 7 days still waiting for the owner's Start that are a current leader's: made in
// a leader's own conversation, or in the main conversation with a leader as their tasks' supervisor (task_plan
// supervisor). Read from the plans themselves, not the feed (which pages from its oldest item). A conversation whose
// plans cannot be read is left out this time.
func (s *Service) leaderPlans(ctx context.Context, main string, leads []string, now time.Time) []leaderPlan {
	var out []leaderPlan
	for _, conv := range append(slices.Clone(leads), main) {
		if conv == "" {
			continue
		}
		for _, p := range s.openPlans(ctx, conv, now.Add(-7*24*time.Hour)) {
			lead := conv
			if conv == main {
				lead = p.Tasks[0].Supervisor
			}
			if slices.Contains(leads, lead) {
				out = append(out, leaderPlan{plan: p, lead: lead})
			}
		}
	}
	return out
}

// openPlans are conversation's plans made since then that still wait for Start and have tasks, oldest first.
func (s *Service) openPlans(ctx context.Context, conversation string, since time.Time) []*TaskPlan {
	all, _ := plansFromRows(s.tasks.planBook.OpenFor(ctx, s.store(), conversation))
	out := slices.DeleteFunc(all, func(p *TaskPlan) bool { return len(p.Tasks) == 0 || !p.CreatedAt.After(since) })
	slices.SortFunc(out, func(a, b *TaskPlan) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// taskStuck is the one stuck rule (#3485, #4352): by the To-dos SOP it sits in Waiting on you, or stopped unfinished
// (PR to merge, Other open, Shelved), and nothing moved for the task estimate × 1.5 (at least 2 hours).
// reached: every machine its agents are on answered (one that did not may be running it).
// leader.report kind stuck and the direction tree's stuck both read it.
// A to-do no agent has worked on yet (notStarted) is stuck only in Waiting on you: elsewhere it has not started, it is
// not stopped (#5846).
func taskStuck(t Todo, tr todoTriage, reached bool, now time.Time) bool {
	if notStarted(t) && tr.Section != triageWaiting {
		return false
	}
	if t.Supervision != nil && t.Supervision.state(t) == reviewUserCheck {
		// The supervisor accepted and handed the final check to the owner: this wait is the owner's, not stalled work
		// a leader report or sigLeaderStuck should nag about.
		return false
	}
	if t.Supervision != nil && t.Supervision.state(t) == reviewParked {
		// Parked until a time still ahead: that explicit external wait owns its own wake-up (parkedDueSignal raises
		// parked_due at Until), so before its deadline it is the recorded plan, not stalled work. Exempt only inside
		// the window: a legacy park with no Until, and a park whose time came (its parked_due can go unanswered, and
		// hand-off parks carry no parked_due at all), stay on this rule so a wait nobody returns from is still told.
		if r := t.Supervision.parking(); r != nil && !r.Until.IsZero() && now.Before(r.Until) {
			return false
		}
	}
	return reached && t.DoneAt == nil && !tr.Last.IsZero() && now.Sub(tr.Last) >= leaderTaskStuckAfter(t) &&
		slices.Contains([]string{triageWaiting, triagePR, triageOther, triageShelved}, tr.Section)
}

// leaderTaskStuckAfter reuses the task's existing estimate and the supervision silence rule.
// Tasks without supervision or an estimate use the same two-hour minimum.
func leaderTaskStuckAfter(t Todo) time.Duration {
	expect := 0
	if t.Supervision != nil {
		expect = t.Supervision.ExpectMinutes
	}
	return silentAfter(expect)
}

// notStarted: no agent has ever worked on to-do t (none linked, not even one let go since), no external responsible
// party owns it (#12712), and it is not a concern (#5846): a piece of a direction a leader recorded with todo_create
// and has not handed out, a Lark topic's to-do, a to-do the user made. The direction tree shows it as planned, and it
// is stuck only while it waits on the owner (taskStuck). A concern waits for the main conversation's answer
// (concerns.go) and keeps the rules it had.
func notStarted(t Todo) bool {
	return len(t.Agents) == 0 && t.Responsible == nil && !t.isConcern()
}

// agentSessionLists are the session lists, by machine, of the machines the tasks' active agents are on, each asked
// once; reached says, by to-do id, whether every machine its agents are on answered.
func (s *Service) agentSessionLists(ctx context.Context, tasks []Todo) (map[string][]proto.Session, map[string]bool) {
	lists := map[string][]proto.Session{}
	failed := map[string]bool{}
	reached := map[string]bool{}
	for _, t := range tasks {
		ok := true
		for _, a := range t.Agents {
			if a.ReleasedAt != nil || a.DismissedAt != nil {
				continue
			}
			if _, asked := lists[a.MachineID]; !asked && !failed[a.MachineID] {
				list, err := s.sessions(ctx, a.MachineID)
				if err != nil {
					failed[a.MachineID] = true
				} else {
					lists[a.MachineID] = list
				}
			}
			ok = ok && !failed[a.MachineID]
		}
		reached[t.ID] = ok
	}
	return lists, reached
}

// leaderPlanReport is the report of a plan waiting for the owner's Start.
func leaderPlanReport(l i18n.Lang, r directionowner.LeaderReport, p leaderPlan) assistantwire.LeaderReportEvent {
	titles := make([]string, 0, len(p.plan.Tasks))
	for _, t := range p.plan.Tasks {
		titles = append(titles, clip(oneLine(t.Title), 60))
	}
	return assistantwire.LeaderReportEvent{ID: directionidle.ReportID(r.Key()), Leader: p.lead,
		Kind: r.Kind(), Plan: p.plan.ID, At: r.At().UTC(), Text: clip(i18n.T(l, "assistant-reports.leader_plan_waiting",
			i18n.Args{"tasks": strings.Join(titles, i18n.T(l, "assistant-tasks.list_sep"))}), assistantwire.LeaderReportTextMost)}
}

// leaderReportText is a report's line in the owner's language: the task, and why (the review's note for a decision;
// where it is stuck).
func leaderReportText(l i18n.Lang, kind string, t Todo, note, section string) string {
	task := clip(oneLine(t.Title), 120)
	switch kind {
	case assistantwire.LeaderReached:
		return i18n.T(l, "assistant-reports.leader_reached", i18n.Args{"task": task})
	case assistantwire.LeaderDecision:
		if note = clip(oneLine(note), 160); note != "" {
			return i18n.T(l, "assistant-reports.leader_decision_why", i18n.Args{"task": task, "why": note})
		}
		return i18n.T(l, "assistant-reports.leader_decision", i18n.Args{"task": task})
	}
	if section == triageWaiting {
		return i18n.T(l, "assistant-reports.leader_stuck_waiting", i18n.Args{"task": task})
	}
	return i18n.T(l, "assistant-reports.leader_stuck_stopped", i18n.Args{"task": task})
}

// directionIdleSync runs the #33595 B sweep through directionidle; the dedup book lives in that
// component's own settings key and the sweep is serialized by leaderReports' run lock.
func (s *Service) directionIdleSync(ctx context.Context, now time.Time) {
	cfg := s.settings(ctx)
	_, quiet := autopullInQuietHours(cfg, now)
	h := &directionIdleHost{Base: s, s: s} // names are resolved by the first raise (Seat), not by every sweep (#39826)
	directionidle.Run(ctx, now, directionidle.NewConfig(cfg.DirectionIdle.IdleHours(), quiet, cfg.Main, cfg.BackgroundSupervisor), h)
}

type directionIdleHost struct {
	platform.Base
	s     *Service
	names map[string]string
}

func (h *directionIdleHost) Leads(ctx context.Context) ([]string, bool) {
	return h.s.directionLeadIDs(ctx)
}

// Closed merges the archived-conversation and ended-direction checks. An unreadable archive set
// or direction record returns ok=false, so that lead is skipped fail closed.
func (h *directionIdleHost) Closed(ctx context.Context, lead string) (bool, bool) {
	archived, err := h.s.archive().Snapshot(ctx)
	if err != nil {
		h.Logf("direction idle: archive snapshot: %v", err)
		return false, false
	}
	if archived.Has(lead) {
		return true, true
	}
	d, _, loaded := h.s.directions().Snapshot(ctx, lead)
	return loaded && d.EndedAt != nil, loaded
}

func (h *directionIdleHost) Wake(ctx context.Context, lead string, now time.Time) (directionwake.State, bool) {
	return h.s.directionWakeCheck(ctx, lead, "", now)
}

// LastTurnEnd reads the live session's triaged work-turn time, else its update time.
func (h *directionIdleHost) LastTurnEnd(ctx context.Context, lead string) (time.Time, bool) {
	if machine := h.s.directionMachineNow(ctx, lead); machine != "" {
		if sess, ok := h.s.session(ctx, machine, lead); ok {
			return fleetstate.EndedAt(sess), true // the root endedAt helper moved into fleetstate (#34556)
		}
	}
	return time.Time{}, false
}

func (h *directionIdleHost) Seat(ctx context.Context, lead string) (string, string) {
	// A direction seat carries no space_slug (assistant_supervisors CHECK): its conversation's, as a caller's (#33595).
	// None told is "", which the digest re-reads and takes as private when still unknown (noticePrivate, #34853).
	if h.names == nil {
		leads, _ := h.Leads(ctx) // unreadable: no names, so the sweep falls back to the id as before
		h.names = h.s.leaderNames(ctx, leads)
	}
	return h.names[lead], h.s.agentCallerSpace(ctx, h.s.directionMachineNow(ctx, lead), lead)
}

func (h *directionIdleHost) Raise(lead, space, key, detail string) {
	h.s.signal(superviseSignal{To: h.s.settings(context.Background()).Main, RaisedBy: lead,
		SpaceSlug: space, Kind: sigDirectionIdle, Key: key, Detail: detail})
}
