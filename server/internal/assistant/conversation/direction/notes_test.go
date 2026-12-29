package direction

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
)

// send is the policy step of one send to conversation id: its role in the supplement, then its notes block.
func (o *Owner) send(ctx context.Context, id, block string, role supervisionrole.Role) (string, supervisionrole.Role) {
	_ = o.RecordRole(ctx, "a", id, role)
	block, role, _ = o.NotesInEffect(ctx, id, block, true, role)
	return block, role
}

// settled fails unless nothing is in flight.
func (o *Owner) settled(t *testing.T, when string) {
	t.Helper()
	if len(o.inflight) != 0 || len(o.roles.inflight) != 0 {
		t.Fatalf("%s: in flight: notes %v, roles %v", when, o.inflight, o.roles.inflight)
	}
}

func TestARefusedSendPutsTheBlockAndTheRoleBack(t *testing.T) {
	was := "v1"
	o, m, _ := owned(t, map[string]*Direction{"lead": {NotesInEffect: &was, RoleInEffect: "leader"}})
	for _, id := range []string{"lead", "side"} {
		ctx, carry := WithNotesCarry(t.Context(), "m1")
		o.send(ctx, id, "v2", supervisionrole.RoleSide())
		if _, same := o.ResumeNotes(t.Context(), id, "m1"); same != carry {
			t.Fatalf("%s: the send in flight was not found", id)
		}
		m.fail("", "*")
		o.SettleNotes(t.Context(), carry, false)
		m.fail("", "")
		o.settled(t, id)
	}
	if d := o.Of("lead"); *d.NotesInEffect != "v1" || d.RoleInEffect != "leader" {
		t.Fatalf("lead: %+v", d)
	}
	if role, ok := o.WorkingRole(t.Context(), "a", "side"); ok {
		t.Fatalf("side kept %v", role)
	}
	m.mu.Lock()
	logs := len(m.logs)
	m.mu.Unlock()
	if logs != 2 || !m.logged("roll back assistant supervision role: store down") {
		t.Fatalf("%d failures logged, want both", logs)
	}
}

func TestASettledSendRecordsNoRoleAgain(t *testing.T) {
	o, _, _ := owned(t, nil)
	ctx, carry := WithNotesCarry(t.Context(), "m1")
	o.SettleNotes(ctx, carry, false)
	o.send(ctx, "side", "", supervisionrole.RoleSide()) // its policy step comes late, on the same carry
	if role, ok := o.WorkingRole(ctx, "a", "side"); ok {
		t.Fatalf("a settled send recorded %v, which nobody will settle", role)
	}
	o.settled(t, "after the late step")
}

func TestAnOwnersMessageWithoutANoticeIsSettled(t *testing.T) {
	for _, look := range []func(o *Owner, ctx context.Context){
		func(o *Owner, ctx context.Context) {
			_, _, _ = o.NotesInEffect(ctx, "side", "", false, supervisionrole.RoleSide())
		},
		func(o *Owner, ctx context.Context) { o.ResumeNotes(ctx, "side", "other") },
		func(o *Owner, ctx context.Context) { o.OwnerNotes(ctx, "side", "other") },
	} {
		o, _, c := owned(t, nil)
		ctx, carry := o.OwnerNotes(t.Context(), "side", "m1")
		o.send(ctx, "side", "", supervisionrole.RoleSide())
		o.OwnerNotesSent(ctx, carry, "m1")
		// The conversation leads now, so its record is asked for.
		if _, _, err := o.Promote(ctx, "side", "a", "", ""); err != nil {
			t.Fatal(err)
		}
		c.add(notesOwnerWait)
		look(o, t.Context())
		o.settled(t, "past the wait")
		o.OwnerNotesOutcome(ctx, 0, "side", "m1", false) // the late notice changes nothing
		if held := o.roles.m[supervisionRoleKey("a", "side")]; held != "side" {
			t.Fatalf("an outcome never learned took the role back: %q", held)
		}
	}
}

func TestAnOwnersRefusedMessageNeverComesBack(t *testing.T) {
	was := "v1"
	o, _, c := owned(t, map[string]*Direction{"lead": {NotesInEffect: &was, RoleInEffect: "leader"}})
	ctx, carry := o.OwnerNotes(t.Context(), "lead", "m1")
	o.send(ctx, "lead", "v2", supervisionrole.RoleLeader())
	o.OwnerNotesSent(ctx, carry, "m1")
	o.SettleNotes(ctx, carry, false) // it was queued instead
	o.settled(t, "refused")
	if _, retry := o.OwnerNotes(t.Context(), "lead", "m1"); retry != nil {
		t.Fatal("the retry of a settled message moves the block")
	}
	c.add(notesOwnerWait + time.Minute)
	o.OwnerNotesOutcome(t.Context(), 0, "lead", "m1", true)
	if d := o.Of("lead"); *d.NotesInEffect != "v1" {
		t.Fatalf("a late notice confirmed a move already put back: %q", *d.NotesInEffect)
	}
}

func TestAnUnknownStoredRoleFailsClosed(t *testing.T) {
	was := "v1"
	o, _, _ := owned(t, map[string]*Direction{"lead": {NotesInEffect: &was, RoleInEffect: "future"}})
	if _, _, err := o.NotesInEffect(t.Context(), "lead", "v2", false, supervisionrole.RoleLeader()); err == nil {
		t.Fatal("a role this manager does not know was taken for one it does")
	}
}

// One carry's outcome races its own policy step (the hub's refusal and the loopback send). Whoever is first, nothing
// stays in flight and a refused role is not kept.
func TestSettlingRacesThePolicyStep(t *testing.T) {
	o, _, _ := owned(t, nil)
	for i := range 200 {
		ctx, carry := WithNotesCarry(t.Context(), "m1")
		var wg sync.WaitGroup
		wg.Go(func() { o.SettleNotes(t.Context(), carry, false) })
		for range 2 { // the message and the hub's retry of it, tied to one carry
			wg.Go(func() { o.send(ctx, "side", "", supervisionrole.RoleSide()) })
		}
		wg.Go(func() { _, _, _ = o.NotesInEffect(ctx, "side", "", true, supervisionrole.RoleSide()) }) // the role is being recorded
		wg.Wait()
		o.settled(t, "race")
		if role, ok := o.WorkingRole(t.Context(), "a", "side"); ok {
			t.Fatalf("round %d kept %v", i, role)
		}
	}
}
