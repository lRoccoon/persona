package screencard

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Readable reports a blocked terminal. Legacy sources predate capabilities.
func Readable(s proto.Session) bool {
	return s.Status == proto.StatusBlocked && hasTerminal(s)
}

func hasTerminal(s proto.Session) bool {
	return s.SourceKind == "" || s.Capabilities != nil && s.Capabilities.Terminal
}

// CanProbe also admits pane-less Claude sessions for a transcript-backed held
// message. Without that payload they must not produce a placeholder (#25972).
func CanProbe(s proto.Session) bool {
	return !Ended(s) && (Readable(s) || s.Status == proto.StatusBlocked && s.Agent == "claude" && s.PaneID == "")
}

// AnswerOn pins a revision-checked answer to the pane that showed the dialog.
// A matching prompt in a different terminal is not the same occurrence.
func AnswerOn(row proto.Session, d *screen.Dialog, r proto.Resolution) (map[string]any, error) {
	params, err := Answer(row.SessionID, d, r)
	if err == nil && row.Agent == "codex" && row.PaneID != "" && d != nil && d.Rev != "" {
		params["codex_pane"] = row.PaneID
	}
	return params, err
}

// SameCapture rejects a delayed reply across a switch or transcript change,
// even on the first read when there is no pending occurrence to compare.
func SameCapture(before, after proto.Session) bool {
	return CanProbe(after) && before.Agent == after.Agent && before.PaneID == after.PaneID &&
		(before.Agent != "codex" || before.Rev == after.Rev)
}

// Rows keeps blocked sessions and live Codex panes that can confirm progress.
// A history-only duplicate cannot shadow a terminal.
func Rows(list []proto.Session) map[string]proto.Session {
	rows := map[string]proto.Session{}
	for i := range list {
		s := list[i]
		if CanProbe(s) || s.Agent == "codex" && s.PaneID != "" && hasTerminal(s) && !CanProbe(rows[s.SessionID]) {
			rows[s.SessionID] = s
		}
	}
	return rows
}

// Presence belongs to one Codex screen occurrence, including its answer or
// hand-back. A history scan can temporarily replace the blocked pane with a
// non-terminal row. The cards' lock serializes observations and expiry.
type Presence struct {
	pane         string
	rev          int64
	missingSince time.Time
}

// Watch leaves other agents' immediate withdrawal policy unchanged.
func Watch(s proto.Session) *Presence {
	if s.Agent != "codex" {
		return nil
	}
	return &Presence{pane: s.PaneID, rev: s.Rev}
}

// Gone is a screen occurrence remembered after a disconnect or hand-back, or while its terminal cannot be read.
type Gone struct {
	screen           *Presence
	machine, session string
	at               time.Time
	announced        bool
	told             bool
	putAway          bool      // its terminal could not be read (PutAway)
	progress         progress  // of a put-away card's terminal
	elsewhere        time.Time // the first of the reads in a row that showed another screen, after a hand-back
}

func NewGone(machine, session string, at time.Time, screen *Presence, announced, told bool) Gone {
	return Gone{machine: machine, session: session, at: at, screen: screen, announced: announced, told: told}
}

func (g Gone) Matches(machine, session string) bool {
	return g.machine == machine && g.session == session
}

func (g Gone) On(machine string) bool { return g.machine == machine }

func (g Gone) Absent(rows map[string]proto.Session, now time.Time) bool {
	return g.screen.Gone(rows[g.session], now)
}

func (g Gone) Expired(now time.Time, lifetime time.Duration) bool {
	if g.putAway {
		lifetime = lookFor // as long as its terminal is read on
	}
	return now.Sub(g.at) > lifetime
}

// PutAway remembers card, taken down because its terminal cannot be read, with whether it rang and was the user's: read
// again off the same dialog, it is this card, and nobody hears of it twice (Back).
func PutAway(entries map[string]Gone, card proto.Interaction, announced, told bool, now time.Time) map[string]Gone {
	if entries == nil {
		entries = map[string]Gone{}
	}
	g := NewGone(card.MachineID, card.SessionID, now, nil, announced, told)
	g.putAway = true
	entries[card.ID] = g
	return entries
}

// PutAwayIDs names the cards in entries that are put away.
func PutAwayIDs(entries map[string]Gone) map[string]bool {
	ids := map[string]bool{}
	for id, g := range entries {
		if g.putAway {
			ids[id] = true
		}
	}
	return ids
}

// Back consumes a detached or put-away occurrence when its card returns to the same session: the card inherits the
// earlier ring, and whether it was the user's. A placeholder (dialog false) inherits the ring but leaves the mark, for its
// dialog once it is drawn (#4252, #4979). The caller holds the cards' lock.
func Back(entries map[string]Gone, machine, session, id string, dialog bool, now time.Time, grace time.Duration) (back, announced, told bool) {
	for k, g := range entries {
		if g.Expired(now, grace) {
			delete(entries, k)
		}
	}
	if g, ok := entries[id]; ok {
		delete(entries, id)
		return true, g.announced, g.told
	}
	if dialog {
		return false, false, false
	}
	for _, g := range entries {
		if g.Matches(machine, session) {
			return true, g.announced, false
		}
	}
	return false, false, false
}

// HandedBack suppresses the same dialog until the terminal moves on: shows another dialog, its input box or a screen of
// an Agent whose dialogs no read may name, or, for Codex on reads absentFor apart, another whole screen, of which no card
// is made. A read that shows nothing, a screen the dialog can be under, or part of a dialog, which its owner may be
// scrolling, changes nothing. The caller holds the cards' lock.
func (p *Probes) HandedBack(entries map[string]Gone, machine string, s proto.Session, text string, d *screen.Dialog, now time.Time) bool {
	return p.handedBack(entries, machine, s.SessionID, cardID(machine, s.SessionID, d), shownBy(s.Agent, text, d, nil), now)
}

func (p *Probes) handedBack(entries map[string]Gone, machine, session, id string, shown shown, now time.Time) bool {
	bare := "scr_" + machine + "_" + session
	for k, g := range entries {
		if !g.Matches(machine, session) {
			continue
		}
		if k != id && k != bare {
			switch shown {
			case showsNothing, showsHidden, showsPart, showsElsewhere:
				gone := inARow(&g.elsewhere, shown == showsElsewhere, now)
				if entries[k] = g; gone {
					delete(entries, k)
					p.mu.Lock()
					p.keep([2]string{machine, session}, looks{since: now, absent: g.elsewhere, lost: true})
					p.mu.Unlock()
				}
				return true
			}
		}
		delete(entries, k)
		switch {
		case k == id:
			g.elsewhere = time.Time{}
		case k == bare && shown == showsDialog:
			g.at = now
		default:
			continue
		}
		entries[id] = g
		return true
	}
	return false
}

// Gone consumes the current row or its zero value on a miss. An advancing
// transcript on a live pane confirms progress. Status alone can flicker.
// Check the deadline before recovery, including for a dismissed occurrence
// that has no pending card for the periodic sweep to visit.
func (p *Presence) Gone(row proto.Session, now time.Time) bool {
	if Ended(row) {
		return true
	}
	if p == nil {
		return !CanProbe(row)
	}
	if p.Expired(now) || row.SessionID != "" && (row.Agent != "codex" || row.PaneID != p.pane) {
		return true
	}
	if Readable(row) {
		p.missingSince = time.Time{}
		p.rev = max(p.rev, row.Rev)
		return false
	}
	if row.Rev > p.rev && (row.Status == proto.StatusWorking || row.Status == proto.StatusDone || row.Status == proto.StatusIdle) {
		return true
	}
	if p.missingSince.IsZero() {
		p.missingSince = now
	}
	return false
}

// Expired also lets the regular sweep withdraw a card if no more lists arrive.
// The grace spans a complete screen read (10s) and the node's scan grace.
func (p *Presence) Expired(now time.Time) bool {
	return p != nil && !p.missingSince.IsZero() && now.Sub(p.missingSince) >= 15*time.Second
}

// Probes coalesces overlapping Codex list notifications. Keep one trailing
// look so an ownership change during the read is still observed.
type Probes struct {
	mu     sync.Mutex
	active map[[2]string]*probe
	looks  map[[2]string]looks // the terminals whose last reads did not show their dialog (looks.go)
}

type probe struct {
	current, next *capture
}

type capture struct {
	row   proto.Session
	done  chan struct{}
	stale bool
}

// An upgrade may already be waiting on the queued read. A different pane or
// transcript must wake that waiter without granting permission to ring.
func (r *probe) invalidateChanged(row proto.Session) {
	if !SameCapture(r.current.row, row) {
		r.current.stale = true
	}
	if r.next != nil && !SameCapture(r.next.row, row) {
		r.next.stale = true
		close(r.next.done)
		r.next = nil
	}
}

// Observe invalidates even a first capture if a list gap or a new turn
// intervened. A later return of the same pane cannot validate the old read.
// Observe and Current run under the cards' lock.
func (p *Probes) Observe(machine string, rows map[string]proto.Session) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, r := range p.active {
		if key[0] != machine {
			continue
		}
		r.invalidateChanged(rows[key[1]])
	}
}

func (p *Probes) Current(machine, session string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.active[[2]string{machine, session}]
	return r == nil || !r.current.stale
}

// Refresh waits for this placeholder's probe. A superseded read cannot
// authorize a reminder, even if the same pane has already returned.
func (p *Probes) Refresh(ctx context.Context, machine string, sess proto.Session, read func(string, proto.Session)) bool {
	c := p.schedule(machine, sess, read)
	select {
	case <-c.done:
		return !c.stale && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// Schedule serializes Codex reads per terminal and remembers the newest request.
func (p *Probes) Schedule(machine string, sess proto.Session, read func(string, proto.Session)) {
	if sess.Agent != "codex" {
		go read(machine, sess)
		return
	}
	p.schedule(machine, sess, read)
}

func (p *Probes) schedule(machine string, sess proto.Session, read func(string, proto.Session)) *capture {
	key := [2]string{machine, sess.SessionID}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == nil {
		p.active = make(map[[2]string]*probe)
	}
	if r := p.active[key]; r != nil {
		r.invalidateChanged(sess)
		if r.next == nil {
			r.next = &capture{done: make(chan struct{})}
		}
		r.next.row = sess
		return r.next
	}
	c := &capture{row: sess, done: make(chan struct{})}
	r := &probe{current: c}
	p.active[key] = r
	go func() {
		for {
			read(machine, r.current.row)
			p.mu.Lock()
			close(r.current.done)
			if r.next == nil {
				delete(p.active, key)
				p.mu.Unlock()
				return
			}
			r.current, r.next = r.next, nil
			p.mu.Unlock()
		}
	}()
	return c
}
