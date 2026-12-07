//go:build !assistant_shard || assistant_inbox

package assistant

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
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The conversation cannot start: the owner's message is kept (with what the app sent, not what the hub added), shown on
// its row as waiting, tried again with backoff while it still cannot start, and sent once it can, exactly once.
func TestUndeliveredIsKeptAndSentOnceWhenTheConversationCanStart(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	kept := keepFor(t, s, "msg-1", "check the backup job")
	if kept.State != proto.UndeliveredWaiting || kept.Text != "check the backup job" || kept.NextAt == nil || kept.Error == "" {
		t.Fatalf("kept as %+v", kept)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].Params["live_snapshot"] != nil || q[0].Params["session_id"] != nil {
		t.Fatalf("kept %+v: want the app's own fields only", q)
	}
	snap := s.snapshot(context.Background())
	shown := false
	for _, v := range snap.Sessions {
		if v.SessionID == "conv1" && len(v.Undelivered) == 1 && v.Undelivered[0].ID == "msg-1" {
			shown = true
		}
	}
	if !shown {
		t.Fatalf("the row does not show the kept message: %+v", snap.Sessions)
	}

	failSends(f, errors.New("the launcher did not start (16.6s), the message was not delivered"))
	s.undeliveredPass(context.Background(), time.Now()) // not due yet: no try
	if got := len(ownerSends(f)); got != 0 {
		t.Fatalf("%d sends before the first backoff step", got)
	}
	s.undeliveredPass(context.Background(), time.Now().Add(time.Minute))
	q := undeliveredOf(t, s, "conv1")
	if len(q) != 1 || q[0].Attempts != 2 || !q[0].NextAt.After(time.Now()) || !q[0].TriedAt.IsZero() {
		t.Fatalf("after a failed try: %+v", q)
	}

	failSends(f, nil)
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if got := ownerSends(f); len(got) != 1 || got[0] != "msg-1" {
		t.Fatalf("sent %q, want msg-1 once", got)
	}
	f.mu.Lock()
	sent := f.agentSent[len(f.agentSent)-1]
	f.mu.Unlock()
	if sent["session_id"] != "conv1" || sent["text"] == nil {
		t.Fatalf("sent %+v", sent)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept after it went in: %+v", q)
	}
	s.undeliveredPass(context.Background(), time.Now().Add(2*time.Hour))
	if got := ownerSends(f); len(got) != 1 {
		t.Fatalf("sent again: %q", got)
	}
}

// The app retries the same id while it is kept: one kept message, never two.
func TestUndeliveredKeptTwiceIsKeptOnce(t *testing.T) {
	s, _ := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	keepFor(t, s, "msg-1", "hello")
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 {
		t.Fatalf("kept %d copies", len(q))
	}
}

// The kept messages live in the database: a manager that starts again still has them and still sends them.
func TestUndeliveredSurvivesARestart(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	keepFor(t, s, "msg-1", "hello")
	again, f := newQuietServiceOn(t, st)
	if q := undeliveredOf(t, again, "conv1"); len(q) != 1 || q[0].ID != "msg-1" {
		t.Fatalf("after a restart: %+v", q)
	}
	again.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if got := ownerSends(f); len(got) != 1 {
		t.Fatalf("sent %q after a restart", got)
	}
}

// A try may have gone in (the manager stopped during it, or no answer came): the conversation's latest turns are looked
// at first, and a line tied to the message's id means it went in. Nothing is sent again.
func TestUndeliveredTryInDoubtIsNotSentAgainWhenItLanded(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	s.undelivered.mu.Lock()
	s.updateKeptLocked("conv1", "msg-1", func(m *keptMessage) { m.TriedAt = time.Now().Add(-time.Minute) })
	s.undelivered.mu.Unlock()
	f.mu.Lock()
	f.items = []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello", ClientMsgID: "msg-1", TS: time.Now()}}
	f.mu.Unlock()
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if got := ownerSends(f); len(got) != 0 {
		t.Fatalf("sent again: %q", got)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept: %+v", q)
	}
}

// The first transport-unknown attempt keeps its start time. A later manager pass finds the same words in the latest
// turns, even after the node forgot their client_msg_id, and does not type them again.
func TestUndeliveredUnknownFirstAttemptChecksTranscriptBeforeRetry(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	started := time.Now().Add(-time.Minute)
	_, err := s.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "check the backup job", "client_msg_id": "msg-unknown"}, Human: true,
		Code: assistantwire.CodeDeliveryUnknown, TriedAt: started})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.items = []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check the backup job", TS: started.Add(time.Second)}}
	f.mu.Unlock()
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if got := ownerSends(f); len(got) != 0 {
		t.Fatalf("sent again before checking the first attempt: %q", got)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept after the landed check: %+v", q)
	}
}

// Two passes at once (a tick and a wake) send a kept message once: one pass per conversation at a time.
func TestUndeliveredConcurrentPassesSendOnce(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	release := make(chan struct{})
	entered := make(chan struct{})
	f.mu.Lock()
	f.beforeSend = func() { close(entered); <-release }
	f.mu.Unlock()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); s.undeliveredPass(context.Background(), time.Now().Add(time.Hour)) }()
	<-entered
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour)) // the first is still sending
	close(release)
	wg.Wait()
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if got := ownerSends(f); len(got) != 1 {
		t.Fatalf("sent %q, want once", got)
	}
}

// A newer owner message to a conversation with kept ones waits behind them; they go in the order they were sent.
func TestUndeliveredNewerMessageGoesBehindAndInOrder(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "first")
	p := SendParams{MachineID: "server", SessionID: "conv1", Params: map[string]any{"text": "second", "client_msg_id": "msg-2"}, Human: true}
	if !s.keepsBehind(context.Background(), p) {
		t.Fatal("a newer message would overtake the kept one")
	}
	if s.keepsBehind(context.Background(), SendParams{MachineID: "server", SessionID: "conv1", Params: map[string]any{}}) {
		t.Fatal("the node's own question (no words) was held")
	}
	if _, err := s.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
		Params: p.Params, Human: true, Code: assistantwire.CodeUndeliveredAhead}); err != nil {
		t.Fatal(err)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 2 || q[1].Error == "" || q[1].Error == q[0].Error {
		t.Fatalf("the one behind says why it waits: %+v", q)
	}
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if got := ownerSends(f); len(got) != 2 || got[0] != "msg-1" || got[1] != "msg-2" {
		t.Fatalf("sent %q, want msg-1 then msg-2", got)
	}
}

// A conversation seen running again gets its kept messages at once, not at the next backoff step.
func TestUndeliveredGoesWhenTheConversationRunsAgain(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}})
	s.undeliveredPass(context.Background(), time.Now())
	if got := ownerSends(f); len(got) != 1 {
		t.Fatalf("sent %q once it ran again", got)
	}
}

// A conversation idle all along that refuses every try (its runtime can no longer read it) is tried on the backoff
// steps, not on every session list its computer sends; a change on the list (it came back) still sends at once (#17094).
func TestUndeliveredIdleListsDoNotHurryARefusedTry(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	failSends(f, &rpc.Error{Code: "agent_error", Message: "Failed to read session conv1; retry, or load it with session/load"})
	idle := DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}}
	s.undeliveredSeen(idle)
	s.undeliveredPass(context.Background(), time.Now())
	if n := sendCalls(f, "msg-1"); n != 1 {
		t.Fatalf("%d tries, want one when the conversation was first seen running", n)
	}
	for range 10 {
		s.undeliveredSeen(idle)
		s.undeliveredPass(context.Background(), time.Now())
	}
	if n := sendCalls(f, "msg-1"); n != 1 {
		t.Fatalf("%d tries from lists that showed nothing new, want the backoff to decide", n)
	}
	s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusOffline}}})
	failSends(f, nil)
	s.undeliveredSeen(idle)
	s.undeliveredPass(context.Background(), time.Now())
	if n := sendCalls(f, "msg-1"); n != 2 {
		t.Fatalf("%d tries, want it sent once the conversation came back", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept: %+v", q)
	}
}

func TestUndeliveredFromSignedOutDeviceIsDeleteOnly(t *testing.T) {
	for _, tc := range []struct {
		name    string
		event   bool
		inDoubt bool
	}{
		{name: "received_event", event: true},
		{name: "missed_event"},
		{name: "missed_event_with_a_try_in_doubt", inDoubt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := &memStore{}
			s, f := newQuietServiceOn(t, st)
			for _, id := range []string{"signed-out", "other-device"} {
				code := "machine_offline"
				if tc.inDoubt && id == "signed-out" {
					code = assistantwire.CodeDeliveryUnknown
				}
				row, err := s.KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{
					MachineID: "server", SessionID: "conv1", CredentialID: id, Human: true, Lang: "en", Code: code,
					Params: map[string]any{"text": id, "client_msg_id": id},
				})
				if err != nil || row.State != proto.UndeliveredWaiting {
					t.Fatalf("initial row: %+v, %v", row, err)
				}
			}
			assertFailed := func(service *Service) []proto.UndeliveredMessage {
				t.Helper()
				for _, v := range service.snapshot(ctx).Sessions {
					if v.SessionID == "conv1" {
						rows := v.Undelivered
						if len(rows) > 0 && rows[0].ID == "signed-out" && rows[0].State == proto.UndeliveredFailed &&
							rows[0].DeleteOnly && rows[0].NextAt == nil && rows[0].Error == "Not sent: the device that sent it was signed out" {
							return rows
						}
						t.Fatalf("conversation's rows: %+v", rows)
					}
				}
				t.Fatal("conversation missing from snapshot")
				return nil
			}
			if tc.event {
				b := &BusHub{svc: s}
				raw, err := json.Marshal(bus.DeviceCredential{ID: "signed-out"})
				if err != nil {
					t.Fatal(err)
				}
				if err := b.event(ctx, busEvent{name: bus.EventCredentialRevoked, params: raw}); err != nil {
					t.Fatal(err)
				}
				rows := assertFailed(s)
				if len(rows) != 2 || rows[1].ID != "other-device" || rows[1].State != proto.UndeliveredWaiting || rows[1].DeleteOnly {
					t.Fatalf("other device's row: %+v", rows)
				}
			} else {
				// The original sender survives reload, even though this manager missed the event.
				s, f = newQuietServiceOn(t, st)
				f.mu.Lock()
				f.revokedDevices = map[string]bool{"signed-out": true}
				f.credentialCheckErr = errors.New("hub temporarily unavailable")
				f.mu.Unlock()
				s.undeliveredPass(ctx, time.Now().Add(time.Minute))
				if got := ownerSends(f); len(got) != 0 {
					t.Fatalf("sent while the credential could not be checked: %q", got)
				}
				f.mu.Lock()
				f.credentialCheckErr = nil
				f.mu.Unlock()
			}

			s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}})
			now := time.Now()
			if tc.inDoubt {
				// An uncertain try is checked on its own schedule after the computer returns.
				now = now.Add(time.Minute)
			}
			s.undeliveredPass(ctx, now)
			if got := ownerSends(f); !slices.Equal(got, []string{"other-device"}) {
				t.Fatalf("sent %q", got)
			}
			if rows := assertFailed(s); len(rows) != 1 {
				t.Fatalf("still kept after delivery: %+v", rows)
			}
			again, nextHub := newQuietServiceOn(t, st)
			assertFailed(again)
			path := "/api/v1/assistant/conversations/conv1/undelivered/signed-out"
			rec := httptest.NewRecorder()
			again.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path+"/retry", nil))
			if rec.Code != http.StatusConflict {
				t.Fatalf("retry: %d %s", rec.Code, rec.Body)
			}
			again.undeliveredPass(ctx, time.Now().Add(time.Hour))
			if got := ownerSends(nextHub); len(got) != 0 {
				t.Fatalf("sent after reload and Retry: %q", got)
			}
			rec = httptest.NewRecorder()
			again.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, path, nil))
			if rec.Code != http.StatusOK || len(undeliveredOf(t, again, "conv1")) != 0 {
				t.Fatalf("delete: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// After a day of tries it gives up: the row says failed, nothing more is tried; Retry starts again, Delete removes it.
func TestUndeliveredGivesUpThenRetryOrDelete(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	s.undelivered.mu.Lock()
	s.updateKeptLocked("conv1", "msg-1", func(m *keptMessage) { m.At = time.Now().Add(-undeliveredGiveUp - time.Minute) })
	s.undelivered.mu.Unlock()
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].State != proto.UndeliveredFailed {
		t.Fatalf("after the give-up time: %+v", q)
	}
	if got := ownerSends(f); len(got) != 0 {
		t.Fatalf("sent %q after giving up", got)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/undelivered/msg-1/retry", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].State != proto.UndeliveredWaiting {
		t.Fatalf("after Retry: %+v", q)
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/conv1/undelivered/msg-1", nil)
	req.Header.Set(RoleHeader, "readonly")
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a read-only device deleted it: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/conv1/undelivered/msg-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("after Delete: %+v", q)
	}
}

// A deleted conversation will never take it: it is marked failed at once, not tried for a day.
func TestUndeliveredToAGoneConversationFails(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	failSends(f, &rpc.Error{Code: "conversation_deleted", Message: "deleted"})
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].State != proto.UndeliveredFailed {
		t.Fatalf("after a refusal for good: %+v", q)
	}
}

// A conversation whose runtime reports not_found (including unreadable session data after reload) fails kept messages
// at once instead of retrying for a day (#17176).
func TestUndeliveredToUnreadableConversationFailsAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     *rpc.Error
		wantKey string
	}{
		{
			name:    "session_unreadable",
			err:     &rpc.Error{Code: codeSessionNotFound, Message: "Failed to read session conv1; retry, or load it with session/load", Data: json.RawMessage(`{"delivered":"none","reason":"session_unreadable"}`)},
			wantKey: "assistant-undelivered.unreadable",
		},
		{
			name:    "plain_not_found",
			err:     &rpc.Error{Code: codeSessionNotFound, Message: "session not found"},
			wantKey: "assistant-undelivered.gone",
		},
	} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			t.Run(tc.name+"/"+string(lang), func(t *testing.T) {
				s, f := newQuietServiceOn(t, &memStore{})
				if _, err := s.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
					MachineID: "server", SessionID: "conv1", Lang: string(lang),
					Params: map[string]any{"text": "hello", "client_msg_id": "msg-1"},
				}); err != nil {
					t.Fatal(err)
				}
				failSends(f, tc.err)
				s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
				q := undeliveredOf(t, s, "conv1")
				if len(q) != 1 || q[0].State != proto.UndeliveredFailed {
					t.Fatalf("after %s: %+v", tc.name, q)
				}
				want := i18n.T(lang, tc.wantKey)
				if q[0].Error != want {
					t.Fatalf("error = %q, want %q", q[0].Error, want)
				}
				// No further send attempts on later passes.
				before := sendCalls(f, "msg-1")
				s.undeliveredPass(context.Background(), time.Now().Add(2*time.Hour))
				if after := sendCalls(f, "msg-1"); after != before {
					t.Fatalf("retried failed message: before=%d after=%d", before, after)
				}
			})
		}
	}
}

// conversation_send to a conversation that cannot start keeps the message in its queue instead of failing.
func TestConversationSendToOneThatCannotStartIsQueued(t *testing.T) {
	s, f := newQuietService(t)
	f.mu.Lock()
	f.failAssistant = &rpc.Error{Message: "the launcher did not start, the message was not delivered"} // as the node answers it
	f.mu.Unlock()
	f.known["conv2"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	out, err := s.toolConversationSend(context.Background(), "conv2", []byte(`{"id":"conv1","text":"status?"}`))
	if err != nil {
		t.Fatalf("conversation_send failed instead of queueing: %v", err)
	}
	if s.queuedFor("conv1") != 1 || !strings.Contains(out, "could not take the message now") {
		t.Fatalf("not queued as one that could not go in (%q)", out)
	}
}

// The kept messages reach the rows the hub hands the apps (decorateInventory), and leave them once none is left.
func TestFleetUndeliveredBroadcast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTest(t)
		s, ctx := ft.s, context.Background()
		setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "mac", "conv9" })
		row := proto.Session{SessionID: "conv9", MachineID: "mac", Assistant: true, Cwd: "/home/me/.persona/assistant", Status: proto.StatusOffline}
		ft.d.setSessions("mac", []proto.Session{row})
		s.publish(ctx)
		synctest.Wait()
		if _, err := s.KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{MachineID: "mac", SessionID: "conv9",
			Params: map[string]any{"text": "hello", "client_msg_id": "msg-9"}}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		rows := ft.lastList("mac")
		if len(rows) != 1 || rows[0].Undelivered == nil || len(*rows[0].Undelivered) != 1 || (*rows[0].Undelivered)[0].ID != "msg-9" {
			t.Fatalf("rows %+v", rows)
		}
		s.undeliveredDrop("conv9", "msg-9")
		s.publish(ctx)
		synctest.Wait()
		if rows := ft.lastList("mac"); len(rows) != 1 || rows[0].Undelivered != nil {
			t.Fatalf("still on the row: %+v", rows)
		}
	})
}

// A refusal for good (the manager's own, or a node's with a code) is no passing failure: conversation_send fails and
// nothing is queued.
func TestConversationSendRefusedForGoodIsNotQueued(t *testing.T) {
	for _, refusal := range []error{errors.New("the picked model is gone"), &rpc.Error{Code: "launcher_missing", Message: "no launcher"}} {
		s, f := newQuietService(t)
		f.mu.Lock()
		f.failAssistant = refusal
		f.mu.Unlock()
		f.known["conv2"] = true
		f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
			proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
		if out, err := s.toolConversationSend(context.Background(), "conv2", []byte(`{"id":"conv1","text":"status?"}`)); err == nil {
			t.Fatalf("%v: reported %q", refusal, out)
		}
		if s.queuedFor("conv1") != 0 {
			t.Fatalf("%v: queued", refusal)
		}
	}
}

// --- a try whose outcome is in doubt is never sent again by itself (#10669) ---

// sendCalls counts the session.send calls the node got for the owner's message id, answered or not.
func sendCalls(f *fakeHub, id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		var a map[string]any
		_ = json.Unmarshal(c.Params, &a)
		if c.Method == DeviceSessionSend && a["client_msg_id"] == id {
			n++
		}
	}
	return n
}

// copyOf is what m holds now, as a database left behind by a manager that stopped.
func (m *memStore) copyOf() *memStore {
	c := &memStore{}
	for k, v := range m.RawPrefix("") {
		c.SetRaw(k, slices.Clone(v))
	}
	return c
}

func failPuts(st *memStore, err error) {
	st.FailPuts(err)
}

// stillLooking checks kept message id is waiting to be looked for again, later, never to be sent by itself.
func stillLooking(t *testing.T, s *Service, id string) {
	t.Helper()
	q := undeliveredOf(t, s, "conv1")
	if len(q) != 1 || q[0].ID != id || q[0].State != proto.UndeliveredWaiting || !q[0].inDoubt() || !q[0].NextAt.After(time.Now()) {
		t.Fatalf("not waiting for the next look: %+v", q)
	}
}

// The manager stops during a try. The try's mark was saved before it, so the manager that starts again only looks:
// the line tied to the message's id means it went in; none by the end of the look, the owner decides. The node gets
// the message once either way.
func TestUndeliveredManagerStoppedMidTryOnlyLooks(t *testing.T) {
	for _, landed := range []bool{true, false} {
		st := &memStore{}
		s, f := newQuietServiceOn(t, st)
		keepFor(t, s, "msg-1", "check the backup job")
		var left *memStore
		beforeSend(f, func() { left = st.copyOf() }) // the manager stops while the send is out
		s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		if n := sendCalls(f, "msg-1"); n != 1 || left == nil {
			t.Fatalf("landed=%v: %d sends before the stop", landed, n)
		}
		again, node := newQuietServiceOn(t, left)
		if q := undeliveredOf(t, again, "conv1"); len(q) != 1 || !q[0].inDoubt() {
			t.Fatalf("landed=%v: the try's mark was not saved before it: %+v", landed, q)
		}
		if landed {
			node.mu.Lock()
			node.items = []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check the backup job", ClientMsgID: "msg-1", TS: time.Now()}}
			node.mu.Unlock()
		}
		again.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		if landed {
			if q := undeliveredOf(t, again, "conv1"); len(q) != 0 {
				t.Fatalf("found in the conversation but still kept: %+v", q)
			}
		} else {
			stillLooking(t, again, "msg-1")
			endLook(again, "msg-1")
			again.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
			failedMaybeIn(t, again, "msg-1")
		}
		if n := sendCalls(node, "msg-1"); n != 0 {
			t.Fatalf("landed=%v: sent again %d times after the restart", landed, n)
		}
	}
}

// The manager shuts down during a try (its context ends while the send is out): that is no refusal, the try may have
// gone in. Its mark stays, and the manager that starts again only looks.
func TestUndeliveredShutdownMidTryKeepsTheMark(t *testing.T) {
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	keepFor(t, s, "msg-1", "hello")
	ctx, cancel := context.WithCancel(context.Background())
	f.mu.Lock()
	f.sendHangs = true
	f.mu.Unlock()
	beforeSend(f, cancel)
	s.undeliveredPass(ctx, time.Now().Add(time.Hour))
	again, node := newQuietServiceOn(t, st)
	if q := undeliveredOf(t, again, "conv1"); len(q) != 1 || !q[0].inDoubt() {
		t.Fatalf("a try cut short by the shutdown reads as refused: %+v", q)
	}
	again.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if n := sendCalls(node, "msg-1"); n != 0 {
		t.Fatalf("sent %d times after the restart", n)
	}
}

// The node restarted after a try in doubt and forgot the message's id: its line carries none. The owner's words
// written since the try mean it went in; other words are not it, and by the end of the look the owner decides. The
// node gets the message once either way.
func TestUndeliveredNodeRestartedOnlyTheWordsTell(t *testing.T) {
	for _, line := range []string{"check the backup job", "something else"} {
		s, f := newQuietServiceOn(t, &memStore{})
		keepFor(t, s, "msg-1", "check the backup job")
		tryInDoubt(t, s, f, "msg-1")
		f.mu.Lock()
		f.items = []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: line, TS: time.Now()}}
		f.mu.Unlock()
		s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		if line == "check the backup job" {
			if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
				t.Fatalf("its words are in the conversation but it is still kept: %+v", q)
			}
		} else {
			stillLooking(t, s, "msg-1")
			endLook(s, "msg-1")
			s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
			failedMaybeIn(t, s, "msg-1")
		}
		if n := sendCalls(f, "msg-1"); n != 1 {
			t.Fatalf("line %q: sent %d times", line, n)
		}
	}
}

// The transcript cannot be read after the hub's own first try was in doubt: a read that fails says nothing about
// whether it went in. The message is not sent; it is looked for while the look lasts, then the owner decides.
func TestUndeliveredUnreadableTranscriptIsNotSentAgain(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepUnknown(t, s, "msg-1", "check the backup job", time.Now().Add(-time.Minute))
	f.mu.Lock()
	f.itemsFail = 1000
	f.mu.Unlock()
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	stillLooking(t, s, "msg-1")
	endLook(s, "msg-1")
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	failedMaybeIn(t, s, "msg-1")
	if n := sendCalls(f, "msg-1"); n != 0 {
		t.Fatalf("sent %d times though the transcript could not be read", n)
	}
}

// The line comes late: the try in doubt is not in the conversation right after it, but is at the next look, within
// the look's time. It went in, and is sent no second time. A conversation seen running meanwhile does not hurry the
// look.
func TestUndeliveredLateLineIsFoundWithinTheLook(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	tryInDoubt(t, s, f, "msg-1")
	next := undeliveredOf(t, s, "conv1")[0].NextAt
	s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}})
	if q := undeliveredOf(t, s, "conv1"); !q[0].NextAt.Equal(next) {
		t.Fatalf("a try in doubt was moved up to %v from %v", q[0].NextAt, next)
	}
	f.mu.Lock()
	f.items = []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello", ClientMsgID: "msg-1", TS: time.Now()}}
	f.mu.Unlock()
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept after its line came: %+v", q)
	}
	if n := sendCalls(f, "msg-1"); n != 1 {
		t.Fatalf("sent %d times", n)
	}
}

// Pictures only, no words: once the node forgot the id there is nothing to know its line by, and a line of the
// owner's without words is not taken for it. It is not sent again; by the end of the look the owner decides.
func TestUndeliveredPicturesOnlyInDoubtIsNotSentAgain(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	pictures := []any{map[string]any{"mime": "image/png", "data": "iVBORw0KGgo="}}
	if _, err := s.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"images": pictures, "client_msg_id": "msg-1"}, Human: true}); err != nil {
		t.Fatal(err)
	}
	tryInDoubt(t, s, f, "msg-1")
	f.mu.Lock()
	f.items = []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindImage, TS: time.Now()},
		{ID: "u2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "", TS: time.Now()}}
	f.mu.Unlock()
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	stillLooking(t, s, "msg-1")
	endLook(s, "msg-1")
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	failedMaybeIn(t, s, "msg-1")
	if n := sendCalls(f, "msg-1"); n != 1 {
		t.Fatalf("sent %d times", n)
	}
}

// The try's mark cannot be saved (the database is away): no try is made, since a manager stopped during it would not
// know to look. Once saving works again, the message goes, once.
func TestUndeliveredTryNotMarkedIsNotMade(t *testing.T) {
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	keepFor(t, s, "msg-1", "hello")
	failPuts(st, errors.New("the database is away"))
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if n := sendCalls(f, "msg-1"); n != 0 {
		t.Fatalf("sent %d times without its mark saved", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].State != proto.UndeliveredWaiting || !q[0].TriedAt.IsZero() || !q[0].NextAt.After(time.Now()) {
		t.Fatalf("after a try that was not made: %+v", q)
	}
	failPuts(st, nil)
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if n := sendCalls(f, "msg-1"); n != 1 {
		t.Fatalf("sent %d times once the mark saved", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept: %+v", q)
	}
}

// After a try in doubt the owner looked at the conversation and pressed Retry: it is sent, not failed again at once.
// A Retry that could not be saved says so and changes nothing. A try of the Retry's own in doubt is again only looked
// for, then the owner decides again.
func TestUndeliveredOwnerRetryAfterDoubtSends(t *testing.T) {
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	keepFor(t, s, "msg-1", "hello")
	tryInDoubt(t, s, f, "msg-1")
	endLook(s, "msg-1")
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	failedMaybeIn(t, s, "msg-1")

	failPuts(st, errors.New("the database is away"))
	if code := ownerRetry(s, "msg-1"); code != http.StatusInternalServerError {
		t.Fatalf("a Retry that was not saved answered %d", code)
	}
	failedMaybeIn(t, s, "msg-1")
	failPuts(st, nil)

	if code := ownerRetry(s, "msg-1"); code != http.StatusOK {
		t.Fatalf("retry: %d", code)
	}
	failSends(f, rpc.ErrDropped) // the Retry's own try is in doubt too
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	failSends(f, nil)
	if n := sendCalls(f, "msg-1"); n != 2 {
		t.Fatalf("the owner's Retry sent %d times in all, want 2", n)
	}
	stillLooking(t, s, "msg-1")
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	endLook(s, "msg-1")
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	failedMaybeIn(t, s, "msg-1")
	if n := sendCalls(f, "msg-1"); n != 2 {
		t.Fatalf("the Retry's try in doubt was sent again: %d sends", n)
	}

	if code := ownerRetry(s, "msg-1"); code != http.StatusOK {
		t.Fatalf("retry: %d", code)
	}
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if n := sendCalls(f, "msg-1"); n != 3 {
		t.Fatalf("the second Retry sent %d times in all, want 3", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept after it went in: %+v", q)
	}
}

// A try refused before anything was typed (the launcher did not start) is no doubt: it is tried again by itself and
// goes in at the next try.
func TestUndeliveredNothingTypedIsTriedAgainByItself(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	keepFor(t, s, "msg-1", "hello")
	failSends(f, errors.New("the launcher did not start (16.6s), the message was not delivered"))
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].State != proto.UndeliveredWaiting || q[0].inDoubt() {
		t.Fatalf("after a refused try: %+v", q)
	}
	failSends(f, nil)
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if n := sendCalls(f, "msg-1"); n != 2 {
		t.Fatalf("sent %d times, want the refused try and the one that went in", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept: %+v", q)
	}
}

// A try that fails before session.send (SendParams cannot read the deletion ledger in time) typed nothing, even with an
// error that reads like a timeout: it is no doubt. Its mark is cleared, it is tried again by itself, and the node gets
// the message once.
func TestUndeliveredFailureBeforeTheSendIsNoDoubt(t *testing.T) {
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	keepFor(t, s, "msg-1", "hello")
	// A non-durable store caches the ledger's first read: make the next one fail.
	s.deletedConversations.mu.Lock()
	s.deletedConversations.loaded, s.deletedConversations.rows = false, nil
	s.deletedConversations.mu.Unlock()
	st.FailKey(deletedConversationsKey, context.DeadlineExceeded)
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if n := sendCalls(f, "msg-1"); n != 0 {
		t.Fatalf("session.send was reached %d times", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].State != proto.UndeliveredWaiting || q[0].inDoubt() || !q[0].TriedAt.IsZero() {
		t.Fatalf("a failure before the send was taken as a try in doubt: %+v", q)
	}
	st.FailKey(deletedConversationsKey, nil)
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if n := sendCalls(f, "msg-1"); n != 1 {
		t.Fatalf("sent %d times, want once", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept: %+v", q)
	}
}

// failBeforeSend has every try fail in SendParams, before session.send, with err (the computer away, as the deletion
// ledger cannot be read in time); nil lets tries through again. A non-durable store caches the ledger's first read,
// so the cache is dropped first.
func failBeforeSend(s *Service, st *memStore, err error) {
	s.deletedConversations.mu.Lock()
	s.deletedConversations.loaded, s.deletedConversations.rows = false, nil
	s.deletedConversations.mu.Unlock()
	st.FailKey(deletedConversationsKey, err)
}

// failedAfterDoubt leaves kept message id failed after a try in doubt that began at started, for the owner's Retry.
func failedAfterDoubt(t *testing.T, s *Service, f *fakeHub, id string, started time.Time) {
	t.Helper()
	tryInDoubt(t, s, f, id)
	s.undelivered.mu.Lock()
	s.updateKeptLocked("conv1", id, func(m *keptMessage) { m.TriedAt = started })
	s.undelivered.mu.Unlock()
	endLook(s, id)
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	failedMaybeIn(t, s, id)
}

// The owner pressed Retry after a try in doubt while the computer was still away: the Retry's try failed before
// session.send. Once the computer is back, the earlier try is still looked for first: its line there (the node kept
// the id) means it went in and nothing is sent; no line, and the Retry sends it.
func TestUndeliveredRetryWhileAwayLooksFirstWhenBack(t *testing.T) {
	for _, landed := range []bool{true, false} {
		st := &memStore{}
		s, f := newQuietServiceOn(t, st)
		keepFor(t, s, "msg-1", "check the backup job")
		failedAfterDoubt(t, s, f, "msg-1", time.Now().Add(-time.Minute))
		if code := ownerRetry(s, "msg-1"); code != http.StatusOK {
			t.Fatalf("retry: %d", code)
		}
		failBeforeSend(s, st, errors.New("the computer is not connected"))
		f.mu.Lock()
		f.itemsFail = 1000 // away: nothing can be read either
		f.mu.Unlock()
		s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].State != proto.UndeliveredWaiting || q[0].inDoubt() || q[0].TriedAt.IsZero() {
			t.Fatalf("landed=%v: after the Retry's try failed before the send: %+v", landed, q)
		}
		failBeforeSend(s, st, nil) // the computer is back
		f.mu.Lock()
		f.itemsFail = 0
		if landed {
			f.items = []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check the backup job", ClientMsgID: "msg-1", TS: time.Now().Add(-time.Minute)}}
		}
		f.mu.Unlock()
		s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
			t.Fatalf("landed=%v: still kept once the computer was back: %+v", landed, q)
		}
		want := 2 // the try in doubt, then the Retry's
		if landed {
			want = 1
		}
		if n := sendCalls(f, "msg-1"); n != want {
			t.Fatalf("landed=%v: sent %d times, want %d", landed, n, want)
		}
	}
}

// The Retry's own try is in doubt too, or the manager stops during it: the look still goes from the first try in
// doubt, so that try's line, written minutes before the Retry and no longer tied to its id (the node restarted), is
// found by its words and nothing more is sent.
func TestUndeliveredRetryInDoubtLooksFromTheFirstTry(t *testing.T) {
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	keepFor(t, s, "msg-1", "check the backup job")
	first := time.Now().Add(-5 * time.Minute).UTC()
	failedAfterDoubt(t, s, f, "msg-1", first)
	if code := ownerRetry(s, "msg-1"); code != http.StatusOK {
		t.Fatalf("retry: %d", code)
	}
	var left *memStore
	beforeSend(f, func() { left = st.copyOf() })
	failSends(f, rpc.ErrDropped)
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	failSends(f, nil)
	if n := sendCalls(f, "msg-1"); n != 2 {
		t.Fatalf("the Retry sent %d times in all, want 2", n)
	}
	if left == nil {
		t.Fatal("the Retry's try did not reach the send")
	}
	stopped, _ := newQuietServiceOn(t, left)
	if q := undeliveredOf(t, stopped, "conv1"); len(q) != 1 || !q[0].inDoubt() || !q[0].TriedAt.Equal(first) {
		t.Fatalf("a manager stopped during the Retry's try finds %+v, want it in doubt since %v", q, first)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || !q[0].inDoubt() || !q[0].TriedAt.Equal(first) {
		t.Fatalf("after the Retry's try in doubt: %+v, want it looked for since %v", q, first)
	}
	f.mu.Lock()
	f.items = []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check the backup job", TS: first.Add(time.Second)}}
	f.mu.Unlock()
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("the first try's line is there but it is still kept: %+v", q)
	}
	if n := sendCalls(f, "msg-1"); n != 2 {
		t.Fatalf("sent %d times, want 2", n)
	}
}

// A conversation at work whose task-follow-up role changed refuses the owner's message (CodeConversationBusy, nothing
// typed). The hub keeps it; it says it waits for the work to end, a session list that still shows the conversation
// working does not wake it, one that shows it settled sends it at once, and the send resolves the role again then
// (supervision_instructions), so the message never runs on the old role.
func TestUndeliveredBusyRoleChangeWaitsForTheWorkToEnd(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	kept, err := s.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "where are we?", "client_msg_id": "msg-busy"}, Human: true, Code: assistantwire.CodeConversationBusy})
	if err != nil {
		t.Fatal(err)
	}
	saysBusy := false
	for _, l := range []string{"en", "zh-Hans", "ja"} {
		saysBusy = saysBusy || kept.Error == i18n.T(i18n.Lang(l), "assistant-undelivered.busy")
	}
	if kept.State != proto.UndeliveredWaiting || !saysBusy {
		t.Fatalf("kept as %+v, want waiting with the busy reason", kept)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || !q[0].WaitIdle {
		t.Fatalf("kept %+v, want it waiting for the work to end", q)
	}
	working := DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}}
	s.undeliveredSeen(working)
	s.undeliveredPass(context.Background(), time.Now())
	if got := ownerSends(f); len(got) != 0 {
		t.Fatalf("sent %q while the conversation still works", got)
	}
	// A due try that is refused busy again keeps waiting for the work to end.
	failSends(f, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy"})
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || !q[0].WaitIdle || q[0].State != proto.UndeliveredWaiting || q[0].inDoubt() {
		t.Fatalf("after a busy try: %+v", q)
	}
	failSends(f, nil)
	s.undeliveredSeen(working)
	s.undeliveredPass(context.Background(), time.Now())
	if n := sendCalls(f, "msg-busy"); n != 1 {
		t.Fatalf("%d tries, want only the busy one while it works", n)
	}
	s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}})
	s.undeliveredPass(context.Background(), time.Now())
	if n := sendCalls(f, "msg-busy"); n != 2 {
		t.Fatalf("%d tries, want it sent once the conversation settled", n)
	}
	f.mu.Lock()
	sent := f.agentSent[len(f.agentSent)-1]
	f.mu.Unlock()
	if _, resolved := sent["supervision_instructions"]; !resolved {
		t.Fatalf("sent %+v without the role resolved at send time", sent)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept: %+v", q)
	}
}

// A conversation compacting its context refuses the owner's message (CodeConversationCompacting, nothing typed).
// While CompactionRunning is observed, undeliveredSeen does not wake it, undeliveredPass skips 15s polling and keeps
// only the low-frequency fallback, and a fallback refusal with CodeConversationCompacting does not inflate backoff
// Attempts. Once sessions.changed leaves CompactionRunning (whether CompactionDone or CompactionFailed), delivery
// wakes immediately and re-runs messageParams for a fresh post-compaction snapshot.
func TestUndeliveredCompactingWaitsAndWakesOnDoneOrFailed(t *testing.T) {
	for _, finalState := range []string{proto.CompactionDone, proto.CompactionFailed} {
		t.Run(finalState, func(t *testing.T) {
			s, f := newQuietServiceOn(t, &memStore{})
			kept, err := s.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
				MachineID: "server", SessionID: "conv1",
				Params: map[string]any{"text": "after compact", "client_msg_id": "msg-compact"},
				Human:  true, Code: assistantwire.CodeConversationCompacting,
			})
			if err != nil {
				t.Fatal(err)
			}
			saysCompacting := false
			for _, l := range []string{"en", "zh-Hans", "ja"} {
				saysCompacting = saysCompacting || kept.Error == i18n.T(i18n.Lang(l), "assistant-undelivered.compacting")
			}
			if kept.State != proto.UndeliveredWaiting || !saysCompacting {
				t.Fatalf("kept as %+v, want waiting with compacting reason", kept)
			}
			q := undeliveredOf(t, s, "conv1")
			if len(q) != 1 || !q[0].WaitCompaction || q[0].Attempts != 1 {
				t.Fatalf("kept %+v, want WaitCompaction=true Attempts=1", q)
			}
			// While CompactionRunning, undeliveredSeen does not wake it and 15s ticks do not poll session.send.
			running := DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
				SessionID:  "conv1",
				Status:     proto.StatusIdle,
				Compaction: &proto.Compaction{State: proto.CompactionRunning},
			}}}
			s.undeliveredSeen(running)
			s.undeliveredPass(context.Background(), time.Now().Add(15*time.Second))
			s.undeliveredPass(context.Background(), time.Now().Add(30*time.Second))
			if got := ownerSends(f); len(got) != 0 {
				t.Fatalf("sent %q while compaction still running within fallback window", got)
			}
			// Fallback probe after 60s when still compacting keeps WaitCompaction=true without inflating Attempts.
			failSends(f, &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: "still compacting"})
			s.undeliveredPass(context.Background(), time.Now().Add(undeliveredCompactionFallback+time.Second))
			q = undeliveredOf(t, s, "conv1")
			if len(q) != 1 || !q[0].WaitCompaction || q[0].Attempts != 1 || q[0].State != proto.UndeliveredWaiting || q[0].inDoubt() {
				t.Fatalf("after compacting fallback try: %+v (want WaitCompaction=true, Attempts still 1)", q)
			}
			if n := sendCalls(f, "msg-compact"); n != 1 {
				t.Fatalf("tries = %d, want 1 fallback try", n)
			}
			// Still running after fallback: no immediate re-try.
			failSends(f, nil)
			s.undeliveredSeen(running)
			s.undeliveredPass(context.Background(), time.Now().Add(15*time.Second))
			if n := sendCalls(f, "msg-compact"); n != 1 {
				t.Fatalf("tries = %d, want no retry while still CompactionRunning", n)
			}
			// Compaction settles (done or failed): undeliveredSeen wakes it immediately and deliverKept runs messageParams.
			s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
				SessionID:  "conv1",
				Status:     proto.StatusIdle,
				Compaction: &proto.Compaction{State: finalState},
			}}})
			if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].WaitCompaction {
				t.Fatalf("after compaction %s: %+v, want WaitCompaction cleared", finalState, q)
			}
			s.undeliveredPass(context.Background(), time.Now())
			if n := sendCalls(f, "msg-compact"); n != 2 {
				t.Fatalf("tries = %d, want immediate delivery after compaction %s", n, finalState)
			}
			f.mu.Lock()
			sent := f.agentSent[len(f.agentSent)-1]
			f.mu.Unlock()
			if _, resolved := sent["supervision_instructions"]; !resolved {
				t.Fatalf("sent %+v without fresh messageParams resolved after compaction", sent)
			}
			if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
				t.Fatalf("still kept after delivery: %+v", q)
			}
		})
	}
}

// A compaction that settles while the conversation stays idle is a change on the session list (#18881): lists that
// keep showing it compacting do not wake the kept message, the first settled list does, and settled lists that repeat
// after a refused try leave it to the backoff (#17094).
func TestUndeliveredSettledCompactionWakesOnceWhileIdle(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	mustKeep(t, s, "conv1", "msg-compact", "after compact", assistantwire.CodeConversationCompacting)
	list := func(state string) DeviceSessions {
		return DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
			SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: state},
		}}}
	}
	for range 5 {
		s.undeliveredSeen(list(proto.CompactionRunning))
		s.undeliveredPass(context.Background(), time.Now())
	}
	if n := sendCalls(f, "msg-compact"); n != 0 {
		t.Fatalf("%d tries while the list still showed it compacting, want none", n)
	}
	failSends(f, &rpc.Error{Code: "agent_error", Message: "Failed to read session conv1"})
	s.undeliveredSeen(list(proto.CompactionDone))
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].WaitCompaction {
		t.Fatalf("after the first settled list: %+v, want WaitCompaction cleared", q)
	}
	s.undeliveredPass(context.Background(), time.Now())
	if n := sendCalls(f, "msg-compact"); n != 1 {
		t.Fatalf("%d tries, want one as soon as the compaction settled", n)
	}
	for range 10 {
		s.undeliveredSeen(list(proto.CompactionDone))
		s.undeliveredPass(context.Background(), time.Now())
	}
	if n := sendCalls(f, "msg-compact"); n != 1 {
		t.Fatalf("%d tries from settled lists that showed nothing new, want the backoff to decide", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 1 || q[0].State != proto.UndeliveredWaiting {
		t.Fatalf("after the refused try: %+v, want it still kept and waiting", q)
	}
}

// When both an owner's queued undelivered message and a background relay are waiting on a conversation after
// compaction settles, drainRelays yields to the owner's message first, and the relay drains right after the
// owner's queue empties (never starved or dropped).
func TestUndeliveredPrioritizedOverRelaysAfterCompaction(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	stopHolds(t, s)
	idle := proto.Session{
		SessionID:  "conv1",
		MachineID:  "server",
		Assistant:  true,
		Status:     proto.StatusIdle,
		Compaction: &proto.Compaction{State: proto.CompactionDone},
	}
	f.mu.Lock()
	f.sessions = map[string][]proto.Session{"server": {idle}}
	f.mu.Unlock()

	mustKeep(t, s, "conv1", "msg-owner", "owner-first", assistantwire.CodeConversationCompacting)
	s.queueRelay("conv1", relayMsg{From: "c2", FromTitle: "Worker", Tool: "conversation_send", Text: "relay-second", At: time.Now().UTC()})

	// SessionsChanged calls drainRelays before undeliveredSeen: drainRelays must yield while undelivered is waiting.
	s.SessionsChanged(context.Background(), DeviceSessions{MachineID: "server", Sessions: []proto.Session{idle}})
	if got := f.sentTo("conv1"); got != 0 {
		t.Fatalf("drainRelays sent %d relay(s) ahead of waiting owner undelivered message", got)
	}

	// Now undeliveredPass delivers the owner message first, then triggers relay drain.
	s.undeliveredPass(context.Background(), time.Now())
	if got := ownerSends(f); len(got) != 1 || got[0] != "msg-owner" {
		t.Fatalf("owner sends = %q, want owner message delivered first", got)
	}
	waitFor(t, "relay to drain after owner undelivered message", func() bool {
		return f.sentTo("conv1") == 1 && s.queuedFor("conv1") == 0
	})
	f.mu.Lock()
	relayText, _ := f.sends[0]["text"].(string)
	f.mu.Unlock()
	if !strings.Contains(relayText, "relay-second") {
		t.Fatalf("relay delivered text = %q, want relay-second", relayText)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("owner undelivered queue not empty: %+v", q)
	}
	if n := s.queuedFor("conv1"); n != 0 {
		t.Fatalf("relay queue still has %d message(s)", n)
	}
}

// Deleting a kept message while waiting on compaction withdraws it cleanly (never sent once compaction finishes);
// attempting DELETE while a delivery is in flight returns 409 to prevent double delivery.
func TestUndeliveredDeleteDuringCompactionAndWhileSending(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	mustKeep(t, s, "conv1", "msg-del", "withdraw-me", assistantwire.CodeConversationCompacting)
	// DELETE while waiting on compaction succeeds.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/conv1/undelivered/msg-del", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete while waiting: %d %s, want 200", rec.Code, rec.Body)
	}
	s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID:  "conv1",
		Status:     proto.StatusIdle,
		Compaction: &proto.Compaction{State: proto.CompactionDone},
	}}})
	s.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
	if got := ownerSends(f); len(got) != 0 {
		t.Fatalf("sent %q after DELETE withdrawal", got)
	}

	// Keep another message and block session.send so DELETE arrives while b.sending["conv1"] is true.
	mustKeep(t, s, "conv1", "msg-flight", "in-flight", assistantwire.CodeConversationCompacting)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	f.mu.Lock()
	f.beforeSend = func() {
		once.Do(func() { close(started) })
		<-release
	}
	f.mu.Unlock()

	s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID:  "conv1",
		Status:     proto.StatusIdle,
		Compaction: &proto.Compaction{State: proto.CompactionDone},
	}}})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.undeliveredPass(context.Background(), time.Now())
	}()
	<-started

	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/conv1/undelivered/msg-flight", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete while sending: %d %s, want 409", rec.Code, rec.Body)
	}
	close(release)
	wg.Wait()
	if n := sendCalls(f, "msg-flight"); n != 1 {
		t.Fatalf("in-flight send calls = %d, want 1", n)
	}
	if q := undeliveredOf(t, s, "conv1"); len(q) != 0 {
		t.Fatalf("still kept after in-flight send completed: %+v", q)
	}
}

func mustKeep(t *testing.T, s *Service, sid, id, text, code string) proto.UndeliveredMessage {
	t.Helper()
	m, err := s.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: sid, Params: map[string]any{"text": text, "client_msg_id": id}, Human: true, Lang: "en", Code: code,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestUndeliveredQueuedFlagDistinguishesActiveQueueFromFailures(t *testing.T) {
	s, f := newQuietServiceOn(t, &memStore{})
	ctx := context.Background()
	if m := mustKeep(t, s, "conv-busy", "msg-q-busy", "busy msg", assistantwire.CodeConversationBusy); !m.Queued || m.State != proto.UndeliveredWaiting {
		t.Fatalf("busy kept = %+v, want Queued=true waiting", m)
	}
	if m := mustKeep(t, s, "conv-busy", "msg-q-behind", "second msg", assistantwire.CodeUndeliveredAhead); !m.Queued || m.State != proto.UndeliveredWaiting {
		t.Fatalf("behind kept = %+v, want Queued=true waiting", m)
	}
	if m := mustKeep(t, s, "conv-comp", "msg-q-comp", "comp msg", assistantwire.CodeConversationCompacting); !m.Queued || m.State != proto.UndeliveredWaiting {
		t.Fatalf("compacting kept = %+v, want Queued=true waiting", m)
	}
	if m := mustKeep(t, s, "conv-off", "msg-q-off", "off msg", "machine_offline"); m.Queued || m.State != proto.UndeliveredWaiting {
		t.Fatalf("offline kept = %+v, want Queued=false waiting", m)
	}
	failSends(f, &rpc.Error{Code: "machine_offline", Message: "offline"})
	s.undeliveredPass(ctx, time.Now().Add(time.Hour))
	q := undeliveredOf(t, s, "conv-busy")
	if len(q) != 2 || q[0].wire().Queued {
		t.Fatalf("after offline retry: %+v", q)
	}
}

func TestUndeliveredBackgroundTasksWakeAndStopAndSend(t *testing.T) {
	ctx, started := context.Background(), time.Now().UTC().Add(-12*time.Minute).Truncate(time.Second)
	s, f := newQuietServiceOn(t, &memStore{})
	kept, err := s.KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1", Params: map[string]any{"text": "hello", "client_msg_id": "msg-bg"},
		Human: true, Lang: "en", Code: assistantwire.CodeConversationBusy, Blocker: proto.UndeliveredBlockerBackgroundTasks,
		BackgroundTasks: []proto.BlockingBackgroundTask{{Description: "sleep 4200", StartedAt: started}}, BackgroundTasksCount: 1,
	})
	if err != nil || !kept.Queued || kept.Blocker != proto.UndeliveredBlockerBackgroundTasks || !strings.Contains(kept.Error, "sleep 4200") || !strings.Contains(kept.Error, "12 min") {
		t.Fatalf("kept = %+v (%v)", kept, err)
	}
	s.undeliveredSeen(DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle, Background: []proto.BackgroundTask{{ID: "bg1", Kind: proto.BackgroundTaskKindShell, Description: "sleep 4200", StartedAt: started}}}}})
	s.undeliveredPass(ctx, time.Now())
	if got := ownerSends(f); len(got) != 0 {
		t.Fatalf("sent while background task still running: %v", got)
	}
	// Owner stop-background-and-send calls assistant.stop_background_tasks and forwards stopped_background_tasks.
	f.mu.Lock()
	f.nodes = map[string]nodeAnswer{assistantwire.DeviceAssistantStopBackgroundTasks: func(string, json.RawMessage) (any, error) {
		return assistantwire.StopBackgroundTasksResult{StoppedTasks: []string{"sleep 4200"}}, nil
	}}
	f.mu.Unlock()
	roRec := httptest.NewRecorder()
	roReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/undelivered/msg-bg/stop-background-and-send", nil)
	roReq.Header.Set("X-Persona-Role", "read")
	s.ServeHTTP(roRec, roReq)
	if roRec.Code != http.StatusForbidden {
		t.Fatalf("read-only stop = %d, want 403", roRec.Code)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/undelivered/msg-bg/stop-background-and-send", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	s.undeliveredPass(ctx, time.Now())
	f.mu.Lock()
	sent := f.agentSent[len(f.agentSent)-1]
	f.mu.Unlock()
	if got, _ := sent["stopped_background_tasks"].([]any); len(got) != 1 || got[0] != "sleep 4200" {
		t.Fatalf("stopped_background_tasks = %#v", sent["stopped_background_tasks"])
	}
	// Assistant conversation with background tasks projects as StateWorking + BackgroundWorking without blocking scheduled runs.
	decorated := s.decorateInventory("server", []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle, Background: []proto.BackgroundTask{{ID: "bg1", Kind: proto.BackgroundTaskKindShell, Description: "sleep 4200", StartedAt: started}}}}, true)
	if len(decorated) != 1 || decorated[0].State != proto.StateWorking || !decorated[0].BackgroundWorking {
		t.Fatalf("decorated = %+v", decorated)
	}
	f.setSessions("server", decorated[0])
	if s.schedule().SessionBusy(ctx, "server", "conv1") {
		t.Fatal("background-only assistant conversation must not block scheduled runs")
	}
}
