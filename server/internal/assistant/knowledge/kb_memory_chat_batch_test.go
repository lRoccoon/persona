package knowledge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type windowCheckpoint struct{ position kbwire.EventPosition }

func (s *windowCheckpoint) KBRetainCheckpoint(context.Context, kbwire.EventStreamID, kbwire.EventConsumer) (kbwire.RetainCheckpoint, error) {
	return kbwire.RetainCheckpoint{Position: s.position}, nil
}
func (*windowCheckpoint) SaveKBRetainProgress(context.Context, kbwire.EventStreamID, kbwire.EventConsumer, kbwire.RetainCheckpoint, kbwire.RetainProgress) error {
	return nil
}

func TestChatWindowRestartRetryAndRevoke(t *testing.T) {
	ctx := t.Context()
	st := newKBStore()
	dir := t.TempDir()
	var sent []kbwire.EventPosition
	lost := errors.New("lost response")
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(event kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		sent = append(sent, event.Position)
		if !strings.Contains(m.Content, "last message") || !strings.Contains(m.Content, "first message") {
			t.Fatal("incomplete day")
		}
		if len(sent) == 1 {
			return lost
		}
		return &kbwire.RetainSubmitted{Operation: "operation", Provider: "ticket"}
	}}
	restart := func() *Component {
		f := newFakeHub()
		f.setZone(t, "UTC")
		c := newComponent(t, f, st, Options{Dir: dir})
		c.BindExtensions(p)
		return c
	}
	c := restart()
	e := kbEng(t, c)
	e.Store.RecordSourceEvents = func() bool { return true }
	at := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	retainTestIngest(t, e, "thread", "one", "first message", at)
	retainTestIngest(t, e, "thread", "two", "second message", at.Add(time.Minute))
	retainTestIngest(t, e, "thread", "three", "last message", at.Add(2*time.Minute))
	events, err := e.Store.SourceEventReceipts(0, 3)
	if err != nil || len(events) != 3 || ordinaryChatUpdate(events[0]) {
		t.Fatal(events, err)
	}
	enqueue := func(event kbwire.DurableEvent) {
		if !ordinaryChatUpdate(event) {
			t.Fatal(event)
		}
		if err := c.scheduleRetainEvent(ctx, e, &windowCheckpoint{event.Position - 1}, p.consumer, event); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(events[1])
	enqueue(events[2])
	enqueue(events[1])
	due := events[1].SourceRefs[0].ObservedAt.Add(30 * time.Minute)
	drain := func(now time.Time) error { return c.drainChatWindows(ctx, e, p.consumer, now) }
	if err := drain(due.Add(-time.Nanosecond)); err != nil || len(sent) != 0 {
		t.Fatal(sent, err)
	}
	c = restart()
	if err := drain(due); !errors.Is(err, lost) {
		t.Fatal(sent, err)
	}
	if err := drain(due); err != nil {
		t.Fatal(err)
	}
	if err := drain(due); err != nil || len(sent) != 2 || sent[0] != 3 || sent[1] != 3 {
		t.Fatal(sent, err)
	}
	var q receiptQueue
	if _, err := st.Setting(ctx, receiptsKey(p.consumer), &q); err != nil || q["operation"].Position != 3 {
		t.Fatal(q, err)
	}
	retainTestIngest(t, e, "thread", "four", "withdrawn", at.Add(3*time.Minute))
	more, err := e.Store.SourceEventReceipts(3, 1)
	if err != nil || len(more) != 1 {
		t.Fatal(err)
	}
	enqueue(more[0])
	p.allow = func([]string) bool { return false }
	if err := drain(due.Add(time.Hour)); err != nil || len(sent) != 2 {
		t.Fatal(sent, err)
	}
}

func TestChatWindowIsolationAndBypass(t *testing.T) {
	ref := kbwire.DurableSourceRef{SourceID: "source", SourceEpoch: "one", Day: "2026-01-01"}
	for _, change := range []func(*kbwire.DurableSourceRef){
		func(r *kbwire.DurableSourceRef) { r.SourceID = "other" },
		func(r *kbwire.DurableSourceRef) { r.Day = "2026-01-02" },
		func(r *kbwire.DurableSourceRef) { r.SourceEpoch = "two" },
	} {
		other := ref
		change(&other)
		if chatWindowID(other) == chatWindowID(ref) {
			t.Fatal(other)
		}
	}
	for _, critical := range []kbwire.DurableSourceRef{{EpochStart: true, Day: ref.Day}, {}, {Kind: kbwire.SourceRemember}, {Kind: kbwire.SourceSummary}} {
		if ordinaryChatUpdate(kbwire.DurableEvent{Kind: kbwire.SourceUpdated, SourceRefs: []kbwire.DurableSourceRef{ref, critical}}) {
			t.Fatal(critical)
		}
	}
}

func TestChatWindowStorageAndLateAcknowledgement(t *testing.T) {
	st := newKBStore()
	f := newFakeHub()
	f.setZone(t, "UTC")
	c := newComponent(t, f, st, Options{Dir: t.TempDir()})
	e := kbEng(t, c)
	e.Store.RecordSourceEvents = func() bool { return true }
	ctx := t.Context()
	at := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	retainTestIngest(t, e, "example", "one", "ordinary first", at)
	retainTestIngest(t, e, "example", "two", "ordinary second", at.Add(time.Minute))
	get := func(after kbwire.EventPosition) kbwire.DurableEvent {
		events, err := e.Store.SourceEventReceipts(after, 1)
		if err != nil || len(events) != 1 {
			t.Fatal(err)
		}
		return events[0]
	}
	event := get(1)
	schedule := func(event kbwire.DurableEvent) error {
		return c.scheduleRetainEvent(ctx, e, &windowCheckpoint{event.Position - 1}, "writer", event)
	}
	failed := errors.New("unavailable")
	st.FailPuts(failed)
	if err := schedule(event); !errors.Is(err, failed) {
		t.Fatalf("failed queue write acknowledged: %v", err)
	}
	st.FailPuts(nil)
	if err := schedule(event); err != nil {
		t.Fatal(err)
	}
	var calls int
	c.BindExtensions(&retainTestProvider{configured: true, consumer: "writer", write: func(ev kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		calls++
		if ev.Position != kbwire.EventPosition(calls+1) {
			t.Fatal(ev.Position)
		}
		if calls == 1 {
			retainTestIngest(t, e, "example", "three", "ordinary third", at.Add(2*time.Minute))
			return schedule(get(2))
		}
		return nil
	}})
	for range 3 {
		if err := c.drainChatWindows(ctx, e, "writer", time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestChatRetainOwnerSpeakerContext(t *testing.T) {
	f := newFakeHub()
	f.setZone(t, "UTC")
	c := newComponent(t, f, newKBStore(), Options{Dir: t.TempDir()})
	c.BindExtensions(&retainTestProvider{configured: true, consumer: "writer"})
	e := kbEng(t, c)
	e.Store.RecordSourceEvents = func() bool { return true }
	ctx := t.Context()
	chat := kb.SourceChat{ID: "example", Name: "Planning", Kind: "group"}
	messages := []kb.SourceMessage{{ID: "one", Mine: true, SenderName: "Example Sender", Text: "Please summarize.", At: time.Now()}}
	if n, err := e.Ingest(ctx, kbSentSource{}, chat, messages); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	events, err := e.Store.SourceEventReceipts(0, 1)
	if err != nil || len(events) != 1 {
		t.Fatal(err)
	}
	for _, ref := range events[0].SourceRefs {
		if ref.Day == "" {
			continue
		}
		m, err := c.retainChatMaterial(ctx, e, "writer", ref, nil, events[0].Position)
		if err != nil || m == nil {
			t.Fatal(err)
		}
		const original = "Conversation: Planning"
		if !strings.Contains(m.Content, "我") || m.Context != original+"\nThe speaker label \"我\" identifies the local user, not the assistant." {
			t.Fatal(m.Context)
		}
		pending := pendingRetainMaterial(*m)
		pending.Context = original
		retry, err := c.retainChatMaterial(ctx, e, "writer", ref, pending, events[0].Position)
		if err != nil || retry == nil || retry.Context != original {
			t.Fatal("changed staged context", err)
		}
		return
	}
	t.Fatal("missing archive day")
}
