package assistant

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistant/sessionreview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The independent session review's side of the root package (internal/assistant/sessionreview): the component on
// first use, whose routes service.go's New binds, and its Host; what the review reads of the fleet's book, which stays
// with the book (the review cards already published, the waiter of a card being listed); and the root's names for what
// the rest of the package calls, so that supervise_autoreview.go and supervise_signals.go (#19908's) and
// fleet_events.go, fleet_ix.go and tools.go, which open PRs edit, stay as they are, as does service.go's turn end.

type sessionReviewRef struct {
	component atomic.Pointer[sessionreview.Component]
	scoped    *secondopinionadapt.Client
}

// sessionReviewComp is the Service's independent session review (internal/assistant/sessionreview). A Service gets it
// at its first use, a Service a test builds as a literal too, with the empty book the Service's own field had before
// the move.
func (s *Service) sessionReviewComp() *sessionreview.Component {
	if c := s.sessionReviews.component.Load(); c != nil {
		return c
	}
	s.sessionReviews.component.CompareAndSwap(nil, sessionreview.New(sessionReviewHost{s, s, s, s}))
	return s.sessionReviews.component.Load()
}

// sessionReview is one review as the book keeps it (supervise_autoreview.go reads the running reviewers).
type sessionReview = sessionreview.Review

const (
	sessionReviewTool    = sessionreview.Tool    // the review cards' tool name
	sessionReviewRunning = sessionreview.Running // a review whose reviewer has not finished
)

// sessionReviewRecords reads the review book (supervise_autoreview.go).
func (s *Service) sessionReviewRecords(ctx context.Context) ([]sessionReview, error) {
	return s.sessionReviewComp().Records(ctx)
}

// sessionReviewTick finishes, times out and cleans the reviews, and expires the unanswered cards (supervise_signals.go).
func (s *Service) sessionReviewTick(ctx context.Context, now time.Time) {
	s.sessionReviewComp().Tick(ctx, now)
}

// sessionReviewTurnEnded finishes the review whose reviewer sid on machine ended its turn (service.go).
func (s *Service) sessionReviewTurnEnded(ctx context.Context, machine, sid string) {
	s.sessionReviewComp().TurnEnded(ctx, machine, sid)
}

// sessionReviewPossible says whether card id may be a review's (fleet_events.go).
func (s *Service) sessionReviewPossible(id string) bool { return s.sessionReviewComp().Possible(id) }

// sessionReviewResolve answers review card id from an app (fleet_ix.go); false when id is no review's.
func (s *Service) sessionReviewResolve(ctx context.Context, id string, r proto.Resolution,
	approver *assistantwire.HandoffApprover) (bool, error) {
	return s.sessionReviewComp().Resolve(ctx, id, r, approver)
}

// sessionReviewAction replays an answer to review card id after the card queue resolved it (tools.go); false when id
// is no review's.
func (s *Service) sessionReviewAction(ctx context.Context, id string, r proto.Resolution) (bool, error) {
	return s.sessionReviewComp().Action(ctx, id, r)
}

// sessionReviewInteractions are the pending review cards; complete is false when the book could not be read, and the
// cards already published are kept rather than withdrawn.
func (s *Service) sessionReviewInteractions(ctx context.Context) ([]proto.Interaction, bool) {
	reviews, err := s.sessionReviewRecords(ctx)
	if err != nil {
		// Keep the cards already published rather than withdrawing a finished result during a store outage.
		var kept []proto.Interaction
		seen := map[string]bool{}
		for _, v := range s.fleet.cards.Views() {
			if ix := v.Ix(); ix.ToolName == sessionReviewTool {
				kept = append(kept, ix)
				seen[ix.ID] = true
			}
		}
		return sessionreview.PendingCards(reviews, kept, seen), errors.Is(err, sessionreview.ErrStore)
	}
	return sessionreview.PendingCards(reviews, nil, nil), true
}

// startListedReviewWaiter lists pending review id among the phone's asks and returns the waiter its registration
// closes; errGone when the review is no longer pending or no waiter was made.
func (s *Service) startListedReviewWaiter(ctx context.Context, id string) (*askedOne, error) {
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	e, ix, err := s.sessionReviewComp().ForAnswer(ctx, id)
	if err != nil {
		return nil, err
	}
	if e.State != sessionreview.Pending || !time.Now().Before(ix.ExpiresAt) {
		return nil, errGone(id)
	}
	s.reconcilePhoneAsks([]proto.Interaction{ix}, func(string) bool { return false })
	s.fleet.askMu.Lock()
	defer s.fleet.askMu.Unlock()
	q := s.fleet.asked[id]
	if q == nil || q.ready == nil {
		return nil, errGone(id)
	}
	return q, nil
}

// sessionReviewHost is the session review's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type sessionReviewHost struct {
	platform.Base
	platform.Routes
	platform.ModelSource
	s *Service
}

var _ sessionreview.Host = sessionReviewHost{}

// AnswerRefusal: fleet_ix.go's own errors, which the card routes answer with 400 (fleet_routes.go).
func (h sessionReviewHost) AnswerRefusal(r proto.Resolution) error {
	if r.EditedText != "" {
		return cardanswer.ErrInvalidEditedAnswer
	}
	if r.SelectedSender != "" {
		return cardanswer.ErrInvalidSenderSelection
	}
	return nil
}

func (h sessionReviewHost) AwaitListed(ctx context.Context, id string) error {
	q, err := h.s.startListedReviewWaiter(ctx, id)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-q.ready:
	}
	return q.registrationErr
}

func (h sessionReviewHost) CodeReviewCoord() *codereview.Coordinator { return h.s.codeReviewCoord() }

func (h sessionReviewHost) CodeReviewHost() codereview.RunnerHost { return h.s.codeReviewHost() }

func (h sessionReviewHost) FleetMachine(id string) (string, bool) {
	m, ok := h.s.fleetMachine(id)
	return m.ID, ok
}

func (h sessionReviewHost) HasPendingSessionInteraction(machine string, sid string) bool {
	return h.s.hasPendingSessionInteraction(machine, sid)
}

func (h sessionReviewHost) IsHiddenReviewerBlocked(machine string, sessionID string, c proto.Session) bool {
	return h.s.isHiddenReviewerBlocked(machine, sessionID, c)
}

func (h sessionReviewHost) Models() *models.Component { return h.s.models() }

func (h sessionReviewHost) PendingIx(id string) (proto.Interaction, bool) { return h.s.pendingIx(id) }

func (h sessionReviewHost) PublishSoon() { h.s.publishSoon() }

func (h sessionReviewHost) ResolveAnswer(ctx context.Context, id string, r proto.Resolution,
	approver *assistantwire.HandoffApprover) error {
	return h.s.resolveAnswer(ctx, id, r, true, nil, approver)
}

func (h sessionReviewHost) ReviewChange(ctx context.Context, machine string, cwd string) (*proto.GitReview, string, error) {
	return h.s.reviewChange(ctx, machine, cwd)
}

func (h sessionReviewHost) ReviewConfig(ctx context.Context) assistantwire.ReviewConfig {
	return h.s.reviewConfig(ctx)
}

// StartResolved builds the reviewer's custody here, where its type is: the source session as its parent, the review
// as its origin (sourceReview, supervise_autoreview.go).
func (h sessionReviewHost) StartResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any,
	parentMachine, parentSession string) (proto.Session, error) {
	return h.s.startResolved(ctx, r, params, launchCustodyMeta{
		ParentMachine: parentMachine, ParentSession: parentSession, Origin: sourceReview,
	})
}

func (h sessionReviewHost) StoppedAgent(c proto.Session) bool { return stoppedAgent(c) }

func (h sessionReviewHost) StoreInstalled() bool { return h.s.storeInstalled() }
