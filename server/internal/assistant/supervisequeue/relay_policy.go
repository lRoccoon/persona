package supervisequeue

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Relay failure classes returned by ClassifyRelayFailure.
const (
	FailureInDoubt = iota
	FailureNotNow
	FailureBusy
	FailureSetup
	FailureGone
	FailureLocal
	FailureRefused
)

// Relay queue ranks returned by RelayRankIn (lower goes first).
const (
	RankAnswer = iota
	RankDecision
	RankReport
	RankHandover
	RankOther
)

// ReplyInDoubt reports whether a failed send may have landed without a clear answer.
func ReplyInDoubt(err error) bool {
	var re *rpc.Error
	return errors.Is(err, rpc.ErrDropped) || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &re) && (re.Code == assistantwire.CodeAssistantInDoubt ||
			re.Code == assistantwire.CodeChannelSendInDoubt || re.Code == "delivery_unknown" || callerror.Delivered(err) == "unknown")
}

// RelayInDoubt reports whether a failed relay send may have landed in its destination conversation.
func RelayInDoubt(err error) bool {
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return false
	}
	return ReplyInDoubt(err) || errors.Is(err, rpc.ErrClosed)
}

// ClassifyRelayFailure classifies a non-nil relay send error into one of the Failure* classes.
func ClassifyRelayFailure(err error, code string, coded bool, switchingReason, machineOfflineCode, nodeClosedCode string) int {
	if RelayInDoubt(err) {
		return FailureInDoubt
	}
	if strings.Contains(err.Error(), "is gone") {
		return FailureGone
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return FailureNotNow
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == assistantwire.CodeConversationBusy {
		var status struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(re.Data, &status) == nil && status.Reason == switchingReason {
			return FailureNotNow
		}
	}
	switch {
	case !coded:
		return FailureLocal
	case code == "not_found":
		return FailureGone
	case code == "" || code == "internal" || code == machineOfflineCode || code == devicewire.CodeNodeReconnecting || code == nodeClosedCode:
		return FailureNotNow
	case slices.Contains(RelayBusyCodes, code):
		return FailureBusy
	case slices.Contains(RelaySetupCodes, code):
		return FailureSetup
	}
	return FailureRefused
}

// SendNotTaken reports whether a failed relay send provably did not reach its conversation.
func SendNotTaken(err error, failure int, code, machineOfflineCode string) bool {
	switch callerror.Delivered(err) {
	case "none":
		return true
	case "unknown", "yes":
		return false
	}
	unwritten := errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)
	switch failure {
	case FailureSetup, FailureGone:
		return true
	case FailureNotNow:
		return unwritten || errors.Is(err, apierr.ErrOffline) || code == machineOfflineCode || code == devicewire.CodeNodeReconnecting
	case FailureLocal:
		return unwritten || !errors.Is(err, context.Canceled)
	case FailureInDoubt:
		return unwritten
	}
	return false
}

// RefusedBodyKey returns the i18n key for a permanent relay refusal notification body.
func RefusedBodyKey(tool, superviseTool, code string, runtimeRefusal bool) string {
	switch {
	case code == assistantwire.CodeSupervisionAccount:
		return "rpc-errors.assistant_supervision_account"
	case tool == superviseTool && runtimeRefusal:
		return "assistant-conversations.supervision_delivery_failed"
	case tool == superviseTool:
		return "assistant-conversations.supervision_delivery_refused"
	case runtimeRefusal:
		return "rpc-errors.assistant_supervision_runtime"
	}
	return "assistant-conversations.notice_delivery_refused"
}

// RelayMsgIDText derives the deterministic once_id for a relay delivery.
func RelayMsgIDText(to, from, tool, state string, at time.Time, text string) string {
	h := sha256.New()
	for _, part := range []string{to, from, tool, state, at.UTC().Format(time.RFC3339Nano), text} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return "relay-" + hex.EncodeToString(h.Sum(nil)[:12])
}

// RelayWords strips Persona context blocks from a transcript or relay message.
func RelayWords(s string) string {
	return strings.TrimSpace(compat.StripContextBlocks(s, "", true))
}

// DeliveryQueuedSince returns the earliest relevant timestamp for a queued delivery wait.
func DeliveryQueuedSince(triedAt, doubtedAt, queuedAt, at time.Time) time.Time {
	switch {
	case !triedAt.IsZero():
		return triedAt
	case !doubtedAt.IsZero():
		return doubtedAt
	case !queuedAt.IsZero():
		return queuedAt
	default:
		return at
	}
}

// DeliveryQueuedElapsed returns how long a queued delivery has waited since since.
func DeliveryQueuedElapsed(since, now time.Time, maxWait time.Duration) time.Duration {
	if since.IsZero() {
		return max(maxWait, 0)
	}
	if elapsed := now.Sub(since); elapsed > 0 {
		return elapsed
	}
	return 0
}

// DeliveryQueuedExpired reports whether a queued delivery wait exceeded maxWait.
func DeliveryQueuedExpired(since, now time.Time, maxWait time.Duration) bool {
	if maxWait <= 0 {
		return true
	}
	return since.IsZero() || now.Sub(since) >= maxWait
}

// DeliveryQueuedGap returns the bounded poll gap for a downstream queued delivery.
func DeliveryQueuedGap(elapsed, lookGap, midAfter, midGap, longAfter, longGap, maxWait time.Duration) time.Duration {
	gap := lookGap
	switch {
	case elapsed >= longAfter:
		gap = max(lookGap, longGap)
	case elapsed >= midAfter:
		gap = max(lookGap, midGap)
	}
	if maxWait > 0 {
		if remaining := maxWait - elapsed; remaining > 0 && remaining < gap {
			gap = max(remaining, lookGap)
		}
	}
	return gap
}

// DecisionWaiting reports whether a queued relay waits on a decision.
func DecisionWaiting(tool, state, askAnswerTool, superviseTool, noticeTool string, urgent, standalonePermission bool) bool {
	switch tool {
	case askAnswerTool:
		return true
	case superviseTool:
		return urgent
	case noticeTool:
		return state == "needs" || state == "interrupted" || state == "failed"
	}
	return standalonePermission
}

// RelayRankIn computes the queue rank of a relay message for a lead or non-lead conversation.
func RelayRankIn(tool, askAnswerTool, noticeTool, handover string, decisionWaiting, lead bool) int {
	switch {
	case tool == askAnswerTool:
		return RankAnswer
	case decisionWaiting:
		return RankDecision
	case tool == noticeTool:
		return RankReport
	case lead && handover != "":
		return RankHandover
	}
	return RankOther
}

// DecisionSince returns when a decision-waiting message began waiting.
func DecisionSince(decisionAt, queuedAt, at time.Time) time.Time {
	switch {
	case !decisionAt.IsZero():
		return decisionAt
	case !queuedAt.IsZero():
		return queuedAt
	}
	return at
}

// QueuedSince returns when a message entered the relay queue.
func QueuedSince(queuedAt, at time.Time) time.Time {
	if !queuedAt.IsZero() {
		return queuedAt
	}
	return at
}

// RunHold computes how long a scheduled run still waits while the owner is present.
func RunHold(spoke time.Time, hasSpoke bool, due, now time.Time, presentFor, decisionMax time.Duration) time.Duration {
	if !hasSpoke {
		return 0
	}
	until := spoke.Add(presentFor)
	if latest := due.Add(decisionMax); latest.Before(until) {
		until = latest
	}
	return max(until.Sub(now), 0)
}

// RelayHold computes the owner-presence / turn-gate / rate hold duration for a queued relay.
// expiredTurn is true when an active owner turn gate exceeded its safety cap and should be deleted.
func RelayHold(
	due, now time.Time,
	owner, turnActive, turnWorking, agyUnknown, failedStartWake, isExtEvent, hasSpoke bool,
	turnAt, spoke time.Time,
	turnStartWait, turnMax, presentFor time.Duration,
	decisionWaiting bool,
	decisionSince time.Time,
	decisionMax time.Duration,
	isSupervise bool,
	queuedSince time.Time,
	supervisionMax time.Duration,
) (wait time.Duration, expiredTurn bool) {
	if w := due.Sub(now); !due.IsZero() && w > 0 {
		return w, false
	}
	if owner {
		return 0, false
	}
	if turnActive {
		limit := turnAt.Add(turnStartWait)
		if turnWorking {
			limit = turnAt.Add(turnMax)
		}
		if w := limit.Sub(now); w > 0 {
			if agyUnknown && failedStartWake {
				return 0, false
			}
			return w, false
		}
		return 0, true
	}
	if isExtEvent || !hasSpoke || failedStartWake {
		return 0, false
	}
	until := spoke.Add(presentFor)
	if decisionWaiting {
		if latest := decisionSince.Add(decisionMax); latest.Before(until) {
			until = latest
		}
	} else if isSupervise && !queuedSince.IsZero() {
		if latest := queuedSince.Add(supervisionMax); latest.Before(until) {
			until = latest
		}
	}
	return max(until.Sub(now), 0), false
}

// CountRelayTurns counts direction reversals between forward and backward sends after since, including a new forward send at now.
func CountRelayTurns(forward, backward []time.Time, since, now time.Time) int {
	type sent struct {
		at   time.Time
		back bool
	}
	all := make([]sent, 0, len(forward)+len(backward)+1)
	for _, t := range forward {
		if t.After(since) {
			all = append(all, sent{t, false})
		}
	}
	for _, t := range backward {
		if t.After(since) {
			all = append(all, sent{t, true})
		}
	}
	slices.SortStableFunc(all, func(x, y sent) int { return x.at.Compare(y.at) })
	all = append(all, sent{now, false})
	turns := 0
	for i := 1; i < len(all); i++ {
		if all[i].back != all[i-1].back {
			turns++
		}
	}
	return turns
}

// RelayMessageSource derives the proto.MessageSource label for a queued or direct relay message.
func RelayMessageSource(
	tool, from, fromTitle, state, approvalResultFrom, approvalMarker string,
	superviseTool, noticeTool, askAnswerTool, extensionEventTool, externalQuietTool string,
	noticeTools []string,
	standalonePermission, watchesCardWake, injectedNil bool,
) *proto.MessageSource {
	if standalonePermission {
		return &proto.MessageSource{Kind: proto.SourceSupervision}
	}
	if watchesCardWake {
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}
	}
	switch tool {
	case "conversation_send", "conversation_new":
		return &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: from, Title: fromTitle}
	case superviseTool:
		return &proto.MessageSource{Kind: proto.SourceSupervision}
	case noticeTool:
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: cmp.Or(strings.TrimSpace(fromTitle), "Persona")}
	case askAnswerTool:
		if approvalMarker == "" && !strings.HasPrefix(from, approvalResultFrom) && injectedNil {
			return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}
		}
	case extensionEventTool:
		return &proto.MessageSource{Kind: proto.SourceExtension, Title: fromTitle}
	case externalQuietTool:
		if state == "extension" || strings.HasPrefix(from, "external:ext:") {
			return &proto.MessageSource{Kind: proto.SourceExtension, Title: fromTitle}
		}
		return &proto.MessageSource{Kind: proto.SourceNotice, Title: fromTitle}
	default:
		if slices.Contains(noticeTools, tool) {
			return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}
		}
	}
	return nil
}

// LegacyTodoIDs extracts task IDs from FindAllStringSubmatch output on a pre-signals legacy supervision message.
func LegacyTodoIDs(matches [][]string) []string {
	if len(matches) == 0 {
		return nil
	}
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 && m[1] != "" {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// RelayTranscriptMatched reports whether items contains a user transcript entry matching the relay message.
func RelayTranscriptMatched(
	items []proto.Item,
	triedAt time.Time,
	clockSlack time.Duration,
	holdsSupervisionTurn, hasTodoDelivery, fromConversation, approvalResult bool,
	msgFrom, onceID, eventIDPrefix, text, want string,
) bool {
	for _, it := range items {
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		if !it.TS.IsZero() && it.TS.Before(triedAt.Add(-clockSlack)) {
			continue
		}
		markedSupervision := holdsSupervisionTurn && prompts.RelayMessageID(it.Text) != ""
		if hasTodoDelivery || markedSupervision {
			if prompts.RelayMessageID(it.Text) == onceID {
				return true
			}
			continue
		}
		if fromConversation {
			if src := prompts.ItemSource(it); src == nil || src.Kind != proto.SourceConversation || src.ConversationID != msgFrom {
				continue
			}
		}
		if strings.Contains(it.Text, `"expand_event":{"id":"`+eventIDPrefix) && prompts.RelayMessageID(it.Text) == onceID {
			return true
		}
		if want == "" {
			if id := prompts.RelayMessageID(it.Text); id != "" {
				if id == onceID && it.ClientMsgID == "" {
					return true
				}
				continue
			}
			if text == "" || !strings.HasSuffix(strings.TrimSpace(it.Text), text) {
				continue
			}
		}
		got := RelayWords(it.Text)
		if approvalResult {
			if it.From != "" || prompts.UserAuthoredContext(it.Text) ||
				it.ClientMsgID != "" && it.ClientMsgID != proto.SegmentOnceIDPrefix+onceID {
				continue
			}
			got = strings.TrimSpace(prompts.ApprovalResultBody(got))
		}
		if got != want {
			continue
		}
		return true
	}
	return false
}

// PruneSentWindow removes expired timestamps from sent older than keep relative to now.
func PruneSentWindow(sent map[[2]string][]time.Time, now time.Time, keep time.Duration) {
	for k, ts := range sent {
		kept := ts[:0]
		for _, t := range ts {
			if now.Sub(t) < keep {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(sent, k)
		} else {
			sent[k] = kept
		}
	}
}

// CollectSentWindow gathers sends by from within window for the pair (from, to) and all non-exempt targets.
func CollectSentWindow(sent map[[2]string][]time.Time, from, to string, now time.Time, window time.Duration, fromMain bool, leaders []string) (pairTs, fromTs []time.Time) {
	for k, ts := range sent {
		if k[0] != from {
			continue
		}
		for _, t := range ts {
			if now.Sub(t) >= window {
				continue
			}
			if !fromMain || !slices.Contains(leaders, k[1]) {
				fromTs = append(fromTs, t)
			}
			if k[1] == to {
				pairTs = append(pairTs, t)
			}
		}
	}
	return pairTs, fromTs
}

// RelayRateDue returns when the rate window has room again (zero if immediately eligible) along with the limiting count, limit, and description.
func RelayRateDue(pairTs, fromTs []time.Time, window time.Duration, pairMax, fromMax int, exemptFrom bool) (due time.Time, count, limit int, what string) {
	over := func(ts []time.Time, lim int) time.Time {
		if len(ts) < lim {
			return time.Time{}
		}
		slices.SortFunc(ts, time.Time.Compare)
		return ts[len(ts)-lim].Add(window)
	}
	due, count, limit, what = over(pairTs, pairMax), len(pairTs), pairMax, "messages to that conversation"
	if !exemptFrom {
		if d := over(fromTs, fromMax); d.After(due) {
			due, count, limit, what = d, len(fromTs), fromMax, "messages to other conversations"
		}
	}
	return due, count, limit, what
}

// RenderSuperviseDigest renders a sorted, coalesced supervision entry list with all kind-derived header flags populated.
func RenderSuperviseDigest(
	level string,
	entries []prompts.SuperviseEntry,
	leader, background, promptContextDedup, fresh, side, escalated, asked, quietMode bool,
	askMinutes int,
	sigEscalated, sigLeaderStuck, sigOverdue, sigParkedDue, sigParkDecided,
	sigRecheck, sigUndecidable, sigOwnerCannot, sigCardlessWait, sigInbox string,
) string {
	return prompts.RenderSupervise(prompts.Supervise{
		Level: level, Entries: entries, Leader: leader, Background: background,
		PromptContextDedup: promptContextDedup, Fresh: fresh, Side: side, Escalated: escalated,
		BackgroundEscalated: slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigEscalated && e.Background }),
		LeaderStuck:         slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigLeaderStuck }),
		Overdue:             slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigOverdue }),
		ParkedDue:           slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigParkedDue }),
		ParkDecided:         slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigParkDecided }),
		Decisions: slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool {
			return e.Kind == sigRecheck || e.Kind == sigUndecidable || e.Kind == sigOwnerCannot || e.Kind == sigCardlessWait
		}),
		Inbox:       slices.ContainsFunc(entries, func(e prompts.SuperviseEntry) bool { return e.Kind == sigInbox }),
		Asked:       asked,
		AskMinutes:  askMinutes,
		PushGrading: asked && quietMode,
	})
}

// SetNested stores (*m)[outer][inner] = v, initializing both map levels on demand.
func SetNested[V any](m *map[string]map[string]V, outer, inner string, v V) {
	if *m == nil {
		*m = map[string]map[string]V{}
	}
	per := (*m)[outer]
	if per == nil {
		per = map[string]V{}
		(*m)[outer] = per
	}
	per[inner] = v
}

// DeleteNested deletes m[outer][inner] and prunes m[outer] if it becomes empty.
func DeleteNested[V any](m map[string]map[string]V, outer, inner string) {
	if per := m[outer]; per != nil {
		delete(per, inner)
		if len(per) == 0 {
			delete(m, outer)
		}
	}
}
