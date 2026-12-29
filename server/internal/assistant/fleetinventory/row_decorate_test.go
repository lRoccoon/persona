package fleetinventory

import (
	"maps"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

// A card that waits for an answer is counted on its session, and a session with only cards another app takes the answer
// to has its row locked.
func TestCollectPendingCardsCountsAndLocks(t *testing.T) {
	card := func(session string) proto.Interaction {
		return proto.Interaction{MachineID: "m", SessionID: session}
	}
	read := func(session string) proto.Interaction {
		ix := card(session)
		ix.TerminalOnly, ix.AnswerIn = true, proto.AnswerAppOrca
		return ix
	}
	elsewhere := card("other")
	elsewhere.MachineID = "m2"
	var pending []fleetstate.ActiveCardView
	for _, ix := range []proto.Interaction{card("answer"), read("read"), card("both"), read("both"), elsewhere} {
		pending = append(pending, fleetstate.NewActiveCardView(ix, ix, time.Time{}, false, false, false, false, false, false, false, false, 0))
	}
	counts, toRead, fresh, waiting, asking := CollectPendingCards(
		"m", "", "", "m", nil, pending,
		func(proto.Interaction) bool { return false },
		func(_, _, _ time.Time) bool { return false },
	)
	if want := map[string]int{"answer": 1, "read": 1, "both": 2}; !maps.Equal(counts, want) {
		t.Errorf("counts = %v, want %v", counts, want)
	}
	if want := (CardsToRead{"answer": false, "read": true, "both": false}); !maps.Equal(toRead, want) {
		t.Errorf("toRead = %v, want %v", toRead, want)
	}
	if len(fresh) != 0 || len(waiting) != 0 || len(asking) != 3 {
		t.Errorf("fresh %v, waiting %v, asking %v", fresh, waiting, asking)
	}
	for session, approve := range map[string]bool{"answer": true, "read": false, "both": true, "none": true} {
		row := proto.Session{SessionID: session, Capabilities: &proto.SessionCapabilities{Send: true, Approve: true}}
		toRead.Lock(&row)
		if row.Capabilities.Approve != approve || !row.Capabilities.Send {
			t.Errorf("%s: %+v, want approve %v", session, *row.Capabilities, approve)
		}
	}
}
