package models

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Picking a tier's candidate (#14700, docs/assistant/model-profiles.md "Candidates and aliases"). A tier (an Agent
// preset) lists one or more ordered candidates; every start on a tier goes through pickTierCandidate, so the plan
// card's preview, a task's start, agent_start and conversation_new all take the same one:
//
//   - the tier is found by its name, else by an alias (strong still finds core);
//   - one candidate keeps its preset; a task dispatch still checks its quota;
//   - with several, a candidate whose launcher this computer lacks or whose latest health check failed is passed over,
//     and the first usable one in the user's order is taken; with none usable, the first, so the start's own refusal
//     or health detour says why as it always did.
//
// Nothing outside the tier's list is ever chosen. Among the usable candidates the scorer (candidate_score.go, #14701)
// picks by quota headroom and measured efficiency, keeping the user's order on a tie; tierRank, when set, replaces it.
// A continuation or retry keeps the candidate its previous Agent ran on (candidate_keep.go) unless a clear problem
// re-picks it.

const (
	TierReasonOnly        = "only"        // the tier lists one candidate
	TierReasonFirst       = "first"       // the first candidate, usable (or none was)
	TierReasonUnavailable = "unavailable" // an earlier candidate cannot start on this computer now
	dispatchPolicyArg     = "policy"      // dispatch args: the non-default candidate policy
)

// TierFacts are what a pick knows of the start.
type TierFacts struct {
	Machine string        // the computer the start is for ("" unknown: availability is then not judged on a list)
	Profile *ModelProfile // nil: the profile in use; a trial (#14702) passes one that is not
	// Keep is the previous Agent's dispatch of the same task and what the re-pick rule reads (nil: a first start).
	Keep *TierKeep
	// Launcher and Model are the start's explicit fields, applied before candidate validation: a different
	// launcher bypasses the tier, while an explicit model replaces the saved candidate model for the check.
	Launcher           string
	Model              string
	TaskDispatch       bool `json:"-"`
	ScheduledChat      bool `json:"-"`
	RequireTaskCatalog bool `json:"-"`
}

// TierPick is the candidate chosen for a start on a tier, and why.
type TierPick struct {
	Profile      string    // the profile's id
	Active       bool      // the profile is the one in use (a trial's is not)
	Name         string    // the tier's own name (an alias resolved)
	description  string    // the tier's description, used for runbook/ops classification
	Tier         ModelTier // the chosen candidate as a one-candidate tier, with the tier's description
	Policy       string    // pace (the default) or ordered
	Candidate    int       // its position, 0 the first
	Of           int       // how many the tier lists
	Reason       string    // tierReasonOnly, tierReasonFirst, tierReasonUnavailable, or the ranker's
	Checks       []TierCandidateCheck
	QuotaNote    string `json:"-"`
	QuotaBlocked bool   `json:"-"`
	// Scores is every candidate's score, headroom and efficiency when the scorer chose (several candidates only).
	Scores []candidateScore
	// Args are the reason's arguments beyond the passed-over list: the kept candidate, the rule that switched.
	Args map[string]any
	// Bypass leaves an explicitly named launcher alone: the tier neither validates nor fills this start.
	Bypass bool
	// ResolvedModel is the caller's explicit model as accepted by the launcher's catalog (its resolved spelling).
	ResolvedModel string
}

// TierCandidateCheck is one candidate as the pick judged it (several candidates only).
type TierCandidateCheck struct {
	Index         int    `json:"index"`
	Launcher      string `json:"launcher"`
	Model         string `json:"model,omitempty"`
	Available     bool   `json:"available"`
	ModelRejected bool   `json:"model_rejected,omitempty"`
	Reason        string `json:"reason,omitempty"`
	agent         string
	label         string
	headroom      candidateHeadroom
	QuotaReset    time.Time `json:"-"`
}

// TierRankInput is what a ranker is given: the tier, the computer, and every candidate as judged, the usable ones
// (Available) in the user's order.
type TierRankInput struct {
	Profile     string
	Active      bool
	Tier        string
	Description string
	Machine     string
	Policy      string
	Exclude     int
	List        []TierCandidate
	Checks      []TierCandidateCheck
}

// tierRanker picks among the usable candidates: the index of one of them with its reason, or false to keep the
// user's order. An index that is not a usable candidate is ignored.
type tierRanker func(ctx context.Context, in TierRankInput) (index int, reason string, ok bool)

// PickTierCandidate is the candidate a start on tier runs on, in the profile in use (or facts.Profile).
func (c *Component) PickTierCandidate(ctx context.Context, tier string, facts TierFacts) (TierPick, error) {
	p, active := facts.Profile, false
	if p == nil {
		var id string
		var err error
		p, id, err = c.ActiveModelProfile(ctx)
		if err != nil {
			return TierPick{}, err
		}
		if p == nil && id != "" {
			return TierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_active_profile_missing", i18n.Args{"profile": i18n.Verbatim(id)})
		}
		if p == nil {
			return TierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_no_active_profile")
		}
		active = true
	}
	return c.pickTierCandidateKeeping(ctx, p, active, tier, facts)
}

// pickTierCandidateIn is pickTierCandidate in profile p, which is the one in use when active.
func (c *Component) pickTierCandidateIn(ctx context.Context, p *ModelProfile, active bool, tier, machine string) (TierPick, error) {
	return c.pickTierCandidateKeeping(ctx, p, active, tier, TierFacts{Machine: machine})
}

// pickTierCandidateKeeping is pickTierCandidateIn for a start that may keep its previous Agent's candidate (keep).
func (s *Component) pickTierCandidateKeeping(ctx context.Context, p *ModelProfile, active bool, tier string, facts TierFacts) (TierPick, error) {
	name, ok := p.LookupTier(tier)
	if !ok {
		return TierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_tier_not_found", i18n.Args{
			"profile": i18n.Verbatim(cmp.Or(p.Name, p.ID)), "tier": i18n.Verbatim(strings.TrimSpace(tier)),
			"tiers": i18n.Verbatim(strings.Join(slices.Sorted(maps.Keys(p.Tiers)), ", ")),
		})
	}
	t := p.Tiers[name]
	configured := slices.Clone(s.ReprojectCandidates(ctx, t.List()))
	if facts.ScheduledChat {
		var err error
		configured, err = s.host.TaskTierCandidates(ctx, name, facts.Machine, configured, facts.RequireTaskCatalog)
		if err != nil {
			return TierPick{}, err
		}
	}
	list := slices.Clone(configured)
	pick := TierPick{Profile: p.ID, Active: active, Name: name, description: t.Description, Policy: t.Policy(), Of: len(list), Reason: TierReasonOnly}
	if facts.Launcher != "" && facts.Launcher != list[0].Launcher {
		pick.Candidate, pick.Bypass = -1, true
		return pick, nil
	}
	if facts.Model != "" {
		for i := range list {
			list[i].Model = facts.Model
		}
	}
	avail := s.dispatchAvailability(ctx, facts.Machine, facts.TaskDispatch)
	if !s.keepTierCandidate(ctx, p, avail, facts.Keep, &pick, list) && len(t.List()) > 1 {
		usable := s.chooseTierCandidate(ctx, avail, &pick, list, -1)
		if !usable && allTierModelsRejected(pick.Checks) {
			return TierPick{}, s.tierCandidatesRejected(ctx, name, pick.Checks)
		}
	}
	if pick.Candidate < 0 || pick.Candidate >= len(list) {
		return TierPick{}, s.tierCandidatesRejected(ctx, name, pick.Checks)
	}
	if avail.taskDispatch && len(list) == 1 {
		candidate := list[0]
		check := avail.candidateCheck(ctx, candidate, avail.CheckQuota(ctx, candidate.Launcher, candidate.Model), pick.Policy)
		if !check.QuotaReset.IsZero() {
			pick.Checks = []TierCandidateCheck{check}
		}
	}
	pick.QuotaNote, pick.QuotaBlocked = pick.QuotaExplanation(s.host.Lang(ctx), avail.now)
	if pick.QuotaBlocked {
		if pick.Args == nil {
			pick.Args = map[string]any{}
		}
		pick.Args["recovers_at"] = pick.quotaRecovery(avail.now).UTC().Format(time.RFC3339)
	}
	c := list[pick.Candidate]
	if proto.IsExternalLauncher(c.Launcher) {
		return TierPick{}, i18n.Err("external-adapter.purpose_unsupported")
	}
	if facts.Model != "" {
		pick.ResolvedModel = c.Model
		c = configured[pick.Candidate]
	}
	pick.Tier = t.On(c)
	return pick, nil
}

// chooseTierCandidate judges every candidate of a tier with several on machine and takes the first usable one in
// order (the scorer, or tierRank when set, may take another usable one); with none usable, the first one no catalog
// refused, so a health detour can explain it. exclude (-1: none) is a candidate a continuation switched away from,
// judged unusable for this pick.
func (s *Component) chooseTierCandidate(ctx context.Context, avail *launcherAvailability, pick *TierPick, list []TierCandidate, exclude int) bool {
	machine := avail.machine
	usable := -1
	for i, c := range list {
		check := TierCandidateCheck{Index: i, Launcher: c.Launcher, Model: c.Model}
		if proto.IsExternalLauncher(c.Launcher) {
			check.Reason = "no Agent starts on " + c.Launcher
		} else if i == exclude {
			check.Reason = "the previous Agent's candidate, switched away from"
		} else {
			status := avail.CheckQuota(ctx, c.Launcher, c.Model)
			if status.Available && strings.TrimSpace(c.Model) != "" {
				resolved, offered := s.ResolveCandidateModel(ctx, machine, c.Launcher, c.Model)
				if offered {
					list[i].Model = resolved
				} else {
					check.Available, check.ModelRejected = false, true
					check.Reason = i18n.T(s.host.Lang(ctx), "assistant-model_profiles.err_tier_model_not_listed",
						i18n.Args{"launcher": i18n.Verbatim(c.Launcher), "model": i18n.Verbatim(c.Model)})
				}
			}
			if !check.ModelRejected {
				check = avail.candidateCheck(ctx, list[i], status, pick.Policy)
				check.Index = i
			}
		}
		pick.Checks = append(pick.Checks, check)
		if check.Available && usable < 0 {
			usable = i
		}
	}
	switch {
	case usable < 0:
		// Never fall back to a model a non-empty catalog refused. If another candidate is only unhealthy, keep the
		// existing first-candidate path so the start's own health detour says why; when every candidate is refused by
		// a catalog, the caller turns this into the tier diagnostic.
		pick.Candidate, pick.Reason = -1, TierReasonFirst
		for i, check := range pick.Checks {
			if !check.ModelRejected {
				pick.Candidate = i
				break
			}
		}
		if pick.Candidate < 0 {
			pick.Candidate = 0
		}
		return false
	case usable == 0:
		pick.Candidate, pick.Reason = 0, TierReasonFirst
	default:
		pick.Candidate, pick.Reason = usable, TierReasonUnavailable
	}
	in := TierRankInput{Profile: pick.Profile, Active: pick.Active, Tier: pick.Name, Description: pick.description,
		Machine: machine, Policy: pick.Policy, Exclude: exclude, List: list, Checks: pick.Checks}
	if s.tierRank == nil || pick.Policy == CandidatePolicyOrdered {
		choice := s.scoreTier(ctx, in)
		pick.Scores = choice.Scores
		if i := choice.Index; i >= 0 && i < len(list) && pick.Checks[i].Available {
			pick.Candidate, pick.Reason = i, choice.Reason
		}
		return true
	}
	if i, reason, ok := s.tierRank(ctx, in); ok && i >= 0 && i < len(list) && pick.Checks[i].Available && reason != "" {
		pick.Candidate, pick.Reason = i, reason
	}
	return true
}

// allTierModelsRejected is true when every candidate was ruled out by a non-empty authoritative model catalog,
// rather than by a missing launcher or health check. That exhaustion is a model-selection refusal with its own
// diagnostic; launcher/health exhaustion keeps the existing first-candidate path.
func allTierModelsRejected(checks []TierCandidateCheck) bool {
	return len(checks) > 0 && slices.ContainsFunc(checks, func(c TierCandidateCheck) bool { return c.ModelRejected }) &&
		!slices.ContainsFunc(checks, func(c TierCandidateCheck) bool { return !c.ModelRejected })
}

// tierCandidatesRejected names the tier and every catalog refusal. The caller never starts a probe conversation for it.
func (s *Component) tierCandidatesRejected(ctx context.Context, tier string, checks []TierCandidateCheck) error {
	reasons := make([]string, 0, len(checks))
	for _, c := range checks {
		reason := c.Reason
		if reason == "" {
			reason = i18n.T(s.host.Lang(ctx), "assistant-model_profiles.err_tier_model_not_listed",
				i18n.Args{"launcher": i18n.Verbatim(c.Launcher), "model": i18n.Verbatim(c.Model)})
		}
		reasons = append(reasons, c.Launcher+"/"+cmp.Or(c.Model, "-")+": "+reason)
	}
	return i18n.Err("assistant-model_profiles.err_tier_models", i18n.Args{
		"tier": i18n.Verbatim(tier), "reasons": i18n.Verbatim(strings.Join(reasons, "; ")),
	})
}

// ---- what a dispatch records ----

// TaskDispatch is the hub's record of how a plan task's tier was resolved at its latest start (PlanTask.Dispatch): the
// tier, the candidate taken of how many, what it runs, and the reason code the clients render. Hub-owned: a tool call
// never sets it.
type TaskDispatch struct {
	Tier      string         `json:"tier"`
	Candidate int            `json:"candidate"`
	Of        int            `json:"of"`
	Launcher  string         `json:"launcher"`
	Model     string         `json:"model,omitempty"`
	Reason    string         `json:"reason"`
	Args      map[string]any `json:"args,omitempty"`
	QuotaNote string         `json:"quota_note,omitempty"`
	// Failed counts this candidate's failed starts in a row for the task (a continuation re-picks at three).
	Failed int `json:"failed,omitempty"`
}

// Dispatch is the pick as a plan task records it.
func (p TierPick) Dispatch() *TaskDispatch {
	d := &TaskDispatch{Tier: p.Name, Candidate: p.Candidate, Of: p.Of, Launcher: p.Tier.Launcher, Model: p.Tier.Model, Reason: p.Reason, QuotaNote: p.QuotaNote}
	if p.Policy == CandidatePolicyOrdered {
		d.Args = map[string]any{dispatchPolicyArg: CandidatePolicyOrdered}
	}
	if p.Reason == TierReasonUnavailable || p.Reason == DispatchQuota {
		var passed []string
		for _, c := range p.Checks[:p.Candidate] {
			passed = append(passed, c.Launcher)
		}
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		d.Args["passed_over"] = passed
	}
	var reasons []string
	for _, c := range p.Checks {
		if !c.Available && c.Reason != "" {
			reasons = append(reasons, c.Reason)
		}
	}
	if len(reasons) > 0 {
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		d.Args["passed_over_reasons"] = reasons
	}
	if len(p.Args) > 0 || len(p.Scores) > 0 && p.Reason != TierReasonFirst {
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		for k, v := range p.Args {
			d.Args[k] = v
		}
		if len(p.Scores) > 0 {
			d.Args["candidates"] = p.Scores
		}
	}
	return d
}

// ModelRoutingDetail is a model_routing row's detail: every candidate as the pick judged it.
type ModelRoutingDetail struct {
	Machine    string               `json:"machine,omitempty"`
	Policy     string               `json:"policy,omitempty"`
	Candidates []TierCandidateCheck `json:"candidates,omitempty"`
	// Scores is every candidate's score, headroom and efficiency when the scorer chose (#14701).
	Scores []candidateScore `json:"scores,omitempty"`
	// Args are the dispatch reason's arguments (kept, switched).
	Args map[string]any `json:"args,omitempty"`
}

// ModelRoutingOf is one row of model_routing for pick: where the start went (todo, plan task, session) is the caller's.
func ModelRoutingOf(pick TierPick, machine string) db.ModelRoutingRow {
	policy := ""
	if pick.Policy == CandidatePolicyOrdered {
		policy = CandidatePolicyOrdered
	}
	raw, _ := json.Marshal(ModelRoutingDetail{Machine: machine, Policy: policy, Candidates: pick.Checks, Scores: pick.Scores, Args: pick.Args})
	return db.ModelRoutingRow{At: time.Now().UTC(), ProfileID: pick.Profile, Active: pick.Active, Tier: pick.Name,
		Candidate: pick.Candidate, Of: pick.Of, Launcher: pick.Tier.Launcher, Model: pick.Tier.Model, Effort: pick.Tier.Effort,
		Reason: pick.Reason, Detail: raw}
}

// RecordModelRouting writes one decision to model_routing, on its own time: a dispatch never fails for its record.
// For an active dispatch it then trials every inactive profile on its own goroutine and budget (#14702), so the
// dispatch never waits for the trial.
func (c *Component) RecordModelRouting(ctx context.Context, row db.ModelRoutingRow) {
	st := c.host.Store()
	if st == nil {
		return
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutModelRouting(write, row); err != nil {
		c.host.Logf("model routing %s/%s: %v", row.ProfileID, row.Tier, err)
	}
	if row.Active {
		StartTrial(func() {
			trial, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer done()
			c.RecordTrialRoutings(trial, row)
		})
	}
}
