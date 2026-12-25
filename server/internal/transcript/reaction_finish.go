package transcript

import (
	"encoding/json/v2"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsSilentRoundReceipt checks only the paired tool and result. FoldWork must preserve
// these pairs even on a partial page. Hiding a turn also requires its opening input.
func IsSilentRoundReceipt(name string, result proto.Item) bool {
	return silentSupervisionFinish(name, result) || SilentReactionID(name, result) != ""
}

// SilentReactionID is the delivery the manager actually closed, never the id in
// tool arguments. A declined finish does not issue a disposition.
func SilentReactionID(name string, result proto.Item) string {
	if name != "message_react" || result.IsError || isIncompleteToolItem(result) {
		return ""
	}
	var receipt struct {
		Disposition string `json:"disposition"`
		ReactionID  string `json:"reaction_id"`
		Noop        bool   `json:"noop"`
		Downgraded  bool   `json:"downgraded"`
	}
	if json.Unmarshal([]byte(StripToolResultTimestampHeaders(result.Text)), &receipt) != nil || receipt.Disposition != "silent" || receipt.Noop || receipt.Downgraded {
		return ""
	}
	return strings.TrimSpace(receipt.ReactionID)
}

func reactionWakeID(round []proto.Item) string {
	if len(round) == 0 {
		return ""
	}
	return ReactionWakeID(round[0])
}

// ReactionWakeID reads only the authenticated source metadata, never a display marker.
func ReactionWakeID(input proto.Item) string {
	if !isUserInputRow(input) || input.Queued || input.From != "" {
		return ""
	}
	src := prompts.ItemSource(input)
	if src == nil || src.Kind != proto.SourceReaction || openingIsOwnerProtected(&input) {
		return ""
	}
	return string(src.ReactionID)
}

// A reaction wake cannot be silently closed by a receipt copied from another
// wake, by a result without a matching call, or after any owner intervention.
func silentReactionIndex(round []proto.Item) int {
	id := reactionWakeID(round)
	if id == "" || promotedSupervisionRound(round, pairedToolUses(round)) || silentSupervisionRoundHasToolError(round) {
		return -1
	}
	paired, ambiguous := PairedToolResults(round)
	var result *proto.Item
	for i, it := range round {
		if i > 0 && (it.Wake || isUserInputRow(it)) {
			return -1
		}
		if it.Kind != proto.KindToolUse {
			continue
		}
		name, _ := PersonaToolCall(it)
		if ambiguous[i] || paired[i] == nil || isApprovalToolName(name) || isIncompleteToolItem(it) || toolInputCarriesOwnerQuote(it) {
			return -1
		}
		if result != nil {
			return -1
		}
		if wake := SilentReactionID(name, *paired[i]); wake != "" {
			if id != wake {
				return -1
			}
			result = paired[i]
		}
	}
	if result == nil {
		return -1
	}
	index := -1
	for i, it := range round {
		if &round[i] == result {
			index = i
		}
		if it.ModelRefusal != nil || terminalInterruptOrAPIError(it) && (index < 0 || !silentFinishTailNoiseItem(it)) {
			return -1
		}
	}
	return index
}

// CompletedSilentRound requires both trusted provenance and a matching, successful
// finish. Owner-facing actions override both kinds of background completion.
func CompletedSilentRound(items []proto.Item) bool {
	return CompletedSilentSupervisionRound(items) || silentReactionIndex(items) >= 0
}

// LatestSilentReaction checks the latest input only, even when a page contains
// earlier completed reactions and a new request from the owner.
func LatestSilentReaction(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Wake || isUserInputRow(items[i]) {
			return silentReactionIndex(items[i:]) >= 0
		}
	}
	return false
}
