//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The finished push's decision and the unified states (fleet_push.go, fleet.go), moved from the hub's tests.

func TestTurnTracker(t *testing.T) {
	t0 := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	done := proto.Session{Status: proto.StatusDone}
	hold := time.Hour

	t.Run("finished and left alone: push with the turn's length", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(90), false)
		v, took := tr.settle("k", gen, done, false, false, false, at(150), hold)
		if v != finishPush || took != 90*time.Second {
			t.Fatalf("%v %v", v, took)
		}
		// Settled: a second check for the same end does nothing.
		if v, _ := tr.settle("k", gen, done, false, false, false, at(151), hold); v != finishStale {
			t.Fatalf("again: %v", v)
		}
	})

	t.Run("seen in herdr (idle) or in the app: no push", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(90), false)
		if v, _ := tr.settle("k", gen, proto.Session{Status: proto.StatusIdle}, false, false, false, at(150), hold); v != finishDrop {
			t.Fatalf("idle: %v", v)
		}
		tr.working("k", at(200))
		gen = tr.ended("k", at(300), false)
		if v, _ := tr.settle("k", gen, done, true, false, false, at(360), hold); v != finishDrop {
			t.Fatalf("seen: %v", v)
		}
	})

	t.Run("resumed within the delay: same turn, counted from its first start", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		first := tr.ended("k", at(20), false)
		tr.working("k", at(30)) // status flickers between tool calls
		if v, _ := tr.settle("k", first, done, false, false, false, at(80), hold); v != finishStale {
			t.Fatalf("first end: %v", v)
		}
		gen := tr.ended("k", at(100), false)
		v, took := tr.settle("k", gen, done, false, false, false, at(160), hold)
		if v != finishPush || took != 100*time.Second {
			t.Fatalf("%v %v", v, took)
		}
	})

	t.Run("still working at check time: wait for the next end", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(10), false)
		if v, _ := tr.settle("k", gen, proto.Session{Status: proto.StatusWorking}, false, false, false, at(70), hold); v != finishStale {
			t.Fatalf("%v", v)
		}
	})

	t.Run("background work: hold, then one push when the woken turn ends", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(30), false)
		busy := proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}}
		if v, _ := tr.settle("k", gen, busy, false, false, false, at(90), hold); v != finishHold {
			t.Fatalf("hold: %v", v)
		}
		// The task reports back: Claude works on the report, then finishes.
		tr.working("k", at(600))
		gen = tr.ended("k", at(620), false)
		v, took := tr.settle("k", gen, proto.Session{Status: proto.StatusDone, WokeByTask: true}, false, false, false, at(680), hold)
		if v != finishPush || took != 620*time.Second {
			t.Fatalf("after background: %v %v", v, took)
		}
	})

	t.Run("background that reports back within the delay: the woken turn's end is the push (#4187)", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		first := tr.ended("k", at(30), true) // stops with a background command running
		// It reports back at once: the agent works on the report and finishes before the first check.
		tr.working("k", at(40))
		gen := tr.ended("k", at(50), false)
		if v, _ := tr.settle("k", first, done, false, false, false, at(90), hold); v != finishStale {
			t.Fatalf("first end: %v", v)
		}
		v, took := tr.settle("k", gen, proto.Session{Status: proto.StatusDone, WokeByTask: true}, false, false, false, at(110), hold)
		if v != finishPush || took != 50*time.Second {
			t.Fatalf("woken turn: %v %v", v, took)
		}
	})

	t.Run("running subagent counts as background", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(30), false)
		s := proto.Session{Status: proto.StatusDone, Subagents: []proto.Subagent{{ID: "a", Running: true}}}
		if v, _ := tr.settle("k", gen, s, false, false, false, at(90), hold); v != finishHold {
			t.Fatalf("%v", v)
		}
	})

	t.Run("a running workflow counts as background (#2935)", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(30), false)
		s := proto.Session{Status: proto.StatusDone, Workflows: []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowRunning, Running: true}}}
		if v, _ := tr.settle("k", gen, s, false, false, false, at(90), hold); v != finishHold {
			t.Fatalf("%v", v)
		}
		// The workflow's notification wakes it; that turn's end is the push.
		tr.working("k", at(900))
		gen = tr.ended("k", at(960), false)
		s = proto.Session{Status: proto.StatusDone, WokeByTask: true, Workflows: []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowCompleted}}}
		if v, _ := tr.settle("k", gen, s, false, false, false, at(1020), hold); v != finishPush {
			t.Fatalf("after the workflow: %v", v)
		}
	})

	t.Run("background that never finishes is given up", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(30), false)
		busy := proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{ID: "b1"}}}
		if v, _ := tr.settle("k", gen, busy, false, false, false, at(30).Add(2*hold), hold); v != finishDrop {
			t.Fatalf("%v", v)
		}
	})

	t.Run("a turn woken by a task on its own: no push", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(120), false)
		if v, _ := tr.settle("k", gen, proto.Session{Status: proto.StatusDone, WokeByTask: true}, false, false, false, at(180), hold); v != finishDrop {
			t.Fatalf("%v", v)
		}
	})

	t.Run("muted, or the assistant already pushed: no push", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("k", at(0))
		gen := tr.ended("k", at(120), false)
		if v, _ := tr.settle("k", gen, done, false, true, false, at(180), hold); v != finishDrop {
			t.Fatalf("muted: %v", v)
		}
		tr.working("k", at(200))
		gen = tr.ended("k", at(400), false)
		if v, _ := tr.settle("k", gen, done, false, false, true, at(460), hold); v != finishDrop {
			t.Fatalf("assistant: %v", v)
		}
	})

	t.Run("sessions are independent", func(t *testing.T) {
		tr := newTurnTracker()
		tr.working("a", at(0))
		tr.working("b", at(50))
		ga := tr.ended("a", at(100), false)
		tr.ended("b", at(100), false)
		if v, took := tr.settle("a", ga, done, false, false, false, at(160), hold); v != finishPush || took != 100*time.Second {
			t.Fatalf("%v %v", v, took)
		}
	})
}

// The question and the turn have independent lifetimes. Exercise the inventory used by
// both the assistant conversation snapshot and the published Agent lists.
func TestPendingCardUnseenResult(t *testing.T) {
	ft := newFleetTestNoStore(t)
	at := time.Now().UTC()
	ft.hold(proto.Interaction{ID: "question", MachineID: "m1", SessionID: "chat", Kind: proto.IxQuestion})
	for _, tc := range []struct {
		name, status, reply, failure string
		archived                     bool
		seen                         time.Time
		want                         bool
	}{
		{"finished after asking", proto.StatusDone, "The draft is ready.", "", false, time.Time{}, true},
		{"previously opened", proto.StatusDone, "The draft is ready.", "", false, at.Add(-3 * time.Second), true},
		{"seen within clock slack", proto.StatusDone, "The draft is ready.", "", false, at.Add(-2 * time.Second), false},
		{"archived finished reply", proto.StatusDone, "The draft is ready.", "", true, time.Time{}, false},
		{"still asking", proto.StatusWorking, "An earlier reply", "", false, time.Time{}, false},
		{"waiting for permission", proto.StatusBlocked, "An earlier reply", "", false, time.Time{}, false},
		{"seen on host", proto.StatusIdle, "The draft is ready.", "", false, time.Time{}, false},
		{"failed turn", proto.StatusDone, "An earlier reply", "model error", false, time.Time{}, false},
		{"no reply", proto.StatusDone, "", "", false, time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft.s.fleet.mu.Lock()
			ft.s.fleet.seen = map[[2]string]time.Time{{"m1", "chat"}: tc.seen}
			ft.s.fleet.mu.Unlock()
			raw := proto.Session{SessionID: "chat", Status: tc.status, Archived: tc.archived, UpdatedAt: at, LastText: tc.reply, TurnError: tc.failure}
			row := ft.s.decorateInventory("m1", []proto.Session{raw}, false)[0]
			data, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Contains(string(data), `"unseen_result":true`)
			if got != tc.want || row.State != proto.StateNeedsYou || row.PendingInteractions != 1 {
				t.Errorf("unseen result %t, state %q, cards %d", got, row.State, row.PendingInteractions)
			}
		})
	}
}

func TestMainCardAfterSilentRound(t *testing.T) {
	s := newFleetTestNoStore(t).s
	at := time.Now().UTC()
	row := proto.Session{MachineID: "mac", SessionID: "main", State: proto.StateNeedsYou, Rev: 2,
		PendingInteractions: 1, SeenAt: at, UnseenResult: true}
	s.applyMainConversationAttention(&row, "main", "mac")
	if row.UnseenResult || row.State != proto.StateNeedsYou {
		t.Fatal("a pending visibility check exposed the main conversation's silent work")
	}
	row.UnseenResult = true
	s.putConversationAttention(t.Context(), "mac", "main", conversationAttentionEntry{
		Rev: 2, Silent: true, HasVisible: true, VisibleAt: at.Add(-time.Minute),
	})
	s.applyMainConversationAttention(&row, "main", "mac")
	if row.UnseenResult || row.State != proto.StateNeedsYou || row.PendingInteractions != 1 {
		t.Fatal("a silent round revived an already read reply or cleared its pending card")
	}
	row.UnseenResult, row.SeenAt = true, at.Add(-time.Hour)
	s.applyMainConversationAttention(&row, "main", "mac")
	if !row.UnseenResult || row.State != proto.StateNeedsYou {
		t.Fatal("a silent round hid a previous unread reply behind its pending card")
	}
}

func TestPublishedStateMarksIgnoreReads(t *testing.T) {
	const machine = "mac"
	reads := []struct {
		name string
		read func(*testing.T, *Service) ([]proto.Session, error)
	}{
		{"decoratedInto", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			kept := map[string][]proto.Session{machine: make([]proto.Session, 0, 2)}
			s.fleetInputsInto(kept)
			return kept[machine], nil
		}},
		{"decorated", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			return s.decorated(machine), nil
		}},
		{"decoratedApart", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			shown, _, _ := s.decoratedApart(machine, s.archiveMark())
			return shown, nil
		}},
		{"listedSessions", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			return s.listedSessions(context.Background(), machine)
		}},
		{"listedSession", func(t *testing.T, s *Service) ([]proto.Session, error) {
			var rows []proto.Session
			for _, id := range []string{"changed", "new"} {
				row, ok := s.listedSession(machine, id)
				if !ok {
					t.Fatalf("missing %s", id)
				}
				rows = append(rows, row)
			}
			return rows, nil
		}},
		{"todoRunSessions", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			return s.todoRunSessions(context.Background(), machine, map[string]bool{"changed": true, "new": true, "absent": true})
		}},
		{"foldSeedMachine", func(t *testing.T, s *Service) ([]proto.Session, error) {
			want := fleetinventory.Entries([]proto.Session{{SessionID: "changed", State: proto.StateWorking}, {SessionID: "new", State: proto.StateIdle}}, nil)
			if entries := s.foldSeedMachine(machine); !slices.Equal(entries, want) {
				t.Fatalf("fold seed did not see the transient rows: %+v", entries)
			}
			return nil, nil // fold entries do not keep StateSince
		}},
		{"incompleteWithPublishOption", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			rows, _ := s.nodeSessions(machine, nil, false)
			return s.decorateInventory(machine, rows, false, inventoryOption{publish: true}), nil
		}},
	}
	for _, tc := range reads {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			s := ft.s
			stable := []proto.Session{{SessionID: "changed", Status: proto.StatusIdle}, {SessionID: "absent", Status: proto.StatusOffline}}
			ft.d.setSessions(machine, stable)
			s.publishListAtArchiveMark(machine)
			first := ft.lastList(machine)
			if marks := s.fleet.stateMarks.Len(); len(first) != len(stable) || marks != len(stable) {
				t.Fatalf("first publish told %d rows and kept %d marks, want %d of each", len(first), marks, len(stable))
			}
			marks := make(map[string]fleetstate.Mark, len(stable))
			for _, row := range stable {
				mark, ok := s.fleet.stateMarks.Get(machine, row.SessionID)
				if !ok {
					t.Fatalf("first publish did not mark %s", row.SessionID)
				}
				marks[row.SessionID] = mark
			}
			s.fleet.hooked = map[[2]string]bool{{machine, "absent"}: true}
			ft.d.setSessions(machine, []proto.Session{{SessionID: "changed", Status: proto.StatusWorking}, {SessionID: "new", Status: proto.StatusIdle}})
			before := time.Now()
			rows, err := tc.read(t, s)
			after := time.Now()
			if err != nil {
				t.Fatal(err)
			}
			if tc.name != "foldSeedMachine" {
				if len(rows) != 2 || rows[0].SessionID != "changed" || rows[0].State != proto.StateWorking || rows[1].SessionID != "new" {
					t.Fatalf("read did not see the transient rows: %+v", rows)
				}
				if !rows[0].StateSince.Equal(first[0].StateSince) {
					t.Fatalf("read used %v for a marked row, want published %v", rows[0].StateSince, first[0].StateSince)
				}
				if got := rows[1].StateSince; got.Before(before) || got.After(after) {
					t.Fatalf("unmarked row's read time %v is outside [%v, %v]", got, before, after)
				}
			}
			for id, want := range marks {
				if got, ok := s.fleet.stateMarks.Get(machine, id); !ok || got != want {
					t.Errorf("read changed the published mark for %s: %+v, want %+v", id, got, want)
				}
			}
			if s.fleet.stateMarks.Len() != len(marks) || !s.hasHooks(machine, stable[1]) {
				t.Error("read changed the number of marks or lost a hook flag")
			}
			ft.d.setSessions(machine, stable)
			again, known := s.publishListAtArchiveMark(machine)
			if !known || !slices.EqualFunc(again, first, func(a, b proto.Session) bool {
				return a.SessionID == b.SessionID && a.State == b.State && a.StateSince.Equal(b.StateSince)
			}) {
				t.Errorf("unchanged publish after read: got %+v, want %+v", again, first)
			}
			if got := len(ft.toldOf(assistantwire.EventFleetSessions)); got != 1 {
				t.Errorf("read or unchanged publish sent another list: %d publishes, want 1", got)
			}
		})
	}
}

func TestPublishedStateMarksTrackPublish(t *testing.T) {
	for _, apart := range []bool{false, true} {
		t.Run(fmt.Sprintf("archivedApart=%t", apart), func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			ft.f.setHello(func(h *Hello) { h.ArchivedApart = apart })
			ft.d.setSessions("mac", []proto.Session{{SessionID: "changed", Status: proto.StatusIdle}, {SessionID: "gone", Status: proto.StatusOffline}})
			ft.s.publishListAtArchiveMark("mac")
			first := ft.lastList("mac")
			if len(first) != 2 || first[0].StateSince.IsZero() {
				t.Fatalf("first publish: %+v", first)
			}
			gone := [2]string{"mac", "gone"}
			ft.s.fleet.hooked = map[[2]string]bool{gone: true}
			if _, ok := ft.s.fleet.stateMarks.Get(gone[0], gone[1]); !ok {
				t.Fatal("first publish did not mark gone")
			}
			ft.d.setSessions("mac", []proto.Session{{SessionID: "changed", Status: proto.StatusWorking}})
			ft.s.publishListAtArchiveMark("mac")
			latest := ft.lastList("mac")
			if len(latest) != 1 || latest[0].State != proto.StateWorking || !latest[0].StateSince.After(first[0].StateSince) {
				t.Fatalf("state change after %v: %+v", first[0].StateSince, latest)
			}
			if _, ok := ft.s.fleet.stateMarks.Get(gone[0], gone[1]); ok || ft.s.hasHooks("mac", first[1]) {
				t.Fatal("publish kept a removed session's mark or hook flag")
			}
		})
	}
}

func TestWaitKeyUsesPublishedStateMarks(t *testing.T) {
	s := newFleetTestNoStore(t).s
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := proto.Session{MachineID: "mac", SessionID: "run", State: proto.StateNeedsYou, StateSince: at.Add(time.Second)}
	if got := s.waitKey("mac", "run", row); got != "" {
		t.Fatalf("unpublished wait got key %q", got)
	}
	s.fleet.interactions = map[string]*pending{"card": {ix: proto.Interaction{MachineID: "mac", SessionID: "run"}}}
	if got := s.waitKey("mac", "run", row); got != "run|card" {
		t.Fatalf("wait on an unpublished card got key %q, want run|card", got)
	}
	delete(s.fleet.interactions, "card")
	s.fillStateMarks("mac", []proto.Session{{SessionID: "run", State: proto.StateWorking}}, at, true)
	if got := s.waitKey("mac", "run", row); got != "" {
		t.Fatalf("wait read ahead of the published state got key %q", got)
	}
	s.fillStateMarks("mac", []proto.Session{row}, at.Add(time.Minute), true)
	want := "run|" + row.State + "@" + at.Add(time.Minute).Format(time.RFC3339Nano)
	if got := s.waitKey("old-mac", "run", row); got != want {
		t.Fatalf("published wait got key %q, want %q", got, want)
	}
	legacy := &Service{}
	want = "run|" + row.State + "@" + row.StateSince.Format(time.RFC3339Nano)
	if got := legacy.waitKey("mac", "run", row); got != want {
		t.Fatalf("hub wait got key %q, want %q", got, want)
	}
}

// The history keeps that a secret field was filled in, not what with; the answer itself is not changed.
func TestRedacted(t *testing.T) {
	r := proto.Resolution{Values: map[string]string{"code": "example-password", "api_key": "example-key", "name": "example"}}
	kept := redacted(proto.Interaction{Fields: []proto.Field{{Key: "code", Secret: true}}}, r)
	if kept.Values["code"] != redactedValue || kept.Values["api_key"] != redactedValue || kept.Values["name"] != "example" || r.Values["code"] != "example-password" || r.Values["api_key"] != "example-key" {
		t.Fatal("redaction changed the answer or leaked a secret")
	}
}

func TestRedactedText(t *testing.T) {
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
		want string
	}{
		{"secret", proto.Interaction{Secret: true}, redactedValue},
		{"secret terminal", proto.Interaction{Secret: true, Dialog: &dialogwire.Dialog{}}, redactedValue},
		{"terminal", proto.Interaction{Dialog: &dialogwire.Dialog{}}, "synthetic input"},
		{"ordinary", proto.Interaction{}, "synthetic input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := proto.Resolution{Text: "synthetic input"}
			if kept := redacted(tc.ix, r); kept.Text != tc.want || r.Text != "synthetic input" {
				t.Fatal("text redaction changed the answer or kept the wrong value")
			}
			if kept := redacted(tc.ix, proto.Resolution{}); kept.Text != "" {
				t.Fatal("empty text was changed")
			}
		})
	}
}

func TestRedactedContent(t *testing.T) {
	ix := proto.Interaction{Elicitation: &proto.Elicitation{RequestedSchema: json.RawMessage(`{"properties":{"code":{"format":"password"},"hidden":{"writeOnly":true},"label":{"type":"string"}}}`)}}
	content := map[string]any{"code": "example-code", "hidden": "example-hidden", "access_token": "example-token", "label": "example", "count": float64(3), "enabled": true}
	r := proto.Resolution{Content: content}
	kept := redacted(ix, r)
	want := map[string]any{"code": redactedValue, "hidden": redactedValue, "access_token": redactedValue, "label": "example", "count": float64(3), "enabled": true}
	if !reflect.DeepEqual(kept.Content, want) || r.Content["code"] != "example-code" || r.Content["hidden"] != "example-hidden" || r.Content["access_token"] != "example-token" {
		t.Fatal("content redaction changed the answer or kept the wrong values")
	}
	for _, elicitation := range []*proto.Elicitation{nil, {RequestedSchema: json.RawMessage(`invalid`)}} {
		kept := redacted(proto.Interaction{Elicitation: elicitation}, r)
		if kept.Content["access_token"] != redactedValue || kept.Content["label"] != "example" {
			t.Fatal("credential names were not redacted without a valid schema")
		}
	}
}

func TestSnapshotPartsTheFleetReads(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s
	ref := func(sid string) SessionRef { return SessionRef{MachineID: "mac", SessionID: sid} }
	s.fleetTakeSnapshot(Snapshot{Partial: true, Sessions: []SessionView{{MachineID: "mac", SessionID: "provisional"}}})
	if _, ok := s.fleet.rep.sessions["provisional"]; !ok || s.fleet.rep.got {
		t.Fatal("first partial snapshot did not provide provisional session views")
	}
	s.fleetTakeSnapshot(Snapshot{
		Sessions: []SessionView{{MachineID: "mac", SessionID: "t1", Title: "Saved title", OpenedBy: "example"}},
		Inbox:    &assistantwire.InboxReport{Agents: []SessionRef{ref("in1")}},
		Todos: &TodoReport{Links: []TodoLink{{MachineID: "mac", SessionID: "t1", TodoID: "td1", Title: "发版", Task: true}},
			Quiet: []SessionRef{ref("q1")}},
		Channels: &ChannelsReport{Turns: []ChannelTurn{{MachineID: "mac", SessionID: "c1"}}},
	})
	if !s.isInboxAgent("in1") || s.isInboxAgent("t1") {
		t.Fatal("isInboxAgent")
	}
	if !s.quietSession("mac", "q1") || s.quietSession("mac", "t1") {
		t.Fatal("quietSession")
	}
	if got := s.withTask(proto.Interaction{MachineID: "mac", SessionID: "t1"}); got.TaskTitle != "发版" {
		t.Fatalf("withTask %+v", got)
	}
	if !s.channelAnsweredPush("c1") || s.channelAnsweredPush("t1") {
		t.Fatal("channelAnsweredPush")
	}
	s.fleetTakeSnapshot(Snapshot{Partial: true, Sessions: []SessionView{{MachineID: "mac", SessionID: "t1"}}})
	if got := s.fleet.rep.sessions["t1"]; got.Title != "Saved title" || got.OpenedBy != "example" {
		t.Fatalf("partial snapshot lost the previous view: %+v", got)
	}
	if !s.isInboxAgent("in1") || !s.quietSession("mac", "q1") {
		t.Fatal("a snapshot without the parts forgot them")
	}
	s.fleetTakeSnapshot(Snapshot{Inbox: &assistantwire.InboxReport{}, Todos: &TodoReport{}})
	if s.isInboxAgent("in1") || s.quietSession("mac", "q1") || len(s.fleet.rep.sessions) != 0 {
		t.Fatal("what the snapshot no longer has")
	}
}

// The node's word on a failed turn comes first (a Codex turn's error is no words of its answer, #2185), and only
// while the agent has stopped.
func TestTurnErrorFromNode(t *testing.T) {
	codex := proto.Session{State: proto.StateUnread, LastText: "我先跑一下测试", TurnError: "unexpected status 503 Service Unavailable",
		TurnErrorKind: proto.TurnErrorTransient}
	if got, kind := turnError(codex); got != codex.TurnError || kind != proto.TurnErrorTransient {
		t.Errorf("stopped: %q, %q", got, kind)
	}
	codex.State = proto.StateIdle
	if got, _ := turnError(codex); got != codex.TurnError {
		t.Errorf("seen: %q", got)
	}
	codex.State = proto.StateWorking // it took the "Continue" up: the old error is gone
	if got, kind := turnError(codex); got != "" || kind != "" {
		t.Errorf("working: %q, %q", got, kind)
	}
	// Without the node's word, Claude Code's answer still says it.
	claude := proto.Session{State: proto.StateUnread, LastText: "API Error: 529 Overloaded"}
	if got, kind := turnError(claude); got != claude.LastText || kind != "" {
		t.Errorf("claude: %q, %q", got, kind)
	}
}

func TestTurnError(t *testing.T) {
	for _, tc := range []struct {
		state, text string
		cut         bool
	}{
		{proto.StateUnread, "API Error: Connection lost mid-response.", true},
		{proto.StateIdle, "  API Error: 529 Overloaded", true},
		{proto.StateUnread, "There's an issue with the selected model (x). It may not exist.", true},
		{proto.StateUnread, "修好了 API Error: Connection lost 时的崩溃", false},
		{proto.StateUnread, "修好了", false},
		{proto.StateWorking, "API Error: Connection lost mid-response.", false},
		{proto.StateNeedsYou, "API Error: Connection lost mid-response.", false},
	} {
		got, kind := turnError(proto.Session{State: tc.state, LastText: tc.text})
		if (got != "") != tc.cut || kind != "" {
			t.Errorf("turnError(%s, %q) = %q, %q", tc.state, tc.text, got, kind)
		}
	}
}

// A live terminal row whose node kept StatusBlocked (for example, a generic dialog or approval overlay confirmed by
// the node's screen read, or before an approval card reaches the manager) must remain StateNeedsYou in the assistant
// even when PendingInteractions is 0 and ActivityAt keeps advancing.
func TestDecorateInventoryPreservesNodeBlockedStatus(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s

	makeRaw := func(status string, activityAt time.Time) proto.Session {
		at := activityAt
		return proto.Session{
			SessionID: "s1", Agent: "codex", CodexRoute: "terminal", AsksRead: true,
			Status: status, AttentionReason: "waiting",
			Activity: "Running command", ActivityAt: &at,
			UpdatedAt: activityAt,
		}
	}

	// Simulate the session already being in StateNeedsYou for 20s while ActivityAt advances.
	s.fleet.mu.Lock()
	s.fleet.stateMarks.Set("m1", "s1", proto.StateNeedsYou, time.Now().Add(-20*time.Second))
	s.fleet.mu.Unlock()

	for pass := 1; pass <= 2; pass++ {
		out := s.decorateInventory("m1", []proto.Session{makeRaw(proto.StatusBlocked, time.Now().Add(-time.Second))}, true)
		if len(out) != 1 || out[0].State != proto.StateNeedsYou || out[0].Status != proto.StatusBlocked {
			t.Fatalf("pass %d: got state=%s status=%s, want needs_you/blocked", pass, out[0].State, out[0].Status)
		}
	}

	// Once the node clears stale StatusBlocked after a fresh screen read and reports StatusWorking, the row becomes working.
	outWorking := s.decorateInventory("m1", []proto.Session{makeRaw(proto.StatusWorking, time.Now().Add(-time.Second))}, true)
	if len(outWorking) != 1 || outWorking[0].State != proto.StateWorking || outWorking[0].Status != proto.StatusWorking {
		t.Fatalf("node-validated working: got state=%s status=%s, want working", outWorking[0].State, outWorking[0].Status)
	}
}
