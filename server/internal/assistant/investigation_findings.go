package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/aisearch"
	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/matter/gate"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/orphans"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxInvestigationFindings   = 30
	findingOwnerDecisionPrefix = taskapp.FindingOwnerDecisionPrefix
)

// searchTitleOf is a conversation's title as chat search shows it.
func searchTitleOf(c proto.Session, main string) string { return aisearch.SessionTitle(c, main) }

type investigationFinding struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Next    string `json:"next"`
	Source  string `json:"source"`
}
type findingDisposition struct {
	ID         string   `json:"id"`
	FollowUp   string   `json:"follow_up_todo_id,omitempty"`
	FollowUps  []string `json:"follow_up_todo_ids,omitempty"`
	WaitTarget string   `json:"wait_target,omitempty"`
	Done       string   `json:"done_evidence,omitempty"`
	Drop       string   `json:"owner_drop_decision_id,omitempty"`
	NeedsUser  string   `json:"needs_user_todo_id,omitempty"`
	DoneScoped bool     `json:"done_scoped,omitempty"` // evidence bound to the finding when done_when hits its cap (#33522)
}
type findingReview struct {
	Version                        uint64               `json:"version"`
	Dispositions                   []findingDisposition `json:"dispositions,omitempty"`
	ReportChannelUnavailableReason string               `json:"report_channel_unavailable_reason,omitempty"`
	Findings                       *[]json.RawMessage   `json:"findings,omitempty"`
}
type recordedFinding struct {
	investigationFinding
	Disposition         findingDisposition            `json:"disposition,omitempty"`
	ReportedAt          time.Time                     `json:"reported_at"`
	OwnerAbandonments   map[string]db.TodoDecisionRow `json:"owner_abandoned_follow_ups,omitempty"`
	DeletedAbandonments map[string]string             `json:"deleted_abandoned_follow_ups,omitempty"`
}

func (f recordedFinding) deletedOwnerAbandonment(id string) bool {
	return taskapp.DeletedOwnerAbandonmentValid(f.OwnerAbandonments[id], f.DeletedAbandonments[id], f.ReportedAt)
}

// A nil report is the ordinary single-scope flow. Version zero with Required=true
// means the task was opted into investigation reports and the worker has not declared
// its findings yet.
type investigationFindings struct {
	Version                  uint64                  `json:"version"`
	Confirmed                uint64                  `json:"confirmed,omitempty"`
	Round                    int                     `json:"round"`
	Stale                    bool                    `json:"stale,omitempty"`
	Required                 bool                    `json:"required,omitempty"`
	SupervisorRecorded       bool                    `json:"supervisor_recorded,omitempty"`
	ChannelUnavailableReason string                  `json:"channel_unavailable_reason,omitempty"`
	ReportedAt               time.Time               `json:"reported_at,omitzero"`
	RestartAt                time.Time               `json:"user_check_restart_at,omitzero"`
	Worker                   SessionRef              `json:"worker,omitzero"`
	Items                    []recordedFinding       `json:"items"`
	Rejections               *closeoutgate.Rejection `json:"closeout_rejections,omitempty"`
}

func (r *investigationFindings) clone() *investigationFindings {
	if r == nil {
		return nil
	}
	copy := *r
	copy.Items = slices.Clone(r.Items)
	for i := range copy.Items {
		copy.Items[i].OwnerAbandonments = maps.Clone(copy.Items[i].OwnerAbandonments)
		copy.Items[i].DeletedAbandonments = maps.Clone(copy.Items[i].DeletedAbandonments)
	}
	copy.Rejections = r.Rejections.Clone()
	return &copy
}

func cleanInvestigationFindings(in []json.RawMessage) ([]investigationFinding, error) {
	out := make([]investigationFinding, 0, len(in))
	if err := lifecycleapi.DecodeInvestigationFindings(in, maxInvestigationFindings, func(id, summary, next, source string) {
		out = append(out, investigationFinding{ID: id, Summary: summary, Next: next, Source: source})
	}); err != nil {
		return nil, err
	}
	return out, nil
}
func hasFindingDropOption(options []DecisionOption) bool {
	return slices.ContainsFunc(options, func(o DecisionOption) bool { return len(o.DropsFindings) > 0 })
}

// Recheck at settlement too. A new report can reuse an ID while a card is open.
func validateFindingDropOptions(t Todo, options []DecisionOption, asked time.Time) error {
	v := t.Supervision
	if v == nil || v.Investigation == nil || !v.Investigation.current(t, v) {
		return errors.New("drops_findings requires a current investigation report")
	}
	return lifecycleapi.ValidateFindingDropScope(taskapp.FindingDropScope(options), func(id string) bool {
		return slices.ContainsFunc(v.Investigation.Items, func(f recordedFinding) bool {
			return f.ID == id && (asked.IsZero() || !f.ReportedAt.Truncate(time.Microsecond).After(asked))
		})
	})
}

func (d findingDisposition) followUpIDs() []string {
	if len(d.FollowUps) > 0 {
		return d.FollowUps
	}
	if d.FollowUp != "" {
		return []string{d.FollowUp}
	}
	return nil
}
func (r *investigationFindings) currentGeneration(t Todo, v *Supervision) bool {
	return taskapp.InvestigationReportCurrentGeneration(r.Version, r.Round, v.Round, r.ReportedAt, r.RestartAt, t.ReopenedAt, r.Worker.MachineID, r.Worker.SessionID, len(t.Agents), func(i int) (bool, time.Time, string, string) {
		a := t.Agents[i]
		return a.active(), a.LinkedAt, a.MachineID, a.SessionID
	})
}
func (r *investigationFindings) current(t Todo, v *Supervision) bool {
	return !r.Stale && r.currentGeneration(t, v)
}

// Successive reports add and update findings by id; omitting an earlier finding
// never removes it. A changed finding has to be disposed of again.
func (s *Service) recordInvestigationFindings(ctx context.Context, t Todo, worker SessionRef, in []investigationFinding, now time.Time) (uint64, error) {
	turn := s.accept.BeginTurn(t.ID)
	defer turn.End()
	readonly, readErr := s.readonlyStage(ctx, t.ID)
	if readErr != nil {
		return 0, readErr
	}
	var version uint64
	var blocked error
	_, _, err := s.updateSupervisionGuardedAt(ctx, t.ID, now, func(cur Todo) bool {
		if cur.closedForGood() || s.activeTodoOf(worker.MachineID, worker.SessionID) != cur.ID {
			blocked = errors.New("the task is no longer open for this reporting Agent")
			return false
		}
		return true
	}, func(v *Supervision) bool {
		if v.Investigation == nil && readonly {
			v.Investigation = &investigationFindings{Required: true, Items: []recordedFinding{}}
		}
		if v.Investigation == nil {
			if len(in) == 0 {
				return false
			}
			blocked = supervisequeue.ErrFindingsRequireOptIn
			return false
		}
		r := v.Investigation
		current, _ := s.todoNow(t.ID)
		if !r.ReportedAt.IsZero() && now.Before(r.ReportedAt) {
			blocked = errors.New("a newer investigation report is already recorded")
			return false
		}
		version = r.Version
		changed := !r.current(current, v) || r.Worker != worker
		for _, f := range in {
			i := slices.IndexFunc(r.Items, func(item recordedFinding) bool { return item.ID == f.ID })
			if i >= 0 && r.Items[i].investigationFinding == f {
				continue
			}
			next := recordedFinding{investigationFinding: f, ReportedAt: now.UTC()}
			if i >= 0 {
				r.Items[i] = next
			} else {
				r.Items = append(r.Items, next)
			}
			changed = true
		}
		if len(r.Items) > maxInvestigationFindings {
			blocked = fmt.Errorf("this report already holds %d investigation findings", maxInvestigationFindings)
			return false
		}
		if !changed {
			return false
		}
		version++
		r.RestartAt = time.Time{}
		r.Version, r.Round, r.ReportedAt, r.Worker, r.Stale = version, v.Round, now.UTC(), worker, false
		// A later empty array cannot erase or confirm an earlier finding.
		if len(r.Items) == 0 {
			r.Confirmed = version
			r.Items = []recordedFinding{}
		}
		v.Investigation = r
		return true
	})
	if err != nil {
		return 0, err
	}
	return version, blocked
}
func (r *investigationFindings) unreportedEmpty() bool {
	return r == nil || closeoutgate.UnreportedInvestigation(r.Version, r.Confirmed, r.Round, r.Stale, r.Required, r.Items != nil, r.ReportedAt, r.Worker.MachineID, r.Worker.SessionID, len(r.Items))
}
func (r *investigationFindings) review(t Todo, v *Supervision, in findingReview, allowStale bool) error {
	if r.unreportedEmpty() {
		return errors.New("this task has no investigation findings report to review")
	}
	if r.Version == 0 || r.Version != in.Version || (!r.current(t, v) && !allowStale) {
		return errors.New("the investigation findings changed or have not been reported for this round. Review the current version")
	}
	wasStale := !r.current(t, v)
	ids := make([]string, len(r.Items))
	for i, f := range r.Items {
		ids[i] = f.ID
	}
	waitIDs, missing, err := taskapp.ReviewFindingDispositions(ids, len(in.Dispositions),
		func(i int) (string, string, []string, string, string, string, string) {
			d := in.Dispositions[i]
			return d.ID, d.FollowUp, d.FollowUps, d.WaitTarget, d.Done, d.Drop, d.NeedsUser
		},
		func(idx int, followUp string, followUps []string, waitTarget, done, drop, needsUser string) {
			r.Items[idx].Disposition = findingDisposition{ID: ids[idx], FollowUp: followUp, FollowUps: followUps, WaitTarget: waitTarget, Done: done, Drop: drop, NeedsUser: needsUser}
		})
	if err != nil {
		return err
	}
	if err := lifecycleapi.ValidateReviewedFindings(wasStale, waitIDs, missing); err != nil {
		return err
	}
	if wasStale {
		r.Stale, r.Round = false, v.Round
		r.ReportedAt = taskapp.StaleReportFloor(r.ReportedAt, t.ReopenedAt, len(t.Agents), func(i int) (bool, time.Time) {
			return t.Agents[i].active(), t.Agents[i].LinkedAt
		})
	}
	r.Confirmed = in.Version
	return nil
}
func sameActiveAgents(a, b []TodoAgent) bool {
	return slices.EqualFunc(a, b, func(a, b TodoAgent) bool {
		return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.LinkedAt.Equal(b.LinkedAt)
	})
}
func (s *Service) todoAgentPositivelyStopped(ctx context.Context, a TodoAgent) bool {
	list, err := s.sessions(ctx, a.MachineID)
	if err != nil {
		return false
	}
	matched := false
	for _, c := range list {
		if !sessionNamesID(c, a.SessionID) {
			continue
		}
		matched = true
		if !(c.Archived || switchStopped(c)) {
			return false
		}
	}
	if matched {
		return true
	}
	return s.todoAgentConfirmedMissing(ctx, a)
}
func orphanCoversAgent(o orphans.Observation, a TodoAgent) bool {
	return taskapp.OrphanCoversAgent(o.Key(), a.MachineID, a.SessionID)
}
func (s *Service) todoAgentLiveListed(ctx context.Context, a TodoAgent) bool {
	return s.todoAgentLiveListedAt(ctx, a, false, orphans.Observation{}, time.Now())
}
func (s *Service) todoAgentLiveListedAt(ctx context.Context, a TodoAgent, hasOrphan bool, o orphans.Observation, now time.Time) bool {
	if !slices.ContainsFunc(s.devices(ctx), func(d Device) bool { return d.ID == a.MachineID && d.Reachable }) {
		return true
	}
	connected := s.models().DeviceConnectedAt(a.MachineID)
	if lifecycleapi.AgentReconnectWaitOpen(connected, o.Observed(), now, orphanReconnectWait, hasOrphan) {
		return true
	}
	list, err := s.sessions(ctx, a.MachineID)
	if err != nil {
		return true
	}
	matched := false
	for _, c := range list {
		if !sessionNamesID(c, a.SessionID) {
			continue
		}
		matched = true
		if !(c.Archived || switchStopped(c)) &&
			agentGone(orphanAgent{machine: a.MachineID, session: a.SessionID, reachable: true, listed: true, c: c, connected: connected}, now) == "" {
			return true
		}
	}
	if matched {
		return false
	}
	if s.todoAgentConfirmedMissing(ctx, a) {
		return false
	}
	if hasOrphan && (o.Reason() == orphanClosed || o.Reason() == orphanError) && orphanCoversAgent(o, a) &&
		agentGone(orphanAgent{machine: a.MachineID, session: a.SessionID, reachable: true, listed: false, connected: connected}, now) == orphanClosed {
		return false
	}
	return true
}

// investigationWorkerGone reports whether open to-do t currently has no active Agent
// that can produce a fresh findings report. It returns the active-agent snapshot so
// callers can re-check under the todo write lock that no replacement Agent was linked.
// Live or unreachable Agents stay fail-closed.
func (s *Service) investigationWorkerGone(ctx context.Context, t Todo) ([]TodoAgent, bool) {
	active := activeTodoAgents(t)
	if len(active) == 0 {
		return active, true
	}
	if !slices.ContainsFunc(active, func(a TodoAgent) bool { return !s.todoAgentPositivelyStopped(ctx, a) }) {
		return active, true
	}
	o, ok := s.orphans.Snapshot(t.ID)
	if !ok || (o.Reason() != orphanClosed && o.Reason() != orphanError) {
		return nil, false
	}
	now := time.Now()
	for _, a := range active {
		if !o.Since().IsZero() && a.LinkedAt.After(o.Since()) || !orphanCoversAgent(o, a) || s.todoAgentLiveListedAt(ctx, a, true, o, now) {
			return nil, false
		}
	}
	return active, true
}
func (t Todo) hasStaleInvestigationReport() bool {
	return t.DoneAt == nil && t.Supervision != nil && t.Supervision.Investigation != nil && t.Supervision.Investigation.Version > 0 && t.Supervision.Investigation.Stale
}
func (s *Service) checkStaleInvestigationCancelWorkers(ctx context.Context, t Todo) ([]TodoAgent, bool) {
	if t.DoneAt != nil || t.Supervision == nil || t.Supervision.Investigation.unreportedEmpty() || t.hasStaleInvestigationReport() || t.Supervision.Investigation.current(t, t.Supervision) {
		return nil, false
	}
	return s.investigationWorkerGone(ctx, t)
}

// Cancellation ends the investigation without claiming its findings were resolved.
// Findings received from another investigation remain protected by the caller.
func currentInvestigationCancelAllowed(t Todo) bool {
	return t.DoneAt == nil && t.Supervision != nil && t.Supervision.Investigation != nil &&
		t.Supervision.Investigation.current(t, t.Supervision)
}
func staleInvestigationCancelAllowed(cur Todo, checked []TodoAgent, workersGone bool) bool {
	return cur.hasStaleInvestigationReport() ||
		(workersGone && cur.Supervision != nil && cur.Supervision.Investigation != nil &&
			!cur.Supervision.Investigation.current(cur, cur.Supervision) &&
			sameActiveAgents(activeTodoAgents(cur), checked))
}
func todoHasChildrenLocked(book map[string]*Todo, id string) bool {
	if id == "" {
		return false
	}
	for _, t := range book {
		if t != nil && t.PartOf == id {
			return true
		}
	}
	return false
}
func followUpFactWithChildren(parent, target Todo, hasChildren bool) closeoutgate.FollowUp {
	doneWhen, criteria := []string(nil), []db.TodoCriterion(nil)
	var resumedAt *time.Time
	if target.Supervision != nil {
		doneWhen, criteria, resumedAt = target.Supervision.DoneWhen, target.Supervision.Criteria, target.Supervision.ResumedAt
	}
	return closeoutgate.NewFollowUp(target.ID, parent.ID, target.PartOf, target.Title, target.Notes, target.DoneBy, target.StartError, doneWhen, criteria, target.After, target.DoneAt, target.Cancelled(), target.isConcern(), target.Supervision != nil && target.Supervision.Supervisor != "").WithBindRoot(parent.PartOf).WithCycleTimes(target.ReopenedAt, resumedAt).WithHasChildren(hasChildren)
}
func followUpFact(s *Service, parent, target Todo) closeoutgate.FollowUp {
	hasChildren := false
	if s != nil {
		s.todos.mu.RLock()
		hasChildren = todoHasChildrenLocked(s.todos.todos, target.ID)
		s.todos.mu.RUnlock()
	}
	return followUpFactWithChildren(parent, target, hasChildren)
}
func (s *Service) investigationActionCovered(ctx context.Context, parent Todo, f recordedFinding, closing bool) bool {
	ids := f.Disposition.followUpIDs()
	for _, id := range ids {
		target, ok := s.todoNow(id)
		if !ok {
			if !f.deletedOwnerAbandonment(id) {
				return false
			}
			continue
		}
		abandoned := s.ownerAbandonedFollowUp(ctx, target, f)
		if abandoned && target.DoneAt == nil ||
			!followUpFact(s, parent, target).OpenCovered(closing || parent.DoneAt != nil, f.Next) && !(target.Cancelled() && abandoned) {
			return false
		}
	}
	return len(ids) > 0
}

// A pending finding can open a decision on a linked piece without starting another Agent.
func (s *Service) investigationDecisionPiece(ctx context.Context, self string, child Todo, question string) bool {
	parent, ok := s.todoNow(child.PartOf)
	return ok && parent.DoneAt == nil && parent.Supervision != nil && parent.Supervision.Investigation != nil &&
		s.canReviewLedger(ctx, self, parent, parent.Supervision) &&
		slices.ContainsFunc(parent.Supervision.Investigation.Items, func(f recordedFinding) bool { return f.Next == question })
}
func (s *Service) investigationDecisionMatches(ctx context.Context, parent Todo, f recordedFinding, allowOpen bool) bool {
	target, ok := s.todoNow(f.Disposition.NeedsUser)
	if !ok || target.ID == parent.ID || target.PartOf != parent.ID || target.Cancelled() {
		return false
	}
	ask, ok := s.accept.Ask(target.ID)
	if !ok || !ask.IsDecision() || ask.Superseded || ask.Stale(taskFacts(target)) ||
		(ask.Reason != f.Next && ask.Headline != f.Next) || ask.AskedAt.Before(f.ReportedAt.Truncate(time.Microsecond)) {
		return false
	}
	if allowOpen && target.Supervision.state(target) == reviewNeedsUser && ask.Open(taskFacts(target)) {
		return true
	}
	if ask.AcceptedAt.IsZero() {
		return false
	}
	decisions, err := lifecycleapi.LiveDecisions(ctx, s.todoDB(), target.ID, errNoDecisionStore)
	return err == nil && lifecycleapi.DecisionMatchesFinding(decisions, f.Next, ask.Headline, ask.Reason, ask.AskedAt, ask.ByDefault)
}
func findingActionMet(v *Supervision, next string) bool {
	return v != nil && taskapp.FindingActionMet(v.Criteria, next)
}
func (s *Service) findingDoneCovered(parent Todo, v *Supervision, next string) bool {
	if findingActionMet(v, next) {
		return true
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, target := range s.todos.todos {
		if target != nil && followUpFactWithChildren(parent, *target, todoHasChildrenLocked(s.todos.todos, target.ID)).CompletedMet(next) {
			return true
		}
	}
	return false
}
func (s *Service) investigationDropRecorded(ctx context.Context, id string, f recordedFinding) bool {
	decisions, err := lifecycleapi.LiveDecisions(ctx, s.todoDB(), id, errNoDecisionStore)
	return err == nil && lifecycleapi.DropDecisionRecorded(decisions, f.Disposition.Drop, f.ID, f.ReportedAt)
}

// hasLaterWorkerAgent reports whether any Agent record on t (including released or
// dismissed replacement workers) was linked after r.ReportedAt by a different session.
func hasLaterWorkerAgent(t Todo, r *investigationFindings) bool {
	return taskapp.HasLaterWorkerAgent(r.ReportedAt, r.Worker.MachineID, r.Worker.SessionID, len(t.Agents), func(i int) (time.Time, string, string) {
		return t.Agents[i].LinkedAt, t.Agents[i].MachineID, t.Agents[i].SessionID
	})
}
func confirmedStaleFindingsEligible(t Todo, v *Supervision, r *investigationFindings) bool {
	if v == nil || r == nil || !r.Stale || r.Version == 0 || r.Confirmed != r.Version {
		return false
	}
	state := v.state(t)
	if state != reviewUserCheck && state != reviewAccepted {
		return false
	}
	return r.currentGeneration(t, v) && !hasLaterWorkerAgent(t, r)
}

// probeConfirmedStaleWorkers runs the network-bound worker-liveness check strictly
// OUTSIDE s.todos.writing and s.supervise.writeMu, returning the active-agent snapshot
// for locked verification in confirmedStaleFindingsCoveredLocked.
func (s *Service) probeConfirmedStaleWorkers(ctx context.Context, t Todo) ([]TodoAgent, bool) {
	if t.Supervision == nil || !confirmedStaleFindingsEligible(t, t.Supervision, t.Supervision.Investigation) {
		return nil, false
	}
	checkCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return s.investigationWorkerGone(checkCtx, t)
}

func (s *Service) staleFollowUpsResolved(ctx context.Context, parent Todo, f recordedFinding) bool {
	for _, id := range f.Disposition.followUpIDs() {
		target, ok := s.todoNow(id)
		if !ok && !f.deletedOwnerAbandonment(id) ||
			ok && !followUpFact(s, parent, target).StaleResolved(f.Next, target.Cancelled() && s.ownerAbandonedFollowUp(ctx, target, f)) {
			return false
		}
	}
	return true
}

// confirmedStaleFindingsCoveredLocked reports whether a stale investigation report whose
// recorded version was already confirmed by the supervisor is in user_check/accepted,
// has no live or replacement worker left (verified against the pre-probed snapshot),
// and every finding is already durably resolved. It performs ZERO network RPCs.
func (s *Service) confirmedStaleFindingsCoveredLocked(ctx context.Context, t Todo, v *Supervision, r *investigationFindings, checked []TodoAgent, workersGone bool) bool {
	if !workersGone || !confirmedStaleFindingsEligible(t, v, r) || !sameActiveAgents(activeTodoAgents(t), checked) {
		return false
	}
	for _, f := range r.Items {
		d := f.Disposition
		switch {
		case d.Done != "" && (s.findingDoneCovered(t, v, f.Next) || d.DoneScoped):
		case len(d.followUpIDs()) > 0 && s.staleFollowUpsResolved(ctx, t, f):
		case d.NeedsUser != "" && s.investigationDecisionMatches(ctx, t, f, false):
		case d.Drop != "" && s.investigationDropRecorded(ctx, t.ID, f):
		default:
			return false
		}
	}
	return true
}
func (s *Service) investigationTransitionError(ctx context.Context, t Todo, v *Supervision, park *ParkEvidence) error {
	return s.investigationTransitionErrorWithProbe(ctx, t, v, park, nil, false)
}
func (s *Service) investigationTransitionErrorWithProbe(ctx context.Context, t Todo, v *Supervision, park *ParkEvidence, checked []TodoAgent, workersGone bool) error {
	if v == nil || v.Investigation.unreportedEmpty() {
		return nil
	}
	r := v.Investigation
	if (!r.current(t, v) || r.Confirmed != r.Version) && !(r.Version > 0 && park != nil && closeoutgate.SupervisorParkBypassesReviewGate(park.SupervisorInitiated)) { // explicit supervisor park may leave an unconfirmed report open (#33522)
		if park == nil && s.confirmedStaleFindingsCoveredLocked(ctx, t, v, r, checked, workersGone) {
			return nil
		}
		return lifecycleapi.InvestigationTransitionError(s.investigationSupervisorName(ctx, v), true, nil)
	}
	hasExtPark, parkTarget := park != nil && park.NextActor == nextActorExternal && park.InteractionID == "", ""
	if hasExtPark {
		parkTarget = park.Target
	}
	missing, parkCoversOne := taskapp.CollectUndisposedFindings(len(r.Items), hasExtPark, parkTarget, func(i int) (string, string, string, bool) {
		f := r.Items[i]
		d := f.Disposition
		covered := d.Done != "" && (s.findingDoneCovered(t, v, f.Next) || d.DoneScoped) ||
			len(d.followUpIDs()) > 0 && s.investigationActionCovered(ctx, t, f, park == nil) ||
			d.NeedsUser != "" && s.investigationDecisionMatches(ctx, t, f, true) ||
			d.Drop != "" && s.investigationDropRecorded(ctx, t.ID, f)
		return f.ID, f.Summary, d.WaitTarget, covered
	})
	if gate.Disposed(len(r.Items), len(missing)) {
		return nil
	}
	if park != nil && (park.SupervisorInitiated || parkCoversOne) {
		return nil
	}
	return lifecycleapi.InvestigationTransitionError(s.investigationSupervisorName(ctx, v), false, missing)
}

func (s *Service) investigationAggregateError(ctx context.Context, t Todo, v *Supervision, checks []ReviewCheck) error {
	if v == nil || v.Investigation == nil || !v.Investigation.current(t, v) || v.Investigation.Confirmed != v.Investigation.Version { // stale/unconfirmed keep the write-boundary transition
		return nil
	}
	if gaps := s.investigationFindingGaps(ctx, t, v, v.Investigation.Items, checks); len(gaps) > 0 {
		return errors.New(closeoutgate.Aggregate(closeoutgate.Gap{}, gaps, nil))
	}
	return nil
}
func (s *Service) investigationFindingGaps(ctx context.Context, t Todo, v *Supervision, items []recordedFinding, checks []ReviewCheck) []closeoutgate.Gap {
	var gaps []closeoutgate.Gap
	for _, f := range items {
		gaps = append(gaps, closeoutgate.ForFinding(s.findingCloseoutFacts(ctx, t, v, f, checks))...)
	}
	return gaps
}
func (s *Service) findingCloseoutFacts(ctx context.Context, t Todo, v *Supervision, f recordedFinding, checks []ReviewCheck) closeoutgate.Facts {
	d := f.Disposition
	b := closeoutgate.NewFacts(f.ID, f.Summary, f.Next).BriefClosed(t.DoneAt != nil)
	switch {
	case d.Done != "":
		b.Done(d.Done)
		scoped := taskapp.FindingDoneWhenHas(v.DoneWhen, f.Next)
		b.Scope(scoped, findingActionMet(v, f.Next), s.findingDoneCovered(t, v, f.Next), d.DoneScoped)
	case len(d.followUpIDs()) > 0:
		for _, id := range d.followUpIDs() {
			if target, ok := s.todoNow(id); ok {
				b.FollowUp(id, true, followUpFact(s, t, target), s.ownerAbandonedFollowUp(ctx, target, f))
			} else if f.deletedOwnerAbandonment(id) {
				b.DeletedAbandonedFollowUp(id)
			} else {
				b.FollowUp(id, false, closeoutgate.FollowUp{}, false)
			}
		}
	case d.NeedsUser != "":
		b.Decision(s.investigationDecisionMatches(ctx, t, f, true))
	case d.Drop != "":
		b.Drop(s.investigationDropRecorded(ctx, t.ID, f))
	}
	if slices.ContainsFunc(checks, func(c ReviewCheck) bool { return sameCriterion(c.Criterion, f.Next) && !c.Met }) {
		b.Contradiction()
	}
	return b.Build()
}

// investigationSupervisorName uses the ledger's supervisor and keeps the main chat label localizable by the caller.
func (s *Service) investigationSupervisorName(ctx context.Context, v *Supervision) any {
	if lifecycleapi.IsSilentGuard(ctx) {
		return nil
	}
	id := v.Supervisor
	if id == "" || strings.Contains(id, "/") { // task-leader Agent references do not identify Assistant chats
		return nil
	}
	if _, extension := ctx.Value(extensionReaderKey{}).(extensionGrant); extension {
		return nil // a to-do write grant alone does not confer access to conversation titles
	}
	// Several callers hold a to-do or ledger writer here. A missing label can use the original refusal immediately.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	if id == cfg.Main || cfg.Main != "" && isFormerMain(cfg, id) {
		return i18n.ErrEnglish("assistant-feishu_cards.main_chat")
	}
	leader := s.supervisionRoleOf(ctx, id).IsLeader()
	var d directionowner.Direction
	if seat, _ := s.activeSupervisor(ctx, id); seat.IsDirection() {
		d, _, _ = s.directions().Snapshot(ctx, id)
	}
	// Match the main-chat fallback in canReviewLedger for legacy assignments.
	if leader && d.Outside != nil || !leader && !v.assigned() {
		if cfg.Main != "" {
			return i18n.ErrEnglish("assistant-feishu_cards.main_chat")
		}
		return nil
	}
	titles, _ := s.titles.Snapshot()
	name := oneLine(cmp.Or(s.directionNames(ctx, cfg, titles, true)[id], titles[id].Title()))
	if name == "" || name == id {
		if c, ok := s.session(ctx, cmp.Or(d.MachineID, cfg.MachineID), id); ok && c.Assistant && !c.IsDeleted() {
			name = oneLine(searchTitleOf(c, cfg.Main))
		}
	}
	if name == "" || name == id {
		return nil
	}
	return i18n.Verbatim(name)
}

// findingsTakeoverSupervisor probes (strictly outside write locks) whether main conversation self
// may step in to review or dispose of findings on t because t's recorded supervisor is archived,
// deleted, or confirmed unavailable. It returns the ledger supervisor ID to re-verify under lock.
func (s *Service) findingsTakeoverSupervisor(ctx context.Context, self string, t Todo) (string, bool) {
	if !s.isMain(ctx, self) || t.Origin == "" || t.Supervision == nil || t.Supervision.Supervisor == "" {
		return "", false
	}
	origSup, sup := t.Supervision.Supervisor, t.Supervision.Supervisor
	if s.isLeaderRef(sup) {
		sup, _ = s.supervisorAboveTask(ctx, t)
	}
	cfg := s.settings(ctx)
	if !taskapp.FindingsTakeoverEligible(true, true, sup, cfg.Main, s.isBackground(ctx, sup), s.isLeaderRef(sup)) {
		return "", false
	}
	archived, archErr := s.archive().Snapshot(ctx)
	var d directionowner.Direction
	if seat, _ := s.activeSupervisor(ctx, sup); seat.IsDirection() {
		d, _, _ = s.directions().Snapshot(ctx, sup)
	}
	if decided, allowed := taskapp.FindingsTakeoverStoreUnavailable(archErr != nil, archErr == nil && archived.Has(sup), d.Outside != nil, false, false, false); decided {
		return origSup, allowed
	}
	machine := s.directionMachine(ctx, cfg, sup)
	if machine == "" {
		return "", false
	}
	_, deleted, delErr := s.deletedConversation(ctx, machine, sup)
	inbox, inboxKnown := s.inboxOrigin(ctx, machine, sup)
	_, aside, asideKnown, _ := s.asideParent(ctx, machine, sup)
	if decided, allowed := taskapp.FindingsTakeoverStoreUnavailable(false, false, false, delErr == nil && deleted, inboxKnown && inbox, asideKnown && aside); decided {
		return origSup, allowed
	}
	invMachine, invID, invRuntime := machine, sup, ""
	if st, ok := s.store().(logicalhistory.LogicalConversationStore); ok {
		lc, lcErr := s.physicalLogicalConversation(ctx, st, machine, sup)
		decided, allowed, checkZeroTurn, m, id, rt := taskapp.ResolveLogicalTakeoverTarget(lc, lcErr, machine, sup)
		if decided {
			return origSup, allowed
		}
		if checkZeroTurn {
			if seg, hasActive := lc.Active(); hasActive && s.logicalHistory().IsZeroTurnPreparedSegment(ctx, lc, seg) {
				return origSup, false
			}
		}
		invMachine, invID, invRuntime = m, id, rt
	}
	if c, ok := s.session(ctx, machine, sup); ok {
		if taskapp.SideConversationListedStatus(c) != "" {
			return origSup, true
		}
		ns, nsOK := s.nodeSession(machine, sup)
		if !c.LogicalPlaceholder && (!nsOK || !ns.LogicalPlaceholder) {
			return origSup, false
		}
	}
	if arch, ok, err := s.archivedRow(ctx, machine, sup); err == nil && ok && arch.Archived {
		return origSup, true
	}
	var online, readOK, listed, rowLive, ready bool
	if physical := s.logicalHistory().PhysicalDevices(); physical != nil {
		sum, found := physical.Summary(invMachine)
		online = found && sum.Online && sum.Reachable
	} else if dev, ok := s.device(ctx, invMachine); ok {
		online = dev.Online && dev.Reachable
	}
	if online {
		if list, err := s.sessions(ctx, invMachine); err == nil {
			readOK = true
			listed, rowLive, ready = taskapp.FindingsTakeoverInventoryCheck(sup, invID, invRuntime, list)
		}
	}
	return origSup, taskapp.FindingsTakeoverSessionUnavailable(false, false, false, online, readOK, listed, rowLive, s.supervisionRoleOf(ctx, sup).IsLeader(), ready)
}

const reviewFindings = "findings"

func (s *Service) autoBindFindingFollowUps(ctx context.Context, parent Todo, in *findingReview) {
	if in == nil || parent.Supervision == nil || parent.Supervision.Investigation == nil {
		return
	}
	report := parent.Supervision.Investigation
	bindRoot := cmp.Or(parent.PartOf, parent.ID)
	for _, d := range in.Dispositions {
		idx := slices.IndexFunc(report.Items, func(x recordedFinding) bool { return x.ID == d.ID })
		if idx < 0 {
			continue
		}
		next := report.Items[idx].Next
		for _, id := range []string{d.FollowUp} { // never a split's: each receiver must name the action itself (#17981)
			target, ok := s.todoNow(id)
			if !ok {
				continue
			}
			plan := followUpFact(s, parent, target).BindPlanFor(next)
			if plan.SetPartOf() {
				if _, err := s.editTodo(ctx, id, db.TodoEdit{PartOf: &bindRoot}); err != nil {
					s.logf("closeout gate: auto-bind follow-up %s to %s: %v", id, bindRoot, err)
				}
			}
			if notes := plan.Note(); notes != "" {
				if _, err := s.editTodo(ctx, id, db.TodoEdit{Notes: &notes}); err != nil {
					s.logf("closeout gate: write next action into follow-up %s: %v", id, err)
				}
			}
		}
	}
}
func (s *Service) recordCloseoutRejection(ctx context.Context, id, reason string, now time.Time) {
	reason = cmp.Or(clipOneLine(reason, 500), "closeout check failed")
	_, _, err := s.updateSupervisionAt(ctx, id, now, func(v *Supervision) bool {
		if v.Investigation == nil {
			v.Investigation = &investigationFindings{Rejections: &closeoutgate.Rejection{}}
		} else if v.Investigation.Rejections == nil {
			v.Investigation.Rejections = &closeoutgate.Rejection{}
		}
		v.Investigation.Rejections.Record(reason, now)
		return true
	})
	if err != nil {
		s.logf("closeout gate: record rejection for %s: %v", id, err)
	}
}
func (s *Service) supplementInvestigationFindings(ctx context.Context, t Todo, in findingReview, reviewer string, allowed func(Todo) bool) (string, error) {
	stage, err := s.readonlyReportStage(ctx, t.ID)
	if err != nil {
		return "", err
	}
	validate := func(cur Todo) (string, error) {
		hasExisting := cur.Supervision != nil && cur.Supervision.Investigation != nil && cur.Supervision.Investigation.Version > 0
		_, cleanReason, vErr := taskapp.ValidateSupervisorFindingsSupplement(in.ReportChannelUnavailableReason, in.Findings != nil, in.Version, len(in.Dispositions) > 0, cur.closedForGood(), stage.Readonly, cur.Supervision != nil, cur.hasPriorNonReviewWorker(), hasExisting)
		return cleanReason, vErr
	}
	cleanReason, err := validate(t)
	if err != nil {
		return "", err
	}
	findings, err := cleanInvestigationFindings(*in.Findings)
	if err != nil {
		return "", err
	}
	checked := activeTodoAgents(t)
	if err := taskapp.EnsureWorkersNotExecuting(len(checked), func(i int) (bool, bool, string, string) {
		return checked[i].Source == sourceReview, checked[i].StartError != "", checked[i].MachineID, checked[i].SessionID
	}, s.queuedFor, func(m string) ([]proto.Session, error) {
		list, _, _, listErr := s.sessionsMutedWithCompleteness(ctx, m)
		return s.deletionRows(ctx, m, list, false), listErr
	}, func(m string, c proto.Session) (time.Time, bool) {
		c.MachineID = cmp.Or(c.MachineID, s.canonical(m))
		return taskReportedDone(t, c)
	}, short); err != nil {
		return "", err
	}
	var problem error
	_, _, err = s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		if !allowed(cur) {
			problem = errors.New("only the current supervisor may review the findings")
		} else if _, problem = validate(cur); problem == nil && !sameActiveAgents(activeTodoAgents(cur), checked) {
			problem = errors.New("task workers changed while supplementing findings; review it again")
		}
		return problem == nil
	}, func(v *Supervision) bool {
		now, items, confirmed := time.Now().UTC(), make([]recordedFinding, 0, len(findings)), uint64(0)
		for _, f := range findings {
			items = append(items, recordedFinding{investigationFinding: f, ReportedAt: now})
		}
		if len(items) == 0 {
			confirmed = 1
		}
		var rejections *closeoutgate.Rejection
		required := v.Investigation != nil && v.Investigation.Required
		if v.Investigation != nil {
			rejections = v.Investigation.Rejections
		}
		v.Investigation = &investigationFindings{Version: 1, Confirmed: confirmed, Round: v.Round, Required: required, SupervisorRecorded: true, ChannelUnavailableReason: cleanReason, ReportedAt: now, Items: items, Rejections: rejections}
		return true
	})
	if err != nil || problem != nil {
		return "", cmp.Or(err, problem)
	}
	s.dismissAgentSendReplyWaitsForTodo(reviewer, t.ID, time.Now(), t.Agents...)
	return taskapp.SupervisorFindingsSupplementReply(1, len(findings)), nil
}

func (s *Service) reviewInvestigationFindings(ctx context.Context, t Todo, in *findingReview, checks []ReviewCheck, reviewer string, allowed func(Todo) bool) (string, error) {
	if in != nil && (strings.TrimSpace(in.ReportChannelUnavailableReason) != "" || in.Findings != nil) {
		return s.supplementInvestigationFindings(ctx, t, *in, reviewer, allowed)
	}
	var checkedAgents []TodoAgent
	allowStale := false
	if in != nil && !t.hasStaleInvestigationReport() && t.Supervision != nil && t.Supervision.Investigation != nil && t.Supervision.Investigation.Version > 0 && !t.Supervision.Investigation.current(t, t.Supervision) {
		checkedAgents, allowStale = s.investigationWorkerGone(ctx, t)
	}
	var problem error
	var current Todo
	var report *investigationFindings
	var boundNotes []string
	if in != nil { // structural follow-up binding runs outside the ledger write lock
		s.autoBindFindingFollowUps(ctx, t, in)
	}
	_, _, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		current = cur
		if !allowed(cur) {
			problem = errors.New("only the current supervisor may review the findings")
			return false
		}
		return true
	}, func(v *Supervision) bool {
		if in == nil {
			report = v.Investigation
			return false
		}
		canReviewStale := current.hasStaleInvestigationReport() ||
			(allowStale && sameActiveAgents(activeTodoAgents(current), checkedAgents))
		if problem = v.Investigation.review(current, v, *in, canReviewStale); problem != nil {
			return false
		}
		now := time.Now().UTC()
		for i := range v.Investigation.Items {
			f := &v.Investigation.Items[i]
			if f.Disposition.Done == "" {
				continue
			}
			contradiction := slices.ContainsFunc(checks, func(c ReviewCheck) bool { return sameCriterion(c.Criterion, f.Next) && !c.Met })
			plan := closeoutgate.PlanDoneScopeForClosed(taskapp.FindingDoneWhenHas(v.DoneWhen, f.Next), closeoutgate.CapacityAvailable(len(v.DoneWhen)), current.DoneAt != nil, contradiction)
			if plan.Skip() {
				continue
			}
			if plan.MarkScoped() {
				f.Disposition.DoneScoped = true
				continue
			}
			if plan.AppendCriterion() {
				v.DoneWhen = append(v.DoneWhen, f.Next)
				boundNotes = append(boundNotes, f.Next)
			}
			v.applyChecks([]ReviewCheck{{Criterion: f.Next, Met: true, Evidence: f.Disposition.Done}}, now, "supervisor:"+reviewer)
		}
		current, _ = s.todoNow(t.ID)
		submitted := make([]recordedFinding, 0, len(in.Dispositions))
		for _, d := range in.Dispositions {
			if i := slices.IndexFunc(v.Investigation.Items, func(x recordedFinding) bool { return x.ID == d.ID }); i >= 0 && strings.TrimSpace(d.WaitTarget) == "" {
				submitted = append(submitted, v.Investigation.Items[i])
			}
		}
		gaps := s.investigationFindingGaps(ctx, current, v, submitted, checks)
		if len(gaps) > 0 {
			problem = errors.New(closeoutgate.AggregateFor(closeoutgate.Gap{}, gaps, nil, current.DoneAt != nil))
			return false
		}
		if current.DoneAt != nil {
			if problem = s.investigationTransitionError(ctx, current, v, nil); problem != nil {
				return false
			}
		}
		v.Investigation.Rejections.NoteAction(now) // nil-safe: no streak yet
		return true
	})
	if err != nil {
		return "", err
	}
	if problem != nil {
		if current.Supervision != nil && !current.Supervision.Investigation.unreportedEmpty() {
			s.recordCloseoutRejection(ctx, t.ID, problem.Error(), time.Now())
		}
		return "", problem
	}
	if summary := taskapp.FormatCloseoutBoundCriteria(boundNotes); summary != "" {
		_, _ = s.appendFeed(ctx, cmp.Or(t.Origin, supervisorOf(t)), feedRouted, t.ID, map[string]string{
			"text": i18n.T(i18n.From(ctx), "assistant-tasks.investigation_closeout_acceptance_prefix") + summary,
			"from": routedFromAssistant,
		})
	}
	if in == nil {
		if report.unreportedEmpty() {
			return "This task has no investigation findings report.", nil
		}
		body, err := json.Marshal(report)
		return string(body), err
	}
	s.dismissAgentSendReplyWaitsForTodo(reviewer, t.ID, time.Now(), t.Agents...)
	return closeoutgate.FindingsReviewReply(in.Version, current.DoneAt != nil), nil
}

type receivedFinding struct {
	ParentID  string          `json:"parent_todo_id"`
	FindingID string          `json:"finding_id"`
	Finding   recordedFinding `json:"finding"`
}

func (v *Supervision) handoffOnly() *Supervision {
	if v == nil || v.Investigation == nil {
		return nil
	}
	items := slices.DeleteFunc(slices.Clone(v.Investigation.Items), func(f recordedFinding) bool { return len(f.Disposition.followUpIDs()) == 0 })
	if len(items) == 0 {
		return nil
	}
	return &Supervision{Investigation: &investigationFindings{Items: items}}
}
func (s *Service) visitInvestigationFindingsLocked(fn func(parentID string, items []recordedFinding)) {
	for _, t := range s.todos.todos {
		if t != nil && t.Supervision != nil && t.Supervision.Investigation != nil {
			fn(t.ID, t.Supervision.Investigation.Items)
		}
	}
	s.todos.history.VisitHandoffs(func(parentID string, v *Supervision) {
		if v != nil && v.Investigation != nil {
			fn(parentID, v.Investigation.Items)
		}
	})
}

// A handoff remains actionable after the parent is closed. Refuse to close its
// receiver without completion evidence so that cancellation cannot hide it.
func (s *Service) investigationReceivedFindings(id string) []receivedFinding {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var found []receivedFinding
	s.visitInvestigationFindingsLocked(func(parentID string, items []recordedFinding) {
		for _, f := range items {
			if slices.Contains(f.Disposition.followUpIDs(), id) {
				found = append(found, receivedFinding{ParentID: parentID, FindingID: f.ID, Finding: f})
			}
		}
	})
	return found
}
func (s *Service) receivedFindingsCloseError(t Todo, checks []ReviewCheck) error {
	return s.receivedFindingsTransitionError(context.Background(), t, checks, false)
}

func (s *Service) receivedFindingsCancelError(ctx context.Context, t Todo) error {
	return s.receivedFindingsTransitionError(ctx, t, nil, true)
}

func refreshCancelTodo(base Todo, cur db.TodoRow, sup *db.TodoSupervisionRow) Todo {
	fresh := *todoFromRow(cur)
	fresh.Agents, fresh.After, fresh.Supervision = base.Agents, base.After, base.Supervision
	if sup != nil {
		fresh.Supervision = decodeSupervision(*sup)
	}
	return fresh
}

func (s *Service) chainCancelHandoffTxCheck(prev func(context.Context, db.TodoReviewReads) error, base Todo) func(context.Context, db.TodoReviewReads) error {
	return lifecycleapi.ChainReviewTxCheck(prev, lifecycleapi.WrapReviewCancelTxCheck(base.ID, func(ctx context.Context, cur db.TodoRow, sup *db.TodoSupervisionRow) error {
		return s.receivedFindingsCancelError(ctx, refreshCancelTodo(base, cur, sup))
	}))
}
func (s *Service) receivedFindingsTransitionError(ctx context.Context, t Todo, checks []ReviewCheck, ownerCancel bool) error {
	for _, received := range s.investigationReceivedFindings(t.ID) {
		f := received.Finding
		if ownerCancel && s.ownerAbandonedFollowUp(ctx, t, f) {
			continue
		}
		parentTodo, ok := s.todoNow(received.ParentID)
		if !ok {
			parentTodo = Todo{ID: received.ParentID}
		}
		fu := followUpFact(s, parentTodo, t)
		if (t.Supervision != nil && taskapp.FindingActionMetSince(t.Supervision.Criteria, f.Next, t.ReopenedAt, t.Supervision.ResumedAt)) || !ownerCancel && fu.CriteriaSatisfy(f.Next) || slices.ContainsFunc(checks, func(c ReviewCheck) bool {
			return sameCriterion(c.Criterion, f.Next) && c.Met && strings.TrimSpace(c.Evidence) != ""
		}) {
			continue
		}
		if len(checks) > 0 && taskapp.ReviewChecksHaveEvidence(checks) && fu.HandoffBound(f.Next) &&
			(len(t.Supervision.DoneWhen) == 0 || taskapp.CompleteReviewCriteriaError(t.Supervision.DoneWhen, checks) == nil) {
			continue
		}
		return i18n.ErrEnglish("assistant-tasks.investigation_handoff_open", i18n.Args{"finding": f.Summary, "parent_todo_id": received.ParentID, "finding_id": f.ID})
	}
	return nil
}
func (s *Service) investigationParentDeleteError(ctx context.Context, t Todo) error {
	if t.Supervision == nil || t.Supervision.Investigation == nil {
		return nil
	}
	for _, f := range t.Supervision.Investigation.Items {
		if len(f.Disposition.followUpIDs()) > 0 && !s.staleFollowUpsResolved(ctx, t, f) {
			return i18n.ErrEnglish("assistant-tasks.investigation_parent_handoff_open", i18n.Args{"finding": f.Summary})
		}
	}
	return nil
}

// investigationCloseError probes worker liveness lock-free before checking findings.
// Callers holding s.todos.writing or s.supervise.writeMu must pre-probe via
// probeConfirmedStaleWorkers and call investigationCloseErrorWithProbe instead.
func (s *Service) investigationCloseError(ctx context.Context, t Todo) error {
	checked, gone := s.probeConfirmedStaleWorkers(ctx, t)
	return s.investigationCloseErrorWithProbe(ctx, t, checked, gone)
}
func currentAcceptedReviewChecks(t Todo) []ReviewCheck {
	if v := t.Supervision; v != nil && len(v.Reviews) > 0 {
		r := v.Reviews[len(v.Reviews)-1]
		return roundbind.CurrentAcceptedReviewChecks(v.State, t.ReopenedAt, v.ResumedAt, v.DoneWhen, v.Criteria, r.At, r.Verdict == reviewAccepted && r.By == "" && !r.Cannot, r.Checks)
	}
	return nil
}
func (s *Service) investigationCloseErrorWithProbe(ctx context.Context, t Todo, checked []TodoAgent, workersGone bool) error {
	if err := s.investigationTransitionErrorWithProbe(ctx, t, t.Supervision, nil, checked, workersGone); err != nil {
		return err
	}
	return s.receivedFindingsCloseError(t, currentAcceptedReviewChecks(t))
}
func (s *Service) closeGuardInputs(ctx context.Context, list []listedTodo) (context.Context, map[string]bool) {
	seen, ids := map[string]bool{}, []string(nil)
	for i := range list {
		if list[i].historical != nil && list[i].closedForGood() {
			continue
		}
		live, ok := s.todoNow(list[i].ID)
		if !ok || live.closedForGood() || live.Supervision == nil || live.Supervision.Investigation.unreportedEmpty() {
			continue
		}
		for _, f := range live.Supervision.Investigation.Items {
			if f.Disposition.Drop != "" {
				ids = lifecycleapi.UniqueNonEmpty(seen, ids, live.ID)
			}
			ids = lifecycleapi.UniqueNonEmpty(seen, ids, f.Disposition.NeedsUser)
			for _, id := range f.Disposition.followUpIDs() {
				if f.OwnerAbandonments[id].ID != "" {
					ids = lifecycleapi.UniqueNonEmpty(seen, ids, id)
				}
			}
		}
	}
	s.todos.mu.RLock()
	targets := map[string]bool{}
	s.visitInvestigationFindingsLocked(func(_ string, items []recordedFinding) {
		for _, f := range items {
			for _, id := range f.Disposition.followUpIDs() {
				targets[id] = true
			}
		}
	})
	s.todos.mu.RUnlock()
	return lifecycleapi.PrefetchDecisions(ctx, s.todoDB(), ids, observeTodoListInput[map[string][]db.TodoDecisionRow], rejectTodoListCache), targets
}
func (s *Service) markCloseBlockers(ctx context.Context, f *projection.Facts, listed Todo, received map[string]bool) {
	if listed.historical != nil && listed.closedForGood() {
		return
	}
	live, ok := s.todoNow(listed.ID)
	if !ok {
		live = listed
	}
	if live.closedForGood() {
		return
	}
	if !lifecycleapi.HasOwnerOutsideWithdraw(ctx) && s.accept.OutsideWaits(live.ID) {
		f.OutsideDecisionPending = true
		return
	}
	if v := live.Supervision; v != nil && !v.Investigation.unreportedEmpty() {
		var checked []TodoAgent
		var gone bool
		if confirmedStaleFindingsEligible(live, v, v.Investigation) {
			rejectTodoListCache(ctx)
			checked, gone = s.probeConfirmedStaleWorkers(ctx, live)
		}
		if err := s.investigationTransitionErrorWithProbe(ctx, live, v, nil, checked, gone); err != nil {
			f.MarkInvestigationCloseGuard(lifecycleapi.InvestigationGuardKey(err))
			return
		}
	}
	if received[live.ID] {
		if err := s.receivedFindingsCloseError(live, currentAcceptedReviewChecks(live)); err != nil {
			f.MarkInvestigationCloseGuard(lifecycleapi.InvestigationGuardKey(err))
		}
	}
}
func isInvestigationGuardError(err error) bool {
	return lifecycleapi.IsInvestigationGuardError(err)
}

func isInvestigationReviewRequiredError(err error) bool {
	return lifecycleapi.IsInvestigationReviewRequiredError(err)
}

const (
	investigationReviewWakeCooldown = 10 * time.Minute
	maxInvestigationWakes           = 256
)

// notifySupervisorInvestigationReviewBlocked emits a deduped supervisor handoff wake
// when an owner Pass/close/delete is legitimately blocked by unconfirmed or stale
// investigation findings, since only the supervisor can confirm findings via task_review.
// Callers must NOT hold s.todos.writing, s.todos.mu, or s.supervise.mu.
func (s *Service) notifySupervisorInvestigationReviewBlocked(ctx context.Context, t Todo, err error) {
	if !isInvestigationReviewRequiredError(err) || t.DoneAt != nil || t.Supervision == nil || t.Supervision.Investigation == nil {
		return
	}
	v, r := t.Supervision, t.Supervision.Investigation
	if !s.autoSupervisionOn(ctx) || s.reporterStopped(ctx, t.Origin) {
		return
	}
	stateKey, detail := lifecycleapi.InvestigationReviewWake(v.Round, r.Version, r.Confirmed, r.Stale, reviewFindings)
	now := time.Now()
	b := &s.supervise
	b.mu.Lock()
	prev, ok := b.investigationWakes[t.ID]
	b.mu.Unlock()
	nextSeq, skip := lifecycleapi.CheckInvestigationWakeCooldown(prev.key, prev.at, prev.seq, ok, stateKey, now, investigationReviewWakeCooldown)
	if skip {
		return
	}
	if !s.signalReplacing(nil, superviseSignal{Todo: t.ID, Kind: sigIdle, Key: fmt.Sprintf("investigation-review|%s|n%d", stateKey, nextSeq), Handoff: true, Detail: detail}) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.investigationWakes == nil {
		b.investigationWakes = map[string]investigationWakeRecord{}
	}
	cur, exists := b.investigationWakes[t.ID]
	if exists && cur.at.After(now) {
		return
	}
	if !exists {
		lifecycleapi.EvictCapped(b.investigationWakes, maxInvestigationWakes,
			func(r investigationWakeRecord) bool { return now.Sub(r.at) >= investigationReviewWakeCooldown },
			func(a, b investigationWakeRecord) bool { return a.at.Before(b.at) })
	}
	if exists && cur.key == stateKey && cur.seq > nextSeq {
		nextSeq = cur.seq
	}
	b.investigationWakes[t.ID] = investigationWakeRecord{key: stateKey, at: now, seq: nextSeq}
}

func (s *Service) sweepCloseoutRejectionReminders(ctx context.Context, now time.Time) {
	if !s.supervise.closeoutRejectSweep.Allow(now, closeoutRejectSweepEvery) {
		return
	}
	for _, t := range s.staleOpenTodos() {
		if t.Supervision == nil || t.Supervision.Investigation == nil || t.Supervision.Investigation.Rejections == nil {
			continue
		}
		rj := t.Supervision.Investigation.Rejections
		rs, due := rj.ReminderSignal(now)
		if !due {
			continue
		}
		sig := superviseSignal{Todo: t.ID, Kind: sigIdle, Handoff: true, Key: rs.Key(), Detail: rs.Detail(), To: s.todoReadySupervisor(ctx, s.settings(ctx), t)}
		if !s.signalReplacing(nil, sig) {
			continue
		}
		lastAt := rj.LastAt()
		_, _, _ = s.updateSupervisionAt(ctx, t.ID, now, func(cur *Supervision) bool {
			return cur.Investigation != nil && cur.Investigation.Rejections.MarkRemindedIfCurrent(lastAt, now)
		})
	}
}
