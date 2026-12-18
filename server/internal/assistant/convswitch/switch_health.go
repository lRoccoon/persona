package convswitch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// SwitchTransientRecheckAfter is how old a timeout or explicitly-transient failure must be before an explicit
// conversation switch defers one bounded health recheck to its asynchronous preparation phase, and the minimum gap
// between failed switch rechecks on the same (machine, launcher).
const SwitchTransientRecheckAfter = 5 * time.Minute

func isRecheckableStartFact(f startfailure.Fact) bool {
	return f.Is(startfailure.KindUnknown()) || f.Is(startfailure.KindTimeout()) || f.Is(startfailure.KindRateLimited())
}

func hasExplicitTransientOtherEvidence(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" ||
		modelretry.Permanent(text) ||
		startfailure.ReadsPermanent(text) ||
		modelretry.AccountExhausted(text) ||
		models.IsIncompatibleRuntimeError(text) {
		return false
	}
	if !isRecheckableStartFact(startfailure.Classify(startfailure.ObserveLauncher(text))) ||
		!isRecheckableStartFact(startfailure.Classify(startfailure.Observe(nil, nil, text))) {
		return false
	}
	return modelretry.Temporary(text) || startfailure.ReadsPassing(text)
}

func isRecheckableSwitchFailure(r models.LauncherHealth, now time.Time) bool {
	if (r.State != models.HealthFailing && r.State != models.HealthBlocked) || r.AgyQuota() {
		return false
	}
	if r.CheckedAt.IsZero() || now.Sub(r.CheckedAt) < SwitchTransientRecheckAfter {
		return false
	}
	switch r.Kind {
	case models.ErrKindTimeout:
		return true
	case models.ErrKindOther:
		return hasExplicitTransientOtherEvidence(r.Error)
	default:
		return false
	}
}

// canRecheckUnusableForSwitch reports whether r is an aged transient failure whose recovery may be verified during
// asynchronous switch preparation without blocking POST /switch or bypassing quota/health protection.
func canRecheckUnusableForSwitch(ctx context.Context, m *models.Component, machine, launcher string, r models.LauncherHealth) bool {
	return isRecheckableSwitchFailure(r, time.Now()) && m.CanRecheckLauncher(ctx, machine, launcher, SwitchTransientRecheckAfter)
}

// UnusableForSwitchStart checks cached health for POST /switch without running a synchronous model probe.
// Aged timeouts and explicitly-transient failures outside cooldown are deferred to asynchronous switch preparation so
// HTTP feedback stays immediate; unknown/other failures without transient evidence, usage limits, auth, sign-out,
// terminal-missing, active repairs, and fresh/recently-rechecked failures are refused immediately with zero probes.
func UnusableForSwitchStart(ctx context.Context, m *models.Component, machine, launcher string) (models.LauncherHealth, bool) {
	r, bad := m.LauncherUnusable(ctx, machine, launcher)
	if !bad || canRecheckUnusableForSwitch(ctx, m, machine, launcher, r) {
		return models.LauncherHealth{}, false
	}
	return r, true
}

func failedSwitchProbeHealth(prior models.LauncherHealth, res models.HealthResult, got bool) models.LauncherHealth {
	failed := prior
	if failed.State == "" || failed.State == models.HealthOK {
		failed.State = models.HealthFailing
	}
	if got && strings.TrimSpace(res.Err) != "" {
		failed.Error = res.Err
		if kind := cmp.Or(res.Kind, models.ClassifyLauncherError(res.Err)); kind != "" {
			failed.Kind = kind
		}
	}
	return failed
}

// UnusableForSwitchPrepare verifies target launcher health before switch handoff and segment preparation.
// Healthy launchers return immediately with zero probes; an aged transient failure eligible for recheck atomically
// checks the current record under lock and claims or joins one deduplicated on-demand probe pinned to that snapshot.
// If the probe fails or receives no reply, this preparation stays refused even if the prior cached record expired
// past HealthStale while the probe was in flight, unless a concurrent passing check updated the record to HealthOK.
func UnusableForSwitchPrepare(ctx context.Context, m *models.Component, machine, launcher string) (models.LauncherHealth, bool) {
	r, bad := m.LauncherUnusable(ctx, machine, launcher)
	if !bad || !isRecheckableSwitchFailure(r, time.Now()) {
		return r, bad
	}
	res, got, checked := m.RecheckLauncherIf(ctx, machine, launcher, SwitchTransientRecheckAfter, func(cur models.LauncherHealth) bool {
		return cur.Unusable() && isRecheckableSwitchFailure(cur, time.Now())
	})
	if cur, bad := m.LauncherUnusable(ctx, machine, launcher); bad {
		return cur, true
	}
	if checked && (!got || !res.Ok) {
		if cur, ok := m.LauncherHealth(ctx, machine, launcher); ok && cur.State == models.HealthOK {
			return models.LauncherHealth{}, false
		}
		return failedSwitchProbeHealth(r, res, got), true
	}
	if !checked && ctx.Err() != nil {
		return r, true
	}
	return models.LauncherHealth{}, false
}

// PrepareDeadlineContext bounds ctx to op's remaining preparation limit when op.CreatedAt is set.
func PrepareDeadlineContext(ctx context.Context, op *db.ConversationSwitch, limit time.Duration) (context.Context, context.CancelFunc) {
	if op == nil || op.CreatedAt.IsZero() || limit <= 0 {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, op.CreatedAt.Add(limit))
}

// UnclaimedPreparationRejecter atomically rejects a switch preparation only while start_claimed is false.
type UnclaimedPreparationRejecter interface {
	RejectUnclaimedConversationPreparation(ctx context.Context, machine, session, operation, reason string) error
}

// RejectPreparation rejects a switch preparation, atomically requiring start_claimed=false when unclaimedOnly is set.
func RejectPreparation(ctx context.Context, st ports.LogicalSwitchStore, machine, session, operation, reason string, unclaimedOnly bool) error {
	if unclaimedOnly {
		r, ok := st.(UnclaimedPreparationRejecter)
		if !ok {
			return db.ErrConversationEpoch
		}
		return r.RejectUnclaimedConversationPreparation(ctx, machine, session, operation, reason)
	}
	return st.ResolveConversationPreparation(ctx, machine, session, operation, "rejected", reason)
}

// PrepareHealthBeforeHandoff runs the pre-handoff target health gate when preparation is unclaimed:
// it expires switches already past limit, bounds any aged-transient recheck to the remaining limit,
// atomically rejects only while start_claimed is false via rejectUnclaimed, and re-reads preparation state
// on ErrConversationEpoch so an already-claimed preparation falls through to receipt lookup only.
func PrepareHealthBeforeHandoff(
	ctx context.Context,
	st ports.LogicalSwitchStore,
	m *models.Component,
	c *db.LogicalConversation,
	op *db.ConversationSwitch,
	machine, launcher string,
	limit time.Duration,
	expire func() bool,
	reject func(cause error, unclaimedOnly bool) error,
) (handoff json.RawMessage, claimed, done bool, err error) {
	if expire != nil && expire() {
		return nil, false, true, nil
	}
	probeCtx, cancel := PrepareDeadlineContext(ctx, op, limit)
	health, bad := UnusableForSwitchPrepare(probeCtx, m, machine, launcher)
	cancel()
	if ctx.Err() != nil {
		return nil, false, true, ctx.Err()
	}
	if expire != nil && expire() {
		return nil, false, true, nil
	}
	if !bad {
		return nil, false, false, nil
	}
	if err := reject(UnhealthyTargetRefusal(ctx, m, machine, launcher, health), true); err != nil {
		if !errors.Is(err, db.ErrConversationEpoch) {
			return nil, false, true, err
		}
		h, nowClaimed, prepErr := st.ConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID)
		if prepErr != nil {
			return nil, false, true, prepErr
		}
		if nowClaimed {
			return h, true, false, nil
		}
		return nil, false, true, db.ErrConversationEpoch
	}
	return nil, false, true, nil
}

// PrepareHealthBeforeRPC re-checks remaining preparation time and cached target health (zero probes)
// immediately before dispatching assistant.segment.prepare after this executor has won start_claimed,
// returning a context bounded to op's remaining preparation limit.
func PrepareHealthBeforeRPC(
	ctx context.Context,
	m *models.Component,
	op *db.ConversationSwitch,
	machine, launcher string,
	limit time.Duration,
	expire func() bool,
	reject func(cause error, unclaimedOnly bool) error,
) (callCtx context.Context, cancel context.CancelFunc, done bool, err error) {
	if expire != nil && expire() {
		return ctx, func() {}, true, nil
	}
	if machine != "" && launcher != "" {
		if health, bad := m.LauncherUnusable(ctx, machine, launcher); bad {
			return ctx, func() {}, true, reject(UnhealthyTargetRefusal(ctx, m, machine, launcher, health), false)
		}
	}
	callCtx, cancel = PrepareDeadlineContext(ctx, op, limit)
	return callCtx, cancel, false, nil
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

func RejectionDetail(storedReason string, cause error) string {
	detail := storedReason
	if cause != nil {
		if text := strings.TrimSpace(segmentrotate.SwitchErrorText(cause)); text != "" && text != storedReason {
			detail = storedReason + ": " + text
		}
	}
	return detail
}

// RejectedNoticeText formats the localized feed notice for a deterministically rejected switch.
func RejectedNoticeText(l i18n.Lang, title, target, source, reason, fallback string) string {
	reason = strings.TrimSpace(cmp.Or(reason, fallback))
	if len(reason) > segmentrotate.SwitchErrorLimit {
		reason = strings.ToValidUTF8(reason[:segmentrotate.SwitchErrorLimit], "")
	}
	if reason != "" {
		return i18n.T(l, "assistant-conversation_segments.switch_rejected_notice", i18n.Args{
			"title": title, "target": target, "source": source, "reason": reason})
	}
	return i18n.T(l, "assistant-conversation_segments.switch_rejected_notice_no_reason", i18n.Args{
		"title": title, "target": target, "source": source})
}
