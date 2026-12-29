package main

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

type compatCardActionRequest struct {
	CardID         string `json:"card_id"`
	ConversationID string `json:"conversation_id"`
	Action         string `json:"action"`
	Version        int64  `json:"version"`
	ClientMsgID    string `json:"client_msg_id"`
	Declared       bool   `json:"declared"`
	Locale         string `json:"locale"`
}

type compatReceipt struct {
	CommandID     string   `json:"command_id"`
	DraftID       string   `json:"draft_id"`
	Action        string   `json:"action"`
	CardID        string   `json:"card_id"`
	CardVersion   int64    `json:"card_version"`
	DraftRevision int64    `json:"draft_revision"`
	WorkoutID     string   `json:"workout_id,omitempty"`
	PlanID        string   `json:"plan_id,omitempty"`
	SetIDs        []string `json:"set_ids,omitempty"`
	At            string   `json:"at"`
}

type compatCardActionResponse struct {
	OK        bool           `json:"ok"`
	Outcome   string         `json:"outcome"`
	Action    string         `json:"action,omitempty"`
	CommandID string         `json:"command_id,omitempty"`
	At        string         `json:"at,omitempty"`
	Version   int64          `json:"version,omitempty"`
	Receipt   *compatReceipt `json:"receipt,omitempty"`
	View      *wire.View     `json:"view,omitempty"`
}

// compatCardsAction settles one strength card bundle. The plugin performs the
// durable draft settlement and returns the full projected view; the Manager
// owns the Assistant View CAS update. No generic outbox or model turn is started
// here.
func (svc *service) compatCardsAction(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req compatCardActionRequest
	if err := compatDecodeJSON(r, w, 1<<20, &req, true, true); err != nil {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	if l := matchLocale(req.Locale); l != "" {
		lang = l
	}
	st := svc.currentStrength()
	if st == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	action := strength.CardAction{
		CardID:         strength.CardID(req.CardID),
		ConversationID: req.ConversationID,
		CommandID:      strength.CommandID(req.ClientMsgID),
		Action:         strength.SettlementAction(req.Action),
		Version:        req.Version,
		Declared:       req.Declared,
		Lang:           lang,
	}
	result, err := st.HandleCardAction(r.Context(), action)
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	if result.Applied {
		svc.invalidateHome()
	}

	// Re-read the authoritative view after settlement. Receipt-first lookup
	// inside HandleCardAction already made a lost-response replay idempotent.
	var view *wire.View
	var receiptDTO *compatReceipt
	if result.Receipt != nil {
		receipt := result.Receipt
		setIDs := make([]string, 0, len(receipt.SetIDs))
		for _, id := range receipt.SetIDs {
			setIDs = append(setIDs, string(id))
		}
		receiptDTO = &compatReceipt{
			CommandID: string(receipt.CommandID), DraftID: string(receipt.DraftID),
			Action: string(receipt.Action), CardID: string(receipt.CardID),
			CardVersion: receipt.CardVersion, DraftRevision: receipt.DraftRevision,
			WorkoutID: string(receipt.WorkoutID), PlanID: string(receipt.PlanID),
			SetIDs: setIDs, At: receipt.At.UTC().Format(time.RFC3339),
		}
		if _, projected, viewErr := st.CardSettlementView(r.Context(), receipt.CardID, lang); viewErr == nil {
			view = projected
		}
	}
	if view == nil && req.CardID != "" {
		if _, projected, viewErr := st.CardSettlementView(r.Context(), strength.CardID(req.CardID), lang); viewErr == nil {
			view = projected
		}
	}

	outcome := result.Outcome
	if outcome == strength.CardOutcomeInvalid {
		outcome = strength.CardOutcomeInvalidDraft
	}
	compatWriteJSON(w, http.StatusOK, compatCardActionResponse{
		OK:        true,
		Outcome:   outcome,
		Action:    string(result.Action),
		CommandID: string(result.CommandID),
		At:        result.At.UTC().Format(time.RFC3339),
		Version:   result.Version,
		Receipt:   receiptDTO,
		View:      view,
	})
}
