package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errWithdrawnByOrigin   = errors.New("the question was withdrawn by its originating conversation")
	askUserWithdrawnResult = approvaldurable.AskUserWithdrawnResult
)

func (qs *questions) recordTerminalLocked(ix proto.Interaction, status, reason string) {
	if ix.ID == "" || ix.ToolName != "ask_user" && !approvaldurable.ParkWatchOwnCard(ix) || status == "" || status == "pending" {
		return
	}
	qs.terminal.Record(ix, status, reason)
	q := qs.m[ix.ID]
	qs.cards.End(ix.ID, status == "cancelled" && (reason != "" || q != nil && q.withdrawn), time.Now())
}

func physicalCallerOf(ctx context.Context, machine, session string) (string, string) {
	if c, ok := ctx.Value(logicalAuthenticatedKey{}).(logicalAuthenticated); ok && c.Machine == machine && c.Session == session {
		return c.PhysicalMachine, c.PhysicalSession
	}
	return machine, session
}

func (s *Service) toolAskUserWithdraw(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	id, reason, err := approvaldurable.ParseWithdrawArgs(self, args, func(r string) string { return clip(oneLine(r), 120) })
	if err != nil {
		return "", err
	}
	s.loadAskLater(ctx)
	s.questions.mu.Lock()
	if q := s.questions.m[id]; q != nil {
		if approvaldurable.MessageSendOwnCard(q.ix) {
			qIx := q.ix
			s.questions.mu.Unlock()
			return s.withdrawOneShotMessageSend(ctx, machine, self, qIx, q, reason)
		}
		if err := approvaldurable.ValidateAskUserOrigin(q.ix, machine, self); err != nil {
			s.questions.mu.Unlock()
			return "", err
		}
		if out, ended := approvaldurable.EndedAskQuestionResult(id, q.withdrawn, q.withdrawnReason, q.userSpoke, !q.later && q.answered); ended {
			s.questions.mu.Unlock()
			return out, nil
		}
		q.withdrawn, q.withdrawnReason = true, reason
		ix, later := q.ix, q.later
		s.questions.mu.Unlock()
		return approvaldurable.RunQuestionWithdraw(ctx, ix, cardpolicy.SafeInteractionSummary(ix), later, reason, cardanswer.ErrNotPending, s.resolve, s.endedStatus,
			func(ended string) {
				s.questions.mu.Lock()
				q.withdrawn, q.withdrawnReason = false, ""
				if ended != "" {
					s.questions.recordTerminalLocked(ix, ended, "")
				}
				s.questions.mu.Unlock()
			},
			func(cancelRes proto.Resolution) bool {
				return s.deliverWithdrawnQuestion(q, ix, cancelRes, reason, true, true)
			},
			func(cancelRes proto.Resolution) {
				s.questions.mu.Lock()
				if !later {
					q.handLocked(cancelRes)
				} else {
					s.questions.cards.End(ix.ID, true, time.Now())
					delete(s.questions.m, ix.ID)
				}
				s.questions.recordTerminalLocked(ix, "cancelled", reason)
				s.questions.mu.Unlock()
				if later {
					s.forgetAskLater(ctx, ix.ID)
					s.publish(context.WithoutCancel(ctx))
				}
				s.autopull.ObserveCard(ix, "cancelled", proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn})
				s.logf("ask_user %s: withdrawn by its conversation %s", ix.ID, short(self))
			},
		)
	}
	hasTerm, origin, session, status, why := s.questions.terminal.Lookup(id)
	s.questions.mu.Unlock()

	if ix, ok := s.pendingIx(id); ok {
		if approvaldurable.MessageSendOwnCard(ix) {
			return s.withdrawMessageSend(ctx, machine, self, id, reason)
		}
		return approvaldurable.WithdrawPendingAskCard(ctx, ix, machine, self, cardpolicy.SafeInteractionSummary(ix), reason, cardanswer.ErrNotPending, s.resolve, s.endedStatus, s.recordTerminalAsk)
	}
	out, routeMsg, err := s.approvalDurable().LookupNonLiveWithdraw(ctx, id, machine, self, hasTerm, origin, session, status, why)
	if routeMsg {
		return s.withdrawMessageSend(ctx, machine, self, id, reason)
	}
	return out, err
}

func (s *Service) deliverWithdrawnQuestion(q *question, ix proto.Interaction, cancelRes proto.Resolution, reason string, record, revertOnFull bool) bool {
	s.questions.mu.Lock()
	defer s.questions.mu.Unlock()
	if q.handLocked(cancelRes) {
		if record {
			s.autopull.ObserveCard(ix, "cancelled", proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn})
			s.questions.recordTerminalLocked(ix, "cancelled", reason)
		}
		return true
	}
	if revertOnFull {
		q.withdrawn, q.withdrawnReason = false, ""
	}
	return false
}

func (s *Service) withdrawOneShotMessageSend(ctx context.Context, machine, self string, qIx proto.Interaction, q *question, reason string) (string, error) {
	physM, physS := physicalCallerOf(ctx, machine, self)
	return s.approvalDurable().WithdrawOneShotMessageSend(ctx, qIx, physM, physS, reason, s.physicalAliases, cardanswer.ErrNotPending,
		func() (string, string) {
			s.questions.mu.Lock()
			defer s.questions.mu.Unlock()
			st, prev := approvaldurable.ClassifyOneShotClaim(s.questions.m[qIx.ID] == q, q.withdrawn, q.withdrawnReason, q.answered)
			if st == "claimed" {
				q.withdrawn, q.withdrawnReason = true, reason
			}
			return st, prev
		},
		s.resolve, s.endedStatus,
		func() { s.questions.mu.Lock(); q.withdrawn, q.withdrawnReason = false, ""; s.questions.mu.Unlock() },
		func(res proto.Resolution) bool { return s.deliverWithdrawnQuestion(q, qIx, res, reason, false, true) },
		func(res proto.Resolution) { _ = s.deliverWithdrawnQuestion(q, qIx, res, reason, false, false) },
	)
}

func (s *Service) recordTerminalAsk(ix proto.Interaction, status, reason string) {
	s.questions.mu.Lock()
	s.questions.recordTerminalLocked(ix, status, reason)
	s.questions.mu.Unlock()
}

func (s *Service) withdrawMessageSend(ctx context.Context, machine, self, id, reason string) (string, error) {
	physM, physS := physicalCallerOf(ctx, machine, self)
	release := approvaldurable.Once(s.fleet.admissions.Lock(id))
	defer release()
	var livePtr *proto.Interaction
	if liveIx, ok := s.pendingIx(id); ok {
		livePtr = &liveIx
	}
	return s.approvalDurable().WithdrawMessageSend(ctx, id, physM, physS, reason, s.physicalAliases, livePtr, release, resolvePortFor(s), s.approvalJournalAborted, func(ix proto.Interaction, r proto.Resolution) {
		s.channelsEnded(ix, &r)
		s.cardBurstTracker().OnResolved(s.cardBurstScope(context.Background(), ix), ix, r, "cancelled")
		s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: r, Status: "cancelled"})
	})
}
