package assistant

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxAutomaticParks    = 3
	closeoutBackfillMost = 4
	sigParkedSummary     = "parked_summary"
)

type automaticPark struct {
	Dependency string    `json:"dependency"`
	Turn       string    `json:"turn"`
	Count      int       `json:"count"`
	FirstAt    time.Time `json:"first_at"`
	SummaryDay string    `json:"summary_day,omitempty"`
	SummaryTo  string    `json:"summary_to,omitempty"`
}

var closeoutDate = lazyre.New(`\b\d{4}-\d{2}-\d{2}(?:T\d{2}:\d{2}:\d{2}(?:Z|[+-]\d{2}:\d{2}))?\b`)
var closeoutSource = lazyre.New(`https?://[^\s<>"]+`)
var closeoutPRWait = lazyre.New(`(?i)\b(review|reviews|re-review|merge|merging)\b`)
var closeoutOwnPRWork = lazyre.New(`(?i)\b(?:my|our|own)\s+(?:(?:final|upstream)\s+)*(?:review|merge|merging)\b|\b(?:i|we)\s+(?:(?:will|must|need to|have to)\s+)?(?:review|merge|finish|complete|fix|test|verify|deploy)\b|\b(?:review|merge|merging)\s+by\s+(?:me|us)\b`)

// The optional park line uses task_review's existing evidence contract, not another waiting schema.
func closeoutPark(reply string, previous *TaskReview, now time.Time, loc *time.Location) (Parked, bool) {
	c, artifacts, ok := closeout.ParseForWait(reply)
	if !ok || strings.HasSuffix(c.Waiting, "…") || closeoutDisproved(c) {
		return Parked{}, false
	}
	if (c.Unblock == unblockUser || c.Unblock == unblockAgent) && !reportedTimedAction(c.Waiting, now, loc) {
		return Parked{}, false
	}
	if c.Waiting == "" && c.Unblock == unblockOther && (c.Delivery == deliveryPR || c.Delivery == deliveryMerged || c.Delivery == deliveryOff) {
		c.Waiting = c.Missing
	}
	if c.Waiting == "" {
		return Parked{}, false
	}
	// Own unfinished work stays actionable even beside an upstream PR or a recorded receipt.
	if closeoutOwnPRWork.MatchString(c.Waiting) ||
		containsAny(c.Waiting, []string{"等我", "待我", "由我", "我来", "自己复审", "自己评审", "自分で", "私が"}) { // i18n-ignore: literal Agent closeout inputs.
		return Parked{}, false
	}
	// i18n-ignore: literal Agent closeout inputs; an owner's decision must stay actionable.
	if containsAny(strings.ToLower(c.Waiting), []string{"owner decision", "user decision", "user approval", "用户决定", "用户批准", "用户拍板"}) {
		return Parked{}, false
	}
	var body string
	if start := strings.LastIndex(reply, "<closeout"); start >= 0 {
		var complete bool
		body, _, complete = strings.Cut(reply[start:], "</closeout>")
		if !complete {
			return Parked{}, false
		}
	}
	var input struct {
		WaitingOn string        `json:"waiting_on"`
		Until     string        `json:"until"`
		Evidence  *ParkEvidence `json:"evidence"`
	}
	explicit := false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*"))
		key, value, found := strings.Cut(line, ":")
		if !found || key != "park" {
			continue
		}
		if explicit || json.Unmarshal([]byte(value), &input) != nil {
			return Parked{}, false
		}
		explicit = true
	}
	if explicit && (input.Evidence == nil || !strings.Contains(strings.ToLower(c.Waiting),
		strings.ToLower(strings.TrimSpace(input.Evidence.Target)))) {
		return Parked{}, false
	}
	// The evidence derived below is for a wait that passed the owner, own-work and Agent/user-unblock checks above,
	// so its next step is external (admission requires next_actor). An explicit park line and a reused receipt
	// keep their own: an Agent states it, and an older receipt without it goes back to the supervisor.
	if !explicit {
		prText := c.Waiting
		for _, a := range artifacts {
			prText += "\n" + a.Ref
		}
		prSource := closeoutPRSource(prText)
		if prSource != "" && prSource != closeoutPRSource(reply) {
			return Parked{}, false
		}
		// Reuse an inspected receipt only when this closeout explicitly names the same target and source.
		if previous != nil && previous.Evidence != nil && previous.Reply == nil && previous.Decided == "" &&
			closeoutBinds(c, artifacts, previous.Evidence) {
			input.WaitingOn, input.Evidence = previous.WaitingOn, previous.Evidence.clone()
			if input.Evidence.Kind == "date" {
				input.Until = previous.Until.Format(time.RFC3339)
			}
		} else if deployment := reportedDeploymentWait(c.Waiting); deployment != nil {
			input.WaitingOn = parkExternalEvent
			input.Evidence = &ParkEvidence{Kind: parkExternalEvent, Target: c.Waiting, Wake: c.Waiting,
				NextActor: nextActorExternal, Deploy: deployment}
		} else if at, dated := reportedWaitDeadline(c.Waiting, now, loc); dated {
			input.WaitingOn, input.Until = parkDate, at.Format(time.RFC3339)
			input.Evidence = &ParkEvidence{Kind: "date", Target: c.Waiting, Wake: c.Waiting, NextActor: nextActorExternal}
		} else if source := prSource; source != "" && upstreamCloseout(c.Waiting) {
			// The PR is an external object, not proof that a reviewer was contacted.
			input.WaitingOn = parkExternalEvent
			input.Evidence = &ParkEvidence{Kind: "external_event", Target: c.Waiting, URL: source, Wake: c.Waiting,
				NextActor: nextActorExternal}
		} else if externalCloseout(c.Waiting) {
			source := strings.TrimRight(closeoutSource.FindString(c.Waiting), ".,;)")
			if source == "" {
				for _, a := range artifacts {
					if a.Kind != "build" && a.Kind != "url" {
						continue
					}
					u, err := url.Parse(a.Ref)
					if err != nil {
						continue
					}
					name := strings.Trim(strings.TrimSuffix(u.Path, "/"), "/")
					if i := strings.LastIndex(name, "/"); i >= 0 {
						name = name[i+1:]
					}
					if len(name) >= 3 && strings.Contains(c.Waiting, name) && parkSourceURL(a.Ref) {
						if source != "" && source != a.Ref {
							return Parked{}, false
						}
						source = a.Ref
					}
				}
			}
			if source == "" || parkReviewURL(source) {
				return Parked{}, false // review/contact evidence must not be invented from a PR link
			}
			input.WaitingOn = parkExternalEvent
			input.Evidence = &ParkEvidence{Kind: "external_event", Target: c.Waiting, URL: source, Wake: c.Waiting,
				NextActor: nextActorExternal}
		}
		if input.Evidence != nil && input.Until == "" && input.Evidence.Kind != parkDate {
			// Synthesized closeout waits carry no until field in plain closeout text; apply the documented
			// bounded automatic-closeout fallback deadline while keeping readPark's explicit-until rule
			// for manual task_review(parked) and explicit park: lines (#9914, #21277).
			input.Until = parkDefault.String()
		}
	}
	p, err := readPark(c.Waiting, input.Until, input.WaitingOn, input.Evidence, now)
	if err != nil {
		return Parked{}, false
	}
	return p, true
}

func upstreamCloseout(waiting string) bool {
	// i18n-ignore: literal Agent upstream-wait inputs, not a sent-contact assertion.
	intent := closeoutPRWait.MatchString(waiting) || containsAny(waiting, []string{"评审", "复审", "复评", "合并", "合入", "レビュー", "マージ"})
	// i18n-ignore: require an external actor; generic pending/waiting wording is not evidence of one.
	external := containsAny(strings.ToLower(waiting), []string{"upstream", "maintainer", "reviewer", "上游", "维护者", "评审人", "评审者", "メンテナー", "レビュアー", "レビュー担当"})
	return intent && external
}

func closeoutPRSource(reply string) string {
	var source string
	for _, link := range closeoutSource.FindAllString(reply, -1) {
		link = triageNormalizePRURL(strings.TrimRight(link, ".,;)]}`"))
		if !parkReviewURL(link) {
			continue
		}
		if source != "" && source != link {
			return "" // Different PRs in the same reply need a supervisor to disambiguate the wait.
		}
		source = link
	}
	return source
}

// Reconcile pre-start stops even when their idle receipt was already told, and timed runtime waits without relying
// on the outcome of a stopped-turn judgment. Read each ready task once per runtime report or manager start.
func (s *Service) backfillCloseout(ctx context.Context, t Todo, lists machineSessions, now time.Time) (Todo, bool) {
	if t.Supervision == nil || t.DoneAt != nil {
		return t, false
	}
	st := t.Supervision.state(t)
	if st != "" && st != reviewRework {
		return t, false
	}
	waiting := t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil
	externalWithoutURL := waiting && t.WaitState.WaitingOn == assistantwire.WaitExternal &&
		!waitsForSupervisor(t, t.WaitState) && runtimeWaitSource(t, t.WaitState) == ""
	if externalWithoutURL && taskReportedDoneProgress(t) && runtimeDeploymentWait(t.WaitState) == nil {
		return t, false
	}
	timedRuntimeWait := externalWithoutURL || waiting && t.WaitState.WaitingOn == assistantwire.WaitDate
	agents := s.taskAgentsIn(ctx, t, lists)
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && lists[a.MachineID].err != nil {
			return t, false
		}
	}
	agents = currentTaskAgents(agents, supersededAgents(t, agents))
	if current, changed := s.backfillStoppedWait(ctx, t, agents, now); changed {
		return current, true
	}
	if len(agents) != 1 || agents[0].Status != proto.StatusDone || !timedRuntimeWait && agents[0].UpdatedAt.After(s.born) {
		return t, false
	}
	b := &s.supervise
	b.mu.Lock()
	scanned := b.closeoutScanned[t.ID]
	for _, g := range b.pending {
		if g.Todo != t.ID {
			continue
		}
		switch g.Kind {
		case sigIdle, sigStalled, sigOrphaned, sigAllStopped, sigStuck, sigStuckEscalated:
		default:
			if timedRuntimeWait && g.Kind == sigReport {
				continue
			}
			b.mu.Unlock()
			return t, false
		}
	}
	b.mu.Unlock()
	if scanned {
		return t, false
	}
	agents, wake, ok := s.mechanicalAgents(ctx, t, agents, now)
	if !ok || !wake.IsZero() || len(agents) != 1 || !timedRuntimeWait && agents[0].UpdatedAt.After(s.born) {
		return t, false
	}
	b.mu.Lock()
	if b.closeoutScanned[t.ID] {
		b.mu.Unlock()
		return t, false
	}
	if b.closeoutScanned == nil {
		b.closeoutScanned = map[string]bool{}
	}
	b.closeoutScanned[t.ID] = true
	b.mu.Unlock()
	// Reuse this sweep's reachable inventory; admission still rechecks current-turn identity before the write CAS.
	if s.parkCloseout(ctx, t, agents[0], now) {
		if e, ok := s.turnOf(ctx, t.ID); ok && e.Machine == agents[0].MachineID &&
			e.Session == agents[0].SessionID && e.Rev == agents[0].Rev && e.Signal != nil && e.Signal.Kind == sigIdle {
			s.turnsTold(ctx, []superviseSignal{{Todo: t.ID, Kind: sigIdle, Key: e.Signal.Key}})
		}
		b.mu.Lock()
		for key, g := range b.pending {
			if g.Todo == t.ID {
				switch g.Kind {
				case sigIdle, sigStalled, sigOrphaned, sigAllStopped, sigStuck, sigStuckEscalated:
					delete(b.pending, key)
				}
			}
		}
		b.mu.Unlock()
	}
	if current, ok := s.todoNow(t.ID); ok {
		return current, true
	}
	return t, true
}

// Missing transcript/facts and failed writes do not consume the one startup inspection.
func (s *Service) retryCloseoutBackfill(id string) {
	s.supervise.mu.Lock()
	delete(s.supervise.closeoutScanned, id)
	s.supervise.mu.Unlock()
}

func externalCloseout(waiting string) bool {
	text := strings.ToLower(waiting)
	// i18n-ignore: these are literal Agent closeout inputs, not user-facing strings.
	if containsAny(text, []string{"approval", "permission", "reply", "review", "owner", "批准", "拍板", "回复", "复审", "返事", "承認"}) {
		return false
	}
	// i18n-ignore: literal Agent closeout inputs.
	return containsAny(text, []string{"deploy", "release", "event", "check run", "部署", "发布", "事件", "デプロイ", "リリース"})
}

func closeoutBinds(c proto.Closeout, artifacts []proto.WorkArtifact, e *ParkEvidence) bool {
	source := e.URL
	if e.Contact != nil && source == "" {
		source = e.Contact.URL
	}
	bound := source != "" && (strings.Contains(c.Waiting, source) || slices.ContainsFunc(artifacts, func(a proto.WorkArtifact) bool {
		return a.Ref == source
	}))
	if !bound {
		return false
	}
	text := strings.ToLower(c.Waiting)
	if strings.Contains(text, strings.ToLower(e.Target)) {
		return true
	}
	switch e.Kind {
	case "external_event":
		if parkReviewURL(e.URL) {
			return upstreamCloseout(c.Waiting)
		}
		return externalCloseout(c.Waiting)
	case "merge_review":
		// i18n-ignore: literal Agent closeout inputs; the exact source already binds the recorded reviewer.
		return containsAny(text, []string{"review", "merge", "复审", "合并", "レビュー", "マージ"})
	case "person_reply":
		// i18n-ignore: literal Agent closeout inputs, paired with the exact sent-message source.
		return containsAny(text, []string{"reply", "respond", "回复", "返事"})
	}
	return false
}

func automaticDependency(p Parked) string {
	e := p.Evidence
	parts := []string{e.Kind, e.URL}
	if e.Kind == parkExternalEvent && e.URL == "" {
		parts = append(parts, e.Target)
	}
	if e.Contact != nil {
		parts = append(parts, strings.ToLower(e.Target), e.Contact.URL)
	}
	if e.Kind == "date" {
		parts = append(parts, p.Until.Format(time.RFC3339))
	}
	b, _ := json.Marshal(parts)
	return string(b)
}

func lastAutomatic(v *Supervision) *automaticPark {
	if v == nil || len(v.Reviews) == 0 {
		return nil
	}
	return v.Reviews[len(v.Reviews)-1].Automatic
}

func runtimeCloseoutPark(t Todo, now time.Time) (Parked, bool) {
	w := t.WaitState
	if t.Phase != assistantwire.TaskPhaseWaiting || w == nil {
		return Parked{}, false
	}
	if b := t.currentRuntimeBlock(); b != nil {
		_, checksTab := runtimeWaitPR(w.Target.Ref)
		if b.Recheck || checksTab {
			return Parked{}, false // the recorded recheck covers unsupported waits and checks
		}
	}
	e := &ParkEvidence{Target: w.Target.Ref, Wake: w.Reason, NextActor: nextActorExternal}
	var until string
	if !w.Until.IsZero() {
		until = w.Until.UTC().Format(time.RFC3339)
	}
	switch w.WaitingOn {
	case assistantwire.WaitDate:
		e.Kind = parkDate
	case assistantwire.WaitExternal:
		if waitsForSupervisor(t, w) {
			return Parked{}, false
		}
		e.Kind = parkExternalEvent
		e.Deploy = runtimeDeploymentWait(w)
		e.URL = runtimeWaitSource(t, w)
		if githubParkPRURL(e.URL) != "" && upstreamCloseout(w.Reason) {
			e.PREvent = prEventTerminalOrReview
			// i18n-ignore: literal Agent merge-wait input.
			if containsAny(strings.ToLower(w.Reason), []string{"merge", "合入", "合并", "マージ"}) {
				e.PREvent = prEventMerged
			}
		}
		if e.URL == "" && e.Deploy == nil {
			if taskReportedDoneProgress(t) {
				return Parked{}, false
			}
			// The runtime report names the wait. A timer can bring it back without claiming a provider subscription.
			deadline := w.Until
			if deadline.IsZero() {
				if t.runtimeAt.IsZero() {
					return Parked{}, false
				}
				deadline = t.runtimeAt.Add(unobservedExternalWait)
			}
			return Parked{Reason: clip(oneLine(w.Reason), 200), Until: deadline,
				WaitingOn: parkExternalEvent, Evidence: e}, true
		}
	default:
		return Parked{}, false // an owner decision or an unresolved reference goes through supervision
	}
	// This deadline was already accepted or recovered from a stopped turn. Keep its original instant even
	// when recovery is late; only new manual parks need a full minute of remaining lead time.
	validationNow := now
	if !w.Until.IsZero() && w.Until.Sub(now) < parkMin {
		validationNow = w.Until.Add(-parkMin)
	}
	p, err := readPark(w.Reason, until, e.Kind, e, validationNow)
	return p, err == nil
}

// A third unchanged attempt goes to the supervisor. Replaying one stopped turn never spends another attempt.
func (s *Service) parkCloseout(ctx context.Context, t Todo, c proto.Session, now time.Time) bool {
	if cur, ok := s.todoNow(t.ID); ok {
		t = cur
	}
	if t.Supervision == nil || s.agentSupervised(t) || c.UpdatedAt.After(now) {
		return false
	}
	var p Parked
	var ok bool
	if t.hasTaskRuntime() {
		p, ok = runtimeCloseoutPark(t, now)
	} else {
		_, reply := s.triageRead(ctx, c.MachineID, c)
		if reply == "" {
			reply = c.LastText
		}
		if reply == "" {
			s.retryCloseoutBackfill(t.ID)
			return false
		}
		var previous *TaskReview
		if n := len(t.Supervision.Reviews); n > 0 {
			previous = &t.Supervision.Reviews[n-1]
		}
		p, ok = closeoutPark(reply, previous, now, s.location(ctx))
	}
	if !ok {
		return false
	}
	target, err := s.resolveParkTarget(ctx, t, p.Evidence)
	if t.hasTaskRuntime() && p.WaitingOn == parkExternalEvent && p.Evidence.URL == "" && parkSourceURL(p.Evidence.Target) {
		// Even a timed recheck must not treat a link back to the task or its supervisor as an external source.
		source := *p.Evidence
		source.URL = p.Evidence.Target
		target, err = s.resolveParkTarget(ctx, t, &source)
	}
	if err != nil || verifyParkTarget(t, target) != nil {
		return false
	}
	dependency := automaticDependency(p)
	prWait := p.Evidence.Kind == "merge_review" ||
		p.Evidence.Kind == "external_event" && parkReviewURL(p.Evidence.URL)
	if prWait {
		if (t.PRURL != p.Evidence.URL && !slices.Contains(t.PRs, p.Evidence.URL)) || !s.stagePRDelivers(ctx, t.ID, p.Evidence.URL) {
			return false
		}
		fact := prFacts(t, p.Evidence.URL)
		if fact == nil || fact.CheckedAt.After(now) || now.Sub(fact.CheckedAt) > triagePRStatusFreshFor {
			s.retryCloseoutBackfill(t.ID)
			return false
		}
		if fact.State != "open" || fact.HeadOID == "" || fact.Draft || fact.Conflicts || fact.Review == "changes_requested" ||
			fact.Checks == "failure" || fact.Checks == "failing" {
			return false
		}
		dependency += "|" + fact.HeadOID + "|" + fact.Review + "|" + fact.Checks
	}
	turn := c.MachineID + "/" + c.SessionID + "@" + c.UpdatedAt.UTC().Format(time.RFC3339Nano)
	latest, present := s.session(ctx, c.MachineID, c.SessionID)
	recoveredStop := false
	if b := t.currentRuntimeBlock(); b != nil && t.WaitState != nil {
		recoveredStop = b.Agent.MachineID == c.MachineID && b.Agent.SessionID == c.SessionID && b.Since.Equal(c.UpdatedAt)
	}
	if !present || !sameTurn(latest, c.UpdatedAt) || (latest.Status != proto.StatusDone && !(recoveredStop && latest.Status == proto.StatusIdle)) ||
		latest.State == proto.StateWorking || latest.State == proto.StateNeedsYou ||
		latest.PendingInteractions > 0 || len(latest.Queued) != 0 || latest.TurnError != "" || latest.ReadOnlyReason != "" {
		return false
	}
	parked := false
	_, _, err = s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		return verifyParkTarget(cur, target) == nil && s.investigationTransitionError(ctx, cur, cur.Supervision, p.Evidence) == nil
	}, func(v *Supervision) bool {
		cur, exists := s.todoNow(t.ID)
		if !exists || cur.DoneAt != nil || v.state(cur) != "" && v.state(cur) != reviewRework || v.Waits != nil ||
			!v.UpdatedAt.Equal(t.Supervision.UpdatedAt) ||
			!sameTaskRuntime(cur, t) ||
			cur.PRURL != t.PRURL || !slices.Equal(cur.PRs, t.PRs) ||
			!slices.EqualFunc(cur.Agents, t.Agents, func(a, b TodoAgent) bool {
				return a.MachineID == b.MachineID && a.SessionID == b.SessionID &&
					(a.ReleasedAt == nil) == (b.ReleasedAt == nil) && (a.DismissedAt == nil) == (b.DismissedAt == nil)
			}) {
			return false
		}
		if prWait {
			fact := prFacts(cur, p.Evidence.URL)
			if fact == nil || fact.State != "open" || fact.Draft || fact.Conflicts ||
				fact.CheckedAt.After(now) || now.Sub(fact.CheckedAt) > triagePRStatusFreshFor ||
				dependency != automaticDependency(p)+"|"+fact.HeadOID+"|"+fact.Review+"|"+fact.Checks {
				return false
			}
		}
		a := automaticPark{Dependency: dependency, Turn: turn, Count: 1, FirstAt: now.UTC()}
		if prev := lastAutomatic(v); prev != nil && prev.Dependency == dependency {
			a = *prev
			if prev.Turn != turn {
				a.Count = min(maxAutomaticParks, a.Count+1)
			}
			a.Turn = turn
			if a.Count >= maxAutomaticParks || prev.Turn == turn {
				changed := prev.Turn != turn
				*v.Reviews[len(v.Reviews)-1].Automatic = a
				return changed
			}
		}
		v.State, v.Waits = reviewParked, nil
		v.Reviews = append(v.Reviews, TaskReview{At: now.UTC(), Verdict: reviewParked, By: "closeout",
			Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn, Parks: a.Count, Evidence: p.Evidence, Automatic: &a, WaitReading: v.captureParkReading(p, nil)})
		if len(v.Reviews) > 20 {
			v.Reviews = v.Reviews[len(v.Reviews)-20:]
		}
		parked = true
		return true
	})
	if err != nil {
		s.retryCloseoutBackfill(t.ID)
		s.logf("task %s: closeout parking failed: %v", t.ID, err)
		return false
	}
	if parked {
		s.logf("task %s: automatically parked from closeout (evidence=%s, until=%s)",
			t.ID, p.Evidence.Kind, p.Until.UTC().Format(time.RFC3339))
	}
	return parked
}

// automaticParkSummaryTo fixes the logical target routeTo would choose. Delivery still checks reachability; an
// optimistic dispatcher lookup here only covers the no-main fallback and keeps generation and revalidation consistent.
func (s *Service) automaticParkSummaryTo(ctx context.Context, cfg Settings, t Todo) string {
	if to := s.digestTo(ctx, cfg, superviseSignal{Todo: t.ID}); to != "" {
		return to
	}
	return s.dispatcherOf(t.ID, func(string) bool { return true })
}

// One morning batch, starting the day after admission; never one immediate model wake per new park.
func (s *Service) automaticParkSummary(ctx context.Context, t Todo, now time.Time) (superviseSignal, bool) {
	r := t.Supervision.parking()
	if t.DoneAt != nil || r == nil || r.Automatic == nil || !now.Before(r.Until) {
		return superviseSignal{}, false
	}
	a := r.Automatic
	day := now.Format(time.DateOnly)
	to := s.automaticParkSummaryTo(ctx, s.settings(ctx), t)
	if now.Hour() < 9 || !a.FirstAt.In(now.Location()).Before(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())) ||
		to == "" || a.SummaryDay == day && a.SummaryTo == to {
		return superviseSignal{}, false
	}
	return superviseSignal{Todo: t.ID, Kind: sigParkedSummary, Key: day + "|" + a.Dependency,
		To: to, At: now}, true
}

func (s *Service) automaticParksTold(ctx context.Context, list []superviseSignal) {
	for _, g := range list {
		if g.Kind != sigParkedSummary {
			continue
		}
		_, _, err := s.updateSupervision(ctx, g.Todo, func(v *Supervision) bool {
			r := v.parking()
			if r == nil || r.Automatic == nil || g.Key != g.At.Format(time.DateOnly)+"|"+r.Automatic.Dependency {
				return false
			}
			r.Automatic.SummaryDay, r.Automatic.SummaryTo = g.At.Format(time.DateOnly), g.To
			return true
		})
		if err != nil {
			s.logf("task %s: automatic parking summary receipt: %v", g.Todo, err)
		}
	}
}

// A final blocked closeout is not an ordinary progress report. Recover its durable wait even when an earlier
// progress report initialized runtime working. A settled helper does not prevent the primary's deployment wait.
func (s *Service) backfillStoppedWait(ctx context.Context, t Todo, agents []proto.Session, now time.Time) (Todo, bool) {
	if !t.hasTaskRuntime() || len(agents) == 0 || t.Supervision.Waits != nil {
		return t, false
	}
	var primary proto.Session
	gone := supersededAgents(t, agents)
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || gone[[2]string{a.MachineID, a.SessionID}] {
			continue
		}
		var session proto.Session
		for _, c := range agents {
			if c.MachineID == a.MachineID && c.SessionID == a.SessionID {
				session = c
				break
			}
		}
		if session.SessionID == "" || session.UpdatedAt.IsZero() || session.UpdatedAt.Before(a.LinkedAt) || !taskAgentSettledIn(t, agents, session) || session.State == proto.StateWorking || session.Starting || session.AwaitsReply || session.Loop != nil || len(session.Queued) != 0 || session.TurnError != "" || session.ReadOnlyReason != "" {
			return t, false
		}
		if a.Via == "" {
			if primary.SessionID != "" {
				return t, false
			}
			primary = session
		}
	}
	if primary.SessionID == "" || primary.UpdatedAt.After(now) {
		return t, false
	}
	if work := t.Supervision.ownerSessionWork(primary.MachineID, primary.SessionID); work != nil &&
		work.Instruction != nil && work.Instruction.NeedsReport {
		return t, false // a verified new owner instruction needs the supervisor's disposition first
	}
	if t.WaitState != nil {
		if runtimeDeploymentWait(t.WaitState) != nil && s.parkCloseout(ctx, t, primary, now) {
			current, _ := s.todoNow(t.ID)
			return current, true
		}
		return t, false
	}
	if (t.Phase != assistantwire.TaskPhaseWorking && t.Phase != assistantwire.TaskPhaseReviewing) || !primary.UpdatedAt.After(t.runtimeAt) {
		return t, false
	}
	_, reply := s.triageRead(ctx, primary.MachineID, primary)
	if reply == "" {
		reply = primary.LastText
	}
	co, artifacts, ok := closeout.ParseForWait(reply)
	if !ok || closeoutDisproved(co) || (co.Status != proto.CloseoutBlocked && co.Status != proto.CloseoutNotDone) || co.Waiting == "" {
		return t, false
	}
	latest, exists := s.session(ctx, primary.MachineID, primary.SessionID)
	if !exists || !sameTurn(latest, primary.UpdatedAt) || latest.State == proto.StateWorking || latest.PendingInteractions > 0 || len(latest.Queued) != 0 {
		return t, false
	}
	declaration := co.Waiting
	if len(reportedDeploymentHead.FindAllString(declaration, -1)) == 0 {
		for _, artifact := range artifacts {
			if artifact.Kind == "commit" {
				if match := reportedDeploymentHead.FindStringSubmatch("commit " + artifact.Ref); len(match) == 2 && match[1] == artifact.Ref {
					declaration += " commit " + artifact.Ref
				}
			} else if artifact.Kind == "pr" {
				for _, raw := range closeoutSource.FindAllString(artifact.Ref, -1) {
					if url := githubParkPRURL(strings.TrimRight(raw, ").,;")); strings.HasPrefix(url, "https://github.com/nwverse/persona/pull/") && slices.Contains(polledPRs(t), url) {
						declaration += " " + strings.Join(reportedDeploymentHead.FindAllString(artifact.Ref, -1), " ")
						break
					}
				}
			}
		}
	}
	var wait *assistantwire.TaskWaitState
	phase := assistantwire.TaskPhaseWorking
	if d := reportedTaskDeploymentWait(t, declaration, now); d != nil && co.Unblock != unblockUser && !strings.HasSuffix(co.Waiting, "…") {
		deploymentNote := " [wait until local_hub nwverse/persona contains commit " + d.Commit + "]"
		reason := knowledge.ClipBytes(oneLine(co.Waiting), 600-len(deploymentNote)) + deploymentNote
		candidate := &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal, Target: assistantwire.TaskWaitTarget{Ref: d.Commit, Summary: clip(oneLine(co.Waiting), 200)}, Reason: reason, Until: primary.UpdatedAt.Add(reportedBlockRecheck)}
		if runtimeDeploymentWait(candidate) == nil {
			candidate.Reason = deploymentNote
		}
		if runtimeDeploymentWait(candidate) != nil {
			wait, phase = candidate, assistantwire.TaskPhaseWaiting
		}
	}
	if wait == nil {
		// Parse the completed turn's date against its own stop time, so a later recovery cannot move it.
		if p, ok := closeoutPark(reply, nil, primary.UpdatedAt, s.location(ctx)); ok && p.WaitingOn == parkDate {
			wait = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDate,
				Target: assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetTime, Ref: p.Until.Format(time.RFC3339)},
				Reason: knowledge.ClipBytes(oneLine(co.Waiting), 600), Until: p.Until}
			phase = assistantwire.TaskPhaseWaiting
		}
	}
	if old := t.currentRuntimeBlock(); old != nil {
		if wait == nil {
			return t, false // the existing reported blocker already owns its reminder and deadline
		}
		if wait.WaitingOn == assistantwire.WaitExternal && !old.Due.IsZero() && old.Due.Before(wait.Until) {
			wait.Until = old.Due
		}
	}
	block, _ := newTaskRuntimeBlock(t, SessionRef{MachineID: primary.MachineID, SessionID: primary.SessionID}, wait, "", co.Waiting, primary.UpdatedAt)
	block.Closeout = true
	if err := s.recordTaskRuntimeReport(ctx, t, primary.MachineID, primary.SessionID, upReportBlocked, phase, wait, "", block, primary.UpdatedAt); err != nil {
		return t, false
	}
	current, exists := s.todoNow(t.ID)
	if !exists {
		return t, false
	}
	s.logf("task %s: recovered stopped closeout wait (deployment=%t, due=%s)", t.ID, wait != nil, block.Due.UTC().Format(time.RFC3339))
	if wait != nil {
		s.parkCloseout(ctx, current, primary, now)
		current, _ = s.todoNow(t.ID)
	} else {
		s.signal(superviseSignal{Todo: t.ID, Kind: sigReport, Report: upReportBlocked, Key: "closeout-wait@" + primary.UpdatedAt.UTC().Format(time.RFC3339Nano), Machine: primary.MachineID, Session: primary.SessionID,
			Detail: prompts.RenderAgentWaitUnscheduled(prompts.AgentWaitUnscheduled{Lang: string(s.botLang(ctx)), Text: co.Waiting})})
	}
	return current, true
}
