package approvaldurable

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// flowPort is the flows' outside, around a real book of cards. Every effect checks that the cards' lock is free: a
// flow that saved or told something under it would stop here for good.
type flowPort struct {
	platform.Base
	cards   cardbook.Book
	durable *Component

	mu    sync.Mutex
	calls []string

	scheduled    bool
	startJournal func() error
	aborted      func()
	send         func(context.Context) error
	run          string
	kept         []proto.Resolution
	reported     string
}

func newFlowPort(t *testing.T) *flowPort { return &flowPort{Base: platformtest.NewBase(t)} }

func (p *flowPort) did(what string) {
	p.cards.Has("")
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, what)
}

func (p *flowPort) count(what string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.calls {
		if c == what {
			n++
		}
	}
	return n
}

type noSessions struct{}

func (noSessions) Read(fn func(cardbook.SessionStates))               { fn(noSessions{}) }
func (noSessions) Published(string, string) (string, time.Time, bool) { return "", time.Time{}, false }
func (noSessions) OnTurn(string, string) bool                         { return false }
func (noSessions) PlanState(string, string) (bool, string)            { return false, "" }

func (p *flowPort) Cards() *cardbook.Book          { return &p.cards }
func (p *flowPort) SessionList() cardbook.Sessions { return noSessions{} }
func (p *flowPort) Grace() cardbook.Grace {
	return cardbook.NewGrace(time.Minute, func(*cardbook.Card, proto.Interaction) {})
}
func (p *flowPort) Windows() cardbook.Windows {
	return cardbook.NewWindows(time.Minute, time.Hour, time.Hour, time.Hour, func(c *cardbook.Card, gen uint64) { ClarifyFlow{}.WaitOver(p, c, gen) },
		func(c *cardbook.Card) { ClarifyFlow{}.PausedTooLong(p, c) }, func(*cardbook.Card) {})
}
func (p *flowPort) WaitingWindow() time.Duration { return time.Hour }
func (p *flowPort) PauseBudget() time.Duration   { return time.Hour }
func (p *flowPort) DispatchConversationScheduled(context.Context, string, string) bool {
	p.did("scheduled?")
	return p.scheduled
}
func (p *flowPort) StartApprovalJournal(context.Context, proto.Interaction, time.Time) error {
	p.did("journal start")
	if p.startJournal != nil {
		return p.startJournal()
	}
	return nil
}
func (p *flowPort) UpdateInteractionDeadline(context.Context, string, time.Time, time.Time) error {
	p.did("deadline")
	return nil
}
func (p *flowPort) UpdatePreparedExpiry(context.Context, *cardbook.Card, time.Time) error {
	p.did("expiry")
	return nil
}
func (p *flowPort) JournalAborted(context.Context, proto.Interaction) {
	p.did("journal aborted")
	if p.aborted != nil {
		p.aborted()
	}
}
func (p *flowPort) JournalStarted(context.Context, proto.Interaction) error {
	p.did("journal started")
	return nil
}
func (p *flowPort) PrepareClarifySend(context.Context, proto.Interaction, string, string, string, *ClarificationOrigin) (ClarifySend, error) {
	p.did("prepare send")
	return flowSend{p}, nil
}
func (p *flowPort) UserSpoke(context.Context, string, string) { p.did("user spoke") }
func (p *flowPort) JustMeSent(string, string)                 { p.did("just me") }
func (p *flowPort) SameMachine(a, b string) bool              { return a == b }
func (p *flowPort) RandomHex(int) string                      { return "abcdef" }
func (p *flowPort) RelayInDoubt(error) bool                   { return false }
func (p *flowPort) ShowCard(proto.Interaction)                { p.did("show") }
func (p *flowPort) ArmPendingReminder(proto.Interaction)      { p.did("remind") }

func (p *flowPort) Durable() *Component { return p.durable }
func (p *flowPort) AlreadyAnswered(id, status string, _ proto.Resolution) error {
	return errors.New("already answered " + id + ":" + status)
}
func (p *flowPort) TerminalError(n cardbook.TerminalNotice) error { return n.Msg }
func (p *flowPort) JournalApplying(context.Context, proto.Interaction) error {
	p.did("journal applying")
	return nil
}
func (p *flowPort) KeepAlways(proto.Interaction, proto.Resolution) { p.did("always") }
func (p *flowPort) RecordEndOccurrenceStrictBy(_ proto.Interaction, _, _ string, kept *proto.Resolution) error {
	p.did("record end")
	if kept != nil {
		p.kept = append(p.kept, *kept)
	}
	return nil
}
func (p *flowPort) RecordEndBy(string, string, string, *proto.Resolution) { p.did("record end") }
func (p *flowPort) JournalFinished(_ context.Context, _ proto.Interaction, status, _ string, _ bool) {
	p.did("journal finished")
	p.reported = status
}
func (p *flowPort) ClearCardNotice(string, time.Time)                  { p.did("clear notice") }
func (p *flowPort) ChannelsEnded(proto.Interaction, *proto.Resolution) { p.did("channels") }
func (p *flowPort) CardBurstResolved(context.Context, proto.Interaction, proto.Resolution, string) {
	p.did("burst")
}
func (p *flowPort) InteractionResolvedSoon(context.Context, proto.Interaction, proto.Resolution, string) {
	p.did("resolved")
}
func (p *flowPort) FinishPending(c *cardbook.Card) { p.did("finish"); p.cards.Take(c) }
func (p *flowPort) HistoryTimeout() time.Duration  { return time.Second }

type flowSend struct{ p *flowPort }

func (s flowSend) Send(ctx context.Context) error {
	s.p.did("send")
	if s.p.send != nil {
		return s.p.send(ctx)
	}
	return nil
}
func (s flowSend) StartRun()     { s.p.did("run") }
func (s flowSend) RunID() string { return s.p.run }

func anyCard(proto.Interaction) bool { return true }

func flowCard(id string, detachable bool) proto.Interaction {
	now := time.Now().UTC()
	return proto.Interaction{ID: id, Kind: proto.IxPermission, MachineID: "m1", SessionID: "s1", CanClarify: true,
		Detachable: detachable, Resumable: detachable, CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}
}

func (p *flowPort) register(ix proto.Interaction, a *cardbook.Prepared) *cardbook.Card {
	return p.cards.Register(cardbook.NewDraft(ix, ix.CreatedAt).Prepared(a), nil).Card()
}

// waiting registers an approval in its first wait, and is that wait's number.
func (p *flowPort) waiting(t *testing.T, ix proto.Interaction, caller context.Context) (*cardbook.Card, uint64) {
	t.Helper()
	c := p.register(ix, cardbook.NewPrepared(caller, approvalops.Operation{}, false))
	gen, _ := p.cards.StartWait(c, p.Windows())
	if gen == 0 {
		t.Fatal("no wait started")
	}
	return c, gen
}

func TestQuestionsGoOneAtATimeAndOnce(t *testing.T) {
	p := newFlowPort(t)
	p.waiting(t, flowCard("ix", false), t.Context())
	entered, let := make(chan struct{}), make(chan struct{})
	var sends atomic.Int32
	p.send = func(context.Context) error {
		if sends.Add(1) == 1 {
			close(entered)
			<-let
		}
		return nil
	}
	ask := func(text, id string) chan error {
		out := make(chan error, 1)
		go func() { out <- ClarifyFlow{}.ClarifyAt(p, t.Context(), "ix", text, id, nil, nil) }()
		return out
	}
	first := ask("Why this file?", "msg-1")
	<-entered
	repeated, conflicting, second := ask("Why this file?", "msg-1"), ask("Different question?", "msg-1"), ask("Follow up?", "msg-2")
	close(let)
	for name, err := range map[string]error{"first": <-first, "repeated": <-repeated, "second": <-second} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := <-conflicting; !errors.Is(err, cardbook.ErrQuestionReused) {
		t.Errorf("another question under the same message: %v", err)
	}
	if sends.Load() != 2 {
		t.Errorf("sent %d times", sends.Load())
	}
}

func TestAScheduledConversationsCardIsNotKept(t *testing.T) {
	p := newFlowPort(t)
	p.scheduled = true
	c, gen := p.waiting(t, flowCard("ix", true), t.Context())
	if (ClarifyFlow{}).KeepForOwner(p, c, gen, true) || p.count("journal start") != 0 {
		t.Fatalf("kept, or journaled %d times", p.count("journal start"))
	}
}

// A caller that goes away while the journal is written: the entry is taken back before anyone else may touch the card.
func TestTheCardIsHeldWhileItsEntryIsTakenBack(t *testing.T) {
	p := newFlowPort(t)
	caller, leave := context.WithCancel(t.Context())
	c, gen := p.waiting(t, flowCard("ix", true), caller)
	p.startJournal = func() error { leave(); return nil }
	held := false
	p.aborted = func() { held = p.cards.HoldToWithdraw("ix").Found() == cardbook.WithdrawWait }
	if (ClarifyFlow{}).KeepForOwner(p, c, gen, true) {
		t.Fatal("kept for the owner without its caller being let go")
	}
	if !held || p.count("journal aborted") != 1 {
		t.Fatalf("held while its entry was taken back: %v; taken back %d times", held, p.count("journal aborted"))
	}
	if p.cards.HoldToWithdraw("ix").Found() != cardbook.WithdrawHeld {
		t.Fatal("the card is still held afterwards")
	}
}

func TestAJournalThatFailsLeavesTheFirstWait(t *testing.T) {
	p := newFlowPort(t)
	c, gen := p.waiting(t, flowCard("ix", true), t.Context())
	p.startJournal = func() error { return errors.New("journal down") }
	if (ClarifyFlow{}).KeepForOwner(p, c, gen, false) || p.count("show") != 0 {
		t.Fatal("the card was kept without its journal")
	}
	p.startJournal = nil
	if !(ClarifyFlow{}).KeepForOwner(p, c, gen, false) || p.count("show") != 1 || p.count("remind") != 1 {
		t.Fatalf("the next try: shown %d, reminded %d", p.count("show"), p.count("remind"))
	}
}

func TestAQuestionPausesUntilTurnAndChannelAnswered(t *testing.T) {
	p := newFlowPort(t)
	p.run = "run-1"
	c, _ := p.waiting(t, flowCard("ix", false), t.Context())
	ix := p.cards.Interaction(c)
	if err := (ClarifyFlow{}).ClarifyAt(p, t.Context(), "ix", "Explain please?", "q-1", nil, nil); err != nil {
		t.Fatal(err)
	}
	paused := func(when string, want bool) {
		t.Helper()
		if _, runs := p.cards.NudgeBefore(ix); runs == want {
			t.Fatalf("%s: paused %v, want %v", when, !runs, want)
		}
	}
	paused("asked", true)
	p.cards.TurnStarted("m1", "s1")
	ClarifyFlow{}.TurnEnded(p, "m1", "s1")
	paused("the turn ended, the channel's answer is on its way", true)
	shown := p.count("show")
	ClarifyFlow{}.ChannelEnded(p, "ix", "run-1")
	paused("both answered", false)
	if p.count("show") != shown+1 {
		t.Fatal("the card's new deadline was not shown")
	}
}

func TestALateQuestionEndsTheCard(t *testing.T) {
	p := newFlowPort(t)
	p.durable = New(newFakeHost(t))
	p.register(flowCard("ix", true), cardbook.NewRetained(t.Context(), approvalops.Operation{}, nil, time.Now().Add(-time.Second)))
	err := ClarifyFlow{}.ClarifyAt(p, t.Context(), "ix", "Too late?", "late-1", nil, nil)
	if !errors.Is(err, cardbook.ErrCannotAsk) || p.count("send") != 0 || p.cards.Has("ix") {
		t.Fatalf("err %v, sent %d, still pending %v", err, p.count("send"), p.cards.Has("ix"))
	}
}

func applying(durable *approvalops.Durable, applied *atomic.Int32) approvalops.Operation {
	return approvalops.Operation{Durable: durable, Apply: func(context.Context, proto.Resolution) (string, error) {
		applied.Add(1)
		return "applied", nil
	}}
}

func TestDRQuarantineRefusesBeforeAnythingIsClaimed(t *testing.T) {
	h, st := storedHost(t)
	quarantine := func(on bool) {
		h.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: on, DRQuarantine: on}})
	}
	quarantine(true)
	p := &flowPort{Base: h, durable: New(h)}
	created := time.Now().UTC().Truncate(time.Microsecond)
	ix, d := sendCard(t, "ix-dr-gate", created, created.Add(time.Hour))
	saved, ok := p.durable.Persist(t.Context(), ix, approvalops.Operation{Durable: d})
	if !ok || saved == nil {
		t.Fatal("persist failed")
	}
	var re *rpc.Error
	if err := p.durable.Claim(t.Context(), ix, saved); !errors.Is(err, ErrDRQuarantined) || !errors.As(err, &re) || re.Code != assistantwire.CodeDRQuarantined {
		t.Fatalf("Claim under quarantine: %v", err)
	}
	var applied atomic.Int32
	a := cardbook.NewPrepared(t.Context(), applying(saved, &applied), false)
	a.Persisted(saved)
	c := p.register(ix, a)
	err := ResolveFlow{}.AnswerPrepared(p, t.Context(), c, allow(), false, false, anyCard)
	v, _ := p.cards.View(ix.ID)
	if !errors.Is(err, ErrDRQuarantined) || v.Claimed() || v.PreparedTerminal() || applied.Load() != 0 || st.rows[ix.ID].state != db.PreparedApprovalPending {
		t.Fatalf("answer under quarantine: %v; claimed %v, ended %v, applied %d, row %q", err, v.Claimed(), v.PreparedTerminal(), applied.Load(), st.rows[ix.ID].state)
	}
	quarantine(false)
	if err := (ResolveFlow{}).AnswerPrepared(p, t.Context(), c, allow(), false, false, anyCard); err != nil {
		t.Fatal(err)
	}
	if applied.Load() != 1 || st.rows[ix.ID].state != db.PreparedApprovalCompleted {
		t.Fatalf("after quarantine: applied %d, row %q", applied.Load(), st.rows[ix.ID].state)
	}
}

func TestAnAnswerAfterTheDeadlineAppliesNothing(t *testing.T) {
	past := time.Now().UTC().Add(-time.Second)
	for name, make := range map[string]func(approvalops.Operation) *cardbook.Prepared{
		"one shot": func(op approvalops.Operation) *cardbook.Prepared {
			return cardbook.NewPrepared(t.Context(), op, true)
		},
		"kept": func(op approvalops.Operation) *cardbook.Prepared {
			return cardbook.NewRetained(t.Context(), op, nil, past)
		},
	} {
		h, _ := storedHost(t)
		h.SetHello(assistantwire.Hello{})
		p := &flowPort{Base: h, durable: New(h)}
		ix := flowCard("ix", false)
		ix.CreatedAt, ix.ExpiresAt = past.Add(-time.Minute), past
		var applied atomic.Int32
		c := p.register(ix, make(applying(nil, &applied)))
		err := ResolveFlow{}.AnswerPrepared(p, t.Context(), c, allow(), false, false, anyCard)
		if !errors.Is(err, cardanswer.ErrNotPending) || applied.Load() != 0 {
			t.Errorf("%s: %v, applied %d", name, err, applied.Load())
		}
	}
}

// A card that someone else is ending is still an approval: the caller must not end it as any other card.
func TestEndApprovalLeavesTheEndToWhoeverWonIt(t *testing.T) {
	p := newFlowPort(t)
	c := p.register(flowCard("ix", false), cardbook.NewPrepared(t.Context(), approvalops.Operation{}, false))
	if res := p.cards.Decide(t.Context(), c, allow(), "", anyCard, nil); res.Deciding() != cardbook.DecideWon {
		t.Fatal("not claimed")
	}
	var all sync.WaitGroup
	for range 16 {
		all.Go(func() {
			if !(ResolveFlow{}).EndApproval(p, c, cardbook.NewEnding("cancelled", "", "caller gone")) {
				t.Error("reported as no approval")
			}
		})
	}
	all.Wait()
	if p.count("record end") != 0 {
		t.Fatalf("%d ends recorded over the winner's", p.count("record end"))
	}
	if (ResolveFlow{}).EndApproval(p, p.register(flowCard("other", false), nil), cardbook.NewEnding("cancelled", "", "")) {
		t.Error("a card that is no approval was ended as one")
	}
}

func TestAWithdrawnRowIsNotOverwritten(t *testing.T) {
	h := newFakeHost(t)
	st := &nonGuardedFinishStore{MemStore: &platformtest.MemStore{}, state: db.PreparedApprovalWithdrawn}
	h.SetStore(st)
	p := &flowPort{Base: h, durable: New(h)}
	now := time.Now().UTC().Truncate(time.Microsecond)
	ix, d := sendCard(t, "ix_keep_withdrawn", now, now.Add(time.Hour))
	var applied atomic.Int32
	a := cardbook.NewPrepared(t.Context(), applying(d, &applied), false)
	a.Persisted(d)
	_ = ResolveFlow{}.AnswerPrepared(p, t.Context(), p.register(ix, a), allow(), false, false, anyCard)
	if st.state != db.PreparedApprovalWithdrawn || applied.Load() != 0 {
		t.Fatalf("row %q, applied %d", st.state, applied.Load())
	}
}

func TestARecoveredEntryEndsALiveApprovalAsItSays(t *testing.T) {
	for status, tc := range map[string]struct {
		reason string
		denied bool
	}{"expired": {reason: proto.DismissedExpired}, "denied": {reason: "assistant_restarted", denied: true}} {
		h := newFakeHost(t)
		h.SetStore(&platformtest.MemStore{})
		p := &flowPort{Base: h, durable: New(h)}
		ix := flowCard("ix", false)
		c := p.register(ix, cardbook.NewRetained(t.Context(), approvalops.Operation{}, nil, time.Now().Add(time.Hour)))
		entry := JournalEntry{ID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID, CreatedAt: ix.CreatedAt, Status: status, Result: "the end", UpdatedAt: ix.CreatedAt}
		var flow JournalFlow
		flow.Journal.loaded, flow.Journal.list = true, []JournalEntry{entry}
		if err := flow.FinishRecoveredEntry(p, entry); err != nil {
			t.Fatalf("%s: %v", status, err)
		}
		r := p.cards.PreparedResult(c)
		if r.Reason != tc.reason || (r.Allow != nil && !*r.Allow) != tc.denied || r.Dismiss == tc.denied || p.reported != status {
			t.Errorf("%s: %+v, reported %q", status, r, p.reported)
		}
	}
}

// What a command's Apply says of itself is what its conversation is told, but only when it worked.
func TestAnOperationNamesItsOwnReport(t *testing.T) {
	for _, fail := range []bool{false, true} {
		h, _ := storedHost(t)
		h.SetHello(assistantwire.Hello{})
		p := &flowPort{Base: h, durable: New(h)}
		var a *cardbook.Prepared
		a = cardbook.NewRetained(t.Context(), approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) {
			p.cards.ReportAs(a, "approved")
			if fail {
				return "", approvalops.ErrNotApplied
			}
			return "go on", nil
		}}, nil, time.Now().Add(time.Hour))
		_ = ResolveFlow{}.AnswerPrepared(p, t.Context(), p.register(flowCard("ix", true), a), allow(), false, false, anyCard)
		if (p.reported == "approved") == fail {
			t.Errorf("apply failed %v: reported %q", fail, p.reported)
		}
		if order := strings.Join(p.calls, " "); slices.Index(p.calls, "journal finished") > slices.Index(p.calls, "finish") {
			t.Errorf("the card went before its result was in the journal: %s", order)
		}
	}
}
