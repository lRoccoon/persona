// Package cardbooktest puts cards into a cardbook.Book in the state a test starts from, and tells what became of them.
// Everything goes through the operations the product uses, so a test cannot make a card the product never would.
//
//persona:layer testkit
package cardbooktest

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/proto"
)

// Card is a pending card a test starts from.
type Card struct {
	Ix         proto.Interaction
	ReceivedAt time.Time
	Told       bool
	Claimed    bool // someone is answering or ending it
	Prepared   *cardbook.Prepared
	Local      func(context.Context, proto.Resolution) error
	Route      Route
}

// Route puts a card with a conversation: HeldBy, ReviewedBy, OnChain.
type Route func(*cardbook.Book, proto.Interaction)

// Pend registers c and brings it to its state.
func Pend(b *cardbook.Book, c Card) *cardbook.Card {
	d := cardbook.NewDraft(c.Ix, c.ReceivedAt).Prepared(c.Prepared)
	if c.Local != nil {
		d = d.Local(func(ctx context.Context, _ *cardbook.Card, r proto.Resolution) error { return c.Local(ctx, r) })
	}
	card := b.Register(d, nil).Card()
	if c.Route != nil {
		c.Route(b, c.Ix)
	}
	if c.Told {
		b.NoteTold(c.Ix)
	}
	if c.Claimed {
		b.EndSession(c.Ix.SessionID, every, []string{c.Ix.ID})
	}
	return card
}

// PendNode is a pending card a node lists for a Codex terminal; answer delivers its answers.
func PendNode(b *cardbook.Book, ix proto.Interaction, answer cardbook.NodeAnswer) *cardbook.Card {
	return b.Register(cardbook.NewNodeDraft(ix, answer), nil).Card()
}

// PendForOwner is a pending card a conversation gave the owner.
func PendForOwner(b *cardbook.Book, ix proto.Interaction) *cardbook.Card {
	stored := ix
	stored.Delegate, stored.PushLevel = &proto.Delegate{}, "P1"
	return b.Register(cardbook.NewDraft(ix, time.Time{}).HandedOver(stored), nil).Card()
}

// PendAgain puts ix back as a restart does for a resumable card, which its hook has grace to claim. lapsed tells
// whether that ended with nobody back.
func PendAgain(b *cardbook.Book, ix proto.Interaction, grace time.Duration) (lapsed *atomic.Bool) {
	lapsed = new(atomic.Bool)
	b.RegisterOutlasting(cardbook.NewDraft(ix, time.Time{}), cardbook.NewGrace(grace, func(*cardbook.Card, proto.Interaction) {
		lapsed.Store(true)
	}))
	return lapsed
}

// Change registers card id again as edit leaves it: the same ID, asked anew, waiting with nobody.
func Change(t testing.TB, b *cardbook.Book, id string, edit func(*proto.Interaction)) *cardbook.Card {
	t.Helper()
	v, ok := b.View(id)
	if !ok {
		t.Fatalf("card %s is not pending", id)
	}
	ix := v.Ix()
	edit(&ix)
	b.TakeID(id)
	return Pend(b, Card{Ix: ix})
}

// Any matches every card.
func Any(proto.Interaction) bool { return true }

// every matches every ID.
func every(string) bool { return true }

// HeldBy has the supervisors of task todo hold the card, from the first of ladder.
func HeldBy(todo, home string, machines, ladder []string, at time.Time) Route {
	return func(b *cardbook.Book, ix proto.Interaction) {
		b.RouteAsk(ix, todo, cardbook.NewLadder(home, machines, ladder), at)
	}
}

// ReviewedBy hands the card to one internal reviewer for hold; 0: until the card itself ends.
func ReviewedBy(todo, home, reviewer string, hold time.Duration, at time.Time) Route {
	return func(b *cardbook.Book, ix proto.Interaction) {
		review := cardbook.NewReview(todo, home, reviewer)
		if hold > 0 {
			review = review.For(hold, 0)
		}
		b.RouteReview(ix, review, at)
	}
}

// OnChain puts the card on a custody chain.
func OnChain(home string, machines, ladder, tasks []string, work string, at time.Time) Route {
	return func(b *cardbook.Book, ix proto.Interaction) {
		b.RouteChain(ix, cardbook.NewLadder(home, machines, ladder), tasks, work, at)
	}
}

// Pending is the card pending under id.
func Pending(t testing.TB, b *cardbook.Book, id string) *cardbook.Card {
	t.Helper()
	card, _ := b.PinNamed(id)
	if card == nil {
		t.Fatalf("no card is pending under %s", id)
	}
	return card
}

// Claimed reports whether the card pending under id is being answered or ended.
func Claimed(b *cardbook.Book, id string) bool {
	v, _ := b.View(id)
	return v.Claimed()
}

// RungOf is the conversation card id waits with ("" for none).
func RungOf(b *cardbook.Book, id string) string {
	to, _, _ := b.LiveRung(cardbook.NewWake(id, "", time.Time{}, time.Time{}, false), time.Now())
	return to
}

// RungHeld is when card id reached the conversation it waits with, and the computer that runs on.
func RungHeld(t testing.TB, b *cardbook.Book, id string) (held time.Time, machine string) {
	t.Helper()
	held, machine, ok := b.RungOf(id, RungOf(b, id))
	if !ok {
		t.Fatalf("card %s waits with no conversation", id)
	}
	return held, machine
}

// Move moves card id from the conversation it waits with to another, as a retired reviewer's cards are.
func Move(b *cardbook.Book, id, to, machine string) bool {
	v, ok := b.View(id)
	return ok && b.MoveWaiting(v.Ix(), RungOf(b, id), cardbook.NewReviewer(to, machine, ""))
}

// AnswersTo receives the answer the hook waiting on card gets.
func AnswersTo(t testing.TB, b *cardbook.Book, card *cardbook.Card) <-chan proto.Resolution {
	t.Helper()
	w, err := b.Await(card)
	if err != nil {
		t.Fatal(err)
	}
	return w.Answer()
}

// Heard is the answer the hook waiting on card was handed already, if any.
func Heard(t testing.TB, b *cardbook.Book, card *cardbook.Card) (proto.Resolution, bool) {
	t.Helper()
	select {
	case r := <-AnswersTo(t, b, card):
		return r, true
	default:
		return proto.Resolution{}, false
	}
}

// Answer waits for the answer the hook waiting on card gets.
func Answer(t testing.TB, b *cardbook.Book, card *cardbook.Card) proto.Resolution {
	t.Helper()
	select {
	case r := <-AnswersTo(t, b, card):
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the card was not answered")
		return proto.Resolution{}
	}
}

// Pause has the owner's question about approval id accepted by its conversation: the approval waits for the reply.
func Pause(t testing.TB, b *cardbook.Book, id string, sessions cardbook.Sessions, w cardbook.Windows) {
	t.Helper()
	asked, err := b.Ask(context.Background(), id, cardbook.NewQuestion("q-"+id, "Why?", ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := b.Asked(asked.Asking(), "", nil, sessions, w); out.Err != nil || out.Show == nil {
		t.Fatalf("the question did not pause %s: %+v", id, out)
	}
}
