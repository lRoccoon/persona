package knowledge

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestPrivateSummaryConsumer(t *testing.T) {
	c := newComponent(t, newFakeHub(), nil, Options{Dir: t.TempDir()})
	e := kbEng(t, c)
	e.Store.RecordSourceEvents = func() bool { return true }
	p := sharedSummaryWriter{&retainTestProvider{configured: true, consumer: "writer"}}
	c.BindExtensions(p)
	create := true
	if _, err := e.ApplyUserWithRetain(kb.KindTopic, "atlas", kb.UserUpdate{Update: kb.Update{Name: "Research", Note: "Topic facts"}, Create: &create, OpID: "topic-edit"}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{kb.KindDoc, kb.KindMeeting, kb.KindEvent} {
		if err := e.Store.PutItem(&kb.Item{Kind: kind, ID: "atlas", Content: "Reviewed specification"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	const id = "55555555-5555-4555-8555-555555555555"
	if _, err := e.PutExtensionRecording(kb.RecordingWrite{ID: id, StartedAt: now.Add(-time.Hour), Title: "Research", Minutes: &recordingwire.RecordingWriteMinutes{Markdown: "Release review"}}, "notes", now); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: "restricted", Content: "My personal phone is +1 (202) 555-0142."}); err != nil {
		t.Fatal(err)
	}
	events, err := e.Store.SourceEventReceipts(0, 8)
	if err != nil || len(events) != 6 {
		t.Fatal(events, err)
	}
	for i, source := range []kbwire.SourceID{"topic:atlas", "doc:atlas", "meeting:atlas", "event:atlas", "recording:" + id, "doc:restricted"} {
		ev := events[i]
		ref := ev.SourceRefs[0]
		if ref.SourceID != source {
			t.Fatal(ref)
		}
		resolve := func() *kbwire.RetainMaterial {
			t.Helper()
			m, err := c.retainMaterial(t.Context(), e, p.consumer, ref, nil, ev)
			if err != nil {
				t.Fatal(err)
			}
			return m
		}
		p.allow = func([]string) bool { return false }
		if resolve() != nil {
			t.Fatal("grant bypass", source)
		}
		p.allow = nil
		m := resolve()
		if i == 5 {
			if m != nil {
				t.Fatal("private content escaped")
			}
			continue
		}
		if m == nil || m.SharedWithWorkers || m.Project != "" || m.Content == "" || m.Ref.SourceID != source {
			t.Fatal(source, m)
		}
		pending := pendingRetainMaterial(*m)
		pending.SharedWithWorkers = true
		if bad, err := c.retainMaterial(t.Context(), e, p.consumer, ref, pending, ev); err != nil || bad != nil {
			t.Fatal("shared retry accepted", bad, err)
		}
	}
}

type privateWithdrawalWriter struct {
	*retainTestProvider
	received []kbwire.DurableEvent
	fail     error
}

func (p *privateWithdrawalWriter) SupersedeMemorySummary(_ context.Context, consumer kbwire.EventConsumer, event kbwire.DurableEvent, ref kbwire.DurableSourceRef) error {
	if consumer != p.consumer || len(event.SourceRefs) != 1 || !event.SourceRefs[0].Equal(ref) {
		return errors.New("withdrawal lost its source coordinate")
	}
	p.received = append(p.received, event)
	return p.fail
}

func TestPrivateSummaryWithdrawals(t *testing.T) {
	c := newComponent(t, newFakeHub(), nil, Options{Dir: t.TempDir()})
	e := kbEng(t, c)
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	p := &privateWithdrawalWriter{retainTestProvider: &retainTestProvider{configured: true, consumer: "writer"}}
	c.BindExtensions(p)
	it := &kb.Item{Kind: kb.KindMeeting, ID: "entry", Title: "Review", Content: "Initial facts"}
	resolve := func(pos kbwire.EventPosition) (*kbwire.RetainMaterial, error) {
		t.Helper()
		events, err := s.SourceEventReceipts(pos-1, 1)
		if err != nil || len(events) != 1 {
			t.Fatal(events, err)
		}
		ev := events[0]
		return c.retainMaterial(t.Context(), e, p.consumer, ev.SourceRefs[0], nil, ev)
	}
	if err := s.PutItem(it); err != nil {
		t.Fatal(err)
	}
	if m, err := resolve(1); err != nil || m == nil || m.Content != it.Content {
		t.Fatal(m, err)
	}
	it.Content = "My personal phone is +1 (202) 555-0142."
	if err := s.PutItem(it); err != nil {
		t.Fatal(err)
	}
	p.fail = context.DeadlineExceeded
	if m, err := resolve(2); m != nil || !errors.Is(err, p.fail) {
		t.Fatal("withdrawal error lost", m, err)
	}
	p.fail = nil
	if m, err := resolve(2); m != nil || err != nil {
		t.Fatal(m, err)
	}
	if len(p.received) != 2 || p.received[0].EventID != p.received[1].EventID {
		t.Fatal("withdrawal retry changed identity")
	}
	it.Content = ""
	if err := s.PutItem(it); err != nil {
		t.Fatal(err)
	}
	if m, err := resolve(3); m != nil || err != nil || len(p.received) != 3 || p.received[2].Position != 3 {
		t.Fatal(m, err, p.received)
	}
	it.Content = "New facts"
	if err := s.PutItem(it); err != nil {
		t.Fatal(err)
	}
	if m, err := resolve(2); m != nil || err != nil || len(p.received) != 3 {
		t.Fatal("old blocked revision interfered with replacement", m, err)
	}
	if m, err := resolve(4); m == nil || err != nil || m.Content != it.Content {
		t.Fatal(m, err)
	}
}
