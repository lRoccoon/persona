package fleetinventory_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestChangedMachines(t *testing.T) {
	base := assistantwire.SessionView{MachineID: "mac", SessionID: "chat"}
	old := map[string]assistantwire.SessionView{base.SessionID: base}
	for _, tc := range []struct {
		name   string
		change func(*assistantwire.SessionView)
	}{
		{"title", func(v *assistantwire.SessionView) { v.Title = "Renamed" }},
		{"archive", func(v *assistantwire.SessionView) { v.Archived = true }},
		{"tags", func(v *assistantwire.SessionView) { v.Tags = []string{"work"} }},
		{"origin", func(v *assistantwire.SessionView) { v.Origin = "inbox" }},
		{"origin reference", func(v *assistantwire.SessionView) { v.OriginRef = "mail:1" }},
		{"opener", func(v *assistantwire.SessionView) { v.OpenedBy = "calendar" }},
		{"queued", func(v *assistantwire.SessionView) { v.Queued = []string{"relay"} }},
		{"supervising", func(v *assistantwire.SessionView) { v.Supervising = true }},
		{"model pick", func(v *assistantwire.SessionView) { v.ModelPick = &proto.ModelPick{Launcher: "claude"} }},
		{"undelivered", func(v *assistantwire.SessionView) { v.Undelivered = []proto.UndeliveredMessage{{ID: "msg-1"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := base
			tc.change(&view)
			if got := fleetinventory.ChangedMachines(old, map[string]assistantwire.SessionView{view.SessionID: view}); !slices.Equal(got, []string{"mac"}) {
				t.Fatalf("changed machines = %v, want [mac]", got)
			}
		})
	}
	moved := base
	moved.MachineID = "server"
	if got := fleetinventory.ChangedMachines(old, map[string]assistantwire.SessionView{moved.SessionID: moved}); !slices.Equal(got, []string{"server", "mac"}) {
		t.Fatalf("changed machines after a move = %v, want [server mac]", got)
	}
	if got := fleetinventory.ChangedMachines(old, nil); !slices.Equal(got, []string{"mac"}) {
		t.Fatalf("changed machines after removal = %v, want [mac]", got)
	}
	if got := fleetinventory.ChangedMachines(old, old); len(got) != 0 {
		t.Fatalf("unchanged views refreshed machines %v", got)
	}
}

func TestSameListViewUndelivered(t *testing.T) {
	next := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	view := func(at time.Time) assistantwire.SessionView {
		return assistantwire.SessionView{
			MachineID: "mac", SessionID: "chat", ModelPick: &proto.ModelPick{Launcher: "claude"},
			Undelivered: []proto.UndeliveredMessage{{ID: "msg-1", State: proto.UndeliveredWaiting, NextAt: &at,
				BackgroundTasks: []proto.BlockingBackgroundTask{{Description: "monitor", StartedAt: at}}}},
		}
	}
	old := view(next)
	if !fleetinventory.SameListView(old, view(next.In(time.FixedZone("east", 3600)))) {
		t.Fatal("equal retry and task times or model picks changed the list view")
	}
	for _, tc := range []struct {
		name   string
		change func(*proto.UndeliveredMessage)
	}{
		{"state", func(m *proto.UndeliveredMessage) { m.State = proto.UndeliveredFailed }},
		{"retry timestamp", func(m *proto.UndeliveredMessage) { later := next.Add(time.Second); m.NextAt = &later }},
		{"retry cleared", func(m *proto.UndeliveredMessage) { m.NextAt = nil }},
		{"background task", func(m *proto.UndeliveredMessage) { m.BackgroundTasks[0].Description = "backup" }},
		{"background task time", func(m *proto.UndeliveredMessage) { m.BackgroundTasks[0].StartedAt = next.Add(time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := view(next)
			tc.change(&changed.Undelivered[0])
			if fleetinventory.SameListView(old, changed) {
				t.Fatal("a changed undelivered message left the list view equal")
			}
		})
	}
}
