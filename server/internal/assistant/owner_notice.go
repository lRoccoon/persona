package assistant

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// ownerNoticePrefix marks the second tool-result text block that tells the model a hub-verified owner correction is
// already queued for this conversation (#18709). The prefix is machine-stable so runtimes, tests and future
// mid-turn interjection work can recognize the block; the rest is concise English copy aligned with
// prompts/agents/question_user_spoke.md (close out the turn before more irreversible writes).
const ownerNoticePrefix = "[persona:owner-message-waiting]"

// ownerNoticeBlockMaxBytes bounds the whole appended content block. The bound is on bytes (MCP text and the prompt
// budget are byte/count sensitive), and clipping is rune-safe so a multibyte quote never produces invalid UTF-8.
const ownerNoticeBlockMaxBytes = 500

// ownerNoticeFromMaxRunes is the preferred rune cap for the sender title; the hard byte cap below can cut it shorter
// when the title uses 4-byte UTF-8 runes or %q escaping.
const ownerNoticeFromMaxRunes = 48

// ownerNoticeEllipsis is the marker appended when a field is clipped. It is one rune but three UTF-8 bytes.
const ownerNoticeEllipsis = "…"

// ownerNoticeFormat is the single rendering template. Its eight arguments are, in order: prefix, count, noun
// ("correction"/"corrections"), verb ("is"/"are"), newest lead (""/"newest "), sender title, age, clipped quote.
// The title and quote pass through the template's %q verbs, which expand bytes for quotes, backslashes and control
// characters; every byte budget is therefore checked on the FINAL rendered string, and the renderer shrinks the
// fields rune-safe until len(block) <= ownerNoticeBlockMaxBytes for any input.
const ownerNoticeFormat = "%s %d verified owner %s %s waiting in this conversation's relay queue (%sfrom %q, %s ago): %q. " +
	"It has not been delivered into your turn yet. Do not start further irreversible external writes; end or yield " +
	"this turn to receive the full message, then follow the newer instruction."

// ownerWaitingNotice is the summarized verified-quote batch rendered into one notice block.
type ownerWaitingNotice struct {
	Count     int
	FromTitle string
	At        time.Time
	QuoteText string
}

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
	notice := ownerWaitingNotice{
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
	return renderOwnerWaitingNotice(notice, now)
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

// renderOwnerWaitingNotice builds the block with a hard byte cap on the FINAL rendered string. Both variable fields
// (sender title and quote) pass through the template's %q verbs, which expand bytes for double quotes, backslashes
// and control characters (multibyte runes are unchanged by %q). The renderer starts from rune-capped fields, renders,
// and if the block exceeds the cap shrinks the quote then the title rune-by-rune with an ellipsis, re-rendering after
// each cut until len(block) <= ownerNoticeBlockMaxBytes. Every cut is on a rune boundary and the template adds only
// ASCII escaping, so the result is always valid UTF-8. The fixed English skeleton with empty fields is well under 500
// bytes, so the loop always terminates.
func renderOwnerWaitingNotice(n ownerWaitingNotice, now time.Time) string {
	count := n.Count
	if count < 1 {
		count = 1
	}
	noun, verb, newestLead := "correction", "is", ""
	if count != 1 {
		noun, verb, newestLead = "corrections", "are", "newest "
	}
	age := formatOwnerNoticeAge(now.Sub(n.At))
	title := clipOwnerNoticeRunes(strings.TrimSpace(n.FromTitle), ownerNoticeFromMaxRunes)
	quote := strings.TrimSpace(n.QuoteText)

	render := func(title, quote string) string {
		return fmt.Sprintf(ownerNoticeFormat, ownerNoticePrefix, count, noun, verb, newestLead, title, age, quote)
	}

	if block := render(title, quote); len(block) <= ownerNoticeBlockMaxBytes {
		return block
	}

	// Shrink the quote first (it is the variable the notice exists to carry), accounting for %q expansion via the
	// actual render length. Each step removes one source rune from the candidate and keeps a trailing ellipsis.
	for len(render(title, quote)) > ownerNoticeBlockMaxBytes {
		runes := []rune(quote)
		if len(runes) <= 1 {
			quote = ""
			break
		}
		if strings.HasSuffix(quote, ownerNoticeEllipsis) {
			runes = runes[:len(runes)-len([]rune(ownerNoticeEllipsis))]
		}
		quote = string(runes[:len(runes)-1]) + ownerNoticeEllipsis
	}
	if block := render(title, quote); len(block) <= ownerNoticeBlockMaxBytes {
		return block
	}

	// The quote is already empty/minimal and the block still overflows: the title (e.g. 48 four-byte runes plus
	// %q escaping) is too wide. Shrink the title the same way.
	for len(render(title, quote)) > ownerNoticeBlockMaxBytes {
		runes := []rune(title)
		if len(runes) <= 1 {
			title = ""
			break
		}
		if strings.HasSuffix(title, ownerNoticeEllipsis) {
			runes = runes[:len(runes)-len([]rune(ownerNoticeEllipsis))]
		}
		title = string(runes[:len(runes)-1]) + ownerNoticeEllipsis
	}
	return render(title, quote)
}

// clipOwnerNoticeRunes truncates s to at most max runes, adding a single ellipsis when something was removed.
func clipOwnerNoticeRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + ownerNoticeEllipsis
}

// formatOwnerNoticeAge renders a compact, honest wait age. Negative or sub-minute durations read "just now".
func formatOwnerNoticeAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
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
