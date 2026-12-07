//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// ownerQuoteRelay builds a queued conversation_send carrying a hub-verified owner quote, as relay_quote.go stores it.
func ownerQuoteRelay(at time.Time, fromTitle, quoteText string) relayMsg {
	return relayMsg{
		From:      "conv-main",
		FromTitle: fromTitle,
		Tool:      "conversation_send",
		At:        at,
		Quote: &relayRequest{
			BriefRequest: BriefRequest{Text: quoteText, At: at, MessageID: "om_owner_1"},
		},
	}
}

func seedRelayQueue(t *testing.T, s *Service, sid string, msgs ...relayMsg) {
	t.Helper()
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	if s.relays.st.Queue == nil {
		s.relays.st.Queue = map[string][]relayMsg{}
	}
	s.relays.st.Queue[sid] = append(s.relays.st.Queue[sid], msgs...)
}

// Only messages whose quote the hub verified are reported as owner corrections; an ordinary relay is never dressed up
// as an owner message (that would train models to ignore the notice).
func TestOwnerWaitingNoticeVerifiedQuotesOnly(t *testing.T) {
	s, _ := newQuietService(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	at := now.Add(-3 * time.Minute)

	seedRelayQueue(t, s, "conv1",
		relayMsg{From: "conv-agent", FromTitle: "Research", Tool: "conversation_send", At: at, Text: "please run the report"},
		ownerQuoteRelay(at, "Main conversation", "Stop the outbound migration; the plan changed."),
	)

	text := s.relays.ownerNoticeText("conv1", now)
	if text == "" {
		t.Fatal("expected an owner-waiting notice for a verified quote")
	}
	if !strings.HasPrefix(text, ownerNoticePrefix) {
		t.Fatalf("notice must start with %q, got %q", ownerNoticePrefix, text)
	}
	for _, want := range []string{
		"1 verified owner correction is waiting",
		`from "Main conversation"`,
		"3m ago",
		"Stop the outbound migration; the plan changed.",
		"irreversible external write",
		"end or yield this turn",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("notice %q missing %q", text, want)
		}
	}
	if len(text) > ownerNoticeBlockMaxBytes {
		t.Fatalf("notice is %d bytes, limit %d: %q", len(text), ownerNoticeBlockMaxBytes, text)
	}

	// A queue with only ordinary relays produces no notice at all.
	s2, _ := newQuietService(t)
	seedRelayQueue(t, s2, "conv1",
		relayMsg{From: "conv-agent", FromTitle: "Research", Tool: "conversation_send", At: at, Text: "hello"},
		relayMsg{From: "t1", Tool: noticeTool, State: "done", At: at, Text: "report"},
	)
	if got := s2.relays.ownerNoticeText("conv1", now); got != "" {
		t.Fatalf("ordinary relays must not produce an owner notice, got %q", got)
	}
}

// The notice is scoped to the calling conversation's own queue.
func TestOwnerWaitingNoticeSessionIsolation(t *testing.T) {
	s, _ := newQuietService(t)
	now := time.Now().UTC()
	seedRelayQueue(t, s, "conv-a", ownerQuoteRelay(now.Add(-time.Minute), "Main", "new order for A"))
	if got := s.relays.ownerNoticeText("conv-b", now); got != "" {
		t.Fatalf("other session's queue must not be visible, got %q", got)
	}
	if got := s.relays.ownerNoticeText("conv-a", now); !strings.Contains(got, "new order for A") {
		t.Fatalf("own session's quote missing: %q", got)
	}
}

// A zero-value Service / relay book (no loaded state, nil maps) must answer "no notice", not panic.
func TestOwnerWaitingNoticeZeroValueSafe(t *testing.T) {
	var s Service
	if got := s.ownerNoticeText("conv1"); got != "" {
		t.Fatalf("zero Service must give no notice, got %q", got)
	}
	var b relayBook
	if got := b.ownerNoticeText("conv1", time.Now().UTC()); got != "" {
		t.Fatalf("zero relayBook must give no notice, got %q", got)
	}
	var nilS *Service
	if got := nilS.ownerNoticeText("conv1"); got != "" {
		t.Fatalf("nil Service must give no notice, got %q", got)
	}
}

// Each waiting message is announced at most once per process; a newly arriving quote announces again; keys of
// messages that left the queue are pruned.
func TestOwnerWaitingNoticeDedupOncePerMessage(t *testing.T) {
	s, _ := newQuietService(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	at := now.Add(-2 * time.Minute)
	q1 := ownerQuoteRelay(at, "Main", "first correction")
	seedRelayQueue(t, s, "conv1", q1)

	first := s.relays.ownerNoticeText("conv1", now)
	if !strings.Contains(first, "first correction") {
		t.Fatalf("first call must announce the new quote: %q", first)
	}
	for i := 0; i < 3; i++ {
		if got := s.relays.ownerNoticeText("conv1", now.Add(time.Duration(i+1)*time.Second)); got != "" {
			t.Fatalf("repeat call %d must not re-announce the same message, got %q", i+1, got)
		}
	}

	// A second, newer quote arrives: the notice appears again, with the total count and the newest words.
	q2 := ownerQuoteRelay(now.Add(-30*time.Second), "Main", "second correction overrides")
	s.relays.mu.Lock()
	s.relays.st.Queue["conv1"] = append(s.relays.st.Queue["conv1"], q2)
	s.relays.mu.Unlock()

	second := s.relays.ownerNoticeText("conv1", now)
	if !strings.Contains(second, "2 verified owner corrections are waiting") {
		t.Fatalf("second announcement must report count 2 plural: %q", second)
	}
	if !strings.Contains(second, "second correction overrides") {
		t.Fatalf("second announcement must carry the newest quote: %q", second)
	}
	if strings.Contains(second, "first correction") {
		t.Fatalf("the re-announcement should summarize the newest message, not repeat the old quote: %q", second)
	}
	// Both keys are now marked; further calls stay silent.
	if got := s.relays.ownerNoticeText("conv1", now); got != "" {
		t.Fatalf("after both announced, calls must be silent: %q", got)
	}

	// Both messages leave the queue (delivered/dequeued): the announced marks are pruned.
	s.relays.mu.Lock()
	s.relays.st.Queue["conv1"] = nil
	before := len(s.relays.ownerNoticeAnnounced)
	s.relays.mu.Unlock()
	_ = s.relays.ownerNoticeText("conv1", now) // evaluation reconciles/prunes
	s.relays.mu.Lock()
	after := len(s.relays.ownerNoticeAnnounced)
	s.relays.mu.Unlock()
	if before == 0 {
		t.Fatal("expected announced keys to exist before dequeue")
	}
	if after != 0 {
		t.Fatalf("announced marks must be pruned after the queue empties: %d remain", after)
	}
}

// The "newest" summary must be chosen by timestamp, not by slice position: relay delivery reorders the persisted
// slice in place (frontLocked moves a rank-selected message to the head, e.g. a never-failed newer quote jumping
// ahead of an older quote in its retry gap), and a hub restart reloads that reordered slice while the in-memory
// dedup set resets. Both quotes are then fresh in one evaluation, so the summary must carry the message with the
// latest At even when it sits at the head of the slice (#18732 round-3 review P2).
func TestOwnerWaitingNoticeNewestByTimestampAfterReorder(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	olderAt := now.Add(-5 * time.Minute)
	newerAt := now.Add(-1 * time.Minute)
	older := ownerQuoteRelay(olderAt, "Main conversation", "older correction: keep the old endpoint")
	newer := ownerQuoteRelay(newerAt, "Main conversation", "newer correction: use the new endpoint instead")

	// Move-to-front reorder exactly as relayBook.frontLocked does: the newer message is at index 0, the older one
	// (still in its msgFailedAt retry gap) remains at the tail.
	reordered := []relayMsg{newer, older}
	s, _ := newQuietService(t)
	seedRelayQueue(t, s, "conv1", reordered...)

	text := s.relays.ownerNoticeText("conv1", now)
	if text == "" {
		t.Fatal("expected a notice for two verified quotes")
	}
	if !strings.Contains(text, "2 verified owner corrections are waiting") {
		t.Fatalf("notice must report the total count of both quotes: %q", text)
	}
	if !strings.Contains(text, "newer correction: use the new endpoint instead") {
		t.Fatalf("the summary must quote the timestamp-newest message even though it is at the slice head: %q", text)
	}
	if strings.Contains(text, "older correction: keep the old endpoint") {
		t.Fatalf("the summary must not attribute the older tail message as newest: %q", text)
	}
	if !strings.Contains(text, "1m ago") {
		t.Fatalf("the age must be the newest message's age (1m), not the older one's (5m): %q", text)
	}
	if strings.Contains(text, "5m ago") {
		t.Fatalf("the rendered age must come from the newest At: %q", text)
	}
	if len(text) > ownerNoticeBlockMaxBytes || !utf8.ValidString(text) {
		t.Fatalf("reorder case broke the size/UTF-8 invariant: len=%d valid=%v", len(text), utf8.ValidString(text))
	}

	// Restart shape: a fresh relayBook (empty in-memory announced set) loads the same reordered persisted slice;
	// the first evaluation after restart must still pick the timestamp-newest quote.
	s2, _ := newQuietService(t)
	seedRelayQueue(t, s2, "conv1", reordered...)
	text2 := s2.relays.ownerNoticeText("conv1", now)
	if !strings.Contains(text2, "newer correction: use the new endpoint instead") {
		t.Fatalf("after restart the first notice must still pick the timestamp-newest quote: %q", text2)
	}

	// Equal timestamps get a stable tie-break (slice order), so selection is deterministic. The tie pair is seeded
	// in reverse slice order relative to the reorder case so the tie-break assertion is independent of the
	// timestamp-maximum path.
	tiedAt := now.Add(-2 * time.Minute)
	tieLater := ownerQuoteRelay(tiedAt, "Main", "tie later in slice")
	tieEarlier := ownerQuoteRelay(tiedAt, "Main", "tie earlier in slice")
	s3, _ := newQuietService(t)
	seedRelayQueue(t, s3, "conv1", tieEarlier, tieLater)
	text3 := s3.relays.ownerNoticeText("conv1", now)
	if !strings.Contains(text3, "tie later in slice") {
		t.Fatalf("equal At must tie-break to the later slice element: %q", text3)
	}
}

// Through the real Service.Tool success path the notice is a separate second text block: block 0 is the tool's
// untouched result text (a human-readable todo list here, as todo_list returns), and the no-wait result keeps
// exactly one block.
func TestOwnerToolResultAppendsSecondBlockOnly(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()
	// Create one to-do first so todo_list returns a stable non-empty result (an empty list is the plain sentence
	// "No to-dos match.", not JSON). The baseline contract under test is byte-identity of block 0, whatever the tool
	// returned.
	created := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "conv1", Name: "todo_create",
		Arguments: json.RawMessage(`{"title":"Owner notice baseline todo"}`)})
	if created.IsError || len(created.Content) != 1 || !strings.HasPrefix(created.Content[0].Text, "Created: ") {
		t.Fatalf("setup todo_create failed: %+v", created)
	}
	call := func() proto.ToolResult {
		return s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "conv1", Name: "todo_list",
			Arguments: json.RawMessage(`{}`)})
	}

	base := call()
	if base.IsError {
		t.Fatalf("baseline todo_list failed: %+v", base)
	}
	if len(base.Content) != 1 {
		t.Fatalf("baseline result must have exactly one block, got %d: %+v", len(base.Content), base.Content)
	}
	baseText := base.Content[0].Text
	if !strings.Contains(baseText, "Owner notice baseline todo") {
		t.Fatalf("baseline todo_list must list the created todo: %q", baseText)
	}

	now := time.Now().UTC()
	seedRelayQueue(t, s, "conv1",
		relayMsg{From: "conv-agent", Tool: "conversation_send", At: now, Text: "plain relay must not annotate"},
		ownerQuoteRelay(now.Add(-time.Minute), "Main conversation", "Use the new endpoint before writing."),
	)

	withNotice := call()
	if withNotice.IsError {
		t.Fatalf("todo_list with queued notice failed: %+v", withNotice)
	}
	if len(withNotice.Content) != 2 {
		t.Fatalf("expected two content blocks, got %d: %+v", len(withNotice.Content), withNotice.Content)
	}
	if withNotice.Content[0].Text != baseText {
		t.Fatalf("Content[0].Text must be byte-identical to the unannotated result\nbefore: %q\nafter:  %q",
			baseText, withNotice.Content[0].Text)
	}
	if !strings.Contains(withNotice.Content[0].Text, "Owner notice baseline todo") {
		t.Fatalf("Content[0].Text must remain the untouched todo list: %q", withNotice.Content[0].Text)
	}
	if withNotice.Content[1].Type != "text" || !strings.HasPrefix(withNotice.Content[1].Text, ownerNoticePrefix) {
		t.Fatalf("second block must be the owner notice text: %+v", withNotice.Content[1])
	}
	if len(withNotice.Content[1].Text) > ownerNoticeBlockMaxBytes {
		t.Fatalf("notice block too large: %d", len(withNotice.Content[1].Text))
	}

	// Dedup through the full tool path: the next call returns the single original block again.
	again := call()
	if len(again.Content) != 1 {
		t.Fatalf("after announcement the next call must be unchanged (one block), got %d: %+v",
			len(again.Content), again.Content)
	}
	if again.Content[0].Text != baseText {
		t.Fatalf("deduped call changed Content[0]: %q", again.Content[0].Text)
	}

	// A queue with only ordinary relays leaves the tool result exactly one block.
	s2, _ := newQuietService(t)
	seedRelayQueue(t, s2, "conv1", relayMsg{From: "a", Tool: "conversation_send", At: now, Text: "ordinary"})
	plain := s2.Tool(ctx, ToolCall{MachineID: "server", SessionID: "conv1", Name: "todo_list",
		Arguments: json.RawMessage(`{}`)})
	if len(plain.Content) != 1 {
		t.Fatalf("plain relay queue must not add a block, got %d: %+v", len(plain.Content), plain.Content)
	}
}
