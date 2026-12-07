package devices

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestShareAgyCatalogPreviewFutureAndEmptyRefusal(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const (
		machine    = "synthetic-agy-machine"
		issuer     = "synthetic-agy-authority"
		subject    = "50000000-0000-4000-8000-000000000001"
		gen        = "synthetic-agy-generation"
		sessionID  = "agy-c0000000-0000-4000-8000-000000000001"
		emptySID   = "agy-c0000000-0000-4000-8000-000000000002"
		desktopSID = "desktop-agy-c0000000-0000-4000-8000-000000000003"
	)

	owner, err := store.AttributeSession(ctx, db.SessionShareOwnership{
		Machine: machine, SessionID: sessionID, Issuer: issuer, Subject: subject,
		Incarnation: "synthetic-agy-inc-1", Generation: gen,
	}, "synthetic-admin", "Synthetic agy test", "synthetic-checkpoint-1")
	if err != nil {
		t.Fatal(err)
	}
	emptyOwner, err := store.AttributeSession(ctx, db.SessionShareOwnership{
		Machine: machine, SessionID: emptySID, Issuer: issuer, Subject: subject,
		Incarnation: "synthetic-agy-inc-2", Generation: gen,
	}, "synthetic-admin", "Synthetic agy empty test", "synthetic-checkpoint-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AttributeSession(ctx, db.SessionShareOwnership{
		Machine: machine, SessionID: desktopSID, Issuer: issuer, Subject: subject,
		Incarnation: "synthetic-agy-inc-3", Generation: gen,
	}, "synthetic-admin", "Synthetic desktop agy test", "synthetic-checkpoint-3"); err != nil {
		t.Fatal(err)
	}

	// Record one delivered Persona app submission for sessionID (interleaved before the assistant turn).
	if err := store.PutShareSubmission(ctx, "sub-agy-1", owner.Machine, owner.SessionID, owner.Incarnation, "digest-1", "Synthetic Persona submission"); err != nil {
		t.Fatal(err)
	}
	if err := store.SettleShareSubmission(ctx, "sub-agy-1", owner.Machine, owner.SessionID, "delivered"); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, `UPDATE share_submission_receipts SET created_at=$1 WHERE submission_id=$2`,
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), "sub-agy-1"); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	transcripts := map[string][]byte{
		sessionID: []byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nSynthetic Persona submission with extra context\n</USER_REQUEST>"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Checking file","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/a.txt"}}]}`,
			`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"Synthetic tool output"}`,
			`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"Synthetic agy answer one"}`,
		}, "\n") + "\n"),
		// Direct CLI session with only USER_INPUT and no completed assistant turn (selectable content is empty).
		emptySID: []byte(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nOnly typed input\n</USER_REQUEST>"}` + "\n"),
		// Antigravity Desktop session with inline tool + spilled external output.txt tool (spilled entry omitted).
		desktopSID: []byte(strings.Join([]string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nDesktop direct typed prompt\n</USER_REQUEST>"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","tool_calls":[{"name":"read_file","args":{"Path":"/workspace/ok.txt"}},{"name":"run_command","args":{"CommandLine":"dump-huge"}}]}`,
			`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:02Z","content":"Inline desktop output"}`,
			`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-02-01T00:00:03Z","content":"The tool's output was truncated due to being too long. You can find the full output in a file at file:///workspace/.system_generated/steps/3/output.txt.\n\nTruncated preview"}`,
			`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:04Z","content":"Synthetic desktop answer one"}`,
		}, "\n") + "\n"),
	}

	managerConn, nodeConn := net.Pipe()
	nodePeer := rpc.New("synthetic-agy-node", nodeConn)
	managerPeer := rpc.New("synthetic-agy-manager", managerConn)
	nodePeer.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) {
		var req devicewire.ShareProjectionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		raw := append([]byte(nil), transcripts[string(req.SessionID)]...)
		mu.Unlock()
		return transcript.ProjectShareBytes(ctx, raw, "source:"+string(req.SessionID), req.Incarnation, req.Previous)
	}
	go nodePeer.Serve(ctx, nodeConn)
	go managerPeer.Serve(ctx, managerConn)
	defer nodePeer.Close(nil)
	defer managerPeer.Close(nil)

	a := devicewire.ShareAuthority{Issuer: issuer, Machine: machine, Generation: gen}
	handle := make([]byte, 16)
	if _, err := rand.Read(handle); err != nil {
		t.Fatal(err)
	}
	d := New(Options{Store: store})
	d.cfg = devicewire.Config{
		ShareAuthorities:   map[string]devicewire.ShareAuthority{machine: a},
		SharePublicOrigin:  "https://share.example.test",
		ShareRoutingHandle: handle,
	}
	d.byID[machine] = &Machine{
		cfg:  MachineConfig{ID: machine},
		d:    d,
		peer: managerPeer,
		info: proto.NodeInfo{Capabilities: []string{devicewire.ProjectionCapability, devicewire.AgyProjectionCapability}},
	}
	caller := devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: issuer, OwnerSubject: subject,
		CredentialID: "synthetic-agy-device", BindingRevision: 1, AdmissionID: "synthetic-admission",
	}
	mux := d.Handler(http.NotFoundHandler())
	call := func(c devicewire.Caller, method, path string, body any) (int, map[string]any, string) {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		} else {
			reader = bytes.NewReader(nil)
		}
		r := httptest.NewRequest(method, path, reader)
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(devicewire.WithCaller(r.Context(), c))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("invalid json %d: %s", w.Code, w.Body.String())
		}
		return w.Code, out, w.Body.String()
	}

	// 1. Empty selectable content session is refused cleanly at share-catalog (no empty link).
	code, emptyCat, _ := call(caller, "GET", "/api/v1/sessions/"+machine+"/"+emptyOwner.SessionID+"/share-catalog", nil)
	if code != 200 || emptyCat["can_share"] != false || emptyCat["reason"] != "source_incomplete" {
		t.Fatalf("empty selectable agy session was not refused clearly: code=%d body=%+v", code, emptyCat)
	}

	// 2. Empty individual selection is rejected by selectShare (never produces an empty link).
	if _, err := selectShare([]devicewire.ShareProjectionMessage{{Message: devicewire.PublicShareMessage{ID: "m1"}}}, devicewire.ShareSelection{Mode: "individual", MessageIDs: []devicewire.ShareMessageID{}}); err == nil {
		t.Fatal("empty individual selection was accepted")
	}
	if _, err := selectShare(nil, devicewire.ShareSelection{Mode: "all"}); err == nil {
		t.Fatal("all selection on empty catalog was accepted")
	}

	// 3. Normal agy session catalog returns receipt user message + assistant turn, omits native USER_INPUT as unknown_provenance.
	code, cat, _ := call(caller, "GET", "/api/v1/sessions/"+machine+"/"+sessionID+"/share-catalog", nil)
	if code != 200 || cat["can_share"] != true || cat["total_messages"].(float64) != 2 || cat["omitted_messages"].(float64) != 1 {
		t.Fatalf("agy catalog: code=%d body=%+v", code, cat)
	}
	msgs := cat["messages"].([]any)
	if msgs[0].(map[string]any)["role"] != "user" || msgs[0].(map[string]any)["text"] != "Synthetic Persona submission" {
		t.Fatalf("first message not interleaved submission receipt: %+v", msgs[0])
	}
	if msgs[1].(map[string]any)["role"] != "assistant" || msgs[1].(map[string]any)["text"] != "Synthetic agy answer one" {
		t.Fatalf("second message not agy assistant answer: %+v", msgs[1])
	}

	// 4. Preview with tools on + include_future on shows exact messages and omission count.
	snapID := cat["snapshot_id"].(string)
	snapVer := cat["snapshot_version"].(string)
	yes := true
	policy := sharePolicy{
		Operation: "create", SnapshotID: snapID, SnapshotVersion: snapVer,
		Selection: &devicewire.ShareSelection{Mode: "all"}, Future: &yes, Tools: &yes, Days: 3,
	}
	code, preview, rawPreview := call(caller, "POST", "/api/v1/sessions/"+machine+"/"+sessionID+"/share-preview", policy)
	if code != 200 || preview["selected_count"].(float64) != 2 || preview["omitted_count"].(float64) != 1 || !strings.Contains(rawPreview, "Synthetic tool output") {
		t.Fatalf("agy preview: code=%d body=%s", code, rawPreview)
	}

	// 5. Create share and read publicly.
	createReq := shareCreateRequest{
		RequestID: "30000000-0000-4000-8000-000000000001", Machine: machine, Session: sessionID,
		SnapshotID: snapID, SnapshotVersion: snapVer, Selection: devicewire.ShareSelection{Mode: "all"},
		Future: true, Tools: true, Days: 3,
		Ack: shareAck{Sensitive: true, Policy: 1, Preview: preview["preview_id"].(string)},
	}
	code, created, _ := call(caller, "POST", "/api/v1/agent-shares", createReq)
	if code != 201 {
		t.Fatalf("create agy share: code=%d body=%+v", code, created)
	}
	shareID := created["share"].(map[string]any)["share_id"].(string)
	token := strings.TrimPrefix(created["public_url"].(string), "https://share.example.test/share/")

	anon := devicewire.Caller{Kind: devicewire.CallerKindAnonymous}
	code, pub, rawPub := call(anon, "GET", "/api/public/agent-shares/"+token, nil)
	if code != 200 || len(pub["messages"].([]any)) != 2 || !strings.Contains(rawPub, "Synthetic tool output") {
		t.Fatalf("initial public read: code=%d body=%s", code, rawPub)
	}

	// 6. Future append: new completed turn appears after ingestion.
	mu.Lock()
	transcripts[sessionID] = append(transcripts[sessionID],
		[]byte(`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:01:00Z","content":"Synthetic future answer"}`+"\n")...)
	mu.Unlock()
	if err := d.ingestShare(ctx, shareID); err != nil {
		t.Fatal(err)
	}
	code, pub, rawPub = call(anon, "GET", "/api/public/agent-shares/"+token, nil)
	if code != 200 || len(pub["messages"].([]any)) != 3 || !strings.Contains(rawPub, "Synthetic future answer") {
		t.Fatalf("future public read: code=%d body=%s", code, rawPub)
	}

	// 7. Rewind pauses future publication while retaining sealed history.
	mu.Lock()
	transcripts[sessionID] = append(transcripts[sessionID],
		[]byte(`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:02:00Z","content":"Rewound answer"}`+"\n")...)
	mu.Unlock()
	if err := d.ingestShare(ctx, shareID); err != nil {
		t.Fatal(err)
	}
	code, pub, _ = call(anon, "GET", "/api/public/agent-shares/"+token, nil)
	if code != 200 || pub["publication_status"] != "paused" || len(pub["messages"].([]any)) != 3 {
		t.Fatalf("rewind did not pause while retaining sealed history: code=%d body=%+v", code, pub)
	}

	// 8. Desktop session: spilled output omitted under show_tools=true, and whole-file rewrite pauses with source_changed.
	code, dCat, rawDCat := call(caller, "GET", "/api/v1/sessions/"+machine+"/"+desktopSID+"/share-catalog", nil)
	if code != 200 || dCat["can_share"] != true || dCat["total_messages"].(float64) != 1 || dCat["omitted_messages"].(float64) != 2 ||
		!strings.Contains(rawDCat, "unknown_provenance") || !strings.Contains(rawDCat, "component_incomplete") {
		t.Fatalf("desktop catalog: code=%d body=%s", code, rawDCat)
	}
	dPolicy := sharePolicy{
		Operation: "create", SnapshotID: dCat["snapshot_id"].(string), SnapshotVersion: dCat["snapshot_version"].(string),
		Selection: &devicewire.ShareSelection{Mode: "all"}, Future: &yes, Tools: &yes, Days: 3,
	}
	code, dPrev, rawDPrev := call(caller, "POST", "/api/v1/sessions/"+machine+"/"+desktopSID+"/share-preview", dPolicy)
	if code != 200 || !strings.Contains(rawDPrev, "Inline desktop output") || strings.Contains(rawDPrev, "output.txt") || strings.Contains(rawDPrev, "dump-huge") || strings.Contains(rawDPrev, "Desktop direct typed prompt") {
		t.Fatalf("desktop preview exposed spilled or typed content: code=%d body=%s", code, rawDPrev)
	}
	dCreate := shareCreateRequest{
		RequestID: "30000000-0000-4000-8000-000000000002", Machine: machine, Session: desktopSID,
		SnapshotID: dCat["snapshot_id"].(string), SnapshotVersion: dCat["snapshot_version"].(string),
		Selection: devicewire.ShareSelection{Mode: "all"}, Future: true, Tools: true, Days: 3,
		Ack: shareAck{Sensitive: true, Policy: 1, Preview: dPrev["preview_id"].(string)},
	}
	code, dCreated, _ := call(caller, "POST", "/api/v1/agent-shares", dCreate)
	if code != 201 {
		t.Fatalf("create desktop share: code=%d body=%+v", code, dCreated)
	}
	dShareID := dCreated["share"].(map[string]any)["share_id"].(string)
	dToken := strings.TrimPrefix(dCreated["public_url"].(string), "https://share.example.test/share/")

	// Rewrite/prune desktop transcript_full.jsonl -> pauses with source_changed while retaining sealed history.
	mu.Lock()
	rewritten := append([]byte(nil), transcripts[desktopSID]...)
	rewritten[20] = 'X'
	transcripts[desktopSID] = rewritten
	mu.Unlock()
	if err := d.ingestShare(ctx, dShareID); err != nil {
		t.Fatal(err)
	}
	code, dPub, rawDPub := call(anon, "GET", "/api/public/agent-shares/"+dToken, nil)
	if code != 200 || dPub["publication_status"] != "paused" || len(dPub["messages"].([]any)) != 1 || !strings.Contains(rawDPub, "Synthetic desktop answer one") {
		t.Fatalf("desktop rewrite pause: code=%d body=%s", code, rawDPub)
	}
}

func TestShareAgyOldNodeMapsToNodeOutdatedForAdminAndOwner(t *testing.T) {
	// Verify new nodes announce the capability and wire constants match.
	foundAnnounced := false
	for _, cap := range nodeproto.Announced {
		if cap == nodeproto.ShareProjectionAgy {
			foundAnnounced = true
			break
		}
	}
	if !foundAnnounced || nodeproto.ShareProjectionAgy != devicewire.AgyProjectionCapability {
		t.Fatalf("ShareProjectionAgy capability mismatch: announced=%v nodeproto=%q devicewire=%q",
			foundAnnounced, nodeproto.ShareProjectionAgy, devicewire.AgyProjectionCapability)
	}

	ctx := context.Background()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const (
		machine     = "synthetic-old-agy-machine"
		issuer      = "synthetic-old-agy-authority"
		subject     = "50000000-0000-4000-8000-000000000009"
		gen         = "synthetic-old-agy-gen"
		cliSID      = "agy-d0000000-0000-4000-8000-000000000001"
		desktopSID  = "desktop-agy-d0000000-0000-4000-8000-000000000002"
		livePaneSID = "pane-live-agy-1"
		otherSID    = "other-unsupported-1"
	)

	for i, sid := range []string{cliSID, desktopSID, livePaneSID, otherSID} {
		if _, err := store.AttributeSession(ctx, db.SessionShareOwnership{
			Machine: machine, SessionID: sid, Issuer: issuer, Subject: subject,
			Incarnation: "synthetic-old-inc-" + string(rune('a'+i)), Generation: gen,
		}, "synthetic-admin", "old node test", "synthetic-cp-"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}

	managerConn, nodeConn := net.Pipe()
	nodePeer := rpc.New("synthetic-old-node", nodeConn)
	managerPeer := rpc.New("synthetic-old-mgr", managerConn)
	var mu sync.Mutex
	var calledSIDs []string
	nodePeer.OnRequest = func(_ context.Context, _ string, params json.RawMessage) (any, error) {
		var req devicewire.ShareProjectionRequest
		_ = json.Unmarshal(params, &req)
		mu.Lock()
		calledSIDs = append(calledSIDs, string(req.SessionID))
		mu.Unlock()
		return devicewire.ShareProjection{Complete: false, Reason: "source_unsupported", Messages: []devicewire.ShareProjectionMessage{}}, nil
	}
	go nodePeer.Serve(ctx, nodeConn)
	go managerPeer.Serve(ctx, managerConn)
	defer nodePeer.Close(nil)
	defer managerPeer.Close(nil)

	a := devicewire.ShareAuthority{Issuer: issuer, Machine: machine, Generation: gen}
	d := New(Options{Store: store})
	d.cfg = devicewire.Config{
		ShareAuthorities:  map[string]devicewire.ShareAuthority{machine: a},
		SharePublicOrigin: "https://share.example.test",
	}
	// Old node advertises share_projection.v1, NOT share_projection_agy.v1.
	m := &Machine{
		cfg:  MachineConfig{ID: machine},
		d:    d,
		peer: managerPeer,
		info: proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: []string{nodeproto.Sessions, devicewire.ProjectionCapability}},
		sessions: []proto.Session{
			{SessionID: livePaneSID, MachineID: machine, Agent: "agy", Title: "Live agy pane"},
		},
	}
	d.byID[machine] = m

	mux := d.Handler(http.NotFoundHandler())
	ownerCaller := devicewire.Caller{
		Kind: devicewire.CallerKindDevice, Issuer: issuer, OwnerSubject: subject,
		CredentialID: "synthetic-old-dev", BindingRevision: 1, AdmissionID: "synthetic-old-adm",
	}
	adminCaller := devicewire.Caller{
		Kind: devicewire.CallerKindAdmin, Issuer: issuer,
		CredentialID: "synthetic-admin-hash", AdmissionID: "synthetic-admin-adm",
	}
	call := func(c devicewire.Caller, method, path string, withAuth bool) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		rCtx := devicewire.WithCaller(r.Context(), c)
		if withAuth {
			rCtx = devicewire.WithShareAuthority(rCtx, a)
		}
		r = r.WithContext(rCtx)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("invalid json %d: %s", w.Code, w.Body.String())
		}
		return w.Code, out
	}

	// 1. Admin ownership-inspection returns 409 node_outdated for agy-*, desktop-agy-*, and live agy pane.
	for _, sid := range []string{cliSID, desktopSID, livePaneSID} {
		code, body := call(adminCaller, "GET", "/api/v1/admin/sessions/"+machine+"/"+sid+"/ownership-inspection", true)
		if code != http.StatusConflict || body["code"] != proto.CodeNodeOutdated {
			t.Fatalf("admin inspection(%s) on old node: code=%d body=%+v, want 409 %s", sid, code, body, proto.CodeNodeOutdated)
		}
	}

	// 2. Owner share-catalog returns can_share=false reason=node_outdated for agy-*, desktop-agy-*, and live agy pane.
	for _, sid := range []string{cliSID, desktopSID, livePaneSID} {
		code, body := call(ownerCaller, "GET", "/api/v1/sessions/"+machine+"/"+sid+"/share-catalog", false)
		if code != http.StatusOK || body["can_share"] != false || body["reason"] != proto.CodeNodeOutdated {
			t.Fatalf("owner share-catalog(%s) on old node: code=%d body=%+v, want can_share=false reason=%s", sid, code, body, proto.CodeNodeOutdated)
		}
	}

	// Old node must not have been called for any agy session.
	mu.Lock()
	if len(calledSIDs) != 0 {
		t.Fatalf("RPC was sent to old node lacking %s: %v", devicewire.AgyProjectionCapability, calledSIDs)
	}
	mu.Unlock()

	// 3. Non-agy unsupported session on the same old node still calls the node and reports source_unsupported.
	code, body := call(adminCaller, "GET", "/api/v1/admin/sessions/"+machine+"/"+otherSID+"/ownership-inspection", true)
	if code != http.StatusConflict || body["code"] != "source_unsupported" {
		t.Fatalf("admin inspection(%s) on old node: code=%d body=%+v, want 409 source_unsupported", otherSID, code, body)
	}
	mu.Lock()
	if len(calledSIDs) != 1 || calledSIDs[0] != otherSID {
		t.Fatalf("expected non-agy session to call node once, got %v", calledSIDs)
	}
	mu.Unlock()
}
