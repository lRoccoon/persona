package memoryhost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func retainEvent(position kbwire.EventPosition, revision, content string) (kbwire.DurableEvent, kbwire.RetainMaterial) {
	ref := kbwire.DurableSourceRef{
		SourceID: "opaque-source", SourceEpoch: "source-generation", SourceRevision: kbwire.SourceRevision(revision),
		ChatID: "example-chat", Day: "2026-01-01", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(content))),
		ObservedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	event := kbwire.DurableEvent{StreamID: "archive-stream", Position: position, EventID: kbwire.SourceEventID(revision), Kind: kbwire.SourceUpdated,
		SourceRefs: []kbwire.DurableSourceRef{ref}, ObservedAt: ref.ObservedAt}
	return event, kbwire.RetainMaterial{Ref: ref, ArchiveSource: "example", Categories: []string{}, Content: content}
}

func TestProjectSummaryUpgradeUsesSeparateSharedSegment(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	event, m := retainEvent(1, "first", "Initial private summary")
	m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, "project:atlas", ""
	m.Project = "atlas"
	private := retainParams(grant, event, m)
	old := retainSourceCoordinate(event.StreamID, m.Ref.SourceID, m.Ref.SourceEpoch, "", 1)
	if private.SourceRef != old || private.Scope.Kind != "global" || private.Visibility != "private" {
		t.Fatal(private)
	}
	event.Position, event.EventID = 2, "second"
	m.SharedWithWorkers, m.Content = true, "Shared decision"
	shared := retainParams(grant, event, m)
	if shared.SourceRef.ID != old.ID || shared.SourceRef.Segment == old.Segment || shared.Project != "atlas" || shared.Visibility != "shared" || shared.Scope.Kind != "project" {
		t.Fatal(shared)
	}
	event.Position, event.EventID = 3, "third"
	next := retainParams(grant, event, m)
	if next.SourceRef.Segment != shared.SourceRef.Segment || next.SourceRef.Revision != 3 || next.OperationID == shared.OperationID {
		t.Fatal(next)
	}
}

func TestPrivateSummaryRoutes(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", Dataset: "default"}}
	event, m := retainEvent(3, "third", "Text")
	m.Ref.Kind, m.Ref.Day = kbwire.SourceSummary, ""
	for source, topic := range map[kbwire.SourceID]string{"topic:atlas": "atlas", "doc:atlas": "", "event:atlas": "", "meeting:atlas": "", "recording:atlas": "", "other:atlas": ""} {
		m.Ref.SourceID = source
		p := retainParams(grant, event, m)
		if p.Topic != topic || p.Project != "" || p.Visibility != "private" || p.Scope.Kind != "global" || p.SourceRef.ID != string(source) || p.SourceRef.Revision != 3 || p.OperationID != retainParams(grant, event, m).OperationID {
			t.Fatal(p)
		}
	}
	m.Ref.SourceID, m.Ref.Kind = "topic:atlas", ""
	if p := retainParams(grant, event, m); p.Topic != "" {
		t.Fatal(p)
	}
}

func TestRetainSourceLabels(t *testing.T) {
	grant := retainGrant{consumer: "example", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	event, m := retainEvent(1, "revision", "rule")
	for _, tc := range []struct{ source, project, topic, visibility string }{
		{"project:atlas", "atlas", "", "shared"}, {"entity:projects:atlas", "atlas", "", "private"}, {"entity:topics:delivery", "", "delivery", "private"}, {"chat:example", "", "", "private"},
	} {
		m.Ref.SourceID = kbwire.SourceID(tc.source)
		m.SharedWithWorkers = tc.visibility == "shared"
		p := retainParams(grant, event, m)
		if p.Project != tc.project || p.Topic != tc.topic || p.Space != "main" || p.Visibility != tc.visibility {
			t.Fatal(p)
		}
	}
}

func TestSharedProjectSegmentsKeepDecisionsSeparate(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	seen := map[string]bool{}
	for _, rev := range []string{"summary", "log-first", "decision-one", "decision-two"} {
		event, m := retainEvent(1, rev, "sample")
		m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, "project:orchard", ""
		m.SharedWithWorkers = true
		params := retainParams(grant, event, m)
		segment := string(params.SourceRef.Segment)
		if params.Visibility != "shared" || params.Project != "orchard" || params.Scope.Kind != "project" || seen[segment] {
			t.Fatal("invalid project scope or segment collision", rev)
		}
		seen[segment] = true
	}
}

func TestPersonSummaryReplacesPrivateDocument(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	for _, pos := range []kbwire.EventPosition{4, 5} {
		event, m := retainEvent(pos, fmt.Sprint(pos), "Profile")
		m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, "person:example", ""
		params := retainParams(grant, event, m)
		if params.SourceRef.ID != "person:example" || params.SourceRef.Segment != "" || params.SourceRef.Revision != uint64(pos) ||
			params.Visibility != "private" || params.Scope.Kind != "global" || params.Scope.ID != "main" || params.Project != "" {
			t.Fatal(params)
		}
	}
}

func TestPrivateSummaryCoordinatesKeepTopicIsolated(t *testing.T) {
	grant := retainGrant{consumer: "writer", binding: &Binding{Contribution: "memory", OwnerID: "test-owner", Dataset: "default"}}
	for _, kind := range []string{"topic", "doc", "meeting", "event", "recording"} {
		event, m := retainEvent(7, "current", "content")
		m.Ref.Kind, m.Ref.SourceID, m.Ref.Day = kbwire.SourceSummary, kbwire.SourceID(kind+":atlas"), ""
		p := retainParams(grant, event, m)
		want := ""
		if kind == "topic" {
			want = "atlas"
		}
		if p.Topic != want || p.Project != "" || p.Visibility != "private" || p.Scope.Kind != "global" || p.Scope.ID != "main" || p.SourceRef.Segment == "" {
			t.Fatal(p)
		}
	}
}

func TestPrivateSummarySupersedeGrant(t *testing.T) {
	const legacy, writer = "qa-legacy", "qa-withdraw"
	f := newMemoryMethodFixture(t, map[string]string{
		legacy: memorySourceManifest(legacy, `"retain"`),
		writer: memorySourceManifest(writer, `"retain","experimental_supersede"`),
	})
	h := f.manager
	h.started = func() bool { return true }
	h.member = func() bool { return false }
	h.store = readOnlyRetainStore{}
	bind := func(id string, write bool) {
		t.Helper()
		f.replaceRuntime(id)
		p := h.sources.registry.SnapshotExact(id)
		b := &Binding{Extension: id, Contribution: "contribution-a", Dataset: "sample", OwnerID: "example-owner",
			MemoryInstallation: Installation{InstalledAt: p.Record.InstalledAt, PermissionDigest: p.Record.GrantedDigest},
			Spaces:             []string{"main"}, Write: write, WriteVisibility: []string{kbwire.RetainArchiveVisibility, kbwire.RetainWorkerVisibility}, TimeoutMS: 1000, MaxBytes: 128}
		h.sources.tracker.ReplaceEngines(&Config{Primary: b, MaxBytes: b.MaxBytes})
	}
	bind(legacy, true)
	ev, m := retainEvent(7, "withdraw-7", "never send")
	ref := m.Ref
	ref.Kind, ref.SourceID, ref.Day = kbwire.SourceSummary, "topic:atlas", ""
	ev.SourceRefs = []kbwire.DurableSourceRef{ref}
	var calls int
	h.sources.tracker.BindCaller(func(id string) Caller {
		return memoryEngineCaller(func(_ context.Context, method string, params, out any) error {
			calls++
			p := params.(RetainParams)
			if method != "memory.experimental_supersede" || p.Content != "" || p.Context != "" || p.Async || p.Project != "" || p.Topic != "atlas" || p.Visibility != "private" || p.SourceRef.ID != "topic:atlas" || p.SourceRef.Revision != 7 || p.SourceRef.Segment == "" || p.Scope.Kind != "global" {
				t.Fatal(method, p)
			}
			*out.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"operation_id":%q,"status":"complete","document_id":"doc","revision":%d}`, p.OperationID, p.SourceRef.Revision))
			return nil
		})
	})
	if err := h.SupersedeMemorySummary(t.Context(), h.MemoryRetainConsumer(), ev, ref); err != nil || calls != 0 {
		t.Fatal("legacy writer called", err, calls)
	}
	bind(writer, true)
	consumer := h.MemoryRetainConsumer()
	if err := h.SupersedeMemorySummary(t.Context(), consumer, ev, ref); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	ref.SourceID = "doc:other"
	if err := h.SupersedeMemorySummary(t.Context(), consumer, ev, ref); err == nil || calls != 1 {
		t.Fatal("unverified source accepted", err)
	}
	bind(writer, false)
	if err := h.SupersedeMemorySummary(t.Context(), consumer, ev, ev.SourceRefs[0]); err == nil || calls != 1 {
		t.Fatal("revoked grant accepted", err)
	}
}

type readOnlyRetainStore struct{}

func (readOnlyRetainStore) Setting(context.Context, string, any) (bool, error) { return false, nil }

func (readOnlyRetainStore) UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	panic("summary withdrawal must not modify purge settings")
}

func TestSupersedeSummaryRequiresDeclaredWriterAndSendsOnlyCoordinates(t *testing.T) {
	for _, mode := range []string{"retain", "supersede"} {
		t.Run(mode, func(t *testing.T) {
			h := testService(t)
			h.store = readOnlyRetainStore{}
			methods := `["retain"]`
			if mode == "supersede" {
				methods = `["retain","experimental_supersede"]`
			}
			const id = "qa-memory"
			h.sources.registry = memorySourceRegistry(t, map[string]string{
				id: fmt.Sprintf(`{"memory_sources":[{"id":"memory","name":"Memory","methods":%s}]}`, methods),
			})
			record := h.sources.registry.SnapshotExact(id).Record
			h.sources.tracker.ReplaceEngines(&Config{Primary: &Binding{
				Extension: id, Contribution: "memory", Dataset: "sample", OwnerID: "example-owner",
				MemoryInstallation: Installation{InstalledAt: record.InstalledAt, PermissionDigest: record.GrantedDigest},
				Write:              true, Spaces: []string{"main"}, TimeoutMS: 1000,
				WriteVisibility: []string{kbwire.RetainArchiveVisibility, kbwire.RetainWorkerVisibility},
			}})
			consumer := h.MemoryRetainConsumer()
			event, m := retainEvent(7, "new", "blocked text")
			ref := m.Ref
			ref.Kind, ref.SourceID, ref.Day = kbwire.SourceSummary, "project:atlas", ""
			event.SourceRefs[0] = ref
			var calls []RetainParams
			h.sources.tracker.BindCaller(func(string) Caller {
				return memoryEngineCaller(func(_ context.Context, method string, params, out any) error {
					p := params.(RetainParams)
					if method != "memory.experimental_supersede" || p.Content != "" || p.Context != "" || p.Timestamp != "" || len(p.Categories) != 0 || p.SourceRef.ID != "project:atlas" || p.SourceRef.Revision != 7 {
						t.Fatalf("unexpected withdrawal %s %+v", method, p)
					}
					calls = append(calls, p)
					*out.(*json.RawMessage) = json.RawMessage(fmt.Sprintf(`{"operation_id":%q,"status":"complete","revision":7,"document_id":"doc"}`, p.OperationID))
					return nil
				})
			})
			if err := h.SupersedeMemorySummary(t.Context(), consumer, event, ref); err != nil {
				t.Fatal(err)
			}
			if mode == "retain" {
				if len(calls) != 0 {
					t.Fatal("probed an old writer")
				}
				return
			}
			if len(calls) != 2 || calls[0].Visibility != "private" || calls[1].Visibility != "shared" || calls[0].SourceRef.Segment == calls[1].SourceRef.Segment || calls[0].OperationID == calls[1].OperationID {
				t.Fatal(calls)
			}
		})
	}
}
