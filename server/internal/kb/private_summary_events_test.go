package kb

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestPrivateSummaryRevisions(t *testing.T) {
	for _, kind := range []string{KindTopic, KindDoc, KindMeeting, KindEvent, KindRecording} {
		t.Run(kind, func(t *testing.T) {
			e := kbdocTestEngine(t)
			s := e.Store
			s.RecordSourceEvents = func() bool { return true }
			id := "atlas"
			if kind == KindRecording {
				id = recID
			}
			now := time.Now().UTC()
			write := func(text string) {
				t.Helper()
				var err error
				switch kind {
				case KindTopic:
					err = s.writeTopic(&Topic{Slug: id, Name: "Research"}, topicFile{Points: []TopicPoint{{ID: "1", Text: text}}}, now)
				case KindRecording:
					_, err = e.PutExtensionRecording(extMinutesWrite(id, now.Add(-time.Hour), text), "notes", now)
				default:
					err = s.PutItem(&Item{Kind: kind, ID: id, Content: text, Summary: "Overview"})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			write("First change")
			write("First change")
			events := readSourceEvents(t, s)
			if len(events) != 1 {
				t.Fatalf("duplicate events: %d", len(events))
			}
			first := events[0].SourceRefs[0]
			k, key, ok := SummarySourceEntity(string(first.SourceID))
			if !ok || k != kind || key != id || first.Kind != kbwire.SourceSummary || events[0].Kind != kbwire.SourceUpdated {
				t.Fatal(first)
			}
			m, status, err := s.ReadSummaryRef(first)
			if err != nil || status != kbwire.SourceAvailable || !strings.Contains(m.Content, "First change") || m.SharedWithWorkers || m.Project != "" {
				t.Fatal(m, status, err)
			}
			release, err := s.ReserveRetainDispatch(m)
			if err != nil {
				t.Fatal(err)
			}
			release()
			reject := func(m kbwire.RetainMaterial) {
				t.Helper()
				if release, err := s.ReserveRetainDispatch(m); !errors.Is(err, kbwire.ErrRetainClassificationChanged) {
					if release != nil {
						release()
					}
					t.Fatal("unsafe dispatch", err)
				}
			}
			shared := m
			shared.SharedWithWorkers = true
			reject(shared)
			write("Second change")
			reject(m)
			if _, status, err := s.ReadSummaryRef(first); err != nil || status != kbwire.SourceSuperseded {
				t.Fatal(status, err)
			}
			write("First change")
			events = readSourceEvents(t, s)
			if len(events) != 3 || events[2].EventID == events[0].EventID || events[2].SourceRefs[0].SourceID != first.SourceID {
				t.Fatal(events)
			}
			if _, err := e.ApplyUser(kind, id, UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
				t.Fatal(err)
			}
			assertPrivateWithdrawal(t, s, first, 4)
			if _, status, err := s.ReadSummaryRef(events[2].SourceRefs[0]); err != nil || status != kbwire.SourceUnavailable {
				t.Fatal(status, err)
			}
		})
	}
}

func TestPrivateSummaryPolicy(t *testing.T) {
	s, err := NewStoreWithEvents(t.TempDir(), func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*Project{{Slug: "private", LocalOnly: true}, {Slug: "gone", Status: "ignored"}, {Slug: "ref", Mode: referenceOnly}, {Slug: "classified", Tagging: Tagging{SensitiveCategories: []string{"finance"}}}} {
		if err := s.PutProject(p); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{KindDoc, KindMeeting, KindEvent} {
			if err := s.PutItem(&Item{Kind: kind, ID: p.Slug, Projects: []string{p.Slug}, Content: "Restricted"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, it := range []*Item{{ID: "explicit", Sensitive: true}, {ID: "category", Category: "health"}, {ID: "unknown", Tagging: Tagging{SensitiveCategories: []string{"unknown"}}}, {ID: "remember", Writer: &DocWriter{By: UserWriter}, Tagging: Tagging{Tags: RememberTags}}} {
		it.Kind, it.Content = KindDoc, "Restricted"
		if err := s.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	if events := readSourceEvents(t, s); len(events) != 0 {
		t.Fatal(events)
	}
	for _, source := range []string{"topic:../secret", "doc:", "meeting:bad/key", "unknown:key", "recording:" + strings.Repeat("a", 119)} {
		if _, _, ok := SummarySourceEntity(source); ok {
			t.Fatal(source)
		}
	}
	if _, _, ok := SummarySourceEntity("meeting:" + strings.Repeat("a", 120)); !ok {
		t.Fatal("128-byte ID rejected")
	}
}

func TestPrivateRecordingCommitAndSummary(t *testing.T) {
	e := kbdocTestEngine(t)
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	kbdocSeed(t, e, recID, time.Now(), "First transcript")
	if events := readSourceEvents(t, s); len(events) != 0 {
		t.Fatal("transcript published without summary", events)
	}
	c := kbdoc.Commit{DomainID: kbdoc.DomainID(recID), BaseRevision: 1, IdempotencyKey: "second", Docs: []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("Second transcript")}, {Kind: kbdoc.DocSummary, Content: []byte("Grouped summary")}}}
	for range 2 {
		if _, err := e.KBDoc().CommitDomain(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	events := readSourceEvents(t, s)
	if len(events) != 1 {
		t.Fatal(events)
	}
	m, status, err := s.ReadSummaryRef(events[0].SourceRefs[0])
	if err != nil || status != kbwire.SourceAvailable || m.Content != "Grouped summary" {
		t.Fatal(m, status, err)
	}
	for range 2 {
		if err := s.PutSummary(KindRecording, recID, "Updated summary"); err != nil {
			t.Fatal(err)
		}
	}
	if len(readSourceEvents(t, s)) != 2 {
		t.Fatal("expected one background summary revision")
	}
}

func TestPrivateSummaryOwnerEdit(t *testing.T) {
	e := kbdocTestEngine(t)
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	create := true
	u := UserUpdate{Update: Update{Name: "Initial"}, Create: &create, NotOwner: true}
	if _, err := e.ApplyUserWithRetain(KindTopic, "atlas", u); err != nil {
		t.Fatal(err)
	}
	if len(readSourceEvents(t, s)) != 0 {
		t.Fatal("non-owner published a topic")
	}
	if _, err := e.ApplyUserWithRetain(KindTopic, "atlas", UserUpdate{Update: Update{Note: "Local edit"}, LocalOnly: true}); err != nil {
		t.Fatal(err)
	}
	if len(readSourceEvents(t, s)) != 0 {
		t.Fatal("local edit published")
	}
	u = UserUpdate{Update: Update{Note: "Owner edit"}, OpID: "first-edit"}
	for range 2 {
		if _, err := e.ApplyUserWithRetain(KindTopic, "atlas", u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.ApplyUser(KindTopic, "atlas", UserUpdate{Update: Update{Note: "Later change"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ApplyUserWithRetain(KindTopic, "atlas", u); err != nil {
		t.Fatal(err)
	}
	if events := readSourceEvents(t, s); len(events) != 1 {
		t.Fatal(events)
	}
	for range 2 {
		if _, err := e.ApplyUserWithRetain(KindTopic, "atlas", UserUpdate{Update: Update{Note: "Restricted edit"}, LocalOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
	events := readSourceEvents(t, s)
	if len(events) != 2 || events[1].SourceRefs[0].Digest != sourceDigest(nil) {
		t.Fatal(events)
	}
	if m, status, err := s.ReadSummaryRef(events[1].SourceRefs[0]); err != nil || status != kbwire.SourceUnavailable || m.Content != "" {
		t.Fatal(m, status, err)
	}
}

func TestPrivateDocumentWriterAndProjectRevocation(t *testing.T) {
	e := kbdocTestEngine(t)
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	project := &Project{Slug: "atlas", Name: "Atlas"}
	if err := s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	doc := DocWrite{ID: "review", Title: "Release", Body: "Updated release details", Summary: "Scope", Projects: []string{"atlas"}}
	for range 2 {
		if _, err := e.PutUserDoc(doc, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	events := readSourceEvents(t, s)
	if len(events) != 1 {
		t.Fatal(events)
	}
	m, status, err := s.ReadSummaryRef(events[0].SourceRefs[0])
	if err != nil || status != kbwire.SourceAvailable || m.Content != "Scope\n\nUpdated release details" {
		t.Fatal(m, status, err)
	}
	project.LocalOnly = true
	if err := s.PutProject(project); err != nil {
		t.Fatal(err)
	}
	if release, err := s.ReserveRetainDispatch(m); !errors.Is(err, kbwire.ErrRetainClassificationChanged) {
		if release != nil {
			release()
		}
		t.Fatal("local-only project escaped", err)
	}
}

func assertPrivateWithdrawal(t *testing.T, s *Store, prior kbwire.DurableSourceRef, want int) {
	t.Helper()
	events := readSourceEvents(t, s)
	if len(events) != want {
		t.Fatalf("got %d receipts, want %d", len(events), want)
	}
	last := events[want-1]
	ref := last.SourceRefs[0]
	if ref.SourceID != prior.SourceID || ref.SourceEpoch != prior.SourceEpoch || ref.Digest != sourceDigest(nil) || !strings.HasPrefix(string(ref.SourceRevision), "withdraw-") || last.EventID != sourceEventID(ref) {
		t.Fatal("invalid withdrawal", last)
	}
	if m, status, err := s.ReadSummaryRef(ref); err != nil || status != kbwire.SourceUnavailable || m.Content != "" {
		t.Fatal(status, err)
	}
}

func TestPrivateItemEmptyAndDeleted(t *testing.T) {
	for _, kind := range []string{KindMeeting, KindEvent, KindDoc} {
		t.Run(kind, func(t *testing.T) {
			e := kbdocTestEngine(t)
			s := e.Store
			s.RecordSourceEvents = func() bool { return true }
			it := &Item{Kind: kind, ID: "entry", Title: "Review", Source: "calendar"}
			if kind != KindDoc {
				it.Content = "   "
				if err := s.PutItem(it); err != nil {
					t.Fatal(err)
				}
				if len(readSourceEvents(t, s)) != 0 {
					t.Fatal("title-only item published")
				}
			}
			it.Content = "Body"
			if err := s.PutItem(it); err != nil {
				t.Fatal(err)
			}
			first := readSourceEvents(t, s)[0].SourceRefs[0]
			if kind != KindDoc {
				it.Content = ""
				for range 2 {
					if err := s.PutItem(it); err != nil {
						t.Fatal(err)
					}
				}
				assertPrivateWithdrawal(t, s, first, 2)
				it.Summary = "Summary only"
				if err := s.PutItem(it); err != nil {
					t.Fatal(err)
				}
			}
			before := readSourceEvents(t, s)
			if _, err := e.ForgetSource("calendar"); err != nil {
				t.Fatal(err)
			}
			assertPrivateWithdrawal(t, s, first, len(before)+1)
		})
	}
}

func TestPrivateRecordingMinutesAndDeletion(t *testing.T) {
	e := kbdocTestEngine(t)
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	now := time.Now()
	w := extMinutesWrite(recID, now.Add(-time.Hour), "Approved minutes")
	w.Transcript = []RecordingSegment{{Start: 0, End: 5, Text: "Transcript must stay local"}}
	if _, err := e.PutExtensionRecording(w, "notes", now); err != nil {
		t.Fatal(err)
	}
	events := readSourceEvents(t, s)
	if len(events) != 1 {
		t.Fatal(events)
	}
	first := events[0].SourceRefs[0]
	if m, _, err := s.ReadSummaryRef(first); err != nil || strings.TrimSpace(m.Content) != "Approved minutes" {
		t.Fatal(m, err)
	}
	if _, err := e.DeleteRecording(recID, now); err != nil {
		t.Fatal(err)
	}
	assertPrivateWithdrawal(t, s, first, 2)
}
