package assistant

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type openTaskPlanStore interface {
	OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error)
}

func (s *Service) automaticReleasePlans(ctx context.Context, conversation string) ([]*TaskPlan, error) {
	store, ok := s.store().(interface {
		TaskPlansForAutomaticRelease(context.Context, string) ([]db.TaskPlanRow, error)
	})
	if !ok {
		return s.conversationPlans(ctx, conversation)
	}
	rows, err := store.TaskPlansForAutomaticRelease(ctx, conversation)
	if err != nil {
		return nil, err
	}
	plans := make([]*TaskPlan, 0, len(rows))
	for _, row := range rows {
		plans = append(plans, planFromRow(row))
	}
	return plans, nil
}

// openTaskPlans uses only this manager's store; managers have independent databases.
func (s *Service) openTaskPlans(ctx context.Context) ([]*TaskPlan, error) {
	if st := s.store(); st != nil {
		reader, ok := st.(openTaskPlanStore)
		if !ok {
			return nil, errors.New("pending plans: store does not support open-plan reads")
		}
		rows, err := reader.OpenTaskPlans(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]*TaskPlan, 0, len(rows))
		for _, row := range rows {
			out = append(out, planFromRow(row))
		}
		return out, nil
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	var out []*TaskPlan
	for _, p := range s.tasks.plans {
		if p.State != planOpen {
			continue
		}
		cp := *p
		cp.Tasks = append([]PlanTask(nil), p.Tasks...)
		out = append(out, &cp)
	}
	return out, nil
}

// Main's Needs you has every open plan but Health's: Health keeps its own decisions (what they say stays in the health
// space); a domain space's plan waits on the owner like any other conversation's and is decided from Main too.
func (s *Service) mainPendingPlans(ctx context.Context) ([]*TaskPlan, error) {
	plans, err := s.openTaskPlans(ctx)
	if err != nil {
		return nil, err
	}
	return s.filterMainPendingPlans(ctx, plans)
}

func (s *Service) feedMainPendingPlans(ctx context.Context, tail bool, ids []string) ([]*TaskPlan, error) {
	if !tail {
		return s.mainPendingPlans(ctx)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.store().TaskPlansByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	plans := make([]*TaskPlan, 0, len(rows))
	for _, row := range rows {
		if row.State == planOpen {
			plans = append(plans, planFromRow(row))
		}
	}
	return s.filterMainPendingPlans(ctx, plans)
}

func (s *Service) filterMainPendingPlans(ctx context.Context, plans []*TaskPlan) ([]*TaskPlan, error) {
	ids := make([]string, 0, len(plans))
	for _, p := range plans {
		ids = append(ids, p.Conversation)
	}
	spaces := s.conversationSpaces(ctx, ids)
	archived, ready := s.archivedSet()
	if !ready {
		return nil, errors.New("pending plans: archive state unavailable")
	}
	out := make([]*TaskPlan, 0, len(plans))
	for _, p := range plans {
		if space := spaces[p.Conversation]; space.known && space.space == SpaceHealth {
			continue
		}
		if _, hidden := archived[p.Conversation]; hidden {
			continue
		}
		if err := s.conversationIDAvailable(ctx, p.Conversation); err != nil {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func todoHasStartedAgent(todo Todo) bool {
	return slices.ContainsFunc(todo.Agents, func(a TodoAgent) bool {
		return a.StartError == "" && a.SessionID != ""
	})
}

func (s *Service) republishTodoPlan(ctx context.Context, todo Todo) {
	p, _, err := s.currentPlanAssignment(ctx, todo)
	if err != nil {
		return
	}
	s.tasks.planEdits.acquire(p.ID)
	if current, err := s.loadPlan(ctx, p.ID); err == nil {
		s.publishTaskPlan(ctx, current)
	}
	s.tasks.planEdits.release(p.ID)
}

func (s *Service) planWithSpace(ctx context.Context, p *TaskPlan) *TaskPlan {
	if p == nil {
		return nil
	}
	cp := *p
	copied := false
	s.todos.mu.RLock()
	for i, task := range p.Tasks {
		changed := false
		if task.Placement != nil {
			norm := task.Placement.normalizedForView()
			if norm.Status != task.Placement.Status || norm.Choice != task.Placement.Choice || norm.Target != task.Placement.Target {
				task.Placement = norm
				changed = true
			}
		}
		if task.TodoID != "" && (task.Error != "" || task.ErrorCode != "" || task.WorkspaceError != nil || task.Start != nil) {
			if todo := s.todos.todos[task.TodoID]; todo != nil {
				closedClean := todo.DoneAt != nil && !todo.failedStart()
				startedClean := todo.DoneAt == nil && todo.StartError == "" && todoHasStartedAgent(*todo)
				if closedClean || startedClean {
					task.Error, task.ErrorCode, task.ErrorArgs = "", "", nil
					task.WorkspaceError, task.RetryWith, task.Start = nil, nil, nil
					changed = true
				}
			}
		}
		if !changed {
			continue
		}
		if !copied {
			cp.Tasks = slices.Clone(p.Tasks)
			copied = true
		}
		cp.Tasks[i] = task
	}
	s.todos.mu.RUnlock()
	s.populatePlanPrerequisites(ctx, &cp, &copied)
	if space, known := s.conversationSpace(ctx, p.Conversation); known {
		cp.Space = space
	}
	cp.Resolution = planResolution(&cp)
	cp.Start = s.planStartPresentation(ctx, &cp)
	return &cp
}

// planStartPresentation keeps Start These Directly tied to a rule Start can actually remember. The start authorization
// itself stays in taskPlanFrom/startPlan: this read-time projection only explains their outcome to the clients.
func (s *Service) planStartPresentation(ctx context.Context, p *TaskPlan) *assistantwire.PlanStartView {
	if p == nil || p.State != planOpen {
		return nil
	}
	overlaps := s.planOverlaps(ctx, p)
	confirmedOverlap := make(map[int]bool, len(overlaps))
	for _, ov := range overlaps {
		if ov.Certainty == assistantwire.PlanOverlapCertaintyConfirmed {
			confirmedOverlap[ov.TaskIndex] = true
		}
	}
	orchestrates := s.planSupervisorOrchestrates(ctx, "", p.Conversation, p.Tasks)
	outbound := s.trackPolicy(ctx, p.Space).ConfirmOutbound || slices.ContainsFunc(p.Tasks, func(task PlanTask) bool {
		return !task.Skipped && len(task.MemoryTopic) > 0
	})
	legacy := false
	hasRequestGate := false
	hasContinuation := false
	var activeTasks []PlanTask
	for _, task := range p.Tasks {
		if task.Skipped {
			continue
		}
		activeTasks = append(activeTasks, task)
		if task.ConfirmOutbound == nil {
			legacy = true
		} else if *task.ConfirmOutbound {
			outbound = true
		}
		if task.RequestGate != "" {
			hasRequestGate = true
		}
		if task.continuationNeedsOwner(orchestrates) {
			hasContinuation = true
		}
	}
	reason := assistantwire.PlanStartReasonStartAuthorization
	switch {
	case outbound:
		reason = assistantwire.PlanStartReasonOutboundConfirmation
	case planOwnerStep(activeTasks) != "":
		reason = assistantwire.PlanStartReasonOwnerStep
	case hasRequestGate:
		reason = assistantwire.PlanStartReasonRequestGate
	case hasContinuation:
		reason = assistantwire.PlanStartReasonContinuation
	case legacy:
		// An old plan without the decision cannot be classified without calling the tagging model on every read. Keep its
		// previous client behavior rather than claiming a known gate or a useful trust offer.
		if len(overlaps) == 0 {
			return nil
		}
		return &assistantwire.PlanStartView{
			Reason:   assistantwire.PlanStartReasonStartAuthorization,
			Overlaps: overlaps,
		}
	}
	start := &assistantwire.PlanStartView{Reason: reason, Overlaps: overlaps}
	if reason != assistantwire.PlanStartReasonStartAuthorization {
		return start
	}
	covered := s.trustCover(ctx)
	for i, task := range p.Tasks {
		if !task.Skipped && !confirmedOverlap[i] && !task.Readonly && !trustedTask(covered, task) {
			start.Remember = append(start.Remember, i)
		}
	}
	return start
}
