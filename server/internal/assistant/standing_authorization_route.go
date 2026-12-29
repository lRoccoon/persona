package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func standingCardCandidate(ix proto.Interaction) bool { return cardpolicy.StandingCardCandidate(ix) }

func standingInteractionAction(ix proto.Interaction) (action, target, question string, ok bool) {
	return cardpolicy.StandingInteractionAction(ix)
}

type standingResolution struct {
	grant         StandingAuthorization
	decision      db.TodoDecisionRow
	taskUpdatedAt time.Time
}

type standingInteractionStore interface {
	FinishStandingInteraction(context.Context, string, string, proto.Interaction, proto.Resolution, db.TodoDecisionRow, time.Time) error
	GetTodo(context.Context, string) (*db.TodoRow, error)
}

// approveStandingInteraction answers card ix under one of the owner's standing authorizations, or tells the owner a
// card the judge could not decide; false leaves ix to the other routes.
func (s *Service) approveStandingInteraction(ix proto.Interaction) bool {
	if !standingCardCandidate(ix) {
		return false
	}
	// Runtime-owned local dialogs cannot atomically persist their node-side effect with the manager's decision.
	if !s.fleet.cards.StandingFor(ix) {
		return false
	}
	store, ok := s.store().(standingInteractionStore)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(s.fleet.judgeWait, 5*time.Second))
	defer cancel()
	_, guest, err := s.guestOf(ctx, ix.MachineID, ix.SessionID)
	if err != nil || guest {
		return false
	}
	session, ok := s.session(ctx, ix.MachineID, ix.SessionID)
	if !ok || session.Assistant {
		return false
	}
	cwd := session.Cwd
	if session.WorkspaceCwd != "" {
		cwd = session.WorkspaceCwd
	}
	// A to-do-less Agent a party dispatched (an A2A sub-agent) is read through its custody: its title and directory are the task's.
	task, hasTask := s.taskOf(ctx, ix.MachineID, ix.SessionID)
	taskRow, taskCwd := &db.TodoRow{Title: session.Title}, cwd
	if hasTask {
		if taskRow, err = store.GetTodo(ctx, task.ID); err != nil || taskRow.DoneAt != nil {
			return false
		}
		taskCwd = ""
	} else if !s.dispatchedAgent(ctx, ix.MachineID, ix.SessionID) {
		return false
	}
	task.Title, task.Notes, task.PlanID = taskRow.Title, taskRow.Notes, taskRow.PlanID
	// The interaction's cwd is supplied by the agent; the node's current session directory is authoritative.
	grants, err := s.standingForDirectory(ctx, ix.MachineID, cwd)
	if err != nil {
		s.logf("standing authorization lookup: %v", err)
		return false
	}
	for _, binding := range task.Agents {
		if binding.MachineID == ix.MachineID && binding.SessionID == ix.SessionID && binding.ReleasedAt == nil && binding.DismissedAt == nil {
			taskCwd = binding.Cwd
			break
		}
	}
	if len(grants) == 0 {
		return false
	}
	directories := []string{cwd}
	for _, grant := range grants {
		directories = append(directories, grant.Directory)
	}
	assessment, err := s.assessStandingInteraction(ctx, ix, task.Title+"\n"+task.Notes, directories...)
	if err != nil {
		if _, _, _, plain := standingInteractionAction(ix); !plain {
			// The judge could not decide: the card is the owner's, as the grant promised, and counts as escalated to
			// them (#21628). It waits on no supervisor's ladder (which parks a plan until ask_escalate) and no assistant.
			s.tell(ix)
			return true
		}
		return false
	}
	target, targetsOK := standingCardTarget(ix)
	if !targetsOK || !assessment.WithinTask || !assessment.Complete || !assessment.Proceed {
		return false
	}
	for _, action := range assessment.Actions {
		if !s.standingTaskAllows(ctx, task, action) {
			return false
		}
	}
	question := cardpolicy.StandingCardQuestionText(ix)
	for _, grant := range grants {
		matches, matchErr := s.standingScopeMatches(ctx, ix.MachineID, grant.Directory, taskCwd)
		if matchErr != nil || !matches || !standingAssessmentAllowed(grant, assessment, ix) || !s.standingCardDirectoriesMatch(ctx, ix.MachineID, grant.Directory, cwd, ix) {
			continue
		}
		if !s.standingConditions(ctx, ix.MachineID, cwd, strings.Join(assessment.Actions, ","), target, grant.Conditions) {
			continue
		}
		s.standingMu.Lock()
		// A phone revocation while the condition read was in flight must win. The DB transaction checks again under a row lock.
		current, readErr := s.standingForDirectory(ctx, ix.MachineID, cwd)
		active := readErr == nil && slices.ContainsFunc(current, func(g StandingAuthorization) bool { return g.ID == grant.ID })
		if !active {
			s.standingMu.Unlock()
			continue
		}
		l := s.lang(ctx)
		reason := i18n.T(l, "assistant-standing_authorizations.basis", i18n.Args{"id": grant.ID, "quote": grant.Quote, "source": grant.Source})
		answer := i18n.T(l, "assistant-standing_authorizations.continue")
		r := cardpolicy.StandingCardResolution(ix, assessment.Answers, answer, reason)
		at := decisionNow()
		resolution := &standingResolution{grant: grant, taskUpdatedAt: taskRow.UpdatedAt, decision: db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: task.ID,
			Question: decisionText(question), Choice: decisionText(answer), Reason: decisionText(reason), Source: db.DecisionAgent,
			SourceMachine: ix.MachineID, SourceSession: ix.SessionID, SourceMessage: ix.ID, CreatedAt: at}}
		err := s.resolveWithStanding(ix.ID, r, false, resolution)
		s.standingMu.Unlock()
		if err != nil {
			s.logf("standing authorization %s, interaction %s: %v", grant.ID, ix.ID, err)
			return false
		}
		if task.ID != "" {
			s.decisionsChanged(ctx, task.ID, at)
		}
		s.workEvent(ix.MachineID, ix.SessionID, "standing_authorized", map[string]any{"todo": task.ID, "authorization": grant.ID, "actions": assessment.Actions, "interaction": ix.ID})
		return true
	}
	return false
}

func standingCardPaths(ix proto.Interaction) ([]string, bool) {
	return cardpolicy.StandingCardPaths(ix)
}
func standingCardTarget(ix proto.Interaction) (string, bool) {
	return cardpolicy.StandingCardTarget(ix)
}

func (s *Service) standingCardDirectoriesMatch(ctx context.Context, machine, directory, cwd string, ix proto.Interaction) bool {
	paths, ok := cardpolicy.StandingCardPaths(ix)
	if !ok || !path.IsAbs(cwd) {
		return false
	}
	for _, token := range paths {
		norm, ok := cardpolicy.StandingNormalizePathToken(token, cwd)
		if !ok {
			return false
		}
		var identity proto.RepositoryIdentity
		if s.call(ctx, machine, "git.status", map[string]any{"cwd": norm, "identity_only": true}, &identity) != nil || identity.Version != 1 || !identity.PathResolved || !path.IsAbs(identity.Cwd) {
			return false
		}
		if matches, err := s.standingScopeMatches(ctx, machine, directory, identity.Cwd); err != nil || !matches {
			return false
		}
	}
	return true
}

// Conditions are checked against the current branch's complete PR snapshot, never statements in the asking card.
// Unknown user conditions remain useful instructions, but cannot grant automatic approval.
func (s *Service) standingConditions(ctx context.Context, machine, cwd, action, target string, conditions []string) bool {
	if !cardpolicy.StandingKnownConditions(conditions) {
		return false
	}
	if len(conditions) == 0 && target == "" {
		return true
	}
	var raw json.RawMessage
	if s.call(ctx, machine, "git.pr", map[string]any{"cwd": cwd}, &raw) != nil {
		return false
	}
	headOID, ok := cardpolicy.StandingPRConditionsValid(raw, target, conditions)
	if !ok {
		return false
	}
	if len(conditions) > 0 && cardpolicy.StandingActionRequiresHeadMatch(action) {
		var identity proto.RepositoryIdentity
		if s.call(ctx, machine, "git.status", map[string]any{"cwd": cwd, "identity_only": true}, &identity) != nil || identity.Version != 1 || identity.HeadOID == "" || identity.HeadOID != headOID {
			return false
		}
	}
	return true
}

func (s *Service) persistStandingInteraction(card *cardbook.Card, ix proto.Interaction, r proto.Resolution, a *standingResolution) error {
	st, ok := s.store().(standingInteractionStore)
	var err error
	if !ok {
		err = fmt.Errorf("standing authorization outcome store unavailable")
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
		defer cancel()
		err = st.FinishStandingInteraction(ctx, standingAuthorizationsKey, a.grant.ID, ix, r, a.decision, a.taskUpdatedAt)
	}
	s.fleet.cards.Saved(card, err)
	return err
}

func standingTaskForbids(text, action string) bool {
	return cardpolicy.StandingTaskForbids(text, action)
}

func (s *Service) standingTaskAllows(ctx context.Context, task Todo, action string) bool {
	if standingTaskForbids(task.Title+"\n"+task.Notes, action) {
		return false
	}
	st := s.todoDB()
	if task.ID == "" || st == nil { // a dispatched Agent without a to-do has no decisions or plan to narrow it
		return task.ID == ""
	}
	decisions, err := st.ListTodoDecisions(ctx, task.ID, false)
	if err != nil {
		return false
	}
	for _, decision := range decisions {
		if standingTaskForbids(decision.Question+"\n"+decision.Choice+"\n"+decision.Reason, action) {
			return false
		}
	}
	if task.PlanID == "" {
		return true
	}
	plan, err := s.loadPlan(ctx, task.PlanID)
	if err != nil || plan == nil {
		return false
	}
	for _, entry := range plan.Tasks {
		if entry.TodoID == task.ID {
			return !entry.Readonly
		}
	}
	return false
}
