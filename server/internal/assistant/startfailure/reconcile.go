package startfailure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const reconcileClockSkew = 5 * time.Second

// DedicatedWorkspaceDir resolves the directory a task's isolated workspace
// actually lives in for late-session reconciliation. When a resolved workspace
// record exists, only its allocated path is ever returned (never the source
// checkout cwd), and an unallocated preview returns ("", false).
func DedicatedWorkspaceDir(cwd string, hasResolved bool, resolvedPath string, prepared, newOrScratch, createdOrReused bool) (string, bool) {
	if hasResolved {
		p := strings.TrimSpace(resolvedPath)
		if p == "" || (!prepared && !createdOrReused) {
			return "", false
		}
		return p, true
	}
	if prepared || newOrScratch || createdOrReused {
		if p := strings.TrimSpace(cwd); p != "" {
			return p, true
		}
	}
	return "", false
}

// PreLaunchWorkspaceFailure reports whether a workspace error stage occurred
// before session.start was ever sent to the node, so heuristic directory
// reconciliation must not adopt unrelated sessions.
func PreLaunchWorkspaceFailure(stage string) bool {
	switch strings.TrimSpace(stage) {
	case "admission", "prepare", "plan", "capability", "source", "acquire", "manager", "validation", "cleanup", "cancel", "release":
		return true
	default:
		return false
	}
}

// LaunchCouldHaveStarted reports whether a start lifecycle reached session.start
// dispatch and could plausibly have created an unlinked late session on the node.
func LaunchCouldHaveStarted(startOpID, handoffID string, startAttemptAt time.Time, hasPreStartSnapshot bool, workspaceErrStage string) bool {
	if PreLaunchWorkspaceFailure(workspaceErrStage) {
		return false
	}
	return strings.TrimSpace(startOpID) != "" ||
		strings.TrimSpace(handoffID) != "" ||
		!startAttemptAt.IsZero() ||
		hasPreStartSnapshot
}

// SessionOwnedByAnyTodo reports whether sess or any of its aliases is already
// associated with any to-do (open, closed, cancelled, released, or dismissed).
func SessionOwnedByAnyTodo(knownTodos map[string]bool, sess proto.Session) bool {
	if sess.SessionID != "" && knownTodos[sess.SessionID] {
		return true
	}
	for _, al := range sess.Aliases() {
		if al != "" && knownTodos[al] {
			return true
		}
	}
	return false
}

// SessionBelongsToOtherTodo reports whether sess cannot be adopted for todoID
// because it is already linked to any to-do (including closed ones) or carries
// another to-do's creation_id.
func SessionBelongsToOtherTodo(sess proto.Session, todoID string, knownTodos map[string]bool) bool {
	if SessionOwnedByAnyTodo(knownTodos, sess) {
		return true
	}
	cid := strings.TrimSpace(sess.CreationID())
	return cid != "" && cid != strings.TrimSpace(todoID)
}

// FreshSince reports whether updatedAt is recent enough to belong to an attempt
// starting at or after since. When since is known, a zero updatedAt fails closed.
func FreshSince(updatedAt, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	if updatedAt.IsZero() {
		return false
	}
	return !updatedAt.Before(since.Add(-reconcileClockSkew))
}

// FreshForDedicatedReconcile reports whether c is fresh enough to adopt in a
// dedicated task workspace during manual retry reconciliation. A non-zero
// UpdatedAt must satisfy FreshSince; a zero UpdatedAt is accepted only while
// the session is actively running (working/blocked/starting), never when idle
// or finished.
func FreshForDedicatedReconcile(c proto.Session, since time.Time) bool {
	if !c.UpdatedAt.IsZero() {
		return FreshSince(c.UpdatedAt, since)
	}
	if since.IsZero() {
		return true
	}
	return c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.Starting
}

// WorkspaceProblemStalledReason reports whether a workspace problem reason names a node-stalled start
// that cannot heal by blind automatic retry.
func WorkspaceProblemStalledReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return strings.HasPrefix(r, proto.CodeAgentStartStalled+":") ||
		strings.HasPrefix(r, proto.CodeShellWaiting+":") ||
		strings.HasPrefix(r, proto.CodeStartLineRejected+":")
}

// AutoRetrySummary formats how a failed start's automatic retries read in its supervisor's wake: "" when none ran.
func AutoRetrySummary(count int, reasons []string) string {
	if count == 0 {
		return ""
	}
	return fmt.Sprintf("the hub retried the start automatically %d time(s) first (reasons: %s)", count, strings.Join(reasons, " | "))
}

// AutoRetryClearsRecordedAttempt reports whether an automatic retry must drop the saved start attempt: only a
// definite failure the node recorded under its key is cleared so the next retry mints a fresh key. An uncertain
// outcome keeps its key so the retry replays it and the node can never start a second Agent.
func AutoRetryClearsRecordedAttempt(hasAttempt, recorded, unknown bool) bool {
	return hasAttempt && recorded && !unknown
}

// RecordedStartFailure reports whether err is a node RPC reply carrying idempotency_recorded=true.
func RecordedStartFailure(err error) bool {
	var re *rpc.Error
	var data struct {
		Recorded bool `json:"idempotency_recorded"`
	}
	return errors.As(err, &re) && json.Unmarshal(re.Data, &data) == nil && data.Recorded
}

// AttemptUnconfirmed reports whether err leaves a keyed start's outcome unconfirmed, so its saved
// idempotency key must stay bound for replay or reconciliation instead of being cleared.
func AttemptUnconfirmed(err error, resultUnknown bool, delivered string) bool {
	if resultUnknown || delivered == "unknown" || delivered == "yes" {
		return true
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, apierr.ErrReconnecting) {
		return true
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	switch re.Code {
	case devicewire.CodeNodeClosed, proto.CodeStartOutcomeUnknown, proto.CodeStartIdempotencyExpired,
		proto.CodeNodeOutdated, proto.CodeAgyStartTimeout, "delivery_unknown",
		assistantwire.CodeAssistantInDoubt, assistantwire.CodeChannelSendInDoubt, "identity_conflict":
		return true
	case devicewire.CodeDeadline:
		return delivered != "none"
	default:
		return false
	}
}

// ReconnectStartMatch classifies a start error for reconnect queueing without calling service dependencies.
func ReconnectStartMatch(err error, hasAttempt, offline, startWaitEnded bool) (immediate, needQueueCap, needMachineDown bool) {
	if offline || errors.Is(err, apierr.ErrOffline) || errors.Is(err, apierr.ErrReconnecting) {
		return false, true, false
	}
	if errors.Is(err, rpc.ErrClosed) {
		if hasAttempt {
			return true, false, false
		}
		return false, errors.Is(err, rpc.ErrNotSent), false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case devicewire.CodeMachineOffline, devicewire.CodeNodeReconnecting, nodeproto.CodeRestarting:
			return false, true, false
		case devicewire.CodeNodeClosed:
			return hasAttempt, false, false
		case devicewire.CodeDeadline, "":
			if re.Message == rpc.ErrClosed.Error() {
				return hasAttempt, false, false
			}
		default:
			return false, false, false
		}
	}
	if hasAttempt && (errors.Is(err, context.DeadlineExceeded) ||
		re != nil && re.Code == devicewire.CodeDeadline ||
		startWaitEnded && !errors.Is(err, context.Canceled)) {
		return false, false, true
	}
	return false, false, false
}

// SameStartSettlement reports whether a persisted plan task still matches the task, run, and attempt key
// owned by a start goroutine before recording failure state.
func SameStartSettlement(ptTodo, tTodo string, ptRun, tRun *assistantwire.TodoRun, ptKey, tKey string) bool {
	if ptTodo != tTodo {
		return false
	}
	if tRun != nil && ptRun != nil && *ptRun != *tRun {
		return false
	}
	if tKey != "" {
		return ptKey == tKey
	}
	return ptKey == ""
}

// LegacyAttemptLauncher recovers a verifiable launcher recorded on a persisted task before falling back to
// receipt-only reconciliation when none can be confirmed.
func LegacyAttemptLauncher(attemptLauncher, taskLauncher, dispatchLauncher, resolvedLegacy, resolvedRuntime string) string {
	for _, candidate := range []string{attemptLauncher, taskLauncher, dispatchLauncher, resolvedLegacy, resolvedRuntime} {
		if strings.TrimSpace(candidate) != "" {
			return candidate
		}
	}
	return ""
}

func AttemptKeyExpired(hasAttempt bool, key proto.StartIdempotencyKey, now time.Time) bool {
	if !hasAttempt {
		return false
	}
	issued, err := key.IssuedAt()
	return err == nil && !now.Before(issued.Add(proto.StartIdempotencyKeep))
}

func ReconnectWaitExpiry(hasAttempt bool, key proto.StartIdempotencyKey, now time.Time) (time.Time, bool) {
	if !hasAttempt {
		return now.Add(proto.StartIdempotencyKeep), true
	}
	issued, err := key.IssuedAt()
	if err != nil || !now.Before(issued.Add(proto.StartIdempotencyKeep)) {
		return time.Time{}, false
	}
	return issued.Add(proto.StartIdempotencyKeep), true
}

func TodoWaitsForStart(origin, startError string, done, cancelled, hasActive bool, reopenedAt *time.Time, since time.Time) bool {
	return !since.IsZero() && origin != "" && !done && !cancelled && startError == "" &&
		!hasActive && (reopenedAt == nil || !reopenedAt.After(since))
}

func ReconnectStartTarget(taskMachine string, hasAttempt bool, attemptMachine string, queued bool, queueMachine string) string {
	if hasAttempt {
		return attemptMachine
	}
	if queued && queueMachine != "" {
		return queueMachine
	}
	return taskMachine
}

func ExpiredStartStatus(st proto.StartStatus) (retrySafe bool, sessionID string, known bool) {
	if st.State == proto.StartStatusUnknown && st.SessionID == "" && st.RetrySafe {
		return true, "", true
	}
	if st.State == proto.StartStatusStarted && st.SessionID != "" {
		return false, st.SessionID.String(), true
	}
	return false, "", false
}

func StartStatusOutcome(st proto.StartStatus) (sessionID string, started, pending bool) {
	if st.State == proto.StartStatusPending {
		return "", false, true
	}
	if id := strings.TrimSpace(st.SessionID.String()); st.State == proto.StartStatusStarted && id != "" {
		return id, true, false
	}
	return "", false, false
}

func AttemptMatchesBinding(attemptMachine, wantMachine, attemptLauncher, wantLauncher string) bool {
	return attemptMachine == wantMachine && (attemptLauncher == "" || wantLauncher == "" || attemptLauncher == wantLauncher)
}

func WorkspaceMatchDir(cwd, wsDir string, dedicated bool) string {
	if dedicated {
		return strings.TrimSpace(wsDir)
	}
	return strings.TrimSpace(cwd)
}

func AppendAutoRetryReason(reasons []string, reason string, kept int) []string {
	reasons = append(reasons, reason)
	if len(reasons) > kept {
		reasons = reasons[len(reasons)-kept:]
	}
	return reasons
}

func LastAutoRetryReason(reasons []string) string {
	if len(reasons) == 0 {
		return ""
	}
	return reasons[len(reasons)-1]
}

var (
	// ErrAttemptSuperseded indicates another attempt replaced the plan's start attempt key.
	ErrAttemptSuperseded = errors.New("start attempt superseded")
	// ErrStillPending indicates the node confirmed the original start op is still running.
	ErrStillPending = errors.New("agent start is still pending")
)

type stillPendingError struct{ err error }

func (e stillPendingError) Error() string        { return e.err.Error() }
func (e stillPendingError) Unwrap() error        { return e.err }
func (e stillPendingError) Is(target error) bool { return target == ErrStillPending }

func WrapStillPending(err error) error { return stillPendingError{err: err} }

func AutoRetryable(err error, excluded, refusedOrStalled, i18nNonOffline, transientOrOffline bool, wsCode, wsReason string) bool {
	if err == nil || excluded || refusedOrStalled || i18nNonOffline {
		return false
	}
	if wsCode != "" && (wsCode != "operation_unknown" || strings.TrimSpace(wsReason) == "" || WorkspaceProblemStalledReason(wsReason)) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" && re.Code != proto.CodeTerminalNotReady {
		return false
	}
	return transientOrOffline || ReadsPassing(err.Error())
}

func LiveWorkspaceSession(c proto.Session, stopped bool) bool {
	return !c.Assistant && !c.Archived && c.StartError == "" &&
		c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted && !stopped
}

func MatchCreationSession(list []proto.Session, todoID string, linked map[string]bool) (string, bool) {
	for _, c := range list {
		if c.CreationID() == todoID && !SessionOwnedByAnyTodo(linked, c) {
			return c.SessionID, true
		}
	}
	return "", false
}

func FilterLateWorkspaceSessions(list []proto.Session, todoID string, linked, preStart map[string]bool, startAttemptAt time.Time, dedicated bool, launcher, wantAgent string, keep func(proto.Session) bool) []proto.Session {
	var matches []proto.Session
	for _, c := range list {
		if !keep(c) || SessionBelongsToOtherTodo(c, todoID, linked) {
			continue
		}
		if MatchLateWorkspaceSession(c, preStart, startAttemptAt, dedicated, launcher, wantAgent) {
			matches = append(matches, c)
		}
	}
	return matches
}

// MatchLateWorkspaceSession reports whether a live, directory-matched session c qualifies as a late session
// created by a start attempt whose result was unknown.
func MatchLateWorkspaceSession(c proto.Session, preStart map[string]bool, startAttemptAt time.Time, dedicated bool, launcher, wantAgent string) bool {
	if preStart != nil && preStart[c.SessionID] {
		return false
	}
	if dedicated {
		if c.SourceKind != proto.SourceRuntime && !c.StartedByPersona {
			return false
		}
		return (preStart != nil && c.UpdatedAt.IsZero()) || FreshSince(c.UpdatedAt, startAttemptAt)
	}
	if preStart == nil || !c.StartedByPersona || !FreshSince(c.UpdatedAt, startAttemptAt) {
		return false
	}
	return launcher == "" || c.Launcher == launcher || (wantAgent != "" && c.Agent == wantAgent)
}

func PickNewestSession(matches []proto.Session) (proto.Session, bool) {
	if len(matches) == 0 {
		return proto.Session{}, false
	}
	best := matches[0]
	for _, c := range matches[1:] {
		if c.UpdatedAt.After(best.UpdatedAt) {
			best = c
		}
	}
	return best, true
}
