package direction

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// LeaderEvents is told of each leader that changed.
type LeaderEvents interface {
	LeaderChanged(assistantwire.LeaderChangedEvent)
}

// Soon runs compare once the changes of the next settle are in.
func (o *Owner) Soon(settle time.Duration, compare func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.armed {
		return
	}
	o.armed = true
	o.runs.Add(1)
	o.timer = o.after(settle, func() {
		defer o.runs.Done()
		o.mu.Lock()
		o.timer = nil
		o.mu.Unlock()
		compare()
	})
}

// Began takes a compare as under way: what is pending is dropped, and a change from now on schedules another.
func (o *Owner) Began() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dropTimer()
	o.armed = false
}

// Stop drops the pending compare and waits for one already running, so none logs after the service closed.
func (o *Owner) Stop() {
	o.mu.Lock()
	if o.dropTimer() {
		o.armed = false
	}
	o.mu.Unlock()
	o.runs.Wait()
}

func (o *Owner) dropTimer() (dropped bool) {
	if o.timer != nil && o.timer.Stop() {
		o.runs.Done()
		dropped = true
	}
	o.timer = nil
	return dropped
}

// Sync brings the records up to leaders and tells events (nil: nobody listens) what changed: a leader without a record
// gets one; one that left the list is ended; one made a leader again is no longer ended. Each leader's title and project
// are compared with what was last told; a difference is told once and remembered. machines are where the leaders are ("":
// not known), projects the ones the hub would file them under, and names the projects' names (namesKnown false:
// unreadable). at is the time of the whole compare, from before the machines were looked up: an owner's edit made since is
// newer than a record made here. It reports whether a record changed, and whether a direction's label did.
func (o *Owner) Sync(ctx context.Context, at time.Time, main string, leaders []string, machines, projects map[string]string, title func(id string) string, names map[string]string, namesKnown bool, events LeaderEvents) (changed, relabelled bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return false, false
	}
	current := map[string]bool{}
	for _, id := range leaders {
		if id == "" || id == main {
			continue
		}
		current[id] = true
		d := o.m[id]
		if d == nil {
			d = &Direction{MachineID: machines[id], By: ByAssistant, At: at}
			o.m[id], changed = d, true
		} else if d.Outside == nil && d.MachineID == "" && machines[id] != "" {
			d.MachineID, changed = machines[id], true
		}
		if !convpins.ReopenDirectionFence(&d.EndedAt, &d.LastEndedAt, nil, at, false).IsZero() {
			changed = true
		}
		if d.ConversationOnly {
			d.ConversationOnly, changed = false, true
		}
		if d.Project == "" && d.By == ByAssistant && projects[id] != "" { // never one the owner filed
			d.Project, changed = projects[id], true
		}
	}
	var notices []assistantwire.LeaderChangedEvent
	labels := make(map[string]string, len(o.m))
	for _, id := range slices.Sorted(maps.Keys(o.m)) {
		d := o.m[id]
		if d.ConversationOnly {
			continue // ordinary conversation record: never ended by leader sync or emitted as leader.changed
		}
		if !current[id] && d.EndedAt == nil {
			d.EndedAt, changed = &at, true
		}
		cur := LeaderTold{Title: title(id), Project: d.Project, Ended: d.EndedAt != nil}
		cur.Name = d.ShownName(cur.Title, names, namesKnown)
		if id != "" && id != main {
			labels[id] = cur.Name
		}
		if d.Outside != nil {
			cur.Title = cur.Name // no conversation title exists; event consumers still get a useful non-empty title
		}
		if d.Told != nil && *d.Told == cur || events == nil {
			continue
		}
		first := d.Told == nil
		d.Told, changed = &cur, true
		if first && cur.Ended {
			continue // ended before anyone was told of it: nothing to end
		}
		notices = append(notices, assistantwire.LeaderChangedEvent{ID: id, Title: cur.Title, Name: cur.Name, Project: cur.Project, Ended: cur.Ended})
	}
	if changed {
		o.saveLogged(ctx) // before telling: a crash between the two loses an event rather than repeating one
	}
	for _, n := range notices {
		events.LeaderChanged(n)
	}
	relabelled = !maps.Equal(o.todoLabels, labels)
	o.todoLabels = labels
	return changed, relabelled
}
