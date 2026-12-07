package assistant

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/proto"
)

// The stable block prefix and byte cap stay available to the root integration tests; the pure
// renderer (template, rune-safe clipping, age formatting) lives in the inturn package.
const (
	ownerNoticePrefix        = inturn.OwnerNoticePrefix
	ownerNoticeBlockMaxBytes = inturn.OwnerNoticeBlockMaxBytes
)

// ownerNoticeText returns the notice for the calling conversation's currently-unannounced verified owner quotes.
// It must be called without holding b.mu; the lock is taken inside.
func (s *Service) ownerNoticeText(sessionID string) string {
	if s == nil {
		return ""
	}
	return s.relays.ownerNoticeText(sessionID, time.Now().UTC())
}

// ownerNoticeText returns the notice for the calling conversation's currently-unannounced verified owner quotes.
// It must be called without holding b.mu; the lock is taken inside.
func (b *relayBook) ownerNoticeText(sessionID string, now time.Time) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ownerNoticeTextLocked(sessionID, now, nil)
}

// ownerNoticeTextFiltered is ownerNoticeText with an exclusion predicate evaluated under the relay lock; the predicate
// must not call back into the relay book (lock order: relay lock -> in-turn book lock only).
func (b *relayBook) ownerNoticeTextFiltered(sessionID string, now time.Time, exclude func(relayMsg) bool) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ownerNoticeTextLocked(sessionID, now, exclude)
}

// ownerNoticeKey identifies one queued message for the per-process announcement dedup set. It mirrors the delivery
// identity used by relay_once.go so the mark survives queue rotation and field updates that do not change identity.
func ownerNoticeKey(sessionID string, msg relayMsg) string {
	return sessionID + "/" + relayMsgID(sessionID, msg)
}

// ownerNoticeTextLocked collects the strictly verified quotes (Quote != nil — hub-verified in relay_quote.go), announces
// each unmarked message once, prunes marks for messages that left the queue and renders the newest arrival; exclude
// drops quotes the same tool call's in-turn block already shows in full. The caller holds b.mu.
func (b *relayBook) ownerNoticeTextLocked(sessionID string, now time.Time, exclude func(relayMsg) bool) string {
	quotes := make([]relayMsg, 0)
	current := make(map[string]struct{})
	for _, msg := range b.st.Queue[sessionID] {
		if msg.Quote == nil {
			continue // plain conversation_send / supervision notices are not owner corrections
		}
		if exclude != nil && exclude(msg) {
			continue // the in-turn block shows this full message with the same tool result
		}
		quotes = append(quotes, msg)
		current[ownerNoticeKey(sessionID, msg)] = struct{}{}
	}

	if b.ownerNoticeAnnounced == nil {
		b.ownerNoticeAnnounced = make(map[string]struct{})
	}
	// Prune marks for messages that have left this session's queue (dequeued/delivered or dropped). Prefix-scoped
	// to this session; other sessions' marks are untouched.
	prefix := sessionID + "/"
	for key := range b.ownerNoticeAnnounced {
		if strings.HasPrefix(key, prefix) {
			if _, ok := current[key]; !ok {
				delete(b.ownerNoticeAnnounced, key)
			}
		}
	}

	fresh := make([]relayMsg, 0, len(quotes))
	for _, msg := range quotes {
		key := ownerNoticeKey(sessionID, msg)
		if _, announced := b.ownerNoticeAnnounced[key]; !announced {
			fresh = append(fresh, msg)
		}
	}
	if len(fresh) == 0 {
		return "" // nothing new: the tool result must be byte-for-byte the unannotated one
	}
	for _, msg := range fresh {
		b.ownerNoticeAnnounced[ownerNoticeKey(sessionID, msg)] = struct{}{}
	}

	// Summarize the timestamp-newest arrival. The queue slice is a delivery ordering, not an arrival log:
	// frontLocked moves a rank-selected message to the head in place (a never-failed newer quote can jump ahead of
	// an older quote still in its retry gap), and a hub restart reloads the reordered slice with the in-memory
	// announced set reset. Taking the slice's last element could therefore label an older tail message "newest".
	// Select by the message's event time (At; QueuedAt only fills a zero At) with a stable slice-order tie-break.
	latest := newestOwnerQuote(fresh)
	notice := inturn.OwnerNotice{
		Count:     len(quotes),
		FromTitle: latest.FromTitle,
		At:        ownerQuoteTime(latest),
		QuoteText: latest.Quote.Text,
	}
	if strings.TrimSpace(notice.FromTitle) == "" {
		notice.FromTitle = latest.From
	}
	if strings.TrimSpace(notice.FromTitle) == "" {
		notice.FromTitle = "the owner"
	}
	return inturn.RenderOwnerNotice(notice, now)
}

// ownerQuoteTime is the event time used to order verified owner corrections: the relay's At (the owner message
// time carried by the quote), falling back to QueuedAt for records that only stamped queue admission.
func ownerQuoteTime(msg relayMsg) time.Time {
	if !msg.At.IsZero() {
		return msg.At
	}
	return msg.QueuedAt
}

// newestOwnerQuote returns the fresh verified quote with the latest event time.
// The scan walks the slice from the tail and replaces the current choice on a
// strictly later timestamp only; an equal timestamp keeps the already-selected
// (later-in-slice) element, so identical clocks tie-break to the later slice
// position deterministically and the common monotonic case matches arrival order.
func newestOwnerQuote(msgs []relayMsg) relayMsg {
	latest := msgs[len(msgs)-1]
	latestAt := ownerQuoteTime(latest)
	for i := len(msgs) - 2; i >= 0; i-- {
		if at := ownerQuoteTime(msgs[i]); at.After(latestAt) {
			latest = msgs[i]
			latestAt = at
		}
	}
	return latest
}

// appendOwnerWaitingNotice is the tools.go hook: it appends the notice as a separate second text block without
// touching the first block's JSON. When there is no notice it returns result unchanged (same slice header and
// contents), preserving the byte-for-byte no-wait contract.
func appendOwnerWaitingNotice(result proto.ToolResult, sessionID string, s *Service) proto.ToolResult {
	var notice string
	if s != nil {
		// Suppress the waiting summary for verified quotes the same tool call's in-turn block delivers in full.
		notice = s.relays.ownerNoticeTextFiltered(sessionID, time.Now().UTC(), func(m relayMsg) bool {
			once := relayMsgID(sessionID, m)
			return s.a2aInTurn.HasMatching(sessionID, func(n inTurnNote) bool {
				return n.conv != nil && relayMsgID(sessionID, *n.conv) == once
			})
		})
	}
	if notice == "" {
		return result
	}
	result.Content = append(result.Content, proto.TextResult(notice, false).Content...)
	return result
}
