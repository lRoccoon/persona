package projection

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The section table already ran in state. This table translates the canonical sections to the existing list
// vocabulary, which has no separate pending-review or cancelled section. The board uses the canonical section.
var canonicalListSections = map[string]struct {
	phase   assistantwire.TodoPhase
	section assistantwire.TodoListSection
	reason  assistantwire.TodoReason
}{
	"todo":           {assistantwire.TodoPhaseTodo, assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest},
	"working":        {assistantwire.TodoPhaseWorking, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonAgentRunning},
	"needs_you":      {assistantwire.TodoPhaseNeedsYou, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides},
	"can_wait":       {assistantwire.TodoPhaseNeedsYou, assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonCanWait},
	"waiting":        {assistantwire.TodoPhaseWaiting, assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonParked},
	"pending_review": {assistantwire.TodoPhaseWorking, assistantwire.TodoListSectionWorking, assistantwire.TodoReasonPersonaWorking},
	"someday":        {assistantwire.TodoPhaseSomeday, assistantwire.TodoListSectionSomeday, assistantwire.TodoReasonDeferred},
	"done":           {assistantwire.TodoPhaseDone, assistantwire.TodoListSectionDone, assistantwire.TodoReasonCompleted},
	"cancelled":      {assistantwire.TodoPhaseDone, assistantwire.TodoListSectionDone, assistantwire.TodoReasonCanceled},
}

func (r *reading) canonicalPlace() placement {
	f, state := r.f, r.f.Canonical
	section := string(state.Section)
	blocker := -1
	// Generic bindings record their run status separately from local execution. Only an open, idle local
	// axis can read from that binding. A persisted local review, wait or close keeps its canonical section.
	external := f.TodosV2 && f.ExternalRun != nil && state.Lifecycle == "open" && state.ExecutionState == "idle"
	externalDone := external && f.ExternalRun.Status == assistantwire.TodoExternalRunStatusDone
	externalSeen := externalDone && r.seenSince(f.ExternalRun.UpdatedAt)
	switch {
	case external && externalRunWaits(f):
		section = "needs_you"
	case external && externalRunActive(f):
		section = "working"
	case externalDone:
		if !externalSeen || r.now.Before(f.SeenAt.Add(justFinishedFor)) {
			section = "pending_review"
		}
	case state.Lifecycle == "open" && (state.ExecutionState == "idle" || state.ExecutionState == "queued"):
		blocker = slices.IndexFunc(f.ActiveBlockers, func(b assistantwire.TodoActiveBlocker) bool {
			return b.State == assistantwire.TodoBlockerStateActive
		})
		if blocker >= 0 || f.BlockerReadFailed {
			section = "waiting"
		}
	}
	display := canonicalListSections[section]
	if externalDone && section == "pending_review" {
		display.phase, display.section, display.reason = assistantwire.TodoPhaseReady,
			assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonFinishedUnseen
	}
	p := r.at(display.phase, display.section, display.reason)
	p.boardSection = section
	if section == "can_wait" {
		// Deferring notification does not defer visibility of an owner decision.
		p.CanWait = true
		p.boardSection = "needs_you"
	}
	if len(f.Steps) > 0 {
		p.Steps = &assistantwire.TodoStepCount{Total: len(f.Steps)}
		for i := range f.Steps {
			if f.Steps[i].closed() {
				p.Steps.Done++
			}
		}
	}
	if state.ExecutionState == "start_failed" && (f.Superseded || f.cancelledStart()) && section != "cancelled" {
		at := r.completionTime()
		p.Phase = assistantwire.TodoPhaseDone
		p.Section = assistantwire.TodoListSectionDone
		p.boardSection = "done"
		p.Reason = assistantwire.TodoReasonSuperseded
		p.Line = line(assistantwire.TodoLineKeySuperseded, "todo_id", f.SupersededBy, "todo_title", f.SupersededByTitle)
		if f.cancelledStart() { // its supervisor's cancellation wins over a covering to-do, as in outcome (#24264)
			p.boardSection, p.Reason = "cancelled", assistantwire.TodoReasonCanceled
			p.Line = line(assistantwire.TodoLineKeyCanceled, "reason", cancelNote(f))
		}
		p.Since = utc(at)
		p.Seen = r.seenSince(at)
		p.Asks = nil
		return p
	}
	switch section {
	case "waiting":
		switch {
		case blocker >= 0:
			p.blocker = &f.ActiveBlockers[blocker]
			p.wait = copyWait(BlockerWait(*p.blocker))
		case state.Section != "waiting":
			// The stored blocker graph was unavailable. Keep the established read-error affordance.
			p.wait = copyWait(f.BlockerWaits[0])
		default:
			p.wait, p.blocker = canonicalExternalWait(f)
		}
		p.Line = line(assistantwire.TodoLineKeyParked, assistantwire.TodoLineArgReason, cmp.Or(p.wait.Reason, p.wait.WaitingOn),
			assistantwire.TodoLineArgUntil, stamp(p.wait.Until))
		if p.wait.Kind == assistantwire.TodoWaitKindPrMerge {
			p.Reason, p.Line = assistantwire.TodoReasonPrOpen, line(assistantwire.TodoLineKeyPrOpen)
		}
		p.Since, p.wake = p.wait.Since, p.wait.WakeAt
	case "needs_you", "can_wait":
		if external && externalRunWaits(f) {
			r.externalRunAsk(&p)
		} else {
			r.canonicalAttention(&p)
		}
	case "working":
		r.canonicalWork(&p)
	case "pending_review":
		if externalDone {
			p.Line, p.Since = line(assistantwire.TodoLineKeyFinished, "run", f.ExternalRun.Source), utc(f.ExternalRun.UpdatedAt)
			p.Seen = externalSeen
			if externalSeen {
				p.Reason = assistantwire.TodoReasonFinishedRecent
				p.NextChangeAt = utc(f.SeenAt.Add(justFinishedFor))
			}
		} else {
			p.Line, p.Since = line(assistantwire.TodoLineKeyPersonaWorking), utc(pendingReviewSince(f))
		}
	case "done", "cancelled":
		p.Since = utc(r.completionTime())
		p.Seen = r.seenSince(p.Since)
		switch {
		case section == "cancelled":
			p.Line = line(assistantwire.TodoLineKeyCanceled, "reason", cancelNote(f))
		case state.CloseReason == "concern_reported":
			p.Reason, p.Line = assistantwire.TodoReasonReported, line(assistantwire.TodoLineKeyReported)
		default:
			p.Line = line(assistantwire.TodoLineKeyCompleted, "by", f.DoneBy)
		}
		// An unseen delivery reads as closed and unseen (row 6) for its first 24 hours. Then, or once seen, it is Done.
		if state.Lifecycle == "delivered" && !p.Seen && r.now.Before(p.Since.Add(justFinishedFor)) {
			p.Section, p.Reason = assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonClosedUnseen
			p.NextChangeAt = p.Since.Add(justFinishedFor)
		}
	case "someday":
		p.Line = line(assistantwire.TodoLineKeySomeday)
		if until := f.SomedayUntil; until != nil && until.Before(somedayNoDate) {
			p.Line, p.back = line(assistantwire.TodoLineKeySomeday, assistantwire.TodoLineArgUntil, stamp(*until)), *until
			p.NextChangeAt = utc(p.back)
		}
	case "todo":
		if state.ExecutionState == "queued" || !f.StartQueuedAt.IsZero() {
			return r.queued(p)
		}
		if r.canonicalStepRollup(&p) {
			return p
		}
		r.markInactive(&p)
		if externalDone {
			p.Reason, p.Since, p.Seen = assistantwire.TodoReasonFinishedSeen, utc(f.ExternalRun.UpdatedAt), true
			p.Line = line(assistantwire.TodoLineKeyFinishedSeen, assistantwire.TodoLineArgAt, stamp(p.Since))
		} else if external {
			r.externalRunEndLine(&p)
		}
	}
	return p
}

// canonicalStepRollup lifts an open idle canonical parent whose subtasks are actively working or waiting, so a parent
// goal does not read as "Not started" while its carried subtasks run. Needs-you and can-wait steps are not absorbed
// here: under canonical projection they surface on their own rows without overwriting the parent's canonical state.
func (r *reading) canonicalStepRollup(p *placement) bool {
	f := r.f
	if len(f.Steps) == 0 || f.closed() {
		return false
	}
	var lead *part
	leadRank := 2 // 0 = working, 1 = waiting
	for i := range f.Steps {
		s := &f.Steps[i]
		if s.closed() {
			continue
		}
		step := s
		if f.TodosV2 {
			cp := *s
			cp.TodosV2 = true
			cp.PendingReviewSLAHours = f.PendingReviewSLAHours
			cp.PendingReviewSLADisabled = f.PendingReviewSLADisabled
			cp.CanWaitSLAHours = f.CanWaitSLAHours
			cp.CanWaitSLADisabled = f.CanWaitSLADisabled
			step = &cp
		}
		sr := read(step, r.now)
		sp := sr.place()
		rank := 2
		switch sp.Section {
		case assistantwire.TodoListSectionWorking:
			rank = 0
		case assistantwire.TodoListSectionWaiting:
			rank = 1
		}
		if rank < leadRank {
			leadRank = rank
			pt := part{placement: sp, step: step, last: sr.last}
			lead = &pt
		}
	}
	if lead == nil {
		return false
	}
	p.Phase = lead.Phase
	p.Section = lead.Section
	p.Reason = lead.Reason
	p.boardSection = string(lead.Section)
	p.Line = withArg(lead.Line, "step", lead.step.Title)
	p.Since = lead.Since
	p.Seen = r.seenSince(latest(r.last, lead.last))
	p.Inactive = time.Time{}
	p.NextChangeAt = lead.NextChangeAt
	if lead.wait != nil {
		p.wait = cloneWait(lead.wait)
		p.wait.Step = lead.step.Title
		p.wake = lead.wake
	}
	return true
}

func (r *reading) completionTime() time.Time {
	if r.f.DoneAt != nil {
		return *r.f.DoneAt
	}
	return r.f.UpdatedAt
}

func (r *reading) canonicalAttention(p *placement) {
	f, state := r.f, r.f.Canonical
	switch {
	case state.ExecutionState == "start_failed":
		at := r.completionTime()
		if !r.now.Before(at.Add(failedStartFor)) {
			var expired placement
			if sp, ok := r.someday(); ok {
				expired = sp
				expired.boardSection = "someday"
				if !expired.back.IsZero() {
					expired.NextChangeAt = utc(expired.back)
				}
			} else {
				expired = r.rest()
				expired.boardSection = "todo"
			}
			expired.Steps = p.Steps
			*p = expired
			return
		}
		if r.supervised() {
			p.Phase = assistantwire.TodoPhaseWorking
			p.Section = assistantwire.TodoListSectionWorking
			p.boardSection = "working"
			p.Reason = assistantwire.TodoReasonPersonaWorking
			p.Line, p.Since = line(assistantwire.TodoLineKeyFailedStart, "error", f.StartError), utc(at)
			p.NextChangeAt = utc(at.Add(failedStartFor))
			p.Asks = nil
			return
		}
		p.Reason = assistantwire.TodoReasonFailedStart
		p.Line, p.Since = line(assistantwire.TodoLineKeyFailedStart, "error", f.StartError), utc(at)
		p.NextChangeAt = utc(at.Add(failedStartFor))
		if f.Origin != "" {
			p.Asks = []assistantwire.OwnerAsk{withRisk(assistantwire.OwnerAsk{ID: "todo:retry@" + listed(at),
				Kind: assistantwire.OwnerAskKindRetry, Home: assistantwire.OwnerAskHomeTodo}, assistantwire.OwnerAskRiskSafe)}
		}
	case state.ExecutionState == "waiting_agent_input":
		p.Reason = assistantwire.TodoReasonAgentAsks
		for _, rn := range r.runs {
			if rn.s == nil {
				continue
			}
			ask := runAsk(rn)
			if ask.ID == string(state.AskID) || ask.Interaction != "" && string(ask.Interaction) == string(state.AskID) {
				p.Asks = []assistantwire.OwnerAsk{ask}
				p.Line, p.Since = line(assistantwire.TodoLineKeyAgentAsks, "run", rn.title(), "text", ask.Text), utc(rn.since())
				break
			}
		}
	case state.ExecutionState == "waiting_owner":
		p.Line = line(assistantwire.TodoLineKeyDecision)
		if ask, src := r.ownAsk(); src != nil && DecisionAskID(src.AskedAt.UTC()) == string(state.AskID) {
			ask.ID, ask.CanWait = string(state.AskID), p.CanWait
			p.addAsk(ask, src)
			p.Line = line(assistantwire.TodoLineKeyDecision, "text", ask.Text, "recommend", ask.Recommend)
			p.Since = utc(src.AskedAt)
		}
	}
}

func (r *reading) canonicalWork(p *placement) {
	f, state := r.f, r.f.Canonical
	switch state.ExecutionState {
	case "waiting_agent_input":
		p.Reason, p.Line = assistantwire.TodoReasonPersonaWorking, line(assistantwire.TodoLineKeyPersonaWorking)
	case "idle", "running":
		if externalRunActive(f) {
			r.externalRunWorkLine(p)
		} else if i := slices.IndexFunc(r.runs, func(rn run) bool { return rn.found }); i >= 0 {
			rn := r.runs[i]
			p.Line = line(assistantwire.TodoLineKeyWorking, "run", rn.title(), "text", cmp.Or(rn.s.Activity, firstLine(rn.s.LastText)))
			p.Since = utc(rn.since())
		}
	}
}
