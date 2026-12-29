package kb

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func readSourceEvents(t *testing.T, s *Store) []kbwire.DurableEvent {
	t.Helper()
	events, err := s.SourceEventReceipts(0, kbwire.SourceEventPageMost)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestDurableEventRecoversAfterFileCommitBeforeDBAppend(t *testing.T) {
	for _, stop := range []string{"before-receipt", "after-receipt"} {
		t.Run(stop, func(t *testing.T) {
			s, err := NewStoreWithEvents(t.TempDir(), func() bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			boom := errors.New("interrupted receipt")
			s.ingestWrite = func(path string, raw []byte) error {
				if filepath.Dir(path) == s.sourceEventPath() {
					if stop == "after-receipt" {
						if err := archiveWrite(path, raw); err != nil {
							return err
						}
					}
					return boom
				}
				return archiveWrite(path, raw)
			}
			e := &Engine{Store: s}
			m := SourceMessage{ID: "m1", SenderName: "Example", Text: "synthetic private body", At: time.Now().UTC().Add(-time.Minute)}
			src := named("example")
			chat := SourceChat{ID: "thread", Kind: "group"}
			_, err = e.Ingest(t.Context(), src, chat, []SourceMessage{m})
			if !errors.Is(err, boom) {
				t.Fatalf("expected the crash seam, got %v", err)
			}
			id := ChatID(src.Name(), chat.ID)
			journal := s.path(KindChat, id, ingestJournal)
			var intent ingestIntent
			if ok, err := readJSON(journal, &intent); err != nil || !ok || intent.Event == nil {
				t.Fatalf("missing event intent: %v, %v", ok, err)
			}
			assertArchiveCounts(t, s, id, 1, 1)
			reopened, err := NewStoreWithEvents(s.Dir, func() bool { return true })
			if err != nil {
				t.Fatal(err)
			}
			events := readSourceEvents(t, reopened)
			if len(events) != 1 || events[0].EventID != intent.Event.EventID || events[0].Position != 1 {
				t.Fatalf("recovered receipts: %+v", events)
			}
			if status, err := verifySourceRef(reopened, events[0].SourceRefs[0]); status != kbwire.SourceAvailable || err != nil {
				t.Fatalf("recovered reference: %s, %v", status, err)
			}
			entries, err := os.ReadDir(reopened.sourceEventPath())
			if err != nil || len(entries) != 1 {
				t.Fatalf("receipt files: %v, %v", entries, err)
			}
			raw, err := os.ReadFile(filepath.Join(reopened.sourceEventPath(), entries[0].Name()))
			if err != nil || bytes.Contains(raw, []byte(m.Text)) {
				t.Fatalf("receipt contains original content or unreadable: %v", err)
			}
			if n, err := (&Engine{Store: reopened}).Ingest(context.Background(), src, chat, []SourceMessage{m}); n != 0 || err != nil {
				t.Fatalf("duplicate ingest: %d, %v", n, err)
			}
			assertArchiveCounts(t, reopened, id, 1, 1)
			if got := readSourceEvents(t, reopened); len(got) != 1 {
				t.Fatalf("replayed revision: %+v", got)
			}
			if _, err := os.Stat(journal); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("recovery left the intent: %v", err)
			}
		})
	}
}

func TestDurableSourceUpdateCreatesOnlyNewRevision(t *testing.T) {
	s, err := NewStoreWithEvents(t.TempDir(), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	src := named("example")
	chat := SourceChat{ID: "thread", Kind: "group"}
	m := SourceMessage{ID: "m1", Text: "first", At: time.Now().UTC().Add(-time.Hour)}
	ingest := func(messages []SourceMessage, expected int) {
		t.Helper()
		if n, err := e.Ingest(t.Context(), src, chat, messages); n != expected || err != nil {
			t.Fatalf("ingest: %d, %v", n, err)
		}
	}
	ingest([]SourceMessage{m}, 1)
	ingest([]SourceMessage{m}, 0)
	stored := mustChat(t, e, ChatID(src.Name(), chat.ID))
	stored.OneLine = "Generated description"
	if err := s.putChatCompression(stored); err != nil {
		t.Fatal(err)
	}
	chat.State = kbwire.ChatClosed
	ingest(nil, 0)
	if got := mustChat(t, e, stored.ID); got.State != chat.State || got.OneLine != stored.OneLine {
		t.Fatalf("source update lost archive or compression metadata: state %q, description %q", got.State, got.OneLine)
	}
	ingest(nil, 0)
	m.ID, m.Text = "m2", "second"
	ingest([]SourceMessage{m}, 1)
	events := readSourceEvents(t, s)
	if len(events) != 3 || events[0].Kind != kbwire.SourceCommitted || events[1].Kind != kbwire.SourceUpdated || events[2].Kind != kbwire.SourceUpdated {
		t.Fatalf("events: %+v", events)
	}
	first := events[0].SourceRefs[0]
	for i, event := range events {
		ref := event.SourceRefs[0]
		if ref.SourceID != first.SourceID || ref.SourceEpoch != first.SourceEpoch || event.Position != kbwire.EventPosition(i+1) {
			t.Fatalf("unstable identity: %+v", ref)
		}
		if i != 0 && ref.SourceRevision == events[i-1].SourceRefs[0].SourceRevision {
			t.Fatal("a new commit reused the previous revision")
		}
	}
	if status, err := verifySourceRef(s, first); status != kbwire.SourceSuperseded || err != nil {
		t.Fatalf("old day revision: %s, %v", status, err)
	}
	current := events[2].SourceRefs[0]
	if status, err := verifySourceRef(s, current); status != kbwire.SourceAvailable || err != nil {
		t.Fatalf("current revision: %s, %v", status, err)
	}
	forged := current
	forged.SourceRevision = "unknown-revision"
	if status, err := verifySourceRef(s, forged); status != kbwire.SourceUnverified || err != nil {
		t.Fatalf("reference without a commit receipt: %s, %v", status, err)
	}
	saved, _ := s.Chat(string(current.ChatID))
	saved.SourceRevision = first.SourceRevision
	saved.SourceEpoch = ""
	if err := s.PutChat(saved); err != nil || saved.SourceRevision != current.SourceRevision || saved.SourceEpoch != current.SourceEpoch {
		t.Fatalf("a metadata write overwrote archive identity: %v", err)
	}
	if err := os.RemoveAll(s.path(KindChat, string(first.ChatID))); err != nil {
		t.Fatal(err)
	}
	if status, err := verifySourceRef(s, current); status != kbwire.SourceUnavailable || err != nil {
		t.Fatalf("deleted source: %s, %v", status, err)
	}
	ingest([]SourceMessage{m}, 1)
	last := readSourceEvents(t, s)[3].SourceRefs[0]
	if last.SourceID != first.SourceID || last.SourceEpoch == first.SourceEpoch {
		t.Fatalf("recreated source identity: %+v", last)
	}
	if status, err := verifySourceRef(s, current); status != kbwire.SourceUnavailable || err != nil {
		t.Fatalf("deleted epoch reappeared: %s, %v", status, err)
	}
}

func verifySourceRef(s *Store, ref kbwire.DurableSourceRef) (kbwire.SourceAvailability, error) {
	_, _, status, err := s.ReadSourceRef(ref)
	return status, err
}

func TestChatEpochAfterLegacyArchiveRewrite(t *testing.T) {
	s, err := NewStoreWithEvents(t.TempDir(), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	src, sc := named("example"), SourceChat{ID: "thread", Kind: "group"}
	id := ChatID(src.Name(), sc.ID)
	ingest := func(mid string, days int) {
		t.Helper()
		if n, err := e.Ingest(t.Context(), src, sc, []SourceMessage{{ID: mid, Text: mid, At: time.Now().AddDate(0, 0, -days)}}); err != nil || n != 1 {
			t.Fatalf("ingest %d %v", n, err)
		}
	}
	ingest("one", 3)
	first := mustChat(t, e, id)
	// Before archive events, saveArchived and compression used PutChat.
	// Reproduce the old typed projection and whole-file replacement.
	rewrite := func() {
		fields := entityMap(mustChat(t, e, id))
		delete(fields, "source_epoch")
		delete(fields, "source_revision")
		if err := writeJSON(s.entityPath(KindChat, id), fields); err != nil {
			t.Fatal(err)
		}
	}
	rewrite()
	ingest("two", 2)
	if got := mustChat(t, e, id); got.SourceEpoch != first.SourceEpoch || got.SourceRevision == first.SourceRevision {
		t.Fatal("legacy snapshot rotated a live chat")
	}
	rewrite()
	// A changed day (for example after rezoning) no longer proves continuity.
	day := readSourceEvents(t, s)[1].SourceRefs[0].Day
	if err := archiveWrite(s.path(KindChat, id, "messages", day+".md"), []byte("changed\n")); err != nil {
		t.Fatal(err)
	}
	ingest("three", 1)
	refs := readSourceEvents(t, s)[2].SourceRefs
	if len(refs) != 3 || refs[0].SourceEpoch == first.SourceEpoch {
		t.Fatalf("replacement refs: %+v", refs)
	}
	for _, ref := range refs {
		if status, err := verifySourceRef(s, ref); status != kbwire.SourceAvailable || err != nil {
			t.Fatal(status, err)
		}
	}
}

func TestChatFirstEnrollmentDoesNotBackfillHistory(t *testing.T) {
	enabled := false
	s, err := NewStoreWithEvents(t.TempDir(), func() bool { return enabled })
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	src, sc := named("example"), SourceChat{ID: "thread", Kind: "group"}
	now := time.Now()
	for i, mid := range []string{"old", "new"} {
		enabled = i == 1
		if n, err := e.Ingest(t.Context(), src, sc, []SourceMessage{{ID: mid, Text: mid, At: now.AddDate(0, 0, i-2)}}); n != 1 || err != nil {
			t.Fatal(n, err)
		}
	}
	events := readSourceEvents(t, s)
	if len(events) != 1 || len(events[0].SourceRefs) != 1 || events[0].SourceRefs[0].EpochStart {
		t.Fatalf("unexpected historical replay: %+v", events)
	}
}

func TestChatReceiptKeepsArchiveOffset(t *testing.T) {
	s, err := NewStoreWithEvents(t.TempDir(), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Asia/Kathmandu")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Rezone(zone); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	if n, err := e.Ingest(t.Context(), named("example"), SourceChat{ID: "thread", Kind: "group"}, []SourceMessage{{ID: "one", Text: "sample", At: time.Now()}}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	events, err := s.SourceEventReceipts(0, 1)
	if err != nil || len(events) != 1 {
		t.Fatal(events, err)
	}
	for _, ref := range events[0].SourceRefs {
		if _, offset := ref.ObservedAt.Zone(); offset != 20700 {
			t.Fatal(ref.ObservedAt)
		}
	}
}

func TestMemoryDocumentAndSummaryReceiptOffsets(t *testing.T) {
	s, err := NewStoreWithEvents(t.TempDir(), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Rezone(zone); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	doc, err := e.PutUserDoc(kbwire.DocWrite{ID: "remember-test-pref", Title: "Preference", Summary: "Brief", Body: "Prefer brief replies.", Tags: RememberTags}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err = e.PublishRemember(string(doc.ID)); err != nil {
		t.Fatal(err)
	}
	if err = s.PutChat(&Chat{ID: "example", Source: "example", Name: "Example"}); err != nil {
		t.Fatal(err)
	}
	if err = s.PutSummary(KindChat, "example", "Example summary"); err != nil {
		t.Fatal(err)
	}
	if err = s.publishSummary(KindChat, "example", "Example summary"); err != nil {
		t.Fatal(err)
	}
	events := readSourceEvents(t, s)
	if len(events) != 2 {
		t.Fatal(len(events))
	}
	for _, event := range events {
		ref := event.SourceRefs[0]
		if _, offset := ref.ObservedAt.Zone(); offset != 8*3600 {
			t.Fatal(ref.ObservedAt)
		}
		if ref.Kind == kbwire.SourceSummary {
			m, status, err := s.ReadSummaryRef(ref)
			if err != nil || status != kbwire.SourceAvailable || m.Ref.ObservedAt.Format(time.RFC3339Nano) != ref.ObservedAt.Format(time.RFC3339Nano) {
				t.Fatal(status, err, m.Ref.ObservedAt)
			}
		}
	}
}
