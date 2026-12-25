package transcript

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// TurnResumeReason says why an owner turn may or may not be resumed. It is a string alias, not a
// new named primitive, because the verdict is a closed set of diagnostics shared across packages.
type TurnResumeReason = string

const (
	TurnResumeEligible        TurnResumeReason = ""
	TurnResumeNoOwner         TurnResumeReason = "owner input is not present in the readable transcript scope"
	TurnResumeTruncated       TurnResumeReason = "the turn page is truncated"
	TurnResumeStopped         TurnResumeReason = "the turn was stopped or interrupted"
	TurnResumeNewInput        TurnResumeReason = "a newer message from the owner followed the owner turn"
	TurnResumeDanglingTool    TurnResumeReason = "a tool call has no complete result"
	TurnResumeUnsafeTool      TurnResumeReason = "a tool may have side effects or is not proven read-only"
	TurnResumeAlreadyAnswered TurnResumeReason = "the owner turn already has a final answer"
	TurnResumeBadBoundary     TurnResumeReason = "the transcript boundary cannot be verified"
)

// danglingToolSummaryCap bounds how much of an unknown-result call's input is quoted in the
// continuation prompt. The full input already lives in the transcript; only a short identification
// is needed so the model can judge whether the call may have taken effect.
const danglingToolSummaryCap = 160

// TurnResumeBoundary is the verified end of the owner's latest unfinished turn. Fields stay
// unexported: transcript is a frozen application package and the verdict leaves it only through
// accessors.
type TurnResumeBoundary struct {
	ownerSeq          int
	ownerItemID       string
	lastSeq           int
	lastItemID        string
	toolCalls         int
	dangling          []TurnResumeDanglingCall
	ownerFailure      string
	hasFinalAnswer    bool
	failedAfterAnswer bool
	failedBefore      bool
	continuationEnded bool
	continuationSeen  bool
	lastActivity      time.Time
}

func (b TurnResumeBoundary) OwnerSeq() int           { return b.ownerSeq }
func (b TurnResumeBoundary) OwnerItemID() string     { return b.ownerItemID }
func (b TurnResumeBoundary) LastSeq() int            { return b.lastSeq }
func (b TurnResumeBoundary) LastItemID() string      { return b.lastItemID }
func (b TurnResumeBoundary) ToolCalls() int          { return b.toolCalls }
func (b TurnResumeBoundary) HasFinalAnswer() bool    { return b.hasFinalAnswer }
func (b TurnResumeBoundary) ContinuationEnded() bool { return b.continuationEnded }
func (b TurnResumeBoundary) ContinuationSeen() bool  { return b.continuationSeen }

// FailedAfterAnswer reports that the last reply ended its round and only a later round failed, such
// as the one a finished background task starts.
func (b TurnResumeBoundary) FailedAfterAnswer() bool { return b.failedAfterAnswer }

// FailedBefore reports that the owner's message joined a running turn and is recorded behind the error that ended this
// turn, with no work after it (#41397). It failed with that turn.
func (b TurnResumeBoundary) FailedBefore() bool { return b.failedBefore }

// LastActivity is when the turn last showed work of its own: the owner's input, model
// output, a tool call or its result. Notices, errors, placeholders and results written for
// killed calls do not count, since a restarted runtime can add them to a long-dead turn.
// It is zero when the transcript carries no time for any of these.
func (b TurnResumeBoundary) LastActivity() time.Time { return b.lastActivity }

// MatchesOwnerFailure ties a settled session's error to the owner's own transcript segment. Runtimes can add an API
// Error prefix to the transcript. Either side can be cut: a node that says the error only as the row's last words has
// them as a preview on one line, and a page shortens a very long item. A cut text ends with an ellipsis.
func (b TurnResumeBoundary) MatchesOwnerFailure(text string) bool {
	own, said := textfmt.OneLine(b.ownerFailure), textfmt.OneLine(resumeFailureText(text))
	return own != "" && (own == said || cutFrom(own, said) || cutFrom(said, own))
}

// minCutFailure is how much of an error a cut text must hold to tell it from another one that starts alike.
const minCutFailure = 100

// cutFrom: short is the cut start of whole, which can be cut itself further on.
func cutFrom(short, whole string) bool {
	start, cut := strings.CutSuffix(short, "…")
	return cut && utf8.RuneCountInString(start) >= minCutFailure && strings.HasPrefix(strings.TrimSuffix(whole, "…"), start)
}

// failureText is the error an item says, as MatchesOwnerFailure compares it.
func failureText(it proto.Item) string {
	text := resumeFailureText(Unclipped(it))
	if it.FullSize > 0 {
		text += "…"
	}
	return text
}

func resumeFailureText(text string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "API Error:"))
}

// OwnerItems is the owner's own segment of items, without its input.
func (b TurnResumeBoundary) OwnerItems(items []proto.Item) []proto.Item {
	return itemsBetween(items, b.ownerSeq, b.lastSeq)
}

// LaterItems is what follows the owner's own segment, the continuation included.
func (b TurnResumeBoundary) LaterItems(items []proto.Item) []proto.Item {
	return itemsBetween(items, b.lastSeq, math.MaxInt)
}

func itemsBetween(items []proto.Item, after, through int) []proto.Item {
	var out []proto.Item
	for _, it := range items {
		if it.Seq > after && it.Seq <= through {
			out = append(out, it)
		}
	}
	return out
}

// LastCallReachedUser reports that the last tool call of items succeeded in reaching the
// owner. An earlier one says nothing about the work a later call was still doing.
func LastCallReachedUser(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Kind == proto.KindToolUse {
			return HasUserVisibleAction(items[i:])
		}
	}
	return false
}

// DanglingCalls returns the tool calls whose result is absent or says the call was cut off. The resume
// prompt names them so the model can verify whether they took effect before repeating anything.
func (b TurnResumeBoundary) DanglingCalls() []TurnResumeDanglingCall {
	if len(b.dangling) == 0 {
		return nil
	}
	out := make([]TurnResumeDanglingCall, len(b.dangling))
	copy(out, b.dangling)
	return out
}

// AssessTurnResume inspects an unfolded page containing exactly the latest exchange(s).
// ownerID is the authenticated app message identity. The owner must be the first
// ordinary input and no later ordinary input, wake or injected round may follow.
// AssessTurnResume inspects a page that contains the owner's input and everything after it.
// ownerID is the authenticated app message identity. The durable control row is the authority
// that no newer owner message or Stop exists; this pass only re-checks the transcript shape.
// Persona-generated lines after the owner (supervisor reports, notices, snapshots, wakes) are not
// owner inputs and never block a resume.
func AssessTurnResume(items []proto.Item, hasMore bool, ownerID string, ownerHash ...[]byte) (TurnResumeBoundary, TurnResumeReason) {
	var hash []byte
	if len(ownerHash) > 0 {
		hash = ownerHash[0]
	}
	return assessTurnResume(items, ownerID, hash, false, 0, "")
}

// AssessTurnResumeSettled allows the single exact continuation prompt emitted by this feature
// after the original checkpoint. It is used only to observe the continuation's terminal state,
// never to dispatch another attempt.
func AssessTurnResumeSettled(items []proto.Item, ownerID string, checkpointSeq int, ownerHash []byte, continuationID string) (TurnResumeBoundary, TurnResumeReason) {
	return assessTurnResume(items, ownerID, ownerHash, true, checkpointSeq, continuationID)
}

// AutoResumeClientIDPrefix marks the ordinary "continue" message the one-shot
// restart recovery sends into the conversation. It is not an owner delivery:
// the transcript assessment treats it as the fenced continuation, and channel
// watchers re-point their run at this id so the answer returns to the original
// topic.
const AutoResumeClientIDPrefix = "turn-resume:"

// IsAutoResumeContinuationID reports whether id names the recovery's own
// continuation message rather than an owner input.
func IsAutoResumeContinuationID(id string) bool {
	return strings.HasPrefix(id, AutoResumeClientIDPrefix)
}

// InjectedInput reads a user line as one Persona wrote for the model. The continuation sent
// after a restart is told by its ID; other text under that ID is not Persona's.
func InjectedInput(it proto.Item) *proto.Injected {
	in := prompts.ParseInjected(it.Text)
	if !IsAutoResumeContinuationID(it.ClientMsgID) {
		return in
	}
	if in == nil || in.State != "answer_again" {
		return nil
	}
	in.State, in.Line = "restart_continued", "重启后已自动接着回答" // i18n-ignore: hub/injected.go translates it
	return in
}

// SystemTurnClientIDPrefix marks a manager-initiated (non-owner) turn in the
// durable turn execution ledger: supervision, scheduled runs, inbox
// auto-processing, and inter-conversation relays.
const SystemTurnClientIDPrefix = "sys-turn:"

// IsSystemTurnID reports whether id names a recorded manager-initiated turn
// rather than a foreground owner input.
func IsSystemTurnID(id string) bool {
	return strings.HasPrefix(id, SystemTurnClientIDPrefix)
}

// TurnResumeDanglingCall identifies one tool_use whose result is absent. Fields stay
// unexported so the verdict adds no exported record to the frozen transcript package;
// the assistant layer reads it through the accessors.
type TurnResumeDanglingCall struct {
	name    string
	summary string
}

func (c TurnResumeDanglingCall) Name() string    { return c.name }
func (c TurnResumeDanglingCall) Summary() string { return c.summary }

// The scan phase separates the owner's own interrupted segment from Persona-generated rounds that
// may have been inserted after the kill and from the single fenced continuation prompt. Untyped
// constants avoid adding a named primitive to the frozen transcript package.
const (
	phaseOwner = iota
	phaseInserted
	phaseContinuation
)

func assessTurnResume(items []proto.Item, ownerID string, wantHash []byte, settled bool, checkpointSeq int, continuationID string) (TurnResumeBoundary, TurnResumeReason) {
	var out TurnResumeBoundary
	if len(items) == 0 || ownerID == "" {
		return out, TurnResumeTruncated
	}
	systemTurn := IsSystemTurnID(ownerID)
	rawID := ownerID
	if systemTurn {
		rawID = strings.TrimPrefix(ownerID, SystemTurnClientIDPrefix)
	}
	ownerIndex := -1
	for i, it := range items {
		if it.Role != "user" || it.ToolUseID != "" || (it.Kind != proto.KindText && it.Kind != proto.KindImage) {
			continue
		}
		if rawID != "" && (it.ClientMsgID == rawID || systemTurn && it.ClientMsgID == proto.SegmentOnceIDPrefix+rawID) {
			ownerIndex = i
			break
		}
		if systemTurn && rawID != "" && prompts.RelayMessageID(it.Text) == rawID {
			ownerIndex = i
			break
		}
		if it.Kind == proto.KindText && len(wantHash) == 32 && it.ClientMsgID == "" && it.FullSize == 0 && matchesTurnTextHash(it.Text, wantHash) {
			ownerIndex = i
			break
		}
	}
	if ownerIndex < 0 {
		return out, TurnResumeNoOwner
	}
	owner := items[ownerIndex]
	// Queued transcript items were absorbed into a running turn. The owner's
	// latest delivery can be one of them, while a system turn needs its own opening.
	if owner.Withdrawn {
		return out, TurnResumeStopped
	}
	if systemTurn && owner.Queued {
		return out, TurnResumeNoOwner
	}
	if !systemTurn {
		if owner.From != "" || owner.Injected != nil ||
			prompts.ItemSource(owner) != nil || prompts.ParseInjected(owner.Text) != nil {
			return out, TurnResumeNoOwner
		}
	} else if in := prompts.ParseInjected(owner.Text); in != nil && in.State == "answer_again" {
		return out, TurnResumeNoOwner
	}
	if isNonResumableTurnCommand(owner.Text) {
		out.hasFinalAnswer = true
		return out, TurnResumeAlreadyAnswered
	}
	out.ownerSeq, out.ownerItemID = owner.Seq, owner.ID
	// The checkpoint is the last durable item of the owner's own segment, initialized to the
	// owner input itself for a turn killed before any model output.
	out.lastSeq, out.lastItemID = owner.Seq, owner.ID
	out.lastActivity = owner.TS
	if owner.Queued {
		out.ownerFailure = failureBeforeInput(items[:ownerIndex], owner.TS)
		out.failedBefore = out.ownerFailure != ""
	}
	uses := make(map[string]proto.Item)
	results := make(map[string]proto.Item)
	contUses := make(map[string]proto.Item)
	phase := phaseOwner
	inOwnerOpening := true
	continuationPrompts := 0
	ownerAnswered := false
	answerEnded := false
	continuationAnswered := false
	silentFinish := false
	reactionFinish := -1
	if systemTurn {
		reactionFinish = silentReactionIndex(items[ownerIndex:])
	}
	for offset, it := range items[ownerIndex+1:] {
		if phase != phaseInserted && it.Kind == proto.KindNotice && it.Text == InterruptedNotice {
			if ownerAnswered || continuationAnswered || silentFinish {
				// A short-circuit cancel/interrupt emitted after a completed silent
				// supervision_finish or final answer does not undo the completed turn.
				continue
			}
			// Only the normalized user-Stop notice is terminal here. API/network
			// errors may quote "interrupted" and are exactly the killed-request
			// case this feature resumes; the durable Stop generation is separate.
			return out, TurnResumeStopped
		}
		if it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) {
			injected := prompts.ParseInjected(it.Text)
			if injected != nil && injected.State == "answer_again" && it.Seq > checkpointSeq &&
				(it.ClientMsgID == "" || IsAutoResumeContinuationID(it.ClientMsgID)) && !it.Queued {
				inOwnerOpening = false
				if !settled {
					// A continuation prompt already exists but this is the pre-dispatch
					// assessment: the budget must not send a second one.
					return out, TurnResumeNewInput
				}
				continuationPrompts++
				// Ordinary missing-reply follow-ups before the restart belong to the owner's
				// turn, however many there were. Only a claimed continuation is limited to one.
				if continuationID != "" && continuationPrompts > 1 {
					return out, TurnResumeNewInput
				}
				// Older peers can preserve the generated prompt without echoing its
				// ID. An explicit ID must match the claimed continuation.
				if it.ClientMsgID != "" && it.ClientMsgID != continuationID {
					phase = phaseInserted
					continue
				}
				out.continuationSeen = true
				phase = phaseContinuation
				continue
			}
			// A different authenticated owner delivery is the one transcript-level
			// preemption. The durable control row is the primary fence; this is the
			// matching in-transcript check.
			// IDs the manager assigns to its own once-only deliveries are not the owner's.
			if it.ClientMsgID != "" && it.ClientMsgID != rawID && !strings.HasPrefix(it.ClientMsgID, proto.SegmentOnceIDPrefix) {
				return out, TurnResumeNewInput
			}
			if phase == phaseOwner && inOwnerOpening && isSameOwnerPromptPart(owner, it) {
				out.lastSeq, out.lastItemID = it.Seq, it.ID
				continue
			}
			if systemTurn && isPlainHumanFollowup(it) {
				return out, TurnResumeNewInput
			}
			inOwnerOpening = false
			// Any other user line (supervisor report, system notice, context snapshot,
			// wake or unattested text) is Persona/automation, not the owner: it starts an
			// inserted round that must not move the owner checkpoint or count as the
			// owner's answer.
			phase = phaseInserted
			continue
		}
		inOwnerOpening = false
		if phase != phaseInserted && it.TS.After(out.lastActivity) && isTurnActivity(it) {
			out.lastActivity = it.TS
		}
		switch phase {
		case phaseOwner:
			failed := isTurnFailure(it)
			if failed || it.Role == "assistant" || it.Kind == proto.KindToolResult {
				out.failedBefore = false
			}
			switch {
			case failed:
				// Only the end of the round proves a reply whole: Claude Code records stop_reason
				// end_turn on most replies that broke off, too.
				out.failedAfterAnswer = out.failedAfterAnswer || ownerAnswered && answerEnded
				ownerAnswered = false
				out.ownerFailure = failureText(it)
			case it.Kind == "turn_duration":
				answerEnded = true
			case it.Role == "assistant" || it.Kind == proto.KindToolResult:
				out.ownerFailure = ""
			}
			if !failed && clearsResumeAnswer(it) {
				ownerAnswered, out.failedAfterAnswer = false, false
			}
			switch it.Kind {
			case proto.KindToolUse:
				if it.ToolUseID == "" {
					return out, TurnResumeBadBoundary
				}
				if _, duplicate := uses[it.ToolUseID]; duplicate {
					return out, TurnResumeBadBoundary
				}
				uses[it.ToolUseID] = it
			case proto.KindToolResult:
				if it.ToolUseID == "" {
					return out, TurnResumeBadBoundary
				}
				if _, duplicate := results[it.ToolUseID]; duplicate {
					return out, TurnResumeBadBoundary
				}
				results[it.ToolUseID] = it
				if use, ok := uses[it.ToolUseID]; systemTurn && ok {
					if name, _ := supervisionToolCall(use); silentSupervisionFinish(name, it) || offset+1 == reactionFinish {
						silentFinish = true
					}
				}
			}
			out.lastSeq, out.lastItemID = it.Seq, it.ID
			if isFinalResumeAnswer(it) {
				ownerAnswered, answerEnded, out.failedAfterAnswer = true, false, false
			}
		case phaseContinuation:
			// The automatic continuation is an ordinary fully-tooled turn (the
			// owner asked to keep every tool available), so tool calls after the
			// checkpoint are expected rather than a fence bypass.
			if clearsResumeAnswer(it) {
				continuationAnswered = false
				out.continuationEnded = false
			}
			if it.Kind == "turn_duration" || it.Kind == proto.KindNotice && it.IsError {
				out.continuationEnded = true
			}
			switch it.Kind {
			case proto.KindToolUse:
				if it.ToolUseID != "" {
					contUses[it.ToolUseID] = it
				}
			case proto.KindToolResult:
				if use, ok := contUses[it.ToolUseID]; systemTurn && ok {
					if name, _ := supervisionToolCall(use); silentSupervisionFinish(name, it) || offset+1 == reactionFinish {
						silentFinish = true
					}
				}
			}
			if isFinalResumeAnswer(it) {
				continuationAnswered = true
			}
		}
	}
	if ownerAnswered || continuationAnswered || silentFinish {
		out.hasFinalAnswer = true
		return out, TurnResumeAlreadyAnswered
	}
	// Every call with a durable result is complete: --resume keeps its result in the history
	// and the continuation never re-executes it. Tool names are not an eligibility gate.
	var dangling []TurnResumeDanglingCall
	for id, use := range uses {
		result, ok := results[id]
		if !ok || result.Seq < use.Seq || unknownToolOutcome(result) {
			dangling = append(dangling, TurnResumeDanglingCall{
				name:    canonicalAutoResumeToolName(use.ToolName),
				summary: summarizeToolInput(use.ToolInput),
			})
		}
	}
	sort.Slice(dangling, func(i, j int) bool {
		if dangling[i].name != dangling[j].name {
			return dangling[i].name < dangling[j].name
		}
		return dangling[i].summary < dangling[j].summary
	})
	out.toolCalls = len(uses)
	out.dangling = dangling
	return out, TurnResumeEligible
}

// isTurnFailure: it is the error a turn broke off with.
func isTurnFailure(it proto.Item) bool {
	return (it.Role == "assistant" || it.Role == "system") && (it.Kind == proto.KindText || it.Kind == proto.KindNotice) &&
		(it.IsError || assistantwire.CutOff(it.Text))
}

// failureBeforeInput is the error a turn ended with before an input it had absorbed was recorded: the last thing the
// turn did in before, and no older than the input, sent at.
func failureBeforeInput(before []proto.Item, at time.Time) string {
	for _, it := range slices.Backward(before) {
		switch {
		case it.Role == "user" && it.ToolUseID == "" && it.Queued, it.Kind == "turn_duration":
			continue // other messages that joined the turn, and its end mark
		case !isTurnFailure(it) || at.IsZero() || it.TS.Before(at):
			return ""
		}
		return failureText(it)
	}
	return ""
}

// Results a runtime writes for a call it cut off, as seen in its transcripts. They say how the
// call ended, not what it did.
const (
	claudeCutOff       = "This command was cut off: it was killed while Claude Code was shutting down"
	claudeSessionEnded = "[Tool call interrupted: the session ended before this call's result was recorded"
	codexAborted       = "aborted by user after "
)

// unknownToolOutcome reports that a recorded result does not tell what the call did: it was
// stopped, still running, or ended by a signal.
func unknownToolOutcome(result proto.Item) bool {
	lead := strings.TrimLeft(result.Text, " \t\r\n")
	if strings.HasPrefix(lead, codexAborted) {
		return true
	}
	if result.IsError && (strings.HasPrefix(lead, claudeSessionEnded) || strings.HasPrefix(lead, claudeInterrupted) ||
		strings.Contains(result.Text, claudeCutOff)) {
		return true
	}
	o := result.Outcome
	if o == nil {
		return false
	}
	switch o.Status {
	case proto.OutcomeInterrupted, proto.OutcomeTimedOut, proto.OutcomeBackground:
		return true
	}
	if o.ExitCode != nil {
		switch *o.ExitCode {
		case 130, 137, 143: // ended by SIGINT, SIGKILL or SIGTERM
			return true
		}
	}
	return result.IsError && strings.Contains(o.Tail, claudeCutOff)
}

// AnsweredSince reports whether the transcript ends its work after since with a finished
// answer in a turn that Persona did not open itself. It needs no identified input.
func AnsweredSince(items []proto.Item, since time.Time) bool {
	automated, answered := false, false
	for _, it := range items {
		if it.Role == "user" && it.ToolUseID == "" && it.Kind == proto.KindText {
			automated = it.From != "" || it.Injected != nil || prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil
			continue
		}
		switch {
		case automated:
		case clearsResumeAnswer(it):
			answered = false
		case isFinalResumeAnswer(it) && it.TS.After(since):
			answered = true
		}
	}
	return answered
}

func isTurnActivity(it proto.Item) bool {
	switch it.Kind {
	case proto.KindToolUse:
		return true
	case proto.KindToolResult:
		return !unknownToolOutcome(it)
	case proto.KindThinking, proto.KindText:
		return it.Role == "assistant" && !it.IsError && !assistantwire.CutOff(it.Text) &&
			!ReplyPlaceholder(strings.TrimSpace(it.Text))
	default:
		return false
	}
}

func clearsResumeAnswer(it proto.Item) bool {
	return it.Kind == proto.KindToolUse || it.Kind == proto.KindToolResult ||
		it.Role == "assistant" && (it.Kind == proto.KindThinking || it.Kind == proto.KindText &&
			(it.IsError || it.Narration || it.ModelRefusal != nil || it.CodexHeartbeatQuiet || assistantwire.CutOff(it.Text) ||
				it.FullSize == 0 && strings.TrimSpace(it.Text) != "" && isPlaceholderText(it.Text)))
}

func isSameOwnerPromptPart(owner, it proto.Item) bool {
	if it.Queued != owner.Queued || it.Withdrawn || it.Wake || it.From != "" || it.Injected != nil ||
		prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
		return false
	}
	if owner.ClientMsgID != "" && it.ClientMsgID != owner.ClientMsgID &&
		!(it.Kind == proto.KindImage && it.ClientMsgID == "") {
		return false
	}
	pp, cp := settledInputPrefix(owner.ID), settledInputPrefix(it.ID)
	if pp != "" && cp != "" && pp != cp {
		return false
	}
	if owner.Seq > 0 || it.Seq > 0 {
		return it.Seq > 0 && it.Seq == owner.Seq
	}
	return pp != "" && pp == cp && it.ID != owner.ID
}

func isFinalResumeAnswer(it proto.Item) bool {
	if it.Role != "assistant" || it.Kind != proto.KindText || it.Narration ||
		it.IsError || it.ModelRefusal != nil || it.CodexHeartbeatQuiet || assistantwire.CutOff(it.Text) {
		return false
	}
	if it.FullSize > 0 {
		return true
	}
	return strings.TrimSpace(it.Text) != "" && !isPlaceholderText(it.Text)
}

func summarizeToolInput(raw json.RawMessage) string {
	compact := strings.TrimSpace(string(raw))
	if compact == "" || compact == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err == nil {
		if b, err := json.Marshal(v); err == nil {
			compact = string(b)
		}
	}
	compact = strings.Join(strings.Fields(compact), " ")
	r := []rune(compact)
	if len(r) > danglingToolSummaryCap {
		return string(r[:danglingToolSummaryCap]) + "…"
	}
	return compact
}

func canonicalAutoResumeToolName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndex(name, "__"); i >= 0 && strings.HasPrefix(name, "mcp__") {
		// The server may be renamed by configuration; the tool suffix remains the same.
		if strings.Contains(name, "persona") {
			return "mcp__persona__" + name[i+2:]
		}
	}
	return name
}

func isPlaceholderText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed == "" || trimmed == "..." || trimmed == "…" || ReplyPlaceholder(trimmed)
}

func matchesTurnTextHash(text string, wantHash []byte) bool {
	digest := sha256.Sum256([]byte(text))
	if string(digest[:]) == string(wantHash) {
		return true
	}
	// The first message after an engine switch follows a handoff the hash does not cover.
	trimmed := strings.TrimSpace(StripAutomaticPromptContext(text))
	if trimmed == text {
		return false
	}
	digest = sha256.Sum256([]byte(trimmed))
	return string(digest[:]) == string(wantHash)
}

func isNonResumableTurnCommand(text string) bool {
	if _, end := compat.FindLeadingContextBlocks(text); end > 0 {
		text = text[end:]
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") {
		return false
	}
	cmd := strings.Fields(trimmed)[0]
	switch strings.ToLower(cmd) {
	case "/compact", "/clear", "/exit", "/quit":
		return true
	default:
		return false
	}
}

func isPlainHumanFollowup(it proto.Item) bool {
	if it.Queued || it.Withdrawn || it.Wake || it.From != "" || it.Injected != nil ||
		prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
		return false
	}
	if it.Kind == proto.KindImage {
		return true
	}
	return strings.TrimSpace(compat.StripSnapshotBlocks(it.Text)) != ""
}
