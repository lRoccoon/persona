package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestHubAssistantSharingBindingIsolationAndAdminRevoke(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := setupTestDB(t)
	h := newTestHub(t)
	h.store = store
	h.cfg.PublicURL = "http://app.example.test:18660"
	h.cfg.Sharing = &SharingConfig{PublicOrigin: "http://share.example.test:18661"}
	h.admin.container = func() bool { return false }
	h.admin.prefixes = func() []ifacePrefix {
		return []ifacePrefix{{prefix: netip.MustParsePrefix(ip4(192, 168, 1, 0) + "/24")}}
	}
	setAdmin(h, AdminConfig{Access: accessLAN})
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	issuer := h.hubID()

	// Create two distinct owner subjects (Owner A and Owner B) with enrolled devices.
	subA, err := store.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-seed", "seed A")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := store.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-seed", "seed B")
	if err != nil {
		t.Fatal(err)
	}
	const tokA = "token-owner-a-asst"
	const credA = "cred-owner-a-asst"
	const tokB = "token-owner-b-asst"
	const credB = "cred-owner-b-asst"
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credA, Name: "Owner A Phone", Role: roleFull, Kind: "phone"}, hashToken(tokA)); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credB, Name: "Owner B Phone", Role: roleFull, Kind: "phone"}, hashToken(tokB)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, credA, subA.Subject, "admin-seed", "enroll A", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, credB, subB.Subject, "admin-seed", "enroll B", 0); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: devicesOwner, Role: "manager", Name: "Primary Assistant"}, "hash-mgr-asst"); err != nil {
		t.Fatal(err)
	}

	// Ensure devicesConfigFor supplies a routing handle even with zero machines.
	handover := h.devicesConfigFor(devicesOwner)
	if len(handover.ShareRoutingHandle) != 16 {
		t.Fatalf("expected 16-byte ShareRoutingHandle with zero machines, got %d", len(handover.ShareRoutingHandle))
	}

	// Connect mock WebSocket clients for Owner A and Owner B to verify targeted admin-revoke notifications.
	clientA := &client{device: credA, role: roleFull, out: make(chan []byte, 8)}
	clientB := &client{device: credB, role: roleFull, out: make(chan []byte, 8)}
	h.mu.Lock()
	h.clients[clientA] = struct{}{}
	h.clients[clientB] = struct{}{}
	h.mu.Unlock()
	h.onClientMessage(ctx, clientA, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-clientA.out
	h.onClientMessage(ctx, clientB, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-clientB.out

	// Wire up synthetic manager on bus.
	hubIn, managerOut := io.Pipe()
	managerIn, hubOut := io.Pipe()
	hp, mp := rpc.New("hub-asst-test", hubOut), rpc.New("mgr-asst-test", managerOut)
	var mu sync.Mutex
	var captured []assistantwire.HTTPRequest
	mp.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var req assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &req) != nil {
			return nil, errors.New("unexpected request")
		}
		mu.Lock()
		captured = append(captured, req)
		mu.Unlock()

		if req.Method == http.MethodDelete && strings.HasPrefix(req.Path, "/api/v1/admin/shares/") {
			var body struct {
				ExpectedRevision int64  `json:"expected_revision"`
				Reason           string `json:"reason"`
			}
			_ = json.Unmarshal(req.Body, &body)
			resp, _ := json.Marshal(map[string]any{
				"share_id":      "sh-asst-1",
				"revision":      body.ExpectedRevision + 1,
				"status":        "revoked",
				"target_kind":   "assistant",
				"owner_subject": subA.Subject,
				"machine_id":    "box-1",
				"session_id":    "conv-1",
				"session_title": "Project planning",
				"audit_id":      "aud-123",
			})
			return assistantwire.HTTPResponse{Status: 200, Body: resp}, nil
		}
		if req.Path == "/api/v1/admin/sharing/inventory" {
			resp, _ := json.Marshal(map[string]any{
				"ownerships": []any{},
				"shares": []map[string]any{{
					"share_id": "sh-asst-1", "target_kind": "assistant", "revision": 1,
					"conversation_role": "ordinary", "owner_subject": subA.Subject,
					"machine_id": "box-1", "session_id": "conv-1", "session_title": "Project planning",
					"status": "active", "publication_status": "frozen", "selection_count": 2,
					"include_future": false, "show_tools": false,
					"created_at": time.Now().UTC(), "expires_at": time.Now().UTC().Add(24 * time.Hour),
				}},
			})
			return assistantwire.HTTPResponse{Status: 200, Body: resp}, nil
		}
		if strings.HasPrefix(req.Path, "/api/public/agent-shares/") {
			aa := devicewire.AssistantShareAuthority{
				Issuer:          wireids.HubID(issuer),
				Manager:         devicewire.ManagerShareID(devicesOwner),
				OwnerSubject:    devicewire.OwnerSubjectID(subA.Subject),
				BindingRevision: 1,
			}
			return assistantwire.HTTPResponse{
				Status:                  200,
				Body:                    []byte(`{"revision":1,"content_version":1,"messages":[{"message_id":"m1","role":"user","text":"hello"}],"next_cursor":null}`),
				AssistantShareAuthority: &aa,
			}, nil
		}
		if strings.HasPrefix(req.Path, "/api/v1/assistant-shares/conversations/") {
			return assistantwire.HTTPResponse{
				Status:                  200,
				Body:                    []byte(`{"can_share":true,"messages":[]}`),
				AssistantShareAuthority: req.AssistantShareAuthority,
			}, nil
		}
		return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{"shares":[]}`)}, nil
	}
	go hp.Serve(ctx, hubIn)
	go mp.Serve(ctx, managerIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		hubIn.Close()
		managerIn.Close()
		hubOut.Close()
		managerOut.Close()
	})
	h.bus.mu.Lock()
	h.bus.current = map[string]*busConn{
		devicesOwner: {peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}},
	}
	h.bus.mu.Unlock()

	// Authenticate a Hub Admin session on LAN.
	routes := h.routes()
	adminClient := signedIn(t, routes, ip4(192, 168, 1, 20)+":1234")
	adminReq := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		_, _, rec := adminClient.do(method, path, body)
		return rec
	}
	deviceReq := func(method, path, bearer, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://app.example.test:18660"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(ManagerHeader, devicesOwner)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}

	// 1. Before manager binding: catalog returns 200 can_share=false reason=manager_owner_unbound; preview returns 409.
	w := deviceReq(http.MethodGet, "/api/v1/assistant-shares/conversations/box-1/conv-1/share-catalog", tokA, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "manager_owner_unbound") {
		t.Fatalf("unbound catalog: %d %s", w.Code, w.Body.String())
	}
	w = deviceReq(http.MethodPost, "/api/v1/assistant-shares/conversations/box-1/conv-1/share-preview", tokA, `{}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "manager_owner_unbound") {
		t.Fatalf("unbound preview: %d %s", w.Code, w.Body.String())
	}

	// 2. Bind manager to Owner A via Hub Admin.
	w = adminReq(http.MethodPut, "/api/v1/admin/managers/"+devicesOwner+"/owner",
		`{"owner_subject":"`+subA.Subject+`","expected_revision":0,"reason":"Bind assistant to owner A"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("bind manager: %d %s", w.Code, w.Body.String())
	}

	// 3. Owner A succeeds; Owner B gets 404 (zero existence leak, manager never called for B).
	w = deviceReq(http.MethodGet, "/api/v1/assistant-shares/conversations/box-1/conv-1/share-catalog", tokA, "")
	if w.Code != http.StatusOK {
		t.Fatalf("owner A catalog: %d %s", w.Code, w.Body.String())
	}
	mu.Lock()
	callsAfterA := len(captured)
	mu.Unlock()

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/assistant-shares/conversations/box-1/conv-1/share-catalog"},
		{http.MethodPost, "/api/v1/assistant-shares/conversations/box-1/conv-1/share-preview"},
		{http.MethodPost, "/api/v1/assistant-shares"},
		{http.MethodGet, "/api/v1/assistant-shares/sh-asst-1"},
		{http.MethodDelete, "/api/v1/assistant-shares/sh-asst-1"},
	} {
		w = deviceReq(tc.method, tc.path, tokB, `{}`)
		if w.Code != http.StatusNotFound {
			t.Fatalf("cross-account %s %s: got %d %s, want 404", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	mu.Lock()
	if len(captured) != callsAfterA {
		t.Fatalf("cross-account probe reached manager (%d -> %d calls)", callsAfterA, len(captured))
	}
	mu.Unlock()

	// 4. Overview includes managers[] and assistant share metadata.
	w = adminReq(http.MethodGet, "/api/v1/admin/owner-subjects/overview", "")
	if w.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", w.Code, w.Body.String())
	}
	var ov struct {
		Managers []struct {
			ID           string  `json:"id"`
			OwnerSubject *string `json:"owner_subject"`
		} `json:"managers"`
		Subjects []struct {
			OwnerSubject string `json:"owner_subject"`
			Shares       []struct {
				ShareID    string `json:"share_id"`
				TargetKind string `json:"target_kind"`
				ManagerID  string `json:"manager_id"`
				Revision   int64  `json:"revision"`
			} `json:"shares"`
		} `json:"subjects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if len(ov.Managers) == 0 || ov.Managers[0].OwnerSubject == nil || *ov.Managers[0].OwnerSubject != subA.Subject {
		t.Fatalf("overview managers missing binding: %s", w.Body.String())
	}
	foundShare := false
	for _, s := range ov.Subjects {
		for _, sh := range s.Shares {
			if sh.ShareID == "sh-asst-1" && sh.TargetKind == "assistant" && sh.ManagerID == devicesOwner && sh.Revision == 1 {
				foundShare = true
			}
		}
	}
	if !foundShare {
		t.Fatalf("overview missing assistant share metadata: %s", w.Body.String())
	}

	// 5. Admin revoke requires non-empty reason, notifies Owner A ONLY, exposes no body.
	w = adminReq(http.MethodDelete, "/api/v1/admin/shares/sh-asst-1",
		`{"manager_id":"`+devicesOwner+`","expected_revision":1,"reason":""}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("admin revoke empty reason: got %d %s, want 400", w.Code, w.Body.String())
	}
	w = adminReq(http.MethodDelete, "/api/v1/admin/shares/sh-asst-1",
		`{"manager_id":"`+devicesOwner+`","expected_revision":1,"reason":"Revoked during security audit"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"audit_id":"aud-123"`) {
		t.Fatalf("admin revoke: %d %s", w.Code, w.Body.String())
	}
	// Verify Owner A received notification and Owner B did NOT.
	select {
	case raw := <-clientA.out:
		if !strings.Contains(string(raw), "Revoked during security audit") || !strings.Contains(string(raw), "share_revoked_by_admin") {
			t.Fatalf("unexpected notification to Owner A: %s", raw)
		}
	case <-time.After(time.Second):
		t.Fatal("Owner A did not receive admin revoke notification")
	}
	select {
	case leaked := <-clientB.out:
		t.Fatalf("Owner B must NOT receive Owner A's revoke notification: %s", leaked)
	default:
	}

	// 6. Public read succeeds while bound, returns 404 immediately after admin unbind!
	rawTok := make([]byte, 48)
	copy(rawTok, handover.ShareRoutingHandle)
	for i := 16; i < 48; i++ {
		rawTok[i] = byte(i)
	}
	pubTok := "http://share.example.test:18661/api/public/agent-shares/" + encodeRawURLBase64(rawTok)
	pubReq := func() int {
		r := httptest.NewRequest(http.MethodGet, pubTok, nil)
		r.RemoteAddr = "127.0.0.1:1234"
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := pubReq(); code != http.StatusOK {
		t.Fatalf("public read while bound: got %d, want 200", code)
	}
	w = adminReq(http.MethodDelete, "/api/v1/admin/managers/"+devicesOwner+"/owner",
		`{"expected_revision":1,"reason":"Unbind assistant"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("unbind manager: %d %s", w.Code, w.Body.String())
	}
	if code := pubReq(); code != http.StatusNotFound {
		t.Fatalf("public read after unbind: got %d, want 404", code)
	}
}

type routingOnlyShareStore struct {
	*memStore
	route db.ShareRoute
}

func (s *routingOnlyShareStore) ShareRouting(_ context.Context, issuer, machine, manager string) (db.ShareRoute, error) {
	if s.route.Authority.Issuer == issuer && s.route.Authority.Machine == machine && s.route.Manager == manager {
		return s.route, nil
	}
	return db.ShareRoute{}, errors.New("no route")
}
func (s *routingOnlyShareStore) RetireShareMachine(context.Context, string, string) error { return nil }
func (s *routingOnlyShareStore) ShareManagerByHandle(context.Context, []byte) (string, error) {
	return "", errors.New("not found")
}
func (s *routingOnlyShareStore) VerifyShareAuthority(context.Context, string, devicewire.ShareAuthority) error {
	return nil
}

func TestHubDevicesConfigForWithoutManagerShareHandleStore(t *testing.T) {
	h := newTestHub(t)
	h.public.id = "00000000-0000-4000-8000-000000000049"
	auth := devicewire.ShareAuthority{Issuer: h.public.id, Machine: "box-direct", Generation: "gen-direct"}
	h.store = &routingOnlyShareStore{
		memStore: newMemStore(),
		route: db.ShareRoute{
			Manager:   devicesOwner,
			Authority: auth,
			// Intentionally empty Handle to trigger the zero-handle fallback path.
		},
	}
	h.cfg.Machines = []MachineConfig{{ID: "box-direct", Name: "Direct Box", Kind: "local"}}

	cfg := h.devicesConfigFor(devicesOwner)
	got, ok := cfg.ShareAuthorities["box-direct"]
	if !ok || got != auth {
		t.Fatalf("ShareAuthorities[box-direct] = (%+v, %v), want (%+v, true)", got, ok, auth)
	}
	if len(cfg.ShareRoutingHandle) != 0 {
		t.Fatalf("expected empty ShareRoutingHandle when store omits managerShareHandleStore, got %x", cfg.ShareRoutingHandle)
	}
}

func TestHubAssistantSharingSingleOwnerAutoBindAndUnbindRespect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := setupTestDB(t)
	h := newTestHub(t)
	h.store = store
	h.cfg.PublicURL = "http://app.example.test:18660"
	h.cfg.Sharing = &SharingConfig{PublicOrigin: "http://share.example.test:18661"}
	h.admin.container = func() bool { return false }
	h.admin.prefixes = func() []ifacePrefix {
		return []ifacePrefix{{prefix: netip.MustParsePrefix(ip4(192, 168, 1, 0) + "/24")}}
	}
	setAdmin(h, AdminConfig{Access: accessLAN})
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	issuer := h.hubID()

	// Single owner subject + only the built-in assistant manager.
	subA, err := store.CreateOwnerSubject(ctx, issuer, "Solo Owner", "admin-seed", "seed solo owner")
	if err != nil {
		t.Fatal(err)
	}
	const tokA = "token-solo-owner-asst"
	const credA = "cred-solo-owner-asst"
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credA, Name: "Owner Phone", Role: roleFull, Kind: "phone"}, hashToken(tokA)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, credA, subA.Subject, "admin-seed", "enroll solo", 0); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: devicesOwner, Role: "manager", Name: "Primary Assistant"}, "hash-mgr-solo"); err != nil {
		t.Fatal(err)
	}

	hubIn, managerOut := io.Pipe()
	managerIn, hubOut := io.Pipe()
	hp, mp := rpc.New("hub-solo-test", hubOut), rpc.New("mgr-solo-test", managerOut)
	mp.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var req assistantwire.HTTPRequest
		if method != assistantwire.MethodHTTP || json.Unmarshal(params, &req) != nil {
			return nil, errors.New("unexpected request")
		}
		if req.Path == "/api/v1/admin/sharing/inventory" {
			return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{"ownerships":[],"shares":[]}`)}, nil
		}
		if strings.HasPrefix(req.Path, "/api/v1/assistant-shares/conversations/") {
			return assistantwire.HTTPResponse{
				Status:                  200,
				Body:                    []byte(`{"can_share":true,"messages":[]}`),
				AssistantShareAuthority: req.AssistantShareAuthority,
			}, nil
		}
		return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{"shares":[]}`)}, nil
	}
	go hp.Serve(ctx, hubIn)
	go mp.Serve(ctx, managerIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		hubIn.Close()
		managerIn.Close()
		hubOut.Close()
		managerOut.Close()
	})
	h.bus.mu.Lock()
	h.bus.current = map[string]*busConn{
		devicesOwner: {peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}},
	}
	h.bus.mu.Unlock()

	routes := h.routes()
	adminClient := signedIn(t, routes, ip4(192, 168, 1, 20)+":1234")
	deviceReq := func(method, path, bearer, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://app.example.test:18660"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(ManagerHeader, devicesOwner)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}

	// 1. Read-only Hub Admin overview does not auto-bind prematurely.
	_, _, ovBeforeRec := adminClient.do(http.MethodGet, "/api/v1/admin/owner-subjects/overview", "")
	if ovBeforeRec.Code != http.StatusOK {
		t.Fatalf("overview before share: %d %s", ovBeforeRec.Code, ovBeforeRec.Body.String())
	}
	var ovBefore struct {
		Managers []struct {
			ID           string  `json:"id"`
			OwnerSubject *string `json:"owner_subject"`
			AutoBound    bool    `json:"auto_bound"`
		} `json:"managers"`
	}
	if err := json.Unmarshal(ovBeforeRec.Body.Bytes(), &ovBefore); err != nil {
		t.Fatal(err)
	}
	if len(ovBefore.Managers) != 1 || ovBefore.Managers[0].OwnerSubject != nil || ovBefore.Managers[0].AutoBound {
		t.Fatalf("overview before share should stay unbound: %+v", ovBefore.Managers)
	}

	// 2. First assistant share-catalog call auto-binds built-in assistant to the sole owner and succeeds.
	w := deviceReq(http.MethodGet, "/api/v1/assistant-shares/conversations/box-1/conv-1/share-catalog", tokA, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"can_share":true`) {
		t.Fatalf("auto-bound catalog: %d %s", w.Code, w.Body.String())
	}

	// 3. Hub Admin overview and manager owner GET surface the automatic binding and audit row.
	_, _, ovAfterRec := adminClient.do(http.MethodGet, "/api/v1/admin/owner-subjects/overview", "")
	var ovAfter struct {
		Managers []struct {
			ID           string  `json:"id"`
			OwnerSubject *string `json:"owner_subject"`
			AutoBound    bool    `json:"auto_bound"`
		} `json:"managers"`
	}
	if err := json.Unmarshal(ovAfterRec.Body.Bytes(), &ovAfter); err != nil {
		t.Fatal(err)
	}
	if len(ovAfter.Managers) != 1 || ovAfter.Managers[0].OwnerSubject == nil || *ovAfter.Managers[0].OwnerSubject != subA.Subject || !ovAfter.Managers[0].AutoBound {
		t.Fatalf("overview after auto-bind = %+v, want owner=%q auto_bound=true", ovAfter.Managers, subA.Subject)
	}
	_, _, mgrRec := adminClient.do(http.MethodGet, "/api/v1/admin/managers/"+devicesOwner+"/owner", "")
	if mgrRec.Code != http.StatusOK || !strings.Contains(mgrRec.Body.String(), `"bound_by":"`+db.ManagerBindingActorAuto+`"`) {
		t.Fatalf("manager owner GET after auto-bind: %d %s", mgrRec.Code, mgrRec.Body.String())
	}

	// 4. Explicit admin unbind permanently disables re-auto-bind.
	_, _, unbindRec := adminClient.do(http.MethodDelete, "/api/v1/admin/managers/"+devicesOwner+"/owner",
		`{"expected_revision":1,"reason":"Admin intentionally disabled assistant sharing"}`)
	if unbindRec.Code != http.StatusOK {
		t.Fatalf("unbind: %d %s", unbindRec.Code, unbindRec.Body.String())
	}
	w = deviceReq(http.MethodGet, "/api/v1/assistant-shares/conversations/box-1/conv-1/share-catalog", tokA, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "manager_owner_unbound") {
		t.Fatalf("catalog after explicit unbind: %d %s", w.Code, w.Body.String())
	}
	w = deviceReq(http.MethodPost, "/api/v1/assistant-shares/conversations/box-1/conv-1/share-preview", tokA, `{}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "manager_owner_unbound") {
		t.Fatalf("preview after explicit unbind: %d %s", w.Code, w.Body.String())
	}
}

func encodeRawURLBase64(b []byte) string {
	const enc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	out := make([]byte, 0, (len(b)*4+2)/3)
	for i := 0; i < len(b); i += 3 {
		v := uint32(b[i]) << 16
		rem := len(b) - i
		if rem > 1 {
			v |= uint32(b[i+1]) << 8
		}
		if rem > 2 {
			v |= uint32(b[i+2])
		}
		out = append(out, enc[(v>>18)&63], enc[(v>>12)&63])
		if rem > 1 {
			out = append(out, enc[(v>>6)&63])
		}
		if rem > 2 {
			out = append(out, enc[v&63])
		}
	}
	return string(out)
}
