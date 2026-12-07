package assistantwire

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ForQuestionPreviewHub uses a conversation reply reminder on hubs that build input notifications from a pending card
// without guarding its visual evidence or body. The older hub cannot check whether the question behind a reply reminder
// still needs an answer, so check the manager's current occurrence before sending it.
// reminder words the reply reminder in hello's locale (i18n.PrivateCardReminder): a contract does not localize.
func (n Notification) ForQuestionPreviewHub(hello Hello, now time.Time, pending func(string) (proto.Interaction, bool),
	reminder func(locale string) (title, body string)) (Notification, bool) {
	ix := n.Interaction
	if n.Kind != NotifyInput || ix == nil ||
		((hello.ContextViewPush || len(ix.ContextView) == 0) && (hello.QuestionBodyPush || !ix.HasQuestionBody())) {
		return n, true
	}
	current, ok := pending(ix.ID)
	if !ok || current.MachineID != ix.MachineID || current.SessionID != ix.SessionID ||
		!current.CreatedAt.Equal(ix.CreatedAt) || (!current.ExpiresAt.IsZero() && !now.Before(current.ExpiresAt)) {
		return Notification{}, false
	}
	n.Kind, n.Interaction, n.LinkCovered = NotifyReply, nil, false
	if strings.TrimSpace(n.RelatedKey) == "" {
		n.RelatedKey = "ix:" + ix.ID
	}
	n.Title, n.Body = reminder(hello.Locale)
	return n, true
}
