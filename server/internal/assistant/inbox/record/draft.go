package record

import (
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SameDraftBasis reports whether what a draft is checked against still is what was: the source, its text and its facts.
func (it *InboxItem) SameDraftBasis(was *InboxItem) bool {
	return it.Source == was.Source && it.Title == was.Title && it.Preview == was.Preview && it.Context == was.Context && reflect.DeepEqual(it.Connector, was.Connector)
}

// HandDraft keeps a draft handed to the composer: a "Send" of it is the model's in the ledger of sent messages (#28305).
func (it *InboxItem) HandDraft(text string, card proto.ToneCardRef) {
	it.HandedDrafts, it.HandedCards = outboundvoice.HandDraftWith(it.HandedDrafts, it.HandedCards, text, card)
}

// BindDraft makes g the item's next suggestion: its version, what it answers and who owns it.
func (it *InboxItem) BindDraft(g *InboxSuggestion, now time.Time) {
	last := it.SuggestSeq
	if LegacySuggestion(it) != nil {
		last = max(last, 1)
	}
	g.Version, g.At, g.SourceOf = last+1, now, SuggestionReplyTarget(it)
	if !g.Handback {
		g.MailTarget = MailTargetOf(it.Mail)
	}
	if it.Agent != nil {
		g.Owner = &assistantwire.SessionRef{MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}
	}
}

// TakeDraft puts g on the item for the user to confirm.
func (it *InboxItem) TakeDraft(g *InboxSuggestion, now time.Time) {
	if it.Agent == nil {
		it.Agent = &InboxAgent{State: AgentSkipped}
	}
	it.SuggestSeq, it.Suggestion = g.Version, g
	it.Agent.Wake, it.Agent.Back = false, ""
	it.SetHandling(HandlingDone, "", now)
}
