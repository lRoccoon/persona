package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestMeetingAudioPathBlocked(t *testing.T) {
	for path, want := range map[string]bool{
		"/meeting-audio/lark/ws":       true,
		"/MEETING-AUDIO/lark/ws":       true,
		"//meeting-audio/lark/ws":      true,
		"/a/../meeting-audio/lark/ws":  true,
		"/meeting-audio":               true,
		"/meeting-audio-other/lark/ws": false,
		"/health":                      false,
		"/api/v1/status":               false,
		"/transcription/gpt-live/ws":   false,
		"/sub/meeting-audio/lark/ws":   false,
	} {
		if got := meetingAudioPath(path); got != want {
			t.Errorf("meetingAudioPath(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestMeetingAudioDialRequiresGrantAndStreams(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "ext.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path != "/meeting-audio/lark/ws" {
			http.NotFound(w, r)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		_, raw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var req extwire.MeetingAudioFrame
		if err := json.Unmarshal(raw, &req); err != nil || req.Type != extwire.MAFStart || req.Kind != "lark" {
			return
		}
		ready, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFReady, Protocol: extwire.MeetingAudioProtocol})
		_ = c.Write(ctx, websocket.MessageText, ready)
		_ = c.Write(ctx, websocket.MessageBinary, []byte{1, 2, 3, 4})
		_, raw, err = c.Read(ctx)
		if err == nil {
			var stop extwire.MeetingAudioFrame
			if json.Unmarshal(raw, &stop) == nil && stop.Type == extwire.MAFStop {
				done, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFDone})
				_ = c.Write(ctx, websocket.MessageText, done)
			}
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	manifestRaw := []byte(`{
		"manifest_version": 1,
		"id": "audio-ext",
		"name": "Audio Extension",
		"version": "0.1.0",
		"engines": {"plugin_protocol": 1},
		"runtime": {"command": "bin/audio", "http": true},
		"activation_events": ["on_http"],
		"contributes": {"meeting_audio": [{"id": "lark", "name": "Lark Audio", "kinds": ["lark"]}]},
		"permissions": {"meeting_audio": true}
	}`)
	m, err := extension.Parse(manifestRaw)
	if err != nil {
		t.Fatalf("Parse manifest: %v", err)
	}

	reg := extension.NewRegistry(dir, nil, nil, 0)
	if err := reg.AddBuiltin(m, "", true); err != nil {
		t.Fatalf("AddBuiltin: %v", err)
	}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	proc := host.Start(t.Context(), host.Spec{ID: "audio-ext", HTTP: true, Socket: sock, Attached: true, Startup: true})
	t.Cleanup(func() { proc.Stop() })
	if err := proc.Wait(t.Context()); err != nil {
		t.Fatalf("proc.Wait: %v", err)
	}

	mgr := &Manager{
		extensions: &extensions{
			reg:  reg,
			byID: map[string]*hubExtension{"audio-ext": {id: "audio-ext", proc: proc, client: client}},
		},
	}

	if !mgr.HasMeetingAudio("lark") {
		t.Fatal("HasMeetingAudio(lark) = false, want true")
	}
	if mgr.HasMeetingAudio("other") {
		t.Fatal("HasMeetingAudio(other) = true, want false")
	}
	if _, _, err := mgr.MeetingAudioDial(t.Context(), "other"); !errors.Is(err, ErrNoMeetingAudio) {
		t.Fatalf("MeetingAudioDial(other) err = %v, want ErrNoMeetingAudio", err)
	}

	// Dial through larkMeetingHost adapter to test both MeetingAudioDial and wsMeetingAudioConn.
	lh := larkMeetingHost{h: mgr}
	if !lh.HasMeetingAudio("lark") {
		t.Fatal("larkMeetingHost.HasMeetingAudio(lark) = false")
	}
	conn, err := lh.DialMeetingAudio(t.Context(), "lark")
	if err != nil {
		t.Fatalf("DialMeetingAudio: %v", err)
	}
	defer conn.Close()

	startMsg, _ := json.Marshal(extwire.MeetingAudioFrame{
		Type:       extwire.MAFStart,
		Protocol:   extwire.MeetingAudioProtocol,
		Kind:       "lark",
		MeetingID:  "m-1",
		SampleRate: 16000,
	})
	if err := conn.WriteText(t.Context(), startMsg); err != nil {
		t.Fatalf("WriteText start: %v", err)
	}
	isBin, data, err := conn.Read(t.Context())
	if err != nil || isBin {
		t.Fatalf("Read ready: isBin=%v err=%v", isBin, err)
	}
	var ready extwire.MeetingAudioFrame
	if err := json.Unmarshal(data, &ready); err != nil || ready.Type != extwire.MAFReady {
		t.Fatalf("ready frame = %s err=%v", string(data), err)
	}
	isBin, pcm, err := conn.Read(t.Context())
	if err != nil || !isBin || len(pcm) != 4 {
		t.Fatalf("Read pcm: isBin=%v len=%d err=%v", isBin, len(pcm), err)
	}
	stopMsg, _ := json.Marshal(extwire.MeetingAudioFrame{Type: extwire.MAFStop})
	if err := conn.WriteText(t.Context(), stopMsg); err != nil {
		t.Fatalf("WriteText stop: %v", err)
	}
	isBin, data, err = conn.Read(t.Context())
	if err != nil || isBin {
		t.Fatalf("Read done: isBin=%v err=%v", isBin, err)
	}
	var doneFrame extwire.MeetingAudioFrame
	if err := json.Unmarshal(data, &doneFrame); err != nil || doneFrame.Type != extwire.MAFDone {
		t.Fatalf("done frame = %s err=%v", string(data), err)
	}

	// Revoking Granted.MeetingAudio blocks discovery and dialing.
	ext := reg.Get("audio-ext")
	ext.Record.Granted.MeetingAudio = false
	if mgr.HasMeetingAudio("lark") {
		t.Fatal("HasMeetingAudio must be false without Granted.MeetingAudio")
	}
	if _, _, err := mgr.MeetingAudioDial(t.Context(), "lark"); !errors.Is(err, ErrNoMeetingAudio) {
		t.Fatalf("MeetingAudioDial without grant = %v, want ErrNoMeetingAudio", err)
	}
}
