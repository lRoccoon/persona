package assistant

import (
	"context"
	"fmt"
	"maps"
	"sort"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type TaskCard = assistantwire.TaskCard

// taskCards projects only task-related feed events. A since page may not contain
// the original plan, so resolve its durable todo binding in one batch rather than
// giving a later receipt another identity. Failed reads leave the projection null
// and preserve the existing feed response and the client's last known cards.
func (s *Service) taskCards(ctx context.Context, items []FeedItem, feedPlans map[string]*TaskPlan, activeTodos ...string) ([]TaskCard, error) {
	plans := feedPlans
	if plans == nil {
		plans = make(map[string]*TaskPlan)
	}
	planRefs, todoRefs := map[string]bool{}, map[string]bool{}
	for _, id := range activeTodos {
		todoRefs[id] = true
	}
	for _, it := range items {
		switch it.Kind {
		case feedPlan:
			planRefs[it.Ref] = true
		case feedTask, feedReceipt, feedReport, feedReview:
			todoRefs[it.Ref] = true
		}
	}
	if len(planRefs)+len(todoRefs) == 0 {
		return []TaskCard{}, nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	eventPlans := maps.Clone(planRefs)
	todos := map[string]Todo{}
	s.todos.mu.RLock()
	for id, t := range s.todos.todos {
		if todoRefs[id] || planRefs[t.PlanID] {
			todos[id] = copyTodoLocked(t)
		}
	}
	s.todos.mu.RUnlock()
	for _, t := range todos {
		if t.PlanID != "" {
			planRefs[t.PlanID] = true
		}
	}
	var missing []string
	for id := range planRefs {
		if plans[id] == nil && !eventPlans[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		rows, err := s.tasks.planBook.ByID(ctx, s.store(), missing)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			plans[row.ID] = planFromRow(row)
		}
	}

	// Read each machine once, not once per card or linked Agent. A feed page may
	// contain hundreds of events from the same computer.
	machines := map[string]map[string]proto.Session{}
	var machineErr error
	agentsFor := func(t Todo) []proto.Session {
		var agents []proto.Session
		for _, a := range t.Agents {
			if a.ReleasedAt != nil || a.DismissedAt != nil {
				continue
			}
			list, known := machines[a.MachineID]
			if !known {
				list = map[string]proto.Session{}
				rows, err := s.sessions(ctx, a.MachineID)
				if err != nil {
					machineErr = err
				}
				for _, row := range rows {
					list[row.SessionID] = row
				}
				machines[a.MachineID] = list
			}
			if row, ok := list[a.SessionID]; ok {
				agents = append(agents, row)
			}
		}
		return agents
	}
	cards := map[string]TaskCard{}
	for id := range planRefs {
		p := plans[id]
		if p == nil {
			// Do not invent a new todo-only identity after losing its plan.
			continue
		}
		for index, task := range p.Tasks {
			if task.Skipped {
				continue
			}
			if !eventPlans[id] && !todoRefs[task.TodoID] {
				continue
			}
			if t, ok := todos[task.TodoID]; ok && t.PlanID != "" && t.PlanID != id {
				// A reused task belongs to its current plan, not both old and new slots.
				continue
			}
			card := TaskCard{ID: fmt.Sprintf("plan:%s:%d", id, index), PlanID: id, Index: &index,
				TodoID: task.TodoID, At: p.CreatedAt, UpdatedAt: p.UpdatedAt, State: "not_started"}
			if p.State == planDismissed {
				card.State = "cancelled"
			} else if p.State == planStarted && !task.PermissionDeferred && !task.Placement.isPending() {
				card.State = "working"
			}
			if task.Error != "" || task.Placement.isFailed() {
				card.State = "failed"
				if card.Reason == "" && task.Placement.isFailed() {
					card.Reason = firstNonEmpty(task.Placement.Error, task.Placement.Reason)
				}
			}
			if t, ok := todos[task.TodoID]; ok {
				taskCardState(&card, t, agentsFor(t))
				if task.Queue == nil && task.Placement.isFailed() && card.State == "not_started" {
					card.State = "failed"
					if card.Reason == "" {
						card.Reason = firstNonEmpty(task.Placement.Error, task.Placement.Reason)
					}
				}
			}
			// A task parked by the admission gate has no agent yet, so the todo alone reads "not started": show it as
			// waiting (the hub will retry it) with the gate's reason (#6909).
			if task.Queue != nil && card.State != "cancelled" && card.State != "done" && card.State != "accepted" {
				card.State = "waiting"
				card.Reason = i18n.T(s.lang(ctx), "assistant-tasks.admission_queued", i18n.Args{
					"reason": task.queueReason()})
				if task.Queue.Claimed || task.Queue.Key == requestGateKey || task.Queue.Key == workspaceQueueKey || task.Queue.Key == blockerWaitQueueKey {
					card.Reason = task.queueReason()
				}
				if reason := s.placementWaitReason(ctx, &task); reason != "" {
					card.Reason = reason
				}
				if task.Queue.Key != pendingPlacementQueueKey {
					card.UpdatedAt = task.Queue.NextAt
				}
			}
			cards[card.ID] = card
		}
	}
	for id := range todoRefs {
		t, ok := todos[id]
		if !ok || t.PlanID != "" {
			continue
		}
		card := TaskCard{ID: "todo:" + id, TodoID: id, At: t.CreatedAt, UpdatedAt: t.UpdatedAt}
		taskCardState(&card, t, agentsFor(t))
		cards[card.ID] = card
	}
	if machineErr != nil {
		return nil, machineErr
	}
	return feed.ProjectCards(items, cards), nil
}

func taskCardState(card *TaskCard, t Todo, agents []proto.Session) {
	card.State = taskState(t, agents)
	if t.DoneAt != nil && t.Supervision != nil && t.Supervision.state(t) == reviewAccepted && !t.Cancelled() {
		card.State = "accepted"
	}
	if t.UpdatedAt.After(card.UpdatedAt) {
		card.UpdatedAt = t.UpdatedAt
	}
	if v := t.Supervision; v != nil {
		if v.UpdatedAt.After(card.UpdatedAt) {
			card.UpdatedAt = v.UpdatedAt
		}
		if v.Progress != nil && v.Progress.At.After(card.UpdatedAt) {
			card.UpdatedAt = v.Progress.At
		}
	}
	for _, agent := range agents {
		if agent.UpdatedAt.After(card.UpdatedAt) {
			card.UpdatedAt = agent.UpdatedAt
		}
	}
}
