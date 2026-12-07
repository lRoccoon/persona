package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

type shareHTTPAuthorityRecorder struct {
	*httptest.ResponseRecorder
	authority *devicewire.ShareAuthority
}

func (r *shareHTTPAuthorityRecorder) SetShareAuthority(a devicewire.ShareAuthority) {
	cp := a
	r.authority = &cp
}

func serveManagerHTTP(ctx context.Context, handler http.Handler, params json.RawMessage) (assistantwire.HTTPResponse, error) {
	var req assistantwire.HTTPRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return assistantwire.HTTPResponse{}, err
	}
	target := req.Path
	if req.Query != "" {
		target += "?" + req.Query
	}
	hr := httptest.NewRequest(req.Method, target, bytes.NewReader(req.Body)).WithContext(ctx)
	for k, vs := range req.Header {
		for _, v := range vs {
			hr.Header.Add(k, v)
		}
	}
	if req.Caller != nil {
		hr = hr.WithContext(devicewire.WithCaller(hr.Context(), *req.Caller))
	}
	if req.ShareAuthority != nil {
		hr = hr.WithContext(devicewire.WithShareAuthority(hr.Context(), *req.ShareAuthority))
	}
	rec := &shareHTTPAuthorityRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(rec, hr)
	return assistantwire.HTTPResponse{
		Status:         rec.Code,
		Header:         rec.Header(),
		Body:           rec.Body.Bytes(),
		ShareAuthority: rec.authority,
	}, nil
}

func TestShareAgyHubEndToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := setupTestDB(t)
	h := newTestHub(t)
	h.store = store
	h.cfg.PublicURL = "https://app.example.test"
	h.cfg.Sharing = &SharingConfig{PublicOrigin: "https://share.example.test"}
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	issuer := h.hubID()
	subject, err := store.CreateOwnerSubject(ctx, issuer, "Synthetic agy owner", "synthetic-admin", "Synthetic agy hub test")
	if err != nil {
		t.Fatal(err)
	}
	const deviceToken = "synthetic-agy-hub-token"
	const credential = "synthetic-agy-hub-device"
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credential, Name: "Synthetic device", Role: roleFull, Kind: "web"}, hashToken(deviceToken)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, issuer, credential, subject.Subject, "synthetic-admin", "Synthetic enrollment", 0); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBusIdentity(ctx, db.BusIdentity{ID: devicesOwner, Role: "manager", Name: "Synthetic manager"}, "synthetic-manager-hash"); err != nil {
		t.Fatal(err)
	}

	const (
		machine    = "synthetic-agy-hub-machine"
		cliSID     = "agy-d0000000-0000-4000-8000-000000000001"
		desktopSID = "desktop-agy-d0000000-0000-4000-8000-000000000004"
		emptySID   = "agy-d0000000-0000-4000-8000-000000000002"
		compactSID = "agy-d0000000-0000-4000-8000-000000000003"
	)
	h.cfg.Machines = []MachineConfig{{ID: machine, Kind: "local"}}
	h.byID[machine] = &Machine{cfg: MachineConfig{ID: machine}, hub: h}
	route, err := store.ShareRouting(ctx, issuer, machine, devicesOwner)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct{ id, inc string }{
		{cliSID, "inc-agy-1"},
		{desktopSID, "inc-agy-desktop"},
		{emptySID, "inc-agy-2"},
		{compactSID, "inc-agy-3"},
	} {
		if _, err := store.AttributeSession(ctx, db.SessionShareOwnership{
			Machine: machine, SessionID: s.id, Issuer: issuer, Subject: subject.Subject,
			Incarnation: s.inc, Generation: route.Authority.Generation,
		}, "synthetic-admin", "Synthetic attribution", "ckpt-"+s.id); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	records := map[string][]byte{
		cliSID: []byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nDirect CLI typed question\n</USER_REQUEST>"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic hub answer one"}`,
			`{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"<USER_REQUEST>\nSecond typed question\n</USER_REQUEST>"}`,
			`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:01Z","content":"Synthetic hub answer two"}`,
		}, "\n") + "\n"),
		desktopSID: []byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nDesktop typed question\n</USER_REQUEST>"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic desktop hub answer"}`,
		}, "\n") + "\n"),
		emptySID:   []byte(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"Only user input"}` + "\n"),
		compactSID: []byte(`{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Clipped","truncated_fields":["content"]}` + "\n"),
	}

	ready := make(chan struct{}, 1)
	d := devices.New(devices.Options{
		Store: store,
		Hub:   receiptIntegrationHost{hub: h},
		DialNode: func(string) func(context.Context) (net.Conn, error) {
			return func(c context.Context) (net.Conn, error) {
				managerSide, nodeSide := net.Pipe()
				p := rpc.New("synthetic-agy-hub-node", nodeSide)
				p.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
					switch method {
					case "node.info":
						return proto.NodeInfo{OS: "linux", Arch: "amd64", Home: "/synthetic", Capabilities: []string{devicewire.CreationCapability, devicewire.ProjectionCapability, devicewire.AgyProjectionCapability}}, nil
					case "sessions.list":
						select {
						case ready <- struct{}{}:
						default:
						}
						return map[string]any{"sessions": []proto.Session{}}, nil
					case devicewire.ProjectionMethod:
						var req devicewire.ShareProjectionRequest
						if err := json.Unmarshal(params, &req); err != nil {
							return nil, err
						}
						mu.Lock()
						raw := append([]byte(nil), records[string(req.SessionID)]...)
						mu.Unlock()
						return transcript.ProjectShareBytes(c, raw, "source:"+string(req.SessionID), req.Incarnation, req.Previous)
					}
					return map[string]any{}, nil
				}
				go func() { _ = p.Serve(c, nodeSide); nodeSide.Close() }()
				return managerSide, nil
			}
		},
	})
	rawMachine, _ := json.Marshal(devices.MachineConfig{ID: machine, Kind: "local"})
	d.Configure(devicewire.Config{
		Machines:           []json.RawMessage{rawMachine},
		ShareAuthorities:   map[string]devicewire.ShareAuthority{machine: route.Authority},
		SharePublicOrigin:  "https://share.example.test",
		ShareRoutingHandle: route.Handle,
	})
	done := make(chan struct{})
	go func() { defer close(done); _ = d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("manager shutdown timed out")
		}
	})
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("synthetic node connection timed out")
	}

	managerHandler := d.Handler(http.NotFoundHandler())
	hubIn, managerOut := io.Pipe()
	managerIn, hubOut := io.Pipe()
	hp, mp := rpc.New("synthetic-agy-hub", hubOut), rpc.New("synthetic-agy-manager", managerOut)
	mp.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.MethodHTTP {
			return serveManagerHTTP(c, managerHandler, params)
		}
		if out, handled, err := d.Request(c, method, params); handled {
			return out, err
		}
		return map[string]any{}, nil
	}
	go hp.Serve(ctx, hubIn)
	go mp.Serve(ctx, managerIn)
	t.Cleanup(func() {
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		hubIn.Close()
		managerIn.Close()
		hubOut.Close()
		managerOut.Close()
	})
	h.bus.mu.Lock()
	h.bus.current = map[string]*busConn{devicesOwner: {peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}}}
	h.bus.mu.Unlock()

	routes := h.routes()
	call := func(method, target, body string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Content-Type", "application/json")
		if auth {
			r.Header.Set("Authorization", "Bearer "+deviceToken)
			r.Header.Set(ManagerHeader, devicesOwner)
			r.Header.Set("Origin", "https://app.example.test")
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}

	// 1. Catalog for direct CLI agy session exposes assistant turns and explicitly reports unknown_provenance omissions.
	w := call("GET", "https://app.example.test/api/v1/sessions/"+machine+"/"+cliSID+"/share-catalog", "", true)
	if w.Code != 200 {
		t.Fatalf("hub agy catalog: %d %s", w.Code, w.Body.String())
	}
	var cat map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &cat); err != nil {
		t.Fatal(err)
	}
	if cat["can_share"] != true || cat["total_messages"].(float64) != 2 || cat["omitted_messages"].(float64) != 2 {
		t.Fatalf("unexpected hub agy catalog: %+v", cat)
	}

	// 2. Preview selecting "from" the second assistant answer shows exact preview count & omissions.
	msgs := cat["messages"].([]any)
	secondID := msgs[1].(map[string]any)["message_id"].(string)
	previewReq, _ := json.Marshal(map[string]any{
		"operation":        "create",
		"snapshot_id":      cat["snapshot_id"],
		"snapshot_version": cat["snapshot_version"],
		"selection":        map[string]any{"mode": "from", "from_message_id": secondID},
		"include_future":   false,
		"show_tools":       false,
		"expires_in_days":  3,
	})
	w = call("POST", "https://app.example.test/api/v1/sessions/"+machine+"/"+cliSID+"/share-preview", string(previewReq), true)
	if w.Code != 200 {
		t.Fatalf("hub agy preview: %d %s", w.Code, w.Body.String())
	}
	var preview map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &preview)
	if preview["selected_count"].(float64) != 1 || preview["omitted_count"].(float64) != 2 {
		t.Fatalf("unexpected hub agy preview: %+v", preview)
	}

	// 3. Create share and read anonymously from the independent public sharing origin.
	createReq, _ := json.Marshal(map[string]any{
		"client_request_id": "40000000-0000-4000-8000-000000000001",
		"machine":           machine,
		"session_id":        cliSID,
		"snapshot_id":       cat["snapshot_id"],
		"snapshot_version":  cat["snapshot_version"],
		"selection":         map[string]any{"mode": "from", "from_message_id": secondID},
		"include_future":    false,
		"show_tools":        false,
		"expires_in_days":   3,
		"acknowledgement": map[string]any{
			"sensitive_content": true,
			"policy_version":    1,
			"preview_id":        preview["preview_id"],
		},
	})
	w = call("POST", "https://app.example.test/api/v1/agent-shares", string(createReq), true)
	if w.Code != 201 {
		t.Fatalf("hub agy create: %d %s", w.Code, w.Body.String())
	}
	var created map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	token := strings.TrimPrefix(created["public_url"].(string), "https://share.example.test/share/")

	w = call("GET", "https://share.example.test/api/public/agent-shares/"+token, "", false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Synthetic hub answer two") || strings.Contains(w.Body.String(), "Synthetic hub answer one") || strings.Contains(w.Body.String(), "Direct CLI typed question") {
		t.Fatalf("hub agy public read: %d %s", w.Code, w.Body.String())
	}

	// 4. Antigravity Desktop session (desktop-agy-<uuid>) succeeds through the same hub catalog/preview/create/public flow.
	w = call("GET", "https://app.example.test/api/v1/sessions/"+machine+"/"+desktopSID+"/share-catalog", "", true)
	var dCat map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &dCat)
	if w.Code != 200 || dCat["can_share"] != true || dCat["total_messages"].(float64) != 1 || dCat["omitted_messages"].(float64) != 1 {
		t.Fatalf("hub desktop-agy catalog: %d %s", w.Code, w.Body.String())
	}

	// 5. Empty selectable agy session is refused cleanly through the hub as source_incomplete.
	w = call("GET", "https://app.example.test/api/v1/sessions/"+machine+"/"+emptySID+"/share-catalog", "", true)
	var emptyCat map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &emptyCat)
	if w.Code != 200 || emptyCat["can_share"] != false || emptyCat["reason"] != "source_incomplete" {
		t.Fatalf("hub empty agy catalog: %d %s", w.Code, w.Body.String())
	}

	// 6. Compact/truncated agy session is refused cleanly through the hub as source_incomplete.
	w = call("GET", "https://app.example.test/api/v1/sessions/"+machine+"/"+compactSID+"/share-catalog", "", true)
	var compactCat map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &compactCat)
	if w.Code != 200 || compactCat["can_share"] != false || compactCat["reason"] != "source_incomplete" {
		t.Fatalf("hub compact agy catalog: %d %s", w.Code, w.Body.String())
	}

	// 7. Admin ownership-inspection reports source_kind = "agy-jsonl.v1" for both CLI and Desktop.
	for _, sid := range []string{cliSID, desktopSID} {
		adminReq, _ := json.Marshal(assistantwire.HTTPRequest{
			Method:         http.MethodGet,
			Path:           "/api/v1/admin/sessions/" + machine + "/" + sid + "/ownership-inspection",
			Caller:         &devicewire.Caller{Kind: devicewire.CallerKindAdmin, Issuer: issuer, CredentialID: "synthetic-admin", AdmissionID: "adm-1"},
			ShareAuthority: &route.Authority,
			Header:         map[string][]string{"Content-Type": {"application/json"}, assistantwire.AdminHeader: {"1"}},
		})
		resp, err := serveManagerHTTP(ctx, managerHandler, adminReq)
		if err != nil || resp.Status != 200 || !strings.Contains(string(resp.Body), `"source_kind":"agy-jsonl.v1"`) {
			t.Fatalf("admin inspection %s: err=%v status=%d body=%s", sid, err, resp.Status, resp.Body)
		}
	}
}
