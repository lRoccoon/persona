package assistant

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/externalsources"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Thin wiring from the conversations, scheduling and notification flows to the watch wake state owned by the source
// desk. The state, liveness and subscription decisions live in inbox/source; these only keep the book out of those
// files.
func (s *Service) noteExternalWatchWake(machine, session string, watchID w.ExternalWatchID, at, triggeredAt time.Time) (undo func()) {
	return s.inbox.sources.NoteWatchWake(machine, session, watchID, at, triggeredAt)
}

func (s *Service) clearExternalWatchWake(session string) {
	s.inbox.sources.ClearWatchWake(session)
}

func (s *Service) activeExternalWatchWake(machine, session string, now time.Time) (w.ExternalWatchID, bool) {
	mark, ok := s.inbox.sources.ActiveWatchWake(machine, session, now)
	return mark.WatchID(), ok
}

func (s *Service) ownerSubscribedExternalWatch(ctx context.Context, machine, session string, now time.Time) bool {
	store, ok := s.store().(externalWatchStore)
	return ok && s.inbox.sources.OwnerSubscribedWatch(ctx, store, machine, session, now)
}

func (s *Service) deliverExternalWatches(ctx context.Context, store externalInboxStore, now time.Time, work w.ExternalInboxWork, watches []w.ExternalWatch) error {
	var failures []error
	for _, watch := range watches {
		if externalsources.WatchInCooldown(watch, now) {
			continue
		}
		if ok, err := s.schedule().CheckExternalWatchWithReceipt(ctx, watch, work.Key, store.HasExternalWatchHit); err != nil || !ok {
			failures = append(failures, err)
			continue
		}
		claimedWatch, claimed, err := store.ClaimExternalWatchHit(ctx, watch.ID, work.Key, now)
		if err != nil || !claimed {
			failures = append(failures, err)
			continue
		}
		s.broadcastWatchesChanged(ctx)
		s.externalSources().AcknowledgeWatchMatch(ctx, claimedWatch, work, now)
		var deliverErr error
		switch claimedWatch.OnMatch {
		case w.ExternalWatchActionNotify:
			deliverErr = s.deliverExternalWatchNotify(ctx, claimedWatch, work, now)
		case w.ExternalWatchActionWake:
			deliverErr = s.deliverExternalWatchWake(ctx, claimedWatch, work, now)
		}
		if deliverErr != nil {
			failures = append(failures, deliverErr)
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			releaseErr := store.ReleaseExternalWatchHit(releaseCtx, claimedWatch.ID, work.Key, now)
			if releaseErr == nil {
				s.broadcastWatchesChanged(releaseCtx)
			}
			cancel()
			if releaseErr != nil {
				failures = append(failures, releaseErr)
			}
		}
	}
	return errors.Join(failures...)
}

func (s *Service) deliverExternalWatchNotify(ctx context.Context, watch w.ExternalWatch, work w.ExternalInboxWork, now time.Time) error {
	l := s.lang(ctx)
	source := inboxview.WatchSourceLabel(l, work.Ref)
	sender := inboxview.WatchSender(work.Senders)
	title := inboxview.WatchNotifyTitle(watch.Title, work.Title, source, notifylog.MaxTitleRunes)
	body := inboxview.WatchNotifyBody(l, sender, work.Title, work.Summary, work.URL, notifylog.MaxBodyRunes)

	machineID := string(watch.MachineID)
	sessionID := string(watch.SessionID)
	if watch.Space != "" && s.exitPolicy(ctx, title+"\n"+body, sessionID, watch.Space).Redacts() {
		title, body = s.redactedNotice(ctx, l, watch.Space)
	}

	notifID := "ntf_watch_" + namedClientID(string(watch.ID) + "\n" + work.Key)[:16]
	notif := Notification{
		ID:         notifID,
		Subtitle:   source,
		Title:      title,
		Body:       body,
		DeviceID:   machineID,
		SessionID:  sessionID,
		Level:      w.LevelP0,
		GateClass:  w.PushGateSubscribed,
		RelatedKey: "external-watch:" + string(watch.ID) + ":" + work.Key,
		Track:      watch.Space,
	}
	res, err := s.pushResult(withCard(ctx, cardExternalWatch), notif)
	if err != nil {
		return err
	}
	s.recordNotification(ctx, notificationEntry{
		id:         notifID,
		kind:       w.NotificationKindNotifyUser,
		source:     cardExternalWatch,
		title:      title,
		body:       body,
		at:         now,
		machineID:  machineID,
		sessionID:  sessionID,
		space:      watch.Space,
		held:       res.Held,
		heldReason: res.Reason,
	})
	return nil
}

func (s *Service) deliverExternalWatchWake(ctx context.Context, watch w.ExternalWatch, work w.ExternalInboxWork, now time.Time) error {
	message, msgSource := inboxview.WatchWakeMessage(s.lang(ctx), answerLanguage(s.hello(ctx).Locale), watch, work)
	machine, session, explicit := externalsources.WatchWakeTarget(watch, s.settings(ctx).MachineID)
	key := namedClientID("external watch wake\n" + string(watch.ID) + "\n" + work.Key)
	if !watch.NewConversation && session != "" {
		summary, err := s.budgetExternalInboxEvent(ctx, machine, session, key, "watch matched", work.ExternalInboxEvent)
		if err != nil {
			return err
		}
		delivery := message
		delivery.Summary = summary
		rendered := prompts.MessageSourceText(prompts.RenderExternalWatchWake(delivery), msgSource)
		sess, ok := s.session(ctx, machine, session)
		coding := explicit && ok && !sess.Assistant
		method, params := externalsources.WatchWakeSendParams(session, rendered, key, coding)
		undoWake, err := func() { s.clearExternalWatchWake(session) }, safetyrefusal.ErrWaits
		if coding || !s.refusalStops(ctx, machine, session) {
			if !coding {
				undoWake = s.noteExternalWatchWake(machine, session, watch.ID, now, watch.LastTriggeredAt)
			}
			err = s.call(safetyrefusal.Automatic(ctx), machine, method, params, nil)
		}
		handled, queue, clear, logMsg, outErr := externalsources.ClassifyWatchWakeError(watch.ID, session, explicit, coding, sendUnknown(err), err)
		if clear {
			undoWake()
		}
		if logMsg != "" {
			s.logf("%s", logMsg)
		}
		if queue {
			if s.queueRelay(session, relayMsg{From: string(watch.ID), FromTitle: firstNonEmpty(watch.Title, work.Title), Tool: noticeTool, Text: prompts.RenderExternalWatchWake(delivery),
				At: now.UTC(), ContentTaint: &proto.ContentTaint{SourceClass: proto.TaintSourceInbox}}) == 0 {
				return errors.New("the watch's message could not be queued")
			}
			s.publish(ctx)
		}
		if handled {
			return outErr
		}
	}
	sess, err := s.startSystemEvent(ctx, machine, externalInboxSystemEvent(key, "watch matched", work.ExternalInboxEvent),
		func(machine, body string) (proto.Session, error) {
			delivery := message
			delivery.Summary = body
			return s.startConversation(ctx, startParams{
				Text:      prompts.RenderExternalWatchWake(delivery),
				Source:    msgSource,
				Origin:    conversationhistory.OriginTask,
				OriginRef: string(watch.ID),
				MachineID: machine,
				Space:     watch.Space,
				Visitor:   watch.CreatorVisitor,
				DMVisitor: watch.CreatorDMVisitor,
			})
		})
	if sess.SessionID != "" {
		s.noteExternalWatchWake(cmp.Or(sess.MachineID, machine), sess.SessionID, watch.ID, now, watch.LastTriggeredAt)
	}
	if err != nil {
		if sess.SessionID != "" || startResultUnknown(err) || sendUnknown(err) {
			// Ambiguous start after the hit was durably claimed: the node may already have created
			// the conversation, so keep the hit claimed rather than risking a duplicate wake.
			s.logf("inbox: external watch %s new conversation start uncertain: %v", watch.ID, err)
			return nil
		}
		return err
	}
	if sess.SessionID != "" {
		if label := firstNonEmpty(watch.Title, work.Title); label != "" {
			s.titleFixed(sess.MachineID, sess.SessionID, now, titleTask, label)
		}
	}
	return nil
}
