package taskapp

import (
	"testing"
	"time"
)

func TestTakenSends(t *testing.T) {
	day := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return day.Add(time.Duration(s) * time.Second) }
	send := func(session string) map[string]any { return map[string]any{"session_id": session, "text": "go on"} }
	var sends TakenSends

	// The moment the computer answered is the send's, however long its bookkeeping takes afterwards.
	a := sends.Out("box", "sess-a")
	sends.Took("box", send("sess-a"), at(1))
	sends.Took("box", send("sess-a"), at(2)) // a later answer does not move it
	if got := a.Done(at(9)); !got.Equal(at(1)) {
		t.Fatalf("taken at %v, want the first answer's moment", got)
	}
	if len(sends.out) != 0 {
		t.Fatalf("a send that is done is still out: %v", sends.out)
	}

	// Another agent's answer, another computer's, or one that names no session is not this send's.
	b := sends.Out("box", "sess-b")
	sends.Took("box", send("sess-a"), at(3))
	sends.Took("other", send("sess-b"), at(3))
	sends.Took("box", map[string]any{"text": "go on"}, at(3))
	sends.Took("box", "not a session send's params", at(3))
	if got := b.Done(at(9)); !got.Equal(at(9)) {
		t.Fatalf("a send nobody answered was taken at %v, want the time it was asked at", got)
	}

	// A send answered before this one was noted says nothing of this one.
	sends.Took("box", send("sess-a"), at(4))
	late := sends.Out("box", "sess-a")
	if got := late.Done(at(9)); !got.Equal(at(9)) {
		t.Fatalf("an answer from before the send was noted counted for it: %v", got)
	}

	// Two sends to one agent that are out together: both get the first answer, and each ends on its own.
	first, second := sends.Out("box", "sess-a"), sends.Out("box", "sess-a")
	sends.Took("box", send("sess-a"), at(5))
	if got := first.Done(at(9)); !got.Equal(at(5)) {
		t.Fatalf("first of two taken at %v", got)
	}
	sends.Took("box", send("sess-a"), at(6))
	if got := second.Done(at(9)); !got.Equal(at(5)) {
		t.Fatalf("second of two taken at %v, want the earlier answer", got)
	}
	if len(sends.out) != 0 {
		t.Fatalf("sends are still out: %v", sends.out)
	}

	// A send that was never noted as out.
	var none *TakenSend
	if got := none.Done(at(9)); !got.Equal(at(9)) {
		t.Fatalf("a send never noted was taken at %v", got)
	}
}
