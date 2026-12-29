//go:build !assistant_shard || assistant_todo

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection/needsyoutest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/proto"
)

// The U8 needs-you contract (spec/fixtures/needs-you/u8/README.md) over the whole Service. The corpus, its replay, the
// expected documents, the assertions and the random properties are in todo/projection/needsyoutest; the counts view's own
// tests are in traytell and fleetcount/fleetcountadapt. What is left here needs the inside of the package:
//
//   - u8Read: the contract compares todoProjectionOf's facts and waits, which no route answers, with the direction tree
//     at the same instant;
//   - the seeds: whether a pending card is held by a supervisor or handed over (Delegating) is decided by the Service's
//     card routing, so a test outside cannot set it. The other seeds go into the same Service's books beside it;
//   - the tests of unexported state: the direction tree's build generation, the counts' write-revision fence and
//     heldOnlySessions.

const u8CasesFile = "../../../spec/fixtures/needs-you/u8/cases.json"

type u8World struct {
	t       *testing.T
	e       *todoEventEnv
	st      *u8StateStore
	now     time.Time
	recent  time.Time
	c       needsyoutest.Case
	state   *needsyoutest.Replay
	kinds   map[string]needsyoutest.Kind
	tasks   map[string]string
	session map[string]string // request id -> session id
	fleet   []needsyoutest.FleetMember
}

// u8StateStore is the in-memory store plus the canonical to-do state reader the projection and direction tree
// consult (statestore.DisplayStates) and the role_pipeline store the cardless pipeline scenarios persist through.
type u8StateStore struct {
	*memStore
	needsyoutest.PipelineStore
	mu     sync.Mutex
	states map[string]db.TodoStateRow
}

func (s *u8StateStore) ListTodoStates(_ context.Context, ids []string) (map[string]db.TodoStateRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]db.TodoStateRow{}
	for _, id := range ids {
		if row, ok := s.states[id]; ok {
			out[id] = row
		}
	}
	return out, nil
}

func (s *u8StateStore) setState(id string, row db.TodoStateRow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states == nil {
		s.states = map[string]db.TodoStateRow{}
	}
	s.states[id] = row
}

func newU8World(t *testing.T, c needsyoutest.Case, state *needsyoutest.Replay) *u8World {
	t.Helper()
	st := &u8StateStore{memStore: &memStore{}}
	e := newTodoEventEnv(t, st)
	if err := e.s.ensureTodosLoaded(context.Background()); err != nil {
		t.Fatal(err)
	}
	setSettings(t, e.s, func(v *Settings) { v.Main = treeMain; on := true; v.CollaborationRoles = &on })
	e.title("conv_lead_a", "Android parity")
	e.title("conv_lead_b", "Push relay")
	e.leaders("conv_lead_a", "conv_lead_b")
	e.syncLeaders()

	now := time.Now().UTC().Truncate(time.Second)
	w := &u8World{
		t: t, e: e, st: st, now: now, recent: now.Add(-5 * time.Minute),
		c: c, state: state,
		kinds: map[string]needsyoutest.Kind{}, tasks: map[string]string{}, session: map[string]string{},
	}
	w.build()
	return w
}

func u8OwnerSupervisor(owner string) (supervisor, direction string) {
	if owner == "d1" {
		return "conv_lead_a", "conv_lead_a"
	}
	return treeMain, treeMain
}

func (w *u8World) seedAsk(taskID string, forBriefing bool) {
	acceptancetest.Put(w.e.s.accept, taskID, acceptance.Ask{Conclusion: true, Outcome: acceptance.OutcomeDecide, Reason: "Choose one", AskedAt: w.recent, ForBriefing: forBriefing})
}

func u8Dismiss(t *testing.T, s *Service, taskID string) {
	t.Helper()
	if _, err := s.changeDecisionDismissal(context.Background(), taskID, currentDecisionReview(todoNow(s, taskID)).ReviewAt, "", false); err != nil {
		t.Fatal(err)
	}
}

func u8Later(t *testing.T, s *Service, taskID string, asked time.Time) {
	t.Helper()
	if _, _, err := s.changeDecisionLater(context.Background(), taskID, assistantwire.TodoDecisionLaterRequest{RoundAt: asked}, false); err != nil {
		t.Fatal(err)
	}
}

// u8SeedCards puts cards in the fleet's pending cards as they are, Delegating included: a card raised through the service
// has it set by the card's routing.
func u8SeedCards(e *todoEventEnv, cards ...proto.Interaction) {
	for _, ix := range cards {
		pendCard(e.s, cardbooktest.Card{Ix: ix})
	}
}

func (w *u8World) build() {
	parentTask := ""
	if w.state.Rollup != "none" {
		parentTask = w.buildTask(w.state.Reqs["r1"], "r1")
	}
	for _, id := range w.state.Order {
		if id == "r1" && parentTask != "" {
			continue
		}
		req := w.state.Reqs[id]
		kind := needsyoutest.Classify(w.c, req)
		w.kinds[id] = kind
		switch kind {
		case needsyoutest.KindBadgeMuted, needsyoutest.KindBadgeHeld:
			sid := "s-" + id
			sess := proto.Session{MachineID: "mac", SessionID: sid, State: proto.StateNeedsYou, StateSince: w.recent, UpdatedAt: w.recent, PendingInteractions: 1}
			ix := proto.Interaction{ID: "ix-" + id, MachineID: "mac", SessionID: sid, Kind: proto.IxPermission, CreatedAt: w.recent}
			if kind == needsyoutest.KindBadgeHeld {
				ix.Kind = proto.IxQuestion
				ix.Delegating = true
			}
			w.session[id] = sid
			w.fleet = append(w.fleet, needsyoutest.FleetMember{Session: sess, Card: ix, Muted: kind == needsyoutest.KindBadgeMuted})
		case needsyoutest.KindPipeline:
			w.buildPipeline(id, req)
		default:
			taskID := w.buildTask(req, id)
			if parentTask != "" && id == "r2" {
				w.e.s.todos.mu.Lock()
				if td := w.e.s.todos.todos[taskID]; td != nil {
					w.e.s.todos.indexTodoLocked(td, false)
					td.PartOf = parentTask
					w.e.s.todos.indexTodoLocked(td, true)
				}
				w.e.s.todos.mu.Unlock()
			}
		}
	}
	for _, m := range w.fleet {
		u8SeedCards(w.e, m.Card)
	}
}

func (w *u8World) buildPipeline(id string, req *needsyoutest.Request) {
	sup, dir := u8OwnerSupervisor(req.Owner)
	title := "Pipeline " + id
	taskID := w.e.task(title, func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = w.recent, w.recent
		td.DirectionID = dir
		td.Supervision = &Supervision{Supervisor: sup, UpdatedAt: w.recent}
	})
	w.tasks[id] = taskID
	// Persist the role_pipeline document the manager's store holds, so both the to-do list and the direction
	// tree hydrate the owner_action_required summary through projectRolePipelines.
	w.st.PutPipeline(taskID, &assistantwire.RolePipeline{
		TodoID: assistantwire.RolePipelineTodoID(taskID), Title: title,
		Stages: []assistantwire.RolePipelineStage{{ID: "stage-1", Role: "@dev", Prompt: "Do the work"}},
		State:  assistantwire.RolePipelineStateNeedsUser, CreatedAt: w.recent, UpdatedAt: w.recent,
	}, w.recent)
}

func (w *u8World) buildTask(req *needsyoutest.Request, id string) string {
	sup, dir := u8OwnerSupervisor(req.Owner)
	title := "Request " + id
	if w.c.Name == "superseded_replacement_suppressed" {
		title = "Release the candidate"
	}
	sid := "s-" + id
	taskID := w.e.task(title, func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = w.recent, w.recent
		td.DirectionID = dir
		td.Supervision = &Supervision{Supervisor: sup, UpdatedAt: w.recent}
		switch {
		case req.QuietTask:
			td.Quiet = true
		}
		switch w.c.Name {
		case "supervised_failed_start_suppressed", "quiet_task_supervisor_routing":
			if req.Phase == "supervisor_held" {
				td.StartError = "Worker failed to boot"
				td.DoneAt = &w.recent
			}
		case "supervised_interruption_handoff_suppressed":
			td.Agents = []TodoAgent{{MachineID: "mac", SessionID: sid, Title: title, LinkedAt: w.recent}}
		case "unsupervised_failed_start_counted":
			if id == "r1" {
				td.Supervision = nil
				td.Origin = treeMain
				td.StartError = "Worker failed to boot"
				td.DoneAt = &w.recent
			}
		case "superseded_replacement_suppressed":
			if id == "r1" {
				td.Supervision = nil
				td.Origin = treeMain
				td.StartError = "Worker failed to boot"
				td.DoneAt = &w.recent
			}
		case "archived_suppressed_not_listed":
			td.Agents = []TodoAgent{{MachineID: "mac", SessionID: sid, Title: title, LinkedAt: w.recent}}
		case "bot_home_listed_and_counted":
			td.Agents = []TodoAgent{{MachineID: "mac", SessionID: sid, Title: title, LinkedAt: w.recent}}
		}
		switch req.Phase {
		case "parked":
			td.Supervision = &Supervision{
				Supervisor: sup, State: reviewParked, UpdatedAt: w.recent,
				Parked:  &Parked{Reason: "Waiting on upstream", Until: w.now.Add(2 * time.Hour), WaitingOn: parkExternalEvent},
				Reviews: []TaskReview{{At: w.recent, Verdict: reviewParked, Reason: "Waiting on upstream"}},
			}
		case "dismissed", "deferred":
			td.Supervision = &Supervision{
				Supervisor: sup, State: reviewNeedsUser, UpdatedAt: w.recent,
				Reviews: []TaskReview{{At: w.recent, Verdict: reviewNeedsUser, Reason: "Pick one"}},
			}
		case "active", "can_wait":
			// A supervisor-raised decision: the conclusion ask is open while the review waits for the owner.
			if req.Phase == "can_wait" || w.c.SeedsAskOnActive(id) {
				td.Supervision = &Supervision{
					Supervisor: sup, State: reviewNeedsUser, UpdatedAt: w.recent,
					Reviews: []TaskReview{{At: w.recent, Verdict: reviewNeedsUser, Reason: "Pick one"}},
				}
			}
		}
	})
	w.tasks[id] = taskID
	w.session[id] = sid
	// Seed the canonical ask state according to the corpus phase.
	switch req.Phase {
	case "active":
		if w.c.SeedsAskOnActive(id) {
			w.seedAsk(taskID, false)
		}
	case "can_wait":
		w.seedAsk(taskID, true)
	case "dismissed":
		u8Dismiss(w.t, w.e.s, taskID)
	case "deferred":
		u8Later(w.t, w.e.s, taskID, w.recent)
	}
	// Agent sessions for interrupted, archived, and bot-home requests.
	switch w.c.Name {
	case "supervised_interruption_handoff_suppressed":
		if id == "r1" {
			w.e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: sid, Title: title, Status: proto.StatusIdle, State: proto.StateIdle,
				StateSince: w.recent, UpdatedAt: w.recent, TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient})
		}
	case "archived_suppressed_not_listed":
		if id == "r1" {
			w.e.f.setSessions("mac", proto.Session{MachineID: "mac", SessionID: sid, Title: title, Status: proto.StatusIdle, State: proto.StateIdle,
				StateSince: w.recent, UpdatedAt: w.recent, TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient, Archived: true})
		}
	case "bot_home_listed_and_counted":
		if id == "r1" {
			sess := proto.Session{MachineID: "mac", SessionID: sid, Title: title, Status: proto.StatusBlocked, State: proto.StateNeedsYou,
				StateSince: w.recent, UpdatedAt: w.recent, PendingInteractions: 1}
			sess.SetBot(&proto.BotRef{ID: "bot-1", Name: "Bot", Home: true})
			ix := proto.Interaction{ID: "ix-" + id, MachineID: "mac", SessionID: sid, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: w.recent}
			w.e.f.setSessions("mac", sess)
			w.fleet = append(w.fleet, needsyoutest.FleetMember{Session: sess, Card: ix})
		}
	}
	// The canonical parked parent surfaces its waiting child on the child's own row (projection.Counts and the tray),
	// while the legacy parent placement would lift the parked parent instead.
	if w.c.Name == "parent_parked_child_action_visible" && id == "r1" {
		w.st.setState(taskID, db.TodoStateRow{State: db.TodoStateRecord{
			Lifecycle: "open", ExecutionState: "waiting_external",
			WaitSource: "pull_request", WaitReference: "example/repo#1", Wake: "manual",
		}})
	}
	return taskID
}

// u8AddTask inserts a task directly into the service's to-do book (no HTTP round trip), as e.task does after
// e.create.
func u8AddTask(t *testing.T, e *todoEventEnv, spec needsyoutest.TaskSpec, now, recent time.Time) string {
	t.Helper()
	title := cmp.Or(spec.Title, "Task "+spec.ID)
	sup, dir := u8OwnerSupervisor(spec.Owner)
	td := &Todo{ID: spec.ID, Title: title, CreatedAt: recent, UpdatedAt: recent, DirectionID: dir, PartOf: spec.PartOf}
	td.Supervision = &Supervision{Supervisor: sup, UpdatedAt: recent}
	needsUser := func() {
		td.Supervision = &Supervision{Supervisor: sup, State: reviewNeedsUser, UpdatedAt: recent,
			Reviews: []TaskReview{{At: recent, Verdict: reviewNeedsUser, Reason: "Pick"}}}
	}
	switch spec.Kind {
	case needsyoutest.TaskActive:
		needsUser()
	case needsyoutest.TaskQuiet:
		td.Quiet = true
		needsUser()
	case needsyoutest.TaskCanWait:
		needsUser()
	case needsyoutest.TaskSupervisedFailed:
		td.StartError = "Worker failed to boot"
		td.DoneAt = &recent
	case needsyoutest.TaskUnsupervisedFailed:
		td.Supervision = nil
		td.Origin = treeMain
		td.StartError = "Worker failed to boot"
		td.DoneAt = &recent
	case needsyoutest.TaskSupervisedInterrupted:
		sid := "s-" + spec.ID
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: sid, Title: title, LinkedAt: recent}}
	case needsyoutest.TaskDismissed:
		needsUser()
	case needsyoutest.TaskDeferred:
		needsUser()
	case needsyoutest.TaskSuperseded:
		td.Supervision = nil
		td.Origin = treeMain
		td.StartError = "Worker failed to boot"
		td.DoneAt = &recent
	case needsyoutest.TaskResolved:
		// no ask
	case needsyoutest.TaskParked:
		td.Supervision = &Supervision{Supervisor: sup, State: reviewParked, UpdatedAt: recent,
			Parked:  &Parked{Reason: "Waiting", Until: now.Add(2 * time.Hour), WaitingOn: parkExternalEvent},
			Reviews: []TaskReview{{At: recent, Verdict: reviewParked, Reason: "Waiting"}}}
	case needsyoutest.TaskHeldCard:
		td.Supervision = &Supervision{Supervisor: sup, UpdatedAt: recent}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-" + spec.ID, Title: title, LinkedAt: recent}}
	}
	e.s.todos.mu.Lock()
	e.s.todos.todos[spec.ID] = td
	e.s.todos.indexTodoLocked(td, true)
	e.s.todos.mu.Unlock()

	// Ask book entries for open owner decisions.
	seedAsk := func(forBriefing bool) {
		acceptancetest.Put(e.s.accept, spec.ID, acceptance.Ask{Conclusion: true, Outcome: acceptance.OutcomeDecide, Reason: "Choose", AskedAt: recent, ForBriefing: forBriefing})
	}
	switch spec.Kind {
	case needsyoutest.TaskActive, needsyoutest.TaskQuiet:
		seedAsk(false)
	case needsyoutest.TaskCanWait:
		seedAsk(true)
	case needsyoutest.TaskDismissed:
		seedAsk(false)
		u8Dismiss(t, e.s, spec.ID)
	case needsyoutest.TaskDeferred:
		seedAsk(false)
		u8Later(t, e.s, spec.ID, recent)
	}
	return spec.ID
}

// u8Read reads the to-do projection and the direction tree at now, the surfaces the contract compares.
func u8Read(e *todoEventEnv, now time.Time) (needsyoutest.Reading, error) {
	ctx := context.Background()
	list, err := e.s.listedTodos(ctx, false)
	if err != nil {
		return needsyoutest.Reading{}, fmt.Errorf("listedTodos: %w", err)
	}
	p := e.s.todoProjectionOf(ctx, list, now)
	if p.err != nil {
		return needsyoutest.Reading{}, fmt.Errorf("todoProjectionOf: %w", p.err)
	}
	r := needsyoutest.Reading{Now: now, Facts: p.facts, Views: p.views, Waits: p.waits, Counts: p.counts()}
	r.Pipelines = needsyoutest.Pipelines(p.facts, func(i int) *assistantwire.RolePipelineSummary { return p.tasks[i].summary.RolePipeline })
	for _, d := range e.s.directionTree(ctx, now).Directions {
		g := needsyoutest.TreeGroup{ID: d.ID, NeedsYou: d.Counts.NeedsYou}
		for _, tk := range d.Tasks {
			g.Tasks = append(g.Tasks, needsyoutest.TreeTask{ID: tk.ID, State: tk.State})
		}
		r.Tree = append(r.Tree, g)
	}
	return r, nil
}

// u8Server is the contract's server: the whole Service, seeded with case c as its events left it.
func u8Server(t *testing.T, c needsyoutest.Case, state *needsyoutest.Replay) needsyoutest.Reading {
	t.Helper()
	w := newU8World(t, c, state)
	r, err := u8Read(w.e, w.now)
	if err != nil {
		t.Fatalf("%s: %v", c.Name, err)
	}
	r.Recent, r.Kinds, r.Tasks, r.Sessions, r.Fleet = w.recent, w.kinds, w.tasks, w.session, w.fleet
	return r
}

// TestU8ServerContractAllScenarios drives every one of the 24 shared U8 scenarios through the real server
// production functions and asserts the corpus expectation directly (the corpus carries no server known_differences).
func TestU8ServerContractAllScenarios(t *testing.T) {
	needsyoutest.ServerContract(t, u8CasesFile, u8Server)
}

// TestU8ServerHasNoKnownDifferences asserts the corpus carries no server known differences and that the three
// previously pinned server drifts now match the corpus target through the real server paths.
func TestU8ServerHasNoKnownDifferences(t *testing.T) {
	needsyoutest.HasNoKnownDifferences(t, u8CasesFile, u8Server)
}

// TestU8ClientOnlyCorpusServerSide asserts the server-side portion of the client-only U8 scenarios without t.Skip.
func TestU8ClientOnlyCorpusServerSide(t *testing.T) {
	needsyoutest.ClientOnlyCases(t, u8CasesFile, u8Server)
}

// TestU8RapidDirectionTreeAndProjectionConservation holds the to-do projection and the legacy direction tree to the
// needs-you properties over random task sets.
func TestU8RapidDirectionTreeAndProjectionConservation(t *testing.T) {
	needsyoutest.Conservation(t, func(t *testing.T, tasks needsyoutest.Tasks) (needsyoutest.Reading, error) {
		e := treeEnv(t)
		for _, spec := range tasks.Specs {
			u8AddTask(t, e, spec, tasks.Now, tasks.Recent)
		}
		if len(tasks.Sessions) > 0 {
			e.f.setSessions("mac", tasks.Sessions...)
		}
		u8SeedCards(e, tasks.Cards...)
		return u8Read(e, tasks.Now)
	})
}

// TestU8DirectionTreeGenerationFencing exercises the direction tree's build-generation fence over a stale generation. The
// counts view's fence is TestU8CountsViewGenerationFencing, in traytell.
func TestU8DirectionTreeGenerationFencing(t *testing.T) {
	// Direction tree build-generation fence: an invalidation advances the tree generation and drops the cached build;
	// the next read rebuilds at the new generation and reflects the new state.
	e := treeEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-5 * time.Minute)
	first := e.task("First request", func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = recent, recent
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
	})
	acceptancetest.Put(e.s.accept, first, acceptance.Ask{Outcome: acceptance.OutcomeDecide, Reason: "Choose one", AskedAt: recent})
	res := e.s.directionTreeRead(ctx)
	if res == nil {
		t.Fatal("direction tree read returned nil")
	}
	if cached := e.s.directionTreeCached(ctx); cached == nil || cached != res {
		t.Fatal("direction tree build was not cached at its generation")
	}
	oldGen := res.gen
	oldDigest := res.digest
	// A second active request invalidates the tree generation.
	second := e.task("Second request", func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = recent, recent
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
	})
	acceptancetest.Put(e.s.accept, second, acceptance.Ask{Outcome: acceptance.OutcomeDecide, Reason: "Choose one", AskedAt: recent})
	e.s.directionTreeSoon()
	if e.s.dtree.gen <= oldGen {
		t.Fatalf("direction tree generation did not advance: %d <= %d", e.s.dtree.gen, oldGen)
	}
	if cached := e.s.directionTreeCached(ctx); cached != nil && cached.gen != e.s.dtree.gen {
		t.Fatalf("stale direction tree build (gen %d) served after invalidation to gen %d", cached.gen, e.s.dtree.gen)
	}
	fresh := e.s.directionTreeRead(ctx)
	if fresh == nil || fresh.gen == oldGen || fresh.digest == oldDigest {
		t.Fatalf("direction tree read after invalidation: %+v, want a fresh build (old gen %d digest %x)", fresh, oldGen, oldDigest)
	}
	var tree directionTree
	if err := json.Unmarshal(fresh.legacy, &tree); err != nil {
		t.Fatal(err)
	}
	needs := 0
	for _, d := range tree.Directions {
		needs += d.Counts.NeedsYou
	}
	if needs != 2 {
		t.Errorf("fresh direction tree needs_you total = %d, want 2", needs)
	}
}

// TestU8ServiceCountsWriteFence drives Service.todosCountedWith directly to prove the revision-write fence at
// counts_view.go:165: a snapshot computed at an older to-do write revision never overwrites the counts kept from a
// newer revision, a stale generation is refused at the current revision, and a fresh generation and revision is
// accepted.
func TestU8ServiceCountsWriteFence(t *testing.T) {
	s := newFleetTestNoStore(t).s
	now := time.Now().UTC().Truncate(time.Second)
	gen := s.viewBook.Gen()
	writes := s.revision.Writes()
	s.todosCountedWith(gen, writes, assistantwire.TodoCounts{NeedsYou: 2}, todoProjection{}, nil, now)
	kept, ok := u8Kept(s.fleet.live.counts.todos.kept())
	if !ok || kept.NeedsYou != 2 {
		t.Fatalf("kept after first count = %+v (%v), want NeedsYou=2", kept, ok)
	}
	// A newer to-do write advances the revision; a snapshot read at the old revision must not overwrite the kept
	// counts even though its generation is higher.
	s.revision.Changed()
	newerWrites := s.revision.Writes()
	s.todosCountedWith(gen+1, writes, assistantwire.TodoCounts{NeedsYou: 9}, todoProjection{}, nil, now)
	kept, ok = u8Kept(s.fleet.live.counts.todos.kept())
	if !ok || kept.NeedsYou != 2 {
		t.Fatalf("stale write revision overwrote newer counts: kept=%+v (%v), want NeedsYou=2", kept, ok)
	}
	// The current revision and a newer generation is accepted.
	s.todosCountedWith(gen+1, newerWrites, assistantwire.TodoCounts{NeedsYou: 3}, todoProjection{}, nil, now)
	kept, ok = u8Kept(s.fleet.live.counts.todos.kept())
	if !ok || kept.NeedsYou != 3 {
		t.Fatalf("fresh write revision was rejected: kept=%+v (%v), want NeedsYou=3", kept, ok)
	}
	// The same fence refuses a stale generation even at the current revision.
	s.todosCountedWith(gen, newerWrites, assistantwire.TodoCounts{NeedsYou: 8}, todoProjection{}, nil, now)
	kept, ok = u8Kept(s.fleet.live.counts.todos.kept())
	if !ok || kept.NeedsYou != 3 {
		t.Fatalf("stale generation overwrote newer counts: kept=%+v (%v), want NeedsYou=3", kept, ok)
	}
}

// TestU8HeldOnlySessionProjectsAsWorking verifies a session whose only pending cards are held by its supervisor
// (or by Persona) is projected as working, not needs_you, across the to-do projection, Core TaskSummary and the
// direction tree (agent and task states).
func TestU8HeldOnlySessionProjectsAsWorking(t *testing.T) {
	e := treeEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-5 * time.Minute)
	sess := proto.Session{MachineID: "mac", SessionID: "s-held-only", Title: "Held worker", Status: proto.StatusBlocked,
		State: proto.StateNeedsYou, StateSince: recent, UpdatedAt: recent, PendingInteractions: 1}
	e.f.setSessions("mac", sess)
	pendCard(e.s, cardbooktest.Card{Ix: proto.Interaction{
		ID: "ix-held-only", MachineID: "mac", SessionID: "s-held-only", Kind: proto.IxPermission, ToolName: "Bash",
		Delegating: true, CreatedAt: recent, ExpiresAt: now.Add(time.Hour),
	}})
	id := e.task("Supervisor-held work", func(td *Todo) {
		td.CreatedAt, td.UpdatedAt = recent, recent
		td.DirectionID = "conv_lead_a"
		td.Supervision = &Supervision{Supervisor: "conv_lead_a", UpdatedAt: recent}
		td.Agents = []TodoAgent{{MachineID: "mac", SessionID: "s-held-only", Title: "Held worker", LinkedAt: recent}}
	})
	held := e.s.heldOnlySessions()
	if !held[[2]string{"mac", "s-held-only"}] {
		t.Fatalf("heldOnlySessions = %v, want mac/s-held-only held", held)
	}
	list, err := e.s.listedTodos(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	p := e.s.todoProjectionOf(ctx, list, now)
	if p.err != nil {
		t.Fatal(p.err)
	}
	idx := -1
	for i := range p.facts {
		if p.facts[i].ID == id {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("held-only task missing from projection")
	}
	view := p.views[idx]
	if view.Phase != assistantwire.TodoPhaseWorking || view.Section != assistantwire.TodoListSectionWorking || view.Reason != assistantwire.TodoReasonPersonaWorking {
		t.Errorf("held-only view = %s/%s/%s, want working/working/persona_working", view.Phase, view.Section, view.Reason)
	}
	if counts := p.counts(); counts.NeedsYou != 0 || counts.InProgress != 1 {
		t.Errorf("held-only counts = %+v, want NeedsYou=0 InProgress=1", counts)
	}
	core := taskview.SummaryAt(assistantwire.TaskManagerID("assistant"), &p.facts[idx], view, p.waits[idx], false, now)
	if core.Phase != assistantwire.CoreTaskPhaseWorking {
		t.Errorf("held-only Core phase = %s, want working", core.Phase)
	}
	tree := e.s.directionTree(ctx, now)
	var taskState, agentState string
	for _, d := range tree.Directions {
		for _, tk := range d.Tasks {
			if tk.ID == id {
				taskState = tk.State
				if len(tk.Agents) > 0 {
					agentState = tk.Agents[0].State
				}
			}
		}
	}
	if taskState != treeWorking || agentState != proto.StateWorking {
		t.Errorf("held-only direction tree task=%q agent=%q, want working/working", taskState, agentState)
	}
	for _, d := range tree.Directions {
		if d.Counts.NeedsYou != 0 {
			t.Errorf("direction %s needs_you = %d, want 0 for held-only", d.ID, d.Counts.NeedsYou)
		}
	}
	// A supervisor-held card and a handed-over (delegating=false) card on the same session: the owner card wins.
	handed, _ := e.s.fleet.cards.View("ix-held-only")
	if !e.s.fleet.cards.Undelegate(handed.Ix()) {
		t.Fatal("the held card could not be handed over")
	}
	if held := e.s.heldOnlySessions(); held[[2]string{"mac", "s-held-only"}] {
		t.Error("handed-over card must leave the held-only set")
	}
}

func u8Kept(o opt.Option[assistantwire.TodoCounts]) (assistantwire.TodoCounts, bool) {
	var out assistantwire.TodoCounts
	ok := false
	o.Match(func(v assistantwire.TodoCounts) { out, ok = v, true }, func() {})
	return out, ok
}
