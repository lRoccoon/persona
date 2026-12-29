package assistant

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const inboxReplyApprovalAfter = ledger.ReplyOverdue

// Drafts already have one home in Inbox Needs you. Make an old one urgent there,
// with a source-linked explanation, and notify the owner; never create a second
// decision, change the draft text, or send it to the other person.
func (s *Service) checkInboxReplyApprovals(ctx context.Context, now time.Time) {
	b := &s.inbox
	if !b.Loaded() {
		return
	}
	for _, r := range b.OverdueReplies(ctx, now) {
		if !r.Current() {
			continue
		}
		// The stable notification id lets the hub deduplicate a repeated receipt.
		_, err := s.hub.NotifyRequest(ctx, NotifyRequest{Notification: Notification{
			ID: fmt.Sprintf("inbox-reply-%s-%d", r.ItemID(), r.Version()), Kind: NotifyPush,
			Title: s.outboundText(ctx, "approval_title", nil), Body: r.Text() + "\n" + r.URL(),
			SessionID: r.Conversation(), GateClass: assistantwire.PushGateDecision}})
		if err != nil {
			s.logf("overdue Inbox reply notification: %v", err)
			continue
		}
		r.Told(ctx)
	}
}
