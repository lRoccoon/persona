package assistant

import (
	"math/rand/v2"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/usagelimit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Subscription usage limits (docs/assistant/agent-work.md "Usage limits", #1710): a turn a subscription's 5-hour or
// weekly limit refused is no failure to report and nothing for the user to fix. It waits for the reset; the CLI goes
// on by itself when it said so (typing into it would cancel that), otherwise the manager continues it a minute or so
// after the reset (agents_work_act.go). Gateway quota errors with an explicit UTC reset use the same wait.
// Other gateway/API-key errors keep their existing handling.

const (
	// limitContinueAfter / limitContinueSpread: the manager continues a turn its usage limit stopped this long after
	// the reset, spread over limitContinueSpread so that the agents on one account do not all start in the same second.
	limitContinueAfter  = models.LimitContinueAfter
	limitContinueSpread = 30 * time.Second
	// maxLimitContinues: how many times the manager continues after a usage limit with no turn that did any work in
	// between (a reset read too early: each continuation is refused again at once).
	maxLimitContinues = 3
	// limitResumeGrace: how long past its reset a usage-limit wait still counts as one: the CLI resumes, or the manager
	// continues, within it.
	limitResumeGrace = usagelimit.ResumeGrace
	// maxScheduledRecoveryHorizon bounds provider-advertised recovery timestamps for scheduled-run fallback retries so
	// malformed far-future timestamps fall back to the bounded fixed delay rather than stranding an occurrence.
	maxScheduledRecoveryHorizon = 7 * 24 * time.Hour
)

// usageLimitTurnText recognizes subscription quota without turning a CLI's non-quota 429 into a reset wait.
func usageLimitTurnText(text string) bool {
	if transcript.UsageLimitText(text) {
		return true
	}
	if kind, _ := proto.CLIErrorKind(text); kind != "" {
		return kind == proto.CLIErrorQuota
	}
	return models.ClassifyLauncherError(text) == models.ErrKindUsageLimit
}

// decorateLimit completes what the session list says of a usage limit (sess decorated with its turn error): Claude
// Code's own line for one counts as one when the node did not say (an older node, an older Claude Code), its reset
// read off its words when they name a time zone. Known gateway quota/capacity wording also completes older nodes
// that did not classify it. A kind the node gave stands. Other kinds carry no usage-limit metadata.
func decorateLimit(sess *proto.Session) {
	if sess.TurnErrorKind == "" {
		if kind, _ := transcript.GatewayErrorKind(sess.TurnError, sess.UpdatedAt); kind != "" {
			sess.TurnErrorKind = kind
		} else if usageLimitTurnText(sess.TurnError) {
			sess.TurnErrorKind = proto.TurnErrorUsageLimit
		}
	}
	if sess.TurnError == "" || sess.TurnErrorKind != proto.TurnErrorUsageLimit {
		sess.TurnErrorResetsAt, sess.TurnErrorResumes, sess.TurnErrorAfterWork = nil, false, false
		return
	}
	if sess.TurnErrorResetsAt == nil {
		if t, ok := models.UsageLimitResetText(sess.TurnError, sess.UpdatedAt); ok {
			sess.TurnErrorResetsAt = &t
		}
	}
}

// usageLimitReset is when the usage limit that ended sess's turn resets: sess (decorated) stopped on a subscription's
// usage limit whose reset is known.
func usageLimitReset(sess proto.Session) (time.Time, bool) { return usagelimit.Reset(sess) }

// usageLimitWaiting: sess stopped on a usage limit and waits it out — its reset is known and not long past: its task
// is not interrupted for the user to continue (a "Continue" before the reset is refused at once).
func usageLimitWaiting(sess proto.Session, now time.Time) bool { return usagelimit.Waiting(sess, now) }

// limitTakenUp: sess waits out its usage limit (usageLimitWaiting) and something goes on with it after the reset:
// its CLI said it would (TurnErrorResumes), or the manager is to continue it or has asked the user (its work's wake or
// card); a CLI that said so goes on even when the reset is not known. Its turn is not told as finished or interrupted
// meanwhile (no push, no task receipt): it goes on. One nothing takes up (the switches off, a CLI that does not
// resume) is told as it ends, as a usage limit the user goes on from.
func limitTakenUp(sess proto.Session, now time.Time) bool { return usagelimit.TakenUp(sess, now) }

// limitLookAgain is when a usage-limit wait sess's CLI or the manager takes up is looked at again for its task's
// receipt: once it is over (limitResumeGrace past the reset), or, with no reset known, a five-hour window later.
func limitLookAgain(sess proto.Session, now time.Time) time.Time {
	return usagelimit.LookAgain(sess, now)
}

// limitContinueAt is when the manager continues work a usage limit stopped, the limit resetting at reset: about a
// minute after it (after now, when the reset is already past), spread a little.
func limitContinueAt(reset, now time.Time) time.Time {
	at := reset
	if at.Before(now) {
		at = now
	}
	return at.Add(limitContinueAfter + rand.N(limitContinueSpread)).UTC()
}

// providerRecoveryEligible reports whether a terminal scheduled-run failure may defer its automatic retry to a
// provider-advertised recovery time instead of the fixed retry delay. User/client/unrecoverable failures never do.
func providerRecoveryEligible(sess proto.Session, text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	switch sess.TurnErrorKind {
	case proto.TurnErrorUser, proto.TurnErrorUnrecoverable, proto.TurnErrorNoOutput, proto.TurnErrorStopped:
		return false
	}
	if proto.UnrecoverableTurnErrorCode(text) != "" {
		return false
	}
	if code := sessionTurnErrorCode(sess); safetyrefusal.BlocksAutoRetry(sess, code) || safetyrefusal.Text(text) ||
		code == proto.TurnErrorImagesTooLarge || code == proto.TurnErrorContextTooLong ||
		(userTurnError(code) && !transientError(text)) {
		return false
	}
	if sess.TurnErrorKind == "" {
		t := strings.ToLower(text)
		if userErrorStatus.MatchString(t) {
			return false
		}
		for _, w := range userErrorWords {
			if strings.Contains(t, w) {
				return false
			}
		}
	}
	return true
}

// providerRecoveryAt extracts a trustworthy future recovery time for a terminal scheduled-run provider failure from
// structured session metadata (before decorateLimit clears non-usage-limit fields) or machine-readable error text.
// Missing, malformed, past, or far-future metadata returns false so the caller retains its fixed-delay fallback.
func providerRecoveryAt(raw, decorated proto.Session, text string, anchor, now time.Time) (time.Time, bool) {
	if !providerRecoveryEligible(decorated, text) {
		return time.Time{}, false
	}
	var at time.Time
	var has bool
	switch {
	case raw.TurnErrorResetsAt != nil && !raw.TurnErrorResetsAt.IsZero():
		at, has = raw.TurnErrorResetsAt.UTC(), true
	case raw.ModelFallback != nil && raw.ModelFallback.RecoveryExhausted && raw.ModelFallback.RecoveryReset != nil && !raw.ModelFallback.RecoveryReset.IsZero():
		at, has = raw.ModelFallback.RecoveryReset.UTC(), true
	case decorated.ModelFallback != nil && decorated.ModelFallback.RecoveryExhausted && decorated.ModelFallback.RecoveryReset != nil && !decorated.ModelFallback.RecoveryReset.IsZero():
		at, has = decorated.ModelFallback.RecoveryReset.UTC(), true
	default:
		at, has = transcript.ProviderRecoveryAt(text, anchor)
	}
	if !has || !at.After(now) || at.Sub(now) > maxScheduledRecoveryHorizon {
		return time.Time{}, false
	}
	return at.UTC(), true
}
