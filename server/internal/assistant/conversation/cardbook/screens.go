package cardbook

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// hookOwnerFor is how long the terminal dialog behind an expired card is the owner's at once, as the card was.
const hookOwnerFor = 2 * time.Minute

func hookOwnerKey(machine, session string) string { return "hook-owner|" + machine + "|" + session }

// Screens is the memory of the terminal dialogs' cards. Its own lock comes after Book's.
func (b *Book) Screens() *screencard.Book { return &b.screens }

// ExpireOwned notes that a card the owner had expired: the dialog of its session that is read next is theirs too.
func (b *Book) ExpireOwned(ix proto.Interaction, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.escalations.cards[ix.ID]; ok && now.Sub(e.at) <= escalatedFor {
		cardburst.MarkFingerprint(&b.escalations.fingerprints, hookOwnerKey(ix.MachineID, ix.SessionID), now)
	}
}

func (b *Book) takeHookOwnerLocked(machine, session string, now time.Time) bool {
	key := hookOwnerKey(machine, session)
	at, ok := b.escalations.fingerprints[key]
	delete(b.escalations.fingerprints, key)
	return ok && now.Sub(at) <= hookOwnerFor
}

// WithdrawScreens takes the terminal dialogs' cards that match.
func (b *Book) WithdrawScreens(match func(proto.Interaction) bool) []*Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*Card
	for _, c := range b.cards {
		if c.ix.Kind == proto.IxScreen && match(c.ix) && b.removeLocked(c) {
			out = append(out, c)
		}
	}
	return out
}

// ScreenList is one list of a computer's sessions: rows are those with a terminal to read.
type ScreenList struct {
	machine  string
	list     []proto.Session
	rows     map[string]proto.Session
	archived func(proto.Session) bool
	back     time.Duration
	handed   time.Duration
}

// NewScreenList is list as computer machine sent it. A dialog is remembered back after its computer went away, and
// handed after it was handed back. archived must not call Book.
func NewScreenList(machine string, list []proto.Session, archived func(proto.Session) bool, back, handed time.Duration) ScreenList {
	return ScreenList{machine: machine, list: list, rows: screencard.Rows(list), archived: archived, back: back, handed: handed}
}

// SyncScreens takes the cards whose dialog the list shows gone, and names the sessions whose terminal is to be read:
// no card of theirs stands for a dialog.
func (b *Book) SyncScreens(l ScreenList, now time.Time) (gone []*Card, read []proto.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.screens.Observe(l.machine, l.rows)
	b.screens.PruneAnswered(l.machine, l.rows, now)
	b.screens.PruneHandedBack(l.machine, l.rows, now, l.handed)
	b.screens.MovedOn(l.machine, l.list, now, l.back)
	covered := map[string]bool{}
	for _, c := range b.cards {
		if c.ix.MachineID != l.machine {
			continue
		}
		if c.ix.Kind != proto.IxScreen {
			covered[c.ix.SessionID] = covered[c.ix.SessionID] || c.coversScreen()
			continue
		}
		row := l.rows[c.ix.SessionID]
		if c.screen.Gone(row, now) || l.archived(row) {
			b.removeLocked(c)
			gone = append(gone, c)
		} else if row.Agent != "codex" {
			covered[c.ix.SessionID] = true
		}
	}
	for id, row := range l.rows {
		if !covered[id] && screencard.CanProbe(row) && !l.archived(row) {
			read = append(read, row)
		}
	}
	return gone, read
}

// ScreenOf is the card of session's terminal dialog.
func (b *Book) ScreenOf(machine, session string) *Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		if c.ix.Kind == proto.IxScreen && c.ix.MachineID == machine && c.ix.SessionID == session {
			return c
		}
	}
	return nil
}

// AnyOf reports whether a card of session is pending.
func (b *Book) AnyOf(machine, session string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		if c.ix.MachineID == machine && c.ix.SessionID == session {
			return true
		}
	}
	return false
}

// Reading is one read of a session's terminal.
type Reading struct {
	machine string
	row     proto.Session
	text    string
	dialog  *screen.Dialog
	owned   bool // the dialog is a native request's, which has a card of its own
	idle    bool // the terminal asks nothing
	was     *Card
	ix      proto.Interaction
	native  *screen.CodexApprovalDialog
	rows    map[string]*proto.Session
	fresh   func() bool
	back    time.Duration
}

// NewReading is what row's terminal on machine shows, as card ix would ask it, with the card was read for it before.
// fresh says the session is still as it was read; it must not call Book.
func NewReading(machine string, row proto.Session, text string, d *screen.Dialog, ix proto.Interaction, was *Card, fresh func() bool, back time.Duration) Reading {
	return Reading{machine: machine, row: row, text: text, dialog: d, ix: ix, was: was, fresh: fresh, back: back}
}

// Owned marks a dialog another card stands for, Idle a terminal that asks nothing.
func (r Reading) Owned(owned bool) Reading { r.owned = owned; return r }
func (r Reading) Idle(idle bool) Reading   { r.idle = idle; return r }

// Native gives Codex's own approval dialog, to be compared with the requests that have cards.
func (r Reading) Native(d *screen.CodexApprovalDialog, rows map[string]*proto.Session) Reading {
	r.native, r.rows = d, rows
	return r
}

// Read is what a reading came to.
type Read struct {
	card, replaced *Card
	again          time.Duration
	retry          bool
	back, told     bool
	owners         bool
}

// Card is the card the reading made; nil when it made none.
func (r Read) Card() *Card { return r.card }

// Replaced is the card the reading ended.
func (r Read) Replaced() *Card { return r.replaced }

// Again is how long to wait before reading once more, when the dialog may be the one just answered.
func (r Read) Again() (time.Duration, bool) { return r.again, r.retry }

// Back reports a card that was there before its computer went away, Told that it was the user's then.
func (r Read) Back() bool { return r.back }
func (r Read) Told() bool { return r.told }

// Owners reports that it stands in for a card the owner let expire, so it is theirs without another push.
func (r Read) Owners() bool { return r.owners }

// ReadScreen makes, keeps or ends the card of a session's terminal from one reading. answer carries an answer out.
func (b *Book) ReadScreen(r Reading, now time.Time, answer func(context.Context, *Card, proto.Resolution) error) Read {
	b.mu.Lock()
	defer b.mu.Unlock()
	codex := r.row.Agent == "codex"
	if !r.fresh() || codex && !b.screens.Current(r.machine, r.row.SessionID) || r.was != nil && !b.isCurrentLocked(r.was) {
		return Read{}
	}
	for _, c := range b.cards {
		if !r.owned && screencard.NativePermission(c.ix) {
			r.owned = screencard.CoversApproval(c.ix, r.ix, r.native, r.rows)
		}
	}
	var out Read
	if r.was != nil && (r.owned || r.idle || r.dialog != nil && r.was.ix.ID != r.ix.ID && codex) {
		b.removeLocked(r.was)
		out.replaced = r.was
	}
	if r.owned || r.idle {
		if r.idle && codex {
			b.screens.MovedOnAnswered(r.machine, r.row.SessionID, "")
		}
		return out
	}
	if admit, again := b.screens.ScreenCardGate(r.machine, r.row, r.text, r.dialog, r.ix.ID, now); !admit {
		out.again, out.retry = again, again > 0
		return out
	}
	asking := false
	for _, c := range b.cards {
		if c.ix.MachineID == r.machine && c.ix.SessionID == r.row.SessionID {
			if c.ix.Kind == proto.IxScreen || c.coversScreen() {
				return out
			}
			asking = true
		}
	}
	if asking && r.dialog == nil && !r.ix.TerminalOnly {
		return out // only a question's input box on screen: its card says it all
	}
	back, rang, told := b.screens.Back(r.machine, r.row.SessionID, r.ix.ID, r.dialog != nil, now, r.back)
	fresh := !back && r.dialog != nil
	owners := fresh && b.takeHookOwnerLocked(r.machine, r.row.SessionID, now)
	c := &Card{ix: r.ix, screen: screencard.Watch(r.row), announced: rang || fresh, told: told || owners}
	c.local = func(ctx context.Context, res proto.Resolution) error { return answer(ctx, c, res) }
	b.putLocked(c)
	out.card, out.back, out.told, out.owners = c, back, told, owners
	return out
}

// SettleScreen notes one read of row's terminal for card c, nil when it has none, and takes the card once the reads up
// to now say its dialog is gone (screencard.Settle).
func (b *Book) SettleScreen(machine string, row proto.Session, c *Card, text string, d *screen.Dialog, err error, now time.Time) screencard.Verdict {
	b.mu.Lock()
	defer b.mu.Unlock()
	var up screencard.Up
	if b.isCurrentLocked(c) {
		up = screencard.NewUp(&c.ix, c.announced, c.told)
	}
	v := b.screens.Settle(machine, row, up, text, d, err, now)
	if v.Down() != nil {
		c.answeredReason = v.Reason()
		b.removeLocked(c)
	}
	return v
}

// Withdrawn is a screen card that left the book, with why.
func (b *Book) Withdrawn(c *Card) (proto.Interaction, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.ix, cmp.Or(c.answeredReason, proto.DismissedCleared)
}

// Watched reports whether c is a Codex dialog's card, whose upgrades go through the list.
func (c *Card) Watched() bool { return c.screen != nil }

// Ring marks c announced; false when it was, or is not pending any more.
func (b *Book) Ring(c *Card) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ring := b.isCurrentLocked(c) && !c.announced
	c.announced = true
	return c.ix, ring
}

// ---- a pass over the time that ran out ----

// ExpireLocal takes the terminal dialogs' cards whose time ran out, and names the other cards with a dialog of their
// own that are past theirs, for the caller to end. terminals are the sessions whose dialog has a card still.
func (b *Book) ExpireLocal(now time.Time) (withdrawn, expired []*Card, terminals map[[2]string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	terminals = map[[2]string]bool{}
	for _, c := range b.cards {
		switch {
		case c.screen.Expired(now):
			b.removeLocked(c)
			withdrawn = append(withdrawn, c)
		case c.local != nil && !c.ix.ExpiresAt.IsZero() && now.After(c.ix.ExpiresAt):
			expired = append(expired, c)
		case c.ix.Kind == proto.IxScreen:
			terminals[[2]string{c.ix.MachineID, c.ix.SessionID}] = true
		}
	}
	return withdrawn, expired, terminals
}

// NativeQuestion reports whether c is a question of Codex's own, which is ended with its record.
func (b *Book) NativeQuestion(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.codex && c.ix.IsNativeCodexQuestion()
}

func (c *Card) endsInTerminal() bool {
	return fleetstate.TerminalReconciled(c.ix, c.local != nil, c.prepared != nil, c.claimed)
}

// TerminalMachines are the computers with a card that may have been answered in the terminal.
func (b *Book) TerminalMachines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, c := range b.cards {
		if m := c.ix.MachineID; !seen[m] && c.endsInTerminal() {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

// CheckTerminal takes the cards of machine whose transcript is due to be read for an answer given in the terminal, no
// more often than every apart. Each is released with Checked.
func (b *Book) CheckTerminal(machine string, now time.Time, apart time.Duration) []*Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*Card
	for _, c := range b.cards {
		if c.ix.MachineID == machine && c.endsInTerminal() && !c.checking && now.Sub(c.checkedAt) >= apart {
			c.checking, c.checkedAt = true, now
			out = append(out, c)
		}
	}
	return out
}

func (b *Book) Checked(c *Card) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c.checking = false
}

// Current is c while it is pending.
func (b *Book) Current(c *Card) (proto.Interaction, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.isCurrentLocked(c) {
		return proto.Interaction{}, false
	}
	return fleetstate.CloneInteraction(c.ix), true
}

// TakeAnsweredThere takes c, which the transcript shows answered in the terminal, unless an answer was given here.
func (b *Book) TakeAnsweredThere(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.isCurrentLocked(c) || c.prepared != nil || c.claimed {
		return false
	}
	c.inTerminal = true
	return b.removeLocked(c)
}

// TimedOut is an Agent's question that goes on without an answer.
type TimedOut struct {
	ix   proto.Interaction
	todo string
	at   time.Time
}

func (t TimedOut) Interaction() proto.Interaction { return t.ix }
func (t TimedOut) Todo() string                   { return t.todo }
func (t TimedOut) At() time.Time                  { return t.at }

// TimedOutQuestions are the questions past the deadline due gives them, which nobody answered, is answering or was
// handed; live are the IDs of every pending card.
func (b *Book) TimedOutQuestions(now time.Time, due func(proto.Interaction) (time.Time, bool)) (out []TimedOut, live map[string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	live = make(map[string]bool, len(b.cards))
	for id, c := range b.cards {
		live[id] = true
		if c.claimed || c.local != nil || c.prepared != nil || c.handedToOwner || !c.answerDelivery.IsOpen() {
			continue
		}
		if _, escalated := b.escalations.cards[id]; escalated {
			continue // a supervisor handed it to the owner
		}
		if at, ok := due(c.ix); ok && !now.Before(at) {
			t := TimedOut{ix: c.ix, at: at}
			if c.route != nil {
				t.todo = c.route.Todo()
			}
			out = append(out, t)
		}
	}
	return out, live
}
