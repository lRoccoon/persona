package assistant

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type queuedInboxHandoff = assistantwire.QueuedHandoff

func (s *Service) queueInboxHandoff(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return
	}
	var in struct {
		queuedInboxHandoff
		ClientID string `json:"client_id"`
	}
	if !inboxcontext.DecodeHandoffBody(w, r, &in) || apierr.ImagesOverLimit(w, proto.HubImageLimits.For(""), len(in.Images)) {
		return
	}
	in.Item, in.Text = r.PathValue("id"), strings.TrimSpace(in.Text)
	if (in.Text == "" && len(in.Images) == 0) || in.Session != nil && (in.Main || in.Session.MachineID == "" || in.Session.SessionID == "") {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("http-status.bad_request"))
		return
	}
	if err := s.inboxReady(r.Context()); err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, err)
		return
	}
	if generation, ok := s.inbox.ReviewGeneration(in.Item); ok {
		in.ReviewGeneration = &generation
	}
	if !s.admitInteractiveTurn(w, r, in.ClientID, interactiveTurnInput{Handoff: &in.queuedInboxHandoff}) {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
	}
}

func (s *Service) validateQueuedHandoff(ctx context.Context, in queuedInboxHandoff) error {
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	it, ok := s.inbox.Live(in.Item)
	if !ok {
		return ledger.ErrNoItem
	}
	if !in.Main {
		allowed, err := s.inboxVisibilityModelAllowed(ctx, it)
		if err != nil {
			return err
		}
		if !allowed {
			return record.ErrCannotReply
		}
	}
	return handoffErr(s.inbox.QueuedHandoffRefusal(it, in.Session, in.ReviewGeneration, in.Version))
}

func (s *Service) deliverQueuedInboxHandoff(ctx context.Context, in queuedInboxHandoff, id string, device wireids.DeviceID) (interactiveTurnResult, error) {
	began := time.Now()
	err := s.validateQueuedHandoff(ctx, in)
	s.interactiveTurnTiming("load_item", "", began, err)
	if err != nil {
		return interactiveTurnResult{}, err
	}
	if in.Main {
		ctx = context.WithValue(ctx, appStartTimingKey{}, true)
		_, target, err := s.handOff(ctx, in.Item, handoffReq{Text: in.Text, Images: in.Images, ClientID: id, version: in.Version, reviewGeneration: in.ReviewGeneration})
		return interactiveTurnResult{Session: &proto.Session{MachineID: target.MachineID, SessionID: target.SessionID}}, err
	}
	if in.Session == nil {
		started, err := s.launchAppConversation(ctx, appConversationStart{Start: StartParams{Text: in.Text, Images: in.Images, Origin: OriginUser, ClientMsgID: id}, Device: device})
		return interactiveTurnResult{Session: &started.Session, LauncherNote: started.LauncherNote}, err
	}
	to := *in.Session
	sess, ok := s.session(ctx, to.MachineID, to.SessionID)
	if !ok {
		return interactiveTurnResult{}, badRequest(i18n.Err("http-status.not_found"))
	}
	sess, err = s.handoffView(ctx, s.settings(ctx)).Destination(ctx, to, sess, s.decoratedSession, s.isAssistantRow)
	if err != nil {
		return interactiveTurnResult{}, badRequest(err)
	}
	if limit := proto.HubImageLimits.For(sess.Agent).PerMessage; len(in.Images) > limit {
		return interactiveTurnResult{}, badRequest(i18n.Err("apierr-images.over_limit", i18n.Args{"n": len(in.Images), "max": limit}))
	}
	ctx = context.WithValue(ctx, appStartTimingKey{}, true)
	err = s.sendHandoffTo(ctx, to, in.Text, id, in.Images...)
	return interactiveTurnResult{Session: &sess}, err
}

func (s *Service) completeQueuedInboxHandoff(ctx context.Context, in queuedInboxHandoff, id string, sess *proto.Session) error {
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	to := SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}
	_, _, err := s.recordHandoff(ctx, in.Item, handoffReq{Session: &to, ClientID: id, Kind: "conversation", Title: firstNonEmpty(sess.Title, in.Title), durable: true, markDone: in.MarkDone, targetSess: sess, reviewGeneration: in.ReviewGeneration})
	if errors.Is(err, ledger.ErrNoItem) {
		return nil // the user may have removed the source while the turn was going in
	}
	if err != nil {
		return err
	}
	if in.MarkDone && in.Version != "" {
		filed := s.setInboxBulk(ctx, bulkDone, []inboxBulkTarget{{ID: in.Item, Version: in.Version}}, nil, time.Time{}, time.Now())
		if len(filed.Failed) > 0 {
			return errInboxNotPersisted
		}
	}
	return nil
}
