//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/handoffstats"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func postQuietHTTP(s *Service, id, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/"+id+"/quiet-messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestQuietMessagesHTTPBasicMainAliasAndOwnerDrain(t *testing.T) {
	st, _ := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	now := time.Now().UTC().Truncate(time.Hour) // relay_later.go prunes on the real clock (#29507)
	s.quietMessages.SetClock(func() time.Time { return now })

	f.setSessions("server",
		proto.Session{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
		proto.Session{SessionID: "lead-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Release Lead"},
		proto.Session{SessionID: "ext-sess-1", MachineID: "workstation", Assistant: false, Status: proto.StatusIdle, Title: "Migration Audit"},
	)
	f.devices = append(f.devices, Device{ID: "workstation", Online: true})
	f.sessions["workstation"] = []proto.Session{
		{SessionID: "ext-sess-1", MachineID: "workstation", Assistant: false, Status: proto.StatusIdle, Title: "Migration Audit"},
	}
	setSettings(t, s, func(v *Settings) {
		v.Main = "main-1"
		v.MachineID = "server"
	})

	// Post to "main" alias with from_session (omitting from_title so it picks up live session title).
	rec := postQuietHTTP(s, "main", `{
		"text": "Audit complete.\u0007\r\nSaved to docs/notes.md.",
		"from_session": {"machine_id": "workstation", "session_id": "ext-sess-1"},
		"idempotency_key": "audit-20261204-01"
	}`, map[string]string{RoleHeader: roleFull})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var receipt assistantwire.QuietMessageReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if !receipt.Kept || receipt.Deduplicated || receipt.ConversationID != "main-1" || receipt.QueuedCount != 1 {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	wantExp := now.Add(relayLaterKeep).Format(time.RFC3339)
	if receipt.ExpiresAt != wantExp {
		t.Fatalf("expires_at = %q, want %q", receipt.ExpiresAt, wantExp)
	}
	// Never wakes the model or sends to the node.
	if f.sentTo("main-1") != 0 {
		t.Fatalf("quiet message woke receiver: sends=%d", f.sentTo("main-1"))
	}
	// Stored in relayState.Later with strict external provenance and sanitized text.
	kept := laterFor(s, "main-1")
	if len(kept) != 1 {
		t.Fatalf("later count = %d, want 1", len(kept))
	}
	if kept[0].Tool != externalQuietTool || kept[0].From != "workstation/ext-sess-1" || kept[0].FromTitle != "Migration Audit" {
		t.Fatalf("unexpected relayMsg: %+v", kept[0])
	}
	if kept[0].Text != "Audit complete.\nSaved to docs/notes.md." {
		t.Fatalf("sanitized text = %q", kept[0].Text)
	}
	if src := kept[0].source(); src == nil || src.Kind != proto.SourceNotice || src.Title != "Migration Audit" {
		t.Fatalf("external quiet source = %+v, want SourceNotice", src)
	}
	// Composer queue strip displays it immediately via published snapshot.
	if got := snapshotQueuedFor(f.lastSnapshot(), "main-1"); len(got) != 1 || !strings.Contains(got[0], "Migration Audit") {
		t.Fatalf("snapshot queued = %v", got)
	}

	// Owner send drains the external note with external framing, then clears Later on delivery confirmation.
	sent, err := requestSendParams(t, s, "server", "main-1", map[string]any{
		"text":          "What happened while I was away?",
		"client_msg_id": "owner-quiet-1",
	})
	if err != nil {
		t.Fatalf("MethodSendParams: %v", err)
	}
	payload, _ := sent["text"].(string)
	if !strings.Contains(payload, "外部来源") || !strings.Contains(payload, "非用户本人直接发言") ||
		!strings.Contains(payload, "workstation/ext-sess-1") || !strings.Contains(payload, "Audit complete.") {
		t.Fatalf("owner drain payload missing external provenance:\n%s", payload)
	}
	s.ConversationSent(context.Background(), ConversationSent{
		MachineID:   "server",
		SessionID:   "main-1",
		ClientMsgID: "owner-quiet-1",
		Outcome:     assistantwire.ConversationDelivered,
	})
	if len(laterFor(s, "main-1")) != 0 {
		t.Fatalf("expected Later to drain after ConversationDelivered")
	}

	// Re-sending the same idempotency_key within 10 minutes after consumption deduplicates without re-queueing!
	now = now.Add(2 * time.Minute)
	recDup := postQuietHTTP(s, "main", `{
		"text": "Audit complete.",
		"idempotency_key": "audit-20261204-01"
	}`, map[string]string{RoleHeader: roleFull})
	if recDup.Code != http.StatusOK {
		t.Fatalf("post-consume dedup status = %d, body = %s", recDup.Code, recDup.Body.String())
	}
	var dupReceipt assistantwire.QuietMessageReceipt
	_ = json.Unmarshal(recDup.Body.Bytes(), &dupReceipt)
	if !dupReceipt.Kept || !dupReceipt.Deduplicated || dupReceipt.QueuedCount != 0 {
		t.Fatalf("post-consume dedup receipt = %+v", dupReceipt)
	}
	if len(laterFor(s, "main-1")) != 0 {
		t.Fatal("post-consume duplicate must not re-queue")
	}
}

func TestQuietMessagesDedupWhileQueuedPreservesQueuedAt(t *testing.T) {
	st, _ := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	now := time.Now().UTC().Truncate(time.Hour)
	s.quietMessages.SetClock(func() time.Time { return now })
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})

	r1 := postQuietHTTP(s, "conv1", `{"text":"First","idempotency_key":"k-1"}`, map[string]string{RoleHeader: roleFull})
	if r1.Code != http.StatusAccepted {
		t.Fatalf("first status = %d %s", r1.Code, r1.Body.String())
	}
	var rec1 assistantwire.QuietMessageReceipt
	_ = json.Unmarshal(r1.Body.Bytes(), &rec1)

	now = now.Add(30 * time.Minute)
	r2 := postQuietHTTP(s, "conv1", `{"text":"First retry","idempotency_key":"k-1"}`, map[string]string{RoleHeader: roleFull})
	if r2.Code != http.StatusOK {
		t.Fatalf("dup status = %d %s", r2.Code, r2.Body.String())
	}
	var rec2 assistantwire.QuietMessageReceipt
	_ = json.Unmarshal(r2.Body.Bytes(), &rec2)
	if !rec2.Deduplicated || rec2.QueuedCount != 1 || rec2.ExpiresAt != rec1.ExpiresAt {
		t.Fatalf("dup receipt = %+v, want expires_at=%s", rec2, rec1.ExpiresAt)
	}
	if len(laterFor(s, "conv1")) != 1 {
		t.Fatalf("duplicate added extra entry: %d", len(laterFor(s, "conv1")))
	}
}

func TestQuietMessagesExternalSubQuotaNeverCrowdsOutInternal(t *testing.T) {
	st, _ := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	now := time.Now().UTC().Truncate(time.Hour)
	s.quietMessages.SetClock(func() time.Time { return now })
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})

	// Seed 10 internal relays: 5 conversation_send + 5 DeferredWake.
	for i := 0; i < 5; i++ {
		if _, ok := s.keepRelayLater("conv1", relayMsg{
			From: "conv-int", FromTitle: "Lead", Tool: "conversation_send",
			Text: fmt.Sprintf("internal-%d", i), At: now,
		}); !ok {
			t.Fatal("keepRelayLater internal failed")
		}
		if _, ok := s.keepRelayLater("conv1", relayMsg{
			From: "conv-fanout", FromTitle: "Fanout", Tool: "conversation_send",
			Text: fmt.Sprintf("deferred-%d", i), At: now, DeferredWake: true,
		}); !ok {
			t.Fatal("keepRelayLater deferred failed")
		}
	}

	// Post 14 external notes (use distinct callers so rate limit doesn't fire before sub-quota test).
	for i := 0; i < 14; i++ {
		hdr := map[string]string{RoleHeader: roleFull, assistantwire.DeviceIDHeader: fmt.Sprintf("dev-%d", i)}
		rec := postQuietHTTP(s, "conv1", fmt.Sprintf(`{"text":"ext-%d"}`, i), hdr)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("ext-%d status = %d %s", i, rec.Code, rec.Body.String())
		}
	}

	q := laterFor(s, "conv1")
	if len(q) != relayLaterMax {
		t.Fatalf("total len = %d, want %d", len(q), relayLaterMax)
	}
	intCount, defCount, extCount := 0, 0, 0
	var extTexts []string
	for _, m := range q {
		switch {
		case m.Tool == externalQuietTool:
			extCount++
			extTexts = append(extTexts, m.Text)
		case m.DeferredWake:
			defCount++
		default:
			intCount++
		}
	}
	if intCount != 5 || defCount != 5 || extCount != relayLaterExternalMax {
		t.Fatalf("counts: internal=%d deferred=%d external=%d; want 5/5/10", intCount, defCount, extCount)
	}
	// Only oldest external notes (ext-0..ext-3) were evicted; ext-4..ext-13 remain.
	if extTexts[0] != "ext-4" || extTexts[len(extTexts)-1] != "ext-13" {
		t.Fatalf("unexpected surviving external notes: %v", extTexts)
	}

	// Another internal relay evicts the oldest external note first (ext-4), never an internal relay.
	if _, ok := s.keepRelayLater("conv1", relayMsg{
		From: "conv-int", FromTitle: "Lead", Tool: "conversation_send", Text: "internal-extra", At: now,
	}); !ok {
		t.Fatal("keepRelayLater extra internal failed")
	}
	q = laterFor(s, "conv1")
	if len(q) != relayLaterMax {
		t.Fatalf("total len after extra internal = %d, want %d", len(q), relayLaterMax)
	}
	if slices.ContainsFunc(q, func(m relayMsg) bool { return m.Text == "ext-4" }) {
		t.Fatal("expected oldest external note ext-4 to be evicted before internal relays")
	}
	if !slices.ContainsFunc(q, func(m relayMsg) bool { return m.Text == "internal-0" }) {
		t.Fatal("internal-0 was evicted while external notes remained")
	}

	// Fill another conversation with 20 internal relays -> external note is honestly refused (429), 0 internal evicted.
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv-full", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	for i := 0; i < relayLaterMax; i++ {
		if _, ok := s.keepRelayLater("conv-full", relayMsg{
			From: "conv-int", FromTitle: "Lead", Tool: "conversation_send",
			Text: fmt.Sprintf("full-int-%d", i), At: now, DeferredWake: i%2 == 0,
		}); !ok {
			t.Fatal("seed full internal failed")
		}
	}
	recFull := postQuietHTTP(s, "conv-full", `{"text":"cannot crowd out"}`, map[string]string{RoleHeader: roleFull})
	if recFull.Code != http.StatusTooManyRequests {
		t.Fatalf("full-internal queue status = %d %s, want 429", recFull.Code, recFull.Body.String())
	}
	for _, m := range laterFor(s, "conv-full") {
		if m.Tool == externalQuietTool {
			t.Fatal("external note crowded out internal relays when queue was full")
		}
	}
}

func TestQuietMessagesRateLimitPairAndCaller(t *testing.T) {
	st, _ := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	now := time.Now().UTC().Truncate(time.Hour)
	s.quietMessages.SetClock(func() time.Time { return now })
	f.setSessions("server",
		proto.Session{SessionID: "c1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "c3", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	hdr := map[string]string{RoleHeader: roleFull, assistantwire.DeviceIDHeader: "dev-rate"}

	// Per-pair cap: 15 allowed, 16th returns 429 rate_limited with Retry-After.
	for i := 0; i < keptwatch.RatePairMax; i++ {
		rec := postQuietHTTP(s, "c1", fmt.Sprintf(`{"text":"m-%d","idempotency_key":"k-%d"}`, i, i), hdr)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("c1 #%d status=%d %s", i, rec.Code, rec.Body.String())
		}
	}
	// Retrying an existing queued idempotency_key (k-14 is within the 10-slot external sub-quota) still succeeds with 200 without hitting rate limit.
	if rec := postQuietHTTP(s, "c1", `{"text":"m-14","idempotency_key":"k-14"}`, hdr); rec.Code != http.StatusOK {
		t.Fatalf("dedup while pair-limited status=%d %s", rec.Code, rec.Body.String())
	}
	// 16th distinct message to c1 is rate limited.
	rec16 := postQuietHTTP(s, "c1", `{"text":"m-16"}`, hdr)
	if rec16.Code != http.StatusTooManyRequests || rec16.Header().Get("Retry-After") == "" || !strings.Contains(rec16.Body.String(), `"rate_limited"`) {
		t.Fatalf("pair cap: code=%d retry-after=%q body=%s", rec16.Code, rec16.Header().Get("Retry-After"), rec16.Body.String())
	}

	// Same caller can still send 15 to c2 (reaching global caller cap 30), then c3 is rate limited.
	for i := 0; i < keptwatch.RatePairMax; i++ {
		rec := postQuietHTTP(s, "c2", fmt.Sprintf(`{"text":"c2-%d"}`, i), hdr)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("c2 #%d status=%d %s", i, rec.Code, rec.Body.String())
		}
	}
	rec31 := postQuietHTTP(s, "c3", `{"text":"c3-over-global"}`, hdr)
	if rec31.Code != http.StatusTooManyRequests || !strings.Contains(rec31.Body.String(), `"rate_limited"`) {
		t.Fatalf("global caller cap: code=%d body=%s", rec31.Code, rec31.Body.String())
	}

	// Advancing clock past keptwatch.RateWindow opens the window again.
	now = now.Add(keptwatch.RateWindow + time.Second)
	if rec := postQuietHTTP(s, "c1", `{"text":"after-window"}`, hdr); rec.Code != http.StatusAccepted {
		t.Fatalf("after window status=%d %s", rec.Code, rec.Body.String())
	}
}

func TestQuietMessagesAuthSpaceIsolationValidationAndTargets(t *testing.T) {
	st, _ := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	const asstDir = "/home/u/.persona/assistant"
	const healthDir = "/home/u/.persona/health"
	sessions := []proto.Session{
		{SessionID: "conv-public", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle, Title: "Public"},
		{SessionID: "conv-health", MachineID: "server", Cwd: healthDir, Assistant: true, Status: proto.StatusIdle, Space: "health", Title: "Health"},
		{SessionID: "conv-aside", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle, Title: "Aside"},
		{SessionID: "conv-bg", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle, Title: "BG"},
		{SessionID: "conv-placeholder", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusOffline, LogicalPlaceholder: true},
		{SessionID: "conv-archived", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle, Archived: true},
		{SessionID: "agent-only", MachineID: "server", Cwd: "/home/u/work", Assistant: false, Status: proto.StatusIdle},
		{SessionID: "private-agent", MachineID: "server", Cwd: healthDir, Assistant: false, Status: proto.StatusIdle, Space: "health", Title: "Secret Health Note"},
	}
	f.setSessions("server", sessions...)
	devs := newFleetDevs()
	devs.add("server", "server")
	devs.setSessions("server", sessions)
	s.devs = devs
	// Mark aside, background supervisor, and outside direction.
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor = "conv-bg"
		v.MachineID = "server"
	})
	s.originSet(context.Background(), "server", "conv-aside", OriginAside, "conv-public", "")
	mustDo(t, s.archive().SaveBeside(context.Background(), archive.NewEntry("server", "conv-archived", time.Now(), titleByUser), nil, func(map[string]any) error { return nil }))
	setDirections(t, s, map[string]*directionowner.Direction{"dir_outside1": {Outside: &directionowner.DirectionOutside{}, Name: "External Dir"}})

	// Auth refusals.
	for _, tc := range []struct {
		name    string
		headers map[string]string
		code    string
	}{
		{"answer device", map[string]string{RoleHeader: roleAnswer}, "full_access_required"},
		{"readonly device", map[string]string{RoleHeader: "readonly"}, "full_access_required"},
		{"forged extension on full", map[string]string{RoleHeader: roleFull, ExtensionHeader: "evil"}, "permission_denied"},
		{"extension missing header", map[string]string{RoleHeader: roleExtension}, "permission_denied"},
	} {
		rec := postQuietHTTP(s, "conv-public", `{"text":"hi"}`, tc.headers)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("%s: got %d %s, want 403 %s", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
	}

	// Protected space isolation: scoped and extension callers get 404 on health space; full device succeeds.
	for _, hdr := range []map[string]string{
		{RoleHeader: roleScoped, assistantwire.DeviceIDHeader: "dev-sc"},
		{RoleHeader: roleExtension, ExtensionHeader: "ext-notes", assistantwire.DeviceNameHeader: "Notes Ext"},
	} {
		rec := postQuietHTTP(s, "conv-health", `{"text":"probe"}`, hdr)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "conversation_not_found") {
			t.Fatalf("scoped/ext health space: got %d %s, want 404", rec.Code, rec.Body.String())
		}
	}
	if rec := postQuietHTTP(s, "conv-health", `{"text":"owner ok"}`, map[string]string{RoleHeader: roleFull}); rec.Code != http.StatusAccepted {
		t.Fatalf("full device health space: got %d %s", rec.Code, rec.Body.String())
	}

	// Extension token posting to public conversation gets SourceExtension provenance and does not leak private from_session title.
	recExt := postQuietHTTP(s, "conv-public", `{"text":"from ext","from_session":{"machine_id":"server","session_id":"private-agent"}}`, map[string]string{
		RoleHeader:                     roleExtension,
		ExtensionHeader:                "ext-notes",
		assistantwire.DeviceNameHeader: "Notes Ext",
	})
	if recExt.Code != http.StatusAccepted {
		t.Fatalf("ext public post: %d %s", recExt.Code, recExt.Body.String())
	}
	extKept := laterFor(s, "conv-public")
	if len(extKept) != 1 || extKept[0].FromTitle != "Notes Ext" || extKept[0].source().Kind != proto.SourceExtension {
		t.Fatalf("ext provenance/title leak check failed: %+v src=%+v", extKept, extKept[0].source())
	}

	// Validation errors (400 invalid_params).
	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty text", `{"text":"   \n\t"}`},
		{"controls only", `{"text":"\u0000\u0007"}`},
		{"text > 4000 runes", fmt.Sprintf(`{"text":%q}`, strings.Repeat("a", 4001))},
		{"title > 100 runes", fmt.Sprintf(`{"text":"ok","from_title":%q}`, strings.Repeat("t", 101))},
		{"bad idempotency key", `{"text":"ok","idempotency_key":"bad key with space"}`},
		{"half from_session", `{"text":"ok","from_session":{"machine_id":"server"}}`},
		{"bad from_session id", `{"text":"ok","from_session":{"machine_id":"server","session_id":"bad/id"}}`},
		{"body over 32KiB", fmt.Sprintf(`{"text":%q}`, strings.Repeat("b", 33<<10))},
	} {
		rec := postQuietHTTP(s, "conv-public", tc.body, map[string]string{RoleHeader: roleFull})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_params") {
			t.Fatalf("%s: got %d %s, want 400 invalid_params", tc.name, rec.Code, rec.Body.String())
		}
	}

	// Target refusals (404 / 409).
	for _, tc := range []struct {
		id     string
		status int
		code   string
	}{
		{"unknown-conv", http.StatusNotFound, "conversation_not_found"},
		{"conv-archived", http.StatusNotFound, "conversation_not_found"},
		{"agent-only", http.StatusNotFound, "conversation_not_found"},
		{"conv-aside", http.StatusConflict, "side_chat_readonly"},
		{"dir_outside1", http.StatusConflict, "direction_no_conversation"},
		{"conv-bg", http.StatusConflict, "conversation_unavailable"},
		{"conv-placeholder", http.StatusConflict, "conversation_unavailable"},
	} {
		rec := postQuietHTTP(s, tc.id, `{"text":"hi"}`, map[string]string{RoleHeader: roleFull})
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("target %s: got %d %s, want %d %s", tc.id, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
	}
}

func TestQuietMessagesExtensionDoesNotLeakCategoryHiddenFromSessionTitle(t *testing.T) {
	ctx := context.Background()
	st := &trustMemStore{infoCategoryMemStore: &infoCategoryMemStore{trackRegistryStore: &trackRegistryStore{memStore: &memStore{}}}}
	s, f := newQuietServiceOn(t, st)
	const asstDir = "/home/u/.persona/assistant"
	sessions := []proto.Session{
		{SessionID: "conv-public", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle, Title: "Public"},
		{SessionID: "conv-finance", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle, Title: "Private Tax Filing"},
		{SessionID: "conv-visible", MachineID: "server", Cwd: asstDir, Assistant: true, Status: proto.StatusIdle, Title: "Release Helper"},
	}
	f.setSessions("server", sessions...)
	devs := newFleetDevs()
	devs.add("server", "server")
	devs.setSessions("server", sessions)
	s.devs = devs

	if err := s.tagConversation(ctx, "conv-finance", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}

	// Third-party extension without a finance grant must not learn conv-finance's title via from_session;
	// it falls back to its own display name instead.
	extHdr := map[string]string{
		RoleHeader:                     roleExtension,
		ExtensionHeader:                "ext-notes",
		assistantwire.DeviceNameHeader: "Notes Ext",
	}
	recHidden := postQuietHTTP(s, "conv-public", `{"text":"note 1","from_session":{"machine_id":"server","session_id":"conv-finance"}}`, extHdr)
	if recHidden.Code != http.StatusAccepted {
		t.Fatalf("ext hidden from_session: status=%d body=%s", recHidden.Code, recHidden.Body.String())
	}
	kept := laterFor(s, "conv-public")
	if len(kept) != 1 || kept[0].FromTitle != "Notes Ext" {
		t.Fatalf("category-hidden from_session title leaked: %+v", kept)
	}

	// The same extension can still read the title of a visible, unhidden session.
	recVisible := postQuietHTTP(s, "conv-public", `{"text":"note 2","from_session":{"machine_id":"server","session_id":"conv-visible"}}`, extHdr)
	if recVisible.Code != http.StatusAccepted {
		t.Fatalf("ext visible from_session: status=%d body=%s", recVisible.Code, recVisible.Body.String())
	}
	kept = laterFor(s, "conv-public")
	if len(kept) != 2 || kept[1].FromTitle != "Release Helper" {
		t.Fatalf("visible from_session title not used: %+v", kept)
	}

	// An extension explicitly granted finance can read the finance-tagged session's title.
	setTestExtensionTrust(t, ctx, st, "ext-finance", assistantwire.ExtensionTrustThirdParty, []string{categoryFinance})
	recGranted := postQuietHTTP(s, "conv-public", `{"text":"note 3","from_session":{"machine_id":"server","session_id":"conv-finance"}}`, map[string]string{
		RoleHeader:                     roleExtension,
		ExtensionHeader:                "ext-finance",
		assistantwire.DeviceNameHeader: "Finance Ext",
	})
	if recGranted.Code != http.StatusAccepted {
		t.Fatalf("granted ext from_session: status=%d body=%s", recGranted.Code, recGranted.Body.String())
	}
	kept = laterFor(s, "conv-public")
	if len(kept) != 3 || kept[2].FromTitle != "Private Tax Filing" {
		t.Fatalf("granted ext did not read allowed from_session title: %+v", kept)
	}
}

func TestQuietMessagesStorageFailureFailClosed(t *testing.T) {
	putErr := errors.New("postgres down")
	failStore := &memOver{memStore: &memStore{}}
	failStore.putSetting = func(ctx context.Context, key string, v any) error {
		if key == relayKey && putErr != nil {
			return putErr
		}
		return failStore.memStore.PutSetting(ctx, key, v)
	}
	s, f := newQuietServiceOn(t, failStore)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})

	rec := postQuietHTTP(s, "conv1", `{"text":"must fail closed"}`, map[string]string{RoleHeader: roleFull})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "relay_unavailable") {
		t.Fatalf("storage failure: got %d %s, want 503 relay_unavailable", rec.Code, rec.Body.String())
	}
}

func TestQuietMessagesNodeRPCSkipsLogicalCallerValidation(t *testing.T) {
	st, _ := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	devs := newFleetDevs()
	devs.add("server", "server")
	devs.setSessions("server", []proto.Session{{SessionID: "conv-lead", MachineID: "server", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle}})
	s.devs = devs
	f.setSessions("server", proto.Session{SessionID: "conv-lead", MachineID: "server", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle})

	raw, _ := json.Marshal(assistantwire.QuietSendRequest{
		ConversationID: "conv-lead",
		Text:           "CLI summary",
		FromTitle:      "Terminal",
		FromMachineID:  "box-1",
		FromSessionID:  "external-sess",
		IdempotencyKey: "cli-01",
	})
	ans, handled, err := s.NodeRequest(context.Background(), "box-1", assistantwire.MethodConversationQuietSend, raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest: handled=%v err=%v", handled, err)
	}
	rep, ok := ans.(assistantwire.QuietSendReply)
	if !ok || rep.Status != assistantwire.QuietSendOK || !rep.Kept || rep.ConversationID != "conv-lead" || rep.QueuedCount != 1 {
		t.Fatalf("unexpected node reply: %#v", ans)
	}
	kept := laterFor(s, "conv-lead")
	if len(kept) != 1 || kept[0].Tool != externalQuietTool || kept[0].From != "box-1/external-sess" {
		t.Fatalf("kept = %+v", kept)
	}
}

func TestQuietMessagesConcurrentWritesAndDrainRace(t *testing.T) {
	st, _ := newCountingRelayStore()
	s, f := newQuietServiceOn(t, st)
	f.setSessions("server", proto.Session{SessionID: "conv-race", MachineID: "server", Assistant: true, Status: proto.StatusIdle})

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				body := fmt.Sprintf(`{"text":"note-%d-%d","idempotency_key":"race-%d-%d"}`, id, i, id, i)
				req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv-race/quiet-messages", bytes.NewBufferString(body))
				req.Header.Set(RoleHeader, roleFull)
				req.Header.Set(assistantwire.DeviceIDHeader, fmt.Sprintf("dev-%d", id))
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, req)
				if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
					t.Errorf("goroutine %d-%d: unexpected status %d %s", id, i, rec.Code, rec.Body.String())
				}
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 4; i++ {
			p := map[string]any{"session_id": "conv-race", "text": "manager ping", "once_id": fmt.Sprintf("mgr-%d", i)}
			done, err := s.withRelayLater(context.Background(), "server", p)
			if err == nil {
				done(true)
			}
		}
	}()
	wg.Wait()
}

// #22428: watched kept conversation_send has look-by/handoff tracking; explicit wake:false (NoWake) is skipped.
func TestKeptSendIsWatchedPastItsLookBy(t *testing.T) {
	s, f := newQuietService(t)
	now, ctx := time.Now(), context.Background()
	s.keepRelayLater("lead1", relayMsg{From: "worker", FromTitle: "Patrol", Tool: "conversation_send", Text: "Component X is behind.", At: now.UTC()})
	s.keepRelayLater("lead1", relayMsg{From: "worker", FromTitle: "Patrol", Tool: "conversation_send", Text: "Quiet FYI.", At: now.UTC(), NoWake: true})
	s.keepRelayLater("lead1", relayMsg{From: "worker", FromTitle: "Patrol", Tool: "conversation_send", Text: "Quiet forced lookby.", At: now.UTC(), NoWake: true, LookBy: now.Add(keptwatch.LookBy).UTC()})
	s.keepRelayLater("lead1", relayMsg{From: "todo_1", Tool: prFollowupTool, Text: "A PR follow-up.", At: now.UTC()})
	if kept := keptFor(s, "lead1"); len(kept) != 4 || kept[0].LookBy.Sub(kept[0].QueuedAt) != keptwatch.LookBy || !kept[1].LookBy.IsZero() || !kept[3].LookBy.IsZero() {
		t.Fatalf("look-bys: %+v", kept)
	}
	rec, req := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/assistant/handoff-latency", nil)
	req.Header.Set(RoleHeader, "readonly")
	if s.ServeHTTP(rec, req); !strings.Contains(rec.Body.String(), `"kind":"kept","samples":0,"median_seconds":0,"p90_seconds":0,"max_seconds":0,"pending":1`) || strings.Contains(rec.Body.String(), "Component X") || strings.Contains(rec.Body.String(), "lead1") {
		t.Fatalf("hand-off read: %d %s", rec.Code, rec.Body.String())
	}
	for _, at := range []time.Duration{0, keptwatch.LookBy + time.Minute, keptwatch.LookBy + time.Hour} {
		s.sweepKeptRelays(ctx, now.Add(at))
		waitFor(t, "the look-by notice to main", func() bool { return at == 0 || len(assistantSendsTo(f, "conv1")) == 1 })
	}
	if text, _ := lastSendTo(f, "conv1")["text"].(string); len(assistantSendsTo(f, "conv1")) != 1 || !strings.Contains(text, "lead1") || !strings.Contains(text, "Component X is behind.") || strings.Contains(text, "Quiet FYI.") || strings.Contains(text, "Quiet forced lookby.") || len(assistantSendsTo(f, "lead1")) != 0 {
		t.Fatalf("notices: main %d, receiver %d:\n%s", len(assistantSendsTo(f, "conv1")), len(assistantSendsTo(f, "lead1")), text)
	}
	carry := keptFor(s, "lead1")[0]
	if !carry.LookByTold || keptFor(s, "lead1")[2].LookByTold || workEvents(s, "kept_unread") != 1 {
		t.Fatalf("not marked told: %+v", carry)
	}
	if carry.LookByTold = false; !s.dropRelayLater(ctx, "lead1", []relayMsg{carry}) || len(keptFor(s, "lead1")) != 3 || workEvents(s, handoffstats.TakenEvent) != 1 {
		t.Fatal("a carry copied before the look-by mark did not settle the message as taken")
	}
}

// #22428: a watched kept message leaving unread is told to its sender; explicit NoWake messages leave silently.
func TestKeptSendLeavingUnreadIsToldToItsSender(t *testing.T) {
	s, f := newQuietService(t)
	s.keepRelayLater("lead1", relayMsg{From: "conv1", Tool: "conversation_send", Text: "Please look at the release notes.", At: time.Now().UTC()})
	s.keepRelayLater("lead1", relayMsg{From: "conv1", Tool: "conversation_send", Text: "Silent expired FYI.", At: time.Now().UTC(), NoWake: true})
	for i := range relayLaterMax + 1 {
		s.keepRelayLater("lead2", relayMsg{From: "conv1", Tool: "conversation_send", Text: []string{"The oldest update.", "Update."}[min(i, 1)], At: time.Now().UTC()})
	}
	s.relays.mu.Lock()
	expired := time.Now().Add(-relayLaterKeep - time.Hour)
	s.relays.st.Later["lead1"][0].QueuedAt, s.relays.st.Later["lead1"][1].QueuedAt = expired, expired
	s.relays.mu.Unlock()
	s.sweepKeptRelays(context.Background(), time.Now())
	waitFor(t, "the notice to the sender", func() bool { return len(assistantSendsTo(f, "conv1")) == 1 })
	if text, _ := lastSendTo(f, "conv1")["text"].(string); !strings.Contains(text, "lead1") || !strings.Contains(text, "The oldest update.") || strings.Contains(text, "Silent expired FYI.") || len(keptFor(s, "lead1")) != 0 || len(keptFor(s, "lead2")) != relayLaterMax || workEvents(s, handoffstats.DroppedEvent) != 2 {
		t.Fatalf("kept %d, dropped %d:\n%s", len(keptFor(s, "lead2")), workEvents(s, handoffstats.DroppedEvent), text)
	}
}
