package assistant

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// ownerCancellationDecision verifies an existing owner answer. The supervisor
// supplies the exact decision it interprets as cancelling this follow-up; notes
// and agent-created decisions cannot substitute for the owner's recorded choice.
func (s *Service) ownerCancellationDecision(ctx context.Context, t Todo, id string) (db.TodoDecisionRow, error) {
	if s.todoDB() == nil {
		return db.TodoDecisionRow{}, errNoDecisionStore
	}
	rows, err := s.todoDB().ListTodoDecisions(ctx, t.ID, false)
	if err != nil {
		return db.TodoDecisionRow{}, err
	}
	for _, d := range rows {
		d.CreatedAt = d.CreatedAt.UTC()
		if d.ID != id || d.TodoID != t.ID || d.SupersededBy != "" || strings.TrimSpace(d.Choice) == "" ||
			d.CreatedAt.Before(t.CreatedAt.Truncate(time.Microsecond)) || t.ReopenedAt != nil && d.CreatedAt.Before(t.ReopenedAt.Truncate(time.Microsecond)) {
			continue
		}
		if d.Source == db.DecisionCard && d.SourceMessage != "" && d.SourceMachine != "" && d.SourceSession != "" {
			return d, nil
		}
		if d.Source == db.DecisionManual && d.SourceMachine != "" && d.SourceSession != "" {
			// Only an owner decision can replace owner intent; Agent notes
			// cannot manufacture consent or revoke the owner's recorded choice.
			latest := ""
			for i := len(rows) - 1; i >= 0; i-- {
				if rows[i].Source == db.DecisionManual || rows[i].Source == db.DecisionCard || rows[i].Source == db.DecisionThread {
					latest = rows[i].ID
					break
				}
			}
			if latest == d.ID && s.verifiedChatCancellation(ctx, t, d) {
				return d, nil
			}
			continue
		}
		if d.Source != db.DecisionManual || d.SourceMachine != "" || d.SourceSession != "" {
			continue
		}
		if strings.HasPrefix(d.SourceMessage, "inline-answer:") {
			return d, nil
		}
		ask, ok := s.askCopy(t.ID)
		chosen := ask.Chosen
		// Taking the recommended option records AcceptedAt with an empty Chosen.
		if chosen == "" && ask.Response == "" && ask.TextDelivery == "" {
			chosen = ask.Recommend
		}
		if ok && decideAsk(&ask) && !ask.AcceptedAt.IsZero() && !ask.ByDefault && !ask.ByAssistant && !ask.BySupervisor && !ask.Superseded &&
			chosen == d.Choice && ask.Reason == d.Question && !d.CreatedAt.Before(ask.AskedAt.Truncate(time.Microsecond)) && !acceptAskStale(&ask, t) {
			return d, nil
		}
	}
	return db.TodoDecisionRow{}, errors.New("owner_cancel_decision_id needs a current owner answer on this follow-up; an agent note or an unverified manual entry is not an owner cancellation")
}

func (s *Service) ownerAbandonedFollowUp(ctx context.Context, target Todo, f recordedFinding) bool {
	d, ok := f.OwnerAbandonments[target.ID]
	if !ok || d.ID == "" || d.CreatedAt.Before(f.ReportedAt.Truncate(time.Microsecond)) {
		return false
	}
	if target.ReopenedAt != nil && d.CreatedAt.Before(target.ReopenedAt.Truncate(time.Microsecond)) || s.todoDB() == nil {
		return false
	}
	rows, err := s.todoDB().ListTodoDecisions(ctx, target.ID, false)
	if err != nil {
		return false
	}
	if d.Source == db.DecisionManual && d.SourceMachine != "" && d.SourceSession != "" {
		latest := ""
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].Source == db.DecisionManual || rows[i].Source == db.DecisionCard || rows[i].Source == db.DecisionThread {
				latest = rows[i].ID
				break
			}
		}
		if latest != d.ID {
			return false
		}
	}
	return slices.ContainsFunc(rows, func(current db.TodoDecisionRow) bool {
		current.CreatedAt = current.CreatedAt.UTC()
		return reflect.DeepEqual(current, d) && current.SupersededBy == ""
	})
}

// recordFollowUpAbandonment persists the owner's choice on each source finding
// before cancellation. A later close failure leaves an honest, retryable record,
// never a false completed action. Every source supervisor must authorize it.
func (s *Service) recordFollowUpAbandonment(ctx context.Context, self string, t Todo, decisionID string) error {
	current, ok := s.todoNow(t.ID)
	if !ok || !s.canReviewLedger(ctx, self, current, current.Supervision) {
		return errors.New("only the follow-up's current supervisor may record owner cancellation")
	}
	t = current
	received := s.investigationReceivedFindings(t.ID)
	if len(received) == 0 {
		return errors.New("owner_cancel_decision_id applies to a received investigation follow-up")
	}
	if t.Cancelled() {
		for _, r := range received {
			if r.Finding.OwnerAbandonments[t.ID].ID != decisionID || !s.ownerAbandonedFollowUp(ctx, t, r.Finding) {
				return errors.New("the recorded owner cancellation no longer matches this follow-up")
			}
		}
		return nil
	}
	d, err := s.ownerCancellationDecision(ctx, t, decisionID)
	if err != nil {
		return err
	}
	takeoverParents := map[string]string{}
	for _, r := range received {
		parent, ok := s.todoNow(r.ParentID)
		if !ok {
			return fmt.Errorf("only the supervisor of source to-do %s may record owner abandonment", r.ParentID)
		}
		if !s.canReviewLedger(ctx, self, parent, parent.Supervision) {
			sup, allowed := s.findingsTakeoverSupervisor(ctx, self, parent)
			if !allowed {
				return fmt.Errorf("only the supervisor of source to-do %s may record owner abandonment", r.ParentID)
			}
			takeoverParents[r.ParentID] = sup
		}
		if d.CreatedAt.Before(r.Finding.ReportedAt.Truncate(time.Microsecond)) {
			return errors.New("the owner decision predates the received finding")
		}
	}
	for _, r := range received {
		var changed bool
		takeoverSup := takeoverParents[r.ParentID]
		_, _, err := s.updateSupervisionGuarded(ctx, r.ParentID, func(parent Todo) bool {
			child, ok := s.todoNow(t.ID)
			parentAllowed := s.canReviewLedger(ctx, self, parent, parent.Supervision) ||
				takeoverSup != "" && s.isMain(ctx, self) && parent.Supervision != nil && parent.Supervision.Supervisor == takeoverSup
			return ok && s.canReviewLedger(ctx, self, child, child.Supervision) &&
				(child.ReopenedAt == nil || !d.CreatedAt.Before(child.ReopenedAt.Truncate(time.Microsecond))) &&
				parentAllowed
		}, func(v *Supervision) bool {
			if v.Investigation == nil {
				return false
			}
			for i := range v.Investigation.Items {
				f := &v.Investigation.Items[i]
				if f.ID != r.Finding.ID || !f.ReportedAt.Equal(r.Finding.ReportedAt) || f.investigationFinding != r.Finding.investigationFinding || !slices.Contains(f.Disposition.followUpIDs(), t.ID) {
					continue
				}
				if f.OwnerAbandonments == nil {
					f.OwnerAbandonments = make(map[string]db.TodoDecisionRow)
				}
				f.OwnerAbandonments[t.ID] = d
				changed = true
				return true
			}
			return false
		})
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("the source finding changed; read its current binding before cancelling")
		}
	}
	return nil
}
