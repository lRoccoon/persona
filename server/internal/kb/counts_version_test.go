package kb

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestStoreCountsVersionTracksCountAffectingMutations(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	assertBumped := func(label string, fn func()) {
		t.Helper()
		before := st.CountsVersion()
		fn()
		if after := st.CountsVersion(); after <= before {
			t.Fatalf("%s did not advance CountsVersion: before=%d after=%d", label, before, after)
		}
	}
	assertUnchanged := func(label string, fn func()) {
		t.Helper()
		before := st.CountsVersion()
		fn()
		if after := st.CountsVersion(); after != before {
			t.Fatalf("%s unexpectedly advanced CountsVersion: before=%d after=%d", label, before, after)
		}
	}

	// Creations across entity kinds advance CountsVersion.
	assertBumped("create project", func() {
		if err := st.PutProject(&Project{Slug: "alpha", Name: "Alpha"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("create chat via PutChat", func() {
		if err := st.PutChat(&Chat{ID: "src-c1", Source: "src", SourceID: "c1", Kind: "group", Name: "Team"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("create person", func() {
		if err := st.PutPerson(&Person{ID: "src-u1", Source: "src", Name: "Alex"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("create titled doc", func() {
		if err := st.PutItem(&Item{Kind: KindDoc, Source: "src", ID: "d1", Title: "Design"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("create meeting", func() {
		if err := st.PutItem(&Item{Kind: KindMeeting, Source: "src", ID: "mtg-1", Title: "Weekly Sync", At: now}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("update meeting metadata", func() {
		if err := st.PutItem(&Item{Kind: KindMeeting, Source: "src", ID: "mtg-1", Title: "Weekly Sync Updated", At: now.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
	})

	// Topic visibility depends on Points > 0: create (0 points), flip 0 -> 1 bumps, 1 -> 2 unchanged, 2 -> 0 bumps.
	topic := &Topic{Slug: "perf", Name: "Performance"}
	assertBumped("create topic", func() {
		if err := st.writeTopic(topic, topicFile{}, now); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("topic 0 -> 1 points", func() {
		if err := st.writeTopic(topic, topicFile{Points: []TopicPoint{{ID: "p1", Text: "Point one"}}}, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("topic 1 -> 2 points stays visible", func() {
		if err := st.writeTopic(topic, topicFile{Points: []TopicPoint{{ID: "p1", Text: "Point one"}, {ID: "p2", Text: "Point two"}}}, now.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("topic 2 -> 0 points hides topic", func() {
		if err := st.writeTopic(topic, topicFile{}, now.Add(3*time.Second)); err != nil {
			t.Fatal(err)
		}
	})

	// commitIngest: creating a new chat advances CountsVersion; appending messages to an existing chat does not.
	ingestChat := &Chat{ID: "src-c2", Source: "src", SourceID: "c2", Kind: "group", Name: "Alerts"}
	assertBumped("commitIngest creates new chat", func() {
		line := ingestLine{Line: Line{At: now, Sender: "Alex", Text: "First message"}}
		if err := st.commitIngest(ingestChat, []ingestLine{line}, archiveDelta[messageReceiptEntries]{}, false, ""); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("commitIngest appends to existing chat", func() {
		line := ingestLine{Line: Line{At: now.Add(time.Minute), Sender: "Alex", Text: "Second message"}}
		if err := st.commitIngest(ingestChat, []ingestLine{line}, archiveDelta[messageReceiptEntries]{}, false, ""); err != nil {
			t.Fatal(err)
		}
	})

	recID := "11111111-1111-4111-8111-111111111111"
	assertBumped("create recording", func() {
		if _, err := e.PutRecording(recID, recUpload(1, now, true, "hello"), now); err != nil {
			t.Fatal(err)
		}
	})

	// Non-count-affecting updates on existing entities do not advance CountsVersion.
	assertUnchanged("update existing chat metadata", func() {
		if err := st.PutChat(&Chat{ID: "src-c1", Source: "src", SourceID: "c1", Kind: "group", Name: "Team Renamed"}); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("update project goal without status change", func() {
		if err := st.PutProject(&Project{Slug: "alpha", Name: "Alpha", Goal: "Ship cleanly"}); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("update project summary", func() {
		if err := st.PutSummary(KindProject, "alpha", "# Alpha\n\nSummary body.\n"); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("update person note without status change", func() {
		if err := st.PutPerson(&Person{ID: "src-u1", Source: "src", Name: "Alex", Note: "Updated note"}); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("update titled doc note keeping non-empty title", func() {
		if err := st.PutItem(&Item{Kind: KindDoc, Source: "src", ID: "d1", Title: "Design v2", Note: "Refined"}); err != nil {
			t.Fatal(err)
		}
	})
	assertUnchanged("put moment post", func() {
		if err := st.PutMomentPost(&MomentPost{ID: "m1", Source: "src", Author: "Alex", At: now, Text: "Update"}, nil); err != nil {
			t.Fatal(err)
		}
	})

	// removeExpiredDoc removes an old unpinned doc and advances CountsVersion.
	if err := st.PutItem(&Item{Kind: KindDoc, Source: "src", ID: "expired-doc", Title: "Old Doc", At: now.AddDate(0, 0, -60)}); err != nil {
		t.Fatal(err)
	}
	assertBumped("removeExpiredDoc", func() {
		if removed, err := st.removeExpiredDoc("expired-doc", now, 30); err != nil || !removed {
			t.Fatal("expected removeExpiredDoc to remove expired-doc")
		}
	})

	// items_alias_dedup convergence removes a hollow alias stub and advances CountsVersion.
	stubID := "doc-stub-1"
	canonicalID := "doc-canonical-1"
	if err := st.PutItem(&Item{Kind: KindDoc, Source: "source-a", ID: stubID, Title: "Stub", Seen: now}); err != nil {
		t.Fatal(err)
	}
	first := kbwire.Item{
		Kind: KindDoc, ID: canonicalID, Title: "Canonical Doc",
		CanonicalKey: "source_doc:canonical-counts", At: now,
		BodyState: kbwire.BodyComplete, Content: "body one",
	}
	if _, err := e.IngestItems(context.Background(), "source-b", []kbwire.Item{first}); err != nil {
		t.Fatal(err)
	}
	assertBumped("items_alias_dedup hollow removal", func() {
		second := first
		second.Aliases = []string{stubID}
		second.Content = "body two"
		if _, err := e.IngestItems(context.Background(), "source-b", []kbwire.Item{second}); err != nil {
			t.Fatal(err)
		}
		if _, ok := st.Item(KindDoc, stubID); ok {
			t.Fatal("expected hollow stub to be removed by alias dedup")
		}
	})

	// DeleteProject and RestoreProject advance CountsVersion immediately when directories move.
	var trashEntry TrashEntry
	assertBumped("DeleteProject", func() {
		var derr error
		trashEntry, derr = e.DeleteProject("alpha", now)
		if derr != nil {
			t.Fatal(derr)
		}
	})
	assertBumped("RestoreProject", func() {
		if _, err := e.RestoreProject(trashEntry.ID); err != nil {
			t.Fatal(err)
		}
	})

	// Visibility/status flips and deletions advance CountsVersion.
	assertBumped("merge project status flip", func() {
		if err := st.PutProject(&Project{Slug: "alpha", Name: "Alpha", Status: "merged"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("ignore person status flip", func() {
		if err := st.PutPerson(&Person{ID: "src-u1", Source: "src", Name: "Alex", Status: "ignored"}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("doc title emptied", func() {
		if err := st.PutItem(&Item{Kind: KindDoc, Source: "src", ID: "d1", Title: ""}); err != nil {
			t.Fatal(err)
		}
	})
	assertBumped("delete recording", func() {
		if ok, err := e.DeleteRecording(recID, now.Add(time.Minute)); err != nil || !ok {
			t.Fatalf("DeleteRecording: ok=%v err=%v", ok, err)
		}
	})
	assertBumped("forget source", func() {
		if _, err := e.ForgetSource("src"); err != nil {
			t.Fatal(err)
		}
	})
}

// CommitDomain writes meta.json inside commitRecording while .kbdoc-commit-undo.json still shields
// concurrent readers from seeing the new domain. group.finish() must advance CountsVersion at the
// atomic journal-removal commit point so a concurrent EntryCounts scan that observed the overlaid
// before-image is invalidated and recounts the committed recording.
func TestKBDocCommitDomainCountsVersionVisibilityWindow(t *testing.T) {
	e := kbdocTestEngine(t)
	st := e.Store
	k := e.KBDoc()
	ctx := context.Background()

	// 1. Full CommitDomain path: verify group.finish() advances CountsVersion AFTER commitRecording
	// and auxiliary part writes (summary.md) have already completed.
	domainID := "22222222-2222-4222-8222-222222222222"
	var midCommitVer atomic.Uint64
	st.recordingWrite = func(path string, data []byte) error {
		if strings.HasSuffix(path, string(filepath.Separator)+"summary.md") {
			midCommitVer.Store(st.CountsVersion())
		}
		return writeRecordingFile(path, data)
	}
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:       kbdoc.DomainID(domainID),
		BaseRevision:   0,
		IdempotencyKey: "counts-vis-1",
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("hello")},
			{Kind: kbdoc.DocSummary, Content: []byte("# Summary\n")},
		},
	}); err != nil {
		t.Fatalf("CommitDomain: %v", err)
	}
	st.recordingWrite = nil
	if mid := midCommitVer.Load(); mid == 0 || st.CountsVersion() <= mid {
		t.Fatalf("CommitDomain finish() did not advance CountsVersion past post-commitRecording version: mid=%d after=%d", mid, st.CountsVersion())
	}
	counts1, err := e.EntryCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts1[KindRecording] != 1 {
		t.Fatalf("post-CommitDomain recording count = %d, want 1", counts1[KindRecording])
	}

	// 2. Deterministic visibility-window regression: between commitRecording and group.finish(),
	// .kbdoc-commit-undo.json overlays the before-image so a concurrent EntryCounts scan sees the
	// old recording count (1). group.finish() must bump CountsVersion past midVer so the snapshot
	// is invalidated and recounts the newly visible recording (2).
	domainID2 := "33333333-3333-4333-8333-333333333333"
	group, err := beginKBDocCommitGroup(st, domainID2, []string{"meta.json", "segments.json", "transcript.md"})
	if err != nil {
		t.Fatalf("beginKBDocCommitGroup: %v", err)
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var segs2 []RecordingSegment
	if err := json.Unmarshal(kbdocSegmentsJSON("window"), &segs2); err != nil {
		t.Fatal(err)
	}
	rec2 := &Recording{ID: recordingwire.ID(domainID2), StartedAt: now, Updated: now, Revision: 1}
	if err := st.commitRecording(rec2, segs2); err != nil {
		t.Fatalf("commitRecording: %v", err)
	}
	midVer := st.CountsVersion()
	midCounts, err := e.EntryCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if midCounts[KindRecording] != 1 {
		t.Fatalf("in-flight undo journal leaked uncommitted recording to EntryCounts: got %d, want 1", midCounts[KindRecording])
	}
	if err := group.finish(); err != nil {
		t.Fatalf("group.finish: %v", err)
	}
	if afterVer := st.CountsVersion(); afterVer <= midVer {
		t.Fatalf("group.finish() did not bump CountsVersion past in-flight version: mid=%d after=%d", midVer, afterVer)
	}
	afterCounts, err := e.EntryCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterCounts[KindRecording] != 2 {
		t.Fatalf("post-finish recording count = %d, want 2", afterCounts[KindRecording])
	}

	// 3. Verify rollback() advances CountsVersion.
	st.recordingWrite = func(path string, data []byte) error {
		if strings.HasSuffix(path, string(filepath.Separator)+"summary.md") {
			return errors.New("synthetic summary write failure")
		}
		return writeRecordingFile(path, data)
	}
	verBeforeRollback := st.CountsVersion()
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:       kbdoc.DomainID(domainID),
		BaseRevision:   1,
		IdempotencyKey: "counts-rollback-1",
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("rolled back")},
			{Kind: kbdoc.DocSummary, Content: []byte("# Rolled Back\n")},
		},
	}); err == nil {
		t.Fatal("expected CommitDomain to fail and roll back")
	}
	st.recordingWrite = nil
	if afterRollback := st.CountsVersion(); afterRollback <= verBeforeRollback {
		t.Fatalf("CommitDomain rollback() did not bump CountsVersion: before=%d after=%d", verBeforeRollback, afterRollback)
	}

	// 4. Plant a leftover .kbdoc-commit-undo.json and verify recoverKBDocGroupLocked advances CountsVersion.
	rawMeta, err := os.ReadFile(st.path(KindRecording, domainID, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	undoBytes, err := json.Marshal(kbdocCommitUndo{
		Version: 1,
		ID:      domainID,
		Files:   map[string][]byte{"meta.json": rawMeta},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.path(KindRecording, domainID, kbdocCommitJournalFile), undoBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	verBeforeRecover := st.CountsVersion()
	if err := st.recoverKBDocGroup(domainID); err != nil {
		t.Fatalf("recoverKBDocGroup: %v", err)
	}
	if afterRecover := st.CountsVersion(); afterRecover <= verBeforeRecover {
		t.Fatalf("recoverKBDocGroupLocked did not bump CountsVersion: before=%d after=%d", verBeforeRecover, afterRecover)
	}
}
