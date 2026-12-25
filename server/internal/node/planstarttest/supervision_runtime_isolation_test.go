//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRuntimeSupervisionTempModel(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	cwd := filepath.Join(h.dir, "assistant")
	const id = "agy-11111111-2222-4333-8444-555555555555"

	type capturedSend struct {
		Model          string `json:"model"`
		Effort         string `json:"effort"`
		TemporaryModel bool   `json:"temporary_model"`
	}
	sends := make(chan capturedSend, 4)
	conn, err := net.DialTimeout("unix", filepath.Join(h.sockDir, "r.sock"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	peer := rpc.New("mock-rt", conn)
	peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "session.start":
			return map[string]any{"session": proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusIdle}}, nil
		case "session.send":
			var s capturedSend
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Errorf("unmarshal session.send: %v", err)
			}
			sends <- s
		}
		return map[string]bool{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = peer.Serve(ctx, conn) }()
	hello := map[string]any{
		"runtime": "mock-rt", "agent": "mock-rt", "name": "Mock RT", "version": "1.0.0", "protocol": 1,
		"launcher":  "mock-rt",
		"launchers": []map[string]any{{"name": "mock-rt", "agent": "mock-rt", "assistant": true}},
		"caps":      map[string]bool{"assistant": true, "send": true, "start": true, "supervision_policy": true},
	}
	if err := peer.Call(ctx, "runtime.hello", hello, nil); err != nil {
		t.Fatal(err)
	}

	// 1. Start and send an ordinary turn with owner effort "low".
	if _, err := h.call("assistant.send", map[string]any{
		"launcher": "mock-rt", "cwd": cwd, "text": "hello", "model": "owner-model", "effort": "low",
	}); err != nil {
		t.Fatalf("owner send: %v", err)
	}
	first := <-sends
	if first.TemporaryModel || first.Model != "owner-model" || first.Effort != "low" {
		t.Fatalf("ordinary turn: %+v", first)
	}

	// 2. Deliver a supervision turn with a dedicated model and different effort.
	if _, err := h.call("assistant.send", map[string]any{
		"session_id": id, "launcher": "mock-rt", "cwd": cwd, "text": "supervise check",
		"model": "supervision-model", "effort": "high",
		"message_source": map[string]any{"kind": proto.SourceSupervision},
	}); err != nil {
		t.Fatalf("supervision send: %v", err)
	}
	sup := <-sends
	if !sup.TemporaryModel || sup.Model != "supervision-model" || sup.Effort != "high" {
		t.Fatalf("supervision turn must set temporary_model=true: %+v", sup)
	}

	// 3. Verify persisted node state kept the owner's launcher and effort ("low"), never "high".
	var persisted struct {
		Launcher  string `json:"launcher"`
		AppEffort string `json:"app_effort"`
	}
	if err := json.Unmarshal(h.state(id), &persisted); err != nil {
		t.Fatalf("unmarshal state: %v (%s)", err, string(h.state(id)))
	}
	if persisted.Launcher != "mock-rt" || persisted.AppEffort != "low" {
		t.Fatalf("supervision mutated persisted runtime state: %+v", persisted)
	}
}

func TestNativeClaudeSupervisionPreservesEffortAndFollowsSetting(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	cwd := filepath.Join(h.dir, "assistant")

	// 1. Start a native Claude conversation with follows_setting=true and owner effort="high".
	rawStart, err := h.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": cwd, "text": "hello owner",
		"model": "claude-opus-4-6", "effort": "high", "follows_setting": true,
	})
	if err != nil {
		t.Fatalf("owner send: %v", err)
	}
	var started struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(rawStart, &started); err != nil || started.SessionID == "" {
		t.Fatalf("unmarshal start session_id: %v (%s)", err, string(rawStart))
	}
	id := started.SessionID

	// Wait for the fake streaming claude turn to settle so the next send can live-switch.
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for time.Now().Before(deadline) {
		rawList, err := h.call("sessions.list", nil)
		if err == nil {
			var list struct {
				Sessions []proto.Session `json:"sessions"`
			}
			if json.Unmarshal(rawList, &list) == nil {
				idle := false
				for _, s := range list.Sessions {
					if s.SessionID == id && s.Status != proto.StatusWorking {
						idle = true
					}
				}
				if idle {
					break
				}
			}
		}
		<-tick.C
	}

	// 2. Deliver a supervision turn with a different model, effort="low", and follows_setting=false.
	// This triggers L0 liveSwitch + syncAssistantModes -> apply_flag_settings -> recordAssistantMode.
	if _, err := h.call("assistant.send", map[string]any{
		"session_id": id, "launcher": "claude", "cwd": cwd, "text": "supervise check",
		"model": "claude-sonnet-4-6", "effort": "low", "follows_setting": false,
		"message_source": map[string]any{"kind": proto.SourceSupervision},
	}); err != nil {
		t.Fatalf("supervision send: %v", err)
	}

	// 3. Verify persisted state kept owner model, effort ("high"), AppEffort ("high"), and FollowsSetting (true).
	var persisted struct {
		Launcher       string `json:"launcher"`
		Model          string `json:"model"`
		ModelEffort    string `json:"model_effort"`
		AppEffort      string `json:"app_effort"`
		FollowsSetting bool   `json:"follows_setting"`
	}
	if err := json.Unmarshal(h.state(id), &persisted); err != nil {
		t.Fatalf("unmarshal persisted state: %v (%s)", err, string(h.state(id)))
	}
	if persisted.Model != "claude-opus-4-6" || persisted.ModelEffort != "high" || persisted.AppEffort != "high" || !persisted.FollowsSetting {
		t.Fatalf("native Claude supervision turn leaked into persisted state: %+v", persisted)
	}
}
