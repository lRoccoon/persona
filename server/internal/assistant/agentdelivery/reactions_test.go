package agentdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type reactionFake struct {
	reactionStore
	lease                                         db.ReactionLease
	writes, claims, starts, confirmed, promotions int
	sent                                          db.ReactionTurn
}

func (f *reactionFake) WriteReaction(_ context.Context, _, _ string, w db.ReactionWrite) (db.ReactionResult, error) {
	f.writes++
	if w.OpID == "conflict" {
		return db.ReactionResult{}, db.ErrReactionConflict
	}
	if w.Assistant && w.VerifiedTurn {
		return db.ReactionResult{Disposition: "silent", ReactionID: w.ReactionID}, nil
	}
	return db.ReactionResult{Changed: true, Replayed: w.OpID == "replay"}, nil
}
func (f *reactionFake) ClaimReaction(context.Context, string, string, string, bool) (db.ReactionLease, error) {
	f.claims++
	l := f.lease
	f.lease = db.ReactionLease{}
	return l, nil
}
func (f *reactionFake) StartReaction(_ context.Context, l db.ReactionLease, once, body, owner string) error {
	f.sent = db.ReactionTurn{OnceID: once, Machine: l.Machine, Session: l.Session, OwnerInput: owner, Body: body}
	f.starts++
	return nil
}
func (f *reactionFake) PromoteReaction(context.Context, string, string) error {
	f.promotions++
	return nil
}
func (f *reactionFake) ConfirmReaction(context.Context, string, string, string, string) error {
	f.confirmed++
	return nil
}
func (f *reactionFake) ReactionCarry(_ context.Context, _, _, id string) (string, error) {
	if f.sent.OwnerInput == id {
		return f.sent.Body, nil
	}
	return "", nil
}
func (f *reactionFake) Reactions(context.Context, string, string, string, []string) (db.ReactionPage, error) {
	return db.ReactionPage{History: "h1", Revision: 1}, nil
}
func (f *reactionFake) ReactionNotSent(_ context.Context, _, _, _, _ string) error {
	f.sent = db.ReactionTurn{}
	return nil
}
func (f *reactionFake) UnconfirmedReactions(context.Context) ([]db.ReactionTurn, error) {
	return []db.ReactionTurn{f.sent}, nil
}

func reactionHost(f *reactionFake) reactionService {
	f.lease = db.ReactionLease{Machine: "m", Session: "s", Token: "token", Key: "ok", Revision: 1}
	return reactionService{
		Store: func() any { return f },
		Session: func(_ context.Context, _, s string) (proto.Session, bool) {
			return proto.Session{Assistant: s == "s", State: proto.StateIdle}, true
		},
		Prepare: func(context.Context, string, string, map[string]any) error { return nil },
	}
}

func TestReactionManagerOriginAndBroadcast(t *testing.T) {
	f := new(reactionFake)
	a := reactionHost(f)
	var events int
	a.Broadcast = func(context.Context, string, string, string, int64) { events++ }
	mux := http.NewServeMux()
	a.Routes(func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) })
	for _, c := range []struct {
		role, id, extension, sid, body string
		status                         int
	}{
		{"", "phone", "", "s", "{}", 403}, {"full", "", "", "s", "{}", 403}, {"full", "phone", "plugin", "s", "{}", 403},
		{"full", "phone", "", "agent", "{}", 404}, {"full", "phone", "", "s", `{"actor":"owner"}`, 400},
		{"full", "phone", "", "s", `{} {}`, 400}, {"full", "phone", "", "s", `{"op_id":"conflict"}`, 409},
		{"full", "phone", "", "s", `{"op_id":"replay"}`, 200}, {"full", "phone", "", "s", `{"op_id":"fresh"}`, 200},
	} {
		r := httptest.NewRequest("PUT", "/api/v1/sessions/m/"+c.sid+"/reactions", strings.NewReader(c.body))
		r.Header.Set(assistantwire.RoleHeader, c.role)
		r.Header.Set(assistantwire.DeviceIDHeader, c.id)
		r.Header.Set(assistantwire.ExtensionHeader, c.extension)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != c.status {
			t.Errorf("%+v: got %d", c, w.Code)
		}
	}
	if _, err := a.Tool(t.Context(), "m", "s", json.RawMessage(`{"session_id":"other"}`)); err == nil {
		t.Fatal("retargeted tool")
	}
	if events != 1 || f.writes != 3 {
		t.Fatal(events, f.writes)
	}
}

func TestReactionOnlyRealOwnerInputCarries(t *testing.T) {
	t.Setenv("PERSONA_REACTION_WAKE_MODE", "context_only")
	f := new(reactionFake)
	a := reactionHost(f)
	for i, c := range []struct {
		name                                                            string
		owner, human, own, marked, hasContent, reply, channel, verbatim bool
		imageOnly, publicTurn, noNewCarry, wantPromote, wantCarry       bool
		text                                                            string
	}{
		{"non_owner", false, true, true, false, true, false, false, false, false, false, false, false, false, "question"},
		{"manager_non_human", true, false, true, false, true, false, false, false, false, false, false, false, false, "question"},
		{"marked_share", true, true, true, true, true, false, false, false, false, false, false, false, false, "question"},
		{"quoted_not_own", true, true, false, false, true, false, false, false, false, false, false, true, false, "question"},
		{"verbatim_text", true, true, true, false, true, false, false, true, false, false, false, true, false, "question"},
		{"reply_input", true, false, true, false, true, true, false, false, false, false, false, true, false, "question"},
		{"channel_owner", true, false, true, false, true, false, true, false, false, false, false, true, false, "question"},
		{"empty_owner_input", true, true, true, false, false, false, false, false, false, false, false, true, false, "question"},
		{"slash_command", true, true, true, false, true, false, false, false, false, false, false, true, false, "  /compact"},
		{"public_turn", true, true, true, false, true, false, false, false, false, true, false, true, false, "public announcement"},
		{"no_new_carry", true, true, true, false, true, false, false, false, false, false, true, true, false, "retry without prior carry"},
		{"image_only_owner", true, true, true, false, true, false, false, false, true, false, false, true, true, ""},
		{"plain_owner_text", true, true, true, false, true, false, false, false, false, false, false, true, true, "question"},
	} {
		t.Run(c.name, func(t *testing.T) {
			beforePromotions, beforeClaims, beforeStarts := f.promotions, f.claims, f.starts
			f.lease = db.ReactionLease{Machine: "m", Session: "s", Token: "tok", Key: "ok", Revision: int64(i + 1)}
			params := map[string]any{"client_msg_id": c.name}
			if c.imageOnly {
				params["images"] = []proto.Image{{Mime: "image/png"}}
			} else {
				params["text"] = c.text
			}
			if c.publicTurn {
				params["public"] = true
			}
			p := assistantwire.SendParams{
				MachineID: "m", SessionID: "s",
				Human: c.human, ReplyInput: c.reply, ChannelOwner: c.channel, VerbatimText: c.verbatim,
			}
			ctx := t.Context()
			if c.noNewCarry {
				ctx = WithNoNewReactionCarry(ctx)
			}
			a.Carry(ctx, p, c.owner, c.own, c.marked, c.hasContent, params)
			if got := f.promotions > beforePromotions; got != c.wantPromote {
				t.Fatalf("promote = %t, want %t", got, c.wantPromote)
			}
			text, _ := params["text"].(string)
			carried := strings.Contains(text, `<persona-context kind="reaction">`)
			if carried != c.wantCarry {
				t.Fatalf("carried = %t, want %t (params=%+v)", carried, c.wantCarry, params)
			}
			if (f.claims > beforeClaims) != c.wantCarry || (f.starts > beforeStarts) != c.wantCarry {
				t.Fatalf("claims/starts mismatch: %+v", f)
			}
			if !c.wantCarry && !c.imageOnly && text != c.text {
				t.Fatalf("text mutated when carry skipped: got %q, want %q", text, c.text)
			}
			if c.imageOnly && strings.HasSuffix(text, "\n") {
				t.Fatalf("image-only carry left trailing newline: %q", text)
			}
		})
	}
	// WithNoNewReactionCarry still reuses an existing carry for the same client_msg_id.
	t.Run("no_new_carry_reuses_existing", func(t *testing.T) {
		beforeClaims := f.claims
		f.sent = db.ReactionTurn{OwnerInput: "reuse-id", Body: `<persona-context kind="reaction">reused</persona-context>`}
		params := map[string]any{"client_msg_id": "reuse-id", "text": "hello"}
		a.Carry(WithNoNewReactionCarry(t.Context()), assistantwire.SendParams{MachineID: "m", SessionID: "s", Human: true}, true, true, false, true, params)
		if f.claims != beforeClaims {
			t.Fatalf("unexpected new claim on existing carry")
		}
		if got, _ := params["text"].(string); got != `<persona-context kind="reaction">reused</persona-context>`+"\nhello" {
			t.Fatalf("text = %q", got)
		}
	})
}

func TestReactionEligibilityGatesReadWriteCarryAndWake(t *testing.T) {
	t.Setenv("PERSONA_REACTION_WAKE_MODE", "context_only")
	f := new(reactionFake)
	var session proto.Session
	var eligible bool
	var sent int
	a := reactionService{
		Store:    func() any { return f },
		Session:  func(context.Context, string, string) (proto.Session, bool) { return session, true },
		Eligible: func(context.Context, string, string) bool { return eligible },
		Prepare:  func(context.Context, string, string, map[string]any) error { return nil },
		Call: func(context.Context, string, string, any, any) error {
			sent++
			return nil
		},
	}
	mux := http.NewServeMux()
	a.Routes(func(pattern string, handler http.HandlerFunc) { mux.HandleFunc(pattern, handler) })
	req := func(method, role string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/sessions/m/s/reactions", strings.NewReader(`{"op_id":"op1"}`))
		r.Header.Set(assistantwire.RoleHeader, role)
		r.Header.Set(assistantwire.DeviceIDHeader, "phone")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	// Ineligible assistant conversation (e.g. guest, aside, background, inbox, router): blocked everywhere.
	session = proto.Session{Assistant: true, State: proto.StateIdle}
	eligible = false
	if code := req("GET", "full").Code; code != http.StatusNotFound {
		t.Fatalf("ineligible GET = %d, want 404", code)
	}
	if code := req("PUT", "full").Code; code != http.StatusNotFound {
		t.Fatalf("ineligible PUT = %d, want 404", code)
	}
	if _, err := a.Tool(t.Context(), "m", "s", json.RawMessage(`{"op_id":"tool"}`)); err == nil {
		t.Fatal("ineligible Tool succeeded")
	}
	f.lease = db.ReactionLease{Machine: "m", Session: "s", Token: "t1", Key: "ok", Revision: 1}
	params := map[string]any{"text": "hi", "client_msg_id": "m1"}
	a.Carry(t.Context(), assistantwire.SendParams{MachineID: "m", SessionID: "s", Human: true}, true, true, false, true, params)
	if f.claims != 0 || params["text"] != "hi" {
		t.Fatalf("ineligible Carry claimed: %+v %+v", f, params)
	}
	t.Setenv("PERSONA_REACTION_WAKE_MODE", "auto")
	if err := a.wake(t.Context(), f); err != nil || sent != 0 {
		t.Fatalf("ineligible wake sent: err=%v sent=%d", err, sent)
	}

	// Eligible but read-only/archived conversation: GET allowed with CanWrite=false, writes/tool/carry/wake blocked.
	eligible = true
	session = proto.Session{Assistant: true, State: proto.StateIdle, ReadOnlyReason: "archived"}
	w := req("GET", "full")
	if w.Code != http.StatusOK {
		t.Fatalf("readonly conversation GET = %d, want 200", w.Code)
	}
	var page db.ReactionPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || page.CanWrite {
		t.Fatalf("readonly conversation page = %+v, err=%v", page, err)
	}
	if code := req("PUT", "full").Code; code != http.StatusNotFound {
		t.Fatalf("readonly conversation PUT = %d, want 404", code)
	}
	if _, err := a.Tool(t.Context(), "m", "s", json.RawMessage(`{"op_id":"tool"}`)); err == nil {
		t.Fatal("readonly conversation Tool succeeded")
	}
	f.lease = db.ReactionLease{Machine: "m", Session: "s", Token: "t2", Key: "ok", Revision: 2}
	if err := a.wake(t.Context(), f); err != nil || sent != 0 {
		t.Fatalf("readonly conversation wake sent: err=%v sent=%d", err, sent)
	}

	// Eligible ordinary conversation viewed by readonly caller: GET 200 with CanWrite=false, PUT 403.
	session = proto.Session{Assistant: true, State: proto.StateIdle}
	w = req("GET", "readonly")
	if w.Code != http.StatusOK {
		t.Fatalf("readonly caller GET = %d, want 200", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || page.CanWrite {
		t.Fatalf("readonly caller page = %+v, err=%v", page, err)
	}
	if code := req("PUT", "readonly").Code; code != http.StatusForbidden {
		t.Fatalf("readonly caller PUT = %d, want 403", code)
	}
}

func TestReactionUnknownSendRecoversFromOriginalReceipt(t *testing.T) {
	t.Setenv("PERSONA_REACTION_WAKE_MODE", "")
	f := new(reactionFake)
	a := reactionHost(f)
	ctx := t.Context()
	var items []proto.Item
	var src *proto.MessageSource
	var sends, silent int
	a.Silent = func(context.Context, string, string) { silent++ }
	a.Call = func(_ context.Context, _, method string, in, out any) error {
		if method == assistantwire.DeviceAssistantSend {
			sends++
			params := in.(map[string]any)
			src = params["message_source"].(*proto.MessageSource)
			if f.starts != 1 || params["once_id"] != f.sent.OnceID || string(src.ReactionID) != f.sent.OnceID {
				t.Fatal("wrong send identity")
			}
			return errors.New("lost reply")
		}
		raw, _ := json.Marshal(map[string]any{"items": items})
		return json.Unmarshal(raw, out)
	}
	if a.wake(ctx, f) == nil || f.confirmed != 0 {
		t.Fatal("unknown reply accepted")
	}
	if err := a.reconcile(ctx, f); err != nil || sends != 1 || f.confirmed != 0 {
		t.Fatal(err)
	}
	items = []proto.Item{{Role: "user", Kind: proto.KindText, Text: "wake", Source: src}}
	if err := a.reconcile(ctx, f); err != nil || sends != 1 || f.confirmed != 1 {
		t.Fatal(err, sends, f.confirmed)
	}
	args, _ := json.Marshal(map[string]any{"reaction_id": f.sent.OnceID, "silent": true, "op_id": "finish"})
	if _, err := a.Tool(ctx, "m", "s", args); err != nil || silent != 1 {
		t.Fatal(err, silent)
	}
	items = append(items, proto.Item{Role: "user", Kind: proto.KindText, Text: "new input"})
	if verifiedReaction(items, f.sent.OnceID) {
		t.Fatal("owner input swallowed")
	}
}
