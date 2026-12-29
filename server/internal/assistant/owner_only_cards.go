package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

// Owner-only cards (#19438, #9063): extensions and scoped credentials may only decline/dismiss owner-only cards;
// other answers get 403 owner_only_card before claiming (cardbook.ErrOwnerOnly), and Always is stripped.

const ownerOnlyCardAudit = "owner_only_card_refused"

type ownerOnlyCard struct{ reason string }

func newOwnerOnlyCard(reason string) ownerOnlyCard { return ownerOnlyCard{reason: reason} }

func ownerOnlyApproval() ownerOnlyCard  { return newOwnerOnlyCard(ownercard.OnlyApproval) }
func (c ownerOnlyCard) ownerOnly() bool { return c.reason != "" }

func ownerOnlyCardOf(ix proto.Interaction) ownerOnlyCard {
	return newOwnerOnlyCard(ownercard.ClassifyOnly(ix, ownerSettingsCardID(ix.ID), extmgr.UIConfirmTool))
}

// extensionAnswerRefused says whether an extension's answer may not settle card ix, and why.
func extensionAnswerRefused(ix proto.Interaction, r proto.Resolution) ownerOnlyCard {
	return newOwnerOnlyCard(ownercard.ExtensionAnswerRefused(ix, r, ownerSettingsCardID(ix.ID), extmgr.UIConfirmTool))
}

// ownerOnlyReanswer is reanswerFor's refusal of an extension's changed answer to owner-only card ix.
type ownerOnlyReanswer struct {
	ix   proto.Interaction
	card ownerOnlyCard
}

func (e *ownerOnlyReanswer) Error() string { return cardbook.ErrOwnerOnly.Error() }

// refuseOwnerOnly answers a refused answer to card ix (403 owner_only_card, with the reason) and, for an extension's
// token, records it in that extension's audit log, from route (resolve, reanswer).
func (s *Service) refuseOwnerOnly(w http.ResponseWriter, r *http.Request, ix proto.Interaction, card ownerOnlyCard, route string) {
	s.auditOwnerOnly(r.Context(), r.Header.Get(ExtensionHeader), ix, card, route)
	body := apierr.CodeBody(w, http.StatusForbidden, proto.CodeOwnerOnlyCard, cardbook.ErrOwnerOnly)
	body["reason"] = card.reason
	apierr.WriteBody(w, http.StatusForbidden, body)
}

// ownerOnlyAuditDetail is what the audit keeps of a refusal: ids and the reason, never the answer.
type ownerOnlyAuditDetail struct {
	InteractionID string `json:"interaction_id"`
	MachineID     string `json:"machine_id,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
	Reason        string `json:"reason"`
	Route         string `json:"route"`
}

func (s *Service) auditOwnerOnly(ctx context.Context, extension string, ix proto.Interaction, card ownerOnlyCard, route string) {
	extension = strings.TrimSpace(extension)
	w, ok := s.store().(extensionAuditWriter)
	if extension == "" { // a scoped device credential: no extension's audit to keep it in
		s.logf("scoped credential: answer to owner-only card %s refused (%s)", ix.ID, card.reason)
		return
	}
	if !ok {
		s.logf("extension %s: answer to owner-only card %s refused (%s); not recorded in its audit", extension, ix.ID, card.reason)
		return
	}
	raw, err := json.Marshal(ownerOnlyAuditDetail{InteractionID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID,
		Reason: card.reason, Route: route})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := w.AddExtensionAudit(ctx, extension, ownerOnlyCardAudit, "extension:"+extension, raw); err != nil {
		s.logf("extension %s: answer to owner-only card %s refused (%s); not recorded in its audit: %v", extension, ix.ID, card.reason, err)
	}
}
