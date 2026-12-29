//go:build !persona_without_recording && !persona_without_openai_speech && !persona_without_task_workspace && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// the meeting of the tests on a recordingHub
const hubMeeting = "77777777-7777-4777-8777-777777777777"

// recordingHub is a manager with the assistant's bridges, the recording extension and the OpenAI-compatible speech
// extension as processes of their own, and a speech server that hears the same words in whatever it is given.
type recordingHub struct {
	t   *testing.T
	kb  string
	srv *httptest.Server
	ext *extmgr.Manager

	mu     sync.Mutex
	asked  int              // the requests the speech server got
	speech http.HandlerFunc // what answers them, instead of the words
}

func newRecordingHub(t *testing.T) *recordingHub {
	t.Helper()
	dir, err := os.MkdirTemp("", "rec-") // the extensions' sockets need a short path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := &recordingHub{t: t, kb: filepath.Join(dir, "kb")}
	stt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method != http.MethodPost { // a Persona on this machine looks at what listens on its ports
			http.NotFound(w, r)
			return
		}
		h.mu.Lock()
		h.asked++
		speech := h.speech
		h.mu.Unlock()
		if speech != nil {
			speech(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"task":"transcribe","language":"en","duration":2,"text":"the last words","segments":[{"id":0,"start":0,"end":2,"text":"the last words"}]}`)
	}))
	t.Cleanup(stt.Close)

	var over atomic.Bool // a timer of the assistant may still log then
	t.Cleanup(func() { over.Store(true) })
	logf := func(format string, args ...any) {
		if !over.Load() {
			t.Logf(format, args...)
		}
	}
	store := &platformtest.MemStore{}
	if err := store.PutSetting(t.Context(), settings.ProfileKey, assistant.Settings{MachineID: "m1", Main: "main"}); err != nil {
		t.Fatal(err)
	}
	computer := &roomComputer{sent: make(chan map[string]any, 64)}
	svc := assistant.New(assistant.Options{Hub: computer, Store: func() assistant.Store { return store },
		KB: &knowledge.Options{Dir: h.kb}, Modules: []modapi.Module{}, Logf: logf})
	var off []string
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.Module != "recording" && program.Module != "openai-speech" {
			off = append(off, program.Module)
		}
	}
	opts := extmgr.Options{
		Dir: filepath.Join(dir, "m"), Config: &extmgr.Config{Listen: ":18660", Token: "test"}, Modules: moduleswitch.Off(off...),
		Lang: func() i18n.Lang { return i18n.En }, Logf: logf,
		RecordingBridge:  svc.RecordingBridge,
		RecordingCapture: func() any { return svc.RecordingCapture() },
	}
	var manager *extmgr.Manager
	managerhost.AttachRecording(&opts, svc.RecordingRuntime(), func() *extmgr.Manager { return manager })
	manager = extmgr.New(opts)
	svc.SetExtensions(manager)
	h.ext = manager
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = assistant.NewBusHub(assistant.BusOptions{}).Serve(ctx, svc)
	})
	select {
	case <-manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/assistant" {
			svc.ServeHTTP(w, r)
			return
		}
		r.Header.Set(extwire.HeaderRole, "full")
		manager.ServeHTTP(w, r)
	}))
	t.Cleanup(h.srv.Close)

	h.ok("PUT", "/api/v1/extensions/openai-speech/-/enabled", `{"enabled":true}`)
	h.ok("PUT", "/api/v1/extensions/openai-speech/-/config", fmt.Sprintf(`{"config":{"stt_url":%q,"stt_model":"whisper-1","read_answers":false}}`, stt.URL+"/v1"))
	var named time.Time
	h.eventually("the speech extension, chosen and ready", func() bool { // a meeting's first upload settles who transcribes it
		if time.Since(named) > time.Second { // asked again, as the assistant's loop does, which does not run here
			named = time.Now()
			h.ok("PUT", "/api/v1/assistant", `{"meeting_transcription_extension":"openai-speech/openai"}`)
		}
		_, now := h.call("GET", "/api/v1/assistant", "")
		return now["meeting_transcription_ready"] == true
	})
	return h
}

func (h *recordingHub) call(method, path, body string) (int, map[string]any) {
	h.t.Helper()
	req, err := http.NewRequestWithContext(h.t.Context(), method, h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func (h *recordingHub) ok(method, path, body string) map[string]any {
	h.t.Helper()
	status, out := h.call(method, path, body)
	if status != http.StatusOK {
		h.t.Fatalf("%s %s: %d %v", method, path, status, out)
	}
	return out
}

func (h *recordingHub) eventually(what string, ok func() bool) {
	h.t.Helper()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.After(30 * time.Second); !ok(); {
		select {
		case <-tick.C:
		case <-deadline:
			h.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// recordingReady says whether the current run of the extension is activated: it is asked for a recording it lacks.
func (h *recordingHub) recordingReady() bool {
	status, _ := h.call("GET", "/api/v1/recordings/"+hubMeeting+"/live?parts=lines&from=0", "")
	return status == http.StatusNotFound
}

// speaking is a meeting whose recorder has sent two seconds of speech without a pause: the speech extension holds them
// and has said nothing yet.
func (h *recordingHub) speaking() *websocket.Conn {
	h.t.Helper()
	upload := fmt.Sprintf(`{"revision":1,"started_at":%q,"duration":1,"language":"en-US","device":"phone","title":"Hub","bookmarks":[],
		"segments":[],"complete":false,"kind":"meeting","room":{"attendance":"off"},"private":false,"transcription":"hub",
		"timeline":{"roles":[],"speaking":[]}}`, time.Now().UTC().Format(time.RFC3339))
	if out := h.ok("PUT", "/api/v1/recordings/"+hubMeeting, upload); out["transcription"] != "hub" {
		h.t.Fatalf("the upload was answered %v, want the hub to transcribe", out)
	}
	c, _, err := websocket.Dial(h.t.Context(), strings.Replace(h.srv.URL, "http", "ws", 1)+"/api/v1/recordings/"+hubMeeting+"/audio", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = c.CloseNow() })
	h.sendText(c, `{"type":"start","at":0,"timeline":{"roles":[{"at":0,"attendance":"listener"}],"speaking":[]}}`)
	h.frame(c, "ready")
	pcm := make([]byte, 2*2*16000)
	for i := range len(pcm) / 2 {
		v := int16(9000 * math.Sin(float64(i)*2*math.Pi*220/16000))
		pcm[2*i], pcm[2*i+1] = byte(v), byte(uint16(v)>>8)
	}
	if err := c.Write(h.t.Context(), websocket.MessageBinary, pcm[:len(pcm)/2]); err != nil {
		h.t.Fatal(err)
	}
	if err := c.Write(h.t.Context(), websocket.MessageBinary, pcm[len(pcm)/2:]); err != nil {
		h.t.Fatal(err)
	}
	for h.frame(c, "ack")["at"] != 2.0 {
	}
	return c
}

func (h *recordingHub) sendText(c *websocket.Conn, text string) {
	h.t.Helper()
	if err := c.Write(h.t.Context(), websocket.MessageText, []byte(text)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *recordingHub) frame(c *websocket.Conn, typ string) map[string]any {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.t.Context(), 15*time.Second)
	defer cancel()
	for {
		_, raw, err := c.Read(ctx)
		if err != nil {
			h.t.Fatalf("waiting for %s: %v", typ, err)
		}
		var f map[string]any
		if json.Unmarshal(raw, &f) == nil && f["type"] == typ {
			return f
		}
	}
}

func (h *recordingHub) liveText() string {
	raw, _ := os.ReadFile(filepath.Join(h.kb, kb.KindRecording, hubMeeting, "live.json"))
	var live struct {
		Segments []struct{ Text string }
	}
	_ = json.Unmarshal(raw, &live)
	var out []string
	for _, sg := range live.Segments {
		out = append(out, sg.Text)
	}
	return strings.Join(out, "|")
}
