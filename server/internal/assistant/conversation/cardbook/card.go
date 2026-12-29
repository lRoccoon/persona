package cardbook

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardroute"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Card names one occurrence of a pending card. Only Book reads or changes what it holds, under Book's lock.
type Card struct {
	screen *screencard.Presence
	ix     proto.Interaction
	done   chan proto.Resolution
	native *NativeRequest // authenticated node request, available before the session inventory catches up
	// prepared is the process-local operation behind an assistant-owned approval. Clarification releases only its
	// original caller; the card and this operation stay pending.
	prepared *Prepared
	// resolved broadcasts a claimed answer to every overlapping resumable waiter.
	resolved        chan struct{}
	resolution      *proto.Resolution
	persisting      *persistence
	persistenceWake chan struct{}
	persistenceErr  error
	// local answers a card the manager resolves itself (screen dialogs, Codex cards); its error goes to whoever answered.
	local func(context.Context, proto.Resolution) error
	// orphaned is set while no hook waits on a resumable card: it ends the card unless the hook claims it again in time.
	orphaned *time.Timer
	// checkedAt / checking bound transcript reads for a plan answered outside Persona.
	checkedAt time.Time
	checking  bool
	// receivedAt is the hub receive time (skew fallback for node-stamped CreatedAt); nativeHeard is when a listing first
	// brought a Codex card, zero once restored from the store.
	receivedAt, nativeHeard time.Time
	answeredBy              string
	answeredReason          string
	answeredWith            map[string]string // a question's answers, never a secret
	codex                   bool              // listed by a node for a Codex TUI; it lasts as long as the node lists it

	answerIntent                 *db.CodexQuestionIntent
	nativeTerminalOnly           bool
	nativeCanSkip                bool
	nativeUnlisted               bool // the node's latest listing left the question out
	nativeSourceUnknown          bool
	answerDelivery               proto.AnswerDelivery
	answerWaitReason             string
	answerInterrupt              chan struct{}
	answerRecheck                chan struct{}
	answerSlot                   chan struct{} // held by a delivery attempt, or by a skip while it saves
	answerInterruptRequested     bool
	claimed, graceEnded, expired bool
	inTerminal                   bool   // dismissed as answered in the terminal: the screen is read again
	endedBy                      string // who gave the claimed answer, for the history (interactions.ended_by)
	announced                    bool   // a screen card that rang, carried through a detach (#4979)
	told                         bool   // it is the user's: it was rung, or is a screen card whose predecessor was
	pushed                       bool   // a phone push was sent; follow-up reminders fire only then
	handedToOwner                bool   // blocks assistant answers in flight during an explicit standalone handoff
	route                        *cardroute.Route
	seenTTL                      time.Duration
	deadlineChanged              chan struct{}
	remindTimer                  *time.Timer
	remindAt                     time.Time
	reminded                     bool
}

// persistence is one durable write of a claimed answer; waiters wait on done and then read err and retry.
type persistence struct {
	done  chan struct{}
	err   error
	retry bool // a rejected owner decision released its claim: the waiter arbitrates again
}

func (c *Card) displayLocked() proto.Interaction {
	canSkip := c.codex && c.nativeCanSkip || !c.codex && c.ix.CanCancel
	return codexq.DisplayInteraction(c.ix, c.answerDelivery, c.nativeTerminalOnly, c.nativeSourceUnknown, c.answerWaitReason,
		c.answerInterruptRequested, canSkip)
}

func (c *Card) viewLocked() fleetstate.ActiveCardView {
	var waiting, terminal, durable bool
	var gen uint64
	if a := c.prepared; a != nil {
		waiting, terminal, durable, gen = a.waiting, a.terminal, a.durable != nil, a.decisionGen
	}
	v := fleetstate.NewActiveCardView(c.ix, c.displayLocked(), c.receivedAt, c.claimed, c.told, c.local != nil, c.codex,
		c.prepared != nil, waiting, terminal, durable, gen).WithEnding(c.graceEnded, c.expired)
	if c.route != nil {
		v = v.WithRoute(c.route.Todo(), c.route.Work(), c.route.WakeInFlight())
	}
	return v
}

func (c *Card) stopReminderLocked() {
	if c.remindTimer != nil {
		c.remindTimer.Stop()
		c.remindTimer = nil
	}
}

func (c *Card) resolvedLocked() chan struct{} {
	if c.resolved == nil {
		c.resolved = make(chan struct{})
	}
	return c.resolved
}

func (c *Card) isOccurrence(at time.Time) bool { return c.ix.CreatedAt.Equal(at) }
