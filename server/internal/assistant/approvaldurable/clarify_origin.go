// Persona: layer application

package approvaldurable

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type clarificationOriginState struct {
	Channel   string
	ChatID    string
	MessageID string
}

// ClarificationOrigin is the verified card callback's return destination. It
// contains no form values; only the question text travels with the owner turn.
type ClarificationOrigin = clarificationOriginState

// ClarificationOriginKey joins the destination coordinates for dedupe.
func ClarificationOriginKey(origin *ClarificationOrigin) string {
	if origin == nil {
		return ""
	}
	return origin.Channel + "\x00" + origin.ChatID + "\x00" + origin.MessageID
}

// ValidateClarifyQuestion applies the shared clarification question bound.
func ValidateClarifyQuestion(text string) error {
	return cardpolicy.ValidateClarifyQuestion(text)
}

// DraftAgeNotice renders the drafted-age notice for a card created at createdAt.
func DraftAgeNotice(lang i18n.Lang, createdAt, now time.Time) string {
	return cardpolicy.DraftAgeNotice(lang, createdAt, now)
}

// ApplyStalenessNotice projects the drafted-age notice onto an interaction.
func ApplyStalenessNotice(ix proto.Interaction, lang i18n.Lang, now time.Time) proto.Interaction {
	return cardpolicy.ApplyStalenessNotice(ix, lang, now)
}
