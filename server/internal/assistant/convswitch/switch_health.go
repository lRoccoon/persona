package convswitch

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// SwitchTimeoutRecheckAfter is how old a timeout launcher failure must be before an explicit
// conversation switch defers one bounded health recheck to its asynchronous preparation phase, and the minimum gap
// between failed switch rechecks on the same (machine, launcher).
const SwitchTimeoutRecheckAfter = 5 * time.Minute

func isRecheckableSwitchTimeout(r models.LauncherHealth, now time.Time) bool {
	if (r.State != models.HealthFailing && r.State != models.HealthBlocked) || r.AgyQuota() || r.Kind != models.ErrKindTimeout {
		return false
	}
	return !r.CheckedAt.IsZero() && now.Sub(r.CheckedAt) >= SwitchTimeoutRecheckAfter
}

// canRecheckUnusableForSwitch reports whether r is an aged timeout failure whose recovery may be verified during
// asynchronous switch preparation without blocking POST /switch or bypassing quota/health protection.
func canRecheckUnusableForSwitch(ctx context.Context, m *models.Component, machine, launcher string, r models.LauncherHealth) bool {
	return isRecheckableSwitchTimeout(r, time.Now()) && m.CanRecheckLauncher(ctx, machine, launcher, SwitchTimeoutRecheckAfter)
}

// UnusableForSwitchStart checks cached health for POST /switch without running a synchronous model probe.
// Aged timeout failures outside cooldown are deferred to asynchronous switch preparation so HTTP feedback stays
// immediate; unknown/other failures, usage limits, auth, sign-out, terminal-missing, active repairs, and
// fresh/recently-rechecked timeout failures are refused immediately with zero probes.
func UnusableForSwitchStart(ctx context.Context, m *models.Component, machine, launcher string) (models.LauncherHealth, bool) {
	r, bad := m.LauncherUnusable(ctx, machine, launcher)
	if !bad || canRecheckUnusableForSwitch(ctx, m, machine, launcher, r) {
		return models.LauncherHealth{}, false
	}
	return r, true
}

// UnusableForSwitchPrepare verifies target launcher health before switch handoff and segment preparation.
// Healthy launchers return immediately with zero probes; an aged timeout failure eligible for recheck atomically
// checks the current record under lock and claims or joins one deduplicated on-demand probe pinned to that snapshot,
// while unknown/other, fresh, signed-out, usage-limited, or repairing records stay refused with zero new probes.
func UnusableForSwitchPrepare(ctx context.Context, m *models.Component, machine, launcher string) (models.LauncherHealth, bool) {
	r, bad := m.LauncherUnusable(ctx, machine, launcher)
	if !bad || !isRecheckableSwitchTimeout(r, time.Now()) {
		return r, bad
	}
	m.RecheckLauncherIf(ctx, machine, launcher, SwitchTimeoutRecheckAfter, func(cur models.LauncherHealth) bool {
		return cur.Unusable() && isRecheckableSwitchTimeout(cur, time.Now())
	})
	return m.LauncherUnusable(ctx, machine, launcher)
}

// UnhealthyTargetRefusal formats the localized launcher_unhealthy refusal for a conversation switch target.
func UnhealthyTargetRefusal(ctx context.Context, m *models.Component, machine, launcher string, health models.LauncherHealth) error {
	lang := i18n.From(ctx)
	reason := ""
	if detail := strings.TrimSpace(textfmt.Clip(textfmt.OneLine(health.Error), 120)); detail != "" {
		reason = " (" + detail + ")"
	}
	args := i18n.Args{
		"launcher": launcher,
		"state":    health.State,
		"reason":   reason,
	}
	key := "assistant-conversation_segments.target_unhealthy"
	if alts := m.HealthyLauncherAlternatives(ctx, machine, launcher); len(alts) > 0 {
		args["alternatives"] = strings.Join(alts, ", ")
		key = "assistant-conversation_segments.target_unhealthy_alternatives"
	}
	return &rpc.Error{
		Code:    assistantwire.CodeBadRequest,
		Message: i18n.T(lang, key, args),
		Data:    json.RawMessage(`{"delivered":"none","reason":"launcher_unhealthy"}`),
	}
}
