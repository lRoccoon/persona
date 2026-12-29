// Package panes holds which session runs in which terminal pane: the bindings, the rows of a Codex whose thread is not
// known yet, the live rows, what the terminal hosts answered, and the conversations of the Antigravity panes. It is a
// package of its own so that nothing else, the rest of sessionexec included, can change this state except through
// PaneBook's operations.
//
// # Locks
//
// A PaneBook has one lock of its own, for all of its state. An operation holds it from its first look to its last change
// and does no I/O under it. The only calls it makes with it are those of the PaneGrants it was given, which take the
// registry's lock and never the book's: what they judge by is handed to them. Reads take a View.
//
// Where locks nest, they do in this order, each optional: the records' persist lock, the node's lock, the records' lock,
// the book's, the grant registry's. Nobody takes one of the former while holding one of the latter.
//
//persona:layer library
package panes

import (
	"sync"
	"time"
)

// PaneGrants are the grants bound to panes, as a step of an operation changes them. A grant is good for one pane and the
// session in it, so it ends, or moves on, together with the binding. The book's lock is held: the calls do not come back
// to the book, and do no I/O.
type PaneGrants interface {
	// Bind gives token to session in pane; waiting: the pane's Codex has no thread yet.
	Bind(token, pane, session string, waiting bool) bool
	// RebindPane moves the pane's grant from oldSession to newSession.
	RebindPane(pane, oldSession, newSession string)
	// RevokePane ends the pane's grants.
	RevokePane(pane string)
}

// GrantStore is what an operation takes to change grants. Save writes down what the other calls changed: the operation
// calls it without the book's lock, before it returns, and its steps, which hold the lock, are not given it.
type GrantStore interface {
	PaneGrants
	Save()
}

// GrantSweep is a GrantStore for the operations that change who runs where at large.
type GrantSweep interface {
	GrantStore
	// Sweep ends the grants that now, what the book has from here on, does not bear out. The book's lock is held.
	Sweep(now View)
}

// GrantCheck judges one grant by what runs where.
type GrantCheck interface {
	// Judge is called with the book's lock held, as the calls of PaneGrants are.
	Judge(now View)
	Save()
}

// attachedFor is how long requests that still name a waiting row reach its thread: a page open on the row follows the
// pane to the thread within seconds.
const attachedFor = time.Hour

// PaneBook is which session runs in which terminal pane, and the only writer of it. An operation that ends a binding
// takes the grants and ends those of the pane before anybody can see the new binding. The zero value is empty.
type PaneBook struct {
	mu  sync.Mutex
	now *state // replaced by every operation that changes something; nil: empty
}

// Start is one Codex start's hold on the pane it opens. Two starts can be in one pane, and each ends only its own.
type Start struct{ pane string }

// paneRow is what the book has of one pane. Each column ends by its own operation: ending the binding leaves the others
// to the flow that wrote them.
type paneRow struct {
	session string // bound to the pane
	wait    *Wait  // its Codex has no known thread yet
	manual  string // the thread attached to a Codex the user opened, only while that Codex still runs in the pane
}

type attached struct {
	thread string
	at     time.Time
}

// View is what the book has now.
func (b *PaneBook) View() View {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.view()
}

func (b *PaneBook) view() View {
	if b.now == nil {
		b.now = &state{}
	}
	return View{b.now}
}

// edit is the copy that an operation changes, the book's state from now on. The caller holds the lock, so nobody sees it
// before the operation is done.
func (b *PaneBook) edit() *state {
	next := *b.view().state
	b.now = &next
	return b.now
}

// Bind records that session runs in pane, as its start or one of its hooks said, and returns the session bound there
// before. The session leaves any other pane. Every hook comes through here: an unchanged binding keeps its grant.
func (b *PaneBook) Bind(grants GrantStore, pane, session string) (previous string) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.view()
	previous = now.Session(pane)
	var left []string
	for other, bound := range now.All() {
		if other != pane && bound == session {
			left = append(left, other)
		}
	}
	if previous == session && len(left) == 0 {
		return previous
	}
	s := b.edit()
	if previous != session {
		grants.RevokePane(pane)
	}
	for _, other := range left {
		s.forget(grants, other)
	}
	s.set(pane, session)
	return previous
}

// BindGrant gives token to session if pane is still bound to it. A start without a token has no grant to give.
func (b *PaneBook) BindGrant(grants GrantStore, token, pane, session string) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.view().rows[pane]; token != "" && session != "" && r.session == session {
		grants.Bind(token, pane, session, r.wait != nil)
	}
}

// CheckGrant has c judge its grant by what runs where now. No binding changes meanwhile, so a grant given to a session
// since the caller last looked is never judged by the binding before.
func (b *PaneBook) CheckGrant(c GrantCheck) {
	defer c.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	c.Judge(b.view())
}

// SweepGrants ends the grants that what runs where does not bear out any more.
func (b *PaneBook) SweepGrants(grants GrantSweep) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	grants.Sweep(b.view())
}

// forget drops whatever pane was bound to. A waiting row, a manual thread or a start of the pane stays.
func (s *state) forget(grants PaneGrants, pane string) {
	s.set(pane, "")
	grants.RevokePane(pane)
}

func (s *state) releaseIf(grants PaneGrants, pane, session string) {
	if s.Session(pane) == session {
		s.forget(grants, pane)
	}
}

// evict ends what pane was bound to together with the row that waits there, for the pane itself is gone: a Codex seen
// under its id later is another one. It returns the row it ended, nil for none. A manual thread stays for the next scan,
// which ends it when the pane does not run it, and the mark of a start stays for that start to end.
func (s *state) evict(grants PaneGrants, pane string) (ended *Wait) {
	r := s.rows[pane]
	ended = r.wait
	r.session, r.wait = "", nil
	s.put(pane, r)
	grants.RevokePane(pane)
	return ended
}

// ForgetPane ends the binding of pane, a terminal just opened under an id that another had before, and the row that
// waited there, which it returns.
func (b *PaneBook) ForgetPane(grants GrantStore, pane string) (ended *Wait) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.edit().evict(grants, pane)
}

// EvictPane ends all the book has of pane, which is gone: its rows, binding and grants, and what its host said of it. No
// scan or merge taken before brings it back. It returns the waiting row it ended.
func (b *PaneBook) EvictPane(grants GrantStore, pane string) (ended *Wait) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.forgetRows(pane)
	s.evictHostPane(pane)
	return s.evict(grants, pane)
}

// EvictAgent is EvictPane for a pane that is still there with only its shell: its host's layout keeps it.
func (b *PaneBook) EvictAgent(grants GrantStore, pane string) (ended *Wait) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.forgetRows(pane)
	s.forgetHostPane(pane)
	return s.evict(grants, pane)
}

// ReleaseIf drops the binding of pane if it is still session's; another session's stays, with its grant.
func (b *PaneBook) ReleaseIf(grants GrantStore, pane, session string) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.edit().releaseIf(grants, pane, session)
}

// ReleaseClosed drops the binding of pane, a terminal closed after session had finished in it. It returns false, and
// changes nothing, when session runs again or the pane is another session's by now.
func (b *PaneBook) ReleaseClosed(grants GrantStore, pane, session string) bool {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.view()
	if _, live := now.AgentOK(session); live || now.Session(pane) != "" && now.Session(pane) != session {
		return false
	}
	b.edit().releaseIf(grants, pane, session)
	return true
}

// ReleaseForStart is ReleaseIf and MarkStarting in one: session's pane is being opened for a fresh Codex, and no scan
// comes between to guess a thread for it.
func (b *PaneBook) ReleaseForStart(grants GrantStore, pane, session string) *Start {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.releaseIf(grants, pane, session)
	return s.markStarting(pane)
}

// ClearPane ends session, its waiting row too, in a pane whose agent has quit for a fresh one. A session bound there
// since keeps the binding, but no grant given before the agent quit outlives it.
func (b *PaneBook) ClearPane(grants GrantStore, pane, session string) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.edit().clearPane(grants, pane, session)
}

func (s *state) clearPane(grants PaneGrants, pane, session string) {
	r := s.rows[pane]
	if r.session == session {
		r.session = ""
	}
	if r.wait != nil && r.wait.id == session {
		r.wait = nil
	}
	s.put(pane, r)
	grants.RevokePane(pane)
}

// RestoreMissing takes the saved bindings of the panes that have none. What a hook or a start said since is newer, so it
// stays, and no grant ends.
func (b *PaneBook) RestoreMissing(saved map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	for pane, session := range saved {
		if s.Session(pane) == "" {
			s.set(pane, session)
		}
	}
}

// AddWait gives w's pane to w, a Codex Persona just started in it, and the start's token to the row; any prior grant on
// the pane ends when the start has no token or the token is not bound, and w's id leaves any other pane. It returns the
// row that waited there before, nil for none.
func (b *PaneBook) AddWait(grants GrantStore, w *Wait, token string) (previous *Wait) {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	previous = s.Wait(w.pane)
	for other, r := range s.rows {
		if other == w.pane {
			continue
		}
		if r.wait != nil && r.wait.id == w.id {
			r.wait = nil
			s.put(other, r)
		}
		if r.session == w.id {
			s.forget(grants, other)
		}
	}
	s.addWait(w)
	if token == "" || !grants.Bind(token, w.pane, w.id, true) {
		grants.RevokePane(w.pane)
	}
	return previous
}

func (s *state) addWait(w *Wait) {
	r := s.rows[w.pane]
	r.session, r.wait = w.id, w
	s.put(w.pane, r)
}

// RestoreWait has w wait again in a pane still bound to its id, after a restart kept only the binding. A row that waits
// there already stays. It returns the row that waits there now, nil for none.
func (b *PaneBook) RestoreWait(w *Wait) *Wait {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.view().rows[w.pane]; r.session == w.id && r.wait == nil {
		r.wait = w
		b.edit().put(w.pane, r)
	}
	return b.view().Wait(w.pane)
}

// DropWait ends w, whose Codex left the pane before it had a thread, with the pane's binding to its id and the grant. It
// returns whether it did: when w does not wait any more nothing changes, for the binding to its id is then another
// row's, made again after a restart or a clear that failed.
func (b *PaneBook) DropWait(grants GrantStore, w *Wait) bool {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	r := b.view().rows[w.pane]
	if r.wait != w {
		return false
	}
	s := b.edit()
	r.wait = nil
	s.put(w.pane, r)
	s.releaseIf(grants, w.pane, w.id)
	return true
}

// Promote gives w's pane to the thread its Codex turned out to run, and the row's grant with it; requests that name the
// row reach the thread from now on.
//
// It returns whether it did, and changes nothing unless this very row still waits, its pane is still bound to it, and no
// other pane has the thread. That is the pane the last scan saw it run in or a start's claim, and for a manual row
// another manual pane too. The bindings do not count, as they do for Claim: one can be a closed tab's, kept for its
// restore, and would shut out the pane that runs the thread now.
func (b *PaneBook) Promote(grants GrantStore, w *Wait, thread string, now time.Time) bool {
	defer grants.Save()
	b.mu.Lock()
	defer b.mu.Unlock()
	v := b.view()
	r, runsIn := v.rows[w.pane], v.agents[thread].PaneID
	if r.wait != w || r.session != w.id || runsIn != "" && runsIn != w.pane || v.claimedElsewhere(w.pane, thread) {
		return false
	}
	for pane, held := range v.Manuals() {
		if w.manual && pane != w.pane && held == thread {
			return false
		}
	}
	s := b.edit()
	r.session, r.wait = thread, nil
	if w.manual {
		r.manual = thread
	}
	s.put(w.pane, r)
	grants.RebindPane(w.pane, w.id, thread)
	s.moveWaitingRow(w, thread)
	kept := without(s.attached, func(_ string, a attached) bool { return now.Sub(a.at) > attachedFor })
	s.attached = with(kept, w.id, attached{thread: thread, at: now})
	return true
}

func (s *state) dropManual(grants PaneGrants, pane string) {
	r := s.rows[pane]
	thread := r.manual
	if thread == "" {
		return
	}
	r.manual = ""
	s.put(pane, r)
	s.releaseIf(grants, pane, thread)
}

// MarkStarting says that a Codex start is opening pane, so no thread is guessed for it until that start ends.
func (b *PaneBook) MarkStarting(pane string) *Start {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.edit().markStarting(pane)
}

func (s *state) markStarting(pane string) *Start {
	start := &Start{pane: pane}
	s.starts = with(s.starts, start, struct{}{})
	s.judged++
	return start
}

// EndStarting ends start alone: the pane is still being opened while another start of it is under way.
func (b *PaneBook) EndStarting(start *Start) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.starts = withoutKey(s.starts, start)
	s.judged++
}

// Claim reserves thread for the start in pane until it is bound, and says whether it could: no other pane is bound to
// the thread or has claimed it.
func (b *PaneBook) Claim(pane, thread string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.view()
	for other, bound := range now.All() {
		if other != pane && bound == thread {
			return false
		}
	}
	if now.claimedElsewhere(pane, thread) {
		return false
	}
	s := b.edit()
	s.claims = with(s.claims, thread, pane)
	return true
}

// Unclaim ends the claim of thread.
func (b *PaneBook) Unclaim(thread string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.edit()
	s.claims = withoutKey(s.claims, thread)
}
