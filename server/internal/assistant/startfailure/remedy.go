package startfailure

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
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
	if args["reason"] == "hooks_review" || code != proto.CodeShellWaiting && code != proto.CodeAgentStartStalled {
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

// ReviewerCanRetry excludes owner-only prompts and failures requiring a different
// launch. The independent reviewer may retry a transient failure with the same binding.
func ReviewerCanRetry(code string, args map[string]string) bool {
	if args["reason"] == "hooks_review" || code == "cancelled" {
		return false
	}
	// Fail closed on unclassified refusals. A different model or configuration
	// requires an owner action even when the task has retry attempts left.
	return code == "temporarily_unavailable" || codedFact(code, args["where"], args["kind"]).kind.persistence == Transient()
}

// OwnerNotice names the task and deadline without copying terminal output into the feed.
func OwnerNotice(lang i18n.Lang, title string, until time.Time) string {
	return i18n.T(lang, "assistant-tasks.start_owner_terminal", i18n.Args{"title": title, "until": until.Format("15:04:05")})
}

// ReadRetry validates a tool call before any access to the kept terminal or task.
func ReadRetry(raw json.RawMessage) (id, reason, launcher, model string, err error) {
	var a struct {
		TodoID   string `json:"todo_id"`
		Reason   string `json:"reason"`
		Launcher string `json:"launcher"`
		Model    string `json:"model"`
	}
	if err = json.Unmarshal(raw, &a); err != nil {
		return
	}
	reason, err = RemedyReason(a.Reason)
	return strings.TrimSpace(a.TodoID), reason, strings.TrimSpace(a.Launcher), strings.TrimSpace(a.Model), err
}

// ReadKeys requires a reason and at least one key or text before the node sees any input.
func ReadKeys(raw json.RawMessage) (id, reason, text string, keys []string, err error) {
	var a struct {
		TodoID string   `json:"todo_id"`
		Text   string   `json:"text"`
		Keys   []string `json:"keys"`
		Reason string   `json:"reason"`
	}
	if err = json.Unmarshal(raw, &a); err != nil {
		return
	}
	reason, err = RemedyReason(a.Reason)
	if err == nil && a.Text == "" && len(a.Keys) == 0 {
		err = errors.New("give text, keys or both")
	}
	return strings.TrimSpace(a.TodoID), reason, a.Text, a.Keys, err
}

// RetryReceipt describes only a start request. The result arrives separately.
func RetryReceipt(inPane, launcher string, attempt, most int) string {
	where := "a new tab"
	if inPane != "" {
		where = "the same tab"
	}
	if launcher != "" {
		where += " with launcher " + launcher
	}
	return fmt.Sprintf("starting again in %s (retry %d of %d); how it ends comes as a supervision message", where, attempt, max(attempt, most))
}

// ReadScreen decodes the read-only inspection request, which may omit its reason.
func ReadScreen(raw json.RawMessage) (string, string, error) {
	var a struct {
		TodoID string `json:"todo_id"`
		Reason string `json:"reason"`
	}
	err := json.Unmarshal(raw, &a)
	return strings.TrimSpace(a.TodoID), strings.TrimSpace(a.Reason), err
}
