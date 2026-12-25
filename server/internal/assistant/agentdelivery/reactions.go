package agentdelivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type reactionStore interface {
	Reactions(context.Context, string, string, string, []string) (db.ReactionPage, error)
	WriteReaction(context.Context, string, string, db.ReactionWrite) (db.ReactionResult, error)
	ClaimReaction(context.Context, string, string, string, bool) (db.ReactionLease, error)
	StartReaction(context.Context, db.ReactionLease, string, string, string) error
	PromoteReaction(context.Context, string, string) error
	ConfirmReaction(context.Context, string, string, string, string) error
	ReactionCarry(context.Context, string, string, string) (string, error)
	ExpireReactionReceipts(context.Context) error
	ReactionNotSent(context.Context, string, string, string, string) error
	ReactionInvalidations(context.Context) ([]db.ReactionInvalidation, error)
	UnconfirmedReactions(context.Context) ([]db.ReactionTurn, error)
}

type reactionService struct {
	Store     func() any
	Session   func(context.Context, string, string) (proto.Session, bool)
	Eligible  func(context.Context, string, string) bool
	Broadcast func(context.Context, string, string, string, int64)
	Silent    func(context.Context, string, string)
	Call      func(context.Context, string, string, any, any) error
	Prepare   func(context.Context, string, string, map[string]any) error
	Log       func(string, ...any)
	NotSent   func(error) bool
}
type Reactions = reactionService

func (a reactionService) store() reactionStore {
	st, _ := a.Store().(reactionStore)
	return st
}

func (a reactionService) eligible(ctx context.Context, m, s string) (proto.Session, bool) {
	if m == "" || s == "" {
		return proto.Session{}, false
	}
	row, ok := a.Session(ctx, m, s)
	if !ok || !row.Assistant || row.PaneID != "" {
		return proto.Session{}, false
	}
	if a.Eligible != nil && !a.Eligible(ctx, m, s) {
		return proto.Session{}, false
	}
	return row, true
}

func (a reactionService) writable(ctx context.Context, m, s string, idle bool) bool {
	row, ok := a.eligible(ctx, m, s)
	return ok && !row.Archived && row.ReadOnlyReason == "" &&
		(!idle || (row.State == proto.StateIdle || row.State == proto.StateUnread) && row.PendingInteractions == 0)
}

func decodeReaction(body io.Reader, v any) error {
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(v) != nil || decoder.Decode(new(any)) != io.EOF {
		return db.ErrInvalidReaction
	}
	return nil
}

func (a reactionService) Routes(bind func(string, http.HandlerFunc)) {
	for _, pattern := range assistantwire.ReactionRoutes {
		bind(pattern, a.serve)
	}
}

func (a reactionService) serve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m, s := r.PathValue("mid"), r.PathValue("sid")
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	own := r.Header.Get(assistantwire.RoleHeader) != "" && requestrole.OwnFullDevice(r)
	if !read && !own {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	st := a.store()
	if st == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var err error
	if read {
		row, ok := a.eligible(ctx, m, s)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		var ids []string
		if q.Has("item_ids") {
			ids = strings.Split(q.Get("item_ids"), ",")
		}
		var page db.ReactionPage
		page, err = st.Reactions(ctx, m, s, q.Get("cursor"), ids)
		if err == nil {
			page.CanWrite = own && !row.Archived && row.ReadOnlyReason == ""
			apierr.WriteJSON(w, page)
			return
		}
	} else {
		if !a.writable(ctx, m, s, false) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		in := db.ReactionWrite{Remove: r.Method == http.MethodDelete}
		err = decodeReaction(http.MaxBytesReader(w, r.Body, 8192), &in.ReactionChange)
		if err == nil {
			var out db.ReactionResult
			out, err = a.write(ctx, st, m, s, in)
			if err == nil {
				apierr.WriteJSON(w, out)
				return
			}
		}
	}
	switch {
	case errors.Is(err, db.ErrInvalidReaction):
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_reaction", err)
	case errors.Is(err, db.ErrStaleSnapshot), errors.Is(err, db.ErrReactionConflict):
		apierr.WriteCode(w, http.StatusConflict, err.Error(), err)
	case errors.Is(err, db.ErrConversationDeleted):
		w.WriteHeader(http.StatusGone)
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

func (a reactionService) write(ctx context.Context, st reactionStore, m, s string, w db.ReactionWrite) (db.ReactionResult, error) {
	out, err := st.WriteReaction(ctx, m, s, w)
	if err == nil && out.Changed && !out.Replayed {
		a.Broadcast(ctx, m, s, out.History, out.Revision)
	}
	if err == nil && out.Disposition == "silent" {
		a.Silent(ctx, m, s)
	}
	return out, err
}

func (a reactionService) Tool(ctx context.Context, m, s string, raw json.RawMessage) (any, error) {
	var args struct {
		db.ReactionChange
		Silent     bool   `json:"silent"`
		Remove     bool   `json:"remove"`
		ReactionID string `json:"reaction_id"`
	}
	if err := decodeReaction(bytes.NewReader(raw), &args); err != nil {
		return nil, err
	}
	st := a.store()
	if st == nil || !a.writable(ctx, m, s, false) {
		return nil, db.ErrInvalidReaction
	}
	w := db.ReactionWrite{ReactionChange: args.ReactionChange, Assistant: true, Silent: args.Silent, Remove: args.Remove, ReactionID: args.ReactionID}
	if w.Silent && w.ReactionID != "" {
		items, err := a.live(ctx, m, s)
		if err != nil {
			return nil, err
		}
		w.VerifiedTurn = verifiedReaction(items, w.ReactionID)
	}
	return a.write(ctx, st, m, s, w)
}

func verifiedReaction(items []proto.Item, id string) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind == proto.KindToolUse {
			name, _ := transcript.PersonaToolCall(it)
			switch name {
			case "ask_user", "notify_user", "ask_escalate", "phone_notify", "approval_request":
				return false
			}
		}
		if it.Role == "user" && it.Kind != proto.KindToolResult {
			return id != "" && transcript.ReactionWakeID(it) == id && !transcript.HasOwnerAlertAttempt(items[i:])
		}
	}
	return false
}
