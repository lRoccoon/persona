package models

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A wait is known to precede the node write. The durable relay keeps its identity and
// eligibility time rather than spending a delivery confirmation or recovery attempt.
type relayWait struct{ until time.Time }

func (relayWait) Error() string { return "waiting for the supervision model" }
func (relayWait) Unwrap() error { return rpc.ErrNotSent }

func RelayWaitUntil(err error) time.Time {
	if wait, ok := errors.AsType[relayWait](err); ok {
		return wait.until
	}
	return time.Time{}
}

func waitForModel(until, now time.Time) error {
	if !until.After(now) || until.Sub(now) > HealthLimitMax {
		until = now.Add(time.Minute)
	}
	return relayWait{until.UTC()}
}

// Use the turn timestamp for an unadvertised reset. A queue retry must never
// extend its own cooldown. A later successful check can clear old evidence.
func (c *Component) supervisionTurnWait(ctx context.Context, machine, model string, sess proto.Session, now time.Time) error {
	lim := c.host.LimitOfTurn(sess)
	// Older nodes could report a gateway quota as transient and omit its reset.
	quota := lim.TurnErrorKind == proto.TurnErrorUsageLimit || assistantwire.GatewayQuotaText(lim.TurnError)
	if lim.TurnError == "" || !quota && !modelretry.RateLimited(lim.TurnError) {
		return nil
	}
	sess.TurnError = lim.TurnError
	multi := c.IsMultiModelQuotaLauncher(ctx, machine, sess.Launcher, sess.Agent)
	if h, found := c.LauncherHealth(ctx, machine, sess.Launcher); found && c.QuotaRecoveredForSession(ctx, h, sess, multi) {
		return nil
	}
	aliases := c.LauncherModelAliases(ctx, machine, sess.Launcher, model)
	if limited := sessionQuotaModel(&sess, multi); limited != "" && !matchesModelAliases(limited, model, aliases) {
		return nil
	}
	if !limitApplies(limitFamilies(lim.TurnError), aliases) {
		return nil
	}
	lifetime := time.Minute
	if quota {
		lifetime = HealthStale
	}
	reset := sess.UpdatedAt.Add(lifetime)
	at := cmp.Or(lim.TurnErrorResetsAt, sess.TurnErrorResetsAt)
	if at == nil && quota {
		if parsed, ok := UsageLimitResetText(lim.TurnError, sess.UpdatedAt); ok {
			at = &parsed
		}
	}
	if at != nil && at.Sub(now) <= HealthLimitMax {
		reset = *at
	} else if sess.UpdatedAt.IsZero() {
		return waitForModel(time.Time{}, now)
	}
	if reset.After(now) {
		return waitForModel(reset, now)
	}
	return nil
}

// LauncherModelAliases includes the selected ID and any tier it represents.
// An unknown model cannot rule out a family limit.
func limitApplies(families, aliases []string) bool {
	return len(families) == 0 || len(aliases) == 0 || matchesLimitFamily(families, aliases)
}

// Check the final execution, including a session limit that has not yet reached
// shared launcher health. A CLI which will resume still owns the interrupted turn.
func (c *Component) checkSupervisionQuota(ctx context.Context, machine, sid string, params map[string]any) error {
	sess, _ := c.host.Session(ctx, machine, sid)
	now := time.Now()
	if usagelimit.TakenUp(sess, now) {
		return waitForModel(usagelimit.LookAgain(sess, now), now)
	}
	launcher := cmp.Or(paramString(params, "launcher"), sess.Launcher)
	model := paramString(params, "model")
	var scope string
	if launcher == sess.Launcher {
		scope = sess.QuotaScope()
		model = cmp.Or(model, sessionObservedModel(&sess))
		if err := c.supervisionTurnWait(ctx, machine, model, sess, now); err != nil {
			return err
		}
	}
	if launcher == "" {
		return nil
	}
	h, blocked := c.modelQuotaUnavailable(ctx, machine, launcher, model, false)
	if model == "" {
		h, blocked = c.candidateHealth(ctx, machine, launcher, scope, model)
	}
	if blocked && h.Kind == ErrKindUsageLimit &&
		(h.AgyQuota() || limitApplies(h.LimitFamilies(), c.LauncherModelAliases(ctx, machine, launcher, model))) {
		reset, _ := h.LimitReset()
		return waitForModel(reset, now)
	}
	if until, cooling := c.ModelCapacityCooldown(ctx, machine, launcher, scope, model, now); cooling {
		return waitForModel(until, now)
	}
	if block := c.TaskQuotaBlock(ctx, machine, launcher, model); block != nil {
		var reset time.Time
		if len(block.Checks) > 0 {
			reset = block.Checks[0].QuotaReset
		}
		return waitForModel(reset, now)
	}
	return nil
}

// ApplyRelay resolves the turn without changing the recipient's saved pick. Only an
// explicit supervision binding takes precedence over that pick. An inherited default
// or a role's custom prompt alone does not give permission to switch models.
func (c *Component) ApplyRelay(ctx context.Context, machine, sid, purpose string, supervision, followsDefault bool, params map[string]any) error {
	pick, kept, err := c.ReadModelPick(ctx, machine, sid)
	if err != nil {
		return err
	}
	if !kept && proto.IsExternalLauncher(pick.Launcher) {
		return i18n.Err("external-adapter.scope_required")
	}
	_, leadPinned := c.DirectionModelPin(ctx, sid)
	follows := !leadPinned && (purpose == PurposeMain || purpose == PurposeSupervise || (purpose != "" && (followsDefault || c.FollowsDefaults(ctx, machine, sid))))
	if !supervision {
		if kept {
			return c.RelayOnPick(ctx, machine, sid, params, pick)
		}
		if follows {
			c.relayDefaultModel(ctx, machine, sid, purpose, params)
		}
		return nil
	}
	ctx = WithPoolMachine(ctx, machine)
	record, err := c.ModelRecord(ctx, PurposeSupervise)
	if err != nil {
		return rpc.NotSent(err)
	}
	dedicated := record.Binding.Provider != "" || record.Binding.Model != "" || record.Pool != "" ||
		len(record.FallbackList()) > 0 || record.Role != nil && len(record.Role.Fallbacks) > 0
	var def *Default
	switch {
	case dedicated && proto.IsExternalLauncher(pick.Launcher):
		return i18n.Err("external-adapter.scope_required")
	case dedicated:
		def = c.DefaultOf(PurposeSupervise)
	case kept:
		err = c.host.SendOnPick(ctx, machine, sid, params, pick, c.host.Lang(ctx))
	case follows:
		def = c.DefaultOf(purpose)
	}
	if def != nil {
		err = c.applyRelayDefault(ctx, machine, sid, def, params, dedicated)
	}
	if err != nil {
		return rpc.NotSent(err)
	}
	err = c.checkSupervisionQuota(ctx, machine, sid, params)
	if err != nil && def != nil {
		def.ReleaseProbe()
	}
	if source, _ := params["message_source"].(*proto.MessageSource); err == nil && dedicated && source != nil {
		source.TurnModel = paramString(params, "model")
	}
	return err
}
