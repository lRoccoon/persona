package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) inboxTodoLinkReader() func(context.Context, []string) ([]db.InboxTodoLink, error) {
	if store, ok := s.store().(inboxview.TodoLinkStore); ok {
		return store.InboxTodoLinks
	}
	backed := s.todoDB() != nil
	s.todos.mu.RLock()
	hasTodos := len(s.todos.todos) > 0 || !s.todos.loaded && backed
	s.todos.mu.RUnlock()
	if hasTodos {
		return s.inboxTodoBacklinks
	}
	return nil
}

func (s *Service) inboxTodoBacklinks(ctx context.Context, ids []string) ([]db.InboxTodoLink, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var links []db.InboxTodoLink
	for _, todo := range s.todos.todos {
		if wanted[todo.InboxItem] {
			links = append(links, db.InboxTodoLink{InboxItem: todo.InboxItem, Todo: todo.ID, Backlink: true,
				State: db.TaskLinkStateConfirmed, SourceKind: db.TaskLinkSourcePlan})
		}
	}
	return links, nil
}

func (s *Service) inboxTodoSummaries(ctx context.Context, ids, backlinks map[string]bool) (inboxview.TaskBatch, error) {
	cfg, _ := s.settingsLastGood(ctx)
	rows, err := s.collectTodoReadRows(ctx, false, false, ids, zoneOf(cfg.Timezone))
	if err != nil {
		return inboxview.TaskBatch{}, err
	}
	views := s.projectTodoReads(ctx, rows, s.todoViewNow(), nil, cfg, false, false)
	if views.err != nil || views.taskListErr != nil {
		return inboxview.TaskBatch{}, errors.Join(views.err, views.taskListErr)
	}
	tasks := make(map[string]assistantwire.TaskSummary)
	personal := make(map[string]assistantwire.InboxLinkedPersonalTodo)
	hints := make(map[string]inboxview.TaskOwnerHints)
	var listedIDs []string
	for i, row := range rows {
		view := views.tasks[i]
		if view.listed {
			tasks[row.ID] = view.summary
			listedIDs = append(listedIDs, row.ID)
			sup := ""
			if row.Supervision != nil {
				sup = row.Supervision.Supervisor
			}
			agentMID, agentSID := activeTaskAgent(row.Agents)
			hints[row.ID] = inboxview.NewTaskOwnerHints(row.DirectionID, sup, row.Origin, agentMID, agentSID)
		}
		if captured, ok := backlinks[row.ID]; ok && !isAskTodo(row.ID) && !row.isConcern() && personalTodoMember(row.Todo, view.listed, captured) {
			personal[row.ID] = assistantwire.InboxLinkedPersonalTodo{ID: wireids.TodoID(row.ID), Title: row.Title, Done: row.DoneAt != nil}
		}
	}
	batch := inboxview.NewTaskBatch(tasks, personal)
	if len(listedIDs) == 0 {
		return batch, nil
	}
	var progress map[string]db.TaskWorkspaceProgressRow
	if s.modules != nil && s.modules.Loaded("task-workspace") {
		if st, ok := s.store().(inboxview.TaskWorkspaceProgressStore); ok {
			if p, pErr := st.ListTaskWorkspaceProgress(ctx, listedIDs); pErr != nil {
				s.logf("inbox: read task workspace progress: %v", pErr)
			} else {
				progress = p
			}
		}
	}
	return batch.WithProgress(progress, hints, s.inboxOwnerDirectory(ctx, cfg)), nil
}

func activeTaskAgent(agents []TodoAgent) (wireids.MachineID, wireids.SessionID) {
	var best TodoAgent
	has := false
	for _, a := range agents {
		if !a.active() || a.StartError != "" || a.MachineID == "" || a.SessionID == "" {
			continue
		}
		if !has || a.Source == sourceLeader && best.Source != sourceLeader ||
			(a.Source == sourceLeader) == (best.Source == sourceLeader) && (a.LinkedAt.After(best.LinkedAt) || a.LinkedAt.Equal(best.LinkedAt) && a.SessionID > best.SessionID) {
			best, has = a, true
		}
	}
	return wireids.MachineID(best.MachineID), wireids.SessionID(best.SessionID)
}

func (s *Service) inboxOwnerDirectory(ctx context.Context, cfg Settings) inboxview.OwnerDirectory {
	_, leaderNames := s.currentLeaders(ctx, cfg)
	mainMachine := wireids.MachineID(cfg.mainRouteMachine())
	defaultMachine := wireids.MachineID(cmp.Or(cfg.MachineID, cfg.mainRouteMachine()))
	archived, _ := s.archiveSnapshot(ctx)
	deleted, _ := s.deletedConversationsSnapshot(ctx)
	var inactive []string
	for id := range archived {
		inactive = append(inactive, id)
	}
	gone := map[string][]string{}
	for _, row := range deleted {
		if !row.Hidden {
			gone[row.ID] = append(gone[row.ID], row.Machine)
		}
	}
	isDeleted := func(id, host string) bool {
		return slices.ContainsFunc(gone[id], func(m string) bool { return m == "" || host == "" || s.sameMachine(m, host) })
	}
	var refs []inboxview.DirectionRef
	seen := map[string]bool{}
	b := &s.directions
	b.mu.Lock()
	if s.directionsLocked(ctx) {
		for id, d := range b.m {
			if d == nil {
				continue
			}
			seen[id] = true
			host := cmp.Or(d.MachineID, string(defaultMachine))
			ended := d.EndedAt != nil || archived[id] != nil || isDeleted(id, host)
			refs = append(refs, inboxview.NewDirectionRef(id, cmp.Or(leaderNames[id], d.Name), wireids.MachineID(host), wireids.SessionID(id), d.Outside != nil, ended))
		}
	}
	b.mu.Unlock()
	for id, name := range leaderNames {
		if !seen[id] {
			ended := archived[id] != nil || isDeleted(id, string(defaultMachine))
			refs = append(refs, inboxview.NewDirectionRef(id, name, defaultMachine, wireids.SessionID(id), false, ended))
		}
	}
	dir := inboxview.NewOwnerDirectory(refs, mainTitle, mainMachine, wireids.SessionID(cfg.Main)).
		WithDefaultMachine(defaultMachine).WithInactive(inactive...)
	for id, machines := range gone {
		for _, m := range machines {
			dir = dir.WithInactivePair(wireids.MachineID(m), wireids.SessionID(id))
		}
	}
	return dir
}

var inboxTaskURL = lazyre.New(`https?://[^\s<>"\x60]+`)

func githubRef(repo string, n uint64) string          { return taskapp.GitHubRef(repo, n) }
func inboxLinkRef(raw string) (string, string)        { return taskapp.InboxLinkRef(raw) }
func inboxRefs(text string, issuesOnly bool) []string { return taskapp.InboxRefs(text, issuesOnly) }
func inboxBareRefs(text string) []uint64              { return taskapp.InboxBareRefs(text) }

func inboxItemLinkMeta(it *InboxItem) (source, title, rawURL string, provider assistantwire.ExternalProvider) {
	if it == nil {
		return "", "", "", ""
	}
	source, title = it.Source, clipRunesTo(strings.TrimSpace(it.Title), 200)
	if it.Connector != nil {
		rawURL = firstNonEmpty(it.Connector.URL, it.Connector.OpenURL)
	}
	if len(it.ExternalPath) > 0 {
		provider = it.ExternalPath[0].Provider
	}
	return source, title, rawURL, provider
}

func connectorURL(it *InboxItem) string {
	if it.Connector != nil {
		return it.Connector.URL
	}
	return ""
}

func inboxItemNumber(it *InboxItem) uint64 {
	if it.Connector == nil {
		return 0
	}
	return taskapp.InboxItemNumber(it.Source, it.Connector.Thread)
}

func taskText(t Todo) string {
	return t.PRURL + "\n" + strings.Join(t.PRs, "\n") + "\n" + t.Title + "\n" + t.Notes
}

func matchTaskOf(t Todo) taskapp.MatchTask {
	return taskapp.NewMatchTask(t.ID, t.PRURL, t.PRs, t.Title, t.Notes, func(repo string) bool { return taskOfRepo(t, repo) })
}

func matchItemOf(it *InboxItem) taskapp.MatchItem {
	rawURL, own, repo := connectorURL(it), inboxItemNumber(it), ""
	if own != 0 {
		repo = inboxScopeOf(it).repo
	}
	return taskapp.NewMatchItem(it.Title+" "+it.Preview+" "+it.Context+" "+rawURL, repo, own, rawURL)
}

func inboxItemPR(it *InboxItem) string { return taskapp.InboxItemPR(connectorURL(it)) }

func (s *Service) inboxTaskDeliversPR(ctx context.Context, id, ref string) bool {
	todo, ok := s.todoNow(id)
	if !ok {
		return false
	}
	delivery, err := s.todoDeliveryPRs(ctx, todo)
	return err == nil && slices.ContainsFunc(delivery, func(raw string) bool {
		link, _ := inboxLinkRef(raw)
		return link == ref
	})
}

func inboxClosesIndex(items map[string]*InboxItem, excluded func(*InboxItem) bool) map[string][]uint64 {
	out := map[string][]uint64{}
	for _, it := range items {
		pr := inboxItemNumber(it)
		if pr == 0 || excluded != nil && excluded(it) || !strings.Contains(connectorURL(it), "/pull/") {
			continue
		}
		for _, ref := range taskapp.ExtractClosingIssues(inboxScopeOf(it).repo, pr, it.Title+"\n"+it.Preview+"\n"+it.Context) {
			if !slices.Contains(out[ref], pr) {
				out[ref] = append(out[ref], pr)
			}
		}
	}
	return out
}

func (s *Service) inboxVisibilityProviders(visCfg *assistantwire.InboxVisibilityConfig) map[string]bool {
	if visCfg == nil || !visCfg.DirectChats && len(visCfg.Chats) == 0 {
		return nil
	}
	b, out := &s.inbox, map[string]bool{}
	b.mu.Lock()
	for _, it := range b.items {
		if it != nil {
			out[it.Source] = false
		}
	}
	b.mu.Unlock()
	for src := range out {
		out[src] = s.inboxVisibilityProviderAllowed(visCfg, src)
	}
	return out
}

// linkInboxTaskURLs runs before the AI twin's switch: exact task links need neither triage nor a model. Keep
// existing links, leave ambiguous matches to the judge, and persist new links before notifying their supervisors. An
// existing automatic link to an open task is cleared when the item is a reference or no longer fits the task's
// repository scope (inbox_task_scope.go, #6424).
func (s *Service) linkInboxTaskURLs(ctx context.Context) {
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	visCfg := fullCfg.Visibility
	providerAllowed := s.inboxVisibilityProviders(visCfg)
	idx := taskapp.NewInboxTaskIndex()
	acceptedPRs := map[string]Todo{}
	followAcceptedPRs := s.inboxSignalsOn(ctx)
	var tasks []Todo
	var ids []string
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.Cancelled() || isAskTodo(t.ID) || t.DoneAt != nil && (!followAcceptedPRs || !taskAcceptedForFeedback(*t)) {
			continue
		}
		tasks = append(tasks, copyTodoLocked(t))
		ids = append(ids, t.ID)
	}
	s.todos.mu.RUnlock()
	if _, ok := s.store().(todoRepositoryStore); ok {
		for _, todo := range tasks {
			if todo.DoneAt != nil {
				continue
			}
			for _, agent := range todo.Agents {
				if agent.ReleasedAt != nil || agent.DismissedAt != nil {
					continue
				}
				if e, found := s.workEntry([2]string{agent.MachineID, agent.SessionID}); found {
					// A failed report import remains retryable on the next Inbox pass.
					if err := s.importTaskRepositoryArtifacts(ctx, e); err != nil {
						s.logf("task %s: artifact repository links not saved: %v", todo.ID, err)
					}
				}
			}
		}
	}
	var repositories map[string][]repository.TaskRepository
	if st, ok := s.store().(todoRepositoryBatchStore); ok {
		repositories, err = st.ListTodoRepositories(ctx, ids)
		if err != nil {
			s.logf("inbox: task repository bindings could not be read: %v", err)
			return
		}
	} else {
		repositories = s.loadOpenTodoRepositories(ctx, ids)
	}
	indexed := make(map[string]Todo, len(tasks))
	for _, t := range tasks {
		indexed[t.ID] = t
		rows := repositories[t.ID]
		if t.DoneAt != nil {
			idx.AddReferences(t.ID, rows)
			for _, u := range idx.AcceptedPRRefs(t.ID, append(slices.Clone(t.PRs), t.PRURL), triageNormalizePRURL) {
				if other, ok := acceptedPRs[u]; !ok || t.DoneAt.After(*other.DoneAt) {
					acceptedPRs[u] = t
				}
			}
			continue
		}
		idx.Add(matchTaskOf(t), rows)
	}
	b := &s.inbox
	linked := map[*InboxItem]bool{}
	var writes []*inboxWrite
	var items []*InboxItem
	var unlinked []string
	var closes map[string][]uint64
	var done []*InboxItem
	itemVisibilityExcludedLocked := func(it *InboxItem) bool {
		return providerAllowed != nil && !providerAllowed[it.Source] || inboxVisibilityWithMembersExcludedLocked(b, it, visCfg)
	}
	var candidates []taskapp.URLCandidate
	candItems := map[string]*InboxItem{}
	b.mu.Lock()
	for _, it := range b.items {
		if itemVisibilityExcludedLocked(it) || it.externallyRouted() || !inboxTaskLinkEligible(it) {
			continue
		}
		if !it.open() {
			if it.Agent != nil && it.Agent.TodoID != "" {
				done = append(done, it) // its detail still names a task: the one doing the work now (#6546)
			}
			continue
		}
		if a := it.Agent; a != nil && a.TodoID != "" {
			if t, ok := indexed[a.TodoID]; ok && t.InboxItem != it.ID && (it.TodoForward == nil || it.TodoForward.TodoID != a.TodoID) {
				repo := inboxScopeOf(it).repo
				if idx.OutsideTaskScope(t.ID, connectorURL(it), repo, inboxItemNumber(it), t.DoneAt != nil, repo != "" && taskOfRepo(t, repo), repositories[t.ID]) {
					w := beginWrite(it)
					unlinked, a.TodoID = append(unlinked, it.ID+" from "+a.TodoID), ""
					b.settle(w)
					writes = append(writes, w)
					continue
				}
			}
		}
		if it.Agent == nil || it.Agent.TodoID == "" {
			if closes == nil {
				closes = inboxClosesIndex(b.items, itemVisibilityExcludedLocked)
			}
			id := idx.Match(matchItemOf(it), closes)
			if id == "" {
				if u := inboxOpenPR(it); u != "" {
					repo, n := inboxScopeOf(it).repo, inboxItemNumber(it)
					if n != 0 && !idx.HasPRTarget(githubRef(repo, n)) {
						id = acceptedPRs[u].ID
					}
				}
			}
			if id != "" {
				src, title, rawURL, prov := inboxItemLinkMeta(it)
				candidates = append(candidates, taskapp.NewURLCandidate(it.ID, id, src, title, rawURL, prov))
				candItems[it.ID] = it
			}
		}
		if it.Agent != nil && it.Agent.TodoID != "" {
			items = append(items, it)
		}
	}
	b.mu.Unlock()
	if admitted := taskapp.PersistURLCandidates(ctx, s.store(), s.logf, candidates, time.Now().UTC()); len(admitted) > 0 {
		b.mu.Lock()
		for _, c := range admitted {
			it := candItems[c.ItemID()]
			if b.items[c.ItemID()] != it || !it.open() || itemVisibilityExcludedLocked(it) || it.externallyRouted() || !inboxTaskLinkEligible(it) || it.Agent != nil && it.Agent.TodoID != "" {
				continue
			}
			w := beginWrite(it)
			if it.Agent == nil {
				it.Agent = &InboxAgent{State: AgentSkipped}
			}
			it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = c.TodoID(), "", false
			b.settle(w)
			writes, linked[it] = append(writes, w), true
			if !slices.Contains(items, it) {
				items = append(items, it)
			}
		}
		b.mu.Unlock()
	}
	for _, u := range unlinked {
		s.logf("inbox: unlinked %s: the item's repository link is outside the task's routing scope", u)
	}
	failed := s.saveWrites(ctx, writes, "its task URL link")
	kept := items[:0]
	for _, it := range items {
		if !failed[it.ID] {
			kept = append(kept, it)
		}
	}
	s.superviseInbox(ctx, kept, linked)
	s.fileTaskDone(ctx, kept)
	s.followContinuations(ctx, done) // a handled item gets no signal, but its link follows the work as an open one's does
}

func todoTerminalEvent(t Todo) taskapp.TerminalEvent {
	return taskapp.NewTodoTerminalEvent(t.ID, t.Title, t.InboxItem, t.DoneReason, t.CancelledReason, t.StartError, t.Cancelled(), t.DoneAt, t.CancelledAt, t.UpdatedAt).
		ForItemType(t.ItemType, t.DoneAt, t.Cancelled(), t.StartError, t.isConcern(), isAskTodo(t.ID))
}

func (s *Service) validateFollowTaskTarget(ctx context.Context, itemID, currentTodoID, taskID string, tl *assistantwire.TwinTaskLinkInput) error {
	if s.ensureTodosLoaded(ctx) != nil {
		return errSuggestion{"tasks are unavailable; cannot validate follow.task_id"}
	}
	t, ok := s.todoNow(taskID)
	if err := taskapp.ValidateFollowTaskTarget(ctx, s.store(), taskID, itemID, currentTodoID, ok, !ok || t.ItemType == db.ItemTypePersonal || t.isConcern() || isAskTodo(taskID), ok && (t.DoneAt != nil || t.Cancelled()), ok && t.InboxItem == itemID, tl); err != nil {
		return errSuggestion{err.Error()}
	}
	return nil
}

func (s *Service) waitInboxTaskTerminal() { s.inbox.taskTerm.CloseAndWait() }

func followTaskID(it *InboxItem) string {
	if it != nil && it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask {
		return string(it.Follow.TaskID)
	}
	return ""
}

const maxInboxTaskEventMarks = 32

func taskEventKey(it *InboxItem, taskID string) string {
	for _, m := range it.TaskEventMarks {
		if string(m.TaskID) == taskID {
			return m.Key
		}
	}
	return ""
}

func setTaskEventKey(it *InboxItem, taskID assistantwire.TaskID, key string) {
	clearTaskEventKey(it, taskID)
	it.TaskEventMarks = append(it.TaskEventMarks, inboxTaskEventMark{TaskID: taskID, Key: key})
	if len(it.TaskEventMarks) > maxInboxTaskEventMarks {
		it.TaskEventMarks = append([]inboxTaskEventMark(nil), it.TaskEventMarks[len(it.TaskEventMarks)-maxInboxTaskEventMarks:]...)
	}
}

func clearTaskEventKey(it *InboxItem, taskID assistantwire.TaskID) {
	it.TaskEventMarks = slices.DeleteFunc(it.TaskEventMarks, func(m inboxTaskEventMark) bool { return m.TaskID == taskID })
	if len(it.TaskEventMarks) == 0 {
		it.TaskEventMarks = nil
	}
}

func hasDeferredTaskEvent(it *InboxItem, taskID string) bool {
	return it.Agent != nil && slices.ContainsFunc(it.Agent.Pending, func(n inboxNote) bool {
		return n.Deferred && n.Name == prompts.NoteTaskEvent && string(n.TaskID) == taskID
	})
}

func addTaskTerminalChain(b *inboxBook, it *InboxItem, now time.Time, san inboxfollowadapt.Record, link *InboxChainLink) {
	text := i18n.T(b.userLang(), san.ChainKey)
	if n := len(it.Chain); n > 0 {
		e := it.Chain[n-1]
		if e.Kind == ChainCheck && e.Text == text && e.Detail == san.ChainDetail && e.Link != nil && e.Link.Type == link.Type && e.Link.ID == link.ID {
			return
		}
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainCheck, At: now, Text: text, Detail: san.ChainDetail, Link: link})
}

func todoHandoffRef(t Todo) taskapp.HandoffTaskRef {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	eligible := !t.Cancelled() && t.ItemType != db.ItemTypePersonal && !t.isConcern() && !isAskTodo(t.ID)
	return taskapp.NewHandoffTaskRef(t.ID, t.Title, t.DoneAt == nil, eligible, t.Origin, sup)
}

func (s *Service) resolveAndPersistHandoffTask(
	ctx context.Context, itemID, hintedTodoID string, isAgent bool, to SessionRef, sess *proto.Session,
	src, title, rawURL string, prov assistantwire.ExternalProvider, now time.Time,
) (string, string) {
	if s.ensureTodosLoaded(ctx) != nil {
		return "", ""
	}
	cfg, sid := s.settings(ctx), strings.TrimSpace(to.SessionID)
	shared := sid == "" || sid == cfg.Main || sid == cfg.BackgroundSupervisor || slices.Contains(cfg.Leaders, sid) ||
		!isAgent && sess != nil && (spaceOf(*sess) != "" || sess.Origin == OriginInbox)
	var all []taskapp.HandoffTaskRef
	if !shared && hintedTodoID == "" && !isAgent {
		s.todos.mu.RLock()
		for _, t := range s.todos.todos {
			if t.DoneAt == nil {
				all = append(all, todoHandoffRef(*t))
			}
		}
		s.todos.mu.RUnlock()
	}
	var checkLiveShared func() bool
	if !isAgent && hintedTodoID == "" && sess == nil {
		checkLiveShared = func() bool {
			live, ok := s.session(ctx, to.MachineID, sid)
			return ok && (spaceOf(live) != "" || live.Origin == OriginInbox)
		}
	}
	return taskapp.ResolveAndPersistHandoffTask(ctx, s.store(), s.logf, itemID, hintedTodoID, isAgent, sid, shared,
		func(id string) (taskapp.HandoffTaskRef, bool) { t, ok := s.todoNow(id); return todoHandoffRef(t), ok },
		func() (taskapp.HandoffTaskRef, bool) {
			if t, ok := s.taskOf(ctx, to.MachineID, sid); ok {
				return todoHandoffRef(t), true
			}
			if canon := s.canonical(to.MachineID); canon != to.MachineID {
				if t, ok := s.taskOf(ctx, canon, sid); ok {
					return todoHandoffRef(t), true
				}
			}
			return taskapp.HandoffTaskRef{}, false
		}, all, checkLiveShared, src, title, rawURL, prov, now)
}

// applyHandoffTaskFollowLocked mirrors Agent.TodoID and registers follow(task) for a confirmed task handoff. Under b.mu.
func (b *inboxBook) applyHandoffTaskFollowLocked(it *InboxItem, todoID, taskTitle string, now time.Time, markDone bool) {
	if it == nil || todoID == "" {
		return
	}
	if it.Agent == nil {
		it.Agent = &InboxAgent{State: AgentSkipped}
	}
	it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = todoID, "", false
	delete(b.listMemo.kept, it.ID)
	if !it.open() || markDone {
		return
	}
	who, next := taskTitle, ""
	if it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask && string(it.Follow.TaskID) == todoID {
		if who == "" {
			who = it.Follow.Who
		}
		next = it.Follow.Next
	}
	if rec, err := inboxfollowadapt.TaskFollowPlan(assistantwire.TaskID(todoID), who, next, instant.At(now)); err == nil {
		at := rec.CheckAt
		it.Follow = &InboxFollow{Who: rec.Who, Next: rec.Next, CheckAt: &at, TargetKind: rec.TargetKind, TaskID: rec.TaskID}
	}
	inFlight := it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent) ||
		it.Agent != nil && (it.Agent.Wake || it.Handling == nil && (it.Agent.State == AgentRunning || it.Agent.State == AgentQueued))
	if currentSuggestion(it) == nil {
		if inFlight {
			it.Agent.Back = HandlingWaiting
		} else {
			if it.Agent.SessionID == "" {
				it.Agent.Of = it.Last
			}
			b.setHandling(it, HandlingWaiting, "", now)
		}
	}
}

func (b *inboxBook) queueTaskEventWakeLocked(it *InboxItem, n inboxNote, now time.Time) bool {
	if it.Agent == nil {
		return false
	}
	incomingProg := taskapp.IsTaskProgressToken(n.Text)
	for i := range it.Agent.Pending {
		cur := it.Agent.Pending[i]
		if !cur.Deferred || cur.Name != prompts.NoteTaskEvent || cur.TaskID != n.TaskID {
			continue
		}
		if incomingProg && !taskapp.IsTaskProgressToken(cur.Text) {
			return false
		}
		n.Deferred = true
		it.Agent.Pending[i] = n
		if it.Agent.DeferredAt == nil {
			t := now.UTC()
			it.Agent.DeferredAt = &t
		}
		return true
	}
	b.queueInboxWake(it, n, false, now)
	return true
}

func dropDeferredTaskProgressLocked(it *InboxItem, taskID assistantwire.TaskID) {
	a := it.Agent
	if a == nil || len(a.Pending) == 0 {
		return
	}
	a.Pending = slices.DeleteFunc(a.Pending, func(n inboxNote) bool {
		return n.Deferred && n.Name == prompts.NoteTaskEvent && n.TaskID == taskID && taskapp.IsTaskProgressToken(n.Text)
	})
	if len(a.Pending) == 0 {
		a.Pending = nil
	}
	if !slices.ContainsFunc(a.Pending, func(n inboxNote) bool { return n.Deferred }) {
		a.DeferredAt = nil
	}
}

func (s *Service) notifyInboxTaskTerminal(ev taskapp.TerminalEvent) { s.notifyInboxTaskEvent(ev) }
func (s *Service) notifyInboxTaskProgress(ev taskapp.TerminalEvent) { s.notifyInboxTaskEvent(ev) }

func (s *Service) notifyInboxTaskEvent(ev taskapp.TerminalEvent) {
	if s.stopping.Load() || !ev.Valid() {
		return
	}
	s.inbox.taskTerm.Enqueue(ev, func(next taskapp.TerminalEvent) {
		ctx, cancel := context.WithTimeout(s.runCtx(), 30*time.Second)
		defer cancel()
		if next.IsProgress() {
			s.reconcileInboxTaskProgress(ctx, next)
			return
		}
		s.reconcileInboxTaskTerminal(ctx, next)
	})
}

func (s *Service) reconcileInboxTaskProgress(ctx context.Context, ev taskapp.TerminalEvent) {
	if s.stopping.Load() || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	t, ok := s.todoNow(ev.TaskID())
	supState, waitOn := "", assistantwire.WaitKind("")
	if t.Supervision != nil {
		supState = t.Supervision.State
	}
	if t.WaitState != nil {
		waitOn = t.WaitState.WaitingOn
	}
	eligible := ok && !t.Cancelled() && t.ItemType != db.ItemTypePersonal && !t.isConcern() && !isAskTodo(t.ID)
	if !taskapp.TaskStillMatchesProgress(ev.ProgressKind(), ok && t.DoneAt == nil, eligible, supState, t.runtimeBlock != nil, waitOn, isObservedRuntimeWait(t, t.WaitState, t.runtimeObservedWait)) {
		return
	}
	s.inbox.init()
	if !s.inbox.loaded.Load() && s.inboxDB() != nil && s.inboxReady(ctx) != nil {
		return
	}
	var extra []string
	s.inbox.mu.Lock()
	for _, it := range s.inbox.items {
		if it != nil && it.open() && it.Handling != nil && it.Handling.State == HandlingWaiting && followTaskID(it) == t.ID {
			extra = append(extra, it.ID)
		}
	}
	s.inbox.mu.Unlock()
	if len(extra) == 0 {
		return
	}
	taskapp.ReconcileTaskProgress(ctx, s.store(), s.logf, ev, extra,
		func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string) {
			s.applyInboxTaskEvent(ctx, ev, t, san, ids, nil, true)
		})
}

func (s *Service) unresolvedTasksForTerminal(excludeTaskID string) (func(string) bool, map[string][]string) {
	unresolved, legacy := map[string]bool{}, map[string][]string{}
	s.todos.mu.RLock()
	for _, other := range s.todos.todos {
		if other.ID != excludeTaskID && other.ItemType != db.ItemTypePersonal && !other.isConcern() && !isAskTodo(other.ID) && other.DoneAt == nil && !other.Cancelled() {
			unresolved[other.ID] = true
			if other.InboxItem != "" {
				legacy[other.InboxItem] = append(legacy[other.InboxItem], other.ID)
			}
		}
	}
	s.todos.mu.RUnlock()
	return func(id string) bool { return unresolved[id] }, legacy
}

func (s *Service) reconcileInboxTaskTerminal(ctx context.Context, ev taskapp.TerminalEvent) {
	if s.stopping.Load() || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	t, ok := s.todoNow(ev.TaskID())
	if ev = todoTerminalEvent(t); !ok || !ev.Valid() {
		return
	}
	s.inbox.init()
	if !s.inbox.loaded.Load() && s.inboxDB() != nil && s.inboxReady(ctx) != nil {
		return
	}
	var extra []string
	hasOpen := false
	s.inbox.mu.Lock()
	for _, it := range s.inbox.items {
		if it != nil && it.open() {
			hasOpen = true
			if it.Agent != nil && it.Agent.TodoID == t.ID || followTaskID(it) == t.ID {
				extra = append(extra, it.ID)
			}
		}
	}
	s.inbox.mu.Unlock()
	if !hasOpen {
		return
	}
	unresFn, backlinks := s.unresolvedTasksForTerminal(t.ID)
	taskapp.ReconcileTaskTerminal(ctx, s.store(), s.inboxTodoLinkReader(), s.logf, ev, extra, unresFn, backlinks,
		func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string, otherOpen map[string]bool) {
			s.applyInboxTaskEvent(ctx, ev, t, san, ids, otherOpen, true)
		})
}

// fileTaskDone reconciles open Inbox items confirmed to terminal tasks on every handPass.
func (s *Service) fileTaskDone(ctx context.Context, items []*InboxItem) {
	s.inbox.taskTerm.Wait()
	s.inbox.init()
	var openIDs []string
	var extraPairs [][2]string
	s.inbox.mu.Lock()
	for _, it := range s.inbox.items {
		if it != nil && it.open() {
			openIDs = append(openIDs, it.ID)
			if tid := followTaskID(it); tid != "" {
				extraPairs = append(extraPairs, [2]string{tid, it.ID})
			}
		}
	}
	for _, it := range items {
		if it != nil && it.open() && it.Agent != nil && it.Agent.TodoID != "" {
			extraPairs = append(extraPairs, [2]string{it.Agent.TodoID, it.ID})
		}
	}
	s.inbox.mu.Unlock()
	terminal, events := map[string]Todo{}, map[string]taskapp.TerminalEvent{}
	s.todos.mu.RLock()
	for _, task := range s.todos.todos {
		if ev := todoTerminalEvent(*task); ev.Valid() {
			owned := formatOwnedTodo(copyTodoLocked(task))
			terminal[task.ID], events[task.ID] = owned, ev
		}
	}
	s.todos.mu.RUnlock()
	taskapp.ReconcileAllTerminalTasks(ctx, s.store(), s.inboxTodoLinkReader(), s.logf, openIDs, extraPairs, events, s.unresolvedTasksForTerminal,
		func(ev taskapp.TerminalEvent, san inboxfollowadapt.Record, ids []string, otherOpen map[string]bool) {
			s.applyInboxTaskEvent(ctx, ev, terminal[ev.TaskID()], san, ids, otherOpen, false)
		})
}

func (s *Service) applyInboxTaskEvent(ctx context.Context, ev taskapp.TerminalEvent, t Todo, san inboxfollowadapt.Record, candidateIDs []string, otherOpen map[string]bool, deliverNow bool) {
	fullCfg, cfgErr := s.inboxConfigFresh(ctx)
	if cfgErr != nil {
		return
	}
	b, followAcceptedPRs := &s.inbox, !ev.IsProgress() && s.inboxSignalsOn(ctx)
	visCfg, agentCfg, policy := fullCfg.Visibility, fullCfg.Agent, compileReplyPolicy(fullCfg.ReplyPolicy)
	providerAllowed := s.inboxVisibilityProviders(visCfg)
	modelAllowed, modelCheckErr, checkVis := map[string]bool{}, map[string]bool{}, []*InboxItem(nil)
	if agentCfg.Enabled {
		b.mu.Lock()
		for _, id := range candidateIDs {
			if it := b.items[id]; it != nil && it.open() && it.Agent != nil && it.Agent.SessionID != "" {
				checkVis = append(checkVis, it)
			}
		}
		b.mu.Unlock()
	}
	for _, it := range checkVis {
		if ok, vErr := s.inboxVisibilityModelAllowed(ctx, it); vErr != nil {
			modelCheckErr[it.ID] = true
		} else if ok {
			modelAllowed[it.ID] = true
		}
	}
	now, link := time.Now().UTC(), &InboxChainLink{Type: LinkTodo, ID: t.ID}
	writes, wakePending, freshWakes, ready := []*inboxWrite(nil), []*inboxWrite(nil), map[*InboxItem]bool{}, []*InboxItem(nil)
	b.mu.Lock()
	for _, id := range candidateIDs {
		it := b.items[id]
		if it == nil {
			continue
		}
		visExcluded := it.VisibilityExcluded || providerAllowed != nil && !providerAllowed[it.Source] || inboxVisibilityWithMembersExcludedLocked(b, it, visCfg)
		inFlight := modelCheckErr[id] || it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent) || it.Agent != nil && (it.Agent.Wake || it.Handling == nil && it.Agent.State == AgentRunning)
		hasSession := it.Agent != nil && it.Agent.SessionID != ""
		compiledErr := error(nil)
		if policy.appliesToItem(it) {
			compiledErr = policy.allowsOwnerDraft(it.ReplyPolicy, replyPolicyContentVersion(it))
		}
		policyPending := replyPolicyQueuePending(it, fullCfg.ReplyPolicy) || errors.Is(compiledErr, errReplyPolicyMissingSnapshot) || errors.Is(compiledErr, errReplyPolicyStaleSnapshot)
		replyAllowed := !policyPending && !replyPolicyQueueBlocked(it, fullCfg.ReplyPolicy) && compiledErr == nil
		lastKey := taskEventKey(it, t.ID)
		if !agentCfg.Enabled && hasDeferredTaskEvent(it, t.ID) {
			lastKey = ""
		}
		twinReady, twinPending := hasSession && agentCfg.Enabled && modelAllowed[id] && replyAllowed, hasSession && agentCfg.Enabled && modelAllowed[id] && policyPending
		canReply := itemOffers(it).CanReply == assistantwire.InboxOfferedTrue
		var archive, wake, surfaceDue, surfaceAsk, chainOnly bool
		if ev.IsProgress() {
			var chk inboxfollowadapt.TaskProgressCheck
			chk.Event(ev.ProgressKind(), assistantwire.TaskID(t.ID), ev.TransitionKey())
			chk.Item(it.open(), visExcluded, it.externallyRouted(), it.Handling != nil && it.Handling.State == HandlingWaiting, currentSuggestion(it) != nil, inFlight, canReply)
			if it.Follow != nil {
				chk.Follow(it.Follow.TargetKind, it.Follow.TaskID, it.Follow.Next, it.Follow.Checks)
			}
			chk.Twin(hasSession, twinReady, twinPending)
			chk.Dedup(lastKey)
			dec := chk.Decide()
			wake, surfaceDue, surfaceAsk, chainOnly = dec.IsWakeTwinOnce(), dec.IsSurfaceOwnerDue(), dec.IsSurfaceFollowUpAsk(), dec.IsRecordChainOnly()
		} else {
			var chk inboxfollowadapt.TaskTerminalCheck
			chk.Event(ev.EventKind(), assistantwire.TaskID(t.ID), instant.At(ev.EventAt()))
			chk.Item(it.open(), visExcluded, it.externallyRouted(), currentSuggestion(it) != nil, otherOpen[id], ev.IsDone() && followAcceptedPRs && acceptedPRFeedback(t, inboxOpenPR(it)), inFlight)
			chk.Reply(canReply, it.Kind, it.Source, it.Tier, it.Lark != nil && it.Lark.AtMe, it.RepliedOf != "" && it.RepliedOf == it.Last || ownSend(it, ""))
			if it.Follow != nil {
				chk.Follow(it.Follow.TargetKind, it.Follow.TaskID, it.Follow.Next)
			}
			chk.Twin(hasSession, twinReady, twinPending)
			chk.Settlement(it.SettledOf, lastKey)
			chk.PersonalTask(ev.IsPersonal(), instant.At(it.UpdatedAt))
			dec := chk.Decide()
			archive, wake, surfaceDue = dec.IsArchiveDeterministic(), dec.IsWakeTwinOnce(), dec.IsSurfaceOwnerDue()
		}
		if !archive && !wake && !surfaceDue && !surfaceAsk && !chainOnly {
			continue
		}
		w := beginWrite(it)
		switch {
		case archive:
			it.Suggestion = nil
			if it.Agent != nil {
				it.Agent.Wake, it.Agent.Pending, it.Agent.DeferredAt, it.Agent.WakeSlot = false, nil, nil, false
			}
			if it.Handling != nil || hasSession {
				b.setHandling(it, HandlingDone, "", now)
			}
			if it.Follow != nil {
				it.Follow.CheckAt, it.Follow.Due = nil, false
			}
			it.done(now, doneByManager)
			b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: now, By: doneByManager, Text: i18n.T(b.userLang(), "assistant-inbox_chain.done_task"), Detail: san.ChainDetail, Link: link})
			it.SettledOf = "todo:" + t.ID
			setTaskEventKey(it, san.TaskID, san.DedupKey)
		case chainOnly:
			dropDeferredTaskProgressLocked(it, san.TaskID)
			addTaskTerminalChain(b, it, now, san, link)
			setTaskEventKey(it, san.TaskID, san.DedupKey)
		case wake:
			nextStep := ""
			if it.Follow != nil {
				nextStep = it.Follow.Next
			}
			if !b.queueTaskEventWakeLocked(it, inboxNote{Name: prompts.NoteTaskEvent, Text: san.EventKind, TaskID: san.TaskID, Who: san.Title, Next: nextStep, Context: san.Summary}, now) {
				continue
			}
			addTaskTerminalChain(b, it, now, san, link)
			setTaskEventKey(it, san.TaskID, san.DedupKey)
			freshWakes[it], wakePending = true, append(wakePending, w)
			continue
		case surfaceDue, surfaceAsk:
			if it.Agent != nil {
				it.Agent.Wake, it.Agent.Back = false, ""
				b.dropInboxWakes(it)
			}
			if it.Follow == nil {
				it.Follow = &InboxFollow{TargetKind: assistantwire.FollowTargetTask, TaskID: san.TaskID, Who: san.Who}
			}
			if surfaceDue {
				it.Follow.Checks, it.Follow.Due = 0, true
			} else {
				it.Follow.Due = false
			}
			it.Follow.CheckAt, it.Tier = nil, TierAction
			b.setHandling(it, HandlingDone, "", now)
			addTaskTerminalChain(b, it, now, san, link)
			setTaskEventKey(it, san.TaskID, san.DedupKey)
		}
		b.settle(w)
		writes = append(writes, w)
	}
	if len(freshWakes) > 0 {
		b.admitFreshInboxWakes(agentCfg, now, freshWakes)
	}
	for _, w := range wakePending {
		b.settle(w)
		writes = append(writes, w)
		if w.it.Agent != nil && w.it.Agent.Wake {
			ready = append(ready, w.it)
		}
	}
	b.mu.Unlock()
	if len(writes) > 0 {
		failed := s.saveWrites(ctx, writes, "its linked task update")
		for _, it := range ready {
			if deliverNow && !failed[it.ID] {
				s.deliverNotes(ctx, it)
			}
		}
	}
}

// matchInboxTaskURL finds a unique deterministic URL/repository task match for one open item.
func (s *Service) matchInboxTaskURL(ctx context.Context, target *InboxItem) string {
	idx := taskapp.NewInboxTaskIndex()
	var tasks []Todo
	var ids []string
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if !t.Cancelled() && t.DoneAt == nil && !isAskTodo(t.ID) {
			tasks, ids = append(tasks, copyTodoLocked(t)), append(ids, t.ID)
		}
	}
	s.todos.mu.RUnlock()
	if len(tasks) == 0 {
		return ""
	}
	repos := s.loadOpenTodoRepositories(ctx, ids)
	for _, t := range tasks {
		idx.Add(matchTaskOf(t), repos[t.ID])
	}
	s.inbox.mu.Lock()
	closes := inboxClosesIndex(s.inbox.items, func(it *InboxItem) bool { return it.VisibilityExcluded })
	s.inbox.mu.Unlock()
	return idx.Match(matchItemOf(target), closes)
}
