package undelivered

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (h *fakeHost) takeReactions() []assistantwire.ConversationSent {
	h.record.Lock()
	defer h.record.Unlock()
	out := append([]assistantwire.ConversationSent(nil), h.reactions...)
	h.reactions = nil
	return out
}

type activeCredentialHub struct{ ports.Hub }

func (activeCredentialHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}

func TestKeptDeliverySettlesAndRollsBackReactions(t *testing.T) {
	ctx := t.Context()

	t.Run("deliver_success_confirms", func(t *testing.T) {
		c, h := newBook(t)
		h.HandleCalls(func(context.Context, string, string, any) (any, error) { return nil, nil })
		k := KeptMessage{ID: "m-ok", Machine: "server", Session: "conv1", Human: true, Params: map[string]any{"text": "hi"}}
		doubt, _, err := c.deliverKept(ctx, k)
		if doubt || err != nil {
			t.Fatalf("deliverKept = (%t, %v)", doubt, err)
		}
		got := h.takeReactions()
		if len(got) != 1 || got[0] != (assistantwire.ConversationSent{
			MachineID: "server", SessionID: "conv1", ClientMsgID: "m-ok", Outcome: assistantwire.ConversationDelivered,
		}) {
			t.Fatalf("reactions = %+v", got)
		}
	})

	t.Run("with_owner_relay_later_error_rolls_back", func(t *testing.T) {
		c, h := newBook(t)
		h.withOwnerRelayLater = func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
			return nil, errors.New("later store unavailable")
		}
		k := KeptMessage{ID: "m-later", Machine: "server", Session: "conv1", Human: true, Params: map[string]any{"text": "hi"}}
		doubt, _, err := c.deliverKept(ctx, k)
		if doubt || err == nil {
			t.Fatalf("deliverKept = (%t, %v), want non-doubt error", doubt, err)
		}
		got := h.takeReactions()
		if len(got) != 1 || got[0].Outcome != assistantwire.ConversationFailed || got[0].ClientMsgID != "m-later" {
			t.Fatalf("reactions = %+v", got)
		}
	})

	t.Run("signed_out_after_params_rolls_back", func(t *testing.T) {
		c, h := newBook(t)
		h.hub = activeCredentialHub{}
		h.withOwnerRelayLater = func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
			c.undelivered.mu.Lock()
			if c.undelivered.revoked == nil {
				c.undelivered.revoked = map[string]bool{}
			}
			c.undelivered.revoked["cred-1"] = true
			c.undelivered.mu.Unlock()
			return func(bool) {}, nil
		}
		k := KeptMessage{ID: "m-revoked", Machine: "server", Session: "conv1", Human: true, CredentialID: "cred-1", Params: map[string]any{"text": "hi"}}
		doubt, _, err := c.deliverKept(ctx, k)
		if doubt || !errors.Is(err, errKeptSignedOut) {
			t.Fatalf("deliverKept = (%t, %v), want errKeptSignedOut", doubt, err)
		}
		got := h.takeReactions()
		if len(got) != 1 || got[0].Outcome != assistantwire.ConversationFailed || got[0].ClientMsgID != "m-revoked" {
			t.Fatalf("reactions = %+v", got)
		}
	})

	t.Run("definitive_refusal_rolls_back", func(t *testing.T) {
		c, h := newBook(t)
		h.HandleCalls(func(context.Context, string, string, any) (any, error) {
			return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy"}
		})
		k := KeptMessage{ID: "m-busy", Machine: "server", Session: "conv1", Human: true, Params: map[string]any{"text": "hi"}}
		doubt, _, err := c.deliverKept(ctx, k)
		if doubt || err == nil {
			t.Fatalf("deliverKept = (%t, %v), want non-doubt refusal", doubt, err)
		}
		got := h.takeReactions()
		if len(got) != 1 || got[0].Outcome != assistantwire.ConversationFailed || got[0].ClientMsgID != "m-busy" {
			t.Fatalf("reactions = %+v", got)
		}
	})

	t.Run("in_doubt_landed_since_confirms", func(t *testing.T) {
		c, h := newBook(t)
		h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				return nil, rpc.ErrClosed
			}
			return map[string]any{"items": []proto.Item{{Role: "user", ClientMsgID: "m-landed"}}}, nil
		})
		k := KeptMessage{ID: "m-landed", Machine: "server", Session: "conv1", Human: true, Params: map[string]any{"text": "hi"}}
		doubt, _, err := c.deliverKept(ctx, k)
		if doubt || err != nil {
			t.Fatalf("deliverKept = (%t, %v), want landed nil", doubt, err)
		}
		got := h.takeReactions()
		if len(got) != 1 || got[0].Outcome != assistantwire.ConversationDelivered || got[0].ClientMsgID != "m-landed" {
			t.Fatalf("reactions = %+v", got)
		}
	})

	t.Run("in_doubt_stays_unsettled_until_look_confirms", func(t *testing.T) {
		c, h := newBook(t)
		keep(t, c, "m-doubt", "hi")
		var landed bool
		h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				return nil, rpc.ErrClosed
			}
			items := []proto.Item{}
			if landed {
				items = append(items, proto.Item{Role: "user", ClientMsgID: "m-doubt"})
			}
			return map[string]any{"items": items}, nil
		})
		k := KeptMessage{ID: "m-doubt", Machine: "server", Session: "conv1", Human: true, Params: map[string]any{"text": "hi"}}
		doubt, _, err := c.deliverKept(ctx, k)
		if !doubt || err == nil {
			t.Fatalf("deliverKept = (%t, %v), want doubt", doubt, err)
		}
		if got := h.takeReactions(); len(got) != 0 {
			t.Fatalf("in-doubt try settled prematurely: %+v", got)
		}
		landed = true
		k.TriedAt = time.Now().UTC()
		if !c.undeliveredLook(ctx, "conv1", k) {
			t.Fatal("undeliveredLook did not detect landed message")
		}
		got := h.takeReactions()
		if len(got) != 1 || got[0].Outcome != assistantwire.ConversationDelivered || got[0].ClientMsgID != "m-doubt" {
			t.Fatalf("reactions after undeliveredLook = %+v", got)
		}
	})

	t.Run("delete_non_in_doubt_rolls_back_and_in_doubt_does_not", func(t *testing.T) {
		c, h := newBook(t)
		c.Routes()
		keep(t, c, "m-clean", "never sent")
		keep(t, c, "m-maybe", "maybe sent")
		c.undelivered.mu.Lock()
		c.KeptLocked("conv1", "m-maybe").TriedAt = time.Now().UTC()
		c.undelivered.mu.Unlock()

		mux := http.NewServeMux()
		for _, p := range h.Patterns() {
			mux.HandleFunc(p, h.Route(p))
		}
		del := func(mid string) {
			r := httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/conv1/undelivered/"+mid, nil)
			r.Header.Set(assistantwire.RoleHeader, "full")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("DELETE %s = %d: %s", mid, w.Code, w.Body.String())
			}
		}
		del("m-clean")
		got := h.takeReactions()
		if len(got) != 1 || got[0].Outcome != assistantwire.ConversationFailed || got[0].ClientMsgID != "m-clean" {
			t.Fatalf("delete non-in-doubt reactions = %+v", got)
		}
		del("m-maybe")
		if got := h.takeReactions(); len(got) != 0 {
			t.Fatalf("delete in-doubt unexpectedly rolled back reaction: %+v", got)
		}
	})
}
