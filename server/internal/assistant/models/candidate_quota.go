package models

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A launcher is an address, while the node's scope is the profile or runtime instance
// behind it. Match the instance on the same computer, including other aliases to it.
func (c *Component) CandidateLauncherHealth(ctx context.Context, machine, launcher, scope string) (LauncherHealth, bool) {
	var health LauncherHealth
	var bad bool
	if scope == "" {
		health, bad = c.LauncherUnusable(ctx, machine, launcher)
	} else {
		health, _ = c.LauncherHealth(ctx, machine, launcher)
		bad = health.Unusable() && !health.AgyQuota() && (health.Kind != ErrKindUsageLimit || health.QuotaScope == scope)
	}
	if bad && health.Kind != ErrKindUsageLimit {
		return health, true
	}
	if launcher == "agy" || health.Agent == "agy" {
		return health, false
	}
	now := time.Now()
	limited, _ := c.host.NodeSessionsWhere(machine, func(sess *proto.Session) bool {
		if !accountQuotaEvidence(sess, now) {
			return false
		}
		if scope != "" {
			return sess.QuotaScope() == scope
		}
		return sess.Launcher == launcher
	})
	if scope != "" {
		if len(limited) != 0 {
			c.recordAccountQuota(ctx, machine, limited, now)
		}
		book := &c.health
		book.Mu.Lock()
		c.HealthLoadLocked(ctx)
		limit := book.QuotaLimits[AccountQuotaKey{Machine: machine, Scope: scope}]
		book.Mu.Unlock()
		if limit.Reset.After(now) && !QuotaCheckedSince(health, limit.Launcher, scope, limit.At) {
			health, bad = mergeQuotaHealth(health, bad, machine, launcher, now, limit.Reset, limit.Error)
		}
		return health, bad
	}
	for _, sess := range limited {
		if !QuotaCheckedSince(health, sess.Launcher, sess.QuotaScope(), sess.UpdatedAt) {
			health, bad = mergeQuotaHealth(health, bad, machine, launcher, now, *sess.TurnErrorResetsAt, sess.TurnError)
		}
	}
	return health, bad
}

type AccountQuotaKey struct {
	Machine string `json:"machine"`
	Scope   string `json:"scope"`
}

type AccountQuotaLimit struct {
	AccountQuotaKey
	Launcher string    `json:"launcher"`
	At       time.Time `json:"at"`
	Reset    time.Time `json:"reset"`
	Error    string    `json:"error"`
}

func accountQuotaEvidence(s *proto.Session, now time.Time) bool {
	return s.Agent != "agy" && s.Launcher != "agy" && s.QuotaScope() != "" && s.TurnErrorKind == proto.TurnErrorUsageLimit && s.TurnError != "" &&
		s.TurnErrorResetsAt != nil && s.TurnErrorResetsAt.After(now) && s.TurnErrorResetsAt.Sub(now) <= HealthLimitMax
}

func QuotaCheckedSince(h LauncherHealth, launcher, scope string, at time.Time) bool {
	return h.State == HealthOK && h.Launcher == launcher && h.QuotaScope == scope && !at.After(h.CheckedAt)
}

func mergeQuotaHealth(h LauncherHealth, bad bool, machine, launcher string, now, reset time.Time, reason string) (LauncherHealth, bool) {
	if old, known := h.LimitReset(); bad && known && !reset.After(old) {
		return h, true
	}
	return LauncherHealth{Machine: machine, Launcher: launcher, Kind: ErrKindUsageLimit,
		State: HealthFailing, Error: reason, CheckedAt: now, ResetsAt: &reset, Source: HealthSourceSession}, true
}

func (c *Component) recordAccountQuota(ctx context.Context, machine string, sessions []proto.Session, now time.Time) {
	targets := make(map[string]healthTarget, len(sessions))
	for _, sess := range sessions {
		if !accountQuotaEvidence(&sess, now) {
			continue
		}
		if _, seen := targets[sess.Launcher]; !seen {
			targets[sess.Launcher] = c.ResolveHealthTarget(ctx, machine, sess.Launcher)
		}
	}
	book := &c.health
	book.Mu.Lock()
	defer book.Mu.Unlock()
	c.HealthLoadLocked(ctx)
	changed := false
	for _, sess := range sessions {
		if !accountQuotaEvidence(&sess, now) {
			continue
		}
		key := AccountQuotaKey{Machine: machine, Scope: sess.QuotaScope()}
		if current, _ := book.RecordFor(machine, sess.Launcher, targets[sess.Launcher]); current != nil && QuotaCheckedSince(*current, sess.Launcher, sess.QuotaScope(), sess.UpdatedAt) {
			continue
		}
		previous := book.QuotaLimits[key]
		if sess.TurnErrorResetsAt.Before(previous.Reset) ||
			sess.TurnErrorResetsAt.Equal(previous.Reset) && !sess.UpdatedAt.After(previous.At) {
			continue
		}
		book.QuotaLimits[key] = AccountQuotaLimit{AccountQuotaKey: key, Launcher: sess.Launcher, At: sess.UpdatedAt,
			Reset: *sess.TurnErrorResetsAt, Error: textfmt.LauncherErrorSummary(sess.TurnError, 160)}
		changed = true
	}
	if changed {
		maps.DeleteFunc(book.QuotaLimits, func(_ AccountQuotaKey, limit AccountQuotaLimit) bool { return !limit.Reset.After(now) })
		c.healthSaveLocked(ctx)
	}
}

// DispatchHeadroom matches the launcher's local execution account or its configured gateway pool.
func (s *Component) DispatchHeadroom(ctx context.Context, c TierCandidate, scope string, accounts []proto.UsageAccount, machine string, now time.Time, policy string) candidateHeadroom {
	return s.candidateHeadroom(ctx, accounts, machine, proto.Launcher{Name: c.Launcher, QuotaScope: scope}, c.Model, now, policy)
}

// QuotaExplanation is an observation made at dispatch time. One hub-generated
// sentence is carried into the tool receipt and the clients' task cards.
func (p TierPick) QuotaExplanation(lang i18n.Lang, now time.Time) (string, bool) {
	if len(p.Checks) == 0 || len(p.Checks) > 1 && p.Reason == DispatchKept {
		return "", false
	}
	selected := p.Checks[p.Candidate]
	if selected.Available {
		preferred := p.Checks[0]
		if !preferred.QuotaReset.After(now) {
			return "", false
		}
		return i18n.T(lang, "assistant-tasks.quota_detour", i18n.Args{
			"selected": quotaLabel(selected), "preferred": quotaLabel(preferred),
			"wait": quotaWait(lang, preferred.QuotaReset.Sub(now)),
		}), false
	}

	at := p.quotaRecovery(now)
	return quotaRefusal(lang, now, at), !at.IsZero()
}

func (p TierPick) quotaRecovery(now time.Time) time.Time {
	var earliest time.Time
	for _, c := range p.Checks {
		if c.Available {
			return time.Time{}
		}
		if c.QuotaReset.After(now) && (earliest.IsZero() || c.QuotaReset.Before(earliest)) {
			earliest = c.QuotaReset
		}
	}
	return earliest
}

func quotaRefusal(lang i18n.Lang, now, at time.Time) string {
	if !at.After(now) {
		return ""
	}
	return i18n.T(lang, "assistant-tasks.quota_no_account", i18n.Args{"wait": quotaWait(lang, at.Sub(now)), "at": at.UTC().Format(time.RFC3339)})
}

func (c *Component) QuotaMachineDetourNote(ctx context.Context, from, to assistantwire.Device, pick *TierPick) string {
	lang := c.host.Lang(ctx)
	check := pick.Checks[pick.Candidate]
	if wait := time.Until(check.QuotaReset); wait > 0 {
		return i18n.T(lang, "assistant-tasks.quota_detour", i18n.Args{
			"selected":  quotaLabel(check) + " (" + textfmt.FirstNonEmpty(to.Name, to.ID) + ")",
			"preferred": quotaLabel(check) + " (" + textfmt.FirstNonEmpty(from.Name, from.ID) + ")",
			"wait":      quotaWait(lang, wait),
		})
	}
	return ""
}

func quotaLabel(c TierCandidateCheck) string {
	if c.label != "" && c.label != c.Launcher {
		return c.label + " (" + c.Launcher + ")"
	}
	return c.Launcher
}

func quotaWait(lang i18n.Lang, d time.Duration) string {
	if d.Round(time.Minute) < time.Hour {
		return i18n.T(lang, "assistant-tasks.quota_wait_minutes", i18n.Args{"n": max(1, int(d.Round(time.Minute)/time.Minute))})
	}
	return i18n.T(lang, "assistant-tasks.quota_wait_hours", i18n.Args{"n": int(d.Round(time.Hour) / time.Hour)})
}

// CandidateAgentLookup mirrors fitLauncher's managed, last-seen and configured metadata decisions for one inventory.
// An unknown wrapper stays unknown; only real launcher metadata or a named built-in determines the agent.
func (c *Component) CandidateAgentLookup(ctx context.Context, machine string, list []proto.Launcher, known bool) func(string) string {
	discovered := make([]assistantwire.ConfiguredLauncher, 0, len(list))
	for _, l := range list {
		discovered = append(discovered, assistantwire.ConfiguredLauncher{Launcher: l})
	}
	agentOf := ConfiguredStartAgentLookup(discovered, c.host.Hello(ctx).Models.Launchers[machine])
	return func(name string) string {
		if agent, err := c.LauncherWithoutInventory(ctx, machine, name); agent.Agent != "" || err != nil {
			return agent.Agent
		}
		if !known {
			return c.LastSeenAgent(ctx, machine, name).Agent
		}
		return agentOf(name).Agent
	}
}

type hiddenCandidateMetadata struct {
	usable   bool
	agent    string
	launcher proto.Launcher
}

// launcherAvailability judges launchers on one machine the way a start does: its ordinary launcher list read once,
// a hidden launcher probed once (its health check passes: it still starts, #4661), then the launcher's health
// (launcherUnusable). profileCandidateSource and pickTierCandidate share it, so a preset offered, a candidate picked
// and the start that follows agree.
type launcherAvailability struct {
	s            *Component
	machine      string
	loaded       bool
	list         []proto.Launcher
	listKnown    bool
	agentOf      func(string) string
	hidden       []string
	hiddenRows   map[string]hiddenCandidateMetadata
	taskDispatch bool
	now          time.Time
	accounts     func() []proto.UsageAccount
}

func (c *Component) AvailabilityOn(machine string) *launcherAvailability {
	return &launcherAvailability{s: c, machine: machine, hiddenRows: map[string]hiddenCandidateMetadata{}}
}

// A tier decision shares one timestamp and one usage snapshot across candidates,
// including the previous candidate on a continuation.
func (s *Component) dispatchAvailability(ctx context.Context, machine string, task bool) *launcherAvailability {
	a := s.AvailabilityOn(machine)
	a.taskDispatch = task && machine != ""
	a.now = time.Now()
	a.accounts = sync.OnceValue(func() []proto.UsageAccount { return s.UsageAccounts(ctx) })
	return a
}

func (a *launcherAvailability) headroom(ctx context.Context, c TierCandidate, status launcherAvailabilityResult, policy string) candidateHeadroom {
	target := status.target
	target.Name, target.Agent = c.Launcher, status.agent
	return a.s.candidateHeadroom(ctx, a.accounts(), a.machine, target, c.Model, a.now, policy)
}

func (a *launcherAvailability) candidateCheck(ctx context.Context, c TierCandidate, status launcherAvailabilityResult, policy string) TierCandidateCheck {
	check := TierCandidateCheck{Launcher: c.Launcher, Model: c.Model, Available: status.Available, Reason: status.reason,
		agent: status.agent, label: status.label, QuotaReset: status.Reset}
	if status.Available || status.modelLimited || !status.Reset.IsZero() {
		check.headroom = a.headroom(ctx, c, status, policy)
		if at := check.headroom.exhaustedUntil; a.taskDispatch && at.After(a.now) && at.After(check.QuotaReset) {
			check.Available, check.QuotaReset = false, at
			check.Reason = i18n.T(a.s.host.Lang(ctx), "assistant-start.model_quota_unavailable", i18n.Args{"model": i18n.Verbatim(c.Model)})
		}
	}
	return check
}

// TaskQuotaCheck judges the final launcher and model on the computer that will start them.
func (s *Component) TaskQuotaCheck(ctx context.Context, machine, launcher, model string) TierCandidateCheck {
	return s.dispatchAvailability(ctx, machine, true).taskQuotaCheck(ctx, launcher, model)
}

func (a *launcherAvailability) taskQuotaCheck(ctx context.Context, launcher, model string) TierCandidateCheck {
	return a.candidateCheck(ctx, TierCandidate{Launcher: launcher, Model: model}, a.CheckQuota(ctx, launcher, model), CandidatePolicyPace)
}

// TaskQuotaBlock checks an explicit or relocated start after its effective model is
// resolved. A bypass has no tier routing record and can still explain a blocked start.
func (s *Component) TaskQuotaBlock(ctx context.Context, machine, launcher, model string) *TierPick {
	a := s.dispatchAvailability(ctx, machine, true)
	if len(a.accounts()) == 0 {
		return nil
	}
	check := a.taskQuotaCheck(ctx, launcher, model)
	// A prior health failure still goes through the start's model-specific recovery probe.
	// Only a measured empty window can short-circuit that path for an explicit start.
	check.QuotaReset = check.headroom.exhaustedUntil
	note := quotaRefusal(s.host.Lang(ctx), a.now, check.QuotaReset)
	if note == "" {
		return nil
	}
	return &TierPick{Bypass: true, QuotaBlocked: true, QuotaNote: note, Checks: []TierCandidateCheck{check},
		Tier: ModelTier{Launcher: launcher, Model: model}}
}

// Check says whether launcher can start on the machine now, why not, and the agent it runs (configured metadata;
// "" unknown).
func (a *launcherAvailability) Check(ctx context.Context, launcher string, model ...string) (available bool, reason, agent string) {
	status := a.CheckQuota(ctx, launcher, model...)
	return status.Available, status.reason, status.agent
}

type launcherAvailabilityResult struct {
	Available    bool `json:"-"`
	reason       string
	agent        string
	label        string
	target       proto.Launcher
	modelLimited bool
	Reset        time.Time `json:"-"`
}

func (a *launcherAvailability) CheckQuota(ctx context.Context, launcher string, model ...string) launcherAvailabilityResult {
	result := launcherAvailabilityResult{label: launcher}
	if err := a.s.LauncherScopeErr(ctx, a.machine, launcher); err != nil {
		result.reason = err.Error()
		return result
	}
	if !a.loaded {
		a.list, a.listKnown = a.s.LaunchersHere(ctx, a.machine)
		a.agentOf = a.s.CandidateAgentLookup(ctx, a.machine, a.list, a.listKnown)
		a.hidden = a.s.HiddenLaunchers(ctx)
		a.loaded = true
	}
	result.agent = a.agentOf(launcher)
	// A hidden launcher is startable when its health check passes; a plain one must be in the machine's list.
	var target proto.Launcher
	index := slices.IndexFunc(a.list, func(l proto.Launcher) bool { return l.Name == launcher })
	has := !a.listKnown || index >= 0
	if index >= 0 {
		target = a.list[index]
	}
	if !has && slices.Contains(a.hidden, launcher) {
		row, probed := a.hiddenRows[launcher]
		if !probed {
			hiddenList, known, usable := a.s.hiddenLauncherInventory(ctx, a.machine, launcher)
			row = hiddenCandidateMetadata{usable: usable, agent: a.s.CandidateAgentLookup(ctx, a.machine, hiddenList, known)(launcher)}
			if i := slices.IndexFunc(hiddenList, func(l proto.Launcher) bool { return l.Name == launcher }); i >= 0 {
				row.launcher = hiddenList[i]
			}
			a.hiddenRows[launcher] = row
		}
		has = row.usable
		if has {
			result.agent, target = row.agent, row.launcher
		}
	}
	if a.listKnown && !has {
		result.reason = "this computer has no launcher " + launcher
		return result
	}
	if target.DisplayName != "" {
		result.label = target.DisplayName
	}
	result.target = target
	r, bad := a.s.CandidateLauncherHealth(ctx, a.machine, launcher, target.QuotaScope)
	if !bad && len(model) > 0 {
		r, bad = a.s.ModelQuotaUnavailable(ctx, a.machine, launcher, model[0])
	}
	if bad {
		reason := launcher + " is not available yet"
		if r.Kind == ErrKindUsageLimit {
			reason += " (usage_limit"
			if note := r.resetNote(); note != "" {
				if r.AgyQuota() {
					note = "estimated " + note
				}
				reason += "; " + note
			}
			reason += ")"
		}
		result.modelLimited = r.AgyQuota()
		if !r.AgyQuota() {
			result.Reset, _ = r.LimitReset()
		} // AGY estimates must not drive dispatch decisions.
		result.reason = reason
		return result
	}
	result.Available = true
	return result
}
