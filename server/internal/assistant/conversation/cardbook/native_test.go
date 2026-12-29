package cardbook

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/proto"
)

func codexQuestion(id string) proto.Interaction {
	ix := question(id)
	ix.Agent, ix.ToolName, ix.ToolUseID, ix.CanCancel, ix.NativeQuestionIndices = "codex", "request_user_input_async", "call", true, []int{0}
	return ix
}

func putNative(t *testing.T, b *Book, ix proto.Interaction) *Card {
	t.Helper()
	if !ix.IsNativeCodexQuestion() {
		t.Fatalf("%s is no native question", ix.ID)
	}
	return b.Register(NewNodeDraft(ix, func(context.Context, *Card, proto.Interaction, proto.Resolution) error { return nil }), nil).Card()
}

// A skip is saved while every card of the question is still there; when it cannot be saved they all stay.
func TestASkipIsSavedBeforeTheQuestionGoes(t *testing.T) {
	for _, fail := range []error{nil, errStore} {
		var b Book
		putNative(t, &b, codexQuestion("ix"))
		putNative(t, &b, codexQuestion("same call"))
		pending := 0
		store := &nativeStore{fail: fail, onSave: func() { pending = len(b.cards) }} // the lock is held here
		got := b.Answer(context.Background(), "ix", proto.Resolution{Cancel: true}, NewAnswerer("device", anyone), &sessionList{}, store)
		if pending != 2 {
			t.Fatalf("%d cards were pending as the skip was saved", pending)
		}
		if fail == nil && (got.Outcome() != AnswerSkipped || len(got.Older()) != 1 || len(b.Views()) != 0) {
			t.Fatalf("skipped: %v, %d older, %d left", got.Outcome(), len(got.Older()), len(b.Views()))
		}
		if fail != nil && (got.Outcome() != AnswerRefused || len(b.Views()) != 2) {
			t.Fatalf("a skip that was not saved: %v, %d left", got.Outcome(), len(b.Views()))
		}
	}
}

func TestAnEndThatIsNotSavedLeavesTheQuestion(t *testing.T) {
	var b Book
	c := putNative(t, &b, codexQuestion("ix"))
	if b.EndNative(c, codexq.Expired(), &nativeStore{fail: errStore}) || !b.IsCurrent(c) {
		t.Fatal("the question went without its record")
	}
	if !b.EndNative(c, codexq.Expired(), &nativeStore{}) || b.IsCurrent(c) {
		t.Fatal("the next pass did not end it")
	}
}

// What was decided about a card since its node asked it does not reach the node's answer: a repeat of the card is known by
// what the node asked.
func TestANodeAnswerGetsTheCardAsItWasAsked(t *testing.T) {
	var b Book
	var asked proto.Interaction
	c := b.Register(NewNodeDraft(permission("ix"), func(_ context.Context, _ *Card, listed proto.Interaction, _ proto.Resolution) error {
		asked = listed
		return nil
	}), nil).Card()
	b.NoteDecision(b.Interaction(c), proto.DecisionMoney)
	if got := answer(&b, "ix", allow(true)); got.Outcome() != AnswerTaken {
		t.Fatalf("answer: %v %v", got.Outcome(), got.Err())
	}
	if err := c.local(context.Background(), allow(true)); err != nil || asked.ID != "ix" || asked.DecisionClass.Valid() {
		t.Fatalf("the node's answer got %+v (%v)", asked, err)
	}
	if now := b.Interaction(c); !now.DecisionClass.Valid() {
		t.Fatal("the decision was not noted on the card")
	}
}
