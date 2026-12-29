package strength

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// CardProjector updates an already existing assistant card after a draft
// changes or settles. Implementations must use CardID and Version for an
// optimistic in-place update. They must never create a conversation, create a
// replacement card in another conversation or start a new agent turn. An error
// is advisory: the settlement transaction has already committed.
type CardProjector interface {
	ProjectCard(context.Context, CardProjection) error
}

// CardProjectorFunc adapts a host projection function to CardProjector.
type CardProjectorFunc func(context.Context, CardProjection) error

// ProjectCard calls f.
func (f CardProjectorFunc) ProjectCard(ctx context.Context, projection CardProjection) error {
	return f(ctx, projection)
}

// CardProjection is the safe data given to the host card adapter.
type CardProjection struct {
	DraftID        DraftID
	CardID         CardID
	ConversationID string
	MachineID      string
	// Version is the card version checked by the settlement transaction.
	Version int64
	// Revision is the draft's new revision after settlement.
	Revision int64
	Status   DraftStatus
	Receipt  *Receipt
	View     *wire.View
}

// CardAction is a legacy button press on an existing card. CommandID is the
// old ClientMsgID: repeated clicks reuse it for idempotent settlement.
type CardAction struct {
	CardID         CardID
	ConversationID string
	CommandID      CommandID
	Action         SettlementAction
	Version        int64
	Declared       bool
	Lang           string
}

// Card action outcomes match the legacy contract: done, answered (already
// settled by another command), changed (stale card version), not_found and
// invalid. They are values, not transport errors.
const (
	CardOutcomeDone         = "done"
	CardOutcomeAnswered     = "answered"
	CardOutcomeChanged      = "changed"
	CardOutcomeNotFound     = "not_found"
	CardOutcomeInvalid      = "invalid"
	CardOutcomeInvalidDraft = "invalid_draft"
)

// CardActionResult is the re-read authoritative result returned to the card
// host. At and Version come from the receipt whenever one exists. Applied
// reports whether this call committed the settlement.
type CardActionResult struct {
	Outcome   string
	Action    SettlementAction
	CommandID CommandID
	At        time.Time
	Version   int64
	Receipt   *Receipt
	Applied   bool
}

// HandleCardAction accepts old card buttons. Settled drafts are answered from
// their receipt before any version check, so a repeated click after a lost
// response still returns the original result. Open drafts require both the
// card version and the projected draft revision to match.
func (s *Strength) HandleCardAction(ctx context.Context, action CardAction) (CardActionResult, error) {
	if s.store == nil {
		return CardActionResult{}, ErrUnavailable
	}
	if !action.Declared || !action.Action.Valid() || action.CommandID == "" || len(action.CommandID) > 256 ||
		!validRecordID(string(action.CardID), 128) || action.ConversationID == "" || action.Version <= 0 {
		return CardActionResult{Outcome: CardOutcomeInvalid}, nil
	}
	draft, err := s.store.DraftByCard(ctx, action.CardID)
	if err != nil {
		return CardActionResult{}, err
	}
	if draft == nil || draft.Card.ConversationID != action.ConversationID {
		return CardActionResult{Outcome: CardOutcomeNotFound}, nil
	}
	// Legacy client message identifiers are opaque and may predate the stricter
	// canonical command-key alphabet. New card actions keep the strict form.
	if draft.Legacy == nil && !validCommandID(action.CommandID) {
		return CardActionResult{Outcome: CardOutcomeInvalid}, nil
	}
	if draft.Status.Settled() {
		return s.settledCardResult(ctx, *draft, action)
	}
	if action.Version != draft.Card.Version || draft.Card.Revision != draft.Revision {
		return CardActionResult{Outcome: CardOutcomeChanged}, nil
	}
	command := SettlementCommand{
		DraftID: draft.ID, CardID: draft.Card.ID, ConversationID: action.ConversationID,
		CommandID: action.CommandID, Action: action.Action,
		ExpectedRevision: draft.Revision, ExpectedCardVersion: draft.Card.Version, Lang: action.Lang,
	}
	if draft.IsLegacyOpenDraft() {
		command.LegacyClientMsgID = string(action.CommandID)
	}
	result, err := s.Settle(ctx, command)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidSet), errors.Is(err, ErrInvalidPlan), errors.Is(err, ErrInvalidDraft):
			return CardActionResult{Outcome: CardOutcomeInvalidDraft}, nil
		default:
			return CardActionResult{}, err
		}
	}
	switch result.Outcome {
	case SettlementApplied, SettlementReplayed:
		card := doneCardResult(result.Receipt)
		card.Applied = result.Outcome == SettlementApplied
		return card, nil
	case SettlementCommandConflict, SettlementAlreadySettled:
		if result.Receipt == nil {
			return CardActionResult{Outcome: CardOutcomeAnswered}, nil
		}
		return cardReceiptOutcome(*result.Receipt, action), nil
	case SettlementVersionMismatch:
		return CardActionResult{Outcome: CardOutcomeChanged}, nil
	case SettlementNotFound:
		return CardActionResult{Outcome: CardOutcomeNotFound}, nil
	default:
		return CardActionResult{Outcome: CardOutcomeChanged}, nil
	}
}

func (s *Strength) settledCardResult(ctx context.Context, draft Draft, action CardAction) (CardActionResult, error) {
	receipt, err := s.store.Receipt(ctx, draft.SettlementCommand)
	if err != nil {
		return CardActionResult{}, err
	}
	if receipt == nil {
		// A terminal draft without a receipt violates the atomic store contract.
		return CardActionResult{}, ErrUnavailable
	}
	return cardReceiptOutcome(*receipt, action), nil
}

func cardReceiptOutcome(receipt Receipt, action CardAction) CardActionResult {
	outcome := CardOutcomeAnswered
	commandID, cardVersion := receipt.CommandID, receipt.CardVersion
	if receipt.LegacyClientMsgID != "" {
		// Migrated and old-card receipts retain the facts the original click
		// carried; the canonical command key and the draft's current card
		// version are different after settlement.
		commandID = CommandID(receipt.LegacyClientMsgID)
		cardVersion = receipt.LegacyCardVersion
	}
	if receipt.Action == action.Action && commandID == action.CommandID && cardVersion == action.Version {
		outcome = CardOutcomeDone
	}
	return cardReceiptResult(outcome, receipt)
}

func cardReceiptResult(outcome string, receipt Receipt) CardActionResult {
	commandID, cardVersion := receipt.CommandID, receipt.CardVersion
	if receipt.LegacyClientMsgID != "" {
		// The top-level result answers the original click with its old message
		// id and card version; Receipt itself keeps canonical durable facts.
		commandID = CommandID(receipt.LegacyClientMsgID)
		cardVersion = receipt.LegacyCardVersion
	}
	return CardActionResult{
		Outcome: outcome, Action: receipt.Action, CommandID: commandID,
		At: receipt.At, Version: cardVersion, Receipt: cloneReceipt(&receipt),
	}
}

func doneCardResult(receipt *Receipt) CardActionResult {
	if receipt == nil {
		return CardActionResult{Outcome: CardOutcomeDone}
	}
	return cardReceiptResult(CardOutcomeDone, *receipt)
}

// CardView builds the only content new projections need: the current status
// and a button that opens the full confirmation page. It contains no direct
// save/discard action, so a stale card cannot commit a changed draft.
func (s *Strength) CardView(ctx context.Context, draftID DraftID, lang string) (*wire.View, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	draft, err := s.store.Draft(ctx, draftID)
	if err != nil {
		return nil, err
	}
	if draft == nil {
		return nil, ErrDraftNotFound
	}
	return s.cardView(*draft, nil, lang)
}

func (s *Strength) cardView(draft Draft, receipt *Receipt, lang string) (*wire.View, error) {
	lang = s.language(lang)
	status := tr(lang, "draft.status_open")
	switch draft.Status {
	case DraftSaved:
		status = tr(lang, "draft.status_saved")
	case DraftDiscarded:
		status = tr(lang, "draft.status_discarded")
	}
	state := pageState{Page: "strength.draft", Draft: string(draft.ID), Revision: draft.Revision, Days: 30}
	if state.Op == "" {
		state.Op = string(newCommandID())
	}
	encoded, err := encodePageState(state)
	if err != nil {
		return nil, err
	}
	view := &wire.View{
		Title:   tr(lang, "card.title"),
		State:   "",
		NoCache: true,
		Sections: []wire.Section{{Key: "card", Items: []wire.Component{
			{Type: "text", Key: "card-status", Text: status},
			{Type: "button", Title: tr(lang, "card.open"), Action: &wire.Action{
				ID: "draft.open", Push: &wire.Push{State: encoded, Title: tr(lang, "draft.title")},
			}},
		}}},
	}
	if receipt != nil && !receipt.At.IsZero() {
		view.Sections[0].Items = append(view.Sections[0].Items, wire.Component{
			Type: "text", Key: "card-time", Style: "caption", Text: formatTime(receipt.At, s.location),
		})
	}
	return checkedView(view)
}

func (s *Strength) projectSettled(ctx context.Context, result SettlementResult, lang string) error {
	if s.cards == nil || result.Draft == nil || result.Draft.Card.ID == "" {
		return nil
	}
	draft := *result.Draft
	view, err := s.cardView(draft, result.Receipt, lang)
	if err != nil {
		return err
	}
	return s.cards.ProjectCard(ctx, CardProjection{
		DraftID: draft.ID, CardID: draft.Card.ID,
		ConversationID: draft.Card.ConversationID, MachineID: draft.Card.MachineID,
		Version: draft.Card.Version, Revision: draft.Revision,
		Status: draft.Status, Receipt: cloneReceipt(result.Receipt), View: view,
	})
}
