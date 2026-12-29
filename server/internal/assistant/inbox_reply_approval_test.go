//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Existing Inbox and supervisor entry points keep these tests compilable when
// the production change is removed for the red regression check.
func TestInboxReplyApprovalOverdueNeedsYou(t *testing.T) {
	h := newInboxHub(t)
	holdDigest(h.Service)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	it := &InboxItem{ID: "approval-example", Source: "example", Account: "owner", Last: "message-1",
		Title: "Example question", Sender: "Example sender", Tier: TierAction, StartedAt: now.Add(-20 * time.Hour),
		UpdatedAt: now.Add(-20 * time.Hour), Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "Here is the prepared answer.", At: now.Add(-4 * time.Hour)},
		Connector: &InboxConnector{Thread: "thread-1", URL: "https://example.com/messages/1", CanReply: true}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	ctx := context.Background()
	h.Service.superviseWatch(ctx, now.Add(-time.Nanosecond))
	if it.Urgent {
		t.Fatal("draft became overdue before its four-hour threshold")
	}
	h.Service.superviseWatch(ctx, now)
	if !it.Urgent || it.Section() != StatusAction || it.NowKey() != NowConfirmReply {
		t.Fatalf("overdue draft was not actionable in its existing Needs you home: %+v", it.Listed())
	}
	if it.Suggestion.Text != "Here is the prepared answer." || !strings.Contains(it.Suggestion.Note, "20") {
		t.Fatalf("draft was changed or did not show how long the other person waited: %+v", it.Suggestion)
	}
	last := it.Chain[len(it.Chain)-1]
	if last.Link == nil || last.Link.URL != it.Connector.URL || !strings.Contains(last.Text, "20") {
		t.Fatalf("reminder omitted original-message link/wait: %+v", last)
	}
	before := len(it.Chain)
	h.f.mu.Lock()
	pushes := len(h.f.pushes)
	h.f.mu.Unlock()
	if pushes != 1 {
		t.Fatalf("overdue draft sent %d owner notifications, want 1", pushes)
	}
	h.Service.superviseWatch(ctx, now.Add(time.Hour))
	if len(it.Chain) != before {
		t.Fatal("unchanged pending draft was reminded twice")
	}
	h.f.mu.Lock()
	if len(h.f.pushes) != pushes {
		t.Error("unchanged draft sent another owner notification")
	}
	h.f.mu.Unlock()
}

func TestInboxReplyApprovalRetriesNotificationWithoutDuplicatingRequest(t *testing.T) {
	h := newInboxHub(t)
	holdDigest(h.Service)
	ctx := context.Background()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	it := &InboxItem{ID: "approval-retry", Source: "example", Tier: TierAction, Last: "a",
		UpdatedAt: now.Add(-20 * time.Hour), Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "Draft", At: now.Add(-5 * time.Hour)}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	h.f.mu.Lock()
	h.f.failNotify = 1
	h.f.mu.Unlock()
	h.Service.superviseWatch(ctx, now)
	chain := len(it.Chain)
	h.Service.superviseWatch(ctx, now.Add(time.Minute))
	h.f.mu.Lock()
	pushes := len(h.f.pushes)
	h.f.mu.Unlock()
	if pushes != 1 || len(it.Chain) != chain || it.Suggestion.Text != "Draft" {
		t.Fatalf("retry duplicated the request or lost its notification: pushes=%d chain=%d/%d", pushes, chain, len(it.Chain))
	}
	// Replacement gets its own four-hour window; the old receipt cannot silence it.
	h.Service.inbox.Hold()
	it.Suggestion = &InboxSuggestion{Version: 2, Kind: SuggestReply, Text: "Revised draft", At: now}
	h.Service.inbox.Release()
	h.Service.superviseWatch(ctx, now.Add(4*time.Hour-time.Nanosecond))
	if len(it.Chain) != chain-1 || it.Urgent {
		t.Fatal("replacement inherited the old suggestion's deadline")
	}
	h.Service.superviseWatch(ctx, now.Add(4*time.Hour))
	if len(it.Chain) != chain {
		t.Fatal("old reminder receipt suppressed the replacement's reminder")
	}
}

func TestInboxReplyApprovalReceiptSurvivesManagerReconstruction(t *testing.T) {
	ctx := context.Background()
	database := taskRecoveryDatabase(t)
	s, f := newQuietServiceOn(t, database)
	holdDigest(s)
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	it := &InboxItem{ID: "approval-persisted", Source: "example", Tier: TierAction, Last: "a",
		UpdatedAt: now.Add(-20 * time.Hour), Suggestion: &InboxSuggestion{
			Version: 1, Kind: SuggestReply, Text: "Saved draft", At: now.Add(-5 * time.Hour)},
		Connector: &InboxConnector{Thread: "original", URL: "https://example.com/messages/1"}}
	s.inbox.Hold()
	s.inbox.look().Items()[it.ID] = it
	s.inbox.Release()
	if failed := s.saveInbox(ctx, []*InboxItem{it}); failed[it.ID] {
		t.Fatal("could not prepare the stored Inbox item")
	}
	s.superviseWatch(ctx, now)
	f.mu.Lock()
	pushes := len(f.pushes)
	f.mu.Unlock()
	if pushes != 1 {
		t.Fatalf("initial overdue notification count = %d, want 1", pushes)
	}
	restarted, nextHub := newQuietServiceOn(t, database)
	holdDigest(restarted)
	if err := restarted.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	restarted.superviseWatch(ctx, now.Add(time.Hour))
	restarted.inbox.Hold()
	recovered := restarted.inbox.look().Items()[it.ID]
	if recovered == nil || !recovered.Urgent || recovered.Suggestion == nil ||
		recovered.Suggestion.Text != "Saved draft" || !strings.Contains(recovered.Suggestion.Note, "20") {
		t.Errorf("restart lost the urgent pending draft or its source wait: %+v", recovered)
	}
	restarted.inbox.Release()
	nextHub.mu.Lock()
	if len(nextHub.pushes) != 0 {
		t.Error("restart notified again for the same persisted suggestion")
	}
	nextHub.mu.Unlock()
}

func TestInboxReplyApprovalSkipsResolvedAndUnrelatedDrafts(t *testing.T) {
	for _, name := range []string{"sent", "dismissed", "merged", "agent", "conclusion", "noise", "future", "no timestamp"} {
		t.Run(name, func(t *testing.T) {
			h := newInboxHub(t)
			holdDigest(h.Service)
			if err := h.Service.inboxReady(context.Background()); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			it := &InboxItem{ID: "approval-example", Source: "example", Tier: TierAction,
				Suggestion: &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Draft", At: now.Add(-5 * time.Hour)}}
			switch name {
			case "sent":
				it.DoneAt = &now
			case "dismissed":
				it.Suggestion = nil
			case "merged":
				it.MergedInto = "survivor"
			case "agent":
				it.Suggestion.Kind = SuggestAgent
			case "conclusion":
				it.Suggestion.Kind = SuggestConclusion
			case "noise":
				it.Tier = TierNoise
			case "future":
				it.Suggestion.At = now.Add(time.Hour)
			case "no timestamp":
				it.Suggestion.At = time.Time{}
			}
			h.Service.inbox.Hold()
			h.Service.inbox.look().Items()[it.ID] = it
			h.Service.inbox.Release()
			h.Service.superviseWatch(context.Background(), now)
			if it.Urgent {
				t.Fatalf("%s acquired an obsolete reply reminder", name)
			}
		})
	}
}

// Block one row write after saveInbox has snapshotted it. A newer mutation can
// arrive under inbox.mu while that write is in flight, before its failed undo.
type approvalBlockedWrite struct {
	mem              *inboxMemStore // the store's rows
	entered, release chan struct{}
}

func approvalBlockedFixture(t *testing.T, blockAt int32) (*Service, *fakeHub, *InboxItem, *approvalBlockedWrite, time.Time) {
	t.Helper()
	st := &approvalBlockedWrite{mem: newInboxMemStore(), entered: make(chan struct{}), release: make(chan struct{})}
	var calls atomic.Int32
	s, f := newQuietServiceOn(t, &inboxOver{inboxMemStore: st.mem, putInboxItem: func(ctx context.Context, id string, raw []byte, at time.Time, done *time.Time) error {
		if calls.Add(1) == blockAt {
			close(st.entered)
			<-st.release
			return errors.New("synthetic reminder row failure")
		}
		return st.mem.PutInboxItem(ctx, id, raw, at, done)
	}})
	holdDigest(s)
	if err := s.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitNeedsYouIdle(t, s)
	now := time.Now().UTC()
	it := &InboxItem{ID: "approval-concurrent", Source: "example", Tier: TierAction, Last: "a",
		Reason: "Original reason", UpdatedAt: now.Add(-20 * time.Hour),
		Suggestion: &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: "Original draft",
			Note: "Original note", At: now.Add(-5 * time.Hour)}}
	s.inbox.Hold()
	s.inbox.look().Items()[it.ID] = it
	s.inbox.Release()
	return s, f, it, st, now
}

func approvalAwaitWrite(t *testing.T, st *approvalBlockedWrite) {
	t.Helper()
	select {
	case <-st.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("reminder did not reach its row write")
	}
}

func TestInboxReplyApprovalFailedSavePreservesReplacement(t *testing.T) {
	for _, change := range []string{"suggestion pointer", "suggestion value", "receipt pointer", "receipt value", "chain entry", "new version", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			s, f, it, st, now := approvalBlockedFixture(t, 1)
			done := make(chan struct{})
			go func() {
				s.checkInboxReplyApprovals(context.Background(), now)
				close(done)
			}()
			approvalAwaitWrite(t, st)
			s.inbox.Hold()
			switch change {
			case "suggestion pointer":
				g := *it.Suggestion
				it.Suggestion = &g
			case "suggestion value":
				it.Suggestion.Text, it.Suggestion.Note = "New draft", "New explanation"
				it.Urgent, it.Reason = false, "New reason"
			case "receipt pointer":
				r := *it.ReplyApproval
				it.ReplyApproval = &r
			case "receipt value":
				it.ReplyApproval.Explanation = "A newer receipt explanation"
			case "chain entry":
				it.Chain[len(it.Chain)-1].Text = "A newer check"
			case "new version":
				it.Suggestion = &InboxSuggestion{Version: 2, Kind: SuggestReply, Text: "New draft", Note: "New note", At: now}
			}
			want, _ := json.Marshal(it)
			g, receipt := it.Suggestion, it.ReplyApproval
			s.inbox.Release()
			close(st.release)
			<-done
			s.inbox.Hold()
			got, _ := json.Marshal(it)
			if change == "unchanged" {
				if it.ReplyApproval != nil || it.Urgent || it.Reason != "Original reason" || it.Suggestion.Note != "Original note" {
					t.Error("the reminder's own failed write was not rolled back")
				}
			} else if string(got) != string(want) || it.Suggestion != g || it.ReplyApproval != receipt {
				t.Errorf("failed old save overwrote newer %s:\nwant %s\n got %s", change, want, got)
			}
			s.inbox.Release()
			f.mu.Lock()
			if len(f.pushes) != 0 {
				t.Error("an unpersisted or replaced reminder notified the owner")
			}
			f.mu.Unlock()
			if failed := s.saveInbox(context.Background(), []*InboxItem{it}); failed[it.ID] {
				t.Fatal("the replacement could not be saved after the failed write")
			}
		})
	}
}

func TestInboxReplyApprovalNotificationUndoPreservesReplacement(t *testing.T) {
	for _, change := range []string{"replacement", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			s, _, it, st, now := approvalBlockedFixture(t, 2)
			done := make(chan struct{})
			go func() {
				s.checkInboxReplyApprovals(context.Background(), now)
				close(done)
			}()
			approvalAwaitWrite(t, st)
			s.inbox.Hold()
			if change == "replacement" {
				g, receipt := *it.Suggestion, *it.ReplyApproval
				it.Suggestion, it.ReplyApproval = &g, &receipt
			}
			want, _ := json.Marshal(it)
			s.inbox.Release()
			close(st.release)
			<-done
			got, _ := json.Marshal(it)
			if change == "replacement" && (string(got) != string(want) || !it.ReplyApproval.Notified) {
				t.Errorf("failed notification receipt save overwrote a newer receipt:\nwant %s\n got %s", want, got)
			} else if change == "unchanged" && it.ReplyApproval.Notified {
				t.Error("the failed notification receipt was not undone for retry")
			}
		})
	}
}

func TestInboxReplyApprovalStaleUndoPreservesReplacement(t *testing.T) {
	for _, change := range []string{"replacement", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			s, _, it, st, _ := approvalBlockedFixture(t, 1)
			it.ReplyApproval = &inboxReplyApproval{Version: 0, PreviousReason: it.Reason, Explanation: "Old reminder"}
			it.Urgent, it.Reason = true, "Old reminder"
			original := it.ReplyApproval
			done := make(chan struct{})
			go func() {
				s.inbox.OverdueReplies(context.Background(), time.Time{})
				close(done)
			}()
			approvalAwaitWrite(t, st)
			s.inbox.Hold()
			if change == "replacement" {
				g := *it.Suggestion
				g.Note = "New draft explanation"
				it.Suggestion = &g
			}
			want, _ := json.Marshal(it)
			s.inbox.Release()
			close(st.release)
			<-done
			got, _ := json.Marshal(it)
			if change == "replacement" && (string(got) != string(want) || it.ReplyApproval != nil) {
				t.Errorf("failed stale cleanup restored an old receipt over a replacement:\nwant %s\n got %s", want, got)
			} else if change == "unchanged" && (it.ReplyApproval != original || !it.Urgent ||
				it.Reason != "Old reminder" || it.Suggestion.Note != "Original note") {
				t.Error("the failed stale cleanup was not undone on its unchanged row")
			}
		})
	}
}
