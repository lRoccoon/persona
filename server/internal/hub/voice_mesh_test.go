package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

type voiceMeshHub struct {
	*testHub
	plain *httptest.Server
	ext   *extmgr.Manager
}

func startVoiceMeshHub(t *testing.T, id, name string, machines []MachineConfig, nodes []*meshNode, voiceSocket string) *voiceMeshHub {
	t.Helper()
	st := newMeshStore()
	dir := shortTempDir(t)
	cfg := defaultConfig()
	cfg.Machines, cfg.dir, cfg.Name = machines, dir, name
	off := false
	cfg.Mesh.Discovery, cfg.Mesh.PathSwitchSeconds = &off, 1
	h := &Hub{
		cfg:     cfg,
		version: "test",
		logger:  log.New(io.Discard, "", 0),
		byID:    map[string]*Machine{},
		clients: map[*client]struct{}{},
		calls:   map[string]chan proto.ToolResult{},
		push:    newPusher(cfg.dir, nil, func(string, ...any) {}),
	}
	h.live = newLiveActivities(h)
	h.push.hubID = h.hubID
	h.store = st
	h.public.id = id
	h.bus.idents = &memIdents{}
	mh := &testHub{h: h, store: st, nodes: map[string]*meshNode{}}
	dials := map[string]func(context.Context) (net.Conn, error){}
	for i, mc := range machines {
		if i < len(nodes) && nodes[i] != nil {
			dials[mc.ID] = nodes[i].dialer(h)
			mh.nodes[mc.ID] = nodes[i]
		}
	}
	routes := idleBodies(h.routes())
	srv := httptest.NewUnstartedServer(routes)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	plain := httptest.NewServer(routes)
	t.Cleanup(plain.Close)

	port := srv.Listener.Addr().(*net.TCPAddr).Port
	h.public.mu.Lock()
	h.public.port, h.public.fp = port, link.Pin(srv.Certificate())
	h.public.endpoints = []Endpoint{{URL: srv.URL, Kind: "lan", Port: port, Scheme: "https"}}
	h.public.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	h.linkPing = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}
	h.initMesh(ctx)
	h.mesh.mu.Lock()
	h.mesh.ping = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}
	h.mesh.mu.Unlock()
	h.startMesh(ctx)
	mh.srv, mh.cancel = srv, cancel

	host := &busHost{}
	var tok atomic.Value
	tok.Store("")
	var svc atomic.Pointer[assistant.Service]
	d := devices.New(devices.Options{
		Hub:   host,
		Logf:  func(string, ...any) {},
		Store: st,
		Answer: func(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
			s := svc.Load()
			if s == nil {
				return nil, false, nil
			}
			if out, ok, err := s.NodeAnswer(ctx, machine, method, params); ok {
				return out, ok, err
			}
			return s.NodeRequest(ctx, machine, method, params)
		},
		Event: func(machine, event string, params json.RawMessage) bool {
			if s := svc.Load(); s != nil {
				return s.NodeEvent(machine, event, params)
			}
			return true
		},
		Detached: func(machine string) {
			if s := svc.Load(); s != nil {
				s.NodeDetached(machine)
			}
		},
		DialRelay: func(ctx context.Context, query string) (devices.Relay, error) {
			return bus.DialAt(ctx, srv.URL, tok.Load().(string), srv.Client(), devicewire.RelayPath, query)
		},
		Connected: func() bool { c := host.client(); return c != nil && c.Peer() != nil },
		DialNode:  func(id string) func(context.Context) (net.Conn, error) { return dials[id] },
	})

	extCfg := &extmgr.Config{
		Listen: plain.Listener.Addr().String(),
		Token:  h.cfg.Token,
	}
	if voiceSocket != "" {
		extCfg.Extensions = []extmgr.ExtensionConfig{{
			ID:     "voice",
			Name:   "Voice",
			Kind:   "voice",
			Socket: voiceSocket,
		}}
	}
	ext := extmgr.New(extmgr.Options{
		Dir:             dir,
		Config:          extCfg,
		Hub:             host,
		Devices:         d,
		Logf:            func(string, ...any) {},
		AssistantSocket: func(w http.ResponseWriter, r *http.Request) { svc.Load().ServeSocket(w, r) },
		DialRelay: func(ctx context.Context, query string) (*websocket.Conn, error) {
			return bus.DialAt(ctx, srv.URL, tok.Load().(string), srv.Client(), devicewire.RelayPath, query)
		},
		Connected: func() bool { c := host.client(); return c != nil && c.Peer() != nil },
	})

	mctx, mcancel := context.WithCancel(context.Background())
	extDone := make(chan struct{})
	go func() {
		defer close(extDone)
		_ = ext.Run(mctx)
	}()
	select {
	case <-ext.Started():
	case <-time.After(10 * time.Second):
		t.Fatalf("%s extmgr did not start", name)
	}

	a := dialAssistant(t, h, srv.URL, false, func(o *assistant.BusOptions) {
		o.Devices = d
		o.Extensions = ext
		o.HTTPClient = srv.Client()
	})
	tok.Store(a.token)
	svc.Store(a.svc)
	a.svc.SetExtensions(ext)
	host.bh.Store(a.bh)

	m := &testManager{d: d, a: a, done: make(chan struct{})}
	go func() {
		defer close(m.done)
		_ = d.Run(mctx)
	}()
	var once sync.Once
	m.stop = func() {
		once.Do(func() {
			a.stop()
			<-a.done
			mcancel()
			<-m.done
			<-extDone
		})
	}
	mh.mgr = m
	t.Cleanup(mh.stop)
	return &voiceMeshHub{testHub: mh, plain: plain, ext: ext}
}

type fakeVoiceBackend struct {
	origin string
	mu     sync.Mutex
	paths  []string
}

func startFakeVoiceSocket(t *testing.T, sockPath, origin string) *fakeVoiceBackend {
	t.Helper()
	fb := &fakeVoiceBackend{origin: origin}
	mux := http.NewServeMux()
	record := func(r *http.Request) {
		fb.mu.Lock()
		fb.paths = append(fb.paths, r.Method+" "+r.URL.Path)
		fb.mu.Unlock()
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		writeJSON(w, map[string]any{"ok": true, "origin": origin})
	})
	mux.HandleFunc("GET /info", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if role := r.Header.Get(extwire.HeaderRole); role != "" && role != roleFull {
			writeErr(w, http.StatusForbidden, io.ErrUnexpectedEOF)
			return
		}
		writeJSON(w, map[string]any{
			"protocol": 2,
			"features": []string{"target", "runs", "asks", "speak", "dictation"},
			"origin":   origin,
			"device":   r.Header.Get(extwire.HeaderDevice),
		})
	})
	mux.HandleFunc("GET /models", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		writeJSON(w, map[string]any{
			"models":  []map[string]any{{"id": "live/live-1", "name": "Live 1"}},
			"default": "live/live-1",
			"origin":  origin,
		})
	})
	mux.HandleFunc("GET /voices", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		writeJSON(w, map[string]any{
			"voices":  []map[string]any{{"id": "alloy", "name": "Alloy"}},
			"default": "alloy",
			"origin":  origin,
		})
	})
	mux.HandleFunc("POST /speak", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if role := r.Header.Get(extwire.HeaderRole); role != "" && role != roleFull {
			writeErr(w, http.StatusForbidden, io.ErrUnexpectedEOF)
			return
		}
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Persona-Audio-Rate", "16000")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		// Stream 640 KiB (> streams.Mux's 512 KiB stream window) in flushed PCM chunks.
		chunk := bytes.Repeat([]byte{0x11, 0x22}, 8192) // 16 KiB
		rc := http.NewResponseController(w)
		for range 40 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			_ = rc.Flush()
		}
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		if role := r.Header.Get(extwire.HeaderRole); role != "" && role != roleFull {
			writeErr(w, http.StatusForbidden, io.ErrUnexpectedEOF)
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(16 << 20)
		ctx := r.Context()

		// Read the start frame first.
		typ, raw, err := c.Read(ctx)
		if err != nil || typ != websocket.MessageText {
			return
		}
		var start struct {
			Type string `json:"type"`
			Mode string `json:"mode"`
		}
		if json.Unmarshal(raw, &start) != nil || start.Type != "start" {
			return
		}
		ready, _ := json.Marshal(map[string]any{
			"type":     "ready",
			"protocol": 2,
			"mode":     start.Mode,
			"origin":   origin,
			"device":   r.Header.Get(extwire.HeaderDevice),
		})
		if err := c.Write(ctx, websocket.MessageText, ready); err != nil {
			return
		}

		// Handle subsequent frames: trigger a >600 KiB downward PCM burst on "burst" while
		// concurrently absorbing client binary audio frames and echoing their byte count on "done".
		var upBytes atomic.Int64
		var writeMu sync.Mutex
		writeFrame := func(mt websocket.MessageType, b []byte) error {
			writeMu.Lock()
			defer writeMu.Unlock()
			return c.Write(ctx, mt, b)
		}
		var wg sync.WaitGroup
		defer wg.Wait()
		for {
			mt, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if mt == websocket.MessageBinary {
				upBytes.Add(int64(len(data)))
				continue
			}
			var msg struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Text {
			case "burst":
				wg.Go(func() {
					chunk := bytes.Repeat([]byte{0x33, 0x44}, 8192) // 16 KiB
					for range 40 {                                  // 640 KiB downward (> 512 KiB window)
						if err := writeFrame(websocket.MessageBinary, chunk); err != nil {
							return
						}
					}
					_ = writeFrame(websocket.MessageText, []byte(`{"type":"burst_done"}`))
				})
			case "stats":
				stat, _ := json.Marshal(map[string]any{"type": "stats", "up_bytes": upBytes.Load()})
				if err := writeFrame(websocket.MessageText, stat); err != nil {
					return
				}
			}
		}
	})

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	return fb
}

func (fb *fakeVoiceBackend) reset() {
	fb.mu.Lock()
	fb.paths = nil
	fb.mu.Unlock()
}

func (fb *fakeVoiceBackend) nonHealthPaths() []string {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	var out []string
	for _, p := range fb.paths {
		if p != "GET /health" {
			out = append(out, p)
		}
	}
	return out
}

func readVoiceTestBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	var r io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		defer gz.Close()
		r = gz
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return b
}

// TestVoiceForwardedThroughMeshMember verifies that when a client connects to a mesh member hub,
// every voice route (extensions discovery, info/models/voices, streaming /speak, bidirectional
// voice WebSocket, voice dictation mode, and /api/v1/assistant/dictation) is forwarded by
// memberForward to the center hub's voice extension and never served by the member's local voice
// socket (Refs #21994).
func TestVoiceForwardedThroughMeshMember(t *testing.T) {
	box := newMeshNode("uid-box", "box", "s1")
	lap := newMeshNode("uid-lap", "lap", "s2")
	box.resident, lap.resident = true, true

	sockDir := shortTempDir(t)
	centerSock := filepath.Join(sockDir, "center-voice.sock")
	memberSock := filepath.Join(sockDir, "member-voice.sock")
	centerVoice := startFakeVoiceSocket(t, centerSock, "center")
	memberVoice := startFakeVoiceSocket(t, memberSock, "member")

	center := startVoiceMeshHub(t, hubB, "Center", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}, []*meshNode{box}, centerSock)
	member := startVoiceMeshHub(t, hubA, "Member", []MachineConfig{{ID: "lap", Name: "Laptop", Kind: "link"}}, []*meshNode{lap}, memberSock)

	// Mark incoming connections to memberPub as sourcePublic (matching a public reverse proxy / internet ingress).
	memberPub := httptest.NewUnstartedServer(idleBodies(member.h.routes()))
	memberPub.EnableHTTP2 = true
	memberPub.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, publicProxyKey{}, true)
	}
	memberPub.StartTLS()
	t.Cleanup(memberPub.Close)

	// Issue a member device token before joining so credential handover to center is also exercised.
	memberTok, memberDevID := member.deviceToken(t, roleFull)

	joinHubs(t, member.testHub, center.testHub)
	member.waitCenter(t, hubB)
	center.waitCenter(t, hubB)
	memberVoice.reset()

	centerTok, _ := center.deviceToken(t, roleFull)
	answerTok, _ := center.deviceToken(t, roleAnswer)

	eventually(t, 15*time.Second, "both machines online on center", func() bool {
		ms := center.machines(t, centerTok)
		return len(ms) == 2 && ms["box"].Online && ms["lap"].Online
	})
	waitLocalVoiceReady(t, center, centerTok)
	eventually(t, 15*time.Second, "voice extension reachable via member with handed-over token", func() bool {
		st, b := member.do(t, "GET", "/api/v1/extensions", memberTok, "")
		return st == 200 && hasRunningVoiceExtension(b, "extensions")
	})

	h2Client := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
			ForceAttemptHTTP2: true,
		},
	}
	t.Cleanup(h2Client.CloseIdleConnections)

	h1Client := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
			ForceAttemptHTTP2: false,
		},
	}
	t.Cleanup(h1Client.CloseIdleConnections)

	t.Run("http_discovery_info_models_voices_and_auth", func(t *testing.T) {
		for _, tc := range []struct {
			name, tok, path, want string
		}{
			{"center_tok_info", centerTok, "/api/v1/extensions/voice/info", `"origin":"center"`},
			{"member_tok_info", memberTok, "/api/v1/extensions/voice/info", `"device":"` + memberDevID + `"`},
			{"member_tok_legacy_info", memberTok, "/api/v1/plugins/voice/info", `"origin":"center"`},
			{"member_tok_models", memberTok, "/api/v1/extensions/voice/models", `"live/live-1"`},
			{"member_tok_voices", memberTok, "/api/v1/extensions/voice/voices?model=live/live-1", `"alloy"`},
		} {
			req, _ := http.NewRequest("GET", memberPub.URL+tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+tc.tok)
			req.Header.Set("Origin", "https://member.example.com")
			req.Header.Set("Accept-Language", "en")
			req.Header.Set("Accept-Encoding", "gzip")
			resp, err := h2Client.Do(req)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			b := readVoiceTestBody(t, resp)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: status %d, want 200: %s", tc.name, resp.StatusCode, b)
			}
			if !strings.Contains(string(b), tc.want) {
				t.Fatalf("%s: body %q missing %q", tc.name, b, tc.want)
			}
		}

		// Answer-only device token must be rejected with 403.
		req, _ := http.NewRequest("GET", memberPub.URL+"/api/v1/extensions/voice/info", nil)
		req.Header.Set("Authorization", "Bearer "+answerTok)
		resp, err := h2Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("answer-only status = %d, want 403", resp.StatusCode)
		}

		// Master token from sourcePublic must be rejected with 403 master_token_local_only.
		req, _ = http.NewRequest("GET", memberPub.URL+"/api/v1/extensions/voice/info", nil)
		req.Header.Set("Authorization", "Bearer "+center.h.cfg.Token)
		resp, err = h2Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b := readVoiceTestBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "master_token_local_only") {
			t.Fatalf("master token over public source = %d %s, want 403 master_token_local_only", resp.StatusCode, b)
		}
	})

	t.Run("streaming_speak", func(t *testing.T) {
		req, _ := http.NewRequest("POST", memberPub.URL+"/api/v1/extensions/voice/speak", strings.NewReader(`{"text":"hello"}`))
		req.Header.Set("Authorization", "Bearer "+memberTok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := h2Client.Do(req)
		if err != nil {
			t.Fatalf("speak: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("speak status = %d: %s", resp.StatusCode, b)
		}
		if rate := resp.Header.Get("X-Persona-Audio-Rate"); rate != "16000" {
			t.Fatalf("X-Persona-Audio-Rate = %q, want 16000", rate)
		}
		if ce := resp.Header.Get("Content-Encoding"); ce != "" {
			t.Fatalf("unexpected Content-Encoding %q on PCM stream", ce)
		}
		pcm, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read speak PCM: %v", err)
		}
		if len(pcm) != 40*16384 {
			t.Fatalf("speak PCM bytes = %d, want %d", len(pcm), 40*16384)
		}
	})

	t.Run("ws_bidirectional_audio_and_ping", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		wsURL := "wss" + strings.TrimPrefix(memberPub.URL, "https") + "/api/v1/extensions/voice/ws"
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPClient: h1Client,
			HTTPHeader: http.Header{
				"Authorization": {"Bearer " + memberTok},
				"Origin":        {"https://member.example.com"},
			},
			CompressionMode: websocket.CompressionContextTakeover,
		})
		if err != nil {
			t.Fatalf("dial voice ws: %v", err)
		}
		defer conn.CloseNow()
		conn.SetReadLimit(16 << 20)

		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"start","protocol":2}`)); err != nil {
			t.Fatalf("write start: %v", err)
		}
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read ready: %v", err)
		}
		if !strings.Contains(string(raw), `"origin":"center"`) || !strings.Contains(string(raw), `"device":"`+memberDevID+`"`) {
			t.Fatalf("ready frame = %s, want center origin and member device id", raw)
		}

		// Concurrent reader so websocket.Conn.Ping receives Pong frames while audio streams.
		type wsEv struct {
			typ  websocket.MessageType
			data []byte
			err  error
		}
		evs := make(chan wsEv, 128)
		go func() {
			for {
				mt, d, rerr := conn.Read(ctx)
				evs <- wsEv{mt, d, rerr}
				if rerr != nil {
					return
				}
			}
		}()

		if err := conn.Ping(ctx); err != nil {
			t.Fatalf("initial ping: %v", err)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"text","text":"burst"}`)); err != nil {
			t.Fatalf("write burst trigger: %v", err)
		}

		const wantBytes = 40 * 16384 // 640 KiB each way (> 512 KiB streams.Mux window)
		upErr := make(chan error, 1)
		go func() {
			chunk := bytes.Repeat([]byte{0x05, 0x06}, 8192)
			for range 40 {
				if err := conn.Write(ctx, websocket.MessageBinary, chunk); err != nil {
					upErr <- err
					return
				}
			}
			upErr <- conn.Write(ctx, websocket.MessageText, []byte(`{"type":"text","text":"stats"}`))
		}()

		var downBytes int
		var gotBurstDone, gotStats bool
		for !gotBurstDone || !gotStats {
			ev := <-evs
			if ev.err != nil {
				t.Fatalf("read during bidirectional audio (down=%d): %v", downBytes, ev.err)
			}
			if ev.typ == websocket.MessageBinary {
				downBytes += len(ev.data)
				continue
			}
			var f struct {
				Type    string `json:"type"`
				UpBytes int64  `json:"up_bytes"`
			}
			if json.Unmarshal(ev.data, &f) != nil {
				continue
			}
			switch f.Type {
			case "burst_done":
				gotBurstDone = true
			case "stats":
				gotStats = true
				if f.UpBytes != wantBytes {
					t.Fatalf("server received %d upward audio bytes, want %d", f.UpBytes, wantBytes)
				}
			}
		}
		if err := <-upErr; err != nil {
			t.Fatalf("upload audio: %v", err)
		}
		if downBytes != wantBytes {
			t.Fatalf("client received %d downward audio bytes, want %d", downBytes, wantBytes)
		}
		if err := conn.Ping(ctx); err != nil {
			t.Fatalf("post-audio ping: %v", err)
		}
	})

	t.Run("ws_voice_dictation_mode", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		wsURL := "wss" + strings.TrimPrefix(memberPub.URL, "https") + "/api/v1/extensions/voice/ws"
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPClient: h1Client,
			HTTPHeader: http.Header{"Authorization": {"Bearer " + memberTok}},
		})
		if err != nil {
			t.Fatalf("dial voice dictation: %v", err)
		}
		defer conn.CloseNow()
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"start","protocol":2,"mode":"dictation"}`)); err != nil {
			t.Fatal(err)
		}
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"mode":"dictation"`) || !strings.Contains(string(raw), `"origin":"center"`) {
			t.Fatalf("dictation ready = %s, want dictation from center", raw)
		}
	})

	t.Run("ws_assistant_dictation_route", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		wsURL := "wss" + strings.TrimPrefix(memberPub.URL, "https") + "/api/v1/assistant/dictation"

		// Answer-only device must be rejected before reaching the assistant.
		_, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPClient: h1Client,
			HTTPHeader: http.Header{"Authorization": {"Bearer " + answerTok}},
		})
		if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			status := 0
			if resp != nil {
				status = resp.StatusCode
			}
			t.Fatalf("answer-only dictation status = %d (err=%v), want 403", status, err)
		}

		// Full device upgrades cleanly through member -> center -> assistant.Service.
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPClient: h1Client,
			HTTPHeader: http.Header{"Authorization": {"Bearer " + memberTok}},
		})
		if err != nil {
			t.Fatalf("dial assistant dictation via member: %v", err)
		}
		defer conn.CloseNow()
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"start"}`)); err != nil {
			t.Fatal(err)
		}
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read assistant dictation response: %v", err)
		}
		// Without a configured transcriber in this unit fixture, assistant.Service answers with a protocol error frame.
		if !strings.Contains(string(raw), `"type":"error"`) && !strings.Contains(string(raw), `"type":"ready"`) {
			t.Fatalf("assistant dictation first frame = %s", raw)
		}
	})

	// Center's voice backend must have served client traffic, while member's local voice socket saw zero client hits.
	if len(centerVoice.nonHealthPaths()) == 0 {
		t.Fatal("center voice backend received no client requests")
	}
	if got := memberVoice.nonHealthPaths(); len(got) != 0 {
		t.Fatalf("member local voice socket received client traffic after join: %v", got)
	}
}
