package screencard

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// A screen card stands for what a terminal shows, but the session row says only that the terminal waits, and it can
// go on saying so: a terminal host that stopped or hangs leaves its rows as they were, and an Agent can be over before
// its host notices. So while a card is up its terminal is read again at every sweep (expireLoop, 30 s), besides the reads
// its session list causes, and the card goes by what those reads show.
const (
	// absentFor is how far apart the reads must lie that say a dialog is gone: one read never decides.
	absentFor = 15 * time.Second
	// unseenFor is how long no read may have shown the dialog before a terminal that cannot be read loses its card.
	unseenFor = 2 * time.Minute
	// lookFor bounds how long a terminal that lost its card is read on, and its card remembered.
	lookFor = 24 * time.Hour
)

// shown is what one read of a terminal shows of a dialog, one of the values below.
type shown struct{ what string }

var (
	showsNothing   = shown{"nothing"}        // it failed, or the screen is blank
	showsDialog    = shown{"a dialog"}       // one
	showsHidden    = shown{"a cover"}        // a screen a dialog can be under, or part of: Codex's transcript, a dialog half drawn
	showsPart      = shown{"part of one"}    // a dialog Codex is known to show, of which no read makes one: scrolled, or half drawn
	showsUnknown   = shown{"no known one"}   // a screen of another Agent without a dialog it is known by
	showsInput     = shown{"the input box"}  // Codex's has the keyboard: no dialog is up
	showsElsewhere = shown{"another screen"} // a whole one, a shell's prompt say
)

// shownBy reads text and d as ReadDialog returned them, err its error. Only Codex's screens are told apart: a screen of
// another Agent without a dialog may be a dialog no read names.
func shownBy(agent, text string, d *screen.Dialog, err error) shown {
	switch {
	case err != nil:
		return showsNothing
	case d != nil:
		return showsDialog
	case Trim(text) == "":
		return showsNothing
	case agent != "codex":
		return showsUnknown
	}
	switch screen.ReadCodex(text).View {
	case screen.CodexComposer:
		return showsInput
	case screen.CodexTranscript:
		return showsHidden
	case screen.CodexUnknown:
		if inPager(text) {
			return showsHidden
		}
		return showsElsewhere
	}
	return showsPart
}

// inPager: the last rows are the keys of Codex's pager, over whatever is asked. Its heading, by which screen.ReadCodex
// knows it, is not among the rows read of a tall pane.
func inPager(text string) bool {
	rows := strings.Split(strings.TrimSpace(text), "\n")
	keys := oneRow(strings.Join(rows[max(0, len(rows)-3):], " "))
	return strings.Contains(keys, "to scroll") && strings.Contains(keys, "q to quit")
}

// looks is what the reads of one terminal showed since its dialog was last seen.
type looks struct {
	since    time.Time // the first read that did not show the dialog
	absent   time.Time // the first of the reads in a row that showed another screen
	part     time.Time // the first of the reads in a row that showed part of a dialog
	lost     bool      // its card went by these reads, and no other is made until the terminal shows a dialog
	progress progress
}

// progress times how long a terminal's row has said that the terminal no longer waits. A single list can say so
// between two that do not, and a computer that is away says nothing.
type progress struct{ since time.Time }

// made is whether the row said so for absentFor, by this list or by the one before it.
func (p *progress) made(row proto.Session, listed bool, now time.Time) bool {
	if !p.since.IsZero() && now.Sub(p.since) >= absentFor {
		return true
	}
	if !listed || waits(row) {
		p.since = time.Time{}
	} else if p.since.IsZero() {
		p.since = now
	}
	return false
}

// Verdict is what one more read of a terminal means for its card.
type Verdict struct {
	down   *proto.Interaction // the card to take down, nil when it stays or there is none
	reason string             // why, for the history: "" when its dialog is gone, else proto.DismissedUnreadable
	over   bool               // the terminal is past what it asked: the same dialog, asked later, is a new question
	stop   bool               // make nothing else of this read
}

func (v Verdict) Down() *proto.Interaction { return v.down }
func (v Verdict) Reason() string           { return v.reason }
func (v Verdict) Stop() bool               { return v.stop }

// look notes one read of s's terminal for its screen card (nil: it has none now) and says what becomes of the card.
//
//   - Another whole screen, on reads absentFor apart with only such reads between them: the dialog is gone, and the card
//     with it. No other card is made of that screen.
//   - No dialog for unseenFor, and this read shows nothing: the card is put away, unless a supervisor holds it: that one
//     asks nothing of the owner yet and, back again, would tell the supervisor a second time.
//
// The caller holds the cards' lock.
func (p *Probes) look(machine string, s proto.Session, card *proto.Interaction, text string, d *screen.Dialog, err error, now time.Time) Verdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	key, shown := [2]string{machine, s.SessionID}, shownBy(s.Agent, text, d, err)
	l, known := p.looks[key]
	if shown == showsElsewhere && card != nil && (card.Dialog == nil || partOf(card, text)) {
		shown = showsHidden // the card is for a screen like this one, or the dialog is half drawn
	}
	gone, part := inARow(&l.absent, shown == showsElsewhere, now), inARow(&l.part, shown == showsPart, now)
	switch {
	case shown == showsInput:
		delete(p.looks, key)
		return Verdict{over: true}
	case shown == showsDialog, shown == showsUnknown, // it may be a dialog that no read names
		l.lost && part, // a new question that cannot be read whole
		!l.lost && (shown == showsHidden || shown == showsPart || card == nil): // its card did not go by its reads: it is not followed
		delete(p.looks, key)
		return Verdict{}
	}
	if !known {
		l.since = now
	}
	v := Verdict{stop: l.lost}
	switch {
	case gone:
		v = Verdict{down: card, over: true, stop: true}
	case shown == showsNothing && now.Sub(l.since) >= unseenFor && card != nil && !card.Delegating:
		v = Verdict{down: card, reason: proto.DismissedUnreadable, stop: true}
	}
	l.lost = l.lost || v.stop
	p.keep(key, l)
	return v
}

// Up is a terminal's screen card, with whether it rang and was the user's. The zero Up is none.
type Up struct {
	card       *proto.Interaction
	rang, told bool
}

func NewUp(card *proto.Interaction, rang, told bool) Up { return Up{card, rang, told} }

// Settle is look, and does what it says to what is remembered of cards that went: a card put away joins detached, so that
// it comes back as itself (Back), and a terminal that is past its question leaves detached and handedBack, by showing
// another dialog too. The caller holds the cards' lock.
func (p *Probes) Settle(machine string, s proto.Session, up Up, text string, d *screen.Dialog, err error, detached *map[string]Gone, handedBack map[string]Gone, now time.Time) Verdict {
	v := p.look(machine, s, up.card, text, d, err, now)
	if v.over {
		forget(*detached, machine, s.SessionID)
		forget(handedBack, machine, s.SessionID)
	}
	if v.reason != "" {
		*detached = PutAway(*detached, *v.down, up.rang, up.told, now)
	}
	if err == nil && d != nil {
		maps.DeleteFunc(*detached, func(id string, g Gone) bool {
			return g.putAway && g.Matches(machine, s.SessionID) && id != cardID(machine, s.SessionID, d)
		})
	}
	return v
}

// forget drops what is remembered of a terminal's cards.
func forget(entries map[string]Gone, machine, session string) {
	maps.DeleteFunc(entries, func(_ string, g Gone) bool { return g.Matches(machine, session) })
}

// inARow keeps at, the first of the reads in a row that showed something (is), and says whether they span absentFor: one
// read never decides.
func inARow(at *time.Time, is bool, now time.Time) bool {
	if !is {
		*at = time.Time{}
	} else if at.IsZero() {
		*at = now
	}
	return is && now.Sub(*at) >= absentFor
}

func (p *Probes) keep(key [2]string, l looks) {
	if p.looks == nil {
		p.looks = map[[2]string]looks{}
	}
	p.looks[key] = l
}

// Due adds to terminals (those with a screen card) the ones that lost theirs by their reads: they are read on, so that
// the card comes back with the screen, and a new dialog gets its own.
func (p *Probes) Due(terminals map[[2]string]bool, now time.Time) map[[2]string]bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, l := range p.looks {
		if now.Sub(l.since) >= lookFor {
			delete(p.looks, key)
		} else {
			terminals[key] = true
		}
	}
	return terminals
}

// MovedOn drops what is remembered of machine's terminals, by their reads and in detached, whose Agents moved on by this
// list or that are too old: the same dialog asked later is a new question. A list without the row, or with one that is
// unknown while the node is away, says nothing of it. The caller holds the cards' lock.
func (p *Probes) MovedOn(machine string, list []proto.Session, detached map[string]Gone, now time.Time, lifetime time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, l := range p.looks {
		if key[0] != machine {
			continue
		}
		if row, listed := rowOf(list, key[1]); l.progress.made(row, listed, now) {
			delete(p.looks, key)
		} else {
			p.looks[key] = l
		}
	}
	for id, g := range detached {
		moved := false
		if g.machine == machine {
			row, listed := rowOf(list, g.session)
			if moved = listed && !waits(row); g.putAway {
				moved = g.progress.made(row, listed, now) // one such list between two others is no answer
			}
		}
		if moved || g.Expired(now, lifetime) {
			delete(detached, id)
		} else {
			detached[id] = g
		}
	}
}

// rowOf is session's row on a list, the one that waits if it has several.
func rowOf(list []proto.Session, session string) (row proto.Session, listed bool) {
	for i := range list {
		if list[i].SessionID == session && (!listed || list[i].Status == proto.StatusBlocked) {
			row, listed = list[i], true
		}
	}
	return row, listed
}

// waits: the row says that its terminal waits, or nothing about it.
func waits(row proto.Session) bool {
	return row.Status == proto.StatusBlocked || row.Status == proto.StatusUnknown
}

// partOf: the last row of text is one of the card's dialog, as it was read or as it was drawn (its footer), so the dialog
// is being drawn, or cut.
func partOf(card *proto.Interaction, text string) bool {
	rows, d := strings.Split(strings.TrimSpace(text), "\n"), card.Dialog
	last := oneRow(rows[len(rows)-1])
	if len([]rune(last)) < 4 {
		return false // too little to tell, a bare prompt say
	}
	parts := []string{oneRow(d.Question), oneRow(d.Detail)}
	for _, o := range d.Options {
		parts = append(parts, oneRow(o.Label), oneRow(o.Key+". "+o.Label), oneRow("› "+o.Key+". "+o.Label))
	}
	drawn := strings.Split(card.Screen, "\n")
	top := slices.IndexFunc(drawn, func(row string) bool { // what is above the dialog is not of it
		row = oneRow(row)
		return row != "" && slices.ContainsFunc(parts, func(part string) bool { return part != "" && strings.HasPrefix(part, row) })
	})
	if top >= 0 {
		for _, row := range drawn[top:] {
			parts = append(parts, oneRow(row))
		}
	}
	return slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(part, last) })
}

func oneRow(s string) string { return strings.Join(strings.Fields(s), " ") }
