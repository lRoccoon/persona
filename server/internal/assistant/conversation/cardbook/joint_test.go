package cardbook

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/proto"
)

// Some decisions read the session list and a card as of one moment. Each case runs one, and changes the card from
// elsewhere at the very time the list is read: the change must wait, or the decision was made on two moments.
func TestTheCardIsHeldWhileTheSessionListIsRead(t *testing.T) {
	held := func(b *Book, ix proto.Interaction) *Card {
		c := put(b, ix)
		b.RouteAsk(ix, "todo", NewLadder("mac", []string{"mac", "mac"}, []string{"lead", "main"}), start)
		return c
	}
	for name, tc := range map[string]struct {
		setup  func(*Book) *Card
		decide func(*Book, *Card, *sessionList)
	}{
		// A rung that starts its turn just now would lose a card it was given time for.
		"moving an overdue card": {
			func(b *Book) *Card { return held(b, permission("ix")) },
			func(b *Book, _ *Card, l *sessionList) {
				b.AdvanceOverdue(start.Add(time.Hour), NewHolds(time.Minute, time.Minute, 2), l, func(string) bool { return false }, "", anyone)
			},
		},
		// Approving a plan goes on in the mode the session had before it planned; its next list may drop that.
		"approving a plan": {
			func(b *Book) *Card {
				ix := permission("ix")
				ix.Kind = proto.IxPlan
				return put(b, ix)
			},
			func(b *Book, _ *Card, l *sessionList) {
				yes := true
				b.Answer(context.Background(), "ix", proto.Resolution{Approve: &yes}, NewAnswerer("device", anyone), l, &nativeStore{})
			},
		},
		// A turn that ends between the two would leave the approval paused for good.
		"accepting a question": {
			func(b *Book) *Card {
				return putApproval(b, permission("ix"), context.Background(), approvalops.Operation{})
			},
			func(b *Book, _ *Card, l *sessionList) {
				res, err := b.Ask(context.Background(), "ix", NewQuestion("q", "why?", ""), nil)
				if err != nil {
					panic(err)
				}
				b.Asked(res.Asking(), "", nil, l, windows(time.Hour))
			},
		},
		// A schedule that sees the card gone and the old state would take a waiting session for free.
		"what a session waits on": {
			func(b *Book) *Card { return put(b, permission("ix")) },
			func(b *Book, _ *Card, l *sessionList) { b.WaitingOf("mac", "run", l) },
		},
		// An answer queued between the check and the new list misses the stop, and waits for the next one.
		"keeping a list": {
			func(b *Book) *Card { return put(b, permission("ix")) },
			func(b *Book, _ *Card, l *sessionList) {
				state := func(string) string { return "" }
				b.RecheckIdle("mac", state, state, func() { l.Read(func(SessionStates) {}) })
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var b Book
			c := tc.setup(&b)
			var changed sync.WaitGroup
			early, read := false, false
			l := &sessionList{state: map[string]string{}, turn: map[string]bool{}}
			l.inside = func() {
				read = true
				done := make(chan struct{})
				changed.Go(func() { b.Take(c); close(done) })
				select {
				case <-done:
					early = true
				case <-time.After(50 * time.Millisecond):
				}
			}
			tc.decide(&b, c, l)
			changed.Wait()
			if !read || early {
				t.Fatalf("list read: %v; the card changed while it was: %v", read, early)
			}
		})
	}
}

func TestOneEndWins(t *testing.T) {
	for range 200 {
		var b Book
		c := put(&b, permission("ix"))
		var mu sync.Mutex
		var won []string
		win := func(name string, ok bool) {
			if ok {
				mu.Lock()
				defer mu.Unlock()
				won = append(won, name)
			}
		}
		var all sync.WaitGroup
		for range 3 {
			all.Go(func() { win("answer", answer(&b, "ix", allow(true)).Outcome() == AnswerTaken) })
			all.Go(func() { win("time", b.Leave(c, true, Grace{}).Left() == LeftClaimed) })
		}
		all.Go(func() { win("session", len(b.EndSession("run", func(string) bool { return true }, nil)) == 1) })
		all.Go(func() { win("terminal", b.TakeAnsweredThere(c)) })
		all.Wait()
		if len(won) != 1 {
			t.Fatalf("ended by %v", won)
		}
	}
}

// While an answer is saved, a waiter whose time runs out waits for it; when the save fails the card can be answered
// again, and the waiter hears the failure.
func TestTimeRunningOutWaitsForTheSave(t *testing.T) {
	for _, fail := range []error{nil, errStore} {
		var b Book
		c := put(&b, question("ix"))
		who := NewAnswerer("device", anyone).Saving(anyone)
		r := proto.Resolution{Answers: map[string]string{"which?": "a"}}
		got := b.Answer(context.Background(), "ix", r, who, &sessionList{}, &nativeStore{})
		if got.Outcome() != AnswerTaken {
			t.Fatalf("answer: %v %v", got.Outcome(), got.Err())
		}
		left := b.Leave(c, true, Grace{})
		if left.Left() != LeftSaving {
			t.Fatalf("left while saving: %v", left.Left())
		}
		b.Saved(c, fail)
		if _, err := left.Wait(); !errors.Is(err, fail) {
			t.Fatalf("the waiter heard %v, want %v", err, fail)
		}
		v, _ := b.View("ix")
		if v.Claimed() != (fail == nil) || v.Expired() {
			t.Fatalf("save failed %v: claimed %v, expired %v", fail != nil, v.Claimed(), v.Expired())
		}
	}
}

// An owner's decision that was refused gives the claim back and sends the waiter to decide again.
func TestARefusedDecisionIsGivenBack(t *testing.T) {
	var b Book
	ix := permission(ownercard.ActionInteractionID("batch", "item"))
	ix.OwnerProposal, ix.ApprovalBatchID, ix.ApprovalItemID = true, "batch", "item"
	c := put(&b, ix)
	if _, err := b.ClaimProposal(ix, allow(true), NewAnswerer("device", anyone)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ClaimProposal(ix, allow(false), NewAnswerer("device", anyone)); err == nil {
		t.Fatal("a second decision was claimed")
	}
	left := b.Leave(c, true, Grace{})
	if left.Left() != LeftSaving {
		t.Fatalf("time ran out during the decision: %v, want its waiter to wait for it", left.Left())
	}
	b.ReleaseProposal(c, errStore)
	if retry, _ := left.Wait(); !retry || b.EndedBy(c) != "" {
		t.Fatalf("retry %v, still ended by %q", retry, b.EndedBy(c))
	}
	if _, err := b.ClaimProposal(ix, allow(false), NewAnswerer("device", anyone)); err != nil {
		t.Fatalf("the next decision: %v", err)
	}
}

// Opening a proposal that is kept until it is answered starts no countdown for its waiter.
func TestAKeptProposalNeverRunsOut(t *testing.T) {
	for _, kept := range []bool{true, false} {
		var b Book
		ix := permission(ownercard.ActionInteractionID("batch", "item"))
		ix.OwnerProposal, ix.ApprovalBatchID, ix.ApprovalItemID, ix.Resumable, ix.NoExpiry = true, "batch", "item", true, kept
		c := put(&b, ix)
		wait, err := b.Await(c)
		if err != nil {
			t.Fatal(err)
		}
		b.NoteSeen(ix.ID, anyone, func(proto.Interaction) time.Duration { return time.Second }, time.Now())
		<-wait.Moved()
		if at := b.Expiry(c); at.IsZero() != kept {
			t.Errorf("kept %v: its waiter's time runs out at %v", kept, at)
		}
	}
}

func TestAHandoffIsSavedBeforeTheCardIsLetGo(t *testing.T) {
	for _, fail := range []error{nil, errStore} {
		var b Book
		ix := permission("ix")
		ix.Resumable = true
		put(&b, ix)
		b.RouteReview(ix, NewReview("", "mac", "reviewer"), start)
		var asSaved proto.Interaction
		_, err := b.HandToOwner("reviewer", "ix", proto.Delegate{Reason: "theirs"}, NewEscalation("", true, false, "p1", "", ""), 2, time.Now(),
			func(proto.Interaction) error { return nil }, func(ix proto.Interaction) error { asSaved = ix; return fail })
		if !errors.Is(err, fail) || asSaved.Delegate == nil || asSaved.Delegating {
			t.Fatalf("err %v, saved %+v", err, asSaved)
		}
		_, held := b.AnswersFrom("ix", "reviewer", false)
		v, _ := b.View("ix")
		if held != (fail != nil) || v.Told() == held {
			t.Fatalf("save failed %v: the reviewer still holds it %v, told %v", fail != nil, held, v.Told())
		}
		refused := answer(&b, "ix", proto.Resolution{Allow: new(bool), AnsweredBy: proto.AnsweredByAssistant}).Outcome() == AnswerRefused
		if refused != (fail == nil) {
			t.Fatalf("save failed %v: an assistant's answer refused %v", fail != nil, refused)
		}
	}
}
