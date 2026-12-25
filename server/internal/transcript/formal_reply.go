package transcript

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A formal reply is the assistant's final written answer of a round: words for the owner, whoever started the round
// (#38608). A round that has one stays on the main timeline unless the model closed it with a successful
// supervision_finish(visibility="silent") or ended a scheduled run with schedule_run_quiet.

// isFormalReplyText reports finished assistant prose: no progress narration, heartbeat, runtime placeholder or cut-off
// error text.
func isFormalReplyText(it proto.Item) bool {
	return it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration && !it.CodexHeartbeatQuiet && !it.IsError &&
		it.ModelRefusal == nil && strings.TrimSpace(it.Text) != "" &&
		(it.FullSize > 0 || !ReplyPlaceholder(it.Text)) && !assistantwire.CutOff(it.Text)
}

// lastFormalReply is the index of the round's closing formal reply, or -1. Runtimes that do not mark narration write
// plain progress text before their next tool, so a later work call displaces the text before it. The calls that only
// close a round (supervision_finish, schedule_run_quiet) displace nothing: a refused finish leaves the answer standing.
func lastFormalReply(round []proto.Item) int {
	reply := -1
	for i, it := range round {
		switch {
		case isFormalReplyText(it):
			reply = i
		case it.Kind == proto.KindFold:
			reply = -1
		case it.Kind == proto.KindToolUse:
			if name, _ := PersonaToolCall(it); name != "supervision_finish" && name != "schedule_run_quiet" && name != "message_react" {
				reply = -1
			}
		}
	}
	return reply
}

// silentFinishRecorded returns the index of the last receipt that recorded a silent finish, or -1. A no-op or
// downgraded receipt recorded no silent disposition, and a failed one never does.
func silentFinishRecorded(round []proto.Item) int {
	if reactionWakeID(round) != "" {
		return silentReactionIndex(round)
	}
	uses := pairedToolUses(round)
	for i, it := range slices.Backward(round) {
		if it.Kind != proto.KindToolResult || it.ToolUseID == "" {
			continue
		}
		use, ok := uses[it.ToolUseID]
		if !ok {
			continue
		}
		if name, _ := supervisionToolCall(use); !silentSupervisionFinish(name, it) {
			continue
		}
		var receipt struct {
			Noop       bool `json:"noop"`
			Downgraded bool `json:"downgraded"`
		}
		if json.Unmarshal([]byte(StripToolResultTimestampHeaders(it.Text)), &receipt) == nil && !receipt.Noop && !receipt.Downgraded {
			return i
		}
	}
	return -1
}

// visibleFormalReply is lastFormalReply for a round that did not explicitly close quietly, else -1.
func visibleFormalReply(round []proto.Item) int {
	reply := lastFormalReply(round)
	if reply < 0 || silentFinishRecorded(round) >= 0 || quietScheduledRunInTurn(round) {
		return -1
	}
	return reply
}

// isAutomatedRoundInput reports a wake or an input Persona wrote (a system notice, a supervision message, a relay)
// rather than the owner's own words.
func isAutomatedRoundInput(it proto.Item) bool {
	if it.Wake {
		return true
	}
	return isUserInputRow(it) && !isQueuedOwnerInput(it)
}

func isUserInputRow(it proto.Item) bool {
	return it.Role == "user" && it.ToolUseID == "" && it.Task == nil && (it.Kind == proto.KindText || it.Kind == proto.KindImage)
}

// continuesOwnerTurn reports that the automated input at items[i] arrived while the owner's turn opened at
// items[start] was still running: the turn has called tools, has no closing record and no final answer yet. The turn
// goes on after the input, and the answer that follows is the owner's. A stretch that explicitly closes quietly (a silent
// finish, or schedule_run_quiet) and writes nothing after it is a round of its own.
func continuesOwnerTurn(items []proto.Item, start, i int) bool {
	if !isAutomatedRoundInput(items[i]) || isAutomatedRoundInput(items[start]) {
		return false
	}
	turn := items[start:i]
	worked := false
	for _, it := range turn {
		if it.Kind == proto.KindToolUse {
			worked = true
		}
		if it.Compact != nil || it.Kind == proto.KindRecap || it.Kind == proto.KindFold || terminalInterruptOrAPIError(it) || it.ModelRefusal != nil ||
			it.Kind == "turn_duration" && (it.TurnDuration == nil || supervisionRoundMatchesUserItemID(turn, it.TurnDuration.UserItemID)) {
			return false
		}
	}
	if !worked || lastFormalReply(turn) >= 0 {
		return false
	}
	end := i + 1
	for end < len(items) && !isBackgroundRoundStart(items[end]) {
		end++
	}
	stretch := items[i:end]
	closed := max(silentFinishRecorded(stretch), quietRunRecorded(stretch))
	return closed < 0 || lastFormalReply(stretch) > closed
}

// quietRunRecorded returns the index of the last schedule_run_quiet call of a stretch that ended quietly, or -1.
func quietRunRecorded(round []proto.Item) int {
	if !quietScheduledRunInTurn(round) {
		return -1
	}
	for i, it := range slices.Backward(round) {
		if name, _ := PersonaToolCall(it); it.Kind == proto.KindToolUse && name == "schedule_run_quiet" {
			return i
		}
	}
	return -1
}

// FormalReplies returns the indexes of the replies an app that still folds every automated round on its own (iOS
// 1.0.1, #38608) must be told to keep. Such an app splits at every automated input, also at one taken in while the
// owner's turn ran, so each of those stretches is judged by itself. The page's last stretch counts only when settled:
// while its turn runs, its latest words may still be progress text of a round that ends silently.
func FormalReplies(items []proto.Item, settled bool) []int {
	var starts []int
	for i, it := range items {
		if it.Wake || isUserInputRow(it) || it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			starts = append(starts, i)
		}
	}
	var replies []int
	ownerTurn := -1 // the opening of the owner's turn an automated stretch may continue
	for k, start := range starts {
		end := len(items)
		if k+1 < len(starts) {
			end = starts[k+1]
		}
		if items[start].Kind == proto.KindFold {
			ownerTurn = -1 // a folded round is over, and what follows it is no owner's turn
			continue
		}
		if !isAutomatedRoundInput(items[start]) {
			ownerTurn = start
			continue
		}
		stretch := items[start:end]
		reply := visibleFormalReply(stretch)
		if ownerTurn >= 0 && continuesOwnerTurn(items, ownerTurn, start) {
			reply = lastFormalReply(stretch)
		} else if !items[start].Queued {
			ownerTurn = -1
		}
		if reply >= 0 && (settled || end < len(items) || supervisionRoundClosed(stretch)) {
			replies = append(replies, start+reply)
		}
	}
	return replies
}

// MarkFormalReplies returns items with supervision_user set on every reply FormalReplies names: the field older apps
// already keep a round open for. It is a display projection for a page or a push on its way to an app. Never store it
// or feed it to the attention, badge or notification paths, where the field means an explicit promotion.
func MarkFormalReplies(items []proto.Item, settled bool) []proto.Item {
	out := items
	for _, i := range FormalReplies(items, settled) {
		if items[i].SupervisionUser {
			continue
		}
		if &out[0] == &items[0] {
			out = slices.Clone(items)
		}
		out[i].SupervisionUser = true
	}
	return out
}

// LastRoundStart is the index where the page's last round opens, or len(items) without one.
func LastRoundStart(items []proto.Item) int {
	rounds := partitionBackgroundRounds(items)
	if last := rounds[len(rounds)-1]; last.start < len(items) && isBackgroundRoundStart(items[last.start]) {
		return last.start
	}
	return len(items)
}

// ReplyTurnModels links dedicated requests to their own assistant items before folding.
// An input steered into ongoing owner work does not start a new model request.
func ReplyTurnModels(items []proto.Item) map[string]string {
	var models map[string]string
	start := -1
	model := ""
	for i := range items {
		it := &items[i]
		if it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			start, model = -1, ""
			continue
		}
		if (it.Role == "user" || it.Wake) && isBackgroundRoundStart(*it) {
			model = ""
			if src := prompts.ItemSource(*it); src != nil && src.Kind == proto.SourceSupervision && src.TurnModel != "" {
				if start >= 0 && continuesOwnerTurn(items, start, i) {
					continue
				}
				model = src.TurnModel
			}
			start = i
		}
		if model != "" && it.Role == "assistant" && it.Model != "" && it.ID != "" {
			if models == nil {
				models = make(map[string]string)
			}
			models[it.ID] = model
		}
	}
	return models
}
