package assistant

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var errRuntimeDeliveryAssociation = errors.New("delivery_pr association failed")

const unobservedExternalWait = 2 * time.Hour

func waitsForSupervisor(t Todo, w *assistantwire.TaskWaitState) bool {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	return taskapp.WaitsForSupervisor(sup, w, parkPathSegments)
}

func runtimeWaitPR(ref string) (string, bool) { return taskapp.RuntimeWaitPR(ref) }

// Bound PRs and GitHub issues have an existing provider observation path.
func runtimeWaitSource(t Todo, w *assistantwire.TaskWaitState) string {
	ref, _ := runtimeWaitPR(w.Target.Ref)
	for _, u := range polledPRs(t) {
		if sameReplyPR(u, ref) {
			return u
		}
	}
	return githubIssueURL(w.Target.Ref)
}

func (t Todo) hasTaskRuntime() bool { return t.Phase != "" || t.WaitState != nil }

func isObservedRuntimeWait(t Todo, wait *assistantwire.TaskWaitState, observedFlag bool) bool {
	return observedFlag || wait != nil && wait.WaitingOn == assistantwire.WaitExternal &&
		(runtimeWaitSource(t, wait) != "" || runtimeDeploymentWait(wait) != nil)
}

func (st todoStage) hasTaskRuntime() bool { return st.Phase != "" || st.WaitState != nil }

func (st todoStage) applyRuntime(t *Todo) {
	t.Phase, t.WaitState, t.runtimeAt = st.Phase, st.WaitState, st.RuntimeAt
	t.runtimeObservedWait, t.runtimeBlock = st.ObservedWait, st.BlockedReport
	t.mergeTrain = st.MergeTrain
}

func sameTaskRuntime(a, b Todo) bool {
	return a.Phase == b.Phase && a.runtimeObservedWait == b.runtimeObservedWait &&
		a.runtimeAt.Equal(b.runtimeAt) && taskapp.SameTaskWait(a.WaitState, b.WaitState) && sameRuntimeBlock(a.runtimeBlock, b.runtimeBlock)
}

func taskRuntimeWork(t Todo, lang i18n.Lang) *proto.WorkState {
	return taskapp.TaskRuntimeWork(t.Phase, t.WaitState, lang)
}

func (s *Service) recordTaskRuntimeReport(ctx context.Context, t Todo, machine, session, kind string,
	phase assistantwire.TaskPhase, wait *assistantwire.TaskWaitState, deliveryPR string, block *taskRuntimeBlock, at time.Time) error {
	if phase == assistantwire.TaskPhaseWaiting && wait != nil && wait.WaitingOn == assistantwire.WaitExternal &&
		wait.Until.IsZero() && !waitsForSupervisor(t, wait) {
		source := runtimeWaitSource(t, wait)
		if source == "" && ciPRURL.MatchString(wait.Target.Ref) && sameReplyPR(deliveryPR, wait.Target.Ref) {
			source = wait.Target.Ref
		}
		// A local deployment wait is observed too: the serving-commit observer wakes it (report_wait_deployment.go).
		if !ciPRURL.MatchString(source) && githubIssueURL(source) == "" && runtimeDeploymentWait(wait) == nil {
			return errors.New("external wait requires an explicit until recheck time or a blocked report with a command watch")
		}
	}
	if phase == "" && deliveryPR == "" && block == nil && t.hasTaskRuntime() {
		return nil // reports omitting runtime fields leave the last explicit state in place
	}
	brief, _ := s.committedBriefOfTodo(t.ID)
	var initial assistantwire.TaskPhase
	if phase == "" {
		if deliveryPR != "" || brief.WorkModeNow.Valid() {
			switch kind {
			case upReportProgress, upReportQuestion:
				initial = assistantwire.TaskPhaseWorking
			case upReportBlocked:
				initial = assistantwire.TaskPhaseWorking
			case upReportDone:
				initial = assistantwire.TaskPhaseDone
			}
		}
		if initial == "" && block == nil {
			return nil
		}
	}
	var pr string
	if deliveryPR != "" {
		var err error
		pr, err = s.reportedRuntimeDeliveryPR(ctx, t, machine, session, deliveryPR)
		if err != nil {
			return err
		}
	}
	excluded, err := s.stagePRExclusions(ctx, t.ID)
	if err != nil {
		return err
	}
	changed, err := s.updateTaskRuntime(ctx, t.ID, func(current Todo, st *todoStage) (bool, error) {
		if linked := taskRepositoryAgentLinkedAt(t, machine, session); linked.IsZero() ||
			!taskRepositoryAgentLinkedAt(current, machine, session).Equal(linked) ||
			current.ReopenedAt != nil && at.Before(*current.ReopenedAt) || at.Before(st.RuntimeAt) {
			return false, errors.New("the task changed while recording the report")
		}
		wasStructured := st.hasTaskRuntime()
		if block != nil || phase != "" {
			if old := st.BlockedReport; block != nil && old != nil && block.sameWait(*old) {
				block.Since = old.Since
				if !block.Due.IsZero() && !old.Due.IsZero() && (wait == nil || wait.Until.IsZero()) {
					block.Due = old.Due
				}
			}
			st.BlockedReport = block
		}
		if phase != "" || !wasStructured && initial != "" {
			p := phase
			if p == "" {
				p = initial
			}
			if block != nil && block.Recheck && wait != nil && wait.Until.IsZero() {
				wait.Until = block.Due
			}
			if wait != nil && wait.WaitingOn == assistantwire.WaitExternal && wait.Until.IsZero() && runtimeWaitSource(current, wait) == "" && runtimeDeploymentWait(wait) == nil && !sameReplyPR(pr, wait.Target.Ref) {
				wait.Until = at.Add(unobservedExternalWait).UTC()
				if old := st.WaitState; old != nil && old.WaitingOn == wait.WaitingOn && old.Target.Ref == wait.Target.Ref {
					if !old.Until.IsZero() {
						wait.Until = old.Until
					} else if !st.RuntimeAt.IsZero() {
						wait.Until = st.RuntimeAt.Add(unobservedExternalWait).UTC()
					}
				}
			}
			if p != assistantwire.TaskPhaseWaiting || wait != nil {
				st.WaitState, st.ObservedWait = wait, false
			}
			st.Phase = p
			st.advanceRuntimeStage()
		} else if pr == "" && block == nil {
			return false, nil
		}
		st.RuntimeAt = at.UTC()
		newPR := st.bindPR(pr)
		if newPR || !wasStructured {
			st.refreshRuntimeDelivery(at, brief.CompletionModeNow, excluded)
		}
		return true, nil
	})
	if err == nil && changed && wait != nil && (wait.WaitingOn == assistantwire.WaitExternal || wait.WaitingOn == assistantwire.WaitDate) {
		s.retryCloseoutBackfill(t.ID)
	}
	return err
}

// An explicit PR can name a stored delivery link or a PR whose ownership is
// independently established by the existing report importer.
func (s *Service) reportedRuntimeDeliveryPR(ctx context.Context, t Todo, machine, session, raw string) (string, error) {
	_, link, err := repository.ParseTaskLink(raw)
	if err != nil || link.Kind != "pull_request" {
		// Extension providers can define custom review paths; accept them when
		// already saved on this to-do as a pull_request link.
		if repository.CheckLinkInput(repository.LinkInput{URL: raw}) == nil {
			if rows, ok := s.replyRepositoryBindings(ctx, t.ID); ok {
				for _, row := range rows {
					for _, saved := range row.Links {
						if saved.Kind != "pull_request" || saved.CanonicalURL != raw {
							continue
						}
						role, _ := repository.NormalizeLinkRole(saved.Role)
						switch role {
						case repository.LinkRoleDelivery:
							return saved.CanonicalURL, nil
						case repository.LinkRoleReference:
							return "", fmt.Errorf("%w: delivery_pr is recorded as a reference", errRuntimeDeliveryAssociation)
						}
					}
				}
			}
		}
		return "", fmt.Errorf("%w: delivery_pr must be a full pull request URL", errRuntimeDeliveryAssociation)
	}
	pr := link.CanonicalURL
	rows, ok := s.replyRepositoryBindings(ctx, t.ID)
	if !ok {
		return "", errors.New("task repository links could not be read")
	}
	for _, row := range rows {
		for _, saved := range row.Links {
			if saved.Kind != "pull_request" || !sameReplyPR(saved.CanonicalURL, pr) {
				continue
			}
			role, _ := repository.NormalizeLinkRole(saved.Role)
			switch role {
			case repository.LinkRoleDelivery:
				return saved.CanonicalURL, nil
			case repository.LinkRoleReference:
				return "", fmt.Errorf("%w: delivery_pr is recorded as a reference", errRuntimeDeliveryAssociation)
			}
		}
	}
	if sameReplyPR(t.PRURL, pr) {
		return t.PRURL, nil
	}
	links, err := s.importOwnedTaskRepositoryLinks(ctx, t, machine, session, []string{pr}, pr, "", time.Time{}, nil)
	if err != nil {
		return "", err
	}
	if accepted := taskReplyAcceptedPR(pr, links); accepted.canonical != "" {
		return accepted.canonical, nil
	}
	return "", fmt.Errorf("%w: delivery_pr needs a bound delivery link or proof from the Agent's checkout", errRuntimeDeliveryAssociation)
}

func (st *todoStage) advanceRuntimeStage() {
	if stage := taskapp.RuntimeStageForPhase(st.Phase); stageIndex(stage) > stageIndex(st.Stage) {
		st.Stage = stage
	}
}

// runtimePR selects an outstanding delivery before a resolved one. An unreadable link stays outstanding.
func (st todoStage) runtimePR(excluded map[string]bool) *TodoPRStatus {
	pState := ""
	if st.PRStatus != nil {
		pState = st.PRStatus.State
	}
	selected, isPrimary, ok := taskapp.SelectRuntimePR(st.PR, pState, st.PRStatus != nil, excluded[normalizePRKey(st.PR)], st.PRs,
		func(u string) bool { return excluded[normalizePRKey(u)] },
		func(u string) string { return st.EarlierPRStatus[u].State })
	if !ok {
		return nil
	}
	if isPrimary {
		return st.PRStatus
	}
	p := st.EarlierPRStatus[selected]
	return &p
}

func (st todoStage) runtimeDeploy(p *TodoPRStatus) *deployWatch {
	w := st.Deploy
	if w != nil && (p != nil && p.URL == w.PR || p == nil &&
		(st.PR == w.PR && len(st.PRs) == 0 || st.PR == "" && len(st.PRs) == 1 && st.PRs[0] == w.PR)) {
		return w
	}
	return nil
}

func (st *todoStage) refreshRuntimeDelivery(at time.Time, mode assistantwire.CompletionMode, excluded map[string]bool) {
	if st.PR == "" && len(st.PRs) == 0 {
		return
	}
	p := st.runtimePR(excluded)
	w := st.runtimeDeploy(p)
	var dState, dGate, pState string
	var dMerged bool
	if w != nil {
		dState, dMerged, dGate = w.State, w.Merged, w.Gate
	}
	if p != nil {
		pState = p.State
	}
	state, gate, unblock := taskapp.ResolveRuntimeDelivery(mode, w != nil, dState, dMerged, dGate, p != nil, pState)
	d := TodoDelivery{State: state, Gate: gate, Unblock: unblock, At: at.UTC()}
	if prev := st.Delivery; prev == nil || prev.State != d.State || prev.Gate != d.Gate || prev.Unblock != d.Unblock {
		st.Delivery = &d
	}
}

func prNeedsWork(p TodoPRStatus) bool {
	return p.Draft || p.Conflicts || p.Review == "changes_requested" || p.Checks == "failure" || p.Checks == "failing"
}

// Structured waits for other people, dates and dependencies live independently
// of delivery. Only evidence about the exact observed dependency can clear it.
func (st *todoStage) refreshRuntimeFromProviders(at time.Time, checksReason string, mode assistantwire.CompletionMode, deliveryPending bool, excluded map[string]bool) {
	if !deliveryPending {
		st.refreshRuntimeDelivery(at, mode, excluded)
	} else if st.Delivery == nil || st.Delivery.State != deliveryPR {
		st.Delivery = &TodoDelivery{State: deliveryPR, At: at.UTC()}
	}
	if !st.Phase.Valid() || at.Before(st.RuntimeAt) {
		return
	}
	p := st.runtimePR(excluded)
	w := st.runtimeDeploy(p)
	if wait := st.WaitState; st.ObservedWait && wait != nil && excluded[normalizePRKey(wait.Target.Ref)] {
		st.Phase, st.WaitState, st.ObservedWait = assistantwire.TaskPhaseReviewing, nil, false
	}
	if wait := st.WaitState; wait != nil && !st.ObservedWait {
		if wait.WaitingOn != assistantwire.WaitExternal || wait.Target.Kind != assistantwire.WaitTargetPR || excluded[normalizePRKey(wait.Target.Ref)] {
			return
		}
		fact := st.PRStatus
		if fact == nil || !sameReplyPR(fact.URL, wait.Target.Ref) {
			fact = nil
			for url, earlier := range st.EarlierPRStatus {
				if sameReplyPR(url, wait.Target.Ref) {
					fact = &earlier
					break
				}
			}
		}
		if fact == nil || fact.State == "open" && !prNeedsWork(*fact) &&
			(w == nil || w.State != deployIn || !sameReplyPR(w.PR, fact.URL)) {
			return
		}
		if p == nil {
			p = fact
		}
	}
	var pURL, pState, pChecks, dState, dPR, dGate string
	var pNeeds, dMerged bool
	if p != nil {
		pURL, pState, pNeeds, pChecks = p.URL, p.State, prNeedsWork(*p), p.Checks
	}
	if w != nil {
		dState, dMerged, dPR, dGate = w.State, w.Merged, w.PR, w.Gate
	}
	phase, url, reason, ok := taskapp.ResolveProviderRuntimeTransition(mode, checksReason, p != nil, pURL, pState, pNeeds, pChecks, w != nil, dState, dMerged, dPR, dGate)
	if !ok {
		return
	}
	st.Phase, st.WaitState, st.ObservedWait = phase, nil, url != ""
	if url != "" {
		st.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetPR, Ref: url}, Reason: reason}
	}
}

func (s *Service) taskRuntimeWorking(ctx context.Context, t Todo, at time.Time) {
	if !t.hasTaskRuntime() && t.runtimeBlock == nil {
		return
	}
	if _, err := s.updateTaskRuntime(ctx, t.ID, func(_ Todo, st *todoStage) (bool, error) {
		if at.Before(st.RuntimeAt) || !st.Phase.Valid() && st.BlockedReport == nil {
			return false, nil
		}
		st.BlockedReport = nil
		st.WaitState, st.ObservedWait, st.RuntimeAt = nil, false, at.UTC()
		if st.Phase.Valid() {
			st.Phase = assistantwire.TaskPhaseWorking
		}
		st.advanceRuntimeStage()
		return true, nil
	}); err != nil {
		s.logf("task %s: runtime start: %v", t.ID, err)
	}
}

// updateTaskRuntime serializes runtime, delivery and PR changes through the
// stage ledger. Failed writes leave both the published task and its saved row intact.
func (s *Service) updateTaskRuntime(ctx context.Context, id string, update func(Todo, *todoStage) (bool, error)) (bool, error) {
	var progressEv taskapp.TerminalEvent
	defer func() {
		if progressEv.Valid() {
			s.notifyInboxTaskProgress(progressEv)
		}
	}()
	b := &s.reports
	b.stageWriting.Lock()
	defer b.stageWriting.Unlock()
	current, ok := s.todoNow(id)
	if !ok || current.DoneAt != nil {
		return false, errors.New("task is no longer open")
	}
	var st todoStage
	var bHasBlock, bObserved bool
	var bBlockReason, bWaitReason string
	var bWaitOn assistantwire.WaitKind
	changed, err := func() (bool, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if !s.loadStagesLocked(ctx) {
			return false, errors.New("task stages could not be read")
		}
		st = b.stages[id]
		beforeTodo := current
		beforeTodo.PRURL, beforeTodo.PRs = st.PR, st.PRs
		bHasBlock, bObserved = st.BlockedReport != nil, isObservedRuntimeWait(beforeTodo, st.WaitState, st.ObservedWait)
		if st.BlockedReport != nil {
			bBlockReason = st.BlockedReport.Reason
		}
		if st.WaitState != nil {
			bWaitOn, bWaitReason = st.WaitState.WaitingOn, st.WaitState.Reason
		}
		ok, err := update(current, &st)
		if ok && err == nil {
			err = s.keepTodoStageLocked(ctx, id, st)
		}
		return ok, err
	}()
	if err != nil || !changed {
		return false, err
	}
	s.publishRuntimeStage(id, st)
	s.todosChanged(ctx)
	if !current.Cancelled() && current.ItemType != db.ItemTypePersonal && !current.isConcern() && !isAskTodo(current.ID) {
		aHasBlock, aBlockReason, aBlockSince := st.BlockedReport != nil, "", time.Time{}
		if st.BlockedReport != nil {
			aBlockReason, aBlockSince = st.BlockedReport.Reason, st.BlockedReport.Since
		}
		var aWaitOn assistantwire.WaitKind
		aWaitReason := ""
		if st.WaitState != nil {
			aWaitOn, aWaitReason = st.WaitState.WaitingOn, st.WaitState.Reason
		}
		afterTodo := current
		afterTodo.PRURL, afterTodo.PRs = st.PR, st.PRs
		aObserved := isObservedRuntimeWait(afterTodo, st.WaitState, st.ObservedWait)
		progressEv = taskapp.RuntimeProgressEvent(current.ID, current.Title, current.InboxItem,
			bHasBlock, bBlockReason, bWaitOn, bWaitReason, bObserved,
			aHasBlock, aBlockReason, aBlockSince, aWaitOn, aWaitReason, aObserved, st.RuntimeAt)
	}
	return true, nil
}

func (s *Service) keepTodoStageLocked(ctx context.Context, id string, st todoStage) error {
	return s.keepTodoStageWithClaimLocked(ctx, id, st, nil)
}

func (s *Service) keepTodoStageWithClaimLocked(ctx context.Context, id string, st todoStage, claim *prStatusClaim) error {
	next := maps.Clone(s.reports.stages)
	next[id] = st
	if store := s.store(); store != nil {
		var err error
		if claim == nil {
			err = store.PutSetting(ctx, reportStagesKey, next)
		} else {
			err = putPRStatusClaim(ctx, store, *claim, next)
		}
		if err != nil {
			return fmt.Errorf("save task stage: %w", err)
		}
	}
	s.reports.stages = next
	return nil
}

func (s *Service) publishRuntimeStage(id string, st todoStage) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	if t := s.todos.todos[id]; t != nil {
		s.todos.indexTodoLocked(t, false)
		st.applyRuntime(t)
		t.Stage, t.StageKind, t.Delivery = st.Stage, st.Kind, st.Delivery
		t.PRURL, t.PRs, t.PRStatus, t.OtherPRs = st.PR, st.PRs, st.PRStatus, st.otherPRFacts()
		s.todos.indexTodoLocked(t, true)
	}
}

func (t Todo) waitReportedInTurn(items []proto.Item) bool {
	_, last := splitLastTurn(items)
	reply := taskReplyItem(last)
	return taskapp.WaitReportedInTurn(t.Phase, t.WaitState, t.runtimeAt, last, turnReplyText(reply.Text, reply.FullSize > 0), reply.FullSize)
}
