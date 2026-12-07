package fleetinventory

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ChangedMachines returns machines whose session list needs to be refreshed.
func ChangedMachines(old, now map[string]assistantwire.SessionView) []string {
	var out []string
	add := func(mid string) {
		if !slices.Contains(out, mid) {
			out = append(out, mid)
		}
	}
	for id, v := range now {
		o, ok := old[id]
		if !ok || !SameListView(o, v) {
			add(v.MachineID)
			if ok {
				add(o.MachineID)
			}
		}
	}
	for id, o := range old {
		if _, ok := now[id]; !ok {
			add(o.MachineID)
		}
	}
	return out
}

// SameListView compares the fields that drive session list refreshes for a matched session ID.
// Direction changes are published by the direction tree.
func SameListView(a, b assistantwire.SessionView) bool {
	return a.MachineID == b.MachineID && a.Title == b.Title && a.Archived == b.Archived &&
		a.Origin == b.Origin && a.OriginRef == b.OriginRef && a.OpenedBy == b.OpenedBy && a.Supervising == b.Supervising &&
		slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Queued, b.Queued) &&
		slices.EqualFunc(a.Undelivered, b.Undelivered, sameUndelivered) && sameModelPick(a.ModelPick, b.ModelPick)
}

func sameModelPick(a, b *proto.ModelPick) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func sameUndelivered(a, b proto.UndeliveredMessage) bool {
	sameNext := a.NextAt == b.NextAt || a.NextAt != nil && b.NextAt != nil && a.NextAt.Equal(*b.NextAt)
	return a.ID == b.ID && a.Text == b.Text && a.Images == b.Images && a.State == b.State &&
		a.Attempts == b.Attempts && a.Error == b.Error && a.DeleteOnly == b.DeleteOnly && a.Queued == b.Queued &&
		a.Computer == b.Computer && a.Reason == b.Reason && a.Ahead == b.Ahead && a.Behind == b.Behind &&
		a.BlockedBy == b.BlockedBy && a.Blocker == b.Blocker && a.BackgroundTasksCount == b.BackgroundTasksCount &&
		a.At.Equal(b.At) && a.Since.Equal(b.Since) && a.Deadline.Equal(b.Deadline) && sameNext &&
		slices.EqualFunc(a.BackgroundTasks, b.BackgroundTasks, func(a, b proto.BlockingBackgroundTask) bool {
			return a.Description == b.Description && a.StartedAt.Equal(b.StartedAt)
		})
}
