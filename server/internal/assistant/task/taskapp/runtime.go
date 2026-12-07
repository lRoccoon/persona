package taskapp

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Match an explicit next actor. A mention such as "the supervisor said to wait for CI" is not a handoff.
var supervisorWaitReason = lazyre.New(`(?i)^(?:` +
	`(?:wait(?:ing)? (?:for|on)|need|needs|ask|asked) (?:the |my |our )?(?:supervisor|task leader)\b|` +
	`(?:the |my |our )?(?:supervisor|task leader) (?:must|needs? to|has to|to)\b|` +
	`(?:等待?|由|需要|请)(?:当前|本任务的)?(?:主管|督办)(?:来|先|启动|开|派|继续|处理|决定|确认|批准|接手|操作|回复)|` + // i18n-ignore: matches Agent input.
	`(?:主管|督办)(?:需要|必须|需|来|将)(?:先|启动|开|派|继续|处理|决定|确认|批准|接手|操作|回复)|` + // i18n-ignore: matches Agent input.
	`(?:監督者|タスクリーダー)(?:の対応待ち|の判断待ち|が対応する必要))`) // i18n-ignore: matches Agent input.

// WaitsForSupervisor reports whether an external wait targets the task's supervisor rather than an external party.
func WaitsForSupervisor(supervisor string, w *wire.TaskWaitState, pathSegments func(string) []string) bool {
	if w == nil || w.WaitingOn != wire.WaitExternal {
		return false
	}
	if supervisor != "" {
		if w.Target.Ref == supervisor {
			return true
		}
		if pathSegments != nil {
			if u, err := url.Parse(w.Target.Ref); err == nil {
				path := pathSegments(u.EscapedPath())
				for i, segment := range path {
					if (segment == "persona" || segment == "j") && i+1 < len(path) && path[i+1] == supervisor {
						return true
					}
				}
			}
		}
	}
	switch strings.ToLower(w.Target.Ref) {
	case "supervisor", "task leader", "主管", "督办", "監督者", "タスクリーダー": // i18n-ignore: literal Agent report inputs.
		return true
	}
	return supervisorWaitReason.MatchString(w.Reason)
}

// RuntimeWaitPR matches a GitHub PR's /checks URL back to the canonical PR URL.
func RuntimeWaitPR(ref string) (string, bool) {
	u, err := url.Parse(ref)
	if err != nil || !strings.EqualFold(u.Hostname(), "github.com") || u.User != nil ||
		!strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/checks") {
		return ref, false
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/checks")
	u.RawPath, u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", "", false
	_, link, err := repository.ParseTaskLink(u.String())
	if err != nil || link.Kind != "pull_request" {
		return ref, false
	}
	return link.CanonicalURL, true
}

// SameTaskWait reports whether two structured task wait states are identical.
func SameTaskWait(a, b *wire.TaskWaitState) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.WaitingOn == b.WaitingOn && a.Target == b.Target && a.Reason == b.Reason && a.Until.Equal(b.Until)
}

// TaskRuntimeWork projects a task's structured phase and wait state into a proto.WorkState summary.
func TaskRuntimeWork(phase wire.TaskPhase, w *wire.TaskWaitState, lang i18n.Lang) *proto.WorkState {
	switch phase {
	case wire.TaskPhaseDone:
		return &proto.WorkState{Phase: proto.WorkDone, Line: i18n.T(lang, "assistant-agents_triage.done")}
	case wire.TaskPhaseWaiting:
		if w != nil && w.WaitingOn.Valid() {
			on := proto.WaitExternal
			if w.WaitingOn == wire.WaitUser {
				on = "" // supervision owns the decision until it opens a question for the owner
			}
			return &proto.WorkState{Phase: proto.WorkBlocked, On: on, Wait: textfmt.Clip(textfmt.OneLine(w.Reason), 80), Line: textfmt.Clip(textfmt.OneLine(w.Reason), 60)}
		}
	}
	return &proto.WorkState{}
}

// FillReportedWaitTime uses the deadline in a timed target when the report omitted Until.
func FillReportedWaitTime(w *wire.TaskWaitState) {
	if w != nil && w.Until.IsZero() && (w.WaitingOn == wire.WaitDate || w.Target.Kind == wire.WaitTargetTime) {
		if at, err := time.Parse(time.RFC3339, strings.TrimSpace(w.Target.Ref)); err == nil {
			w.Until = at.UTC()
		}
	}
}

// ReadTaskRuntimeReport validates a structured task runtime phase and optional wait state at admission.
func ReadTaskRuntimeReport(phase *wire.TaskPhase, wait *wire.TaskWaitState) (wire.TaskPhase, error) {
	var p wire.TaskPhase
	if phase != nil {
		p = *phase
		if !p.Valid() {
			return "", errors.New("phase must be preparing, working, waiting, reviewing or done")
		}
	}
	if wait == nil {
		return p, nil
	}
	if !wait.WaitingOn.Valid() {
		return "", errors.New("wait_state.waiting_on must be user, external, dependency or date")
	}
	if p != "" && p != wire.TaskPhaseWaiting {
		return "", errors.New("wait_state requires phase waiting")
	}
	target := &wait.Target
	if target.Kind != "" && !target.Kind.Valid() {
		return "", errors.New("wait_target.kind must be todo, pr, issue, chat, url or time")
	}
	target.Ref = strings.TrimSpace(target.Ref)
	if target.Ref == "" && !wait.Until.IsZero() {
		target.Kind, target.Ref = wire.WaitTargetTime, wait.Until.UTC().Format(time.RFC3339Nano)
	}
	wait.Reason = strings.TrimSpace(wait.Reason)
	if target.Ref == "" || len(target.Ref) > 600 || wait.Reason == "" || len(wait.Reason) > 600 {
		return "", errors.New("wait_target.ref and wait_state.reason are required and can hold up to 600 bytes")
	}
	target.Summary = textfmt.Clip(textfmt.OneLine(target.Summary), 200)
	wait.Until = wait.Until.UTC()
	return wire.TaskPhaseWaiting, nil
}

// RuntimeStageForPhase maps a structured TaskPhase to its corresponding board stage name.
func RuntimeStageForPhase(phase wire.TaskPhase) string {
	switch phase {
	case wire.TaskPhasePreparing:
		return "plan"
	case wire.TaskPhaseWorking:
		return "develop"
	case wire.TaskPhaseReviewing:
		return "review"
	default:
		return ""
	}
}

// SelectRuntimePR chooses the highest-priority delivery PR (open > unread/nil > merged > closed)
// across the primary PR and earlier PRs. Returns ("", false, false) when an unread PR remains pending or none exist.
func SelectRuntimePR(
	primaryURL, primaryState string,
	primaryPresent, primaryExcluded bool,
	earlierURLs []string,
	excludedEarlier func(url string) bool,
	earlierState func(url string) string,
) (selectedURL string, isPrimary, ok bool) {
	if primaryPresent && !primaryExcluded && primaryState == "open" {
		return primaryURL, true, true
	}
	var mergedURL, closedURL string
	hasMerged, mergedPrimary := false, false
	hasClosed, closedPrimary := false, false
	unread := primaryURL != "" && !primaryPresent && !primaryExcluded
	if primaryPresent && !primaryExcluded {
		switch primaryState {
		case "merged":
			mergedURL, hasMerged, mergedPrimary = primaryURL, true, true
		case "closed":
			closedURL, hasClosed, closedPrimary = primaryURL, true, true
		default:
			unread = true
		}
	}
	for _, u := range slices.Backward(earlierURLs) {
		if u == primaryURL || (excludedEarlier != nil && excludedEarlier(u)) {
			continue
		}
		switch earlierState(u) {
		case "open":
			return u, false, true
		case "merged":
			if !hasMerged {
				mergedURL, hasMerged = u, true
			}
		case "closed":
			if !hasClosed {
				closedURL, hasClosed = u, true
			}
		default:
			unread = true
		}
	}
	if unread {
		return "", false, false
	}
	if hasMerged {
		return mergedURL, mergedPrimary, true
	}
	if hasClosed {
		return closedURL, closedPrimary, true
	}
	return "", false, false
}

// ResolveRuntimeDelivery computes the canonical TodoDelivery (state, gate, unblock) from the active PR and deploy watch.
func ResolveRuntimeDelivery(
	mode wire.CompletionMode,
	deployPresent bool, deployState string, deployMerged bool, deployGate string,
	prPresent bool, prState string,
) (state, gate, unblock string) {
	state = "pr"
	switch {
	case deployPresent && deployState == "in":
		state = "live"
	case deployPresent && (deployState == "out" || deployState == "not_in" && deployMerged):
		state, unblock = "merged", "agent"
		if mode != wire.CompletionModeLanded {
			gate, unblock = deployGate, "other"
		}
	case prPresent && prState == "merged":
		state, unblock = "merged", "agent"
	}
	return state, gate, unblock
}

// ResolveProviderRuntimeTransition decides the next TaskPhase and optional observed PR wait from provider observations.
// Returns ok=false when no usable observation is available.
func ResolveProviderRuntimeTransition(
	mode wire.CompletionMode, checksReason string,
	prPresent bool, prURL, prState string, prNeedsWork bool, prChecks string,
	deployPresent bool, deployState string, deployMerged bool, deployPR, deployGate string,
) (phase wire.TaskPhase, waitURL, waitReason string, ok bool) {
	switch {
	case prPresent && (prState == "closed" || prState == "open" && prNeedsWork):
		return wire.TaskPhaseWorking, "", "", true
	case prPresent && prState == "open" && prChecks == "pending":
		return wire.TaskPhaseWaiting, prURL, checksReason, true
	case deployPresent && deployState == "in":
		return wire.TaskPhaseReviewing, "", "", true
	case deployPresent && (deployState == "out" || deployState == "not_in" && deployMerged):
		if mode != wire.CompletionModeLanded {
			return wire.TaskPhaseWaiting, deployPR, deployGate, true
		}
		return wire.TaskPhaseReviewing, "", "", true
	case deployPresent && deployState == "unmerged" && !prPresent:
		return wire.TaskPhaseWorking, "", "", true
	case !prPresent:
		return "", "", "", false
	default:
		return wire.TaskPhaseReviewing, "", "", true
	}
}

// WaitReportedInTurn checks whether a persisted waiting state belongs to the current turn's transcript items.
func WaitReportedInTurn(phase wire.TaskPhase, wait *wire.TaskWaitState, runtimeAt time.Time, lastTurn []proto.Item, replyText string, replyFullSize int) bool {
	if phase != wire.TaskPhaseWaiting || wait == nil || runtimeAt.IsZero() {
		return false
	}
	for _, it := range lastTurn {
		if it.Kind == proto.KindText && it.Role == "user" && !it.Queued && strings.TrimSpace(it.Text) != "" {
			if !it.TS.IsZero() {
				return !runtimeAt.Before(it.TS)
			}
			break
		}
	}
	if replyFullSize > 0 {
		return false
	}
	c, _, ok := closeout.ParseForWait(replyText)
	return ok && c.Waiting != "" && textfmt.Clip(textfmt.OneLine(c.Waiting), 600) == wait.Reason
}
