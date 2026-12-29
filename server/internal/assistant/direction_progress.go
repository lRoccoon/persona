package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	titlebook "github.com/nwverse/persona/server/internal/assistant/conversation/titles"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A direction's name and its leader's own progress (#3679; docs/assistant/unified-entry.md "Names and progress").
//
// A work-log extension shows each direction under its name (leader.changed name, directionName): the one the owner
// (PUT …/directions/{id}/name) or the secretary (direction_name) gave it, else its project's, else its title without
// the "MMDD | kind | " prefix. The leader writes its direction's summary itself, at the goal level (leader_progress):
// what was reached, what is being done and where it is stuck, what the owner has to do, with evidence links; it goes
// to the extensions as leader.report kind progress and the last one stays on the direction.

const directionNameMost = 40

type leaderProgress = assistantwire.LeaderProgressSnapshot

var errNoDirection = errors.New("no such direction: GET /api/v1/assistant/leaders lists them")

// setDirectionName names direction id (a leader now or before) as by chose; "" clears it (the fallbacks show again).
func (s *Service) setDirectionName(ctx context.Context, id, name, by string) error {
	name = clip(oneLine(name), directionNameMost)
	if name == "" {
		by = ""
	}
	b := &s.directions
	b.mu.Lock()
	if !s.directionsLocked(ctx) {
		b.mu.Unlock()
		return errors.New("the directions could not be read")
	}
	d := b.m[id]
	if d == nil {
		b.mu.Unlock()
		return errNoDirection
	}
	oldName, oldBy := d.Name, d.NameBy
	if name == oldName && by == oldBy {
		b.mu.Unlock()
		return nil
	}
	d.Name, d.NameBy = name, by
	if err := s.saveDirectionsCheckedLocked(ctx); err != nil {
		d.Name, d.NameBy = oldName, oldBy
		b.mu.Unlock()
		return err
	}
	b.mu.Unlock()
	if name != oldName {
		s.todoRevisionChanged()
	}
	s.publish(ctx) // session titles update now; the existing direction/name events follow
	return nil
}

func (s *Service) toolDirectionName(ctx context.Context, self string, args json.RawMessage) (string, error) {
	return convpins.ToolDirectionName(ctx, self, args, s.isMain,
		func(ctx context.Context, id, name string) error {
			return s.setDirectionName(ctx, id, name, directionByAssistant)
		},
		func(name string) string { return clip(oneLine(name), directionNameMost) },
	)
}

func normalizeLeaderProgress(a directionProgressInput, at time.Time) (leaderProgress, error) {
	return supervisequeue.NormalizeProgress(a, at)
}

func (s *Service) toolLeaderProgress(ctx context.Context, self string, args json.RawMessage) (string, error) {
	return convpins.ToolLeaderProgress(ctx, self, args,
		func(ctx context.Context, id string) bool {
			return convpins.CanReportProgress(ctx, id, func(ctx context.Context, id string) bool { return s.supervisionRoleOf(ctx, id).IsLeader() }, s.ordinarySideEligible)
		},
		normalizeLeaderProgress, s.leaderProgressReport,
	)
}

// leaderProgressReport keeps p as leader lead's latest and tells the extensions that subscribe (false: this hub tells
// none).
func (s *Service) leaderProgressReport(ctx context.Context, lead string, p leaderProgress) (bool, error) {
	seat, _ := s.activeSupervisor(ctx, lead)
	if seat.IsSpace() {
		b := &s.lreports
		b.mu.Lock()
		if !s.leaderReportsLocked(ctx) {
			b.mu.Unlock()
			return false, errors.New("cannot read supervisor progress")
		}
		if b.told.Progress == nil {
			b.told.Progress = map[string]leaderProgress{}
		}
		b.told.Progress[seat.Space+"/"+lead] = p
		if err := s.saveLeaderReportsLocked(ctx); err != nil {
			b.loaded = false
			b.mu.Unlock()
			return false, err
		}
		b.mu.Unlock()
	} else {
		cfg := s.settings(ctx)
		leadMachine := s.directionMachine(ctx, cfg, lead)
		b := &s.directions
		b.mu.Lock()
		if !s.directionsLocked(ctx) {
			b.mu.Unlock()
			return false, errors.New("the directions could not be read")
		}
		d := b.m[lead]
		created := d == nil
		if created { // a leader the sync has not recorded yet, or an ordinary conversation reporting progress
			d = &direction{MachineID: leadMachine, By: directionByAssistant, At: p.At, ConversationOnly: !seat.IsDirection()}
			b.m[lead] = d
		} else if d.Outside == nil && d.MachineID == "" && leadMachine != "" {
			d.MachineID = leadMachine
		}
		previous := d.Progress
		cp := p
		d.Progress = &cp
		if err := s.saveDirectionsCheckedLocked(ctx); err != nil {
			if created {
				delete(b.m, lead)
			} else {
				d.Progress = previous
			}
			b.mu.Unlock()
			return false, err
		}
		b.mu.Unlock()
	}
	s.refreshDirectionTree(false)
	if !s.todoEventsOn() {
		return false, nil
	}
	ev := supervisequeue.ProgressEvent(p, s.lang(ctx), lead, seat.Space, s.leaderReportLevel(ctx, assistantwire.LeaderProgress), s.noticePrivate(ctx, seat.Space, lead))
	s.todoQueue(todoNotice{assistantwire.EventLeaderReport, ev})
	return true, nil
}

func (s *Service) directionNameRoutes() {
	convpins.DirectionNameRoute(
		s.handle,
		func(ctx context.Context, id, name string) error {
			return s.setDirectionName(ctx, id, name, directionByUser)
		},
		func(name string) string { return clip(oneLine(name), directionNameMost) },
		func(err error) bool { return errors.Is(err, errNoDirection) },
	)
}

// directionOf is a copy of direction id's record, nil when it has none or the records cannot be read.
func (s *Service) directionOf(id string) *direction {
	if d, ok, loaded := s.directionSnapshot(context.Background(), id); loaded && ok {
		return &d
	}
	return nil
}

// directionSessionNames uses the same canonical resolver as the tree without opening
// the knowledge base while publish holds pubMu. directionsSync publishes refreshed
// project fallbacks once the knowledge base is available; explicit names are immediate.
func (s *Service) directionSessionNames(ctx context.Context, cfg Settings, titles map[string]titlebook.View) map[string]string {
	return s.directionNames(ctx, cfg, titles, false)
}

// todoDirectionLabels includes recorded directions even after they stop receiving new work.
func (s *Service) todoDirectionLabels(ctx context.Context, cfg Settings) map[string]string {
	titles, ok := s.titles.Snapshot()
	if !ok {
		rejectTodoListCache(ctx)
	}
	return s.directionNames(ctx, cfg, titles, true)
}

// directionNames can include ended directions for to-do attribution. Only cfg.Leaders are current leaders.
func (s *Service) directionNames(ctx context.Context, cfg Settings, titles map[string]titlebook.View, includeEnded bool) map[string]string {
	leaders := cfg.Leaders
	if !includeEnded && len(leaders) == 0 {
		return nil
	}
	b := &s.directions
	b.mu.Lock()
	loaded := s.directionsLocked(ctx)
	if !loaded {
		rejectTodoListCache(ctx)
	}
	if !loaded && !includeEnded {
		b.mu.Unlock()
		return nil
	}
	records := make(map[string]direction, len(leaders))
	for _, id := range leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		if d := b.m[id]; loaded && d != nil {
			records[id] = *d
		} else {
			records[id] = direction{} // the title is the only available fallback
		}
	}
	if includeEnded && loaded {
		for id, d := range b.m {
			if id != "" && id != cfg.Main && d != nil {
				records[id] = *d
			}
		}
	}
	b.mu.Unlock()

	// A list validator needs only projects that supply a direction's fallback name.
	opened := s.knowledge.Current()
	available := opened != nil && s.knowledge.On(ctx)
	projects := map[string]string{}
	names := make(map[string]string, len(records))
	for id, d := range records {
		if _, known := projects[d.Project]; available && d.Name == "" && d.Project != "" && !known {
			projects[d.Project] = ""
			if project, ok := opened.Store.Project(d.Project); ok {
				projects[d.Project] = project.Name
			}
		}
		names[id] = nameOf(&d, titles[id].Title(), projects, available)
	}
	return names
}

// leaderNames are what the directions of leaders ids are called now (directionName), read once for all of them; a
// leader with no name at all is called by its id.
func (s *Service) leaderNames(ctx context.Context, ids []string) map[string]string {
	titles, _ := s.titles.Snapshot()
	ds := make(map[string]*direction, len(ids))
	slugs := make([]string, 0, len(ids))
	for _, id := range ids {
		var project string
		if d := s.directionOf(id); d != nil {
			ds[id], project = d, d.Project
		}
		if project == "" {
			project = s.directions.projects.Project(ctx, s.store(), id)
		}
		if project != "" {
			slugs = append(slugs, project)
		}
	}
	pn, ok := s.projectNames(ctx, slugs...)
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		var name string
		if d := ds[id]; d != nil {
			if d.Project == "" {
				cp := *d
				cp.Project = s.directions.projects.Project(ctx, s.store(), id)
				name = nameOf(&cp, titles[id].Title(), pn, ok)
			} else {
				name = nameOf(d, titles[id].Title(), pn, ok)
			}
		} else {
			name = directionName(nil, titles[id].Title(), pn[s.directions.projects.Project(ctx, s.store(), id)])
		}
		if seat, _ := s.activeSupervisor(ctx, id); seat.IsSpace() {
			name = cmp.Or(name, seat.Name, id) + " [space:" + seat.Space + "]"
			if s.privateSupervisor(ctx, seat.Space) {
				name = s.privateSpaceName(ctx)
			}
		}
		out[id] = cmp.Or(clip(oneLine(name), 80), id)
	}
	return out
}

// briefLeaders are the current leaders as the briefings list them, one line each (#3609): the direction's name, its
// open tasks, how many wait for the owner (a review that needs the owner's decision, a plan waiting for Start counts
// with the plans) and how many were reported stuck in the last day, with the longest current inactivity, plus tasks
// parked for over a day, and its leader's latest summary. The summary keeps its owner-zone timestamp: a fresh one
// shows its parts, an older one only the stale marker with that timestamp, so last night's closeout is never called
// today's missing summary.
func (s *Service) briefLeaders(ctx context.Context, now time.Time) []prompts.BriefLeader {
	return s.supervisorSummaries(ctx, now, false)
}

func (s *Service) activeConversationLineIDs(ctx context.Context, cfg Settings, base []string, hidden map[string]bool, maxExtra int) []string {
	var taskSups []string
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && t.Supervision != nil && t.Supervision.Supervisor != "" {
			taskSups = append(taskSups, t.Supervision.Supervisor)
		}
	}
	s.todos.mu.RUnlock()
	return convpins.ActiveConversationIDs(cfg.Main, cfg.BackgroundSupervisor, base, cfg.PinnedConversations, taskSups, hidden, func(id string) bool {
		if s.archive().Has(id) {
			return false
		}
		if sp, known := s.conversationSpace(ctx, id); !known || s.privateSupervisor(ctx, sp) || s.trackPolicy(ctx, sp).DeniesMainRead() {
			return false
		}
		return true
	}, maxExtra)
}

func (s *Service) supervisorSummaries(ctx context.Context, now time.Time, spacesOnly bool) []prompts.BriefLeader {
	cfg := s.settings(ctx)
	seats, _ := s.supervisors(ctx).ActiveSupervisors(ctx)
	var ids []string
	for _, seat := range seats {
		if !spacesOnly || seat.IsSpace() {
			ids = append(ids, seat.ID)
		}
	}
	if !spacesOnly {
		ids = s.activeConversationLineIDs(ctx, cfg, ids, s.privateSeats(ctx, cfg.Main), convpins.SnapshotActiveConversationCap)
	}
	if len(ids) == 0 {
		return nil
	}
	todos := make(map[string][]Todo, len(ids))
	for _, id := range ids {
		todos[id] = nil
	}
	progress := map[string]leaderProgress{}
	l, loc := s.lang(ctx), s.location(ctx)
	var out []prompts.BriefLeader
	stuck := map[string]time.Time{}
	b := &s.lreports
	b.mu.Lock()
	if s.leaderReportsLocked(ctx) {
		maps.Copy(stuck, b.told.Stuck)
		maps.Copy(progress, b.told.Progress)
	}
	b.mu.Unlock()

	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.Supervision != nil && t.DoneAt == nil {
			id := t.Supervision.Supervisor
			if _, ok := todos[id]; ok {
				todos[id] = append(todos[id], copyTodoLocked(t))
			}
		}
	}
	s.todos.mu.RUnlock()
	names := s.leaderNames(ctx, ids)
	for _, id := range ids {
		seat, hasSeat := s.activeSupervisor(ctx, id)
		bl := prompts.BriefLeader{ID: wireids.ConversationID(id), SpaceSlug: seat.Space, Name: names[id]}
		var stuckOldest, parkOldest time.Time
		for _, t := range todos[id] {
			bl.Open++
			switch at, ok := stuck[t.ID]; {
			case t.Supervision.state(t) == reviewNeedsUser:
				bl.Waiting++ // counted once: waiting on the owner, whether or not it was also reported stuck
			case ok && now.Sub(at) < 24*time.Hour:
				bl.Stuck++
				// The stall clock is the same last-activity source taskStuck uses, without live
				// session lookups: the compact line names the longest inactivity, not a reason.
				if last := triageLastActivity(listedTodo{Todo: t}, triageLookup(nil), time.Time{}, false); !last.IsZero() &&
					(stuckOldest.IsZero() || last.Before(stuckOldest)) {
					stuckOldest = last
				}
			}
			if r := t.Supervision.parking(); r != nil && !r.At.IsZero() && now.Sub(r.At) >= supervisequeue.BriefLeaderParkLong {
				bl.ParkedLong++
				if parkOldest.IsZero() || r.At.Before(parkOldest) {
					parkOldest = r.At
				}
			}
		}
		if bl.Stuck > 0 && !stuckOldest.IsZero() {
			bl.StuckWait = boardWait(l, boardWaited(now, stuckOldest))
		}
		if bl.ParkedLong > 0 {
			bl.ParkedWait = boardWait(l, boardWaited(now, parkOldest))
		}
		p := progress[seat.Space+"/"+id]
		if d := s.directionOf(id); (seat.IsDirection() || !hasSeat) && d != nil && d.Progress != nil {
			p = *d.Progress
		}
		if !hasSeat && bl.Open == 0 && p.At.IsZero() {
			continue
		}
		private := s.privateSupervisor(ctx, seat.Space)
		supervisequeue.BriefProgress(p, &bl, now, loc, private)
		if private {
			bl.ID, bl.SpaceSlug = "", ""
		}
		out = append(out, bl)
	}
	return out
}

func (s *Service) privateSupervisor(ctx context.Context, slug string) bool {
	if slug == "" {
		return false
	}
	track, ok := s.trackEntryOf(ctx, slug)
	return !ok || track.Config.SpacePrivacy
}

func (s *Service) privateSpaceName(ctx context.Context) string {
	return i18n.T(s.lang(ctx), "assistant-supervisors.private")
}

func (s *Service) privateSeats(ctx context.Context, viewer string) map[string]bool {
	seats, err := s.supervisors(ctx).Spaces(ctx)
	if err != nil {
		return nil
	}
	hidden := map[string]bool{}
	for _, seat := range seats {
		if s.privateSupervisor(ctx, seat.Space) {
			hidden[seat.ID] = true
		}
	}
	delete(hidden, viewer)
	return hidden
}
