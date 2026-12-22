package inboxread

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var replayChatID = lazyre.New(`^oc_[A-Za-z0-9_-]+$`)
var replayMessageID = lazyre.New(`^om_[A-Za-z0-9_-]+$`)

// ValidateReplayArgs checks the replay window and the exact message IDs it may read.
func ValidateReplayArgs(chatID, start, end string, messageIDs []string) error {
	if !replayChatID.MatchString(chatID) {
		return fmt.Errorf("chat_id must be a Lark chat ID beginning with oc_")
	}
	startTime, startErr := time.Parse(time.RFC3339, start)
	endTime, endErr := time.Parse(time.RFC3339, end)
	if startErr != nil || endErr != nil || !endTime.After(startTime) || endTime.Sub(startTime) > time.Hour {
		return fmt.Errorf("start and end must be RFC3339 times spanning at most one hour")
	}
	if len(messageIDs) < 1 || len(messageIDs) > 10 {
		return fmt.Errorf("message_ids must contain 1-10 message IDs")
	}
	wanted := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		if !replayMessageID.MatchString(id) {
			return fmt.Errorf("message_ids must be Lark message IDs beginning with om_")
		}
		if _, exists := wanted[id]; exists {
			return fmt.Errorf("message_ids must be distinct")
		}
		wanted[id] = struct{}{}
	}
	return nil
}
