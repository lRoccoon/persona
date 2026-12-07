package inturn

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// OwnerNoticePrefix marks the second tool-result text block that tells the model a hub-verified owner correction is
// already queued for this conversation (#18709). The prefix is machine-stable so runtimes, tests and future
// mid-turn interjection work can recognize the block; the rest is concise English copy aligned with
// prompts/agents/question_user_spoke.md (close out the turn before more irreversible writes).
const OwnerNoticePrefix = "[persona:owner-message-waiting]"

// OwnerNoticeBlockMaxBytes bounds the whole appended content block. The bound is on bytes (MCP text and the prompt
// budget are byte/count sensitive), and clipping is rune-safe so a multibyte quote never produces invalid UTF-8.
const OwnerNoticeBlockMaxBytes = 500

// OwnerNoticeFromMaxRunes is the preferred rune cap for the sender title; the hard byte cap can cut it shorter
// when the title uses 4-byte UTF-8 runes or %q escaping.
const OwnerNoticeFromMaxRunes = 48

const ownerNoticeEllipsis = "…"

// ownerNoticeFormat is the single rendering template. Its eight arguments are, in order: prefix, count, noun
// ("correction"/"corrections"), verb ("is"/"are"), newest lead (""/"newest "), sender title, age, clipped quote.
// The title and quote pass through the template's %q verbs, which expand bytes for quotes, backslashes and control
// characters; every byte budget is therefore checked on the FINAL rendered string, and the renderer shrinks the
// fields rune-safe until len(block) <= OwnerNoticeBlockMaxBytes for any input.
const ownerNoticeFormat = "%s %d verified owner %s %s waiting in this conversation's relay queue (%sfrom %q, %s ago): %q. " +
	"It has not been delivered into your turn yet. Do not start further irreversible external writes; end or yield " +
	"this turn to receive the full message, then follow the newer instruction."

// OwnerNotice is the summarized verified-quote batch rendered into one notice block.
type OwnerNotice struct {
	Count     int
	FromTitle string
	At        time.Time
	QuoteText string
}

// RenderOwnerNotice builds the block with a hard byte cap on the FINAL rendered string. Both variable fields
// (sender title and quote) pass through the template's %q verbs, which expand bytes for double quotes, backslashes
// and control characters (multibyte runes are unchanged by %q). The renderer starts from rune-capped fields, renders,
// and if the block exceeds the cap shrinks the quote then the title rune-by-rune with an ellipsis, re-rendering after
// each cut until len(block) <= OwnerNoticeBlockMaxBytes. Every cut is on a rune boundary and the template adds only
// ASCII escaping, so the result is always valid UTF-8. The fixed English skeleton with empty fields is well under 500
// bytes, so the loop always terminates.
func RenderOwnerNotice(n OwnerNotice, now time.Time) string {
	count := n.Count
	if count < 1 {
		count = 1
	}
	noun, verb, newestLead := "correction", "is", ""
	if count != 1 {
		noun, verb, newestLead = "corrections", "are", "newest "
	}
	age := formatOwnerNoticeAge(now.Sub(n.At))
	title := clipOwnerNoticeRunes(strings.TrimSpace(n.FromTitle), OwnerNoticeFromMaxRunes)
	quote := strings.TrimSpace(n.QuoteText)

	render := func(title, quote string) string {
		return fmt.Sprintf(ownerNoticeFormat, OwnerNoticePrefix, count, noun, verb, newestLead, title, age, quote)
	}

	if block := render(title, quote); len(block) <= OwnerNoticeBlockMaxBytes {
		return block
	}

	// Shrink the quote first (it is the variable the notice exists to carry), accounting for %q expansion via the
	// actual render length. Each step removes one source rune from the candidate and keeps a trailing ellipsis.
	for len(render(title, quote)) > OwnerNoticeBlockMaxBytes {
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
	if block := render(title, quote); len(block) <= OwnerNoticeBlockMaxBytes {
		return block
	}

	// The quote is already empty/minimal and the block still overflows: the title (e.g. 48 four-byte runes plus
	// %q escaping) is too wide. Shrink the title the same way.
	for len(render(title, quote)) > OwnerNoticeBlockMaxBytes {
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

// NewestByTime returns the element with the latest timestamp per at. The scan walks from
// the tail and replaces the choice only on a strictly later time; an equal timestamp keeps
// the already-selected later-in-slice element, giving a deterministic slice-order tie-break
// (matching relay move-to-front reorder and hub-restart reload semantics).
func NewestByTime[T any](items []T, at func(T) time.Time) T {
	latest := items[len(items)-1]
	latestAt := at(latest)
	for i := len(items) - 2; i >= 0; i-- {
		if t := at(items[i]); t.After(latestAt) {
			latest = items[i]
			latestAt = t
		}
	}
	return latest
}
