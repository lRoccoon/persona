package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h externalDispatch) Active(ctx context.Context, prior externalDelivery) bool {
	s := h.Service
	if prior.Target.Kind == w.ExternalTargetTodo {
		t, ok := s.todoNow(string(prior.Target.ID))
		if !ok {
			return prior.AutoTodo && !prior.Delivered
		}
		if !taskOpen(t) {
			return false
		}
		if prior.AutoTodo || prior.Method == "relay" || prior.Target != prior.Scope {
			return true
		}
		if prior.Method == "session" {
			// Missing inventory does not establish that a linked Agent stopped.
			return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
				return a.active() && a.StartError == "" && a.SessionID == prior.Session && a.MachineID == prior.Machine
			})
		}
		return prior.Method == "" || slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.active() && a.StartError == "" })
	}
	d, ok := s.externalDirection(ctx, prior.Target)
	return ok && (prior.Method == "" || prior.Method == "relay" || d.Outside != nil)
}

// externalDirection is target's record while it is a current direction.
func (s *Service) externalDirection(ctx context.Context, target externalTarget) (directionowner.Direction, bool) {
	d, known, _ := s.directions().Snapshot(ctx, string(target.ID))
	return d, known && d.EndedAt == nil
}

func (h externalDispatch) SendOwner(ctx context.Context, work w.ExternalInboxWork, dest *externalDelivery, route w.ExternalDeliveryRoute, save func() error) error {
	s := h.Service
	if dest.AutoTodo && route == w.ExternalDeliverySupervisorFirst {
		// The proposed to-do does not exist yet. Its direction owns the review.
		dest.Target, dest.AutoTodo = dest.Scope, false
	}
	if dest.AutoTodo {
		if err := s.makeExternalTodo(ctx, work, *dest); err != nil {
			return err
		}
		return s.recordExternalDelivery(ctx, work, *dest, true, false)
	}

	if dest.Tried {
		// After an ambiguous result or a restart, only reconcile this recipient.
		// The durable reservation must not become a write to a different Agent.
		var transcript struct{ Items []proto.Item }
		err := s.call(ctx, dest.Machine, DeviceSessionItems,
			map[string]any{"session_id": dest.Session, "turns": 10, "lazy_images": true}, &transcript)
		seen := err == nil && slices.ContainsFunc(transcript.Items, func(item proto.Item) bool {
			return item.Role == "user" && (item.ClientMsgID == work.Key ||
				strings.Contains(item.Text, "<persona_inbox_event>"+work.Key+"</persona_inbox_event>"))
		})
		return s.recordExternalDelivery(ctx, work, *dest, true, !seen)
	}
	// A refused direct send falls back to a relay under the original binding.
	review := route == w.ExternalDeliverySupervisorFirst && dest.Method != "session"
	s.resolveExternalRecipient(ctx, work.Ref, dest, route)
	var turn string
	if review && dest.Method == "relay" && work.ManualTask == "" && !work.SharedCursor {
		var err error
		turn, err = s.registerExternalReview(ctx, work, *dest)
		if err != nil || turn == "" {
			return err
		}
	}
	if dest.Method == "feed" {
		if review && work.ManualTask == "" && !work.SharedCursor {
			if err := h.Classify(ctx, work, TierAction); err != nil {
				return err
			}
		}
		return s.recordExternalDelivery(ctx, work, *dest, true, false)
	}
	body, err := s.budgetExternalInboxEvent(ctx, dest.Machine, dest.Session, work.Key, "forwarded", work.ExternalInboxEvent)
	if err != nil {
		return err
	}
	if body == firstNonEmpty(work.Payload, work.Summary) {
		delivery := work.ExternalInboxEvent
		delivery.Summary = body
		body = taskapp.ExternalUpdateText(delivery)
	}
	text := prompts.RenderExternalInboxUpdate(prompts.ExternalInboxUpdate{Language: answerLanguage(s.hello(ctx).Locale),
		Event: work.Key, Summary: body, URL: work.URL, Item: string(work.InboxID), ProcessingTurn: turn})
	dest.Tried = true
	if err := save(); err != nil {
		dest.Tried = false
		return err
	}
	if dest.Method == "session" {
		err := s.call(ctx, dest.Machine, DeviceSessionSend, map[string]any{
			"session_id": dest.Session, "text": text, "client_msg_id": work.Key,
		}, nil)
		if err != nil && writeDelivered(err) == "none" {
			// A definite refusal permits a fallback within the same owning task.
			dest.Tried = false
			return h.SendOwner(ctx, work, dest, w.ExternalDeliverySupervisorFirst, save)
		}
		return s.recordExternalDelivery(ctx, work, *dest, true, err != nil && writeDelivered(err) != "yes")
	}
	// The existing durable relay can append to a live supervisor or queue
	// the update for it. It does not start a task in another direction.
	if _, err := s.queueRelayDurable(dest.Session, relayMsg{
		From: string(dest.Target.ID), FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.inbox_notice_source"),
		Tool: noticeTool, Text: text,
		At: work.ReceivedAt, OnceID: "external-inbox-" + work.Key,
	}); err != nil {
		// The queue write may have committed before its answer was lost.
		return err
	}
	s.publish(ctx)
	if c, ok := s.session(ctx, dest.Machine, dest.Session); ok && c.ReadOnlyReason != "stopped" {
		s.drainRelays(dest.Machine, []proto.Session{c})
	}
	return s.recordExternalDelivery(ctx, work, *dest, true, false)
}

func (s *Service) resolveExternalRecipient(ctx context.Context, ref w.ExternalRef, dest *externalDelivery, route w.ExternalDeliveryRoute) {
	if dest.Target.Kind == w.ExternalTargetTodo {
		t, ok := s.todoNow(string(dest.Target.ID))
		parked := t.Supervision != nil && t.Supervision.State == reviewParked
		if ok && taskOpen(t) && taskapp.DirectExternalAgent(ref, route, parked) {
			if r := s.resolveLatestBoundAgent(ctx, t, taskapp.LiveExternalAgent); r.found {
				dest.Method, dest.Machine, dest.Session = "session", r.session.MachineID, r.session.SessionID
				return
			}
		}
	}
	s.resolveExternalSupervisor(ctx, dest)
}

func (s *Service) resolveExternalSupervisor(ctx context.Context, dest *externalDelivery) {
	dest.Method, dest.Machine, dest.Session = "feed", "", ""
	here := s.settings(ctx)
	supervisor := here.Main
	target := dest.Target
	if target.Kind == w.ExternalTargetTodo {
		t, ok := s.todoNow(string(target.ID))
		if !ok || !taskOpen(t) {
			return
		}
		if t.Supervision != nil && t.Supervision.Supervisor != "" {
			id := t.Supervision.Supervisor
			if c, ok := s.session(ctx, s.directionMachine(ctx, here, id), id); ok && c.Assistant {
				supervisor = id
			}
		}
		target.ID = w.ExternalTargetID(t.DirectionID)
		if id, _, found := s.directionForTodo(ctx, t); found {
			target.ID = w.ExternalTargetID(id)
		}
	}
	if target.ID != "" {
		if d, ok := s.externalDirection(ctx, target); ok && d.Outside == nil {
			supervisor = string(target.ID)
		}
	}
	if supervisor != "" {
		dest.Machine, dest.Session = s.directionMachine(ctx, here, supervisor), supervisor
		if dest.Machine != "" {
			dest.Method = "relay"
		}
	}
}

func (s *Service) recordExternalDelivery(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery, owner, uncertain bool) error {
	id := string(dest.Target.ID)
	conversation := id
	if dest.Target.Kind == w.ExternalTargetTodo {
		t, _ := s.todoNow(id)
		conversation = t.Origin
		if conversation == "" || s.isLeaderRef(conversation) {
			conversation = s.settings(ctx).Main
		}
	}
	text := taskapp.ExternalUpdateText(work.ExternalInboxEvent)
	if work.URL != "" {
		text += "\n" + work.URL
	}
	fields := map[string]string{"text": text, "from": routedFromAssistant, "inbox_item": string(work.InboxID)}
	if owner && uncertain {
		fields["text"] = i18n.T(s.lang(ctx), "assistant-tasks.route_in_doubt") + "\n\n" + text
	} else if dest.Method == "session" {
		fields["machine_id"], fields["session_id"] = dest.Machine, dest.Session
	}
	key := namedClientID("external inbox activity\n" + work.Key + "\n" + string(dest.Target.Kind) + "\n" + id)
	_, err := s.appendFeedOnce(ctx, key, conversation, feedRouted, id, fields)
	return err
}

func externalTodoTitle(work w.ExternalInboxWork) string {
	if work.Title != "" {
		return clipRunesTo(work.Title, inboxTodoTitleMax)
	}
	return clipRunesTo(work.Summary, inboxTodoTitleMax)
}

func (s *Service) makeExternalTodo(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery) error {
	id := string(dest.Target.ID)
	if st := s.todoDB(); st != nil {
		if reader, ok := st.(interface {
			GetTodo(context.Context, string) (*db.TodoRow, error)
		}); ok {
			row, err := reader.GetTodo(ctx, id)
			switch {
			case err == nil:
				_, _ = s.applyTodoRow(ctx, id, *row, nil)
				return nil
			case !errors.Is(err, db.ErrTodoNotFound):
				return err
			}
		}
	}
	if _, ok := s.todoNow(id); ok {
		return nil
	}
	d, ok := s.externalDirection(ctx, dest.Scope)
	if !ok {
		return errors.New("the direction for an external to-do is unavailable")
	}
	if title := externalTodoTitle(work); title != "" {
		origin := string(dest.Scope.ID)
		if d.Outside != nil {
			origin = ""
		}
		_, err := s.createTaskTodoAs(ctx, id, title, taskapp.ExternalUpdateText(work.ExternalInboxEvent), origin,
			"", d.Project, string(work.InboxID), "", string(dest.Scope.ID))
		return err
	}
	return nil
}

func (h externalDispatch) OfferTodo(ctx context.Context, work w.ExternalInboxWork) error {
	s := h.Service
	b := &s.inbox
	b.Hold()
	it := b.Held().Items()[string(work.InboxID)]
	if it == nil || !it.Open() || it.Last != work.Cursor || it.ExternalAsked == work.Key && it.ExternalReview == nil || externalTodoTitle(work) == "" {
		b.Release()
		return nil
	}
	if it.ExternalReview != nil && !it.CanClassifyReview(work) {
		b.Release()
		return nil
	}
	if record.CurrentSuggestion(it) != nil {
		b.Release()
		return errors.New("external to-do confirmation is waiting for the current Inbox suggestion")
	}
	w := ledger.BeginWrite(it)
	it.SuggestSeq++
	if it.ExternalReview != nil {
		it.InvalidateExternalReview()
	}
	it.ExternalAsked, it.Tier = work.Key, TierAction
	b.explainExternalAction(it)
	now := time.Now().UTC()
	it.Suggestion = &InboxSuggestion{Version: it.SuggestSeq, Kind: SuggestTodo, Text: externalTodoTitle(work),
		At: now, Note: work.Summary, SourceOf: work.Key}
	b.ChainAdd(it, InboxChainEntry{Kind: ChainHandling, At: now,
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.suggested_todo"), Detail: it.Suggestion.Text})
	b.Settle(w)
	b.Release()
	if s.saveWrites(ctx, []*ledger.Write{w}, "the external to-do confirmation")[it.ID] {
		return errInboxNotPersisted
	}
	return nil
}

func (h externalDispatch) Classify(ctx context.Context, work w.ExternalInboxWork, tier string) error {
	s := h.Service
	b := &s.inbox
	b.Hold()
	it := b.Held().Items()[string(work.InboxID)]
	if work.SharedCursor || it == nil || !it.Open() || it.ExternalRouteOf != work.Cursor || it.Last != work.Cursor ||
		it.ExternalReview == nil && (it.Handled() || it.ExternalAsked == work.Key) || record.CurrentSuggestion(it) != nil {
		b.Release()
		return nil
	}
	w := ledger.BeginWrite(it)
	if it.ExternalReview != nil {
		if !it.CanClassifyReview(work) {
			b.Release()
			return nil
		}
		it.InvalidateExternalReview()
		it.ExternalAsked = ""
	}
	if it.Urgent || it.OwnerOK() {
		tier = TierAction
	}
	it.Tier, it.TriagedAt, it.TriagedBy, it.TriageRev = tier, it.Last, "model", inboxTriageRev
	if tier == TierAction {
		b.explainExternalAction(it)
	}
	b.NoteTierLocked(it)
	b.Settle(w)
	b.Release()
	if s.saveWrites(ctx, []*ledger.Write{w}, "the external Inbox classification")[it.ID] {
		return errInboxNotPersisted
	}
	return nil
}

func (s *Service) renderExternalUpdate(ctx context.Context, work w.ExternalInboxEvent) string {
	return s.renderExternalUpdateBody(ctx, work, taskapp.ExternalUpdateText(work))
}

func (s *Service) renderExternalUpdateBody(ctx context.Context, work w.ExternalInboxEvent, body string) string {
	return prompts.RenderExternalInboxUpdate(prompts.ExternalInboxUpdate{Language: answerLanguage(s.hello(ctx).Locale),
		Event: work.Key, Summary: body, URL: work.URL})
}

func (s *Service) budgetExternalInboxEvent(ctx context.Context, machine, session, key, status string, work w.ExternalInboxEvent) (string, error) {
	return s.budgetSystemEvent(ctx, machine, session, externalInboxSystemEvent(key, status, work))
}

func externalInboxSystemEvent(key, status string, work w.ExternalInboxEvent) systemEvent {
	return systemEvent{
		budget: eventExternalBytes, key: key, title: work.Title, source: string(work.Ref.Provider), status: status,
		link: work.URL, payload: firstNonEmpty(work.Payload, work.Summary),
	}
}

const externalReviewTimeout = 5 * time.Minute

type InboxExternalReview = w.InboxExternalReview

// Reserve the review before the first list update. The worker checks live
// recipients again after triage, before it grants any write access.
func (b *inboxBook) prepareExternalReview(it *InboxItem, routes taskapp.ExternalRoutes, now time.Time) {
	if it.Handled() || record.CurrentSuggestion(it) != nil || it.TriagedAt == it.Last && it.Tier != TierAction && it.Group == nil {
		return
	}
	if p := b.PolicyOfLocked(it); p != nil && (p.Tier == TierNoise || p.Tier == TierFYI) {
		return
	}
	key, at := routes.SupervisorReview(it.CapturedMoves(), it.Last, it.ExternalAsked, now)
	if key != "" {
		if it.Urgent {
			at = now
		}
		b.beginExternalReview(it, key, externalDelivery{}, now).DeadlineAt = at.Add(externalReviewTimeout)
	}
}

func (b *inboxBook) beginExternalReview(it *InboxItem, key string, dest externalDelivery, now time.Time) *InboxExternalReview {
	b.screenExternalInbox(it, now)
	// A completed or revoked request must not be rearmed by an outbox retry.
	it.ExternalAsked = key
	it.ExternalReviewGen = max(it.ExternalReviewGen, 1)
	if it.TriagedAt != it.Last {
		it.TriagedAt, it.TriageRev = it.Last, 0
	}
	r := &InboxExternalReview{SessionRef: w.SessionRef{MachineID: dest.Machine, SessionID: dest.Session},
		EventKey: key, SourceCursor: it.Last, Generation: it.ExternalReviewGen, DeadlineAt: now.Add(externalReviewTimeout)}
	it.ExternalReview = r
	return r
}

// Persist the grant before queuing the relay. A retry cannot extend its deadline.
func (s *Service) registerExternalReview(ctx context.Context, work w.ExternalInboxWork, dest externalDelivery) (string, error) {
	b := &s.inbox
	b.Hold()
	it := b.Held().Items()[string(work.InboxID)]
	if it == nil || !it.Open() || it.Last != work.Cursor || it.ExternalRouteOf != work.Cursor || record.CurrentSuggestion(it) != nil ||
		it.ExternalReview == nil && (it.Handled() || it.ExternalAsked == work.Key) || b.Held().Filing(it.ID) {
		b.Release()
		return "", nil
	}
	now := time.Now().UTC()
	prior := it.ExternalReview
	if r := prior; r != nil {
		if !inboxreconcile.MatchesReview(r, work.Key, it.Last, it.ExternalReviewGen, now) || !it.ReviewPending() {
			b.Release()
			return "", nil
		}
		if r.SessionID != "" {
			b.Release()
			if r.SessionID == dest.Session && r.MachineID == dest.Machine {
				return inboxreconcile.ReviewTurn(r), nil
			}
			return "", nil
		}
	}
	write := ledger.BeginWrite(it)
	r := b.beginExternalReview(it, work.Key, dest, now)
	if prior != nil {
		r.DeadlineAt = prior.DeadlineAt
	}
	b.Settle(write)
	b.Release()
	if s.saveWrites(ctx, []*ledger.Write{write}, "the Inbox supervisor review")[it.ID] {
		return "", errInboxNotPersisted
	}
	return inboxreconcile.ReviewTurn(r), nil
}

func (s *Service) expireExternalReviews(ctx context.Context, now time.Time) error {
	b := &s.inbox
	b.Hold()
	var writes []*ledger.Write
	for _, it := range b.Held().Items() {
		if !it.Open() || it.ExternalReview == nil || now.Before(it.ExternalReview.DeadlineAt) || b.Held().Filing(it.ID) {
			continue
		}
		write := ledger.BeginWrite(it)
		pending := it.ReviewPending() && it.ExternalReview.SourceCursor == it.Last
		it.InvalidateExternalReview()
		if pending {
			it.Tier, it.Reason = TierAction, i18n.T(b.UserLang(), "assistant-inbox_agent.timeout")
			it.NameCommand(b.sourceName(it.Source), it.Reason)
			b.NoteTierLocked(it)
		}
		b.Settle(write)
		writes = append(writes, write)
	}
	b.Release()
	var err error
	for _, w := range writes {
		if s.saveWrites(ctx, []*ledger.Write{w}, "an expired Inbox review")[w.Item().ID] && !w.Superseded() {
			err = errInboxNotPersisted
		}
	}
	return err
}

// Recheck after any policy or task lookup that released the book lock.
func authorizeExternalReview(ctx context.Context, it *InboxItem, session string, in suggestIn, now time.Time) error {
	if !it.Open() || it.ExternalRouteOf != it.Last || !it.ReviewPending() ||
		!inboxreconcile.MatchesReview(it.ExternalReview, it.ExternalAsked, it.Last, it.ExternalReviewGen, now) {
		return errStaleInboxTurn
	}
	if err := inboxreconcile.CheckReviewDecision(it.ExternalReview, toolCallerMachine(ctx), session, in.ProcessingTurn, in.Kind == SuggestConclusion && !in.Handback,
		in.Summary, in.Recap, in.Note, it.Urgent, it.OwnerOK(), in.Outcome == "done" || it.Kind == "dm" || record.ItemOffers(it).CanReply == w.InboxOfferedTrue); err != nil {
		return errSuggestion{err.Error()}
	}
	return nil
}
