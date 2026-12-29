//go:build !windows

package planstarttest_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadonlyPlanModelAndEffortReplies(t *testing.T) {
	for _, assistant := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "assistant"}[assistant], func(t *testing.T) {
			const id, launcher = "locked-plan", "pi-review"
			state, _ := json.Marshal(map[string]any{"launcher": launcher, "runtime_assistant": assistant,
				"origin": "user", "origin_known": true, "dispatch_readonly": true, "enforce_readonly_runtime": "review-runtime", "app_mode": proto.ModePlan})
			h := newVisitorNodeHarness(t, "", map[string]json.RawMessage{id: state})
			caps := roCaps(true, true, true, true, true)
			caps["model"], caps["assistant"] = true, true
			rt := connectRORuntime(t, h, "review-runtime", "pi", "", caps, map[string]any{
				"name": launcher, "agent": "pi", "permission_modes": []string{proto.ModeDefault, proto.ModePlan, proto.ModeBypass}})
			rt.notifySession(id, proto.StatusIdle, map[string]any{"permission_mode": proto.ModePlan, "assistant": assistant, "launcher": launcher})
			waitROSessionOwnedBy(t, h, id, rt.id)
			rt.setModesPermMode(proto.ModePlan)
			for field, value := range map[string]string{"model": "example/alternate", "effort": "high"} {
				before := rt.callCount("session.modes")
				raw, err := h.call("session.modes", map[string]any{"session_id": id, field: value})
				if assistant && field == "model" {
					if err == nil || rt.callCount("session.modes") != before {
						t.Fatal("assistant model change bypassed the separate model picker")
					}
					continue
				}
				req := rt.lastMode()
				if err != nil || rt.callCount("session.modes") != before+1 || req[field] != value || req["permission_mode"] != "" ||
					req["enforce_readonly"] != true || (req["assistant"] == true) != assistant {
					t.Fatalf("%s: %v %s request=%v", field, err, raw, req)
				}
			}
			for _, mode := range []string{proto.ModeDefault, proto.ModeBypass, "unknown"} {
				rt.setModesPermMode(mode)
				before := rt.callCount("session.modes")
				raw, err := h.call("session.modes", map[string]any{"session_id": id, "effort": "low"})
				assertROCode(t, err, raw, proto.CodeModesUnsupported)
				if rt.callCount("session.modes") != before+1 {
					t.Fatalf("expected one effort update before rejecting %q", mode)
				}
			}
			for _, mode := range []string{proto.ModePlan, proto.ModeDefault, proto.ModeBypass, "unknown"} {
				before := rt.callCount("session.modes")
				_, err := h.call("session.modes", map[string]any{"session_id": id, "permission_mode": mode})
				if err == nil || rt.callCount("session.modes") != before {
					t.Fatalf("explicit %q reached the runtime", mode)
				}
			}
			if st := roState(t, h, id); st["app_mode"] != proto.ModePlan || st["dispatch_readonly"] != true || st["enforce_readonly_runtime"] != rt.id {
				t.Fatalf("the plan binding changed: %v", st)
			}
		})
	}
}

// The name is configurable. Pi advertises plan on the selected launcher and
// rejects an explicit default mode on both start and subsequent turns.
func TestEnforcedReadonlyPlanLauncher(t *testing.T) {
	const launcher = "pi-review"
	connect := func(t *testing.T, enforce, readonly bool) (*visitorNodeHarness, *roRuntime) {
		h := newVisitorNodeHarness(t, "", nil)
		rt := connectRORuntime(t, h, "review-runtime", "pi", "", roCaps(true, true, true, enforce, readonly),
			map[string]any{"name": launcher, "agent": "pi", "permission_modes": []string{proto.ModeDefault, proto.ModePlan, proto.ModeBypass}})
		return h, rt
	}
	t.Run("start resume and follow-up", func(t *testing.T) {
		h, rt := connect(t, true, true)
		rt.setStartPermMode(proto.ModePlan)
		const sid = "plan-locked"
		started, raw, err := roStart(t, h, launcher, sid, map[string]any{"prompt": "Inspect", "client_msg_id": "first"})
		req := rt.lastStart()
		if req["permission_mode"] != proto.ModePlan || req["enforce_readonly"] != true || req["session_id"] != sid ||
			req["launcher"] != launcher || req["prompt"] != "Inspect" || req["client_msg_id"] != "first" || rt.callCount("session.start") != 1 {
			t.Fatalf("start request: %v", req)
		}
		if err != nil || started.SessionID != sid || started.PermissionMode != proto.ModePlan {
			t.Fatalf("start: %v %s", err, raw)
		}
		if st := waitROState(t, h, sid, "enforce_readonly_runtime"); st["enforce_readonly_runtime"] != rt.id || st["dispatch_readonly"] != true {
			t.Fatalf("missing enforced binding: %v", st)
		}
		rt.notifySession(sid, proto.StatusIdle, nil)
		waitROSessionOwnedBy(t, h, sid, rt.id)
		rt.setStartReturnID(sid)
		raw, err = h.call("session.start", map[string]any{"resume_session_id": sid, "cwd": h.cwd, "launcher": launcher})
		req = rt.lastStart()
		if err != nil || req["resume"] != sid || req["permission_mode"] != proto.ModePlan || req["enforce_readonly"] != true || rt.callCount("session.start") != 2 {
			t.Fatalf("resume: %v %s request=%v", err, raw, req)
		}
		raw, err = h.call("session.send", map[string]any{"session_id": sid, "text": "Continue", "client_msg_id": "second"})
		if send := rt.lastSend(); err != nil || send["mode"] != proto.ModePlan || send["enforce_readonly"] != true || send["session_id"] != sid {
			t.Fatalf("follow-up: %v %s request=%v", err, raw, send)
		}
		// The hub forwards session.send_once as session.send with the original
		// client message ID and the active segment's explicit permission mode.
		const continuationID = "turn-resume:read-only"
		continuation := map[string]any{"session_id": sid, "text": "Resume", "client_msg_id": continuationID,
			"permission_mode": started.PermissionMode, "launcher": launcher}
		for range 2 {
			if raw, err := h.call("session.send", continuation); err != nil {
				t.Fatalf("resume with active mode: %v %s", err, raw)
			}
		}
		if send := rt.lastSend(); send["mode"] != proto.ModePlan || send["enforce_readonly"] != true ||
			send["client_msg_id"] != continuationID || rt.callCount("session.send") != 2 {
			t.Fatalf("expected one enforced continuation: %v", rt.sendPayloads())
		}
		for _, mode := range []string{proto.ModeDefault, proto.ModeBypass, "auto", "unknown"} {
			raw, err := h.call("session.send", map[string]any{"session_id": sid, "text": "Change",
				"client_msg_id": "blocked-" + mode, "permission_mode": mode})
			assertROCode(t, err, raw, proto.CodeModesUnsupported)
		}
		raw, err = h.call("session.modes", map[string]any{"session_id": sid, "permission_mode": proto.ModePlan})
		assertROCode(t, err, raw, proto.CodeModesUnsupported)
		if rt.callCount("session.send") != 2 || rt.callCount("session.modes") != 0 {
			t.Fatal("a permission change reached the runtime")
		}
	})
	for _, mode := range []string{proto.ModeDefault, proto.ModeBypass, "unknown"} {
		t.Run("reject reply "+mode, func(t *testing.T) {
			h, rt := connect(t, true, true)
			rt.setStartPermMode(mode)
			_, raw, err := roStart(t, h, launcher, "bad-reply", nil)
			assertROUnsupported(t, err, raw)
			if rt.callCount("session.start") != 1 {
				t.Fatal("unexpected fallback or missing start")
			}
		})
	}
	t.Run("missing capability", func(t *testing.T) {
		for _, enforce := range []bool{true, false} {
			h, rt := connect(t, enforce, !enforce)
			_, raw, err := roStart(t, h, launcher, "no-cap", nil)
			assertROUnsupported(t, err, raw)
			if rt.callCount("session.start") != 0 {
				t.Fatal("unsupported start reached the runtime")
			}
		}
	})
	t.Run("ordinary writable", func(t *testing.T) {
		h, rt := connect(t, true, true)
		rt.setStartPermMode(proto.ModeDefault)
		_, raw, err := roStart(t, h, launcher, "writable", map[string]any{"permission_mode": proto.ModeDefault, "enforce_readonly": false})
		if req := rt.lastStart(); err != nil || req["permission_mode"] != proto.ModeDefault || req["enforce_readonly"] != nil {
			t.Fatalf("writable: %v %s request=%v", err, raw, req)
		}
	})
}
