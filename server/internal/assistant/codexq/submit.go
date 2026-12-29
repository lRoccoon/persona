package codexq

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// PendingState is a pending Codex card as HandleQueuedResolve sees it under the cards' lock: the card's values, and
// pointers to the caller's queued-answer fields it reads and changes. The zero PendingState is no card; build one
// with NewPendingState.
type PendingState struct {
	ix                 proto.Interaction
	codex              bool
	sourceUnknown      bool
	stopReminder       func()
	delivery           *proto.AnswerDelivery
	intent             **db.CodexQuestionIntent
	waitReason         *string
	interruptCh        *chan struct{}
	recheckCh          *chan struct{}
	attemptSlot        *chan struct{}
	interruptRequested *bool
}

// NewPendingState is the card ix, whether it is a Codex card, whether its native question's source is unknown, how
// to stop its reminder, and its queued-answer fields: delivery, saved intent, wait reason, interrupt and recheck
// channels, the attempt slot (NewAttemptSlot), and whether an interrupt was requested.
func NewPendingState(ix proto.Interaction, codex, sourceUnknown bool, stopReminder func(),
	delivery *proto.AnswerDelivery, intent **db.CodexQuestionIntent, waitReason *string,
	interruptCh, recheckCh, attemptSlot *chan struct{}, interruptRequested *bool) PendingState {
	return PendingState{ix: ix, codex: codex, sourceUnknown: sourceUnknown, stopReminder: stopReminder,
		delivery: delivery, intent: intent, waitReason: waitReason, interruptCh: interruptCh, recheckCh: recheckCh,
		attemptSlot: attemptSlot, interruptRequested: interruptRequested}
}

// HandleQueuedResolve handles queued-answer interruption, unconfirmed/source-unavailable refusal,
// and initial queueing for a pending Codex question under the caller's lock. handled says whether it answered the
// resolve call, startDelivery whether the caller starts the delivery loop, and err is the call's answer.
// A skip of a native question is never answered here, whatever its delivery state: it retires the card on Persona
// and sends nothing to Codex, so the caller's skip (PersistSkip, with the attempt slots) decides it.
func HandleQueuedResolve(
	ctx context.Context,
	st PendingState,
	r proto.Resolution,
	by string,
	hasAuth bool,
	persist func(context.Context, proto.Interaction, *db.CodexQuestionIntent) error,
) (handled, startDelivery bool, err error) {
	if r.Cancel && st.codex && st.ix.IsNativeCodexQuestion() {
		return false, false, nil
	}
	if st.delivery.IsQueued() {
		if r.Action == "interrupt_and_deliver" && r.AnsweredBy == "" && !hasAuth && st.ix.CanInterruptAnswer && !*st.interruptRequested {
			if *st.intent != nil {
				intent := **st.intent
				intent.InterruptAuthorized = true
				if err := persist(ctx, st.ix, &intent); err != nil {
					return true, false, err
				}
				*st.intent = &intent
			}
			*st.interruptRequested = true
			select {
			case *st.interruptCh <- struct{}{}:
			default:
			}
		}
		return true, false, ErrQueued
	}
	if st.delivery.IsUnconfirmed() && !r.Dismiss {
		return true, false, ErrUnconfirmed
	}
	if st.ix.IsNativeCodexQuestion() && st.sourceUnknown && !r.Dismiss {
		return true, false, ErrUnavailable
	}
	if st.codex && st.ix.CanQueueAnswer && !hasAuth && !r.Dismiss && !r.Cancel {
		if r.Action == "interrupt_and_deliver" {
			return true, false, ErrInvalidAnswer
		}
		if err := ValidateAnswer(st.ix, r); err != nil {
			return true, false, err
		}
		now := time.Now().UTC()
		if st.ix.IsNativeCodexQuestion() {
			intent := &db.CodexQuestionIntent{Resolution: r, By: by, At: now}
			if err := persist(ctx, st.ix, intent); err != nil {
				return true, false, err
			}
			*st.intent = intent
		}
		*st.delivery = proto.QueueAnswer(now)
		*st.waitReason = "checking"
		*st.interruptCh = make(chan struct{}, 1)
		*st.recheckCh = make(chan struct{}, 1)
		*st.attemptSlot = NewAttemptSlot()
		*st.interruptRequested = false
		st.stopReminder()
		return true, true, ErrQueued
	}
	return false, false, nil
}
