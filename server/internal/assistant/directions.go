package assistant

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistant/swarmboard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Directions (docs/design/proposals/owner-at-a-glance.md "Stored", #3484): one record per leader conversation, kept in
// the assistant's store as assistant.directions (like assistant.titles), listed by GET /api/v1/assistant/leaders and
// carried on the snapshot's session views (SessionView.Direction; not yet on the apps' session rows: every field there
// costs each list copy, W1 decides).
// Who is a leader is still only assistant.leaders, and which task is whose still supervision.supervisor: a record only
// says which project the direction is filed under, who filed it, since when, and when it ended.
//
// The extensions granted leaders.read are told of each leader once per change (leader.changed): made, retitled, filed
// under another project, ended (it left assistant.leaders; nothing is deleted) or made a leader again. What they were
// last told is kept with the record, so a restart or a replay of the same state tells nothing again.

// directionsSettle is how long a change waits for the rest before the leaders are compared again.
const directionsSettle = time.Second

// directions is the owner of the direction records, the supervision roles beside them and the leaders' reports
// (conversation/direction). It is made at first use, so a Service a test builds as a literal has one.
func (s *Service) directions() *directionowner.Owner {
	if o := s.directionsOwner.Load(); o != nil {
		return o
	}
	s.directionsOwner.CompareAndSwap(nil, directionowner.New(s, time.Now, time.AfterFunc))
	return s.directionsOwner.Load()
}

// projectNames are the knowledge base's names of the projects slugs name, by slug (one missing from the knowledge base
// has none); false when it could not be read. Callers name the few projects they show, the directions' own
// (directionProjects): each is one meta.json, where listing every project read thousands of them every few seconds
// (#21958).
func (s *Service) projectNames(ctx context.Context, slugs ...string) (map[string]string, bool) {
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil {
		return nil, false
	}
	out := make(map[string]string, len(slugs))
	for _, slug := range slugs {
		if _, done := out[slug]; done {
			continue
		}
		if p, ok := kbProjectBySlug(e, slug); ok {
			out[slug] = p.Name
		}
	}
	return out, true
}

// kbProjectBySlug is the knowledge base's project slug, read from its own meta.json (not found among every project's).
func kbProjectBySlug(e *kb.Engine, slug string) (*kb.Project, bool) {
	if slug == "" {
		return nil, false
	}
	p, ok := e.Store.Project(slug)
	if !ok || p.Slug != slug {
		return nil, false
	}
	return p, true
}

// directionsSoon schedules comparing the leaders with what the extensions were told, once the changes of the next
// directionsSettle are in. It is called whenever the snapshot is published (titles, settings and todos all publish),
// so no writer of a leader, a title or a project has to remember it.
func (s *Service) directionsSoon() {
	s.directions().Soon(directionsSettle, func() {
		s.directionsSync(context.Background())
		s.leaderReportsSync(context.Background(), time.Now(), false) // a review just written (leader_reports.go)
	})
}

// directionMachineNow is the computer hosting conversation id, by the settings as they are (directionMachine).
func (s *Service) directionMachineNow(ctx context.Context, id string) string {
	return s.directionMachine(ctx, s.settings(ctx), id)
}

// directionMachine is the authoritative computer hosting conversation id: the main conversation's
// routed machine, the background supervisor's machine, the persisted direction record's machine for a
// conversation-backed direction, else the computer listing id as an assistant conversation, else cfg.MachineID.
func (s *Service) directionMachine(ctx context.Context, cfg Settings, id string) string {
	m, _, _ := s.lookupConversationMachine(ctx, cfg, id, 1)
	return m
}

// activeLeaderMachines returns distinct computers hosting active conversation-backed direction leaders
// (excluding outside directions and the main conversation).
func (s *Service) activeLeaderMachines(ctx context.Context, cfg Settings) []string {
	var raw []string
	for _, id := range cfg.Leaders {
		if id != "" && id != cfg.Main {
			if d := s.directions().Of(id); d == nil || d.Outside == nil {
				raw = append(raw, s.directionMachine(ctx, cfg, id))
			}
		}
	}
	return convpins.DistinctMachines(raw, s.canonical)
}

// assistantMachines returns distinct computers owned by this manager that may host assistant conversations,
// always starting with cfg.MachineID when configured.
func (s *Service) assistantMachines(ctx context.Context, cfg Settings) []string {
	raw := append([]string{cfg.MachineID, cfg.MainMachineID}, s.activeLeaderMachines(ctx, cfg)...)
	if s.devs != nil {
		for _, m := range s.listFleetMachines(false) {
			raw = append(raw, m.ID)
		}
	} else {
		for _, d := range s.devices(ctx) {
			raw = append(raw, d.ID)
		}
	}
	return convpins.DistinctMachines(raw, s.canonical)
}

// leaderEvents tells the extensions granted leaders.read of a leader that changed.
type leaderEvents struct{ s *Service }

func (e leaderEvents) LeaderChanged(ev assistantwire.LeaderChangedEvent) {
	e.s.todoQueue(todoNotice{assistantwire.EventLeaderChanged, ev})
}

// directionsSync compares the leaders with their records and tells the extensions what changed (Owner.Sync).
func (s *Service) directionsSync(ctx context.Context) {
	s.directions().Began()
	if !s.todosLoaded() {
		return // the projects come from the todos: the next publish after they load compares again
	}
	if err := s.repairDirectionLeaders(ctx); err != nil {
		s.logf("reconcile direction leaders: %v", err)
		return
	}
	cfg := s.settings(ctx)
	titles, ok := s.titles.Snapshot()
	if !ok {
		return
	}
	projects := s.leaderProjects()
	pnames, pok := s.projectNames(ctx, s.directions().Projects(ctx, slices.Collect(maps.Values(projects))...)...)
	at := time.Now().UTC()                 // before the lookups below: what the owner edits meanwhile is newer than a record made here
	var events directionowner.LeaderEvents // none: the extensions hear of nothing now, and of all of it later
	if s.todoEventsOn() {
		events = leaderEvents{s}
	}
	var deleted map[string]deletedConversation
	if len(cfg.Leaders) != 0 {
		var err error
		if deleted, err = s.deletedConversationsSnapshot(ctx); err != nil {
			return
		}
	}
	leaderMachines := make(map[string]string, len(cfg.Leaders))
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		host := s.directionMachine(ctx, cfg, id)
		// Routing may fall back to the manager. Never record a deleted location as this
		// direction's host: a later reconciliation would mistake that guess for deletion proof.
		if len(deleted) != 0 && slices.ContainsFunc(s.physicalAliases(host), func(alias string) bool {
			row, ok := lookupRuntimeListID(deleted, alias, id)
			return ok && !row.Hidden
		}) {
			continue
		}
		leaderMachines[id] = host
	}

	changed, relabelled := s.directions().Sync(ctx, at, cfg.Main, cfg.Leaders, leaderMachines, projects, func(id string) string { return titles[id].Title() }, pnames, pok, events)
	if changed || relabelled {
		s.directionTreeSoon()
	}
	if relabelled {
		s.todoRevisionChanged()
	}
	if changed {
		go s.publish(context.WithoutCancel(ctx)) // the snapshot carries the records (SessionView.Direction)
	}
}

// leaderProjects is, for each conversation that supervises tasks, the knowledge-base project most of its tasks are
// filed under (ties: the most recent task's); "" when none is. A direction the hub files itself starts there.
func (s *Service) leaderProjects() map[string]string {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	return convpins.TallyLeaderProjects(func(add func(string, string, time.Time)) {
		for _, t := range s.todos.todos {
			if t.Supervision != nil {
				add(t.Supervision.Supervisor, t.Project, t.CreatedAt)
			}
		}
	})
}

// leaderView is a leader as GET /api/v1/assistant/leaders lists it: what leader.changed says of it, and its record.
type leaderView struct {
	assistantwire.LeaderChangedEvent
	tenureID string // Internal identity of an actual seat. Legacy direction lists leave it empty.
	// External marks a direction with no Persona conversation. MachineID and SessionID together name its optional
	// outside Agent; both are empty for a standalone direction. The direction ID is never that Agent's session ID.
	External  bool   `json:"external,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// Progress: the leader's latest own summary (leader_progress), nil before its first.
	Progress *assistantwire.LeaderProgressSnapshot `json:"progress,omitempty"`
	// Notes: what the owner wrote for the direction (direction_notes.go), NotesAt when (null with no notes: the
	// value a save sends back as notes_at, #11392); the leader and the direction's new Agents are given them.
	Notes            string                         `json:"notes,omitempty"`
	NotesAt          *time.Time                     `json:"notes_at"`
	AutoReviewPolicy assistantwire.AutoReviewPolicy `json:"auto_review_policy,omitempty"`
	By               string                         `json:"by"`
	At               time.Time                      `json:"at"`
	EndedAt          *time.Time                     `json:"ended_at,omitempty"`
}

// directionLeaderView is one direction's read model, shared by creation, progress writes and GET leaders.
func directionLeaderView(id string, d *directionowner.Direction, title string, pnames map[string]string, pok bool, seatID, managerID string) leaderView {
	name := d.ShownName(title, pnames, pok)
	if d.Outside != nil {
		title = name
	}
	v := leaderView{LeaderChangedEvent: assistantwire.LeaderChangedEvent{ID: id, Title: title, Name: name,
		Project: d.Project, Ended: d.EndedAt != nil}, Progress: d.Progress, Notes: d.Notes, NotesAt: d.NotesAt,
		AutoReviewPolicy: d.AutoReviewPolicy, By: d.By, At: d.At, EndedAt: d.EndedAt}
	if seatID != "" {
		v.tenureID = namedClientID("direction-tenure\x00" + managerID + "\x00" + id + "\x00" + seatID)
	}
	if d.Outside != nil {
		v.External, v.MachineID, v.SessionID = true, d.Outside.MachineID, d.Outside.SessionID
	} else if d.MachineID != "" {
		v.MachineID = d.MachineID
	}
	return v
}

// directionRoutes: GET /api/v1/assistant/leaders lists every direction, current leaders first, then ended ones, each as
// leader.changed would tell it now. An extension granted leaders.read reads it once to learn the leaders it was not
// told of (installed after they were made); the events keep it up to date from then on.
func (s *Service) directionRoutes() {
	s.handle("GET /api/v1/assistant/leaders", func(w http.ResponseWriter, r *http.Request) {
		supervisionstore.Leaders(s.supervisors(r.Context()), w, r, s.directionList, s.privateSupervisor)
	})
}

func (s *Service) directionList(ctx context.Context) ([]leaderView, error) {
	titles, ok := s.titles.Snapshot()
	pnames, pok := s.projectNames(ctx, s.directions().Projects(ctx)...)
	cfg := s.settings(ctx)
	terms, rank, err := s.supervisors(ctx).Directions(ctx, cfg.Leaders)
	if err != nil {
		return nil, err
	}
	records, loaded := s.directions().All(ctx)
	if !ok || !loaded {
		return nil, errors.New("the leaders could not be read")
	}
	list := make([]leaderView, 0, len(records))
	if terms == nil {
		for id, d := range records {
			if d.ConversationOnly {
				continue
			}
			list = append(list, directionLeaderView(id, &d, titles[id].Title(), pnames, pok, "", ""))
		}
	} else {
		for id, term := range terms {
			d := records[id]
			d.Name, d.Notes, d.MachineID, d.At, d.EndedAt = term.Name, term.Notes, term.MachineID, term.CreatedAt, term.EndedAt
			d.Outside = (*directionowner.DirectionOutside)(term.Binding)
			list = append(list, directionLeaderView(id, &d, titles[id].Title(), pnames, pok, term.SeatID, s.managerIdentity()))
		}
	}
	supervisionstore.SortLeaders(list, rank, func(v leaderView) (string, bool, time.Time) { return v.ID, v.Ended, v.At })
	return list, nil
}

// todoDirectionPolicy returns the auto-review policy configured on the direction supervising t (or inherit "").
func (s *Service) todoDirectionPolicy(_ context.Context, t Todo) assistantwire.AutoReviewPolicy {
	if t.Supervision == nil {
		return assistantwire.AutoReviewPolicyInherit
	}
	if sup := t.Supervision.Supervisor; sup != "" {
		if d := s.directions().Of(sup); d != nil {
			return d.AutoReviewPolicy
		}
		if s.agentSupervised(t) {
			if lt, _, _ := s.leaderAbove(t); lt.ID != "" {
				if lt.Supervision != nil && lt.Supervision.Supervisor != "" {
					if d := s.directions().Of(lt.Supervision.Supervisor); d != nil {
						return d.AutoReviewPolicy
					}
				} else if d := s.directions().Of(lt.Origin); d != nil {
					return d.AutoReviewPolicy
				}
			}
		}
		return assistantwire.AutoReviewPolicyInherit
	}
	if d := s.directions().Of(t.Origin); d != nil {
		return d.AutoReviewPolicy
	}
	return assistantwire.AutoReviewPolicyInherit
}

// conversationMachine is where conversation sid runs: machine when the app named one, the main conversation's
// machine for the main one, else the computer that lists it as the assistant's, else its persisted direction
// machine when offline, else the assistant's own.
func (s *Service) conversationMachine(ctx context.Context, sid, machine string) string {
	if machine != "" {
		return machine
	}
	return s.conversationMachineWithSettings(ctx, s.settings(ctx), sid)
}

func (s *Service) conversationMachineWithSettings(ctx context.Context, cfg Settings, sid string) string {
	m, _, _ := s.lookupConversationMachine(ctx, cfg, sid, 0)
	return m
}

func (s *Service) lookupConversationMachine(ctx context.Context, cfg Settings, sid string, mode int) (string, bool, error) {
	find := func(strict bool) ([]proto.Session, bool) {
		if s.devs != nil {
			return swarmboard.CollectSessions(s.listFleetMachines(false), func(m fleetMachine) (string, proto.Session, bool, bool) {
				sess, ok := s.devs.Session(m.ID, sid)
				if ok {
					m.ID = s.rootMachine(m.ID, sid) // every id of its computer finds a root
				}
				return m.ID, sess, fleetIsAssistant(m, sess) || sess.LogicalPlaceholder && sess.Assistant, ok
			}, s.isAssistantRow, strict)
		}
		return swarmboard.CollectSessions(append([]Device{{ID: cfg.MachineID}}, s.devices(ctx)...), func(d Device) (string, proto.Session, bool, bool) {
			sess, ok := s.session(ctx, d.ID, sid)
			return d.ID, sess, sess.Assistant, d.ID != "" && ok
		}, s.isAssistantRow, strict)
	}
	logical := func() (string, bool, bool) {
		rows, _, err := s.logicalHistory().LogicalIndex()
		if err != nil {
			return "", false, false
		}
		return swarmboard.FindLogical(rows, sid)
	}
	dirM := func() string {
		if d := s.directions().Of(sid); d != nil && d.EndedAt == nil && d.Outside == nil {
			return d.MachineID
		}
		return ""
	}
	return swarmboard.ResolveMachine(sid, mode, cfg.Main, cfg.mainRouteMachine(), cfg.BackgroundSupervisor, cfg.BackgroundSupervisorMachineID, cfg.MachineID,
		find, func(rows []proto.Session) []proto.Session { return s.dedupeAssistantConversations(cfg, rows) }, logical,
		dirM, func() string { return s.originMachine(ctx, sid) }, func() string { return s.titleMachine(ctx, sid) },
		func(m string) bool { _, ok := s.device(ctx, m); return ok })
}

type swarmBoardHost struct{ s *Service }

func (h swarmBoardHost) ValidConversationID(id string) bool { return validSessionID(id) }
func (h swarmBoardHost) HiddenFromExtension(ctx context.Context, id string) bool {
	return h.s.feedHiddenFromExtension(ctx, id)
}
func (h swarmBoardHost) ResolveSwarmConversationMachine(ctx context.Context, id string) (string, bool, error) {
	return h.s.lookupConversationMachine(ctx, h.s.settings(ctx), id, swarmboard.ResolveStrict)
}
func (h swarmBoardHost) ReadSwarmBoard(ctx context.Context, machineID string, req proto.SwarmRequest) (proto.SwarmBoard, error) {
	var board proto.SwarmBoard
	return board, h.s.call(ctx, machineID, proto.MethodSessionSwarm, req, &board)
}
func (h swarmBoardHost) WriteSwarmJSON(ctx context.Context, w http.ResponseWriter, id string, value any) {
	h.s.writeConversationJSON(ctx, w, id, value)
}
