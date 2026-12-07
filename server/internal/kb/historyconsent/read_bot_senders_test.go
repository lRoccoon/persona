package historyconsent_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/kb/historyconsent"
)

// personalReadBot builds a personal (mine + mentions) Read with the context widths and the
// IgnoreBotSenders fingerprint flag set explicitly.
func personalReadBot(t *testing.T, mineCtx, mentionCtx int, ignoreBotSenders bool) historyconsent.Read {
	t.Helper()
	present := mustOK(t, historyconsent.ParseFlag(true))
	off := mustOK(t, historyconsent.ParseFlag(false))
	on := mustOK(t, historyconsent.ParseFlag(true))
	ignoreBots := mustOK(t, historyconsent.ParseFlag(ignoreBotSenders))
	mc := mustOK(t, historyconsent.ParseCount(mineCtx))
	nc := mustOK(t, historyconsent.ParseCount(mentionCtx))
	days := mustOK(t, historyconsent.ParseDays(365))
	out := historyconsent.NewReadBuilder().
		Present(present).Whole(off).Personal(on).Mine(on).Mentions(on).
		Context(mc).MentionContext(nc).IgnoreBotSenders(ignoreBots).Days(days).Build()
	return mustOK(t, out)
}

// The bot-sender filter is part of the consent fingerprint with the same expand-only direction as
// the kb.ReadPlan field: turning the filter off after an approval that had it on reads bot/agent
// mentions again and widens; turning it on is a narrowing; records written before the field existed
// restore the zero off and never cause a false widening.
func TestReadWiderIgnoreBotSenders(t *testing.T) {
	filtered := personalReadBot(t, 50, 4, true)
	open := personalReadBot(t, 50, 4, false)
	// personalRead builds the same shape without the new field, so its flag is the zero off (an old record).
	oldRecord := personalRead(t, 50, 4)
	cases := []struct {
		name string
		p, q historyconsent.Read
		want bool
	}{
		{"re-enable bot senders widens", open, filtered, true},
		{"enable bot filter narrows", filtered, open, false},
		{"equal filtered", filtered, filtered, false},
		{"equal open", open, open, false},
		{"current filtered over old record without the field", filtered, oldRecord, false},
		{"current open over an approval that filtered", open, filtered, true},
		{"old record compared as current against filtered approval", oldRecord, filtered, true},
		{"filter toggle does not mask a context shrink",
			personalReadBot(t, 50, 1, true), personalReadBot(t, 50, 4, true), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.p.Wider(tc.q); got != tc.want {
				t.Fatalf("Wider(%+v, %+v) = %v, want %v", tc.p, tc.q, got, tc.want)
			}
		})
	}
}

// Review round 1 defect A (consent side): the bot-filter bit widens only when the current Read actually
// reads mentions. A mine-only current Read (Mentions off) against an approval that recorded
// mentions + IgnoreBotSenders must not widen on the flag; whole Reads compare on the horizon only.
func TestReadWiderIgnoreBotSendersOnlyWhenMentions(t *testing.T) {
	flagOn := mustOK(t, historyconsent.ParseFlag(true))
	flagOff := mustOK(t, historyconsent.ParseFlag(false))
	mineOnly := mustOK(t, historyconsent.NewReadBuilder().
		Present(flagOn).Whole(flagOff).Personal(flagOn).Mine(flagOn).Mentions(flagOff).
		Context(mustOK(t, historyconsent.ParseCount(50))).
		Days(mustOK(t, historyconsent.ParseDays(365))).Build())
	approvedFiltered := personalReadBot(t, 50, 4, true) // Mentions on + filter on
	if mineOnly.Wider(approvedFiltered) {
		t.Fatalf("mine-only Read must not widen over a filtered mentions approval: %+v vs %+v", mineOnly, approvedFiltered)
	}

	wholeFiltered := mustOK(t, historyconsent.NewReadBuilder().
		Present(flagOn).Whole(flagOn).IgnoreBotSenders(flagOn).
		Days(mustOK(t, historyconsent.ParseDays(365))).Build())
	wholeCurrent := testRead(t, true, true, 365)
	if wholeCurrent.Wider(wholeFiltered) {
		t.Fatalf("whole Read must not widen on the filter bit: %+v vs %+v", wholeCurrent, wholeFiltered)
	}

	// Positive control: a mentions Read with the filter reopened still widens.
	open := personalReadBot(t, 50, 4, false)
	if !open.Wider(approvedFiltered) {
		t.Fatal("reopening the filter on a mentions Read must widen")
	}
}
