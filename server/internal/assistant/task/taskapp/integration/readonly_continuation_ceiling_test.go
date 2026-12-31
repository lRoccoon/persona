package integration_test

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// planContinuation plans work that goes on with todoID, on the Agent that by names, and returns the receipt.
func (e *readonlyModeEnv) planContinuation(t *testing.T, todoID string, by map[string]any) (string, error) {
	t.Helper()
	task := map[string]any{"title": "Audit the rest", "goal": "Audit the rest of the build", "role": "worker", "cwd": "/code/app", "workspace": "none",
		"why": "box has the repository", "prompt": "Inspect the rest of the repository.", "done_when": []string{"Audit summary reported"},
		"readonly": true, "continues": todoID, "continues_why": "Go on with the audit"}
	maps.Copy(task, by)
	return runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{task}})
}

// assign gives the task a computer, as automatic placement does, and returns the answer.
func (e *readonlyModeEnv) assign(t *testing.T, todoID, machine string) (int, string) {
	t.Helper()
	code, body := resumeHTTPJSON(t, e.svc, http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign", map[string]any{"machine": machine, "version": 1})
	return code, string(body)
}

// continueFromCard plans the continuation on box, where it waits for its owner, and starts it with edit.
func (e *readonlyModeEnv) continueFromCard(t *testing.T, todoID string, by, edit map[string]any) {
	t.Helper()
	// Under full access the task would not wait.
	requireCleanupHTTP(t, e.svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]string{"default_permission_mode": "acceptEdits"})
	task := map[string]any{"machine": "box", "machine_policy": "flexible", "owner_step": "outward"}
	maps.Copy(task, by)
	out, err := e.planContinuation(t, todoID, task)
	planID := cleanupPlanID.FindString(out)
	if err != nil || planID == "" || e.hub.cleanupStarts() != 1 {
		t.Fatalf("the plan does not wait for its owner: %d starts, %v (%s)", e.hub.cleanupStarts(), err, out)
	}
	if e.hub.failing != "" {
		requireCleanupHTTP(t, e.svc, http.MethodPost, "/api/v1/launchers/health/check?machine="+e.hub.failing, nil)
	}
	requireCleanupHTTP(t, e.svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/start", map[string]any{"tasks": []map[string]any{edit}})
}

// continueOnBox runs a read-only task on the Agent that first names, which ends in mode, and goes on with it on the one that
// then names. task_plan names no computer, and placement picks box, where the first Agent ran. between runs before that.
func (e *readonlyModeEnv) continueOnBox(t *testing.T, mode string, first, then map[string]any, between func()) map[string]any {
	t.Helper()
	todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", "", first)
	e.stop(sid, "")
	e.edit(sid, func(c *proto.Session) { c.PermissionMode = mode })
	between()
	if out, err := e.planContinuation(t, todoID, then); err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	if code, body := e.assign(t, todoID, "box"); code != http.StatusOK {
		t.Fatalf("assign: %d %s", code, body)
	}
	return e.next(t, "box")
}

// next waits for the next Agent, which has to run on the computer named, and returns its start.
func (e *readonlyModeEnv) next(t *testing.T, on string) map[string]any {
	t.Helper()
	waitWorkspaceCond(t, "the next Agent to start", func() bool { return e.hub.cleanupStarts() == 2 || e.store.failed.Load() != nil })
	if why := e.store.failed.Load(); why != nil {
		t.Fatalf("the next Agent did not start: %s", *why)
	}
	h := e.hub.resumeFakeHub
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := len(h.sessions[on]); n != 2 { // each has one before: the first Agent on box, the conversation on server
		t.Fatalf("%s has %d sessions, want the next Agent there too", on, n)
	}
	return e.start(1)
}

// On instructions alone, a read-only task that goes on from an Agent in plan stays in plan, also when only the start
// learns that another computer, launcher or role takes over: task_plan named no computer, the owner changed the card, or
// the computer it named cannot start the launcher by then. It is neither refused as an escalation nor started in a wider
// mode than the Agent before it had (#51796).
func TestReadonlyContinuationStaysInItsPredecessorsPlan(t *testing.T) {
	for _, tc := range []struct{ name, from, to, on, afterBypass string }{
		{name: "no computer named", from: "claude", to: "codex", on: "box", afterBypass: proto.ModeDefault},
		{name: "no computer named", from: "codex", to: "claude", on: "box", afterBypass: proto.ModeBypass},
		{name: "no computer named", from: "@claude-a", to: "@claude-b", on: "box", afterBypass: proto.ModeBypass},
		{name: "no computer named", from: "claude", to: "claude", on: "server", afterBypass: proto.ModeBypass},
		{name: "no computer named", from: "codex", to: "codex", on: "server", afterBypass: proto.ModeDefault},
		{name: "no computer named", from: "codex", to: "claude", on: "server", afterBypass: proto.ModeBypass},
		{name: "changed on the card", from: "claude", to: "codex", on: "box", afterBypass: proto.ModeDefault},
		{name: "changed on the card", from: "codex", to: "claude", on: "box", afterBypass: proto.ModeDefault},
		{name: "moved at its start", from: "claude", to: "claude", on: "server", afterBypass: proto.ModeDefault},
		{name: "moved at its start", from: "codex", to: "codex", on: "server", afterBypass: proto.ModeDefault},
	} {
		for mode, want := range map[string]string{proto.ModePlan: proto.ModePlan, proto.ModeDefault: proto.ModeDefault, proto.ModeBypass: tc.afterBypass} {
			t.Run(strings.Join([]string{tc.name, tc.from + " to " + tc.to + " on " + tc.on, "after " + mode}, "/"), func(t *testing.T) {
				t.Parallel()
				e, pick := newReadonlyModeEnv(t, "prompt"), "launcher"
				if strings.HasPrefix(tc.from, "@") {
					pick = "tier"
					e.setRoles(t, map[string]assistantwire.ModelTier{
						"claude-a": {Launcher: "claude", Model: "opus"}, "claude-b": {Launcher: "claude", Model: "sonnet"},
					})
				}
				todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", "", map[string]any{pick: tc.from})
				e.stop(sid, "")
				e.edit(sid, func(c *proto.Session) { c.PermissionMode = mode })

				if tc.name == "no computer named" {
					if out, err := e.planContinuation(t, todoID, map[string]any{pick: tc.to}); err != nil {
						t.Fatalf("task_plan: %v (%s)", err, out)
					}
					if code, body := e.assign(t, todoID, tc.on); code != http.StatusOK {
						t.Fatalf("assign: %d %s", code, body)
					}
				} else {
					if tc.on != "box" {
						e.hub.failing = "box"
					}
					e.continueFromCard(t, todoID, map[string]any{pick: tc.from}, map[string]any{pick: tc.to})
				}
				next := e.next(t, tc.on)
				if pick == "launcher" && next["launcher"] != tc.to || pick == "tier" && next["model"] != "sonnet" {
					t.Fatalf("the next Agent runs on %v with model %v, want %s", next["launcher"], next["model"], tc.to)
				}
				assertReadonlyStart(t, "next Agent", next, false)
				assertPromptOnlyStart(t, "next Agent", next, want)
			})
		}
	}
}

// A read-only task that goes on with the launcher and role of the Agent before it, on the computer that Agent used, is no
// switch, also when task_plan named no computer and placement picks that one later. It follows the setting like any
// start, whatever mode the Agent before it had (#51796).
func TestReadonlyContinuationOfTheSameProfileFollowsTheSetting(t *testing.T) {
	roles := func(b string) map[string]assistantwire.ModelTier {
		return map[string]assistantwire.ModelTier{"a": {Launcher: "claude", Model: "opus"}, "b": {Launcher: b, Model: "sonnet"}}
	}
	for _, tc := range []struct {
		name        string
		first, then map[string]any
		want        string
	}{
		{"claude", map[string]any{"launcher": "claude"}, map[string]any{"launcher": "claude"}, proto.ModeBypass},
		{"codex", map[string]any{"launcher": "codex"}, map[string]any{"launcher": "codex"}, proto.ModeDefault},
		{"nothing named", nil, nil, proto.ModeBypass},
		{"role on the default launcher", map[string]any{"tier": "a"}, map[string]any{"tier": "a"}, proto.ModeBypass},
		{"role on another launcher", map[string]any{"tier": "b"}, map[string]any{"tier": "b"}, proto.ModeDefault},
	} {
		for _, mode := range []string{proto.ModePlan, proto.ModeDefault, proto.ModeBypass} {
			t.Run(tc.name+"/after "+mode, func(t *testing.T) {
				t.Parallel()
				e := newReadonlyModeEnv(t, "prompt")
				e.setRoles(t, roles("codex"))
				next := e.continueOnBox(t, mode, tc.first, tc.then, func() {})
				if prompt, _ := next["prompt"].(string); !strings.Contains(prompt, "strategy same_profile_refresh") {
					t.Fatalf("the handoff is no same-profile refresh:\n%s", prompt)
				}
				assertReadonlyStart(t, "next Agent", next, false)
				assertPromptOnlyStart(t, "next Agent", next, tc.want)
			})
		}
	}
	// The role is the same by name only, so another launcher does take over.
	t.Run("role moved to another launcher since/after plan", func(t *testing.T) {
		t.Parallel()
		e := newReadonlyModeEnv(t, "prompt")
		e.setRoles(t, roles("codex"))
		role := map[string]any{"tier": "b"}
		next := e.continueOnBox(t, proto.ModePlan, role, role, func() { e.setRoles(t, roles("claude")) })
		if next["launcher"] != "claude" {
			t.Fatalf("the next Agent runs on %v, want claude", next["launcher"])
		}
		assertPromptOnlyStart(t, "next Agent", next, proto.ModePlan)
	})
}

// Under sandbox the computer enforces a read-only task, so it goes on elsewhere in the mode it always had.
func TestEnforcedReadonlyContinuationKeepsItsModeElsewhere(t *testing.T) {
	for launcher, want := range map[string]string{"claude": proto.ModeBypass, "codex": proto.ModePlan} {
		t.Run(launcher, func(t *testing.T) {
			t.Parallel()
			e := newReadonlyModeEnv(t, "sandbox")
			todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", launcher, nil)
			e.stop(sid, "")
			e.edit(sid, func(c *proto.Session) { c.PermissionMode = proto.ModePlan })
			if out, err := e.planContinuation(t, todoID, map[string]any{"launcher": launcher}); err != nil {
				t.Fatalf("task_plan: %v (%s)", err, out)
			}
			if code, body := e.assign(t, todoID, "server"); code != http.StatusOK {
				t.Fatalf("assign: %d %s", code, body)
			}
			next := e.next(t, "server")
			assertReadonlyStart(t, "next Agent", next, true)
			if next["permission_mode"] != want {
				t.Fatalf("the next Agent starts in %v, want %s", next["permission_mode"], want)
			}
		})
	}
}

// Work that may write is not brought within plan: it is still refused after an Agent in plan, whenever the switch shows.
func TestWritableContinuationAfterPlanIsStillRefused(t *testing.T) {
	writable := func(launcher string) map[string]any {
		return map[string]any{"launcher": launcher, "readonly": false, "permission": proto.ModeDefault}
	}
	after := func(t *testing.T, launcher, mode string) (*readonlyModeEnv, string) {
		t.Parallel()
		e := newReadonlyModeEnv(t, "prompt")
		todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", launcher, nil)
		e.stop(sid, "")
		e.edit(sid, func(c *proto.Session) { c.PermissionMode = mode })
		return e, todoID
	}
	for _, launchers := range [][2]string{{"claude", "codex"}, {"codex", "claude"}} {
		t.Run(launchers[0]+" to "+launchers[1], func(t *testing.T) {
			e, todoID := after(t, launchers[0], proto.ModePlan)
			out, err := e.planContinuation(t, todoID, writable(launchers[1]))
			planID := cleanupPlanID.FindString(out)
			if err != nil || planID == "" {
				t.Fatalf("task_plan: %v (%s)", err, out)
			}
			code, body := resumeHTTPJSON(t, e.svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/start", nil)
			if code == http.StatusOK || !strings.Contains(string(body), "permission_escalation") || e.hub.cleanupStarts() != 1 {
				t.Fatalf("a writable continuation is not refused: %d starts, %d %s", e.hub.cleanupStarts(), code, body)
			}
		})
	}
	for _, launcher := range []string{"claude", "codex"} {
		for _, mode := range []string{proto.ModePlan, proto.ModeDefault} {
			t.Run(launcher+" on another computer/after "+mode, func(t *testing.T) {
				e, todoID := after(t, launcher, mode)
				out, err := e.planContinuation(t, todoID, writable(launcher))
				if err != nil {
					t.Fatalf("task_plan: %v (%s)", err, out)
				}
				if planID := cleanupPlanID.FindString(out); planID != "" {
					requireCleanupHTTP(t, e.svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/start", nil)
				}
				code, body := e.assign(t, todoID, "server")
				if mode == proto.ModePlan {
					if code != http.StatusUnprocessableEntity || !strings.Contains(body, "permission_escalation") || e.hub.cleanupStarts() != 1 {
						t.Fatalf("a writable continuation is not refused: %d starts, %d %s", e.hub.cleanupStarts(), code, body)
					}
					return
				}
				if next := e.next(t, "server"); code != http.StatusOK || next["permission_mode"] != proto.ModeDefault {
					t.Fatalf("the next Agent starts in %v, not the mode asked for: %d %s", next["permission_mode"], code, body)
				}
			})
		}
	}
	t.Run("claude moved at its start", func(t *testing.T) {
		e, todoID := after(t, "claude", proto.ModePlan)
		e.hub.failing = "box"
		e.continueFromCard(t, todoID, writable("claude"), nil)
		waitWorkspaceCond(t, "the start to fail", func() bool { return e.store.failed.Load() != nil })
		if why := *e.store.failed.Load(); !strings.Contains(why, "permission_escalation") || e.hub.cleanupStarts() != 1 {
			t.Fatalf("a writable continuation is not refused: %d starts, %s", e.hub.cleanupStarts(), why)
		}
	})
}

// When the Agent before it no longer reports its mode, the mode it was launched in stands for that. Without one either,
// it counts as having had plan if it was read-only.
func TestContinuationElsewhereAfterAnUnreportedMode(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, next map[string]any
		want        string // the next Agent's mode, or empty when it is refused
	}{
		{"writable", map[string]any{"readonly": false, "capability": "", "permission": "acceptEdits"}, map[string]any{"readonly": false, "permission": "acceptEdits"}, "acceptEdits"},
		{"wider", map[string]any{"readonly": false, "capability": "", "permission": "acceptEdits"}, map[string]any{"readonly": false, "permission": proto.ModeBypass}, ""},
		{"read-only", nil, nil, proto.ModePlan},
		{"writable after read-only", nil, map[string]any{"readonly": false, "permission": proto.ModeDefault}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newReadonlyModeEnv(t, "prompt")
			todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", "claude", tc.first)
			e.stop(sid, "")
			e.edit(sid, func(c *proto.Session) { c.PermissionMode = "" })
			out, err := e.planContinuation(t, todoID, tc.next)
			if err != nil {
				t.Fatalf("task_plan: %v (%s)", err, out)
			}
			if planID := cleanupPlanID.FindString(out); planID != "" {
				requireCleanupHTTP(t, e.svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/start", nil)
			}
			code, body := e.assign(t, todoID, "server")
			if tc.want == "" {
				if code != http.StatusUnprocessableEntity || !strings.Contains(body, "permission_escalation") {
					t.Fatalf("a continuation wider than its launch is not refused: %d %s", code, body)
				}
				return
			}
			if next := e.next(t, "server"); code != http.StatusOK || next["permission_mode"] != tc.want {
				t.Fatalf("the next Agent starts in %v, want %s: %d %s", next["permission_mode"], tc.want, code, body)
			}
		})
	}
}
