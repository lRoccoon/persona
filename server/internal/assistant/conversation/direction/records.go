package direction

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Promote records conversation id as a leader the owner chose, filed under project ("": as it was) and named title unless
// it has a name. It returns the record and when it had ended before (zero: it had not).
func (o *Owner) Promote(ctx context.Context, id, machine, project, title string) (Direction, time.Time, error) {
	now := o.now().UTC() // before the wait for the lock: what the owner edits meanwhile is newer than the promotion
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return Direction{}, time.Time{}, ErrUnread
	}
	d := o.m[id]
	if d == nil {
		d = &Direction{MachineID: machine, At: now}
		o.m[id] = d
	}
	prev := convpins.PromoteDirectionRecord(d.Outside != nil, &d.MachineID, &d.EndedAt, &d.LastEndedAt, &d.At, &d.By, &d.ConversationOnly, machine, ByUser, now)
	d.Project = cmp.Or(project, d.Project)
	if name := CleanName(title); name != "" && d.Name == "" {
		d.Name, d.NameBy = name, ByUser
	}
	o.saveLogged(ctx)
	return d.copied(), prev, nil
}

// End ends direction id as the owner chose and returns its record; nil when the records cannot be read.
func (o *Owner) End(ctx context.Context, id string) *Direction {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return nil
	}
	now := o.now()
	d := o.m[id]
	if d == nil {
		d = &Direction{At: now}
		o.m[id] = d
	}
	convpins.EndRecord(&d.EndedAt, &d.By, ByUser, now)
	o.saveLogged(ctx)
	c := d.copied()
	return &c
}

// Rename names direction id (a leader now or before) as by chose; "" clears it (the fallbacks show again). It reports
// whether the record changed, and whether its name did.
func (o *Owner) Rename(ctx context.Context, id, name, by string) (changed, renamed bool, err error) {
	name = CleanName(name)
	if name == "" {
		by = ""
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return false, false, ErrUnread
	}
	d := o.m[id]
	if d == nil {
		return false, false, ErrNoDirection
	}
	oldName, oldBy := d.Name, d.NameBy
	if name == oldName && by == oldBy {
		return false, false, nil
	}
	d.Name, d.NameBy = name, by
	if err := o.save(ctx); err != nil {
		d.Name, d.NameBy = oldName, oldBy
		return false, false, err
	}
	return true, name != oldName, nil
}

// SaveProgress keeps p as direction id's latest. A leader Sync has not recorded yet, or an ordinary conversation
// reporting progress (ordinary), gets a record on machine.
func (o *Owner) SaveProgress(ctx context.Context, id, machine string, p assistantwire.LeaderProgressSnapshot, ordinary bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return ErrUnread
	}
	d := o.m[id]
	created := d == nil
	if created {
		d = &Direction{MachineID: machine, By: ByAssistant, At: p.At, ConversationOnly: ordinary}
		o.m[id] = d
	} else if d.Outside == nil && d.MachineID == "" && machine != "" {
		d.MachineID = machine
	}
	previous := d.Progress
	d.Progress = dup(&p)
	if err := o.save(ctx); err != nil {
		if created {
			delete(o.m, id)
		} else {
			d.Progress = previous
		}
		return err
	}
	return nil
}

// Edit is one conversation whose record the owner or an approved card edits.
type Edit struct {
	id, machine     string
	leads, mustLead bool
	mayCreate       func() bool
}

// NewEdit is an edit of conversation id, on machine. leads: it is a current leader; mustLead: refuse it when it is not;
// mayCreate: whether to make its record when it has none. It is asked once, under the records' lock and only then, so it
// must not come back to the owner's records.
func NewEdit(id, machine string, leads, mustLead bool, mayCreate func() bool) Edit {
	return Edit{id: id, machine: machine, leads: leads, mustLead: mustLead, mayCreate: mayCreate}
}

// edit runs change on e's record and saves it when change reports one; what was not saved is put back as it was. A
// record made for the edit goes again unless the edit was saved.
func (o *Owner) edit(ctx context.Context, e Edit, change func(d *Direction) (bool, error)) (saved bool, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return false, ErrUnread
	}
	d := o.m[e.id]
	switch {
	case d == nil && !e.mayCreate(), d != nil && e.mustLead && !e.leads:
		return false, ErrNoDirection
	case d == nil:
		d = &Direction{MachineID: e.machine, By: ByUser, At: o.now(), ConversationOnly: !e.leads}
		o.m[e.id] = d
		defer func() {
			if !saved {
				delete(o.m, e.id)
			}
		}()
	}
	previous := *d
	if changed, err := change(d); err != nil || !changed {
		return false, err
	}
	if err := o.save(ctx); err != nil {
		*d = previous
		return false, err
	}
	return true, nil
}

// SavePolicy keeps policy on e's conversation (nil expected skips the comparison with what is there), and reports
// whether that changed it.
func (o *Owner) SavePolicy(ctx context.Context, e Edit, policy assistantwire.AutoReviewPolicy, expected *assistantwire.AutoReviewPolicy) (bool, error) {
	return o.edit(ctx, e, func(d *Direction) (bool, error) {
		if expected != nil && d.AutoReviewPolicy != *expected {
			return false, ErrPolicyChanged
		}
		if d.AutoReviewPolicy == policy {
			return false, nil
		}
		d.AutoReviewPolicy = policy
		return true, nil
	})
}

// BatchRows are the rows a settings batch read and will write together.
type BatchRows interface {
	Snapshot(key string) any
	Put(key string, value any)
}

// NewBatchRow is where a settings batch reads the records' row into.
func NewBatchRow() any { return new(map[string]*Direction) }

// StagePolicy puts policy on direction id in a settings batch; false when the policy there is no longer before.
func (o *Owner) StagePolicy(b BatchRows, id string, before, policy assistantwire.AutoReviewPolicy) bool {
	return stage(b, id, func(d *Direction) bool {
		if d.AutoReviewPolicy != before {
			return false
		}
		d.AutoReviewPolicy = policy
		return true
	})
}

// StageNotes puts notes on direction id in a settings batch; false when the notes there are no longer before, of
// beforeAt. given is what the leader is told of itself now.
func (o *Owner) StageNotes(b BatchRows, id, before string, beforeAt *time.Time, notes string, given prompts.DirectionNotes) bool {
	return stage(b, id, func(d *Direction) bool {
		if d.Notes != before || !convpins.SameNotesAt(d.NotesAt, beforeAt) {
			return false
		}
		d.setNotes(notes, &given, o.now().UTC())
		return true
	})
}

func stage(b BatchRows, id string, change func(d *Direction) bool) bool {
	book := *b.Snapshot(settings.DirectionsKey).(*map[string]*Direction)
	d := book[id]
	if d == nil || !change(d) {
		return false
	}
	b.Put(settings.DirectionsKey, book)
	return true
}

// OutsideWriter stores a new outside direction.
type OutsideWriter interface {
	// Fenced refuses an outside Agent being closed right now. It is asked under the records' lock, where closing one
	// also looks for the direction that stands for it.
	Fenced() error
	// Create commits the direction's rows with the settings that made it a leader.
	Create(ctx context.Context, id string, ref db.OutsideDirection, values map[string]any) error
}

// CreateOutside makes direction id, named name and filed under project, for the outside Agent ref (zero: none). The
// records change only after its rows and profile are committed.
func (o *Owner) CreateOutside(ctx context.Context, id, name, project string, at time.Time, ref db.OutsideDirection, profile any, w OutsideWriter) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := w.Fenced(); err != nil {
		return err
	}
	if !o.load(ctx) {
		return ErrUnread
	}
	if o.m[id] != nil {
		return fmt.Errorf("%w: direction id already exists", ErrConflict)
	}
	stands := DirectionOutside{MachineID: ref.MachineID, SessionID: ref.SessionID}
	if ref.MachineID != "" {
		for other, d := range o.m {
			if d.EndedAt == nil && d.Outside != nil && *d.Outside == stands {
				return fmt.Errorf("%w: that Agent already stands for direction %s", ErrConflict, other)
			}
		}
	}
	next := maps.Clone(o.m)
	next[id] = &Direction{Outside: &stands, Project: project, By: ByUser, At: at, Name: name, NameBy: ByUser}
	if err := w.Create(ctx, id, ref, convpins.OutsideDirectionWriteValues(profile, next, conversationOnly)); err != nil {
		return err
	}
	o.m = next
	return nil
}

// Replace gives the direction of conversation from to conversation to in one guarded commit of w, with profile, the
// archive's edit filed and what swap observed. It returns the direction's name and project. title is from's own.
func (o *Owner) Replace(ctx context.Context, w settings.ProfileEdit, profile any, from, fromMachine, title, to, toMachine string, at time.Time, filed archive.Edit, swap convpins.Swap) (name, project string, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return "", "", convpins.ErrUnavailable
	}
	err = convpins.CommitHandoffSwap(ctx, w, profile, settings.DirectionsKey, filed, swap, to, func(next map[string]*Direction) error {
		for id, d := range next {
			if d != nil && o.m[id] != nil {
				d.Outside = o.m[id].Outside
			}
		}
		old := Direction{MachineID: fromMachine, By: ByUser, At: at}
		if d := next[from]; d != nil {
			if d.Outside != nil || d.EndedAt != nil {
				return convpins.ErrHandoffNotFound
			}
			old = *d
		}
		old.EndedAt = &at
		made := &Direction{
			MachineID: toMachine, Project: old.Project, By: cmp.Or(old.By, ByUser), At: at,
			Name: old.Name, NameBy: old.NameBy, Notes: old.Notes, NotesAt: old.NotesAt,
			NotesLastAt: old.NotesLastAt, AutoReviewPolicy: old.AutoReviewPolicy, Progress: dup(old.Progress),
		}
		if made.Name == "" && made.Project == "" {
			if shown := strings.TrimSpace(convpins.DirectionName("", title, "")); shown != "" {
				made.Name, made.NameBy = CleanName(shown), ByAssistant
			}
		}
		next[from], next[to] = &old, made
		name, project = made.Name, made.Project
		return nil
	})
	if err != nil {
		return "", "", err
	}
	// What was committed is one row of several: the next look reads the records whole.
	o.unload()
	return name, project, nil
}

// SaveSpaceProgress keeps p as the latest of a space's supervisor, by key.
func (o *Owner) SaveSpaceProgress(ctx context.Context, key string, p assistantwire.LeaderProgressSnapshot) error {
	b := &o.reports
	b.mu.Lock()
	defer b.mu.Unlock()
	if !o.loadReports(ctx) {
		return errors.New("cannot read supervisor progress")
	}
	if b.told.Progress == nil {
		b.told.Progress = map[string]assistantwire.LeaderProgressSnapshot{}
	}
	b.told.Progress[key] = p
	if err := o.saveReports(ctx); err != nil {
		b.loaded = false
		return err
	}
	return nil
}
