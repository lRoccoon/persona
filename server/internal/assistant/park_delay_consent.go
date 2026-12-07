package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Internal-delay date parks (#24561): a date is not evidence that someone else must act. When the supervisor says
// that its own or its Agent's next step can wait, the hub asks the owner before suppressing supervision. This is
// deliberately narrow: explicit next_actor=internal, or an unconditional statement that the work can continue now.
// A genuine external date window needs no URL and keeps parking exactly as before.

const (
	nextActorInternal = "internal"

	parkDelayOptionAgree = "park_delay_agree"
	parkDelayOptionNow   = "park_delay_now"
)

// parkDelayState is the original park kept on the consent review. The arguments already passed readPark, so answering
// the card never re-reads model input or invents a new deadline after a restart. ConsumedAt makes a repeated answer
// idempotent and records that this exact consent round produced (or refused) the park.
type parkDelayState struct {
	Reason    string        `json:"reason"`
	Until     time.Time     `json:"until"`
	WaitingOn string        `json:"waiting_on"`
	Evidence  *ParkEvidence `json:"evidence"`
	// Supervisor is the conversation that submitted the original park; the consent review is still its decision.
	Supervisor string     `json:"supervisor,omitempty"`
	Choice     string     `json:"choice,omitempty"`
	ConsumedAt *time.Time `json:"consumed_at,omitempty"`
	DidPark    bool       `json:"did_park,omitempty"`
}

const parkDelayCheck = "park_delay_consent"

// parkEvidenceHasExternalObject reports whether the date names an observable external window/object. A date does
// not require a URL, so Target alone is enough; its absence is what makes a delay evidently internal.
func parkEvidenceHasExternalObject(e *ParkEvidence) bool {
	return e != nil && (strings.TrimSpace(e.Target) != "" || strings.TrimSpace(e.URL) != "" || e.Deploy != nil || e.Watch != nil)
}

// prepareInternalDateEvidence fills only the fields an internal-delay consent needs before ordinary validation.
// A named external date window keeps its original strict evidence contract. Owner decisions keep needs_user.
func prepareInternalDateEvidence(reason, waitingOn string, input *ParkEvidence) *ParkEvidence {
	if waitingOn != parkDate || input != nil && input.Kind != "" && input.Kind != "date" {
		return input
	}
	if input != nil && strings.EqualFold(strings.TrimSpace(input.NextActor), "owner") {
		return input
	}
	actor := ""
	if input != nil {
		actor = strings.TrimSpace(input.NextActor)
	}
	if parkEvidenceHasExternalObject(input) && strings.EqualFold(actor, nextActorExternal) && !unconditionalInternalDelay(reason) {
		return input // a complete explicitly external date wait keeps the unchanged strict evidence contract
	}
	e := input
	if e == nil {
		e = &ParkEvidence{}
	} else {
		e = e.clone()
	}
	e.Kind = "date"
	e.NextActor = nextActorInternal
	if strings.TrimSpace(e.Target) == "" {
		e.Target = "the supervisor's own next step"
	}
	if strings.TrimSpace(e.Wake) == "" {
		e.Wake = "The owner decides whether to postpone; after consent, the recorded time arrives"
	}
	return e
}

var errParkDelayNotPending = errors.New("this postponement consent is no longer waiting")

func internalDelayReason(e *ParkEvidence, reason string) bool {
	if e != nil && strings.EqualFold(strings.TrimSpace(e.NextActor), nextActorInternal) {
		return true
	}
	return unconditionalInternalDelay(reason)
}

// internalParkDelay reports whether a date park is evidently the supervisor's own postponement. An owner decision
// is never converted into this consent; an explicitly external wait keeps its original behavior even when its
// target names a queue or batch.
func internalParkDelay(p Parked) bool {
	if p.WaitingOn != parkDate {
		return false
	}
	if p.Evidence != nil && strings.EqualFold(strings.TrimSpace(p.Evidence.NextActor), "owner") {
		return false
	}
	if unconditionalInternalDelay(p.Reason) {
		return true
	}
	if p.Evidence != nil && strings.EqualFold(strings.TrimSpace(p.Evidence.NextActor), nextActorExternal) {
		return false
	}
	if !parkEvidenceHasExternalObject(p.Evidence) {
		return true
	}
	return internalDelayReason(p.Evidence, p.Reason)
}

// parkDelayDecisionForLang builds the consent decision. why_owner=priority keeps it out of irreversible/
// visible-to-others UI treatment. The caller leaves Deadline zero and Reversible false: silence is never consent.
func parkDelayDecisionForLang(l i18n.Lang, p Parked, loc *time.Location) reviewDecision {
	when := p.Until.In(loc).Format(toolTimeLayout)
	return reviewDecision{
		WhyOwner: whyPriority,
		Headline: i18n.T(l, "assistant-reports.park_delay_headline"),
		Reason: i18n.T(l, "assistant-reports.park_delay_reason", i18n.Args{
			"when": when, "reason": p.Reason,
		}),
		Recommend: i18n.T(l, "assistant-reports.park_delay_now"),
		Options: []DecisionOption{
			{ID: parkDelayOptionNow, Label: i18n.T(l, "assistant-reports.park_delay_now"),
				LeadsTo: i18n.T(l, "assistant-reports.park_delay_now_leads")},
			{ID: parkDelayOptionAgree, Label: i18n.T(l, "assistant-reports.park_delay_agree"),
				LeadsTo: i18n.T(l, "assistant-reports.park_delay_agree_leads", i18n.Args{"when": when})},
		},
		CostOfWaiting: i18n.T(l, "assistant-reports.park_delay_cost"),
	}
}

// pendingParkDelay returns the unconsumed consent on v's latest review.
func pendingParkDelay(v *Supervision) (*TaskReview, *parkDelayState) {
	if v == nil || v.State != reviewNeedsUser || len(v.Reviews) == 0 {
		return nil, nil
	}
	r := &v.Reviews[len(v.Reviews)-1]
	if r.Verdict != reviewNeedsUser || r.ParkDelay == nil || r.ParkDelay.ConsumedAt != nil {
		return nil, nil
	}
	return r, r.ParkDelay
}

// parkDelayOptionID maps the label chosen on this ask to its stable option id.
func parkDelayOptionID(a *acceptAsk, label string) string {
	if a == nil {
		return ""
	}
	for _, o := range a.Options {
		if o.Label == label {
			return string(o.ID)
		}
	}
	if a.Recommend == label {
		for _, o := range a.Options {
			if o.Label == label {
				return string(o.ID)
			}
		}
	}
	return ""
}

func (p *parkDelayState) answerLabel(agree bool, l i18n.Lang) string {
	if agree {
		return i18n.T(l, "assistant-reports.park_delay_agree")
	}
	return i18n.T(l, "assistant-reports.park_delay_now")
}

// unconditionalInternalDelay rejects a statement conditioned on an external event ("after CI passes we can
// continue"), which describes an external wait even when it names our own Agent.
func unconditionalInternalDelay(text string) bool {
	text = strings.ToLower(text)
	phrases := []string{ // i18n-ignore: matching supervisor prose in en/zh-Hans/ja, not user-facing copy
		"our next step", "our own next step", "we can continue", "we can proceed", "we can do it",
		"we could continue", "we could proceed", "we could do it", "we will continue", "we will proceed",
		"the agent can continue", "the agent can proceed", "the agent can do", "the worker can continue",
		"the worker can proceed", "the supervisor can continue", "the supervisor can proceed",
		"the next step is ours", "continue ourselves", "proceed ourselves", "do it ourselves",
		"resume our work", "resume the work", "our own schedule",
		"no external event is needed", "nothing external is needed",
		"内部下一步", "下一步由我们", "我们可以现在继续", "我们可以现在推进", "我们现在就能做", "我们可以继续", // i18n-ignore: supervisor prose matched as data, not UI copy
		"主管可以继续", "agent 可以继续", "agent 可以推进", "worker 可以继续", "无需外部事件", "不需要外部变化", // i18n-ignore: supervisor prose matched as data, not UI copy
		"我们自己的节奏", // i18n-ignore: supervisor prose matched as data, not UI copy
	}
	conditionals := []string{"when ", "after ", "once ", "until ", "if ", "unless ", "depending on", "following ", // i18n-ignore: matches supervisor prose, not UI text
		"之后", "然后", "如果", "除非", "等上游", "等外部", "待外部", "等 CI", "等 ci"} // i18n-ignore: supervisor prose matched as data, not UI copy
	// A condition after the phrase only counts when it names an external event. "until morning" and "after lunch"
	// are the supervisor's own schedule, not an upstream dependency.
	postMarkers := []string{"when ", "after ", "once ", "if ", "unless ", "depending on", "following ", // i18n-ignore: supervisor prose matched as data
		"如果", "除非", "等上游", "等外部", "待外部", "等 ci"} // i18n-ignore: supervisor prose matched as data
	externalCues := []string{"upstream", "release", "ci", "pr", "pull request", "review", "merge", "deploy", // i18n-ignore: external-event vocabulary in supervisor prose
		"approval", "reply", "response", "external", "someone else", "maintainer",
		"上游", "外部", "发布", "合并", "评审", "回复", "部署"} // i18n-ignore: supervisor prose matched as data
	for _, sentence := range strings.FieldsFunc(text, func(r rune) bool {
		return r == '\n' || r == '.' || r == ';' || r == '。' || r == '；'
	}) {
		for _, phrase := range phrases {
			i := strings.Index(sentence, phrase)
			if i < 0 {
				continue
			}
			before := sentence[:i]
			after := sentence[i+len(phrase):]
			if slices.ContainsFunc(conditionals, func(marker string) bool { return strings.Contains(before, marker) }) {
				continue
			}
			if slices.ContainsFunc(postMarkers, func(marker string) bool { return strings.Contains(after, marker) }) &&
				slices.ContainsFunc(externalCues, func(cue string) bool { return strings.Contains(after, cue) }) {
				continue
			}
			return true
		}
	}
	return false
}

// decideParkDelay handles an explicit answer to the internal-delay consent. The decision row and answered ask are
// already committed by the ordinary option/text path. Unlike an ordinary needs_user answer, nothing is relayed to
// the worker: agreeing appends the requested park, and every other answer returns the task to its supervisor now.
func (s *Service) decideParkDelay(ctx context.Context, t Todo, a *acceptAsk, label string, told bool) error {
	r, pending := pendingParkDelay(t.Supervision)
	if r == nil || !r.At.Equal(a.AskedAt) {
		return errParkDelayNotPending
	}
	option := parkDelayOptionID(a, label)
	agree := option == parkDelayOptionAgree
	now := time.Now().UTC()
	if agree && !pending.Until.After(now) {
		agree = false // the requested time passed while awaiting consent: resume now instead of parking in the past
	}
	choice := label
	if choice == "" {
		choice = pending.answerLabel(agree, s.botLang(ctx))
	}
	_, changed, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		cr, cp := pendingParkDelay(cur.Supervision)
		return cr != nil && cr.At.Equal(r.At) && cp != nil
	}, func(v *Supervision) bool {
		cr, cp := pendingParkDelay(v)
		if cr == nil || !cr.At.Equal(r.At) || cp == nil {
			return false
		}
		if agree {
			// Append the park first, then mark the consent on its own review by identity. Appending may reallocate
			// v.Reviews, so cp cannot be used after that point.
			park := Parked{Reason: cp.Reason, Until: cp.Until, WaitingOn: cp.WaitingOn, Evidence: cp.Evidence.clone()}
			reading := &parkWaitReading{Blocker: normalizeParkBlocker(park.Reason), Kind: park.Evidence.Kind,
				Target: strings.TrimSpace(park.Evidence.Target), Count: 1}
			pr := TaskReview{At: now, Verdict: reviewParked, Reason: park.Reason, Until: park.Until,
				WaitingOn: park.WaitingOn, Parks: 1, WaitReading: reading, Evidence: park.Evidence.clone()}
			if pr.Evidence != nil {
				pr.Evidence.RecordedBy = cp.Supervisor
				if pr.Evidence.WakeOn != nil {
					pr.Evidence.WakeOn.After(v.lastParkWakeOn())
				}
			}
			v.Reviews = append(v.Reviews, pr)
			if len(v.Reviews) > 20 {
				copy(v.Reviews, v.Reviews[len(v.Reviews)-20:])
				v.Reviews = v.Reviews[:20]
			}
			v.State = reviewParked
			cr = &v.Reviews[len(v.Reviews)-2]
		} else {
			v.State = ""
			if v.Round > 0 {
				v.State = reviewRework
			}
		}
		cr.ParkDelay.Choice = choice
		cr.ParkDelay.ConsumedAt = &now
		cr.ParkDelay.DidPark = agree
		return true
	}, db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(a.AskedAt)})
	if err != nil {
		return err
	}
	if !changed {
		return errParkDelayNotPending
	}
	s.todoPushOver(t.ID)
	if agree {
		if cur, ok := s.todoNow(t.ID); ok {
			if park := cur.Supervision.parking(); park != nil && park.Evidence != nil && park.Evidence.Kind == "watch" {
				s.startParkWatchSweep(context.WithoutCancel(ctx), now)
			}
		}
		return nil
	}
	// "Do it now", another option, or free text: no park. The ordinary check-decided signal is the immediate handback
	// to the supervisor (its prompt says the answer was not sent to the Agent).
	g := superviseSignal{Todo: t.ID, Kind: sigCheck, Report: checkDecidedReport,
		Key: checkDecidedReport + "@" + a.AskedAt.UTC().Format(time.RFC3339Nano), Detail: choice,
		Decision: s.signalDecision(ctx, a), Told: told}
	if ag := scheduleAgent(t); ag.SessionID != "" {
		g.Machine, g.Session = ag.MachineID, ag.SessionID
	}
	if s.agentSupervised(t) {
		g.To, _ = s.supervisorAboveTask(ctx, t)
	}
	s.signal(g)
	return nil
}
