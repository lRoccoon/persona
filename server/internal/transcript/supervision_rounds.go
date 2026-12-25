package transcript

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// SupervisionRoundVisibility is one input round's user-visibility disposition.
// Silent is true only for a supervision round with a successful, paired silent
// supervision_finish and no explicit user promotion. End is display metadata for
// seen_at comparison; it never participates in the classification.
type SupervisionRoundVisibility struct {
	StartSeq int
	End      time.Time
	Silent   bool
	Closed   bool // the runtime closed this round; a trailing input, reply or tool call means still live
}

// SupervisionRoundVisibilities splits items at genuine input boundaries and
// applies the same paired tool/result rules as FoldWork. A partial prefix before
// the first input is ignored: a paged reader must fetch the preceding page
// rather than guessing which round it belongs to.
func SupervisionRoundVisibilities(items []proto.Item) []SupervisionRoundVisibility {
	rounds := supervisionRounds(items)
	out := make([]SupervisionRoundVisibility, 0, len(rounds))
	for _, round := range rounds {
		v := SupervisionRoundVisibility{StartSeq: round[0].Seq, Silent: CompletedSilentRound(round), Closed: supervisionRoundClosed(round)}
		for _, it := range round {
			if it.TS.After(v.End) {
				v.End = it.TS
			}
			if it.Fold != nil && it.Fold.Until.After(v.End) {
				v.End = it.Fold.Until
			}
		}
		out = append(out, v)
	}
	return out
}

func supervisionRounds(items []proto.Item) [][]proto.Item {
	var starts []int
	for i := range items {
		if !supervisionRoundInput(items, i) {
			continue
		}
		starts = append(starts, i)
	}
	rounds := make([][]proto.Item, 0, len(starts))
	for i, start := range starts {
		end := len(items)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		rounds = append(rounds, items[start:end])
	}
	return rounds
}

// AssistantReplyDelivery finds a visible final reply after the task result in an
// ordinary owner turn, or a reply to the task's exact result wake.
// Any open owner or supervision round in the same conversation can deliver an explicit result
// notice via reason or note because the committed notice itself names the task and
// carries its result, even when that round was woken by a sibling task or a digest
// without a turn ID.
func AssistantReplyDelivery(items []proto.Item, after time.Time, conversation string, turn proto.TaskResultTurnID) (messageID string, supervising bool) {
	rounds := supervisionRounds(items)
	for i, round := range slices.Backward(rounds) {
		opening := supervisionRoundOpeningInput(round)
		if len(opening) == 0 {
			continue
		}
		source := supervisionRoundSource(opening)
		inputTS := opening[0].TS
		wake, queued := false, false
		for _, it := range opening {
			wake = wake || it.Wake
			queued = queued || it.Queued
			if it.TS.After(inputTS) {
				inputTS = it.TS
			}
		}
		ordinary := !wake && (source == nil || source.Kind == proto.SourceConversation &&
			(source.ConversationID == "" || source.ConversationID == conversation))
		supervision := source != nil && source.Kind == proto.SourceSupervision && inputTS.After(after)
		if queued || !ordinary && !supervision || CompletedSilentRound(round) {
			continue
		}
		matches := ordinary || turn != "" && source.TaskResultTurnID == turn && source.ConversationID == conversation
		if !supervisionRoundClosed(round) {
			if i == len(rounds)-1 && (ordinary || source.ConversationID == "" || source.ConversationID == conversation) {
				supervising = true
			}
			continue
		}
		if matches {
			if id := finalAssistantReplyID(round[len(opening):], after); id != "" {
				return id, supervising
			}
		}
	}
	return "", supervising
}

func finalAssistantReplyID(afterOpening []proto.Item, after time.Time) string {
	for _, it := range slices.Backward(afterOpening) {
		switch {
		case it.IsError || it.ModelRefusal != nil || it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			return ""
		case it.Kind == proto.KindToolUse || it.Kind == proto.KindThinking || it.Kind == proto.KindFold:
			return "" // older runtimes also emit ordinary text before their next tool
		case it.Role == "assistant" && it.Kind == proto.KindText:
			if !it.TS.After(after) || it.Narration || it.CodexHeartbeatQuiet || strings.TrimSpace(it.Text) == "" ||
				it.FullSize == 0 && ReplyPlaceholder(it.Text) || assistantwire.CutOff(it.Text) {
				return ""
			}
			return it.ID
		}
	}
	return ""
}

// IsSupervisionRoundInput reports whether items[i] opens a supervision round.
func IsSupervisionRoundInput(items []proto.Item, i int) bool {
	return supervisionRoundInput(items, i)
}

func isSupervisionInputItem(it proto.Item) bool {
	if it.Role != "user" || it.ToolUseID != "" {
		return false
	}
	return it.Kind == proto.KindText || it.Kind == proto.KindImage || it.Wake
}

func sameSupervisionInputBase(prev, cur proto.Item) bool {
	if !isSupervisionInputItem(prev) || !isSupervisionInputItem(cur) ||
		prev.Queued != cur.Queued || prev.Wake != cur.Wake || prev.ClientMsgID != cur.ClientMsgID {
		return false
	}
	pp, cp := settledInputPrefix(prev.ID), settledInputPrefix(cur.ID)
	if pp != "" && cp != "" && pp != cp {
		return false
	}
	if cur.Seq > 0 || prev.Seq > 0 {
		return cur.Seq > 0 && cur.Seq == prev.Seq
	}
	return pp != "" && pp == cp && cur.ID != prev.ID
}

func sameSupervisionInputSource(groupSrc *proto.MessageSource, groupRelayID string, groupHasNonImage bool, cur proto.Item) bool {
	curRelayID := prompts.RelayMessageID(cur.Text)
	if groupRelayID != "" && curRelayID != "" {
		if groupRelayID != curRelayID {
			return false
		}
	} else if cur.ClientMsgID == "" {
		if groupRelayID != "" && cur.Kind != proto.KindImage {
			return false
		}
		if curRelayID != "" && groupHasNonImage {
			return false
		}
	}
	curSrc := prompts.ItemSource(cur)
	if groupSrc != nil && curSrc != nil {
		return *groupSrc == *curSrc
	}
	if cur.ClientMsgID != "" {
		return true
	}
	if groupSrc != nil {
		return cur.Kind == proto.KindImage
	}
	if curSrc != nil {
		return !groupHasNonImage
	}
	return true
}

// supervisionRoundOpeningEnd returns the exclusive end index of the opening input group
// starting at items[start], keeping distinct sends on a coalesced transcript line separate.
func supervisionRoundOpeningEnd(items []proto.Item, start int) int {
	if start < 0 || start >= len(items) || !isSupervisionInputItem(items[start]) {
		return start
	}
	groupSrc := prompts.ItemSource(items[start])
	groupRelayID := prompts.RelayMessageID(items[start].Text)
	groupHasNonImage := items[start].Kind != proto.KindImage
	end := start + 1
	for end < len(items) && sameSupervisionInputBase(items[end-1], items[end]) &&
		sameSupervisionInputSource(groupSrc, groupRelayID, groupHasNonImage, items[end]) {
		if groupSrc == nil {
			groupSrc = prompts.ItemSource(items[end])
		}
		if groupRelayID == "" {
			groupRelayID = prompts.RelayMessageID(items[end].Text)
		}
		if items[end].Kind != proto.KindImage {
			groupHasNonImage = true
		}
		end++
	}
	return end
}

func supervisionRoundInput(items []proto.Item, i int) bool {
	if i < 0 || i >= len(items) || !isSupervisionInputItem(items[i]) {
		return false
	}
	start := i
	for start > 0 && sameSupervisionInputBase(items[start-1], items[start]) {
		start--
	}
	for pos := start; pos < i; {
		next := supervisionRoundOpeningEnd(items, pos)
		if next <= pos {
			break
		}
		pos = next
		if pos == i {
			return true
		}
	}
	return start == i
}

// SupervisionRoundOpeningInput returns the opening user input group starting at items[i]
// when items[i] opens a supervision round, or nil otherwise.
func SupervisionRoundOpeningInput(items []proto.Item, i int) []proto.Item {
	if !supervisionRoundInput(items, i) {
		return nil
	}
	return items[i:supervisionRoundOpeningEnd(items, i)]
}

// SupervisionRoundRelayID returns the supervision relay ID for an opening input group
// when the group represents a non-queued, non-wake supervision round.
func SupervisionRoundRelayID(opening []proto.Item) (string, bool) {
	if len(opening) == 0 {
		return "", false
	}
	for _, it := range opening {
		if it.Queued || it.Wake {
			return "", false
		}
	}
	src := supervisionRoundSource(opening)
	if src == nil || src.Kind != proto.SourceSupervision {
		return "", false
	}
	for _, it := range opening {
		if id := prompts.RelayMessageID(it.Text); id != "" {
			return id, true
		}
	}
	return "", true
}

func supervisionRoundOpeningInput(round []proto.Item) []proto.Item {
	end := supervisionRoundOpeningEnd(round, 0)
	if end == 0 {
		return nil
	}
	return round[:end]
}

func supervisionRoundSource(opening []proto.Item) *proto.MessageSource {
	for _, it := range opening {
		if src := prompts.ItemSource(it); src != nil {
			return src
		}
	}
	return nil
}

func supervisionRoundMatchesUserItemID(opening []proto.Item, userItemID string) bool {
	if userItemID == "" {
		return true
	}
	for _, it := range opening {
		if it.ID == userItemID {
			return true
		}
	}
	return false
}

// supervisionRoundClosed follows the runtime's own end record, not a timestamp
// or a finished-looking tool receipt. Anything written after that record belongs
// to a later, still-open stretch of work.
func supervisionRoundClosed(round []proto.Item) bool {
	opening := supervisionRoundOpeningInput(round)
	for i := len(round) - 1; i >= 0; i-- {
		it := round[i]
		switch {
		case it.Kind == "turn_duration":
			if end := it.TurnDuration; end != nil && !supervisionRoundMatchesUserItemID(opening, end.UserItemID) {
				continue // a previous input can close after another one arrives
			}
			return true
		case it.Kind == proto.KindNotice && it.Text == InterruptedNotice:
			return true
		case it.Kind == proto.KindText, it.Kind == proto.KindToolUse, it.Kind == proto.KindToolResult, it.Kind == proto.KindThinking,
			it.Kind == proto.KindImage, it.Role == "user", it.Wake, it.Task != nil, it.Injected != nil:
			return false
		}
	}
	return false
}
