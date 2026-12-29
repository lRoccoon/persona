package direction

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// saveTimeout is how long one save may take, whatever became of the request that asked for it.
const saveTimeout = 5 * time.Second

// Core is the part of platform.Base the owner uses.
type Core interface {
	Store() platform.Store
	Logf(format string, args ...any)
}

// Owner holds the direction records, the roles beside them and the leaders' reports.
type Owner struct {
	core  Core
	now   func() time.Time
	after func(time.Duration, func()) *time.Timer

	mu         sync.Mutex
	loaded     bool
	m          map[string]*Direction // by leader conversation id
	todoLabels map[string]string     // last labels observed by Sync, including fallbacks
	armed      bool                  // a compare is scheduled
	timer      *time.Timer           // its timer while armed
	runs       sync.WaitGroup        // callbacks scheduled or running; Stop waits for them
	// inflight: by conversation, the moves of its notes block in effect and the owner's messages whose outcomes are
	// not yet known (notes.go); ownerSeen: the owner's latest message ids it gave parameters for (OwnerNotes); namedOn:
	// one more than the newest connection to the hub on which a notice named its message (0 none), so its notices name
	// their messages (OwnerNotesOutcome). In memory only.
	inflight  map[string]*notesFlight
	ownerSeen map[string][]string
	namedOn   uint64

	// seats is the supervisors' role cache, which every saved record makes stale. It has its own lock.
	seats    supervisionstore.Cache
	handoffs convpins.DirectionHandoff
	roles    supervisionRoleBook
	reports  leaderReportBook
}

// New is the owner on its providers; now and after are the clock and its timers (time.Now, time.AfterFunc).
func New(core Core, now func() time.Time, after func(time.Duration, func()) *time.Timer) *Owner {
	return &Owner{core: core, now: now, after: after}
}

// load reads the records once; o.mu is held. A failed read leaves them unloaded: nothing is told or saved over them.
func (o *Owner) load(ctx context.Context) bool {
	if o.loaded {
		return true
	}
	st := o.core.Store()
	m, err := convpins.LoadDirectionBooks(ctx, st, func(d *Direction) { d.ConversationOnly = true }, func(dst, src *Direction) {
		convpins.InheritConversationMetadata(&dst.Notes, &dst.NotesAt, &dst.NotesLastAt, &dst.AutoReviewPolicy, &dst.Progress,
			&dst.NotesInEffect, &dst.RoleInEffect, src.Notes, src.NotesAt, src.NotesLastAt, src.AutoReviewPolicy, src.Progress, src.NotesInEffect, src.RoleInEffect)
	})
	if err != nil {
		o.core.Logf("load assistant directions: %v", err)
		return false
	}
	if st, ok := st.(interface {
		OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
	}); ok {
		outside, err := st.OutsideDirections(ctx)
		if err != nil {
			o.core.Logf("load outside directions: %v", err)
			return false
		}
		for id, ref := range outside {
			if d := m[id]; d != nil {
				d.Outside = &DirectionOutside{MachineID: ref.MachineID, SessionID: ref.SessionID}
			}
		}
	}
	o.m, o.loaded = m, true
	return true
}

// save durably saves the records, returning a failure an authoritative writer must not hide; o.mu is held.
func (o *Owner) save(ctx context.Context) error {
	st := o.core.Store()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	defer o.seats.Invalidate()
	return convpins.SaveDirectionBooks(ctx, st, o.m, conversationOnly)
}

// saveLogged saves records whose change stands in memory whether or not the save took; o.mu is held.
func (o *Owner) saveLogged(ctx context.Context) {
	if err := o.save(ctx); err != nil {
		o.core.Logf("save assistant directions: %v", err)
	}
}

func conversationOnly(d *Direction) bool { return d.ConversationOnly }

// unload has the next look read the records again, as a commit that wrote them left them; o.mu is held.
func (o *Owner) unload() {
	o.loaded = false
	o.seats.Invalidate()
}

// GuardBatchWrite runs a settings batch that writes values. One that writes the records' row keeps every other writer
// of them out until it is saved.
func (o *Owner) GuardBatchWrite(values map[string]any, write func() error) error {
	if values[settings.DirectionsKey] == nil {
		return write()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := write(); err != nil {
		return err
	}
	o.unload()
	return nil
}

// Snapshot is a copy of direction id's record and whether there is one; loaded is false while they cannot be read. A
// current leader without its first Sync has no record yet.
func (o *Owner) Snapshot(ctx context.Context, id string) (d Direction, known, loaded bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return Direction{}, false, false
	}
	return o.copyOf(id)
}

// Cached is Snapshot without ever reading the store: loaded is false until something else has.
func (o *Owner) Cached(id string) (d Direction, known, loaded bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.loaded {
		return Direction{}, false, false
	}
	return o.copyOf(id)
}

func (o *Owner) copyOf(id string) (d Direction, known, loaded bool) {
	if d := o.m[id]; d != nil {
		return d.copied(), true, true
	}
	return Direction{}, false, true
}

// Of is a copy of direction id's record, nil when it has none or the records cannot be read.
func (o *Owner) Of(id string) *Direction {
	if d, known, _ := o.Snapshot(context.Background(), id); known {
		return &d
	}
	return nil
}

// All is a copy of every record by id; loaded is false while they cannot be read.
func (o *Owner) All(ctx context.Context) (all map[string]Direction, loaded bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return nil, false
	}
	all = make(map[string]Direction, len(o.m))
	for id, d := range o.m {
		all[id] = d.copied()
	}
	return all, true
}

// Projects are the projects the directions are filed under, after more: the slugs whose names name every direction.
func (o *Owner) Projects(ctx context.Context, more ...string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := slices.Clone(more)
	if !o.load(ctx) {
		return out
	}
	for _, d := range o.m {
		if d.Project != "" {
			out = append(out, d.Project)
		}
	}
	return out
}

// Views are the records as the session lists carry them, by leader conversation id (ended ones too: their
// conversation stays, and says it was a direction); false while they could not be read.
func (o *Owner) Views(ctx context.Context) (map[string]*proto.Direction, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return nil, false
	}
	out := make(map[string]*proto.Direction, len(o.m))
	for id, d := range o.m {
		if d.Outside != nil || d.ConversationOnly {
			continue // outside directions have no conversation; conversation-only records are not legacy directions
		}
		out[id] = &proto.Direction{Project: d.Project, By: d.By, At: d.At, EndedAt: dup(d.EndedAt)}
	}
	return out, true
}

// ShareSeats is dir on the role cache the records keep fresh.
func (o *Owner) ShareSeats(dir supervisionstore.Directory, leaders []string, tracks func(context.Context, func(string, string, string)), changed func(context.Context, []string, []string)) supervisionstore.Directory {
	return dir.Shared(&o.seats, leaders, tracks, changed)
}

// SeatsChanged has the supervisors' roles read again.
func (o *Owner) SeatsChanged() { o.seats.Invalidate() }

// ProfileChanged keeps the supervisors' roles consistent with a committed profile.
func (o *Owner) ProfileChanged(main, background string, leaders []string) {
	o.seats.ProfileChanged(main, background, leaders)
}

// Handoffs runs a direction's replacement by another conversation.
func (o *Owner) Handoffs() *convpins.DirectionHandoff { return &o.handoffs }
