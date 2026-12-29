package cardbook

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// again puts a newer card under the ID of an older one, whose operations are then late.
func again(b *Book, ix proto.Interaction) *Card {
	ix.CreatedAt = ix.CreatedAt.Add(time.Second)
	return put(b, ix)
}

func TestALateEndLeavesTheNewerCard(t *testing.T) {
	for name, late := range map[string]func(*Book, *Card){
		"take":         func(b *Book, c *Card) { b.Take(c) },
		"leave":        func(b *Book, c *Card) { b.Leave(c, true, Grace{}) },
		"in terminal":  func(b *Book, c *Card) { b.TakeAnsweredThere(c) },
		"codex answer": func(b *Book, c *Card) { b.FinishDelivery(c, proto.Resolution{}, "", nil, nil) },
		"told":         func(b *Book, c *Card) { b.NoteTold(c.ix) },
		"unroute":      func(b *Book, c *Card) { b.Unroute(c.ix) },
	} {
		t.Run(name, func(t *testing.T) {
			var b Book
			old := put(&b, permission("ix"))
			now := again(&b, permission("ix"))
			b.RouteAsk(now.ix, "todo", NewLadder("mac", nil, []string{"lead"}), start)
			late(&b, old)
			v, ok := b.View("ix")
			if !ok || !b.IsCurrent(now) || v.Claimed() || v.Told() || !v.Routed() {
				t.Fatalf("the newer card changed: pending %v, claimed %v, told %v, routed %v", ok, v.Claimed(), v.Told(), v.Routed())
			}
		})
	}
}

func TestAFailedTransferPutsBackOnlyWhatItMoved(t *testing.T) {
	var b Book
	stays, replaced, moved := put(&b, permission("stays")), put(&b, permission("replaced")), put(&b, permission("moved"))
	for _, c := range []*Card{stays, replaced, moved} {
		b.RouteAsk(c.ix, "todo", NewLadder("mac", nil, []string{"lead"}), start)
	}
	got := b.Transfer("new lead", start.Add(time.Minute), func(todo, _ string, _ proto.Interaction) string { return todo })
	if len(got.Moves) != 3 {
		t.Fatalf("moved %d cards", len(got.Moves))
	}
	newer := again(&b, replaced.ix)
	b.RouteAsk(newer.ix, "todo", NewLadder("mac", nil, []string{"new lead"}), start)
	b.AdvanceOverdue(start.Add(time.Hour), NewHolds(time.Hour, time.Hour, 2), &sessionList{}, func(string) bool { return false }, "", anyone)
	b.UndoTransfer(got)
	wantAt(t, &b, "stays", "lead")
	wantAt(t, &b, "replaced", "new lead")
}

func TestATakeoverIsPutBackOnlyWhereItLeftTheCard(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	take := func(b *Book, c *Card) Taken {
		b.RouteReview(c.ix, NewReview("", "mac", "gone"), start)
		w := NewWake("ix", "gone", c.ix.CreatedAt, start, true)
		found, _, taken := b.TakeOver(w, c.ix, "mac", NewReviewer("main", "mac", ""), "mac", b.Ownership(), start, same)
		if found != TakeoverQueue {
			t.Fatalf("takeover = %v", found)
		}
		return taken
	}
	t.Run("the save failed", func(t *testing.T) {
		var b Book
		b.PutBack(take(&b, put(&b, permission("ix"))))
		wantAt(t, &b, "ix", "gone")
	})
	t.Run("a newer card came", func(t *testing.T) {
		var b Book
		taken := take(&b, put(&b, permission("ix")))
		newer := again(&b, permission("ix"))
		b.RouteReview(newer.ix, NewReview("", "mac", "main"), start)
		b.PutBack(taken)
		wantAt(t, &b, "ix", "main")
	})
	t.Run("it moved on", func(t *testing.T) {
		var b Book
		c := put(&b, permission("ix"))
		taken := take(&b, c)
		b.MoveWaiting(c.ix, "main", NewReviewer("lead", "mac", ""))
		b.PutBack(taken)
		wantAt(t, &b, "ix", "lead")
	})
}

func TestAChangeOfOwnershipStopsAResolvedMove(t *testing.T) {
	var b Book
	c := put(&b, permission("ix"))
	before := b.Ownership()
	b.ChangeOwnership()
	if _, got := b.RouteReview(c.ix, NewReview("", "mac", "lead").ResolvedAt(before), start); got != RouteMoved {
		t.Fatalf("a review resolved before the change: %v", got)
	}
	b.RouteReview(c.ix, NewReview("", "mac", "gone"), start)
	s := NewStay("ix", c.ix.CreatedAt, start, true)
	if b.FollowMessage("gone", s, NewReviewer("lead", "mac", ""), before, "") || b.Repoint("gone", s, NewReviewer("lead", "mac", ""), "main", before) {
		t.Fatal("a move resolved before the change went through")
	}
	wantAt(t, &b, "ix", "gone")
}

func TestNoCardIsReviewedByWhoRaisedIt(t *testing.T) {
	var b Book
	c := put(&b, permission("ix"))
	b.RouteReview(c.ix, NewReview("", "mac", "gone"), start)
	s, own := NewStay("ix", c.ix.CreatedAt, start, true), NewReviewer("run", "mac", "")
	if b.FollowMessage("gone", s, own, b.Ownership(), "") || b.Repoint("gone", s, own, "main", b.Ownership()) {
		t.Fatal("the card was handed to its own session")
	}
	w := NewWake("ix", "gone", c.ix.CreatedAt, start, true)
	if found, _, _ := b.TakeOver(w, c.ix, "mac", own, "mac", b.Ownership(), start, func(a, b string) bool { return a == b }); found != TakeoverNobody {
		t.Fatalf("takeover by its own session: %v", found)
	}
	wantAt(t, &b, "ix", "gone")
}

func TestAnotherOccurrenceCannotJoin(t *testing.T) {
	var b Book
	put(&b, permission("ix"))
	later := permission("ix")
	later.CreatedAt = later.CreatedAt.Add(time.Second)
	if _, err := b.Join(context.Background(), later, nil, false); err != ErrReused {
		t.Fatalf("join = %v", err)
	}
}

// Only the card a message carried counts as still with its conversation: not a newer one under the same ID, one that
// moved on, or one that is being answered.
func TestStillWithIsTheCardTheMessageCarried(t *testing.T) {
	var b Book
	for _, id := range []string{"here", "moved", "claimed"} {
		ix := permission(id)
		put(&b, ix)
		b.RouteAsk(ix, "task", NewLadder("mac", []string{"mac", "mac"}, []string{"lead", "main"}), start)
	}
	moved, _ := b.View("moved")
	b.MoveWaiting(moved.Ix(), "lead", NewReviewer("main", "mac", ""))
	b.EndSession("run", func(string) bool { return true }, []string{"claimed"})
	ids := []string{"here", "moved", "claimed", "gone"}
	if got := b.StillWith("lead", ids, start); len(got) != 1 || got[0].ID != "here" {
		t.Errorf("with lead: %+v", got)
	}
	if got := b.StillWith("lead", ids, start.Add(-time.Minute)); len(got) != 0 {
		t.Errorf("an older card's message found %+v", got)
	}
}

// Two cards that came at once share every time a message is bound to: only the ID tells the message's own.
func TestWaitingAtLeavesOutOnlyTheMessagesCard(t *testing.T) {
	var b Book
	for _, id := range []string{"head", "other"} {
		b.RouteReview(put(&b, permission(id)).ix, NewReview("", "mac", "gone"), start)
	}
	if got := b.WaitingAt("gone", "main", NewStay("head", start, start, true)); len(got) != 1 || got[0].ID != "other" {
		t.Fatalf("waiting at gone: %+v, want other alone", got)
	}
}

func TestAMessageGivesItsTaskOnlyToItsOwnCard(t *testing.T) {
	for name, tc := range map[string]struct {
		created, at time.Time
		want        string
	}{
		"its card":                         {start, start, "task"},
		"its card, moved before":           {start, start.Add(-time.Minute), "task"},
		"no creation time":                 {time.Time{}, start, "task"},
		"a newer card under the same name": {start.Add(-time.Second), start, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var b Book
			b.RouteReview(put(&b, permission("ix")).ix, NewReview("", "mac", "lead"), start)
			if !b.FollowMessage("gone", NewStay("ix", tc.created, tc.at, true), NewReviewer("lead", "mac", "task"), b.Ownership(), "") {
				t.Fatal("the message is to be resolved again")
			}
			if _, todos := b.HeldFrom(); todos["ix"] != tc.want {
				t.Errorf("the card waits for task %q, want %q", todos["ix"], tc.want)
			}
		})
	}
}
