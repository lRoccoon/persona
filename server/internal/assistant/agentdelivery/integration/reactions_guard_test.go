//go:build !assistant_shard || assistant_fleet

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth/sessionprofile"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	originsSettingKey          = "assistant.origins"
	guestsSettingKey           = "assistant.guests"
	relaySettingKey            = "assistant.relay"
	supervisionHoldsSettingKey = "assistant.supervision_holds"
)

type reactionMemStore struct {
	*platformtest.MemStore
	mu         sync.Mutex
	lease      db.ReactionLease
	writes     int
	claims     int
	starts     int
	promotions int
	confirmed  []string
	notSent    []string
	turns      map[string]db.ReactionTurn
}

func newReactionMemStore(t *testing.T) *reactionMemStore {
	t.Helper()
	return &reactionMemStore{
		MemStore: platformtest.NewBase(t).MemStore(),
		turns:    map[string]db.ReactionTurn{},
	}
}

func (r *reactionMemStore) Reactions(context.Context, string, string, string, []string) (db.ReactionPage, error) {
	return db.ReactionPage{History: "h1", Revision: 1}, nil
}

func (r *reactionMemStore) WriteReaction(context.Context, string, string, db.ReactionWrite) (db.ReactionResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes++
	return db.ReactionResult{History: "h1", Revision: 1, Changed: true}, nil
}

func (r *reactionMemStore) ClaimReaction(_ context.Context, _, m, s string, _ bool) (db.ReactionLease, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lease.Token == "" || (m != "" && r.lease.Machine != m) || (s != "" && r.lease.Session != s) {
		return db.ReactionLease{}, nil
	}
	r.claims++
	l := r.lease
	r.lease = db.ReactionLease{}
	return l, nil
}

func (r *reactionMemStore) StartReaction(_ context.Context, l db.ReactionLease, once, body, owner string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starts++
	r.turns[owner] = db.ReactionTurn{Machine: l.Machine, Session: l.Session, OnceID: once, Body: body, OwnerInput: owner}
	return nil
}

func (r *reactionMemStore) PromoteReaction(context.Context, string, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.promotions++
	return nil
}

func (r *reactionMemStore) ConfirmReaction(_ context.Context, _, _, _, owner string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.confirmed = append(r.confirmed, owner)
	return nil
}

func (r *reactionMemStore) ReactionCarry(_ context.Context, _, _, id string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turns[id].Body, nil
}

func (r *reactionMemStore) ExpireReactionReceipts(context.Context) error { return nil }

func (r *reactionMemStore) ReactionNotSent(_ context.Context, _, _, _, owner string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notSent = append(r.notSent, owner)
	if t, ok := r.turns[owner]; ok {
		delete(r.turns, owner)
		r.lease = db.ReactionLease{Machine: t.Machine, Session: t.Session, Token: "restored", Key: "ok", Revision: 1}
	}
	return nil
}

func (r *reactionMemStore) ReactionInvalidations(context.Context) ([]db.ReactionInvalidation, error) {
	return nil, nil
}

func (r *reactionMemStore) UnconfirmedReactions(context.Context) ([]db.ReactionTurn, error) {
	return nil, nil
}

func newReactionNode(machine string, rows ...proto.Session) *grouptest.Node {
	list := make([]proto.Session, len(rows))
	for i, row := range rows {
		if row.MachineID == "" {
			row.MachineID = machine
		}
		if row.Cwd == "" {
			if row.Assistant {
				row.Cwd = "/home/u/.persona/assistant"
			} else {
				row.Cwd = "/home/u/work"
			}
		}
		if row.Status == "" {
			row.Status = proto.StatusIdle
		}
		list[i] = row
	}
	return &grouptest.Node{Machine: machine, Rows: list, Cards: make(chan proto.Interaction, 16)}
}

func newReactionService(t *testing.T, node *grouptest.Node, st assistant.Store) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return st },
		Hub:     node,
		Devices: node.Fleet(),
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(s.Close)
	return s
}

func assertReactionMCPDenied(t *testing.T, ctx context.Context, s *assistant.Service, sid string, isAssistant bool) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"session_id": sid, "assistant": isAssistant, "name": "message_react", "args": map[string]any{"op_id": "tool"},
	})
	out, handled, err := s.NodeRequest(ctx, "server", "mcp.call", raw)
	if !handled {
		t.Fatalf("NodeRequest mcp.call(%s): not handled (err=%v)", sid, err)
	}
	if err != nil {
		return
	}
	res, ok := out.(proto.ToolResult)
	if !ok || !res.IsError {
		t.Fatalf("NodeRequest mcp.call(%s) unexpectedly succeeded: %#v", sid, out)
	}
}

func helloHubServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("test-hub", conn)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				var hello assistantwire.Hello
				hello.Owner, hello.Locale, hello.Assistant.MachineID = "Owner", "en", "server"
				return hello, nil
			}
			return map[string]any{"ok": true}, nil
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestReactionConversationEligibilityAcrossAssistantScenes(t *testing.T) {
	ctx := t.Context()
	st := newReactionMemStore(t)
	const webBundleReviewID = "77656272-6576-4000-8000-000000000001"
	rows := []proto.Session{
		{SessionID: "main1", Assistant: true, State: proto.StateIdle},
		{SessionID: "lead1", Assistant: true, State: proto.StateIdle},
		{SessionID: "ord1", Assistant: true, State: proto.StateIdle},
		{SessionID: "space1", Assistant: true, Space: "family", State: proto.StateIdle},
		{SessionID: "guest-meeting-1", Assistant: true, State: proto.StateIdle},
		{SessionID: "meeting-origin-1", Assistant: true, Origin: assistant.OriginMeeting, State: proto.StateIdle},
		{SessionID: "lark-dm-visitor", Assistant: true, State: proto.StateIdle},
		{SessionID: webBundleReviewID, Assistant: true, State: proto.StateIdle},
		{SessionID: "side-ord1", Assistant: true, State: proto.StateIdle},
		{SessionID: "bg1", Assistant: true, State: proto.StateIdle},
		{SessionID: "inbox1", Assistant: true, State: proto.StateIdle},
		{SessionID: "router1", Assistant: true, State: proto.StateIdle},
		{SessionID: "agent1", Assistant: false, State: proto.StateIdle},
	}
	hub := newReactionNode("server", rows...)

	if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		MachineID:                     "server",
		Main:                          "main1",
		Leaders:                       []string{"lead1"},
		BackgroundSupervisor:          "bg1",
		BackgroundSupervisorMachineID: "server",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.PutSetting(ctx, originsSettingKey, map[string]any{
		"side-ord1":       map[string]any{"machine_id": "server", "origin": assistant.OriginAside, "ref": "ord1", "by": "start", "at": now},
		"inbox1":          map[string]any{"machine_id": "server", "origin": assistant.OriginInbox, "ref": "lark:1", "by": "start", "at": now},
		"lark-dm-visitor": map[string]any{"machine_id": "server", "origin": assistant.OriginChannel, "ref": "larkx", "visitor": true, "dm": "lark-dm-visitor", "by": "start", "at": now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, guestsSettingKey, map[string]any{
		"guest-meeting-1": map[string]any{"machine_id": "server", "kind": "room", "key": "guest-meeting/room-1"},
	}); err != nil {
		t.Fatal(err)
	}
	spec, err := sessionprofile.ValidateStart(assistantwire.SessionProfileRouter, "Route only.", false, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	var book sessionprofile.Book
	_, finish, err := book.PrepareStart(ctx, st, "server", "", "op-router", spec, func() string { return "router1" })
	if err != nil {
		t.Fatal(err)
	}
	if err := finish("server", "router1", nil); err != nil {
		t.Fatal(err)
	}

	s := newReactionService(t, hub, st)

	for _, tc := range []struct {
		sid     string
		allowed bool
	}{
		{"main1", true},
		{"lead1", true},
		{"ord1", true},
		{"space1", true},
		{"guest-meeting-1", false},
		{"meeting-origin-1", false},
		{"lark-dm-visitor", false},
		{webBundleReviewID, false},
		{"side-ord1", false},
		{"bg1", false},
		{"inbox1", false},
		{"router1", false},
		{"agent1", false},
	} {
		t.Run(tc.sid, func(t *testing.T) {
			for _, method := range []string{"GET", "PUT"} {
				r := httptest.NewRequest(method, "/api/v1/sessions/server/"+tc.sid+"/reactions", strings.NewReader(`{"op_id":"op1"}`))
				r.Header.Set(assistantwire.RoleHeader, "full")
				r.Header.Set(assistantwire.DeviceIDHeader, "phone")
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				want := http.StatusNotFound
				if tc.allowed {
					want = http.StatusOK
				}
				if w.Code != want {
					t.Errorf("%s %s = %d, want %d (body=%s)", method, tc.sid, w.Code, want, w.Body.String())
				}
			}
			if !tc.allowed {
				assertReactionMCPDenied(t, ctx, s, tc.sid, tc.sid != "agent1")
			}
		})
	}

	// Visitor provenance unreadable (larkxdm.Unsure): fail-closed across HTTP and MCP tool.
	t.Run("origins_unavailable_fail_closed", func(t *testing.T) {
		st.FailKey(originsSettingKey, errors.New("origins db down"))
		defer st.FailKey(originsSettingKey, nil)
		sUnreadable := newReactionService(t, hub, st)
		for _, method := range []string{"GET", "PUT"} {
			r := httptest.NewRequest(method, "/api/v1/sessions/server/ord1/reactions", strings.NewReader(`{"op_id":"op1"}`))
			r.Header.Set(assistantwire.RoleHeader, "full")
			r.Header.Set(assistantwire.DeviceIDHeader, "phone")
			w := httptest.NewRecorder()
			sUnreadable.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound {
				t.Errorf("%s ord1 while origins unreadable = %d, want 404", method, w.Code)
			}
		}
		assertReactionMCPDenied(t, ctx, sUnreadable, "ord1", true)
	})
}

func TestReactionCarryPromoteAndReleasePushesRollback(t *testing.T) {
	t.Setenv("PERSONA_REACTION_WAKE_MODE", "context_only")
	ctx := t.Context()
	st := newReactionMemStore(t)
	hub := newReactionNode("server", proto.Session{SessionID: "ord1", Assistant: true, State: proto.StateIdle})

	// 1. releasePushes failure must not consume the pending reaction delivery or promote silently.
	st.lease = db.ReactionLease{Machine: "server", Session: "ord1", History: "h1", Item: "m1", Key: "ok", Token: "t1", Revision: 1}
	st.FailKey(supervisionHoldsSettingKey, errors.New("supervision holds unavailable"))
	s := newReactionService(t, hub, st)
	if _, err := s.SendParams(ctx, assistant.SendParams{
		MachineID: "server", SessionID: "ord1", Human: true,
		Params: map[string]any{"text": "Hello", "client_msg_id": "msg-failed-release"},
	}); err == nil {
		t.Fatal("expected SendParams to fail when releasePushes fails")
	}
	if st.claims != 0 || st.starts != 0 || st.promotions != 0 || st.lease.Token == "" {
		t.Fatalf("releasePushes failure consumed reaction state: claims=%d starts=%d promotions=%d lease=%+v", st.claims, st.starts, st.promotions, st.lease)
	}

	// Clearing the holds store failure lets the next SendParams claim and carry the pending delivery.
	st.FailKey(supervisionHoldsSettingKey, nil)
	out, err := s.SendParams(ctx, assistant.SendParams{
		MachineID: "server", SessionID: "ord1", Human: true,
		Params: map[string]any{"text": "Hello again", "client_msg_id": "msg-ok"},
	})
	if err != nil {
		t.Fatalf("SendParams after recovery: %v", err)
	}
	if got, _ := out["text"].(string); !strings.Contains(got, `<persona-context kind="reaction">`) || st.claims != 1 || st.starts != 1 || st.promotions != 1 {
		t.Fatalf("recovery SendParams did not carry pending reaction: text=%q claims=%d starts=%d promotions=%d", got, st.claims, st.starts, st.promotions)
	}

	// 2. Real owner inputs that do not carry still synchronously promote active silent reaction turns.
	for _, tc := range []struct {
		name      string
		send      assistant.SendParams
		wantCarry bool
	}{
		{
			name: "image_only",
			send: assistant.SendParams{
				MachineID: "server", SessionID: "ord1", Human: true,
				Params: map[string]any{"images": []proto.Image{{Mime: "image/png"}}, "client_msg_id": "msg-img"},
			},
			wantCarry: true,
		},
		{
			name: "quoted_context_block",
			send: assistant.SendParams{
				MachineID: "server", SessionID: "ord1", Human: true,
				Params: map[string]any{"text": "<persona-context kind=\"quote\">prev</persona-context>\nfollow up", "client_msg_id": "msg-quote"},
			},
			wantCarry: false,
		},
		{
			name: "verbatim_text",
			send: assistant.SendParams{
				MachineID: "server", SessionID: "ord1", Human: true, VerbatimText: true,
				Params: map[string]any{"text": "verbatim owner reply", "client_msg_id": "msg-verbatim"},
			},
			wantCarry: false,
		},
		{
			name: "reply_input",
			send: assistant.SendParams{
				MachineID: "server", SessionID: "ord1", ReplyInput: true,
				Params: map[string]any{"text": "reply input", "client_msg_id": "msg-reply"},
			},
			wantCarry: false,
		},
		{
			name: "channel_owner",
			send: assistant.SendParams{
				MachineID: "server", SessionID: "ord1", ChannelOwner: true,
				Params: map[string]any{"text": "channel reply", "client_msg_id": "msg-channel"},
			},
			wantCarry: false,
		},
		{
			name: "slash_command",
			send: assistant.SendParams{
				MachineID: "server", SessionID: "ord1", Human: true,
				Params: map[string]any{"text": "/compact", "client_msg_id": "msg-slash"},
			},
			wantCarry: false,
		},
		{
			name: "public_turn",
			send: assistant.SendParams{
				MachineID: "server", SessionID: "ord1", Human: true,
				Params: map[string]any{"text": "public turn", "public": true, "client_msg_id": "msg-public"},
			},
			wantCarry: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforePromotions, beforeClaims := st.promotions, st.claims
			st.lease = db.ReactionLease{Machine: "server", Session: "ord1", History: "h1", Item: "m1", Key: "ok", Token: "tok-" + tc.name, Revision: 2}
			params, err := s.SendParams(ctx, tc.send)
			if err != nil {
				t.Fatalf("SendParams(%s): %v", tc.name, err)
			}
			if st.promotions != beforePromotions+1 {
				t.Fatalf("SendParams(%s) promotions = %d, want %d", tc.name, st.promotions, beforePromotions+1)
			}
			gotText, _ := params["text"].(string)
			carried := strings.Contains(gotText, `<persona-context kind="reaction">`)
			if carried != tc.wantCarry || (st.claims > beforeClaims) != tc.wantCarry {
				t.Fatalf("SendParams(%s) carry = %t (claims delta %d), want %t", tc.name, carried, st.claims-beforeClaims, tc.wantCarry)
			}
			if tc.name == "slash_command" && (gotText != "/compact" || keptwatch.CanCarryOwner(params, false)) {
				t.Fatalf("slash_command mutated text=%q or broke CanCarryOwner", gotText)
			}
			if tc.name == "public_turn" && keptwatch.CanCarryOwner(params, false) {
				t.Fatalf("public_turn broke CanCarryOwner: %+v", params)
			}
		})
	}

	// 3. ConversationSent with ConversationFailed rolls back a carried reaction via ReactionNotSent.
	st.lease = db.ReactionLease{Machine: "server", Session: "ord1", History: "h1", Item: "m1", Key: "ok", Token: "tok-fail", Revision: 3}
	if _, err := s.SendParams(ctx, assistant.SendParams{
		MachineID: "server", SessionID: "ord1", Human: true,
		Params: map[string]any{"text": "Hi", "client_msg_id": "msg-hub-fail"},
	}); err != nil {
		t.Fatalf("SendParams(msg-hub-fail): %v", err)
	}
	s.ConversationSent(ctx, assistant.ConversationSent{
		MachineID: "server", SessionID: "ord1", ClientMsgID: "msg-hub-fail", Outcome: assistantwire.ConversationFailed,
	})
	if !slices.Contains(st.notSent, "msg-hub-fail") || st.lease.Token != "restored" {
		t.Fatalf("expected ReactionNotSent rollback on failed delivery, got notSent=%v lease=%+v", st.notSent, st.lease)
	}

	// 4. MethodSendParams rolls back a carried reaction when withOwnerRelayLater fails.
	now := time.Now().UTC()
	if err := st.PutSetting(ctx, relaySettingKey, map[string]any{
		"later": map[string][]map[string]any{
			"ord1": {{"from": "conv2", "from_title": "Lead", "text": "quiet note", "at": now, "queued_at": now}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	sBus := newReactionService(t, hub, st)
	busCtx, stopBus := context.WithCancel(ctx)
	b := assistant.NewBusHub(assistant.BusOptions{Hub: helloHubServer(t), Token: "test-only"})
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = b.Serve(busCtx, sBus)
	}()
	t.Cleanup(func() {
		stopBus()
		<-served
	})
	if err := b.Wait(busCtx); err != nil {
		t.Fatalf("BusHub.Wait: %v", err)
	}
	st.lease = db.ReactionLease{Machine: "server", Session: "ord1", History: "h1", Item: "m1", Key: "ok", Token: "tok-later-fail", Revision: 4}
	st.FailPuts(errors.New("relay store write failed"))
	raw, _ := json.Marshal(assistant.SendParams{
		MachineID: "server", SessionID: "ord1", Human: true,
		Params: map[string]any{"text": "Hello with quiet relay", "client_msg_id": "msg-later-fail"},
	})
	if _, err := b.Answer(ctx, assistantwire.MethodSendParams, raw); err == nil {
		t.Fatal("expected MethodSendParams to fail when withOwnerRelayLater fails")
	}
	st.FailPuts(nil)
	if !slices.Contains(st.notSent, "msg-later-fail") || st.lease.Token != "restored" {
		t.Fatalf("expected ReactionNotSent rollback on withOwnerRelayLater failure, got notSent=%v lease=%+v", st.notSent, st.lease)
	}
}
