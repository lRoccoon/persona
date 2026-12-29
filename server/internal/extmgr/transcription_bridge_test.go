package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

// Wave C2c transcription bridge exit gates (Tracking #36339). Every wait is
// event-driven (the bridge's active-count broadcast, host.Proc.Wait on its
// change channel, channels and context deadlines): this file contains no fixed
// delay calls. The scripted providers and the re-exec'd client child are real
// processes over real Unix sockets.

// c2cHarness wires one Manager with the bridge and scripted transcription
// provider extensions.
type c2cHarness struct {
	t    *testing.T
	h    *Manager
	svc  *recordinghost.Service
	res  *c2cResolver
	path string
}

func newC2CHarness(t *testing.T, cfgs ...ExtensionConfig) *c2cHarness {
	t.Helper()
	h := newTestManager(t)
	h.store = newExtensionStore()
	res := &c2cResolver{}
	svc := recordinghost.New("recording", h.cfg.dir,
		recordinghost.WithRelay(h),
		recordinghost.WithProvider(func() recordinghost.HostPorts { return c2cHostPorts{target: res.resolve} }))
	h.opts.Runtime = svc
	if admission := svc.Start(); admission != nil {
		h.opts.AudioStreamAdmission = admission
	}
	t.Cleanup(svc.Close)
	startTestExtensions(t, h, cfgs...)
	return &c2cHarness{t: t, h: h, svc: svc, res: res,
		path: filepath.Join(h.cfg.dir, "transcription-bridge.sock")}
}

func c2cEchoConfig(id string) ExtensionConfig {
	self, _ := os.Executable()
	return ExtensionConfig{ID: id, Kind: "transcription", Command: self,
		Env: map[string]string{"PERSONA_TEST_PLUGIN": "transcription", "TRANSCRIPTION_CIDS": id}}
}

func c2cScriptConfig(plugin, id, cid string) ExtensionConfig {
	self, _ := os.Executable()
	return ExtensionConfig{ID: id, Kind: "transcription", Command: self,
		Env: map[string]string{"PERSONA_TEST_PLUGIN": plugin, "C2C_CID": cid}}
}

func (x *c2cHarness) waitReady(id string) {
	x.t.Helper()
	hp := x.h.extensions.get(id)
	if hp == nil || hp.proc == nil {
		x.t.Fatalf("extension %s has no process", id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := hp.proc.Wait(ctx); err != nil {
		x.t.Fatalf("extension %s not ready: %v", id, err)
	}
}

func (x *c2cHarness) setTarget(ref, pin string) { x.res.set(ref, pin) }

func (x *c2cHarness) grant(extID string) string {
	spec := &host.Spec{}
	x.svc.BindRun(extID, spec)
	env := spec.StartEnv()
	tok := tokenFromEnv(env, wireTranscribeEnvToken)
	if tok == "" {
		x.t.Fatal("empty bridge token")
	}
	return tok
}

func (x *c2cHarness) client(token string) *wireTranscribeClient {
	c, err := wireTranscribeNew(x.path, token)
	if err != nil {
		x.t.Fatalf("new client: %v", err)
	}
	return c
}

// waitProcIdle waits for the upstream request count to return to zero. HTTP and
// WebSocket bookkeeping does not close Proc.Changes, so poll the public Idle
// predicate on a short ticker under a bounded deadline.
func (x *c2cHarness) waitProcIdle(id string) {
	x.t.Helper()
	hp := x.h.extensions.get(id)
	if hp == nil || hp.proc == nil {
		x.t.Fatalf("extension %s missing", id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if hp.proc.Idle() {
			return
		}
		select {
		case <-ctx.Done():
			x.t.Fatalf("extension %s still busy: %v", id, ctx.Err())
		case <-ticker.C:
		}
	}
}

// c2cWaitReadError drains frames until the session closes or the deadline.
func c2cWaitReadError(t *testing.T, sess *wireTranscribeSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if _, err := sess.Read(ctx); err != nil {
			return
		}
	}
}

// c2cUnixStatus performs one unauthenticated-or-not HTTP GET on the bridge.
func c2cUnixStatus(t *testing.T, socket, authHeader string) int {
	t.Helper()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", socket)
	}}
	cl := &http.Client{Transport: tr}
	req, err := http.NewRequest(http.MethodGet, "http://bridge"+wireTranscribePathInfo, nil)
	if err != nil {
		t.Fatal(err)
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	res, err := cl.Do(req)
	if err != nil {
		t.Fatalf("bridge info request: %v", err)
	}
	defer res.Body.Close()
	return res.StatusCode
}

// c2cResolver is a mutable target resolver for the provider-switch gate.
type c2cResolver struct {
	mu  sync.Mutex
	ref string
	pin string
	err error
}

func (r *c2cResolver) resolve(context.Context) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ref, r.pin, r.err
}

func (r *c2cResolver) set(ref, pin string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ref, r.pin = ref, pin
}

// ---- Gate 1: concurrent multi-session frame isolation + done count to zero. ----

func TestTranscriptionBridgeConcurrentSessions(t *testing.T) {
	x := newC2CHarness(t, c2cEchoConfig("tx"))
	x.waitReady("tx")
	x.setTarget("tx/tx", "")

	const n = 12
	token := x.grant("recording")
	cl := x.client(token)

	var wg sync.WaitGroup
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			sess, err := cl.Dial(ctx)
			if err != nil {
				errs <- fmt.Errorf("session %d dial: %w", i, err)
				return
			}
			defer sess.CloseNow()

			// Consume the provider's opening "seen" frame.
			if _, err := sess.Read(ctx); err != nil {
				errs <- fmt.Errorf("session %d seen: %w", i, err)
				return
			}
			bin := []byte(fmt.Sprintf("binary-batch-%02d-%s", i, bytes.Repeat([]byte{byte('a' + i%26)}, 64)))
			if err := sess.SendAudio(ctx, bin); err != nil {
				errs <- fmt.Errorf("session %d audio: %w", i, err)
				return
			}
			typ, got, err := sess.ReadMessage(ctx)
			if err != nil || typ != websocket.MessageBinary || !bytes.Equal(got, bin) {
				errs <- fmt.Errorf("session %d binary echo: typ=%v len=%d err=%v", i, typ, len(got), err)
				return
			}
			lang := fmt.Sprintf("iso-%02d", i)
			if err := sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFStart, Language: lang}); err != nil {
				errs <- fmt.Errorf("session %d start: %w", i, err)
				return
			}
			f, err := sess.Read(ctx)
			if err != nil || f.Type != wire.TFStart || f.Language != lang {
				errs <- fmt.Errorf("session %d text echo: %+v err=%v", i, f, err)
				return
			}
			if err := sess.Close(); err != nil {
				errs <- fmt.Errorf("session %d close: %w", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	x.waitProcIdle("tx")
}

// ---- Gate 2: dual-process real Unix socket, multi-batch binary + text control + full final replay. ----

type c2cChildResult struct {
	OK           bool      `json:"ok"`
	Err          string    `json:"err,omitempty"`
	InfoProtocol int       `json:"info_protocol"`
	Features     []string  `json:"features"`
	Ready        string    `json:"ready"`
	AckAt        []float64 `json:"ack_at"`
	Sentences    []string  `json:"sentences"`
	Done         bool      `json:"done"`
}

func TestTranscriptionBridgeDualProcessReplay(t *testing.T) {
	x := newC2CHarness(t, c2cScriptConfig("c2creplay", "rp", "rp"))
	x.waitReady("rp")
	x.setTarget("rp/rp", "")
	token := x.grant("recording")

	resultPath := filepath.Join(t.TempDir(), "child-result.json")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmdCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, self)
	cmd.Env = append(os.Environ(),
		"PERSONA_TEST_PLUGIN=c2ctranscript",
		"C2C_MODE=replay",
		"C2C_RESULT="+resultPath,
		wireTranscribeEnvSocket+"="+x.path,
		wireTranscribeEnvToken+"="+token,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("client child failed: %v\nstderr: %s", err, stderr.String())
	}
	raw, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read child result: %v", err)
	}
	var res c2cChildResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("decode child result %s: %v", raw, err)
	}
	if !res.OK {
		t.Fatalf("child reported failure: %s", res.Err)
	}
	if res.InfoProtocol != wire.TranscriptionProtocol {
		t.Errorf("info protocol = %d", res.InfoProtocol)
	}
	if !containsString(res.Features, wire.TranscriptionReplay) {
		t.Errorf("info features = %v, want replay", res.Features)
	}
	if res.Ready != wire.TFReady {
		t.Errorf("first frame = %q, want ready", res.Ready)
	}
	wantAck := []float64{1, 2, 3}
	if !floatSliceEqual(res.AckAt, wantAck) {
		t.Errorf("binary batch acks = %v, want %v", res.AckAt, wantAck)
	}
	wantSentences := []string{"final-0", "final-1", "final-2"}
	if !stringSliceEqual(res.Sentences, wantSentences) {
		t.Errorf("final replay sentences = %v, want %v", res.Sentences, wantSentences)
	}
	if !res.Done {
		t.Error("did not receive the terminal done frame")
	}

	x.waitProcIdle("rp")
}

// serveC2CTranscriptForTest is the re-exec'd extension client process. It uses
// the REAL transcribeport package over the host-granted Unix socket.
func serveC2CTranscriptForTest() {
	resultPath := os.Getenv("C2C_RESULT")
	writeResult := func(r c2cChildResult) {
		if resultPath != "" {
			b, _ := json.MarshalIndent(r, "", "  ")
			_ = os.WriteFile(resultPath, b, 0o600)
		}
	}
	fail := func(err error) {
		writeResult(c2cChildResult{OK: false, Err: err.Error()})
		os.Exit(1)
	}
	cl, err := wireTranscribeFromEnv()
	if err != nil {
		fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	info, err := cl.Info(ctx)
	if err != nil {
		fail(fmt.Errorf("info: %w", err))
	}
	sess, err := cl.Dial(ctx)
	if err != nil {
		fail(fmt.Errorf("dial: %w", err))
	}
	defer sess.CloseNow()
	ready, err := sess.Read(ctx)
	if err != nil {
		fail(fmt.Errorf("ready: %w", err))
	}
	res := c2cChildResult{OK: true, InfoProtocol: info.Protocol, Features: info.Features, Ready: ready.Type}

	switch os.Getenv("C2C_MODE") {
	case "replay":
		if err := sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFStart, Mode: "replay", Language: "en"}); err != nil {
			fail(err)
		}
		// Three binary PCM batches of increasing size.
		for i := 0; i < 3; i++ {
			batch := bytes.Repeat([]byte{byte('A' + i)}, 128*(i+1))
			if err := sess.SendAudio(ctx, batch); err != nil {
				fail(err)
			}
		}
		if err := sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFSeek, At: wire.F(1.0)}); err != nil {
			fail(err)
		}
		if err := sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFFlush}); err != nil {
			fail(err)
		}
		if err := sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFReference, Text: wire.F("reference audio")}); err != nil {
			fail(err)
		}
		if err := sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFEnd}); err != nil {
			fail(err)
		}
		for {
			f, err := sess.Read(ctx)
			if err != nil {
				fail(fmt.Errorf("read replay: %w", err))
			}
			switch f.Type {
			case wire.TFAck:
				if f.At != nil {
					res.AckAt = append(res.AckAt, *f.At)
				}
			case wire.TFSentence:
				if f.Text != nil {
					res.Sentences = append(res.Sentences, *f.Text)
				}
			case wire.TFDone:
				res.Done = true
				writeResult(res)
				_ = sess.Close()
				return
			}
		}
	default:
		fail(fmt.Errorf("unknown C2C_MODE %q", os.Getenv("C2C_MODE")))
	}
}

// serveC2CReplayProviderForTest is a deterministic scripted transcription
// provider: ready, one ack per binary batch, then on end a full final replay.
func serveC2CReplayProviderForTest() {
	ln, err := net.Listen("unix", os.Getenv("PERSONA_PLUGIN_SOCKET"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cid := os.Getenv("C2C_CID")
	if cid == "" {
		cid = "rp"
	}
	writeFrame := func(c *websocket.Conn, ctx context.Context, f wire.TranscriptionFrame) {
		b, _ := json.Marshal(f)
		_ = c.Write(ctx, websocket.MessageText, b)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /transcription/{cid}/info", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("cid") != cid {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(wire.TranscriptionInfo{Protocol: wire.TranscriptionProtocol,
			Features: []string{wire.TranscriptionLive, wire.TranscriptionReplay, wire.TranscriptionInterim, wire.TranscriptionExactTimes}})
	})
	mux.HandleFunc("GET /transcription/{cid}/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("cid") != cid {
			http.NotFound(w, r)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		writeFrame(c, ctx, wire.TranscriptionFrame{Type: wire.TFReady,
			Features: []string{wire.TranscriptionLive, wire.TranscriptionReplay}})
		batches := 0
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				batches++
				at := float64(batches)
				writeFrame(c, ctx, wire.TranscriptionFrame{Type: wire.TFAck, At: &at})
				continue
			}
			var f wire.TranscriptionFrame
			if json.Unmarshal(data, &f) != nil {
				continue
			}
			if f.Type != wire.TFEnd {
				continue
			}
			for i := 0; i < 3; i++ {
				text := fmt.Sprintf("final-%d", i)
				start, end := float64(i), float64(i+1)
				writeFrame(c, ctx, wire.TranscriptionFrame{Type: wire.TFSentence, Text: &text, Start: &start, End: &end})
			}
			writeFrame(c, ctx, wire.TranscriptionFrame{Type: wire.TFDone, Sessions: 1})
			_ = c.Close(websocket.StatusNormalClosure, "")
			return
		}
	})
	_ = http.Serve(ln, mux)
}

// serveC2CCloseWatchProviderForTest holds its transcription WebSocket open
// until the host closes it, then signals once. /wait-closed blocks (event
// driven) until that happens, so an upgrade-failure regression can assert the
// upstream connection is torn down immediately without a fixed delay.
func serveC2CCloseWatchProviderForTest() {
	ln, err := net.Listen("unix", os.Getenv("PERSONA_PLUGIN_SOCKET"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cid := os.Getenv("C2C_CID")
	if cid == "" {
		cid = "cw"
	}
	var closeOnce sync.Once
	closed := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /transcription/{cid}/info", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("cid") != cid {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(wire.TranscriptionInfo{Protocol: wire.TranscriptionProtocol, Features: []string{wire.TranscriptionLive}})
	})
	mux.HandleFunc("GET /transcription/{cid}/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("cid") != cid {
			http.NotFound(w, r)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		// Hold the provider session until the bridge closes the upstream.
		_, _, _ = c.Read(r.Context())
		closeOnce.Do(func() { close(closed) })
	})
	mux.HandleFunc("GET /wait-closed", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-closed:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
			w.WriteHeader(http.StatusGatewayTimeout)
		}
	})
	_ = http.Serve(ln, mux)
}

// ---- Gate 3: cancel / ext exit / generation change all reclaim the stream. ----

func TestTranscriptionBridgeLifecycleReclaim(t *testing.T) {
	x := newC2CHarness(t, c2cEchoConfig("tx"))
	x.waitReady("tx")
	x.setTarget("tx/tx", "")

	open := func(token string) *wireTranscribeSession {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		sess, err := x.client(token).Dial(ctx)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		// The opening "seen" frame is emitted only after the bridge registered
		// and published the session, so it is the event-driven active-session
		// barrier; no production test hook is needed.
		if f, err := sess.Read(ctx); err != nil || f.Type != "seen" {
			t.Fatalf("opening frame = %+v, %v; want seen", f, err)
		}
		return sess
	}

	// (a) The client cancels the stream by closing it (the extension's cancel
	// path). Both the graceful close and a force close reclaim the job.
	tokA := x.grant("recording")
	sessA := open(tokA)
	if err := sessA.Close(); err != nil {
		t.Fatalf("graceful close: %v", err)
	}
	x.waitProcIdle("tx")

	tokA2 := x.grant("recording")
	sessA2 := open(tokA2)
	if err := sessA2.CloseNow(); err != nil {
		t.Fatalf("force close: %v", err)
	}
	c2cWaitReadError(t, sessA2)
	x.waitProcIdle("tx")

	// (b) The extension run exits: the host observer revokes the grant and the
	// residual in-flight stream is force-closed.
	tokB := x.grant("recording")
	sessB := open(tokB)
	x.h.opts.Runtime.RevokeRun("recording", 0)
	c2cWaitReadError(t, sessB)
	x.waitProcIdle("tx")
	if code := c2cUnixStatus(t, x.path, "Bearer "+tokB); code == http.StatusOK {
		t.Fatal("the exited run's token still authenticates")
	}

	// (c) A new generation replaces the run: the old grant and its stream die.
	tokC1 := x.grant("recording")
	sessC := open(tokC1)
	tokC2 := x.grant("recording") // rotates and revokes tokC1's grant
	c2cWaitReadError(t, sessC)
	x.waitProcIdle("tx")
	if code := c2cUnixStatus(t, x.path, "Bearer "+tokC1); code == http.StatusOK {
		t.Fatal("the previous generation's token still authenticates")
	}
	if code := c2cUnixStatus(t, x.path, "Bearer "+tokC2); code != http.StatusOK {
		t.Fatalf("the current generation's token was rejected: %d", code)
	}
}

// ---- Gate 4: provider switch / disable / install mismatch fail closed. ----

func TestTranscriptionBridgeTargetFailClosed(t *testing.T) {
	tx := c2cEchoConfig("tx")
	tx2 := c2cEchoConfig("tx2")
	off := c2cEchoConfig("txoff")
	off.Disabled = true
	x := newC2CHarness(t, tx, tx2, off)
	x.waitReady("tx")
	x.waitReady("tx2")

	res := x.res

	token := x.grant("recording")
	cl := x.client(token)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Switching the chosen provider is honored per request.
	res.set("tx/tx", "")
	info, err := cl.Info(ctx)
	if err != nil || info.Protocol != wire.TranscriptionProtocol {
		t.Fatalf("tx info: %+v %v", info, err)
	}
	sess, err := cl.Dial(ctx)
	if err != nil {
		t.Fatalf("tx dial: %v", err)
	}
	if f, err := sess.Read(ctx); err != nil || f.Type != "seen" {
		t.Fatalf("tx seen: %+v %v", f, err)
	}
	sess.CloseNow()

	res.set("tx2/tx2", "")
	info, err = cl.Info(ctx)
	if err != nil || info.Protocol != wire.TranscriptionProtocol {
		t.Fatalf("tx2 info: %+v %v", info, err)
	}
	sess2, err := cl.Dial(ctx)
	if err != nil {
		t.Fatalf("tx2 dial: %v", err)
	}
	if _, raw, err := sess2.ReadMessage(ctx); err != nil || !bytes.Contains(raw, []byte("/transcription/tx2/ws")) {
		t.Fatalf("tx2 seen path: %s %v", raw, err)
	}
	sess2.CloseNow()

	// Disabled provider: fail closed with 503 on info and handshake.
	res.set("txoff/txoff", "")
	if _, err := cl.Info(ctx); wireTranscribeStatusCode(err) != http.StatusServiceUnavailable {
		t.Errorf("disabled info status = %v, want 503", wireTranscribeStatusCode(err))
	}
	if _, err := cl.Dial(ctx); wireTranscribeStatusCode(err) != http.StatusServiceUnavailable {
		t.Errorf("disabled dial status = %v, want 503", wireTranscribeStatusCode(err))
	}

	// Install-pin mismatch: 409 before any upstream dial.
	correctPin := x.h.TranscriptionInstall("tx/tx")
	if correctPin == "" {
		t.Fatal("expected a stable install pin for tx/tx")
	}
	res.set("tx/tx", "a-different-install-identity")
	if _, err := cl.Info(ctx); wireTranscribeStatusCode(err) != http.StatusConflict {
		t.Errorf("mismatch info status = %v, want 409", wireTranscribeStatusCode(err))
	}
	if _, err := cl.Dial(ctx); wireTranscribeStatusCode(err) != http.StatusConflict {
		t.Errorf("mismatch dial status = %v, want 409", wireTranscribeStatusCode(err))
	}

	// Correct pin is accepted.
	res.set("tx/tx", correctPin)
	if _, err := cl.Info(ctx); err != nil {
		t.Errorf("correct pin info: %v", err)
	}

	// No target resolvable: 503.
	res.err = recordinghost.ErrBridgeTargetUnavailable
	if _, err := cl.Info(ctx); wireTranscribeStatusCode(err) != http.StatusServiceUnavailable {
		t.Errorf("unavailable info status = %v, want 503", wireTranscribeStatusCode(err))
	}
}

// ---- Gate 5: missing / wrong / old-generation tokens are rejected. ----

func TestTranscriptionBridgeTokenRejection(t *testing.T) {
	x := newC2CHarness(t, c2cEchoConfig("tx"))
	x.waitReady("tx")
	x.setTarget("tx/tx", "")

	// Missing and malformed bearer credentials on /info.
	if code := c2cUnixStatus(t, x.path, ""); code != http.StatusUnauthorized {
		t.Errorf("no header status = %d, want 401", code)
	}
	if code := c2cUnixStatus(t, x.path, "Bearer"); code != http.StatusUnauthorized {
		t.Errorf("bare Bearer status = %d, want 401", code)
	}
	if code := c2cUnixStatus(t, x.path, "Basic abc"); code != http.StatusUnauthorized {
		t.Errorf("non-bearer status = %d, want 401", code)
	}
	if code := c2cUnixStatus(t, x.path, "Bearer wrong-token"); code != http.StatusUnauthorized {
		t.Errorf("wrong token status = %d, want 401", code)
	}

	// Wrong token on the WebSocket handshake is a refused handshake, not an upgrade.
	bad := x.client("not-the-token")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := bad.Dial(ctx); wireTranscribeStatusCode(err) != http.StatusUnauthorized {
		t.Errorf("bad dial status = %v, want 401 (%v)", wireTranscribeStatusCode(err), err)
	}

	// Old generation token is rejected after rotation; current works.
	oldTok := x.grant("recording")
	newTok := x.grant("recording")
	if code := c2cUnixStatus(t, x.path, "Bearer "+oldTok); code != http.StatusUnauthorized {
		t.Errorf("old generation status = %d, want 401", code)
	}
	if code := c2cUnixStatus(t, x.path, "Bearer "+newTok); code != http.StatusOK {
		t.Errorf("current generation status = %d, want 200", code)
	}
}

// ---- Gate 6: a live job follows the owner's choice (the rules themselves: jobrelay). ----

func TestTranscriptionBridgeEndsJobsOfAnotherChoice(t *testing.T) {
	for name, next := range map[string]*c2cResolver{
		"another service": {ref: "tx2/tx2"},
		"none":            {ref: "tx/tx", err: errors.New("not installed as it was named")},
		"another install": {ref: "tx/tx", pin: "installed again"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newC2CHarness(t, c2cEchoConfig("tx"), c2cEchoConfig("tx2"))
			x.waitReady("tx")
			x.waitReady("tx2")
			choice := x.res
			choice.set("tx/tx", "")
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cl := x.client(x.grant("recording"))
			sess, err := cl.Dial(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_ = sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive})
			for _, want := range []string{"seen", wire.TFStart} { // the service has the job
				if f, err := sess.Read(ctx); err != nil || f.Type != want {
					t.Fatalf("frame %+v, %v; want %s", f, err, want)
				}
			}
			choice.mu.Lock()
			choice.ref, choice.pin, choice.err = next.ref, next.pin, next.err
			choice.mu.Unlock()
			x.h.TranscriptionChoiceChanged()
			if f, err := sess.Read(ctx); err != nil || f.Type != wire.TFEnd {
				t.Fatalf("the extension was told %+v, %v; want end", f, err)
			}
			_ = sess.CloseNow()
			again, err := cl.Dial(ctx)
			if name != "another service" {
				if err == nil {
					t.Fatal("a job was opened without a service chosen")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer again.CloseNow()
			if _, raw, err := again.ReadMessage(ctx); err != nil || !bytes.Contains(raw, []byte("/transcription/tx2/ws")) {
				t.Fatalf("the next job went to %s, %v", raw, err)
			}
		})
	}
}

// ---- Injection seam: StartEnv mints per-run tokens; Observe revokes on exit. ----

type c2cHostPorts struct {
	target func(context.Context) (string, string, error)
}

func (c c2cHostPorts) HostAudioStore() (any, error) { return nil, errors.New("unused") }
func (c c2cHostPorts) HostSessionPort() any         { return nil }
func (c c2cHostPorts) HostTranscriptionTarget(ctx context.Context) (string, string, error) {
	if c.target != nil {
		return c.target(ctx)
	}
	return "", "", nil
}

type txTestPorts struct{}

func (txTestPorts) HostAudioStore() (any, error) { return nil, errors.New("unused") }
func (txTestPorts) HostSessionPort() any         { return nil }
func (txTestPorts) HostTranscriptionTarget(context.Context) (string, string, error) {
	return "", "", nil
}

type txTestRelay struct{}

func (txTestRelay) TranscriptionInstall(string) string { return "" }
func (txTestRelay) TranscriptionInfo(context.Context, string) (extwire.TranscriptionInfo, error) {
	return extwire.TranscriptionInfo{}, nil
}
func (txTestRelay) TranscriptionDial(context.Context, string) (*websocket.Conn, func(), error) {
	return nil, nil, errors.New("not dialed in unit test")
}

func newTxTestService(t *testing.T, id string) (*recordinghost.Service, string) {
	t.Helper()
	dir := shortTempDir(t)
	svc := recordinghost.New(id, dir,
		recordinghost.WithRelay(txTestRelay{}),
		recordinghost.WithProvider(func() recordinghost.HostPorts { return txTestPorts{} }))
	svc.Start()
	t.Cleanup(svc.Close)
	return svc, filepath.Join(dir, "transcription-bridge.sock")
}

func TestTranscriptionBridgeBindInjectsGrant(t *testing.T) {
	svc, socket := newTxTestService(t, "recording")

	var spec host.Spec
	svc.BindRun("recording", &spec)
	if spec.StartEnv == nil {
		t.Fatal("recording spec has no StartEnv")
	}
	if spec.Observe == nil {
		t.Fatal("recording spec has no Observe")
	}
	env1 := spec.StartEnv()
	sock1, tok1 := c2cEnvValue(env1, wireTranscribeEnvSocket), c2cEnvValue(env1, wireTranscribeEnvToken)
	if sock1 == "" || tok1 == "" {
		t.Fatalf("first env missing grant: %v", env1)
	}
	if code := c2cUnixStatus(t, socket, "Bearer "+tok1); code != http.StatusOK {
		t.Fatalf("first injected token status = %d, want 200", code)
	}
	// Each start mints a fresh generation and rotates the previous one.
	env2 := spec.StartEnv()
	tok2 := c2cEnvValue(env2, wireTranscribeEnvToken)
	if tok2 == tok1 {
		t.Fatal("StartEnv reused the same token across runs")
	}
	if code := c2cUnixStatus(t, socket, "Bearer "+tok1); code != http.StatusUnauthorized {
		t.Fatalf("previous run token survived rotation: %d", code)
	}
	if code := c2cUnixStatus(t, socket, "Bearer "+tok2); code != http.StatusOK {
		t.Fatalf("new run token status = %d, want 200", code)
	}
	// Process exit revokes the current grant through the wrapped observer.
	spec.Observe.Run(host.RunExit, "stopped")
	if code := c2cUnixStatus(t, socket, "Bearer "+tok2); code != http.StatusUnauthorized {
		t.Fatalf("token survived RunExit: %d", code)
	}

	// A non-consumer extension is untouched.
	var other host.Spec
	svc.BindRun("other-extension", &other)
	if other.StartEnv != nil || other.Observe != nil {
		t.Fatal("non-allowlisted extension received bridge wiring")
	}
}

func TestTranscriptionBridgeConsumersFailClosed(t *testing.T) {
	svc, socket := newTxTestService(t, "recording")
	var spec host.Spec
	// A service whose id is "other" must not grant "recording".
	other, _ := newTxTestService(t, "other")
	other.BindRun("recording", &spec)
	if spec.StartEnv != nil || spec.Observe != nil {
		t.Fatal("bridge without allowed consumers granted a token")
	}
	_ = svc
	_ = socket
}

func c2cEnvValue(env []string, key string) string {
	prefix := key + "="
	for _, kv := range env {
		if len(kv) > len(prefix) && kv[:len(prefix)] == prefix {
			return kv[len(prefix):]
		}
	}
	return ""
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func floatSliceEqual(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- C2c.1 P2 regressions: revocation window, upgrade-failure upstream close, default pin. ----

// c2cWSPair returns a server-side and a client-side WebSocket over an in-process
// loopback server. The server conn is the one a handler owns; the client conn
// lets a test observe that the peer was closed.
func c2cWSPair(t *testing.T) (srv, cli *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		accepted <- c
		_, _, _ = c.Read(r.Context())
	}))
	t.Cleanup(s.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+s.Listener.Addr().String(), nil)
	if err != nil {
		t.Fatalf("dial websocket pair: %v", err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	select {
	case sc := <-accepted:
		t.Cleanup(func() { _ = sc.CloseNow() })
		return sc, c
	case <-ctx.Done():
		t.Fatal("websocket pair server did not accept")
		return nil, nil
	}
}

// c2cPlainStatus performs a plain (non-upgrade) GET on the bridge's Unix socket
// and returns its status code.
func c2cPlainStatus(t *testing.T, socket, auth, path string) int {
	t.Helper()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", socket)
	}}
	cl := &http.Client{Transport: tr}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://bridge"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	res, err := cl.Do(req)
	if err != nil {
		t.Fatalf("plain GET %s: %v", path, err)
	}
	defer res.Body.Close()
	return res.StatusCode
}

// TestTranscriptionBridgeUpgradeFailureClosesUpstream proves that when the
// client upgrade fails after the upstream job is dialed, the bridge closes the
// upstream connection immediately (not only releases dial accounting).
func TestTranscriptionBridgeUpgradeFailureClosesUpstream(t *testing.T) {
	x := newC2CHarness(t, c2cScriptConfig("c2cclosewatch", "cw", "cw"))
	x.waitReady("cw")
	x.setTarget("cw/cw", "")
	token := x.grant("recording")

	// A plain GET carries no WebSocket upgrade headers, so Accept fails after the
	// upstream provider session has been dialed. coder answers 426.
	if code := c2cPlainStatus(t, x.path, "Bearer "+token, "/transcription/ws"); code != http.StatusUpgradeRequired {
		t.Fatalf("plain /ws status = %d, want %d", code, http.StatusUpgradeRequired)
	}

	hp := x.h.extensions.get("cw")
	if hp == nil || hp.socket == "" {
		t.Fatal("close-watch provider socket unavailable")
	}
	// The provider's WS handler exits when the bridge closes the upstream. This
	// long-poll is signaled by that exit, so it is event-driven (no fixed wait).
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", hp.socket)
	}}
	cl := &http.Client{Transport: tr}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://plugin/wait-closed", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cl.Do(req)
	if err != nil {
		t.Fatalf("wait-closed: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("upstream provider still open after client-upgrade failure (wait-closed status %d)", res.StatusCode)
	}
	x.waitProcIdle("cw")
}

// TestTranscriptionBridgeSameIDReinstallStalePinRejected proves the install
// isolation the fail-closed default protects: a same-id external reinstall
// rotates the persisted installation identity, so the owner's pre-reinstall
// pin no longer matches the current install and the authoritative target path
// rejects it with 409 while the current pin is accepted.
func TestTranscriptionBridgeSameIDReinstallStalePinRejected(t *testing.T) {
	x := newC2CHarness(t, c2cEchoConfig("tx"))
	x.waitReady("tx")

	// A market-style external install identity includes the install timestamp.
	// Uninstall + reinstall of the same id/storage key at a later instant mints
	// a different pin (transcriptionInstallOf), which is the identity the owner
	// choice must be re-pinned to.
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	oldRecord := extension.Record{ID: "tx", Source: extension.SourceInstalled, InstalledAt: base}
	newRecord := extension.Record{ID: "tx", Source: extension.SourceInstalled, InstalledAt: base.Add(time.Hour)}
	oldPin := transcriptionInstallOf(oldRecord)
	newPin := transcriptionInstallOf(newRecord)
	if oldPin == "" || newPin == "" || oldPin == newPin {
		t.Fatalf("same-id reinstall must rotate the pin: old=%q new=%q", oldPin, newPin)
	}

	// The bridge's authoritative path compares the persisted pin against the
	// live install. A stale (pre-reinstall) pin mismatches; the current pin is
	// accepted. The harness tx extension is a hub.json test install, so its live
	// pin differs from both market pins; the mismatch branch is identical to a
	// reinstalled market install whose timestamp moved.
	livePin := x.h.TranscriptionInstall("tx/tx")
	if livePin == "" {
		t.Fatal("test setup: live tx pin empty")
	}
	// Over HTTP the stale persisted pin is a 409 before any upstream dial.
	x.res.set("tx/tx", oldPin)
	token := x.grant("recording")
	cl := x.client(token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := cl.Info(ctx); wireTranscribeStatusCode(err) != http.StatusConflict {
		t.Fatalf("stale reinstall pin info status = %v, want 409", wireTranscribeStatusCode(err))
	}

	// The authoritative target supplying the live pin is accepted.
	x.res.set("tx/tx", livePin)
	if _, err := cl.Info(ctx); err != nil {
		t.Fatalf("live pin info after re-pin: %v", err)
	}
}

func tokenFromEnv(env []string, key string) string {
	prefix := key + "="
	for _, e := range env {
		if len(e) > len(prefix) && e[:len(prefix)] == prefix {
			return e[len(prefix):]
		}
	}
	return ""
}

// stopTestID is a fictional extension id the runtime serves. The composition
// root injects the real recording id, but the lifecycle wiring is id-neutral;
// using a fictional id also proves no hardcoded id is required.
const stopTestID = "generation-stop-plugin"

// revokeRecorder records generation-scoped RevokeRun calls and leaves the rest
// to the real recording runtime.
type revokeRecorder struct {
	RuntimeSeams

	mu    sync.Mutex
	calls []revokeCall
}

type revokeCall struct {
	id         string
	generation uint64
}

func (r *revokeRecorder) RevokeRun(id string, generation uint64) {
	r.mu.Lock()
	r.calls = append(r.calls, revokeCall{id: id, generation: generation})
	r.mu.Unlock()
	r.RuntimeSeams.RevokeRun(id, generation)
}

func (r *revokeRecorder) callsSnapshot() []revokeCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]revokeCall, len(r.calls))
	copy(out, r.calls)
	return out
}

type stopHarness struct {
	h      *Manager
	svc    *recordinghost.Service
	socket string
}

func newStopGenerationHarness(t *testing.T) *stopHarness {
	t.Helper()
	h := newTestManager(t)
	h.store = newExtensionStore()
	res := &c2cResolver{}
	svc := recordinghost.New(stopTestID, h.cfg.dir,
		recordinghost.WithRelay(h),
		recordinghost.WithInstances(h), recordinghost.WithWriter(meetingbook.NewRecordingRuntime(true, meetingbook.WriterCandidate, nil)),
		recordinghost.WithProvider(func() recordinghost.HostPorts {
			return c2cHostPorts{target: res.resolve}
		}))
	h.opts.Runtime = svc
	if admission := svc.Start(); admission != nil {
		h.opts.AudioStreamAdmission = admission
	}
	t.Cleanup(svc.Close)
	startTestExtensions(t, h, c2cEchoConfig(stopTestID))

	hp := h.extensions.get(stopTestID)
	if hp == nil || hp.proc == nil {
		t.Fatal("test extension process missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := hp.proc.Wait(ctx); err != nil {
		t.Fatalf("test extension not ready: %v", err)
	}
	return &stopHarness{
		h:      h,
		svc:    svc,
		socket: filepath.Join(h.cfg.dir, "transcription-bridge.sock"),
	}
}

// grantToken mints a live bridge token through the production StartEnv path.
func (x *stopHarness) grantToken(t *testing.T) string {
	t.Helper()
	var spec host.Spec
	x.svc.BindRun(stopTestID, &spec)
	token := tokenFromEnv(spec.StartEnv(), wireTranscribeEnvToken)
	if token == "" {
		t.Fatal("no transcription token minted for the run")
	}
	return token
}

func (x *stopHarness) attachRecorder(t *testing.T) *revokeRecorder {
	t.Helper()
	hp := x.h.extensions.get(stopTestID)
	rec := &revokeRecorder{RuntimeSeams: x.svc}
	hp.seams = rec
	return rec
}

// TestStopPathsRevokeBoundGeneration proves every stop entry point (backup
// stop, package drain compare-and-stop, and hub shutdown) funnels through the
// generation-aware revoke and kills the live wire grant.
func TestStopPathsRevokeBoundGeneration(t *testing.T) {
	cases := []struct {
		name string
		stop func(x *stopHarness)
	}{
		{"upgrade backup calls hp.stop", func(x *stopHarness) {
			x.h.extensions.get(stopTestID).stop()
		}},
		{"package drain Stop", func(x *stopHarness) {
			hp := x.h.extensions.get(stopTestID)
			// Gen 0 is the unconditional stop accepted by the drain wrapper; a
			// live-generation drain uses StopIfGeneration and takes the same
			// stopGeneration body.
			if !(hubPackageWriter{hp: hp}).Stop(0) {
				t.Fatal("package writer Stop refused gen 0")
			}
		}},
		{"hub shutdown stopExtensions", func(x *stopHarness) {
			x.h.stopExtensions()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := newStopGenerationHarness(t)
			token := x.grantToken(t)
			rec := x.attachRecorder(t)

			tc.stop(x)

			calls := rec.callsSnapshot()
			if len(calls) != 1 || calls[0].id != stopTestID {
				t.Fatalf("revoke calls = %+v, want one for %q", calls, stopTestID)
			}
			if code := c2cUnixStatus(t, x.socket, "Bearer "+token); code != 401 {
				t.Fatalf("bridge grant status after stop = %d, want 401", code)
			}
		})
	}
}

// TestStaleGenerationStopDoesNotRevokeNewRun proves the compare-and-stop gate
// refuses a generation that is not the live one and never invokes the revoke
// that could erase a newer run's credential. Generation-scoped deletion of a
// stale credential is covered at the service level in recordinghost.
func TestStaleGenerationStopDoesNotRevokeNewRun(t *testing.T) {
	x := newStopGenerationHarness(t)
	token := x.grantToken(t)
	rec := x.attachRecorder(t)
	current := x.h.Instance(stopTestID).Program().Generation()

	hp := x.h.extensions.get(stopTestID)
	if ok := hp.stopGeneration(current + 1); ok {
		t.Fatal("stopGeneration accepted a non-live generation")
	}
	if calls := rec.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("stale compare-and-stop revoked: %+v", calls)
	}
	if code := c2cUnixStatus(t, x.socket, "Bearer "+token); code == 401 {
		t.Fatal("a stale generation stop revoked the live grant")
	}
}
