package assistant

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalwatch"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type externalWatchStore interface {
	CreateExternalWatch(context.Context, w.ExternalWatchID, w.ExternalWatchInput, time.Time) (w.ExternalWatch, error)
	ExternalWatch(context.Context, w.ExternalWatchID) (w.ExternalWatch, bool, error)
	ListExternalWatches(context.Context, string, w.ExternalWatchStatus) ([]w.ExternalWatch, error)
	ListAllExternalWatches(context.Context, w.ExternalWatchStatus) ([]w.ExternalWatch, error)
	SetExternalWatchStatus(context.Context, w.ExternalWatchID, w.ExternalWatchStatus, time.Time) (w.ExternalWatch, error)
	DeleteExternalWatch(context.Context, w.ExternalWatchID) error
}

type externalWatchWakeMark struct {
	machine     string
	watchID     w.ExternalWatchID
	at          time.Time
	triggeredAt time.Time
}

func (s *Service) noteExternalWatchWake(machine, session string, watchID w.ExternalWatchID, at, triggeredAt time.Time) {
	if session == "" || watchID == "" {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if triggeredAt.IsZero() {
		triggeredAt = at
	}
	s.inbox.watchWakes.Store(session, externalWatchWakeMark{
		machine:     machine,
		watchID:     watchID,
		at:          at.UTC(),
		triggeredAt: triggeredAt.UTC(),
	})
}

func (s *Service) clearExternalWatchWake(session string) {
	if session == "" {
		return
	}
	s.inbox.watchWakes.Delete(session)
}

func (s *Service) activeExternalWatchWake(machine, session string, now time.Time) (externalWatchWakeMark, bool) {
	if session == "" {
		return externalWatchWakeMark{}, false
	}
	raw, ok := s.inbox.watchWakes.Load(session)
	if !ok {
		return externalWatchWakeMark{}, false
	}
	mark := raw.(externalWatchWakeMark)
	if !externalwatch.WakeLive(mark.machine, mark.watchID, mark.at, machine, now, reportLead, schedule.RunWatchTimeout) {
		return externalWatchWakeMark{}, false
	}
	return mark, true
}

// ownerSubscribedExternalWatch reports whether (machine, session) is currently executing an
// owner-created external watch wake. An OriginTask alone is only historical provenance: the watch
// must be an active standing rule or the exact completed one-shot occurrence with a live wake.
func (s *Service) ownerSubscribedExternalWatch(ctx context.Context, machine, session string, now time.Time) bool {
	if session == "" {
		return false
	}
	store, ok := s.store().(externalWatchStore)
	if !ok {
		return false
	}
	mark, ok := s.activeExternalWatchWake(machine, session, now)
	if !ok {
		return false
	}
	watch, exists, err := store.ExternalWatch(ctx, mark.watchID)
	return err == nil && externalwatch.OwnerSubscribed(watch, exists, mark.watchID, mark.triggeredAt)
}

func (s *Service) deliverExternalWatches(ctx context.Context, store externalInboxStore, now time.Time, work w.ExternalInboxWork, watches []w.ExternalWatch) error {
	var failures []error
	for _, watch := range watches {
		claimedWatch, claimed, err := store.ClaimExternalWatchHit(ctx, watch.ID, work.Key, now)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !claimed {
			continue
		}
		s.broadcastWatchesChanged(ctx)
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
	source := externalWatchSourceLabel(l, work.Ref)
	sender := externalWatchSender(work.Senders)
	title := externalWatchNotifyTitle(watch.Title, work.Title, source)
	body := externalWatchNotifyBody(l, sender, work.Title, work.Summary, work.URL)

	machineID := string(watch.MachineID)
	sessionID := string(watch.SessionID)
	if watch.Space != "" && s.exitPolicy(ctx, title+"\n"+body, sessionID, watch.Space).Redact {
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
	triggeredAt := watch.LastTriggeredAt
	if triggeredAt.IsZero() {
		triggeredAt = now
	}
	l := s.lang(ctx)
	source := externalWatchSourceLabel(l, work.Ref)
	sender := externalWatchSender(work.Senders)
	message := prompts.ExternalWatchWake{
		Language:    answerLanguage(s.hello(ctx).Locale),
		Event:       work.Key,
		WatchTitle:  watch.Title,
		Instruction: watch.Instruction,
		Source:      source,
		Sender:      sender,
		Title:       work.Title,
		Summary:     work.Summary,
		URL:         work.URL,
	}
	msgSource := &proto.MessageSource{
		Kind:  proto.SourceFollowup,
		Title: firstNonEmpty(watch.Title, work.Title, source),
	}
	machine := string(watch.MachineID)
	if machine == "" {
		machine = s.settings(ctx).MachineID
	}
	key := namedClientID("external watch wake\n" + string(watch.ID) + "\n" + work.Key)
	if !watch.NewConversation && watch.SessionID != "" {
		summary, err := s.budgetExternalInboxEvent(ctx, machine, string(watch.SessionID), key, "watch matched", work.ExternalInboxEvent)
		if err != nil {
			return err
		}
		delivery := message
		delivery.Summary = summary
		params := map[string]any{
			"session_id":    string(watch.SessionID),
			"text":          prompts.MessageSourceText(prompts.RenderExternalWatchWake(delivery), msgSource),
			"resume_only":   true,
			"client_msg_id": key,
		}
		s.noteExternalWatchWake(machine, string(watch.SessionID), watch.ID, now, triggeredAt)
		err = s.call(ctx, machine, DeviceAssistantSend, params, nil)
		if err == nil {
			return nil
		}
		if !schedule.TaskSourceDefinitelyUnsent(err, string(watch.SessionID)) {
			// Ambiguous delivery after the hit was durably claimed: do not risk opening a duplicate conversation.
			s.logf("inbox: external watch %s wake into %s uncertain: %v", watch.ID, short(string(watch.SessionID)), err)
			return nil
		}
		s.clearExternalWatchWake(string(watch.SessionID))
		s.logf("inbox: external watch %s originating chat %s unavailable (%v); opening a new conversation", watch.ID, short(string(watch.SessionID)), err)
	}
	sess, err := s.startSystemEvent(ctx, machine, externalInboxSystemEvent(key, "watch matched", work.ExternalInboxEvent),
		func(machine, body string) (proto.Session, error) {
			delivery := message
			delivery.Summary = body
			return s.startConversation(ctx, startParams{
				Text:      prompts.RenderExternalWatchWake(delivery),
				Source:    msgSource,
				Origin:    OriginTask,
				OriginRef: string(watch.ID),
				MachineID: machine,
				Space:     watch.Space,
			})
		})
	if sess.SessionID != "" {
		s.noteExternalWatchWake(cmp.Or(sess.MachineID, machine), sess.SessionID, watch.ID, now, triggeredAt)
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

func externalWatchSourceLabel(l i18n.Lang, ref w.ExternalRef) string {
	return inboxview.WatchSourceLabel(l, ref)
}

func externalWatchSender(senders []string) string { return inboxview.WatchSender(senders) }

func externalWatchNotifyTitle(watchTitle, eventTitle, fallback string) string {
	return inboxview.WatchNotifyTitle(watchTitle, eventTitle, fallback, maxNotificationTitleRunes)
}

func externalWatchNotifyBody(l i18n.Lang, sender, title, summary, link string) string {
	return inboxview.WatchNotifyBody(l, sender, title, summary, link, maxNotificationBodyRunes)
}
