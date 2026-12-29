package cardanswer

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrInvalidQuestionCancel means an unsupported or mixed cancellation.
var ErrInvalidQuestionCancel = errors.New("cancellation requires a supported question and no answer or other action")

// EndedBy is who or what ended a card, as far as its history's status and the answer kept on it tell: someone who
// answered for the user (AnsweredBy), a kept "Always allow", its time running out, its asker going away, or a newer
// card. "" when they do not tell (an answer whose route does not say it came from a device).
func EndedBy(status string, r *proto.Resolution) string {
	if r != nil {
		switch {
		case r.AnsweredBy != "":
			return r.AnsweredBy
		case r.Remembered:
			return db.EndedByRemembered
		case r.Dismiss && (r.Reason == proto.DismissedCleared || r.Reason == proto.DismissedUnreadable || r.Reason == "replaced"):
			return db.EndedByCleared
		case r.Dismiss && r.Reason == proto.DismissedWithdrawn:
			return db.EndedByWithdrawn
		case r.Dismiss && r.Reason == proto.DismissedExpired:
			return db.EndedByExpired
		}
	}
	return endedByStatus(status)
}

// endedByStatus is who or what ended a card nobody answered, by its history's status: its time ran out (expired), or
// its asker went away (cancelled). "" for any other status.
func endedByStatus(status string) string {
	switch status {
	case "expired":
		return db.EndedByExpired
	case "cancelled":
		return db.EndedByWithdrawn
	}
	return ""
}

// EndStatus is how an answer ends its card in the history.
func EndStatus(r proto.Resolution) string {
	switch {
	case r.Cancel:
		return "cancelled"
	case r.Dismiss:
		return "dismissed"
	}
	return "resolved"
}

// Why an answer does not settle its card.
var (
	ErrNotPending         = errors.New("no longer pending")
	ErrMissingField       = errors.New("a required interaction field is missing")
	ErrHandedToOwner      = errors.New("this interaction was handed to the user")
	ErrInvalidElicitation = errors.New("elicitation requires action accept, decline or cancel")
)

// DeclaredValues are the values of the fields ix declares; any other key is dropped as the answer comes in: nothing
// reads one, and the history and everyone told of the answer would get it as typed.
func DeclaredValues(ix proto.Interaction, values map[string]string) map[string]string {
	if len(values) == 0 {
		return values
	}
	var out map[string]string
	for _, f := range ix.Fields {
		if v, ok := values[f.Key]; ok {
			if out == nil {
				out = map[string]string{}
			}
			out[f.Key] = v
		}
	}
	return out
}

var ErrMissingAllow = errors.New("permission resolution requires allow")
var ErrMissingApprove = errors.New("plan resolution requires approve")
var ErrInvalidEditedAnswer = errors.New("edited_text requires an editable permission card and a plain allow")
var ErrInvalidSenderSelection = errors.New("selected_sender is invalid or unavailable for this card")

// EditedAnswerAllowed rejects an edit before its card or channel owner action is consumed. The node still has to
// prove that the rewritten command has the same tool, gate, method, path and query; this checks only the answer envelope.
func EditedAnswerAllowed(ix proto.Interaction, r proto.Resolution, maxMessageBytes int) bool {
	if r.EditedText == "" {
		return true
	}
	if ix.Kind != proto.IxPermission || ix.EditableText == "" || len(ix.Fields) != 0 ||
		!utf8.ValidString(r.EditedText) || strings.TrimSpace(r.EditedText) == "" ||
		!r.PlainAllowWithEditedText() {
		return false
	}
	if r.SelectedSender != "" && len(ix.SenderOptions) == 0 {
		return false
	}
	if ix.ToolName == "message_send" && maxMessageBytes > 0 && len(r.EditedText) > maxMessageBytes {
		return false
	}
	return true
}

// ValidateSenderSelection enforces the strict SenderOptions whitelist before a card or channel owner action is consumed.
func ValidateSenderSelection(ix proto.Interaction, r proto.Resolution) error {
	if len(ix.SenderOptions) == 0 {
		if r.SelectedSender != "" {
			return ErrInvalidSenderSelection
		}
		return nil
	}
	if r.Dismiss || r.Cancel || r.Allow == nil || !*r.Allow {
		if r.SelectedSender != "" {
			return ErrInvalidSenderSelection
		}
		return nil
	}
	if r.Always || r.AlwaysAllow != nil || r.Remembered {
		return ErrInvalidSenderSelection
	}
	key := r.SelectedSender
	if key == "" {
		key = ix.DefaultSender
	}
	if key == "" {
		return ErrInvalidSenderSelection
	}
	for _, opt := range ix.SenderOptions {
		if opt.Key == key {
			if opt.Disabled {
				return ErrInvalidSenderSelection
			}
			return nil
		}
	}
	return ErrInvalidSenderSelection
}

// ValidateDecision requires the fields declared by the card and accepts only an isolated supported cancellation.
func ValidateDecision(ix proto.Interaction, r proto.Resolution) error {
	if r.Cancel && (!ix.CanCancel || ix.Kind != proto.IxQuestion || !r.IsQuestionCancel()) {
		return ErrInvalidQuestionCancel
	}
	if r.Dismiss {
		return nil
	}
	switch {
	case ix.Kind == proto.IxPermission && r.Allow == nil:
		return ErrMissingAllow
	case ix.Kind == proto.IxPlan && r.Approve == nil:
		return ErrMissingApprove
	}
	return nil
}
