package direction

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/prompts"
)

// NotesFrom is the notes an editor started from: their time, nil when there were none.
type NotesFrom struct{ At *time.Time }

// NotesChanged is a direction's notes as they are, when they are no longer the ones an edit started from.
type NotesChanged struct {
	Notes string
	At    *time.Time
}

func (e *NotesChanged) Error() string { return "the direction's notes changed since they were read" }

// SaveNotes keeps notes on e's conversation; "" clears them. from, when the editor said what it started from, must still
// be the notes' time, else nothing changes and *NotesChanged says what is there now. before is what a current leader or
// noted conversation was told until now (nil: neither): the baseline NotesInEffect keeps while it works when no send has
// recorded one yet, used only if the notes are still the ones it read. It returns the notes' time and whether they
// changed.
func (o *Owner) SaveNotes(ctx context.Context, e Edit, notes string, from *NotesFrom, before *prompts.DirectionNotes) (at *time.Time, saved bool, err error) {
	saved, err = o.edit(ctx, e, func(d *Direction) (bool, error) {
		if from != nil && !convpins.SameNotesAt(d.NotesAt, from.At) {
			return false, &NotesChanged{Notes: d.Notes, At: dup(d.NotesAt)}
		}
		changed := d.Notes != notes
		if changed {
			d.setNotes(notes, before, o.now())
		}
		at = dup(d.NotesAt)
		return changed, nil
	})
	if err != nil {
		return nil, false, err
	}
	return at, saved, nil
}

func (d *Direction) setNotes(notes string, before *prompts.DirectionNotes, now time.Time) {
	if d.NotesInEffect == nil && before != nil && before.Notes == d.Notes {
		block := prompts.RenderDirectionNotes(*before)
		d.NotesInEffect = &block
	}
	d.Notes = notes
	if d.NotesLastAt == nil {
		d.NotesLastAt = d.NotesAt
	}
	if notes == "" {
		d.NotesAt = nil
	} else {
		at := convpins.NextNotesAt(d.NotesLastAt, now)
		d.NotesAt, d.NotesLastAt = &at, &at
	}
}

// NotesInEffect is the notes block and leader/side role conversation id's policy carries on this send (#11392). A send
// that finds it idle takes both as they are now and keeps them with the direction's record; any other send takes those
// in effect, so edits and owner pin changes wait for an idle process instead of changing its fingerprint at work.
//
// Only a send whose outcome its caller reports moves the block: one whose ctx holds a NotesCarry (WithNotesCarry),
// which this fills in. Any other send takes the last confirmed block, not one a send still in flight moved, which may
// yet be put back while this send's process runs it: the node's own request for what its message runs on
// (assistant.model), and the parameters the manager makes before it sends them through call, which takes them again
// with a carry of its own.
//
// A carry whose policy step already ran (the hub's retry of the owner's message while the first attempt still waits
// for its notice, OwnerNotes) moves nothing. While that attempt's move is in flight it carries the newest block in
// flight, the block in effect: that move's own, so the one notice settles the block that went, unless a later message
// moved the block again, whose block the lead runs if that message went in; else the last confirmed block, as a send
// no one reports.
func (o *Owner) NotesInEffect(ctx context.Context, id, block string, idle bool, role supervisionrole.Role) (string, supervisionrole.Role, error) {
	word := supervisionRoleWord(role)
	block, inEffect := o.notesInEffect(ctx, id, block, idle, word)
	if inEffect == word {
		return block, role, nil
	}
	held, ok := validSupervisionRole(inEffect) // the record keeps the word it was given; one not known here fails closed
	if !ok {
		return "", held, fmt.Errorf("unknown supervision role %q", inEffect)
	}
	return block, held, nil
}

func (o *Owner) notesInEffect(ctx context.Context, id, block string, idle bool, role string) (string, string) {
	carry := carryOf(ctx)
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.load(ctx) {
		return block, role
	}
	d := o.m[id]
	if d == nil {
		if carry != nil && !carry.settled && !carry.owner && o.carryHasRole(carry) {
			carry.id = id
			if carry.msg != "" {
				o.trackCall(id, carry)
			}
		}
		return block, role
	}
	o.expireOwnerNotes(ctx, id)
	if carry != nil && (carry.id != "" || carry.settled) {
		if !carry.settled && carry.id == id && carry.move != nil {
			if f := o.inflight[id]; f != nil && slices.Contains(f.moved, carry.move) {
				latest := f.moved[len(f.moved)-1]
				return latest.block, latest.role
			}
		}
		carry = nil
	}
	switch {
	case carry == nil:
		if given, confirmedRole := o.inflight[id].confirmed(); given != nil {
			if confirmedRole != "" {
				role = confirmedRole
			}
			return *given, role
		}
		if d.NotesInEffect != nil {
			block = *d.NotesInEffect
		}
		if d.RoleInEffect != "" {
			role = d.RoleInEffect
		}
		return block, role
	case !idle:
		if d.NotesInEffect != nil {
			block = *d.NotesInEffect
		}
		if d.RoleInEffect != "" {
			role = d.RoleInEffect
		}
	case d.NotesInEffect == nil || *d.NotesInEffect != block || d.RoleInEffect != role:
		f := o.flight(id)
		f.moved = append(f.moved, &notesMove{prev: d.NotesInEffect, block: block,
			prevRole: d.RoleInEffect, role: role})
		if len(f.moved) > notesInFlightMost {
			f.moved = f.moved[1:] // its outcome no longer counts: its block is kept
		}
		given := block
		d.NotesInEffect = &given
		d.RoleInEffect = role
		o.saveLogged(ctx)
	}
	carry.id, carry.move = id, o.inflight[id].carrying(block, role)
	if !carry.owner && carry.msg != "" {
		o.trackCall(id, carry)
	}
	return block, role
}

// notesFlight is what is in flight for one conversation's notes block: the moves of the block in effect whose sends'
// outcomes are not all known, and the owner's messages the hub has yet to report, each oldest first.
type notesFlight struct {
	moved []*notesMove
	owner []notesOwnerSend
	calls []*NotesCarry
}

// notesMove is a send's move of the notes block and role in effect. carriers are the sends in flight that carry both.
// prevRole and role are the words the direction's RoleInEffect stores (supervisionRoleWord): a refused move puts
// prevRole back as it was, a word this manager does not know or none ("") included.
type notesMove struct {
	prev     *string
	block    string
	prevRole string
	role     string
	carriers int
}

// NotesCarry is one send's part in its conversation's notes block (WithNotesCarry): the conversation its policy step
// ran for ("" until it ran for one with a direction record), the move in flight whose block it carries (nil: none,
// or settled), and whether it is the owner's message waiting for the hub's notice (OwnerNotesSent).
type NotesCarry struct {
	id, msg        string
	move           *notesMove
	role           *supervisionRoleMove
	owner, settled bool
	roleDone       bool
}

// NotesMessage is the message id a send's params name ("" none).
func NotesMessage(p map[string]any) string {
	s1, _ := p["client_msg_id"].(string)
	s2, _ := p["once_id"].(string)
	return cmp.Or(s1, s2)
}

func (o *Owner) trackCall(id string, carry *NotesCarry) {
	f := o.flight(id)
	if !slices.Contains(f.calls, carry) {
		f.calls = append(f.calls, carry)
	}
}

// ResumeNotes is ctx for a send of message msg that came back to the manager, and the carry it goes on with: the one ctx
// holds, else the one still in flight for that message (nil: none).
func (o *Owner) ResumeNotes(ctx context.Context, id, msg string) (context.Context, *NotesCarry) {
	if carry := carryOf(ctx); carry != nil {
		return ctx, carry
	}
	if carry := o.notesInFlight(ctx, id, msg); carry != nil {
		return context.WithValue(ctx, notesCarryKey{}, carry), carry
	}
	return ctx, nil
}

func (o *Owner) notesInFlight(ctx context.Context, id, msg string) *NotesCarry {
	if id == "" || msg == "" {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.expireOwnerNotes(ctx, id)
	f := o.inflight[id]
	if f == nil {
		return nil
	}
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].msg == msg {
			return f.calls[i]
		}
	}
	for i := len(f.owner) - 1; i >= 0; i-- {
		if f.owner[i].msg == msg {
			return f.owner[i].carry
		}
	}
	return nil
}

// notesOwnerSend is the owner's message msg (its client_msg_id; "" none) the hub was given parameters for at at, until
// its notice comes.
type notesOwnerSend struct {
	carry *NotesCarry
	msg   string
	at    time.Time
}

type notesCarryKey struct{}

func carryOf(ctx context.Context) *NotesCarry {
	carry, _ := ctx.Value(notesCarryKey{}).(*NotesCarry)
	return carry
}

// WithNotesCarry is ctx for one send, of message msg ("" none), whose outcome its caller reports with SettleNotes (the
// manager's own sends) or has the hub report (the owner's messages, OwnerNotesSent): its policy step may move the block
// in effect.
func WithNotesCarry(ctx context.Context, msg string) (context.Context, *NotesCarry) {
	c := &NotesCarry{msg: msg}
	return context.WithValue(ctx, notesCarryKey{}, c), c
}

// notesInFlightMost is how many moves, and how many of the owner's messages, one conversation keeps in flight; the
// oldest beyond it is dropped as if its outcome were never learned.
const notesInFlightMost = 8

// notesSeenMost is how many of the owner's latest message ids the manager keeps per conversation, to know a retry of
// one it already gave parameters for (OwnerNotes).
const notesSeenMost = 64

// notesOwnerWait is how long the owner's message waits for the hub's notice: longer than the hub waits for any send to
// go in (its sendWait). One whose notice has not come by then gets none (the hub did not send it after all, it stopped
// while sending it, or the notice was lost while the manager was away), and counts as an outcome never learned.
const notesOwnerWait = 10 * time.Minute

// flight is conversation id's flight, made if it has none; o.mu is held.
func (o *Owner) flight(id string) *notesFlight {
	if o.inflight == nil {
		o.inflight = map[string]*notesFlight{}
	}
	f := o.inflight[id]
	if f == nil {
		f = &notesFlight{}
		o.inflight[id] = f
	}
	return f
}

// tidyFlight drops conversation id's flight once nothing is in it; o.mu is held.
func (o *Owner) tidyFlight(id string) {
	if f := o.inflight[id]; f != nil && len(f.moved) == 0 && len(f.owner) == 0 && len(f.calls) == 0 {
		delete(o.inflight, id)
	}
}

// carrying is the newest move in flight to block and role, now carried by one more send; nil when none is.
func (f *notesFlight) carrying(block, role string) *notesMove {
	if f == nil {
		return nil
	}
	for i := len(f.moved) - 1; i >= 0; i-- {
		if m := f.moved[i]; m.block == block && m.role == role {
			m.carriers++
			return m
		}
	}
	return nil
}

// confirmed is the last confirmed block and role: those before the oldest move in flight (nil block: none in flight).
// With none recorded before that move, its own values are what every send before it gave the conversation.
func (f *notesFlight) confirmed() (*string, string) {
	if f == nil || len(f.moved) == 0 {
		return nil, ""
	}
	m := f.moved[0]
	block, role := m.prev, m.prevRole
	if block == nil {
		block = &m.block
	}
	if role == "" {
		role = m.role
	}
	return block, role
}

// SettleNotes settles carry's send once its outcome is known (#11392); a send that never left counts as not taken.
func (o *Owner) SettleNotes(ctx context.Context, carry *NotesCarry, taken bool) {
	if carry == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if carry.owner && carry.id != "" {
		if f := o.inflight[carry.id]; f != nil {
			if i := slices.IndexFunc(f.owner, func(sent notesOwnerSend) bool { return sent.carry == carry }); i >= 0 {
				f.owner = slices.Delete(f.owner, i, i+1)
			}
		}
	}
	o.settleNotes(ctx, carry, taken)
}

// settleNotes is SettleNotes with o.mu held.
func (o *Owner) settleNotes(ctx context.Context, carry *NotesCarry, taken bool) {
	if carry == nil {
		return
	}
	carry.settled = true
	o.settleRole(ctx, carry, taken)
	if carry.id != "" {
		if f := o.inflight[carry.id]; f != nil {
			if i := slices.Index(f.calls, carry); i >= 0 {
				f.calls = slices.Delete(f.calls, i, i+1)
			}
		}
		if carry.move == nil {
			o.tidyFlight(carry.id)
		}
	}
	if carry.move == nil {
		return
	}
	m, id := carry.move, carry.id
	carry.move = nil
	f := o.inflight[id]
	i := -1
	if f != nil {
		i = slices.Index(f.moved, m)
	}
	switch {
	case i < 0: // a later move was taken, or it was dropped
		return
	case taken:
		f.moved = f.moved[i+1:]
	case m.carriers > 1:
		m.carriers--
		return
	default:
		f.moved = slices.Delete(f.moved, i, i+1)
		if i < len(f.moved) {
			f.moved[i].prev = m.prev
			f.moved[i].prevRole = m.prevRole
		} else if d := o.m[id]; o.loaded && d != nil && d.NotesInEffect != nil && *d.NotesInEffect == m.block && d.RoleInEffect == m.role {
			d.NotesInEffect = m.prev
			d.RoleInEffect = m.prevRole
			o.saveLogged(ctx)
		}
	}
	o.tidyFlight(id)
}

// OwnerNotes is ctx for the hub's request for the parameters of the owner's message msg (its client_msg_id; ""
// none) to conversation id (assistant.send_params, bus.go), and the carry its policy step fills in (nil: none). A
// message the manager already gave parameters for is the hub's retry, which moves nothing. While the first attempt
// still waits for its notice, the retry is tied to it: it carries the block that attempt carried while that move is in
// flight (notesInEffect), and the one notice settles it, for the hub sends the retry only when the first attempt
// reached nothing, and else answers it from its record without a notice. Once nothing waits for it (settled, or past
// notesOwnerWait), the retry has no carry: it takes the last confirmed block.
func (o *Owner) OwnerNotes(ctx context.Context, id, msg string) (context.Context, *NotesCarry) {
	if msg != "" {
		o.mu.Lock()
		o.expireOwnerNotes(ctx, id)
		var waiting *NotesCarry
		if f := o.inflight[id]; f != nil {
			if i := slices.IndexFunc(f.owner, func(sent notesOwnerSend) bool { return sent.msg == msg }); i >= 0 {
				waiting = f.owner[i].carry
			}
		}
		seen := slices.Contains(o.ownerSeen[id], msg)
		o.mu.Unlock()
		switch {
		case waiting != nil:
			return context.WithValue(ctx, notesCarryKey{}, waiting), waiting
		case seen:
			return ctx, nil
		}
	}
	return WithNotesCarry(ctx, "")
}

// OwnerNotesRefused: the parameters made with carry (OwnerNotes) were refused, and the hub sends nothing. A new
// message's move counts as not taken; a retry's leaves its first attempt waiting for that attempt's notice.
func (o *Owner) OwnerNotesRefused(ctx context.Context, carry *NotesCarry) {
	if carry == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !carry.owner {
		o.settleNotes(ctx, carry, false)
	}
}

// OwnerNotesSent: the hub sends the owner's message msg (its client_msg_id; "" none) whose parameters were made with
// carry (OwnerNotes, SendParams), and tells how it went by its notice (ConversationSent, OwnerNotesOutcome). A
// retry tied to its first attempt waits for that notice from now, as the newest message: the hub waits for the retry
// as long as for any send.
func (o *Owner) OwnerNotesSent(ctx context.Context, carry *NotesCarry, msg string) {
	if carry == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if carry.id == "" || carry.settled {
		return
	}
	o.expireOwnerNotes(ctx, carry.id)
	f := o.flight(carry.id)
	if carry.owner {
		if i := slices.IndexFunc(f.owner, func(sent notesOwnerSend) bool { return sent.carry == carry }); i >= 0 {
			sent := f.owner[i]
			sent.at = o.now()
			f.owner = append(slices.Delete(f.owner, i, i+1), sent) // oldest first, as expireOwnerNotes reads them
		}
		o.tidyFlight(carry.id)
		return
	}
	carry.owner = true
	f.owner = append(f.owner, notesOwnerSend{carry: carry, msg: msg, at: o.now()})
	if len(f.owner) > notesInFlightMost {
		o.settleNotes(ctx, f.owner[0].carry, true) // as if its outcome were never learned: its block is kept
		f.owner = f.owner[1:]
	}
	if msg != "" {
		if o.ownerSeen == nil {
			o.ownerSeen = map[string][]string{}
		}
		seen := append(o.ownerSeen[carry.id], msg)
		if len(seen) > notesSeenMost {
			seen = seen[len(seen)-notesSeenMost:]
		}
		o.ownerSeen[carry.id] = seen
	}
}

// OwnerNotesOutcome settles, by the hub's notice for conversation id, the owner's message msg (its client_msg_id) it
// names, and only that one. A notice that names none settles the oldest message without an id still waiting for its
// notice. Only while the hub has not shown, on the connection the notice came on (conn), that it names messages
// (an older hub names none) does such a notice settle the oldest message waiting when none without an id waits: a hub
// that names messages sends a notice without an id only for a message sent without one, such as one sent just before
// the manager restarted. A new connection may be to another version of the hub, so it shows that anew.
func (o *Owner) OwnerNotesOutcome(ctx context.Context, conn uint64, id, msg string, taken bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if msg != "" {
		o.namedOn = max(o.namedOn, conn+1) // a notice of an older connection handled late shows nothing of a newer one
	}
	o.expireOwnerNotes(ctx, id)
	f := o.inflight[id]
	if f == nil {
		return
	}
	i := slices.IndexFunc(f.owner, func(sent notesOwnerSend) bool { return sent.msg == msg })
	if i < 0 && msg == "" && len(f.owner) > 0 && o.namedOn != conn+1 {
		i = 0
	}
	if i < 0 {
		return
	}
	carry := f.owner[i].carry
	f.owner = slices.Delete(f.owner, i, i+1)
	o.settleNotes(ctx, carry, taken)
	o.tidyFlight(id)
}

// expireOwnerNotes settles the owner's messages to conversation id whose notice can no longer come
// (notesOwnerWait) as outcomes never learned: the block each carried is kept. o.mu is held.
func (o *Owner) expireOwnerNotes(ctx context.Context, id string) {
	f := o.inflight[id]
	if f == nil {
		return
	}
	now := o.now()
	i := 0
	for i < len(f.owner) && now.Sub(f.owner[i].at) >= notesOwnerWait {
		o.settleNotes(ctx, f.owner[i].carry, true)
		i++
	}
	f.owner = f.owner[i:]
	o.tidyFlight(id)
}
