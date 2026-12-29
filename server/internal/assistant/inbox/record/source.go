package record

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// A repeated source rule or read receipt must not undo a supervisor decision.
func (it *InboxItem) KeepExternalDecision() bool {
	return it.ExternallyRouted() && (it.Urgent || it.OwnerOK() || it.ExternalReview != nil || it.ExternalAsked != "" && it.TriagedAt == it.Last)
}

func (it *InboxItem) CanFileOnRead() bool {
	return it.Tier != "" && it.Tier != TierAction && it.ExternalReview == nil && !(it.ExternallyRouted() && (it.OwnerOK() || it.Urgent))
}

// HoldsLast matches a connector's cursor against the current activity.
func (it *InboxItem) HoldsLast(last string) bool {
	return inboxreconcile.HoldsLast(it.Last, it.LastAlias, last)
}

func (it *InboxItem) InvalidateExternalReview() {
	if it.ExternalReview == nil && it.ExternalReviewGen == 0 {
		return
	}
	it.ExternalReviewGen++
	if it.ExternalReview != nil {
		it.ExternalReview = nil
		if it.Handling != nil && it.Handling.State == HandlingLooking && it.Handling.SessionID == "" {
			it.Handling = nil
		}
	}
}

func (it *InboxItem) OwnerOK() bool {
	r := it.OwnerResponse
	return r != nil && r.Kind == connectorwire.OwnerResponseReaction && strings.EqualFold(strings.TrimSpace(r.Reaction), "OK")
}

func (it *InboxItem) CanClassifyReview(work w.ExternalInboxWork) bool {
	r := it.ExternalReview
	return r.SessionID == "" && it.ReviewPending() && inboxreconcile.MatchesReview(r, work.Key, it.Last, it.ExternalReviewGen, time.Now())
}

func (it *InboxItem) ReviewPending() bool {
	return it.MergedInto == "" && it.ReplyInstruction == nil && CurrentSuggestion(it) == nil &&
		it.Handling != nil && it.Handling.State == HandlingLooking && it.Handling.SessionID == ""
}

// ExternallyRouted reserves this source version for scoped routing. Inbox
// display and owner actions can still operate on it.
func (it *InboxItem) ExternallyRouted() bool {
	return it.Last != "" && (it.ExternalRouteOf == it.Last || it.externalChecking)
}

func (it *InboxItem) CommandFYI() bool {
	return it.Source == "command" && !it.Urgent && (it.Tier == TierFYI || it.Connector != nil && it.Connector.RuleTier == TierFYI)
}

// MigratedConnectorID is the connector a migrated item's reply goes through: the plugin's that took Feishu over.
const MigratedConnectorID = "lark"

// MigratedThread is the thread of a Feishu item by its block: "chat:<feed>" ("chat:<account>:<feed>" for an account
// other than the primary one), "doc:<notice>" or "doc:<account>:<notice>", "moment:<post>"; "" for anything else.
func MigratedThread(it *InboxItem) string {
	var buf [64]byte
	return string(SourceBlocks(it).AppendThread(buf[:0], it.ID))
}

func SourceBlocks(it *InboxItem) inboxview.SourceBlocks {
	return inboxview.NewSourceBlocks(it.Lark, it.Doc, it.Moment)
}
