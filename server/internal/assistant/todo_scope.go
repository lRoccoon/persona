package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/task/supervisionpolicy"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// What an extension's token (todos.read, todos.write) is shown of the to-dos (#10941, docs/extensions/extensions.md
// "Never shown to extensions"): nothing of one whose history may hold the words of a space hidden from extensions, as
// of a chat of the space. One rule (todosHidden) decides every way a to-do leaves the manager for an extension: GET
// /api/v1/todos leaves it out (extensionRows), every route of one to-do (/api/v1/todos/{id}…) answers 404 as for a
// to-do that does not exist, a write as a read (todoScoped), and neither todo.changed nor todo.decision is sent of it
// (todoChangedFlush, todoDecisionVerdict); one whose verdict cannot be told yet (todoUntold) waits for it instead: its
// events wait, its routes answer 503 to be tried again and the list leaves it out marked partial, so an extension that
// mirrors the to-dos does not take it for one deleted (#12216); a store that cannot tell answers 503. A to-do is
// hidden with any of its steps, whose asks and line its row's view carries, and with any to-do on its brief, whose log
// and lineage its row carries, so every row an extension is shown is a device's but for what forExtension leaves out; the list's counts are
// a device's. Nor can an extension take a run in the space, or one off a to-do it is not shown, onto one of its own
// (todoTakeRefused), and what told a to-do's history stays: a link keeps a directory in the space
// (writeTodoAgentLink), and a space's unlink, move or void releases such a link rather than delete it, in the same
// write (spaceLinksOf).

// feedConversationStore reads the conversations of every to-do's history in one query (db.FeedConversations).
type feedConversationStore interface {
	FeedConversations(ctx context.Context, refs, kinds []string) (map[string][]string, error)
}

// The database tells it: a store that is it but lacked it would hide every to-do from an extension.
var _ feedConversationStore = (*db.DB)(nil)

var errNoFeedConversations = errors.New("this store cannot tell the conversations of a to-do's history")

// todoNoticeTimeout bounds the reads that decide whether events are told (todoChangedFlush, todoDecisionVerdict).
const todoNoticeTimeout = 10 * time.Second

// todoTakeRetrySeconds is the Retry-After of an extension's take of a run its computer does not list yet: a computer
// lists a session it just started within a few seconds.
const todoTakeRetrySeconds = 2

// todoTakeOfflineRetrySeconds is the Retry-After of an extension's take of a run on a computer that is off now.
const todoTakeOfflineRetrySeconds = 60

// todoEvidence is what of one to-do todosHidden decides by, copied under the to-dos' lock.
type todoEvidence struct {
	conversations []string    // its origin and its supervisor
	links         []TodoAgent // every run it ever had: released, dismissed and done included
	open          bool        // its view reads its active runs (todoFactsOf): it is open, or its start failed
}

func evidenceOf(t *Todo) *todoEvidence {
	e := &todoEvidence{conversations: []string{t.Origin}, links: slices.Clone(t.Agents), open: t.DoneAt == nil || t.StartError != ""}
	if t.Supervision != nil {
		e.conversations = append(e.conversations, t.Supervision.Supervisor)
	}
	if t.Brief != nil {
		e.conversations = append(e.conversations, briefs.ConversationsOf(t.Brief.BriefRecord, t.Brief.Log)...)
		e.conversations = append(e.conversations, t.Brief.HistoryConversations()...)
	}
	return e
}

func mergeEvidence(dst *todoEvidence, t *Todo) {
	if dst == nil || t == nil {
		return
	}
	src := evidenceOf(t)
	dst.conversations = append(dst.conversations, src.conversations...)
	dst.links = append(dst.links, src.links...)
	dst.open = dst.open || src.open
}

// todoVerdict is whether an extension's token is shown a to-do (todoVerdicts).
type todoVerdict uint8

const (
	// todoShown: nothing of its history is in a space hidden from extensions.
	todoShown todoVerdict = iota
	// todoUntold: nothing says its history is in the space, but a conversation or a run of it cannot be told now (not
	// listed, never noted, unreadable). An extension is not shown it, and what would tell it of the to-do waits for
	// the verdict to be told (todoChangedFlush, todoSendEvents), its task's outcome line too (outcomeLog); a
	// conversation never noted is listed again for it to be (spaceBackfillWant).
	todoUntold
	// todoHidden: its history holds, or may hold, the space's words for good (a conversation or a run of the space, a
	// step or a to-do on its brief that does), or it is no longer kept to be told.
	todoHidden
)

// todosHidden are those of to-dos ids an extension's token is not shown, by id (other to-dos it had to decide too):
// todoVerdicts' that are not todoShown.
func (s *Service) todosHidden(ctx context.Context, ids []string, read map[[2]string]proto.Session) map[string]bool {
	v := s.todoVerdicts(ctx, ids, nil, read)
	hidden := make(map[string]bool, len(v))
	for id, verdict := range v {
		hidden[id] = verdict != todoShown
	}
	return hidden
}

// todoVerdicts are whether an extension's token is shown each of to-dos ids, by id (other to-dos it had to decide
// too), with gone the to-dos no longer kept as they last were (a deletion's todo.changed, a closed task's outcome). A
// to-do's own history may hold a space's words when a conversation it came from or was written in is of a space
// hidden from extensions (its origin, its supervisor, those of the feed's items about it, todoFeedConversations), or one
// of the runs it ever had works there, its link released, dismissed (which the apps' row leaves out) or done included;
// and a to-do is hidden with any of its steps and any to-do on its brief (above). It is decided from the to-dos as the
// manager keeps them, never only from what is live now, and it fails closed as /interactions/history does
// (extensionHiddenCards): a conversation whose space cannot be told (conversationSpaces: not listed, never noted, no
// deletion record), a history whose conversations cannot be read, or a run whose link keeps no directory and whose
// session cannot be read, makes it todoUntold, and a to-do asked about that is no longer kept todoHidden. read are
// sessions already read of the active runs of the open to-dos (todoFactsOf: a list's view), by computer and id; the
// others its views would read are read in one call a computer, so the verdict is the same whichever route asks, and
// the conversations are told at once.
func (s *Service) todoVerdicts(ctx context.Context, ids []string, gone map[string]Todo, read map[[2]string]proto.Session) map[string]todoVerdict {
	v, _ := s.todoVerdictsRead(ctx, ids, gone, read)
	return v
}

// todoVerdictsRead is todoVerdicts, and the error when the store could not tell the conversations of the to-dos'
// history (todoFeedConversations): a store-wide failure, which leaves every to-do it would have read on todoUntold
// rather than one to-do's (#12216).
func (s *Service) todoVerdictsRead(ctx context.Context, ids []string, gone map[string]Todo, read map[[2]string]proto.Session) (map[string]todoVerdict, error) {
	v, err := s.todoVerdictsReadFor(ctx, ids, gone, read, func(p sceneuse.TrackPolicy) bool { return p.HidesFromExtensions() })
	judge(ctx, ids, v)
	return v, err
}

// judge keeps the verdicts on ids for the answer to ctx's request (extensionNames).
func judge(ctx context.Context, ids []string, verdicts map[string]todoVerdict) {
	for _, id := range ids {
		if v, decided := verdicts[id]; decided {
			taskview.Judge(ctx, id, v == todoShown)
		}
	}
}

// todoVerdictsFor is todoVerdicts parameterized by the track-policy predicate blocked (HideFromExtensions for extension
// visibility; HideFromExtensions || NoKBWrite for shared knowledge-base writes).
func (s *Service) todoVerdictsFor(ctx context.Context, ids []string, gone map[string]Todo, read map[[2]string]proto.Session, blocked func(sceneuse.TrackPolicy) bool) map[string]todoVerdict {
	v, _ := s.todoVerdictsReadFor(ctx, ids, gone, read, blocked)
	return v
}

// todoVerdictsReadFor is todoVerdictsFor, and the error when the store could not tell the conversations of the
// to-dos' history (todoVerdictsRead).
func (s *Service) todoVerdictsReadFor(ctx context.Context, ids []string, gone map[string]Todo, read map[[2]string]proto.Session, blocked func(sceneuse.TrackPolicy) bool) (map[string]todoVerdict, error) {
	return s.todoVerdictsWithCopies(ctx, ids, gone, nil, read, blocked)
}

func (s *Service) todoVerdictsWithCopies(ctx context.Context, ids []string, gone, copied map[string]Todo, read map[[2]string]proto.Session, blocked func(sceneuse.TrackPolicy) bool) (map[string]todoVerdict, error) {
	asked := make(map[string]bool, len(ids))
	for _, id := range ids {
		asked[id] = true
	}
	ev, kin := s.todoEvidenceNow(ids, gone, copied)
	decided := make([]string, 0, len(ev))
	for id := range ev {
		decided = append(decided, id)
	}
	slices.Sort(decided)

	// own: what each to-do's own history says, one for every to-do decided (a caller tells one decided from one it
	// did not ask about). A brief's to-do since deleted says nothing; one asked about is hidden.
	own := make(map[string]todoVerdict, len(ev))
	raise := func(id string, v todoVerdict) { own[id] = max(own[id], v) }
	for _, id := range decided {
		own[id] = todoShown
		e := ev[id]
		if e == nil {
			if asked[id] {
				own[id] = todoHidden
			}
			continue
		}
		// Where a run started, as its link keeps it, is its space for good.
		if slices.ContainsFunc(e.links, func(a TodoAgent) bool {
			c, seen := read[[2]string{a.MachineID, a.SessionID}]
			return blocked(s.trackPolicy(ctx, identity.SpaceAt(a.Cwd))) ||
				seen && blocked(s.trackPolicy(ctx, runSpace(c)))
		}) {
			own[id] = todoHidden
		}
	}
	// open are the to-dos nothing has hidden yet: those that are only untold are read on, for what would hide them.
	open := func() []string {
		return slices.DeleteFunc(slices.Clone(decided), func(id string) bool { return ev[id] == nil || own[id] == todoHidden })
	}
	// Then the conversations they came from and those of their history.
	var storeErr error
	if todos := open(); len(todos) > 0 {
		feed, err := s.todoFeedConversations(ctx, todos)
		if err != nil {
			s.logf("todos: the conversations of their history: %v", err)
			storeErr = err
		}
		var conversations []string
		for _, id := range todos {
			conversations = append(conversations, ev[id].conversations...)
			conversations = append(conversations, feed[id]...)
		}
		bad := s.unshownConversationsFor(ctx, conversations, blocked)
		var untold []string
		for c, hidden := range bad {
			if !hidden {
				untold = append(untold, c)
			}
		}
		slices.Sort(untold)
		s.spaceBackfillWant(untold) // for their computers to list them, so they are noted (conversation_space_backfill.go)
		for _, id := range todos {
			if err != nil {
				raise(id, todoUntold)
			}
			for _, c := range append(slices.Clone(ev[id].conversations), feed[id]...) {
				if hidden, unshown := bad[c]; hidden {
					raise(id, todoHidden)
				} else if unshown {
					raise(id, todoUntold)
				}
			}
		}
	}
	// Last their runs, each computer asked once: the active runs of the open ones the read did not read, and every run
	// whose link keeps no directory. One whose link keeps a directory outside the space is told by it when its computer
	// does not list it; one that keeps none cannot be told then.
	todos, want := open(), map[string]map[string]bool{}
	for _, id := range todos {
		for _, a := range ev[id].links {
			if _, seen := read[[2]string{a.MachineID, a.SessionID}]; !seen && (a.Cwd == "" || ev[id].open && a.active()) {
				if want[a.MachineID] == nil {
					want[a.MachineID] = map[string]bool{}
				}
				want[a.MachineID][a.SessionID] = true
			}
		}
	}
	listed := map[[2]string]proto.Session{}
	for machine, sids := range want {
		list, err := s.todoRunSessions(ctx, machine, sids)
		if err != nil {
			continue
		}
		for _, c := range list {
			if sids[c.SessionID] {
				listed[[2]string{machine, c.SessionID}] = c
			}
		}
	}
	for _, id := range todos {
		for _, a := range ev[id].links {
			run := [2]string{a.MachineID, a.SessionID}
			if _, seen := read[run]; seen {
				continue // told above
			}
			switch c, ok := listed[run]; {
			case ok && blocked(s.trackPolicy(ctx, runSpace(c))):
				raise(id, todoHidden)
			case !ok && a.Cwd == "":
				raise(id, todoUntold)
			}
		}
	}

	// A to-do is hidden with its steps and the to-dos on its brief, as each of them is.
	return fleetinventory.WithKin(decided, own, kin), storeErr
}

// todoEvidenceNow is the evidence of the to-dos to decide: ids, and to each its steps and the to-dos on its brief (kin), until
// none is new. nil is one not kept.
func (s *Service) todoEvidenceNow(ids []string, gone, copied map[string]Todo) (ev map[string]*todoEvidence, kin func(id string, each func(string))) {
	links := s.briefLinksWith(gone)
	var steps map[string][]string // by the to-do they are steps of
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	steps = fleetinventory.Steps(s.todos.todos, gone, func(t *Todo) string { return t.PartOf }, func(t Todo) string { return t.PartOf })
	return records.Evidence(ids, s.todos.todos, gone, copied, steps, links.Of(), links.On(), links.Convs(), evidenceOf, mergeEvidence,
		func(e *todoEvidence, refs []string) { e.conversations = append(e.conversations, refs...) })
}

// toldHost is what the book of the to-dos extensions may be told of by name on sessions and cards asks (fleetinventory.ToldBook).
type toldHost struct{ s *Service }

func (h toldHost) Evidence(ids []string, e *fleetinventory.ToldEvidence) {
	ev, kin := h.s.todoEvidenceNow(ids, nil, nil)
	for id, t := range ev {
		if t == nil {
			continue
		}
		e.Todo(id, t.open, t.conversations, kin)
		for _, a := range t.links {
			e.Run(id, h.s.canonical(a.MachineID), a.SessionID, identity.SpaceAt(a.Cwd), a.Cwd != "", a.active())
		}
	}
}

func (h toldHost) Dirs(sessions map[string]bool) (map[string][]string, error) {
	runs, err := h.s.sessionRunsOf(h.Context(), sessions)
	return runs.Spaces(), err
}

func (h toldHost) History(ctx context.Context, ids []string) (map[string][]string, error) {
	return h.s.todoFeedConversations(ctx, ids)
}

func (h toldHost) Judge(ctx context.Context, ids []string) map[string]bool {
	return fleetinventory.Shown(ids, h.s.todoVerdicts(ctx, ids, nil, nil), todoShown, todoUntold)
}

func (h toldHost) ShownSpaces(ctx context.Context) (map[string]bool, bool) {
	shown := fleetinventory.ShownSpaces(h.s.tracks(ctx), func(e trackEntry) (string, bool) { return e.Slug, !e.policy().HidesFromExtensions() })
	r := &h.s.trackReg
	r.mu.Lock()
	defer r.mu.Unlock()
	return shown, r.list != nil // it keeps none when the store cannot be read
}

func (h toldHost) Cards(machine string) []string {
	var cards []proto.Interaction
	for _, v := range h.s.fleet.cards.ViewsOn(machine) {
		cards = append(cards, v.Ix())
	}
	return fleetinventory.CardTodos(cards, h.s.sessionRuns)
}

func (h toldHost) Retell(machine string) {
	f := &h.s.fleet
	f.sentMu.Lock()
	whole := f.sent.TellAgain(machine, f.told.Again(h, machine), h.s.hello(h.Context()).TodosTold, h.s.hub.Tell)
	f.sentMu.Unlock()
	if whole {
		h.s.publishSessions(machine)
	}
}

func (h toldHost) Context() context.Context { return h.s.runCtx() }

func (h toldHost) Later(d time.Duration, f func()) { h.s.tevents.later(d, f) }

// unshownConversations are those of conversations (a to-do's origin, supervisor or history; "" the assistant's own)
// that are of a space hidden from extensions (true) or whose space cannot be told (false), as conversationSpaces tells
// them all at once; those of the assistant's own space are left out.
func (s *Service) unshownConversations(ctx context.Context, conversations []string) map[string]bool {
	return s.unshownConversationsFor(ctx, conversations, func(p sceneuse.TrackPolicy) bool { return p.HidesFromExtensions() })
}

func (s *Service) unshownConversationsFor(ctx context.Context, conversations []string, blocked func(sceneuse.TrackPolicy) bool) map[string]bool {
	out := map[string]bool{}
	for c, t := range s.conversationSpaces(ctx, conversations) {
		spaces := t.spaces
		if spaces == nil {
			spaces = []string{t.space}
		}
		if !t.known || slices.ContainsFunc(spaces, func(sp string) bool { return blocked(s.trackPolicy(ctx, sp)) }) {
			out[c] = t.known
		}
	}
	return out
}

// todoFeedConversations are the conversations the feed's items about each of to-dos ids were written in, by to-do
// (every item of the kinds the timeline reads, not only the newest todoTimelineFeedCap): from the store in one query,
// else from memory. An error when the store cannot tell.
func (s *Service) todoFeedConversations(ctx context.Context, ids []string) (map[string][]string, error) {
	kinds := timelinewire.FeedKinds()
	if st := s.store(); st != nil {
		fc, ok := st.(feedConversationStore)
		if !ok {
			return nil, errNoFeedConversations
		}
		return fc.FeedConversations(ctx, ids, kinds)
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return feedwindow.ConversationsAbout(s.tasks.feed, ids, kinds), nil
}

// extensionRows are the rows of list (GET /api/v1/todos, p its projection) an extension's token is shown: those of
// the to-dos todoVerdicts shows, each as a device reads it, and partial when one it cannot be told about yet
// (todoUntold) is left out, so a mirror keeps its copy (#12216). An error when the store cannot tell the to-dos'
// history and that left one out: the list answers 503 rather than drop it. The views' sessions are not read again.
func (s *Service) extensionRows(ctx context.Context, list []listedTodo, p todoProjection) (rows []listedTodo, partial bool, err error) {
	read := map[[2]string]proto.Session{}
	for _, f := range p.facts {
		for _, c := range f.Sessions {
			read[[2]string{c.MachineID, c.SessionID}] = c
		}
	}
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].ID
	}
	if p.historicalEvidence == nil {
		p.historicalEvidence = historicalRows(list)
	}
	verdicts, storeErr := s.todoVerdictsRead(ctx, ids, p.historicalEvidence, read)
	out := make([]listedTodo, 0, len(list))
	for _, t := range list {
		switch v, decided := verdicts[t.ID]; {
		case !decided || v == todoHidden:
		case v == todoUntold:
			partial = true
		default:
			out = append(out, t.forExtension())
		}
	}
	if partial && storeErr != nil {
		return nil, false, storeErr
	}
	return out, partial, nil
}

// forExtension is row t as an extension's token is shown it: without the owner's deferral and direction topology. What it
// names of other to-dos is left out of the finished answer (serveTold).
func (t listedTodo) forExtension() listedTodo {
	t.DecisionLater, t.EffectiveDirectionID, t.EffectiveDirectionName = nil, "", ""
	if t.Ask != nil {
		ask := *t.Ask            // copy: Ask is a pointer into the shared read snapshot
		ask.AskConversation = "" // web-only home hint; extensions keep the ask itself, not the owner's session id
		t.Ask = &ask
	}
	return t
}

// serveTold serves r with next. An answer to an extension's token, and a chat's feed to a read-only device, names no to-do
// the reader is not shown (routes.Unnamed). The files the owner keeps are read as they are: a reader writes them back.
func (s *Service) serveTold(w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
	path, role := strings.TrimPrefix(r.URL.Path, "/api/v1/"), r.Header.Get(RoleHeader)
	r = s.extensionReaderRequest(r)
	if role != roleExtension && (role != "readonly" || !strings.HasSuffix(path, "/feed")) ||
		strings.HasPrefix(path, "kb") || strings.HasPrefix(path, "assistant/tracks/") {
		next(w, r)
		return
	}
	routes.Unnamed(w, r, next, func(ctx context.Context, subject, tokens []string) taskview.Names {
		names := s.extensionNames(ctx, subject, tokens)
		if strings.HasPrefix(path, "inbox") {
			return names.Quoting()
		}
		return names
	})
}

// toldEvent is params, those of an event about a to-do extensions are shown, without the name of one they are not.
func (s *Service) toldEvent(params any) any {
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	defer cancel()
	return taskview.Told(params, func(tokens []string) taskview.Names { return s.extensionNames(ctx, nil, tokens) })
}

// extensionNames are the Names of an extension's token for an answer about the to-dos subject, whose words tokens may
// be ids of to-dos.
func (s *Service) extensionNames(ctx context.Context, subject, tokens []string) taskview.Names {
	_ = s.ensureTodosLoaded(ctx) // when they cannot be read, none is known to be shown
	return taskview.NamesFor(ctx, subject, tokens, func(id string) (title string, record any, kept bool) {
		t, kept := s.todoNow(id)
		return t.Title, t, kept || s.todos.deleted.Untold(id)
	}, func(ids []string) map[string]bool { return s.todosHidden(ctx, ids, nil) }, i18n.T(s.lang(ctx), "assistant-tasks.linked_task"))
}

// todoRefusal and taskRefusal answer an extension's request about a to-do it is not shown, or not told about yet.
func todoRefusal() routes.Refusal {
	return routes.NewRefusal("todo_not_found", i18n.Err("assistant-todos.not_found"), errTodosUnavailable)
}

func taskRefusal() routes.Refusal {
	return routes.NewRefusal(assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"), errTodosUnavailable)
}

// extensionTodoAllowed judges to-do id (including copied, if already copied for a response) for an extension caller,
// writing the refusal (404 todo_not_found, 503 todo_not_told_yet, or 503 store error) when it is not todoShown.
func (s *Service) extensionTodoAllowed(ctx context.Context, w http.ResponseWriter, id string, copied *Todo, read map[[2]string]proto.Session) bool {
	v, decided, storeErr := s.extensionTodoVerdict(ctx, id, copied, read)
	return !todoRefusal().Refuse(w, !decided || v == todoHidden, v == todoUntold, storeErr)
}

func (s *Service) extensionTodoVerdict(ctx context.Context, id string, copied *Todo, read map[[2]string]proto.Session) (todoVerdict, bool, error) {
	var copies map[string]Todo
	if copied != nil {
		copies = map[string]Todo{id: *copied}
	}
	verdicts, storeErr := s.todoVerdictsWithCopies(ctx, []string{id}, nil, copies, read, func(p sceneuse.TrackPolicy) bool { return p.HidesFromExtensions() })
	judge(ctx, []string{id}, verdicts)
	v, decided := verdicts[id]
	return v, decided, storeErr
}

// todoScoped is route fn of one to-do (/api/v1/todos/{id}…) as an extension's token reaches it: a to-do it is not
// shown answers 404 as one that does not exist, a write as a read, before the route reads or changes anything (a
// space run's title echoed by a write, a link that told its history taken off); one it cannot be told about yet
// answers 503 todo_not_told_yet with Retry-After, and 503 when the store cannot tell, never 404, so an extension that
// mirrors the to-dos keeps its copy (#12216). s.handle puts every such route behind it, so a route added later is too.
func (s *Service) todoScoped(fn http.HandlerFunc) http.HandlerFunc {
	return s.todoScopedWith(fn, func(w http.ResponseWriter, r *http.Request, id string, kept bool) bool {
		return !kept || s.extensionTodoAllowed(r.Context(), w, id, nil, nil)
	})
}

func (s *Service) todoScopedWith(fn http.HandlerFunc, allowed func(http.ResponseWriter, *http.Request, string, bool) bool) http.HandlerFunc {
	return s.taskItemWindow(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if r.Header.Get(RoleHeader) == roleExtension {
			s.todos.mu.RLock()
			_, kept := s.todos.todos[id]
			s.todos.mu.RUnlock()
			if !allowed(w, r, id, kept) {
				return
			}
		}
		fn(w, r)
	})
}

// todoDecisionVerdict is todoVerdicts' of the event n (todo.decision or leader.report; todoShown for any other event):
// it goes only to extensions granted todos.read / leaders.read, so it is not sent of a hidden-space to-do or leader,
// and waits while that cannot be told. The queue's worker asks it, off the write that made the event, and holds one
// behind an already-held event for the same to-do or leader so events keep their order; todoChangedFlush judges the
// todo.changed it tells the same way.
func (s *Service) todoDecisionVerdict(n todoNotice) todoVerdict {
	switch p := n.params.(type) {
	case assistantwire.TodoDecisionEvent:
		e := &s.tevents
		e.qmu.Lock()
		behind := slices.ContainsFunc(e.held, func(h todoNotice) bool {
			d, ok := h.params.(assistantwire.TodoDecisionEvent)
			return ok && d.ID == p.ID
		})
		e.qmu.Unlock()
		if behind {
			return todoUntold
		}
		ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
		defer cancel()
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return todoUntold
		}
		id := p.ID.String()
		return s.todoVerdicts(ctx, []string{id}, nil, nil)[id]
	case assistantwire.LeaderReportEvent:
		return s.leaderReportVerdict(p)
	default:
		return todoShown
	}
}

func (s *Service) leaderReportVerdict(r assistantwire.LeaderReportEvent) todoVerdict {
	e := &s.tevents
	e.qmu.Lock()
	behind := slices.ContainsFunc(e.held, func(h todoNotice) bool {
		d, ok := h.params.(assistantwire.LeaderReportEvent)
		if !ok {
			return false
		}
		if r.Todo != "" {
			return d.Todo == r.Todo || (d.Todo == "" && r.Leader != "" && d.Leader == r.Leader)
		}
		return d.Todo == "" && r.Leader != "" && d.Leader == r.Leader
	})
	e.qmu.Unlock()
	if behind {
		return todoUntold
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), todoNoticeTimeout)
	defer cancel()
	verdict := todoShown
	if r.Todo != "" {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return todoUntold
		}
		verdict = max(verdict, s.todoVerdicts(ctx, []string{r.Todo}, nil, nil)[r.Todo])
		if verdict == todoHidden {
			return todoHidden
		}
	}
	if r.Leader != "" {
		if d := s.directions().Of(r.Leader); d != nil && d.Outside != nil {
			if d.Outside.MachineID != "" && d.Outside.SessionID != "" {
				sids := map[string]bool{d.Outside.SessionID: true}
				list, err := s.todoRunSessions(ctx, d.Outside.MachineID, sids)
				found := false
				if err == nil {
					for _, c := range list {
						if c.SessionID == d.Outside.SessionID {
							found = true
							if s.trackPolicy(ctx, runSpace(c)).HidesFromExtensions() {
								return todoHidden
							}
							break
						}
					}
				}
				if !found {
					verdict = max(verdict, todoUntold)
				}
			}
			return verdict
		}
		bad := s.unshownConversations(ctx, []string{r.Leader})
		if hidden, unshown := bad[r.Leader]; unshown {
			if hidden {
				return todoHidden
			}
			s.spaceBackfillWant([]string{r.Leader})
			verdict = max(verdict, todoUntold)
		}
	}
	return verdict
}

// todoTakeRefused says whether an extension's token may not take run c of computer mid onto a to-do (PUT
// …/agents/{mid}/{sid}, and each run a PUT …/spaces brings): one in a space hidden from extensions, as /sessions answers
// 404 for a chat of the space, and one ever linked (active, released, or dismissed) to a to-do it is not shown, so
// taking a run off a hidden to-do cannot expose that run to an extension (#12216).
func (s *Service) todoTakeRefused(ctx context.Context, mid string, c proto.Session) bool {
	if s.trackPolicy(ctx, runSpace(c)).HidesFromExtensions() {
		return true
	}
	b := &s.todos
	return b.window.RefuseTake(ctx, mid, c.SessionID, &b.mu, &b.todos, func(t *Todo) bool {
		return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.MachineID == mid && a.SessionID == c.SessionID })
	}, func(ids []string) bool {
		verdicts, err := s.todoVerdictsRead(ctx, ids, nil, nil)
		return err != nil || slices.ContainsFunc(ids, func(id string) bool { v, ok := verdicts[id]; return !ok || v != todoShown })
	})
}

// takeComputer is how computer mid stands when a take finds no run of it listed (PUT …/agents/{mid}/{sid}), getErr
// the read of that run: standingComputerRemoved when it is not one of the hub's computers, standingComputerOffline
// when it is not connected now (or did not answer), "" when it is on (#12216, #27110). The
// manager's own fleet answers a computer that left from what it last listed, so its connection is read, never only
// the read's error.
func (s *Service) takeComputer(ctx context.Context, mid string, getErr error) string {
	if getErr != nil {
		return sidebar.ReadFailureStanding(getErr, ErrNoDevice)
	}
	if s.fleetOn() {
		return s.computerState(mid).state
	}
	ctx, cancel := context.WithTimeout(ctx, agentStartListTimeout)
	defer cancel()
	return sidebar.InventoryStanding(s.deviceWithErr(ctx, mid))
}

// spaceTakeRefused says whether an extension's token may not link space mid/space to to-do id: the space is another
// to-do's that it is not shown (the link would take it and its runs off that one), or a run in it now is one
// todoTakeRefused refuses.
func (s *Service) spaceTakeRefused(ctx context.Context, id, mid, space string) bool {
	key := spaceKey(mid, space)
	s.todos.mu.RLock()
	holder := s.todos.spacesByKey[key]
	s.todos.mu.RUnlock()
	if holder != "" && holder != id && s.todosHidden(ctx, []string{holder}, nil)[holder] {
		return true
	}
	list, _ := s.sessions(ctx, mid) // none read: the link takes none of them either (linkTodoSpace)
	return slices.ContainsFunc(list, func(c proto.Session) bool {
		return sessionSpaceKey(mid, c) == key && c.Status != proto.StatusOffline && s.todoTakeRefused(ctx, mid, c)
	})
}

// spaceLinksOf are the links of to-do id through space key (computer machine) whose directory is in an assistant space
// (identity.InSpace: any space counts, which only keeps more), kept at at: a space's unlink, move or void, which deletes
// the others, keeps them, in its own write (db.KeptLinks), so what the to-do had stays told (todoVerdicts). The caller
// holds todoBook.writing.
func (s *Service) spaceLinksOf(id, machine, key string, at time.Time) db.KeptLinks {
	keep := db.KeptLinks{At: at}
	s.todos.mu.RLock()
	if t := s.todos.todos[id]; t != nil {
		for _, a := range t.Agents {
			if a.Source == "space" && a.Via == key && a.MachineID == machine && identity.InSpace(a.Cwd) {
				keep.Sessions = append(keep.Sessions, a.SessionID)
			}
		}
	}
	s.todos.mu.RUnlock()
	return keep
}

// keepLinksLocked takes to-do id's links keep names through space key off the space in memory once the store kept
// them: released and dismissed as a run taken off by hand is (the apps' row leaves them out, as it now has no such
// run). The caller holds the to-dos' lock.
func (s *Service) keepLinksLocked(id, machine, key string, keep db.KeptLinks) {
	t := s.todos.todos[id]
	if t == nil || len(keep.Sessions) == 0 {
		return
	}
	at := keep.At
	for i := range t.Agents {
		a := &t.Agents[i]
		if a.Source != "space" || a.Via != key || a.MachineID != machine || !slices.Contains(keep.Sessions, a.SessionID) {
			continue
		}
		a.Source, a.Via = "manual", ""
		if a.ReleasedAt == nil {
			a.ReleasedAt = &at
		}
		if a.DismissedAt == nil {
			a.DismissedAt = &at
		}
		if run := [2]string{machine, a.SessionID}; s.todos.activeBySession[run] == id {
			delete(s.todos.activeBySession, run)
		}
	}
}

// What the work domain answers about a to-do's privacy and who follows it up. The outbound gate and the custody boundary
// ask only this (outboundHost); the to-dos and their rules stay here until the work domain has a package of its own.

// todoPolicy applies source privacy; isolated tasks follow their durable execution.
func (s *Service) todoPolicy(ctx context.Context, t Todo) sceneuse.TrackPolicy {
	space, known := s.todoSourceSpace(ctx, t)
	if _, isolated := taskConversationBinding(t); isolated && !known {
		return sceneuse.StrictPolicy()
	}
	return s.trackPolicy(ctx, space)
}

// todoSourceSpace uses the durable execution for isolated tasks, including older rows with a main or empty origin.
func (s *Service) todoSourceSpace(ctx context.Context, t Todo) (string, bool) {
	if binding, isolated := taskConversationBinding(t); isolated {
		if binding.SessionID == "" {
			return "", false
		}
		return s.conversationSpace(ctx, binding.SessionID)
	}
	return s.selfSpace(ctx, t.Origin)
}

// todoPolicyBlocked reports whether task t originates from, links to, or is supervised by an
// isolated/redacting track (by live session space across machines, linked spaces, or noted
// conversation space; store errors fail closed).
func (s *Service) todoPolicyBlocked(ctx context.Context, hintMachine string, t Todo, toMain ...bool) bool {
	if s.todoPolicy(ctx, t).BlocksTaskTransfer(toMain...) {
		return true
	}
	for _, sp := range t.Spaces {
		for _, slug := range []string{sp.Space, identity.SpaceAt(sp.Space)} {
			if s.trackPolicy(ctx, slug).BlocksTaskTransfer(toMain...) {
				return true
			}
		}
	}
	ids := []string{t.Origin}
	if t.Supervision != nil && t.Supervision.Supervisor != t.Origin {
		ids = append(ids, t.Supervision.Supervisor)
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == "" })
	for _, id := range ids {
		if s.sessionSpacePolicyBlocked(ctx, hintMachine, id, toMain...) {
			return true
		}
	}
	if len(ids) == 0 {
		return false
	}
	noted, err := s.readNotedSpaces(ctx, ids)
	return err != nil || slices.ContainsFunc(ids, func(id string) bool {
		return s.trackPolicy(ctx, noted[id]).BlocksTaskTransfer(toMain...)
	})
}

// openTaskRestricted is todoPolicyBlocked of the open task Agent or conversation machine/session is on; false with none.
func (s *Service) openTaskRestricted(ctx context.Context, home, machine, session string, toMain bool) bool {
	t, open := s.openTodoOfAgent(machine, session)
	return open && s.todoPolicyBlocked(ctx, home, t, toMain)
}

// followsOpenTask says whether conversation follows up the open task machine/session is on, and whether there is one. A
// task no conversation opened is nobody's.
func (s *Service) followsOpenTask(conversation, machine, session string) (follows, open bool) {
	t, open := s.openTodoOfAgent(machine, session)
	return open && t.Origin != "" && cmp.Or(supervisorOf(t), t.Origin) == conversation, open
}

// taskForCaller is to-do id as conversation stands to it, for a write of its own.
func (s *Service) taskForCaller(ctx context.Context, home, conversation, id string) (outboundonce.Task, bool, error) {
	t, found, err := s.todo(ctx, id)
	if err != nil || !found {
		return outboundonce.Task{}, false, err
	}
	agents := make([][2]string, len(t.Agents))
	for i, a := range t.Agents {
		agents[i] = [2]string{a.MachineID, a.SessionID}
	}
	restricted := s.todoPolicyBlocked(ctx, home, t, true)
	owned := supervisionpolicy.OwnsTask(conversation, t.Origin, supervisorOf(t), t.DirectionID, t.ConversationID, s.governsSpaceTask(ctx, conversation, t))
	return outboundonce.NewTask(restricted, owned, t.Origin, []string{t.DirectionID, t.ConversationID}, agents), true, nil
}

// taskRestricted is todoPolicyBlocked of to-do id, for the main conversation too; false when there is none.
func (s *Service) taskRestricted(ctx context.Context, home, id string) (bool, error) {
	t, found, err := s.todo(ctx, id)
	return found && s.todoPolicyBlocked(ctx, home, t, true), err
}
