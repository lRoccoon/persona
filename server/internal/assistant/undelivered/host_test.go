package undelivered

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, every conversation available, no hub, computers,
// supervisor choice, relay or logical switch behind it, and a record of what the book asked.
type fakeHost struct {
	*platformtest.FakeBase
	mu        *sync.Mutex // the book's lock, as New was handed it
	record    sync.Mutex
	claims    []bool // per ClaimSupervisorSettleLocked: whether the book's lock was held
	drained   []string
	gone      error // what ConversationAvailable says
	reactions []assistantwire.ConversationSent

	withOwnerRelayLater func(context.Context, string, string, string, map[string]any, bool) (func(bool), error)
	messageParams       func(context.Context, assistantwire.SendParams, bool) (map[string]any, error)
	hub                 ports.Hub

	disabledMu      sync.Mutex
	conversationOff bool
	disabledChecks  int
}

func (h *fakeHost) AppLang(context.Context, string) i18n.Lang { return i18n.En }

func (h *fakeHost) ClaimSupervisorSettleLocked(KeptMessage) func(context.Context) {
	held := !h.mu.TryLock()
	if !held {
		h.mu.Unlock()
	}
	h.record.Lock()
	h.claims = append(h.claims, held)
	h.record.Unlock()
	return func(context.Context) {}
}

func (h *fakeHost) Computers() ports.Devices { return nil }

func (h *fakeHost) ConversationAvailable(context.Context, string, string) error { return h.gone }

// ConversationDisabled models a health-disabled conversation; each call counts one due evaluation in a pass.
func (h *fakeHost) ConversationDisabled(context.Context, string, string) bool {
	h.disabledMu.Lock()
	defer h.disabledMu.Unlock()
	h.disabledChecks++
	return h.conversationOff
}

func (h *fakeHost) setConversationDisabled(off bool) {
	h.disabledMu.Lock()
	h.conversationOff = off
	h.disabledMu.Unlock()
}

func (h *fakeHost) conversationDisabledChecks() int {
	h.disabledMu.Lock()
	defer h.disabledMu.Unlock()
	return h.disabledChecks
}

func (h *fakeHost) DrainQueued(machine string, id string) {
	h.record.Lock()
	h.drained = append(h.drained, machine+"/"+id)
	h.record.Unlock()
}

func (h *fakeHost) ForgetOwnerRelayLater(context.Context, string, string) {}

func (h *fakeHost) Hub() ports.Hub { return h.hub }

func (h *fakeHost) LogicalOwnerAction(http.ResponseWriter, *http.Request, string, string, bool) bool {
	return false
}

func (h *fakeHost) LogicalSwitchUnderWay(context.Context, string, string) bool { return false }

func (h *fakeHost) MarkSupervisorSettleKept(assistantwire.SessionRef, string, time.Time) {}

func (h *fakeHost) MessageParams(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error) {
	if h.messageParams != nil {
		return h.messageParams(ctx, p, owner)
	}
	return p.Params, nil
}

func (h *fakeHost) ReapSupervisorSettles(time.Time) {}

func (h *fakeHost) RelayLaterOwnerOutcome(context.Context, string, string, bool) {}

func (h *fakeHost) SettleReaction(_ context.Context, r assistantwire.ConversationSent) {
	h.record.Lock()
	h.reactions = append(h.reactions, r)
	h.record.Unlock()
}

func (h *fakeHost) VoidHumanSend(string, string) {}

func (h *fakeHost) WithOwnerRelayLater(ctx context.Context, machine, sid, mid string, p map[string]any, allowNew bool) (func(bool), error) {
	if h.withOwnerRelayLater != nil {
		return h.withOwnerRelayLater(ctx, machine, sid, mid, p, allowNew)
	}
	return func(bool) {}, nil
}

// newBook is the kept messages on a fake Host and a MemStore, under a lock of the test's, as the root hands its own.
func newBook(t *testing.T) (*Component, *fakeHost) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), mu: new(sync.Mutex)}
	return New(h, h.mu), h
}

func keep(t *testing.T, c *Component, id, text string) proto.UndeliveredMessage {
	t.Helper()
	m, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": text, "client_msg_id": id, "live_snapshot": "not kept"}, Human: true})
	if err != nil {
		t.Fatalf("keep %s: %v", id, err)
	}
	return m
}

// New builds the kept messages on a fake Host alone, so the component's tests compile and run without the assistant's
// root package (docs/server/architecture.md "The assistant root package"), and serves its three routes there.
func TestNewTakesNoService(t *testing.T) {
	c, h := newBook(t)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{"POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry",
		"DELETE /api/v1/assistant/conversations/{id}/undelivered/{msg}", assistantwire.RouteUndeliveredStopAndSend}
	if got := h.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %q, want %q", got, want)
	}
	if own := New(h, nil); own.undelivered.mu == nil || own.undelivered.mu == h.mu {
		t.Fatal("New without a lock must give the book one of its own")
	}
}

// A message is kept once with the app's own fields, shown waiting, saved, and read back by a book that starts again
// on the same store; a newer owner message to the conversation waits behind it.
func TestKeptOnceSavedAndAheadOfNewerOnes(t *testing.T) {
	c, h := newBook(t)
	if m := keep(t, c, "msg-1", "check the backup job"); m.State != proto.UndeliveredWaiting || m.Text != "check the backup job" || m.NextAt == nil {
		t.Fatalf("kept as %+v", m)
	}
	keep(t, c, "msg-1", "check the backup job")
	views, ok := c.Views(context.Background())
	if q := views["conv1"]; !ok || len(q) != 1 || q[0].Params["live_snapshot"] != nil || !c.HasWaiting("conv1") {
		t.Fatalf("kept %+v (%v): want one, with the app's own fields", q, ok)
	}
	if _, saved := h.MemStore().Raw(undeliveredKey); !saved {
		t.Fatal("the kept message is not saved")
	}
	again := New(h, new(sync.Mutex))
	if views, ok := again.Views(context.Background()); !ok || len(views["conv1"]) != 1 || views["conv1"][0].ID != "msg-1" {
		t.Fatalf("a book that starts again reads back %+v (%v)", views, ok)
	}
	newer := assistantwire.SendParams{MachineID: "server", SessionID: "conv1", Params: map[string]any{"text": "and then", "client_msg_id": "msg-2"}}
	if !c.KeepsBehind(context.Background(), newer) {
		t.Fatal("a newer owner message would overtake the kept one")
	}
	if c.KeepsBehind(context.Background(), assistantwire.SendParams{MachineID: "server", SessionID: "conv1", Params: map[string]any{"client_msg_id": "msg-3"}}) {
		t.Fatal("a message with neither words nor pictures waits behind kept ones")
	}
}

// A due message goes in under its own id, leaves the list, and the supervisor's choice waiting on it is claimed with
// the book's lock held: the lock New was handed, which the root's settle book takes too.
func TestKeptMessageGoesInAndIsClaimedUnderTheSharedLock(t *testing.T) {
	c, h := newBook(t)
	keep(t, c, "msg-1", "hello")
	var sent []map[string]any
	h.HandleCalls(func(_ context.Context, device, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionSend {
			sent = append(sent, params.(map[string]any))
		}
		return nil, nil
	})
	c.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if len(sent) != 1 || sent[0]["client_msg_id"] != "msg-1" || sent[0]["session_id"] != "conv1" || sent[0]["text"] != "hello" {
		t.Fatalf("sent %+v, want msg-1 once", sent)
	}
	if c.HasKept(context.Background(), "conv1", "msg-1") {
		t.Fatal("still kept after it went in")
	}
	h.record.Lock()
	defer h.record.Unlock()
	if !slices.Equal(h.claims, []bool{true}) {
		t.Fatalf("claims %v: want one, under the book's lock", h.claims)
	}
	if !slices.Equal(h.drained, []string{"server/conv1"}) {
		t.Fatalf("drained %v: the conversation's queue goes once nothing is kept ahead of it", h.drained)
	}
}
