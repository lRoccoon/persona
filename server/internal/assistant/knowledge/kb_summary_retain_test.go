package knowledge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestMemoryRetainDeliversOnlyCurrentProjectSummary(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC()
	var delivered []kbwire.RetainMaterial
	var positions []kbwire.EventPosition
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(event kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		delivered = append(delivered, material)
		positions = append(positions, event.Position)
		if len(delivered) == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}}
	c.BindExtensions(p)
	putRetainSummary(t, e, "bridge", "Desk testing is underway.", nil)
	stream := sourceEventHead(t, e, 1)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stage original revision: settled=%d, %v", n, err)
	}
	state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
	if err != nil || state.Progress == nil || state.Progress.Pending == nil || state.Progress.Pending.Metadata != "" || state.Progress.Pending.Content != "" {
		t.Fatalf("pending summary must keep only the reference: %+v, %v", state, err)
	}
	putRetainSummary(t, e, "bridge", "Field testing has started.", nil)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Minute)); n != 2 || err != nil {
		t.Fatalf("settle original and updated revision: %d, %v", n, err)
	}
	if !slices.Equal(positions, []kbwire.EventPosition{1, 2}) || len(delivered) != 2 ||
		delivered[1].Context != "Project summary: bridge" || delivered[1].Content != "Field testing has started.\n" || delivered[1].Categories == nil || len(delivered[1].Categories) != 0 ||
		delivered[1].Ref.SourceID != delivered[0].Ref.SourceID || delivered[1].Ref.SourceEpoch != delivered[0].Ref.SourceEpoch {
		t.Fatalf("original summary replayed or updated document changed identity: positions=%v materials=%+v", positions, delivered)
	}
	state, err = store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
	if err != nil || state.Position != 2 || state.Progress != nil {
		t.Fatalf("updated summary was not acknowledged: %+v, %v", state, err)
	}
}

func TestMemoryRetainSkipsClassifiedAndDeletedKBSummaries(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	var checked [][]string
	p := &retainTestProvider{configured: true, consumer: "writer", allow: func(cats []string) bool {
		checked = append(checked, slices.Clone(cats))
		return true
	}, write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		t.Fatalf("provider received an ineligible summary: %s", m.Ref.SourceID)
		return nil
	}}
	c.BindExtensions(p)
	putRetainSummary(t, e, "restricted", "A restricted report.", []string{"health"})
	putRetainSummary(t, e, "reclassified", "A report later marked sensitive.", nil)
	if _, err := e.ApplyUser(kb.KindProject, "reclassified", kb.UserUpdate{SensitiveCategories: []string{"finance"}}); err != nil {
		t.Fatal(err)
	}
	putRetainSummary(t, e, "removed", "An obsolete report.", nil)
	if _, err := e.DeleteProject("removed", time.Now()); err != nil {
		t.Fatal(err)
	}
	stream := sourceEventHead(t, e, 5)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); n != 5 || err != nil {
		t.Fatalf("settle ineligible receipts: %d, %v", n, err)
	}
	if len(checked) != 2 || !slices.Equal(checked[0], []string{"health"}) || !slices.Equal(checked[1], []string{"finance"}) {
		t.Fatalf("retain did not check the current classification: %v", checked)
	}
	if position, err := store.KBEventCheckpoint(t.Context(), stream, p.consumer); err != nil || position != 5 {
		t.Fatalf("ineligible receipts blocked the queue: %d, %v", position, err)
	}
}

func TestMemoryRetainChatSummaryKeepsConnectorOwnership(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	id := kb.ChatID("example", "thread")
	if err := e.Store.PutChat(&kb.Chat{ID: id, Name: "Example", Source: "example", SourceID: "thread", Connector: "example-connector"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ApplyUserWithRetain(kb.KindChat, id, kb.UserUpdate{Update: kb.Update{Summary: "An owner-written summary."}}); err != nil {
		t.Fatal(err)
	}
	var got kbwire.RetainMaterial
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		got = material
		return nil
	}}
	c.BindExtensions(p)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); n != 1 || err != nil {
		t.Fatalf("consume chat summary: %d, %v", n, err)
	}
	if got.Context != "Conversation summary: Example" || got.Ref.SourceID != kbwire.SourceID("chat:"+id) || got.Ref.ChatID != kbwire.ArchiveChatID(id) ||
		got.Connector != "example-connector" || got.ArchiveSource != "example" || got.Content != "An owner-written summary.\n" {
		t.Fatalf("unexpected chat summary material: %+v", got)
	}
}

func putRetainSummary(t *testing.T, e *kb.Engine, id, text string, cats []string) {
	t.Helper()
	if _, err := e.ApplyUserWithRetain(kb.KindProject, id, kb.UserUpdate{Update: kb.Update{Summary: text}, SensitiveCategories: cats}); err != nil {
		t.Fatal(err)
	}
}

type sharedSummaryWriter struct{ *retainTestProvider }

func (sharedSummaryWriter) WorkerMemoryWritable() bool { return true }

func TestMemoryProjectSummaryDefaultsShared(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	var got []kbwire.RetainMaterial
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error { got = append(got, m); return nil }}}
	c.BindExtensions(p)
	putRetainSummary(t, e, "atlas", "Delivery decision.", nil)
	putRetainSummary(t, e, "restricted", "Private report.", []string{"health"})
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); n != 2 || err != nil || len(got) != 1 || !got[0].SharedWithWorkers || got[0].Project != "atlas" {
		t.Fatal(n, err, got)
	}
}

func TestPrivateProjectReceiptCannotUpgradeOnRetry(t *testing.T) {
	c, e, _, _ := newSourceEventHarness(t)
	var delivered []kbwire.RetainMaterial
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		delivered = append(delivered, m)
		return nil
	}}}
	c.BindExtensions(p)
	putRetainSummary(t, e, "atlas", "Legacy note.", nil)
	s := submittedSegment{Stream: sourceEventHead(t, e, 1), Position: 1}
	for _, project := range []string{"", "atlas", "other"} {
		s.Project = project
		if err := c.retrySubmission(t.Context(), e, p.consumer, s); err != nil {
			t.Fatal(err)
		}
	}
	if len(delivered) != 2 {
		t.Fatal(delivered)
	}
	for _, m := range delivered {
		if m.Project != "atlas" || m.SharedWithWorkers {
			t.Fatal(m)
		}
	}
}

func TestRetainProjectDecisionIsScopedAndCurrent(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	var got []kbwire.RetainMaterial
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error { got = append(got, m); return nil }}}
	c.BindExtensions(p)
	for _, slug := range []string{"orchard", "restricted"} {
		var cats []string
		if slug == "restricted" {
			cats = []string{"health"}
		}
		if _, err := e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Log: "Do not publish this earlier line."}}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := e.ApplyUserWithRetain(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Log: "Install drip irrigation."}, OpID: "decision-" + slug, SensitiveCategories: cats}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].SharedWithWorkers || got[0].Project != "orchard" || got[0].Content != "Install drip irrigation." {
		t.Fatalf("expected one isolated decision, got %d", len(got))
	}
}

func TestSummarySettlementReasons(t *testing.T) {
	c, e, store, h := newSourceEventHarness(t)
	var logs []string
	h.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	p := &submittedProvider{retainTestProvider: &retainTestProvider{configured: true, consumer: "writer", write: func(event kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		if event.Position != 3 {
			t.Fatal("unsafe dispatch")
		}
		return &kbwire.RetainSubmitted{Operation: "pending-op", Provider: "remote-task"}
	}}}
	c.BindExtensions(p)
	putRetainSummary(t, e, "restricted", "Hidden detail.", []string{"health", "finance"})
	putRetainSummary(t, e, "orchard", "Old document.", nil)
	putRetainSummary(t, e, "orchard", "Current document.", nil)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); err != nil || n != 3 {
		t.Fatalf("settled %d: %v", n, err)
	}
	c.memoryReceiptsLane().run(t.Context(), e)
	got := strings.Join(logs, "\n")
	for _, want := range []string{"position=1 status=sensitive", "position=2 status=superseded", "position=3 status=submitted", "position=3 status=complete"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, secret := range []string{"orchard", "health", "Hidden detail", "pending-op", "remote-task"} {
		if strings.Contains(got, secret) {
			t.Error("settlement disclosed source information")
		}
	}
}

type failedSummaryPoller struct{ *retainTestProvider }

func (failedSummaryPoller) PollMemoryRetain(context.Context, kbwire.EventConsumer, kbwire.RetainSubmitted) (string, error) {
	return "failed", nil
}

func TestSummaryRetryKeepsSameReceipt(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	writes := 0
	p := failedSummaryPoller{&retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		writes++
		return &kbwire.RetainSubmitted{Project: m.Project, Operation: "stable", Provider: "stable-task"}
	}}}
	c.BindExtensions(p)
	putRetainSummary(t, e, "orchard", "Current document.", nil)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); err != nil || n != 1 {
		t.Fatal("submission failed")
	}
	poll := func(want int) {
		c.memoryReceiptsLane().run(t.Context(), e)
		var q receiptQueue
		if _, err := store.Setting(t.Context(), receiptsKey(p.consumer), &q); err != nil || len(q) != want || writes != 2 {
			t.Errorf("queue=%d writes=%d", len(q), writes)
		}
	}
	poll(1)
	putRetainSummary(t, e, "orchard", "Revised document.", nil)
	poll(0)
}

func TestAcceptedDecisionSharedOnlyWhileCurrent(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	var got []kbwire.RetainMaterial
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error { got = append(got, m); return nil }}}
	c.BindExtensions(p)
	for _, slug := range []string{"orchard", "restricted"} {
		var cats []string
		if slug == "restricted" {
			cats = []string{"health"}
		}
		if _, err := e.ApplyUser(kb.KindProject, slug, kb.UserUpdate{Update: kb.Update{Log: "Initial setup"}, SensitiveCategories: cats}); err != nil {
			t.Fatal(err)
		}
		in := kb.NewAcceptedProjectMemoryInput("sample", "", time.Now(), "Done", nil, nil)
		in.AddDecision("Water supply", "Install drip irrigation", "Reduce waste")
		for range 2 {
			if err := e.SettleAcceptedProjectMemory(slug, in); err != nil {
				t.Fatal(err)
			}
			if err := e.Store.PublishAcceptedDecisions(slug, in); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Project != "orchard" || !got[0].SharedWithWorkers || !strings.Contains(got[0].Content, "Install drip irrigation") {
		t.Fatalf("expected one shared decision, got %d", len(got))
	}

	records, _ := e.ProjectMemoryForDispatch("orchard", 0, 1, 0)
	if len(records.Decisions) != 1 {
		t.Fatal("decision missing")
	}
	if _, err := e.RetireProjectMemory("orchard", records.Decisions[0].ID, "outdated", "owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, status, err := e.Store.ReadSummaryRef(got[0].Ref); err != nil || status == kbwire.SourceAvailable {
		t.Fatal("retired decision replayable", status, err)
	}
}

func TestRetainBackgroundSummaries(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	var got []kbwire.RetainMaterial
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		got = append(got, m)
		return nil
	}}}
	c.BindExtensions(p)
	if err := e.Store.PutProject(&kb.Project{Slug: "orchard", Name: "Orchard", Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	id := kb.ChatID("example", "thread")
	if err := e.Store.PutChat(&kb.Chat{ID: id, Source: "example", SourceID: "thread", Connector: "example-connector"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{ID: "editor", Name: "Editor", Note: "Maintains release notes."}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.Store.PutSummary(kb.KindProject, "orchard", "Project status"); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.PutSummary(kb.KindChat, id, "Chat status"); err != nil {
			t.Fatal(err)
		}
		e.WritePersonSummary("editor")
	}
	if _, err := e.ApplyUserWithRetain(kb.KindPerson, "editor", kb.UserUpdate{Update: kb.Update{Note: "Maintains the handbook."}}); err != nil {
		t.Fatal(err)
	}
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); n != 4 || err != nil || len(got) != 3 {
		t.Fatalf("settled=%d delivered=%d err=%v", n, len(got), err)
	}
	if got[0].Ref.SourceID != "project:orchard" || got[0].Content != "Project status\n" || got[1].Ref.SourceID != kbwire.SourceID("chat:"+id) || got[1].Connector != "example-connector" ||
		got[2].Ref.SourceID != "person:editor" || got[2].Context != "Person summary: Editor" || got[2].SharedWithWorkers || got[2].Project != "" || got[2].Content != e.Store.Summary(kb.KindPerson, "editor") || !strings.Contains(got[2].Content, "handbook") {
		t.Fatal(got)
	}
}

func TestRetainPersonSummaryRechecksAccess(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	for _, id := range []string{"classified", "ignored", "restricted", "changed", "local", "ungranted", "guest"} {
		person := &kb.Person{ID: id, Name: "Example"}
		switch id {
		case "classified":
			person.SensitiveCategories = []string{"health"}
		case "ignored":
			person.Status = "ignored"
		case "restricted":
			chat := &kb.Chat{ID: kb.ChatID("example", "restricted"), Name: "Restricted", Kind: "dm", Source: "example", SourceID: "restricted"}
			chat.SensitiveCategories = []string{"finance"}
			if err := e.Store.PutChat(chat); err != nil {
				t.Fatal(err)
			}
			person.Chats = []string{chat.ID}
		}
		if err := e.Store.PutPerson(person); err != nil {
			t.Fatal(err)
		}
		if id == "local" || id == "ungranted" || id == "guest" {
			apply := e.ApplyUserWithRetain
			if id == "ungranted" {
				apply = e.ApplyUser
			}
			if _, err := apply(kb.KindPerson, id, kb.UserUpdate{LocalOnly: id == "local", NotOwner: id == "guest", Update: kb.Update{Note: "Local note"}}); err != nil {
				t.Fatal(err)
			}
		} else {
			e.WritePersonSummary(id)
		}
	}
	dispatched := false
	p := &retainTestProvider{configured: true, consumer: "writer", beforeDispatch: func() {
		dispatched = true
		if _, err := e.ApplyUser(kb.KindPerson, "changed", kb.UserUpdate{SensitiveCategories: []string{"finance"}}); err != nil {
			t.Fatal(err)
		}
	}, write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		t.Fatalf("sent restricted summary %s", m.Ref.SourceID)
		return nil
	}}
	c.BindExtensions(p)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, time.Now()); n != 3 || err != nil || !dispatched {
		t.Fatal(n, err, dispatched)
	}
}

type retiringSummaryWriter struct {
	*retainTestProvider
	retired []kbwire.SourceID
	fail    bool
}

func (p *retiringSummaryWriter) SupersedeMemorySummary(_ context.Context, _ kbwire.EventConsumer, event kbwire.DurableEvent, ref kbwire.DurableSourceRef) error {
	if len(event.SourceRefs) != 1 || !event.SourceRefs[0].Equal(ref) {
		return kbwire.ErrSourceEventGap
	}
	if p.fail {
		return context.DeadlineExceeded
	}
	p.retired = append(p.retired, ref.SourceID)
	return nil
}

func TestRetainWithdrawsBlockedAndDeletedSummaries(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	var writes int
	p := &retiringSummaryWriter{retainTestProvider: &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, _ kbwire.RetainMaterial) error { writes++; return nil }}}
	c.BindExtensions(p)
	putRetainSummary(t, e, "removed", "Before deletion", nil)
	putRetainSummary(t, e, "classified", "Before classification", nil)
	if err := e.Store.PutPerson(&kb.Person{ID: "editor", Name: "Editor"}); err != nil {
		t.Fatal(err)
	}
	e.WritePersonSummary("editor")
	consume := func() (int, error) { return consumeRetainTest(t, c, e, store, p.consumer, time.Now()) }
	if n, err := consume(); n != 3 || err != nil || writes != 3 {
		t.Fatal(n, err, writes)
	}
	if _, err := e.DeleteProject("removed", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ApplyUser(kb.KindProject, "classified", kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(kb.KindPerson, "editor", "[用户原话] Private view"); err != nil {
		t.Fatal(err)
	} // i18n-ignore: profile marker
	p.fail = true
	if n, err := consume(); n != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(n, err)
	}
	p.fail = false
	if n, err := consume(); n != 3 || err != nil || writes != 3 || !slices.Equal(p.retired, []kbwire.SourceID{"project:removed", "project:classified", "person:editor"}) {
		t.Fatal(n, err, writes, p.retired)
	}
}
