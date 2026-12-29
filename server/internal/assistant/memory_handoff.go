package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/kbtools"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) handOffMemory(ctx context.Context, t PlanTask, machine string) assembled {
	trace := kbtools.BeginWorkerHandoff()
	defer trace.Log(t.TodoID, s.logf)
	if s.memoryEntrySrc() == nil && s.memoryExtension == nil && !s.workerMemoryEnabled(ctx) || s.visitorTodo(ctx, t.TodoID) != "" { // a visitor's Agent gets none
		return assembled{}
	}
	personal := machine != "" && machine == s.settings(ctx).MachineID
	p := proto.AssistantEntriesParams{Scope: &proto.AssistantEntryScopeFilter{Executor: "any", Machine: []string{machine}}}
	entries, err := s.memoryEntriesFor(ctx, p, personal)
	if err != nil {
		s.logf("task %s: memory: %v", t.TodoID, err)
	}
	initial, found := s.todoNow(t.TodoID)
	explicit := cmp.Or(t.Origin, t.Supervisor)
	origin := cmp.Or(explicit, initial.Origin)
	bound, agrees := kbtools.HandoffLeader(origin, t.Project, initial.Origin, initial.Project, found, s.isLeader, s.leaderBoundProject)
	var directionRequired bool
	rulesOn := memoryapp.HandoffRulesOn(s.memoryApplicabilityOn(ctx), s.memoryHandoffStandingOn(ctx))
	if rulesOn {
		dir := t.Cwd
		if dir == "" && t.WorkspaceResolved != nil {
			dir = t.WorkspaceResolved.Path
		}
		t.Project, directionRequired = kbtools.ResolveHandoffProject(ctx, kbToolsHost{s}, cmp.Or(initial.Project, t.Project), machine, dir, bound)
	}
	f := assembleFor{Role: memoryapp.RoleHandOff, Query: strings.TrimSpace(t.Title + "\n" + t.Prompt)}
	s.checkMemoryApplicability(ctx, &f, origin, "worker", t.Project)
	if f.MemoryCheck && t.TodoID != "" {
		f.MemoryPlace = memoryapp.CurrentPlace(f.MemoryPlace[memoryapp.PlaceSystem], f.MemoryPlace[memoryapp.PlaceSpace], f.MemoryPlace[memoryapp.PlaceProject], t.TodoID)
	}
	if t.OwnerStarted && t.Parent == "" && len(t.MemoryTopic) > 0 {
		f.Topic, f.TopicKnown, f.Scene = t.MemoryTopic, true, f.Scene.WithConfirmedTopic(t.MemoryTopic)
	}
	ext := s.memoryExtensionEntries(ctx, personal)
	all, info := s.memorySources(ctx, entries, ext, f)
	var a assembled
	if rulesOn {
		a = assembleHandoffChannels(s.logf, all, f, info, ext)
	} else if len(all) > 0 {
		a = assembleEntries(all, f, info)
	}
	local := a.Entries
	var recheck func(context.Context) bool
	if personal && !f.Scene.InSpace() && s.workerMemoryEnabled(ctx) {
		authorize := func(ctx context.Context) bool {
			if !trace.Access(origin, t.InboxItem, s.workerMemoryEnabled(ctx), s.agentKnowledgeDestination(ctx, machine), s.visitorTodo(ctx, t.TodoID)) ||
				!trace.Personal(s.canReadPersonalMemory(ctx, machine, origin)) {
				return false
			}
			if t.TodoID != "" {
				todo, ok := s.todoNow(t.TodoID)
				if !ok || todo.CancelledAt != nil || todo.DoneAt != nil || todo.InboxItem != "" || !memoryapp.HandoffTodoProjectAllowed(todo.Project, t.Project) {
					return false
				}
				if unchanged := agrees && todo.Origin == origin && todo.Project == initial.Project; !bound.Allows(ctx, unchanged, directionRequired, explicit, todo.Project, t.Project) {
					return trace.Deny("binding_changed")
				}
			}
			o, known := s.originOf(ctx, origin)
			owner := o == nil && s.isMain(ctx, origin) || o != nil && o.MachineID == machine &&
				(o.Origin == OriginUser || o.Origin == OriginChannel && !s.isLarkAgentChannelRef(ctx, o.Ref))
			return trace.Source(known && owner) && trace.Owner(s.notOwnerSession(ctx, machine, origin)) &&
				trace.Space(s.conversationSpace(ctx, origin)) && trace.Role(t.OwnerStarted && explicit != "" || s.isMain(ctx, origin) || s.isLeader(ctx, origin))
		}
		a.Entries, recheck = kbtools.NewWithSync(kbToolsHost{s}, s.ext).PrepareTaskHandoff(ctx, trace, local, t.Title, t.Goal, t.Prompt, t.Project, f.MemoryLang, authorize)
	}
	a.dispatch = memoryapp.NewDispatch(a.Entries, local, answerLanguage(s.hello(ctx).Locale), recheck)
	a.project = t.Project
	return a
}

func assembleHandoffChannels(logf func(string, ...any), all []proto.AssistantEntry, f assembleFor, info func(proto.AssistantEntry) infoUse, ext memoryExtensionBatch) assembled {
	entries, sensitive := kbtools.SelectHandoff(logf, f.MemoryRole, string(f.Scene.CallerScene()), all, memoryAssembly(f), info, memoryUsage, ext.Entries)
	return assembled{Entries: entries, Sensitive: sensitive}
}

// noteHandOffMemory records each delivered set once in the existing task brief.
func (s *Service) noteHandOffMemory(ctx context.Context, supervisor, todoID string, a assembled) {
	a.Entries = a.dispatch.Delivered()
	if len(a.Entries) == 0 {
		return
	}
	s.journalMemory(ctx, supervisor, "worker", "handoff", a.Entries, a.project, todoID)
	brief, ok := s.tbriefs.OfTodo(s, todoID)
	if todoID == "" || !ok {
		s.logf("task %s: memory: %d entries carried, no brief to note them in", todoID, len(a.Entries))
		return
	}
	ids, sensitive := memoryapp.EntryIDs(a.Entries), slices.Clone(a.Sensitive)
	if _, err := s.tbriefs.RecordMemory(ctx, s, brief.ID, todoID, ids, sensitive); err != nil {
		s.logf("task %s: memory: note in brief: %v", todoID, err)
	}
}
