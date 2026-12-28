package startfailure

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// remedyReasonMax bounds a reason the assistant gives, as an answered card's text is bounded.
const remedyReasonMax = 300

// RemedyReason is the assistant's reason for a remedy step: required, at most remedyReasonMax characters.
func RemedyReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", errors.New("reason is required: why, in the user's language")
	}
	if utf8.RuneCountInString(reason) > remedyReasonMax {
		return "", fmt.Errorf("reason is at most %d characters", remedyReasonMax)
	}
	return reason, nil
}

// KeptTab is the tab a start refused with code and args stopped in, for someone to look at or answer, and until when
// its computer keeps it; "" when there is none, or no longer. A retry starts there (the node claims it,
// node/startremedy.go) rather than in a new tab that would stop on the same shell question (#10365). Its question still
// there, the node refuses at once and keeps the tab.
func KeptTab(code string, args map[string]string, now time.Time) (string, time.Time) {
	if code != proto.CodeShellWaiting && code != proto.CodeAgentStartStalled {
		return "", time.Time{}
	}
	until, err := time.Parse(time.RFC3339, args["kept_until"])
	if err != nil || !now.Before(until) {
		return "", time.Time{}
	}
	return args["pane"], until
}

// Withdrawal validates the originating conversation's plan reference and audit reason.
func Withdrawal(args json.RawMessage) (string, string, error) {
	var a struct {
		PlanID string `json:"plan_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", "", err
	}
	id := strings.TrimSpace(a.PlanID)
	if id == "" {
		return "", "", errors.New("plan_id is required: the plan's id, as task_plan's answer or the snapshot's plans waiting to start give it")
	}
	reason, err := RemedyReason(a.Reason)
	return id, reason, err
}
