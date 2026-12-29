// Package contextbudget bounds how long a message waits for its live context (#38846). A computer asks for
// assistant.context before every message and waits up to 8 seconds; the answer is put together from many reads
// (authority, settings, plans, memory, topics), and several of them wait on a lock or a database connection without
// looking at the caller's deadline. One slow read therefore held the message for the whole 8 seconds and it then went
// without any context. Here the reads run on their own goroutine: a message waits a few seconds at most, then goes with
// the conversation's last answer (its time brought up to now and its standing memory refreshed/filtered in real time)
// or with none, while the read goes on and is there for the next message.
//
// What stands in is never more than the caller may see: only an answer the same computer was given for the same
// conversation, and only once the late read passed its own authority check (Authorized / AuthorizedWithStanding).
//
//persona:layer application
package contextbudget

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// waitStandIn and waitAlone are how long a message waits: less when the conversation's last answer can stand in.
	// The first read after a manager start has none, and waits for its connectors (3 seconds each, at most).
	// It covers automatic recall's whole budget (memoryapp.MainReadTimeout) and the sections read before it.
	waitStandIn = 3300 * time.Millisecond
	waitAlone   = 4 * time.Second
	// readFor is how long a read goes on after its message left without it.
	readFor = 10 * time.Second
	// standInFor is how old an answer may be and still stand in.
	standInFor = 5 * time.Minute
	// slowRead: an answer that took this long names its slowest steps in the log, though the message had it in time.
	slowRead = 1500 * time.Millisecond
	// standingResolveWait bounds live standing resolution during stand-in so a held lock cannot stall stand-in.
	standingResolveWait = 200 * time.Millisecond
)

// ReadFunc answers one assistant.context request, as a node request handler does.
type ReadFunc func(ctx context.Context) (any, bool, error)

// StandingResolverFunc renders the current live-filtered standing section for the caller.
// It is invoked via memrecall.ResolveStanding right before a stand-in snapshot is emitted so
// deleted, disabled, marked-wrong, or privacy/scope-disallowed entries never reappear.
type StandingResolverFunc func(ctx context.Context) string

type caller struct{ machine, session string }

// standingSlot keys the independent last-good standing section by (machine, visibility scope).
// Conversations sharing the exact same (role, scene, visibility scope) share the latest successful
// standing list; different visibility scopes (e.g. main vs ordinary space vs Feishu topic) never
// share a slot. Unscoped/isolated callers fall back to a per-session slot.
type standingSlot struct{ machine, scope string }

func slotFor(who caller, scope string) standingSlot {
	if scope != "" {
		return standingSlot{machine: who.machine, scope: "scope:" + scope}
	}
	return standingSlot{machine: who.machine, scope: "session:" + who.session}
}

type answer struct {
	result          assistantwire.ContextResult
	standingSection string
	standingScope   string
	asked           time.Time
}

// Book keeps each conversation's last answer, scope-shared independent last-good standing sections
// (immune to standInFor; cleared only on a confirmed healthy empty read for that scope or isolated denial),
// and reads that outlived their message. The zero value is ready.
type Book struct {
	mu       sync.Mutex
	last     map[caller]answer
	late     map[caller]*reading
	standing map[standingSlot]string
}

// Answer runs read for one request of machine and answers within the budget. An ack, and the recovery a compaction hook
// asks for on its own much shorter deadline, are passed through without clearing Book.last: a slow post-compaction
// snapshot can still stand in with the full background while refreshing/filtering its standing memory in real time.
func (b *Book) Answer(ctx context.Context, machine string, params json.RawMessage, logf func(string, ...any), read ReadFunc) (any, bool, error) {
	var p assistantwire.ContextParams
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" || len(p.Ack) > 0 || p.RecoveryOnly {
		return read(ctx)
	}
	who := caller{machine, p.SessionID}
	b.mu.Lock()
	if late := b.late[who]; late != nil {
		// The last message's read is still stuck: another one would wait behind it and take a connection more.
		a, ok := b.lastLocked(who)
		cachedStanding := b.standing[slotFor(who, a.standingScope)]
		b.mu.Unlock()
		resolver, mayStandIn := late.standInAuth()
		return b.buildStandIn(ctx, who, a, ok, cachedStanding, resolver, mayStandIn), true, nil
	}
	wait := waitAlone
	if _, ok := b.lastLocked(who); ok {
		wait = waitStandIn
	}
	b.mu.Unlock()

	r := newReading()
	workCtx := memrecall.WithStandingTracker(context.WithValue(context.WithoutCancel(ctx), readingKey{}, r))
	work, cancel := context.WithTimeout(workCtx, readFor)
	go func() {
		defer cancel()
		defer close(r.done)
		r.out, r.handled, r.err = guarded(work, read, logf)
		b.finish(who, r, work, logf)
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-r.done:
		return r.out, r.handled, r.err
	case <-timer.C:
	case <-ctx.Done():
	}
	b.mu.Lock()
	if r.finished { // it came in while the timer fired
		b.mu.Unlock()
		<-r.done
		return r.out, r.handled, r.err
	}
	if b.late == nil {
		b.late = map[caller]*reading{}
	}
	b.late[who] = r
	a, ok := b.lastLocked(who)
	cachedStanding := b.standing[slotFor(who, a.standingScope)]
	b.mu.Unlock()
	resolver, mayStandIn := r.standInAuth()
	out := b.buildStandIn(ctx, who, a, ok, cachedStanding, resolver, mayStandIn)
	r.leave()
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	logf("assistant: context of %s: not ready after %s (%s): the message goes with %s", textfmt.Short(who.session), wait, r.steps(), standInName(out))
	return out, true, nil
}

// finish files what read r came to: a context to stand in later, or anything else (a refusal, a guest's empty answer, a
// failure), after which what the conversation had before no longer stands in.
func (b *Book) finish(who caller, r *reading, work context.Context, logf func(string, ...any)) {
	standingSec, standingScope, confirmedEmpty, recorded := memrecall.ReadStandingOutcome(work)
	b.mu.Lock()
	defer b.mu.Unlock()
	r.finished = true
	wasLate := b.late[who] == r
	if wasLate {
		delete(b.late, who)
	}
	if took := time.Since(r.asked); wasLate || took >= slowRead {
		logf("assistant: context of %s took %s (%s)", textfmt.Short(who.session), took.Round(time.Millisecond), r.steps())
	}
	res, ok := r.out.(assistantwire.ContextResult)
	if !ok || r.err != nil || res.Text == "" {
		delete(b.last, who)
		// Never clear a shared scope slot just because one caller became a guest or errored;
		// only clear an isolated per-session slot or an explicit confirmed-empty scope read.
		if standingScope == "" {
			if !ok || res.Text == "" || (recorded && confirmedEmpty) {
				delete(b.standing, slotFor(who, ""))
			}
		} else if recorded && confirmedEmpty && ok && r.err == nil {
			delete(b.standing, slotFor(who, standingScope))
		}
		return
	}
	for k, a := range b.last { // conversations nobody writes to any more
		if time.Since(a.asked) > standInFor {
			delete(b.last, k)
		}
	}
	if b.last[who].asked.After(r.asked) {
		return
	}
	if b.last == nil {
		b.last = map[caller]answer{}
	}
	if r.turnOnly != "" {
		res.Text = strings.ReplaceAll(res.Text, r.turnOnly, "")
	}
	slot := slotFor(who, standingScope)
	if standingSec != "" {
		if b.standing == nil {
			b.standing = map[standingSlot]string{}
		}
		b.standing[slot] = standingSec
	} else if recorded && confirmedEmpty {
		delete(b.standing, slot)
	}
	b.last[who] = answer{
		result:          res,
		standingSection: standingSec,
		standingScope:   standingScope,
		asked:           r.asked,
	}
}

func (b *Book) lastLocked(who caller) (answer, bool) {
	a, ok := b.last[who]
	return a, ok && time.Since(a.asked) <= standInFor
}

// buildStandIn prepares the stand-in context outside b.mu so any live standing resolver can run
// without lock contention. It brings the snapshot's timestamp up to now, prefers the live-filtered
// standing section whenever available (falling back to the same visibility scope's last confirmed
// standing list only when live resolution returns unconfirmed empty or times out), and strips any
// entries that were revoked, disabled, marked wrong, or disallowed by privacy/scope rules.
func (b *Book) buildStandIn(ctx context.Context, who caller, a answer, ok bool, cachedStanding string, resolver StandingResolverFunc, mayStandIn bool) assistantwire.ContextResult {
	if !ok || !mayStandIn {
		return assistantwire.ContextResult{}
	}
	text, ok := atTime(a.result.Text, time.Now())
	if !ok {
		return assistantwire.ContextResult{}
	}
	desiredStanding := cachedStanding
	if resolver != nil {
		if liveSec, liveScope, confirmedEmpty, resolved := resolveStandingBounded(ctx, resolver); resolved {
			scope := liveScope
			if scope == "" && !confirmedEmpty {
				scope = a.standingScope
			}
			slot := slotFor(who, scope)
			b.mu.Lock()
			switch {
			case liveSec != "":
				if b.standing == nil {
					b.standing = map[standingSlot]string{}
				}
				b.standing[slot] = liveSec
				desiredStanding = liveSec
			case confirmedEmpty:
				if scope != "" {
					delete(b.standing, slot)
				} else {
					delete(b.standing, slotFor(who, ""))
				}
				desiredStanding = ""
			default:
				// Unconfirmed empty (e.g. extension timeout): use the same visibility scope's latest
				// successful standing list (never borrowing from any other visibility scope).
				desiredStanding = b.standing[slot]
			}
			b.mu.Unlock()
		}
	}
	text = replaceStandingSection(text, a.standingSection, desiredStanding)
	return assistantwire.ContextResult{Text: text}
}

func resolveStandingBounded(ctx context.Context, resolver StandingResolverFunc) (section, scope string, confirmedEmpty, resolved bool) {
	type outcome struct {
		section        string
		scope          string
		confirmedEmpty bool
	}
	resCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), standingResolveWait)
	ch := make(chan outcome, 1)
	go func() {
		defer cancel()
		sec, sc, confirmed := memrecall.ResolveStanding(resCtx, resolver)
		ch <- outcome{section: sec, scope: sc, confirmedEmpty: confirmed}
	}()
	timer := time.NewTimer(standingResolveWait)
	defer timer.Stop()
	select {
	case out := <-ch:
		return out.section, out.scope, out.confirmedEmpty, true
	case <-timer.C:
		cancel()
		return "", "", false, false
	case <-ctx.Done():
		cancel()
		return "", "", false, false
	}
}

func replaceStandingSection(text, oldSection, newSection string) string {
	oldTrim := strings.TrimRight(oldSection, "\n")
	newTrim := strings.TrimRight(newSection, "\n")
	if oldTrim != "" {
		if idx := strings.Index(text, oldSection); idx >= 0 {
			if newSection == "" {
				if idx > 0 && text[idx-1] == '\n' {
					return text[:idx-1] + text[idx+len(oldSection):]
				}
				return text[:idx] + text[idx+len(oldSection):]
			}
			return text[:idx] + newSection + text[idx+len(oldSection):]
		}
		if idx := strings.Index(text, oldTrim); idx >= 0 {
			if newTrim == "" {
				if idx > 0 && text[idx-1] == '\n' {
					return text[:idx-1] + text[idx+len(oldTrim):]
				}
				return text[:idx] + text[idx+len(oldTrim):]
			}
			return text[:idx] + newTrim + text[idx+len(oldTrim):]
		}
	}
	if newSection == "" {
		return text
	}
	return textfmt.AppendSection(text, newSection)
}

func standInName(out assistantwire.ContextResult) string {
	if out.Text == "" {
		return "no context"
	}
	return "the last one"
}

// guarded runs read and turns its panic into an error: on this goroutine the RPC peer's own recovery does not see it.
func guarded(ctx context.Context, read ReadFunc, logf func(string, ...any)) (out any, handled bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			logf("assistant: context panicked: %v\n%s", v, debug.Stack())
			out, handled, err = nil, true, fmt.Errorf("assistant.context panicked: %v", v)
		}
	}()
	return read(ctx)
}

type readingKey struct{}

// reading is one read under way, carried in its context.
type reading struct {
	turnOnly string
	asked    time.Time
	done     chan struct{} // closed once out, handled and err are in
	out      any
	handled  bool
	err      error
	finished bool // under Book.mu

	mu               sync.Mutex
	authorized       bool
	standingResolver StandingResolverFunc
	left             bool // the message went without this read
	begin            func(*memrecall.TurnDedup)
	step             string
	stepAt           time.Time
	took             []string
}

func newReading() *reading {
	now := time.Now()
	return &reading{asked: now, done: make(chan struct{}), step: "authority", stepAt: now}
}

func readingOf(ctx context.Context) *reading {
	r, _ := ctx.Value(readingKey{}).(*reading)
	return r
}

// Step names what the read in ctx does from here on, for the log of a slow one.
func Step(ctx context.Context, name string) {
	r := readingOf(ctx)
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.took = append(r.took, r.stepLocked())
	r.step, r.stepAt = name, time.Now()
}

// Authorized says the caller of the read in ctx passed its checks and may see the conversation's context: from here on
// the last answer may stand in for this one.
func Authorized(ctx context.Context) {
	if r := readingOf(ctx); r != nil {
		r.mu.Lock()
		r.authorized = true
		r.mu.Unlock()
	}
	Step(ctx, "roles")
}

// AuthorizedWithStanding marks the read in ctx as authorized and attaches resolver so stand-in refreshes
// and live-filters standing memory before emitting a cached snapshot.
func AuthorizedWithStanding(ctx context.Context, resolver StandingResolverFunc) {
	if r := readingOf(ctx); r != nil {
		r.mu.Lock()
		r.authorized = true
		r.standingResolver = resolver
		r.mu.Unlock()
	}
	Step(ctx, "roles")
}

// BeginTurn runs begin with what the message carries already, which the turn's own recall then leaves out. A message
// that went without this read carries none of it, so begin gets nil then, whichever comes first.
func BeginTurn(ctx context.Context, sent *memrecall.TurnDedup, begin func(*memrecall.TurnDedup)) {
	r := readingOf(ctx)
	if r == nil {
		begin(sent)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.left {
		sent = nil
	}
	begin(sent)
	r.begin = begin
}

func (r *reading) leave() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.left = true
	if r.begin != nil {
		r.begin(nil)
	}
}

func (r *reading) standInAuth() (StandingResolverFunc, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.standingResolver, r.authorized
}

func (r *reading) steps() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(append(r.took[:len(r.took):len(r.took)], r.stepLocked()), ", ")
}

func (r *reading) stepLocked() string {
	return r.step + " " + time.Since(r.stepAt).Round(time.Millisecond).String()
}

// TurnOnly excludes a query-specific section from the next turn's fallback.
// The context producer sets it before finish runs on the same goroutine.
func TurnOnly(ctx context.Context, section string) {
	if r := readingOf(ctx); r != nil {
		r.turnOnly = section
	}
}
