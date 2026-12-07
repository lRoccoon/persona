package inturn

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestOwnerWaitingNoticeBoundedSize(t *testing.T) {
	now := time.Now().UTC()
	longTitle := strings.Repeat("标题", 40) // 80 bytes of multibyte runes
	longQuote := strings.Repeat("改令内容", 500)
	text := RenderOwnerNotice(OwnerNotice{Count: 1, FromTitle: longTitle, At: now.Add(-time.Minute), QuoteText: longQuote}, now)
	if text == "" {
		t.Fatal("expected notice")
	}
	if len(text) > OwnerNoticeBlockMaxBytes {
		t.Fatalf("notice %d bytes exceeds %d", len(text), OwnerNoticeBlockMaxBytes)
	}
	if !strings.Contains(text, "…") {
		t.Fatalf("expected the long quote to be clipped with an ellipsis: %q", text)
	}
	if !utf8.ValidString(text) {
		t.Fatal("notice contains invalid UTF-8 after clipping")
	}
}

// A sender title made of 4-byte UTF-8 runes (emoji / supplementary CJK) capped by rune count alone still consumes
// ~195 bytes inside the %q-quoted title field; the renderer must budget bytes (and the %q escaping) so the whole
// block never exceeds 500 bytes (#18732 review P2).
func TestOwnerWaitingNoticeBoundedSizeFourByteTitle(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	// 48 four-byte runes = 192 bytes; the rune cap allows all 48 (plus the ellipsis path is not taken at exactly 48).
	longTitle := strings.Repeat("😀", OwnerNoticeFromMaxRunes)
	text := RenderOwnerNotice(OwnerNotice{Count: 1, FromTitle: longTitle, At: now.Add(-time.Minute), QuoteText: "short correction"}, now)
	if text == "" {
		t.Fatal("expected notice")
	}
	if len(text) > OwnerNoticeBlockMaxBytes {
		t.Fatalf("4-byte title notice is %d bytes, exceeds %d: %q", len(text), OwnerNoticeBlockMaxBytes, text)
	}
	if !utf8.ValidString(text) {
		t.Fatal("notice contains invalid UTF-8 with a 4-byte title")
	}
	if !strings.HasPrefix(text, OwnerNoticePrefix) {
		t.Fatalf("notice must keep the stable prefix: %q", text)
	}
}

// Quote text dense with characters that fmt %q escapes (double quotes and backslashes) expands when the final block
// is rendered. Clipping the raw quote to a raw byte budget is insufficient; the rendered %q form must fit the cap.
// Control characters are escaped by %q too and must not break UTF-8 validity of the surrounding block.
func TestOwnerWaitingNoticeBoundedSizeEscapableQuote(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	// 400 runes alternating quotes and backslashes: every rune is ASCII but each is doubled by %q escaping.
	escapable := strings.Repeat(`\"`, 400)
	text := RenderOwnerNotice(OwnerNotice{Count: 1, FromTitle: "Main conversation", At: now.Add(-time.Minute), QuoteText: escapable}, now)
	if text == "" {
		t.Fatal("expected notice")
	}
	if len(text) > OwnerNoticeBlockMaxBytes {
		t.Fatalf("escapable quote notice is %d bytes, exceeds %d", len(text), OwnerNoticeBlockMaxBytes)
	}
	if !utf8.ValidString(text) {
		t.Fatal("notice contains invalid UTF-8 after escaping-aware clipping")
	}
	if !strings.Contains(text, "…") {
		t.Fatalf("expected the long escaped quote to be clipped with an ellipsis: %q", text)
	}

	// Same hazard with a short fixed skeleton but a quote mixing escaped ASCII and 4-byte runes.
	mixed := strings.Repeat(`"\😀`, 200)
	text2 := RenderOwnerNotice(OwnerNotice{Count: 1, FromTitle: "主会话", At: now.Add(-2 * time.Minute), QuoteText: mixed}, now)
	if len(text2) > OwnerNoticeBlockMaxBytes {
		t.Fatalf("mixed escaped/multibyte quote notice is %d bytes, exceeds %d", len(text2), OwnerNoticeBlockMaxBytes)
	}
	if !utf8.ValidString(text2) {
		t.Fatal("mixed notice contains invalid UTF-8")
	}
}

// Property-style sweep over adversarial titles and quotes: for every input family the rendered block must respect
// the 500-byte cap and stay valid UTF-8. This pins the invariant the P2 review found missing.
func TestOwnerWaitingNoticeBoundedSizeAdversarialSweep(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	titles := []string{
		strings.Repeat("😀", 100),
		strings.Repeat("𠮷", 100), // 4-byte supplementary CJK
		strings.Repeat("标题", 100),
		strings.Repeat("a", 200),
		`title "with" back\slashes`,
		"line1\nline2\ttab",
		"",
	}
	quotes := []string{
		strings.Repeat(`"`, 500),
		strings.Repeat(`\`, 500),
		strings.Repeat(`\"`, 500),
		strings.Repeat("😀", 500),
		strings.Repeat("改令内容", 500),
		strings.Repeat("a\"b\\c😀\n", 100),
		"short",
		"",
	}
	for ti, title := range titles {
		for qi, quote := range quotes {
			text := RenderOwnerNotice(OwnerNotice{Count: 1, FromTitle: title, At: now.Add(-time.Minute), QuoteText: quote}, now)
			if len(text) > OwnerNoticeBlockMaxBytes {
				t.Fatalf("title[%d] quote[%d]: rendered %d bytes exceeds %d (title=%q quote-len=%d)",
					ti, qi, len(text), OwnerNoticeBlockMaxBytes, title, len(quote))
			}
			if !utf8.ValidString(text) {
				t.Fatalf("title[%d] quote[%d]: invalid UTF-8", ti, qi)
			}
		}
	}
}

// quoteSample is the primitive selection input for the generic NewestByTime helper; the root
// relayMsg carries the same At/QueuedAt ordering via ownerQuoteTime.
type quoteSample struct {
	at   time.Time
	text string
}

// Re-home of root TestOwnerWaitingNoticeNewestByTimestampAfterReorder: selection by timestamp
// (not slice position) under move-to-front reorder and restart reload, the rendered notice's
// count/newest/age/size invariants, and the equal-timestamp slice-order tie-break.
func TestNewestByTimeOwnerNoticeReorder(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	olderAt := now.Add(-5 * time.Minute)
	newerAt := now.Add(-1 * time.Minute)
	older := quoteSample{at: olderAt, text: "older correction: keep the old endpoint"}
	newer := quoteSample{at: newerAt, text: "newer correction: use the new endpoint instead"}

	// Move-to-front reorder exactly as relayBook.frontLocked: newer at index 0, older at tail.
	reordered := []quoteSample{newer, older}
	got := NewestByTime(reordered, func(q quoteSample) time.Time { return q.at })
	if got.text != newer.text {
		t.Fatalf("newest by timestamp must pick the head-positioned newer quote: %+v", got)
	}
	text := RenderOwnerNotice(OwnerNotice{Count: 2, FromTitle: "Main conversation", At: got.at, QuoteText: got.text}, now)
	for _, want := range []string{"2 verified owner corrections are waiting", "newer correction: use the new endpoint instead", "1m ago"} {
		if !strings.Contains(text, want) {
			t.Fatalf("notice must contain %q: %s", want, text)
		}
	}
	for _, banned := range []string{"older correction: keep the old endpoint", "5m ago"} {
		if strings.Contains(text, banned) {
			t.Fatalf("notice must not contain %q: %s", banned, text)
		}
	}
	if len(text) > OwnerNoticeBlockMaxBytes || !utf8.ValidString(text) {
		t.Fatalf("reorder case broke size/UTF-8 invariant: len=%d valid=%v", len(text), utf8.ValidString(text))
	}

	// Restart shape: a fresh selection over the same reordered slice is deterministic.
	again := NewestByTime(reordered, func(q quoteSample) time.Time { return q.at })
	if again.text != newer.text {
		t.Fatalf("after restart the first selection must still pick the timestamp-newest quote: %+v", again)
	}

	// Equal timestamps tie-break to the later slice element; pair is seeded earlier-first.
	tiedAt := now.Add(-2 * time.Minute)
	tieEarlier := quoteSample{at: tiedAt, text: "tie earlier in slice"}
	tieLater := quoteSample{at: tiedAt, text: "tie later in slice"}
	tie := NewestByTime([]quoteSample{tieEarlier, tieLater}, func(q quoteSample) time.Time { return q.at })
	if tie.text != "tie later in slice" {
		t.Fatalf("equal At must tie-break to the later slice element: %+v", tie)
	}
}
