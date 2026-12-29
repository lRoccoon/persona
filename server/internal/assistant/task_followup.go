package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
)

// Only a confirmed send from this task's supervisor resets its unattended-stop clock.
func (s *Service) noteTaskFollowup(ctx context.Context, self, mid, sid string) {
	t, ok := s.taskOf(ctx, mid, sid)
	if !ok || t.Supervision == nil || t.Supervision.Supervisor != self {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	s.supervise.writeMu.Lock()
	defer s.supervise.writeMu.Unlock()
	t, ok = s.todoNow(t.ID)
	if !ok || t.DoneAt != nil || t.Supervision == nil || t.Supervision.Supervisor != self {
		return
	}
	now := time.Now().UTC()
	v := t.Supervision.clone()
	v.FollowedUpAt = &now
	// UpdatedAt identifies the review round. A send is follow-up, not a new review.
	if st := s.supervisionDB(); st != nil && s.todoDB() != nil {
		if err := records.SaveReviews(ctx, st, v.row(t.ID), &v.Reviews); err != nil {
			s.logf("task %s: record supervisor follow-up: %v", t.ID, err)
			return
		}
	}
	s.todos.mu.Lock()
	if cur := s.todos.todos[t.ID]; cur != nil && cur.Supervision != nil {
		next := cur.Supervision.clone()
		next.FollowedUpAt = &now
		next.Reviews = v.Reviews
		cur.Supervision = next
	}
	s.todos.mu.Unlock()
	s.todosChanged(ctx)
}

func (s *Service) isSupervisorDirectiveSender(ctx context.Context, self string, t Todo) bool {
	if self == "" || t.Supervision == nil {
		return false
	}
	if t.Supervision.Supervisor == self || s.backgroundSupervises(ctx, self, t) {
		return true
	}
	if t.Supervision.Supervisor != "" {
		return false
	}
	cfg := s.settings(ctx)
	return s.effectiveSupervisor(ctx, cfg, t) == self || cfg.Main == "" && t.Origin == self
}

// noteSupervisorDirective records the directive timestamp for a confirmed supervisor agent_send to agent mid/sid
// and retracts that agent's pending/queued sigIdle or sigReport signals belonging to the prior/same turn. Another
// agent of the task keeps what it said (#48903); a task's only agent stands for the whole task.
func (s *Service) noteSupervisorDirective(ctx context.Context, self, mid, sid string, sentAt time.Time) {
	t, ok := s.taskOf(ctx, mid, sid)
	if !ok || !s.isSupervisorDirectiveSender(ctx, self, t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	agent := supervisequeue.ScopedTurnAgent(len(t.Agents), s.canonical(mid), sid)
	s.recordTurnDirective(ctx, t.ID, agent, sentAt)
	if !s.retractSupervisedTurnSignals(ctx, t.ID, supervisequeue.DirectiveRetraction(agent, sentAt)) {
		s.logf("task %s: could not retire turn signals before supervisor directive; durable forms stay for retry", t.ID)
	}
}
