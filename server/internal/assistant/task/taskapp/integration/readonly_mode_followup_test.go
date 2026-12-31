package integration_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// readonlyModeStore keeps launch snapshots too, so a restarted hub still knows how each Agent was started.
type readonlyModeStore struct {
	*legacyFindingsStore
	custodyMu sync.Mutex
	custody   map[[2]string]db.CustodyRow
	failed    atomic.Pointer[string] // why the last start that failed did
}

func (s *readonlyModeStore) FailTodo(_ context.Context, _, reason string, _ time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	s.failed.Store(&reason)
	return nil, db.ErrTodoCompleted
}

func (s *readonlyModeStore) PutCustody(_ context.Context, r db.CustodyRow) error {
	s.custodyMu.Lock()
	defer s.custodyMu.Unlock()
	key := [2]string{r.ChildMachine, r.ChildSession}
	if len(r.ResolvedLaunch) == 0 { // as the database's upsert does
		r.ResolvedLaunch = s.custody[key].ResolvedLaunch
	}
	s.custody[key] = r
	return nil
}

func (s *readonlyModeStore) Custody(_ context.Context, machine, session string) (*db.CustodyRow, error) {
	s.custodyMu.Lock()
	defer s.custodyMu.Unlock()
	if r, ok := s.custody[[2]string{machine, session}]; ok {
		return &r, nil
	}
	return nil, nil
}

type readonlyModeEnv struct {
	svc   *assistant.Service
	hub   *noReportChannelHub
	store *readonlyModeStore
}

func newReadonlyModeEnv(t *testing.T, mode string) *readonlyModeEnv {
	t.Helper()
	base := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{"conv1": {{Role: "user", Kind: proto.KindText, Text: "Proceed"}}},
	}
	e := &readonlyModeEnv{
		hub: &noReportChannelHub{readonlyFollowupHub: base, launchers: []proto.Launcher{
			{Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"},
		}},
		store: &readonlyModeStore{legacyFindingsStore: &legacyFindingsStore{dispositionTestStore: newDispositionTestStore()},
			custody: map[[2]string]db.CustodyRow{}},
	}
	if err := e.store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "conv1", "tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	e.restart()
	e.setMode(t, mode)
	return e
}

func (e *readonlyModeEnv) restart() {
	e.svc = newService(assistant.Options{
		Hub: e.hub,
		Devices: &noReportChannelDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}),
			hub: e.hub.readonlyFollowupHub}, hub: e.hub},
		Store: func() assistant.Store { return e.store },
		Logf:  func(string, ...any) {},
	})
}

func (e *readonlyModeEnv) setMode(t *testing.T, mode string) {
	t.Helper()
	requireCleanupHTTP(t, e.svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]string{"readonly_mode": mode})
}

// setRoles turns collaboration roles on with just these.
func (e *readonlyModeEnv) setRoles(t *testing.T, roles map[string]assistantwire.ModelTier) {
	t.Helper()
	for key, value := range map[string]any{
		models.ModelProfilesKey:     models.ModelProfiles{Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}}},
		models.ModelProfileStateKey: models.ModelProfileState{Active: "test"},
	} {
		if err := e.store.PutSetting(t.Context(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	requireCleanupHTTP(t, e.svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]bool{"collaboration_roles": true})
}

// setHealth saves what the last check of launcher found. The next restart reads it.
func (e *readonlyModeEnv) setHealth(t *testing.T, launcher, state string) {
	t.Helper()
	record := models.LauncherHealth{Machine: "box", Launcher: launcher, State: state, Source: models.HealthSourceCheck, CheckedAt: time.Now()}
	if err := e.store.PutSetting(t.Context(), models.LaunchersHealthKey, models.HealthStore{Records: []models.LauncherHealth{record}}); err != nil {
		t.Fatal(err)
	}
}

func (e *readonlyModeEnv) edit(sessionID string, change func(*proto.Session)) {
	h := e.hub.resumeFakeHub
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.sessions["box"] {
		if c := &h.sessions["box"][i]; c.SessionID == sessionID {
			change(c)
		}
	}
}

// stop ends the task's Agent the way a closed terminal does.
func (e *readonlyModeEnv) stop(sessionID string, cause proto.StopCause) {
	e.edit(sessionID, func(c *proto.Session) {
		c.Status, c.State, c.ReadOnlyReason, c.LastText = proto.StatusOffline, proto.StateOffline, "stopped", "Half done"
		c.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: cause}
		c.UpdatedAt = time.Now().UTC()
	})
}

// replace sends the task a message once its Agent stopped, and returns the parameters of start n, its new Agent.
func (e *readonlyModeEnv) replace(t *testing.T, todoID string, n int) map[string]any {
	t.Helper()
	requireCleanupHTTP(t, e.svc, http.MethodPost, "/api/v1/assistant/conversations/conv1/route", map[string]string{"todo_id": todoID, "text": "Go on"})
	waitWorkspaceCond(t, "the replacement Agent to start", func() bool { return e.hub.cleanupStarts() == n+1 })
	return e.start(n)
}

func (e *readonlyModeEnv) start(n int) map[string]any {
	e.hub.wsMu.Lock()
	defer e.hub.wsMu.Unlock()
	return e.hub.backendStarts[n]
}

// readonlyFollowUps are the settings a read-only task starts and goes on under. An Agent that was enforced hands that
// on whatever the setting says now, and turning the protection back on reaches the next Agent.
var readonlyFollowUps = []struct {
	started, now string
	first, next  bool // enforced
}{
	{started: "sandbox", now: "sandbox", first: true, next: true},
	{started: "sandbox", now: "prompt", first: true, next: true},
	{started: "prompt", now: "sandbox", next: true},
	{started: "prompt", now: "prompt"},
}

func assertReadonlyStart(t *testing.T, what string, start map[string]any, enforced bool) {
	t.Helper()
	if flag, sent := start["enforce_readonly"]; sent != enforced || sent && flag != true {
		t.Errorf("%s: enforce_readonly = %v (sent %t), want enforced %t", what, flag, sent, enforced)
	}
}

// readonlyWorkers are the Agents a read-only task is dispatched to, by launcher or by role, and the mode each starts in
// on instructions alone. An "ro" role is read-only itself, which keeps Codex in its plan sandbox.
var readonlyWorkers = []struct{ name, launcher, promptMode string }{
	{name: "claude", launcher: "claude", promptMode: proto.ModeBypass},
	{name: "codex", launcher: "codex", promptMode: proto.ModeDefault},
	{name: "@claude-ro", promptMode: proto.ModeBypass},
	{name: "@claude-rw", promptMode: proto.ModeBypass},
	{name: "@codex-ro", promptMode: proto.ModePlan},
	{name: "@codex-rw", promptMode: proto.ModeDefault},
}

var readonlyWorkerRoles = map[string]assistantwire.ModelTier{
	"claude-ro": {Launcher: "claude", DisplayName: "Claude reviewer", Readonly: true},
	"claude-rw": {Launcher: "claude", DisplayName: "Claude developer"},
	"codex-ro":  {Launcher: "codex", DisplayName: "Codex reviewer", Readonly: true},
	"codex-rw":  {Launcher: "codex", DisplayName: "Codex developer"},
}

// assertPromptOnlyStart checks an Agent that only its instructions keep from writing. In plan mode, without the guard,
// Claude Code would stop and wait for someone to approve a plan.
func assertPromptOnlyStart(t *testing.T, what string, start map[string]any, mode string) {
	t.Helper()
	if start["permission_mode"] != mode {
		t.Errorf("%s: permission_mode = %v, want %s", what, start["permission_mode"], mode)
	}
	prompt, _ := start["prompt"].(string)
	if got := strings.Count(prompt, prompts.RenderReadonlyTaskConstraint("English")); got != 1 {
		t.Errorf("%s: the message says it is read-only %d times, want once: %q", what, got, prompt)
	}
}

// A message to a read-only task whose Agent stopped starts a replacement, and another one when that stops too. On
// instructions alone the new Agent starts in the mode the first one had and has to be told it may not write: nothing
// else would say so (#46122).
func TestReadonlyReplacementFollowsReadonlyMode(t *testing.T) {
	for _, w := range readonlyWorkers {
		for _, tc := range readonlyFollowUps {
			t.Run(w.name+"/"+tc.started+" then "+tc.now, func(t *testing.T) {
				t.Parallel()
				e := newReadonlyModeEnv(t, tc.started)
				var by map[string]any
				if w.launcher == "" {
					e.setRoles(t, readonlyWorkerRoles)
					by = map[string]any{"tier": w.name}
				}
				todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", w.launcher, by)
				assertReadonlyStart(t, "first Agent", e.start(0), tc.first)
				if !tc.first {
					assertPromptOnlyStart(t, "first Agent", e.start(0), w.promptMode)
				}
				e.setMode(t, tc.now)
				for n := 1; n <= 2; n++ {
					e.stop(sid, "")
					if n == 2 {
						e.edit(sid, func(c *proto.Session) { c.PermissionMode = "" }) // nobody knows its mode any more
					}
					next, what := e.replace(t, todoID, n), fmt.Sprintf("replacement %d", n)
					sid = fmt.Sprintf("sess-fresh-%d", n+1)
					assertReadonlyStart(t, what, next, tc.next)
					if !tc.next {
						assertPromptOnlyStart(t, what, next, w.promptMode)
					} else if prompt, _ := next["prompt"].(string); strings.Contains(prompt, prompts.RenderReadonlyTaskConstraint("English")) {
						t.Errorf("%s: the guard holds, but its first message changed: %q", what, prompt)
					}
				}
			})
		}
	}
}

// The role decides how a replacement starts, not the mode its predecessor ran in on another runtime (#46122).
func TestReadonlyReplacementOnAnotherRuntime(t *testing.T) {
	for _, tc := range []struct{ from, to, mode string }{
		{from: "claude-rw", to: "codex-rw", mode: proto.ModeDefault},
		{from: "claude-ro", to: "codex-ro", mode: proto.ModePlan},
		{from: "codex-ro", to: "claude-ro", mode: proto.ModeBypass},
	} {
		t.Run(tc.from+" to "+tc.to, func(t *testing.T) {
			t.Parallel()
			e := newReadonlyModeEnv(t, "prompt")
			e.setRoles(t, map[string]assistantwire.ModelTier{"auditor": readonlyWorkerRoles[tc.from]})
			todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", "", map[string]any{"tier": "@auditor"})
			e.setRoles(t, map[string]assistantwire.ModelTier{"auditor": readonlyWorkerRoles[tc.to]})
			e.stop(sid, "")
			next := e.replace(t, todoID, 1)
			if want := readonlyWorkerRoles[tc.to].Launcher; next["launcher"] != want {
				t.Fatalf("replacement runs on %v, want %s", next["launcher"], want)
			}
			assertReadonlyStart(t, "replacement", next, false)
			assertPromptOnlyStart(t, "replacement", next, tc.mode)
		})
	}
}

// continueTimedOut lets the task's Agent run into its time limit, restarts the hub, and returns the parameters of start
// n, the same session going on once the owner retries the task.
func (e *readonlyModeEnv) continueTimedOut(t *testing.T, todoID, sessionID string, n int) map[string]any {
	t.Helper()
	rows, err := e.store.ListTodoSupervision(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("supervision rows = %+v, %v", rows, err)
	}
	rows[0].State = "timed_out"
	if err := e.store.PutTodoSupervision(t.Context(), rows[0]); err != nil {
		t.Fatal(err)
	}
	e.stop(sessionID, proto.StopTimeout)
	e.restart()
	requireCleanupHTTP(t, e.svc, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", nil)
	waitWorkspaceCond(t, "the session to resume", func() bool { return e.hub.cleanupStarts() == n+1 })
	next := e.start(n)
	if next["resume_session_id"] != sessionID {
		t.Fatalf("continued %v, want the task's own session %s", next["resume_session_id"], sessionID)
	}
	return next
}

// Continuing a timed-out read-only task resumes its own session, also after the hub restarted. The node keeps a
// session restricted once told to, so one wrong enforce_readonly would stay for good, and an Agent that takes over from
// a session once restricted is too, even if the setting was loosened again. A launcher that failed its last check still
// resumes its own sessions, with the same guard, although nothing new would start on it (#46122).
func TestReadonlyTimedOutContinueFollowsReadonlyMode(t *testing.T) {
	for _, launcher := range []string{"claude", "codex"} {
		for _, health := range []string{models.HealthOK, models.HealthFailing} {
			for _, tc := range readonlyFollowUps {
				t.Run(strings.Join([]string{launcher, health, tc.started + " then " + tc.now}, "/"), func(t *testing.T) {
					t.Parallel()
					e := newReadonlyModeEnv(t, tc.started)
					todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", launcher, nil)
					e.setMode(t, tc.now)
					e.setHealth(t, launcher, health)
					next := e.continueTimedOut(t, todoID, sid, 1)
					if _, resolved := next["exec"]; resolved != (health == models.HealthOK) {
						t.Fatalf("launch resolved again: %t, although the launcher is %s", resolved, health)
					}
					assertReadonlyStart(t, "first Agent", e.start(0), tc.first)
					assertReadonlyStart(t, "resumed session", next, tc.next)

					e.setHealth(t, launcher, models.HealthOK)
					e.restart()
					e.setMode(t, "prompt")
					e.stop(sid, "")
					assertReadonlyStart(t, "Agent after the resumed session", e.replace(t, todoID, 2), tc.next)
				})
			}
		}
	}
}

// startFromCard plans a read-only task that waits for its owner, who starts it from its card.
func (e *readonlyModeEnv) startFromCard(t *testing.T, title string, by map[string]any) (todoID, sessionID string) {
	t.Helper()
	// Under full access the task would not wait.
	requireCleanupHTTP(t, e.svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]string{"default_permission_mode": "acceptEdits"})
	task := map[string]any{"title": title, "goal": "Learn why the build fails", "role": "worker", "machine": "box", "cwd": "/code/app",
		"workspace": "none", "why": "box has the repository", "prompt": "Inspect the repository read-only.", "readonly": true, "owner_step": "outward"}
	maps.Copy(task, by)
	out, err := runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{task}})
	planID := cleanupPlanID.FindString(out)
	if err != nil || planID == "" || e.hub.cleanupStarts() != 0 {
		t.Fatalf("the plan does not wait for its owner: %d starts, %v (%s)", e.hub.cleanupStarts(), err, out)
	}
	review, card := previewRow(t, e.svc, planID, map[string]any{})
	if card.Effective != proto.ModePlan {
		t.Fatalf("the card names %+v, want plan", card)
	}
	permHTTP(t, e.svc, http.MethodPost, "/api/v1/task-plans/"+planID+"/permission-start", map[string]any{"permissions": review.Permissions}, "", http.StatusOK)
	return waitReadonlyWorker(t, e.svc, e.hub, title, 0)
}

// A card names plan for read-only work, and the owner approves no more than that. On instructions alone Claude Code
// runs in full access and Codex in its default mode, so whoever goes on with such a task is enforced under either
// setting: an Agent that takes over, also when nobody knows the mode of the one before it, and a session that resumes
// after a time-out (#46122).
func TestReadonlyTaskStartedFromItsCardStaysWithinIt(t *testing.T) {
	for _, w := range readonlyWorkers {
		for _, setting := range []string{"sandbox", "prompt"} {
			for _, then := range []string{"replaced", "replaced, mode unknown", "timed out"} {
				t.Run(strings.Join([]string{w.name, setting, then}, "/"), func(t *testing.T) {
					t.Parallel()
					e := newReadonlyModeEnv(t, setting)
					by := map[string]any{"launcher": w.launcher}
					if w.launcher == "" {
						e.setRoles(t, readonlyWorkerRoles)
						by = map[string]any{"tier": w.name}
					}
					todoID, sid := e.startFromCard(t, "Audit the build", by)
					assertReadonlyStart(t, "first Agent", e.start(0), setting == "sandbox")

					n := 1
					if then == "timed out" {
						resumed := e.continueTimedOut(t, todoID, sid, n)
						assertReadonlyStart(t, "resumed session", resumed, true)
						if mode, sent := resumed["permission_mode"]; sent {
							t.Errorf("the resumed session is asked for %v, want it to keep its mode", mode)
						}
						n++
					}
					e.stop(sid, "")
					if then == "replaced, mode unknown" {
						e.edit(sid, func(c *proto.Session) { c.PermissionMode = "" })
					}
					assertReadonlyStart(t, "replacement", e.replace(t, todoID, n), true)
				})
			}
		}
	}
}

// The receipt names the protection and the mode a read-only task really runs with, and says that a task naming full
// access too is still read-only (#46122).
func TestTaskPlanReceiptTellsHowReadonlyRuns(t *testing.T) {
	for _, tc := range []struct{ mode, launcher, label string }{
		{"sandbox", "claude", "[capability=readonly, readonly_mode=sandbox, permission_mode=default]"},
		{"sandbox", "codex", "[capability=readonly, readonly_mode=sandbox, permission_mode=plan]"},
		{"prompt", "claude", "[capability=readonly, readonly_mode=prompt, permission_mode=bypassPermissions]"},
		{"prompt", "codex", "[capability=readonly, readonly_mode=prompt, permission_mode=default]"},
	} {
		for _, asked := range []map[string]string{
			{"capability": "readonly"},
			{"capability": "full"},
			{"permission": "bypassPermissions"},
		} {
			t.Run(fmt.Sprint(tc.mode, "/", tc.launcher, "/", asked), func(t *testing.T) {
				t.Parallel()
				e := newReadonlyModeEnv(t, tc.mode)
				task := map[string]any{
					"title": "Audit the build", "goal": "Audit the target without modifying files", "role": "worker", "machine": "box",
					"cwd": "/code/app", "workspace": "none", "why": "box has the repository", "launcher": tc.launcher, "readonly": true,
					"prompt": "Inspect the repository read-only and summarize findings.", "done_when": []string{"Audit summary reported"},
				}
				var request string
				for k, v := range asked {
					task[k] = v
					request = k + ": " + v
				}
				receipt, err := runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{task}})
				if err != nil {
					t.Fatalf("task_plan: %v (%s)", err, receipt)
				}
				if !strings.Contains(receipt, tc.label) {
					t.Errorf("receipt does not say %s:\n%s", tc.label, receipt)
				}
				told := strings.Contains(receipt, request) && strings.Contains(receipt, "readonly: false")
				if want := request != "capability: readonly"; told != want {
					t.Errorf("receipt says that the task is read-only although it names %s = %t, want %t:\n%s", request, told, want, receipt)
				}
				waitWorkspaceCond(t, "the Agent to start", func() bool { return e.hub.cleanupStarts() == 1 })
				assertReadonlyStart(t, "Agent", e.start(0), tc.mode == "sandbox")
			})
		}
	}
}

// A runtime that guards itself runs a read-only Agent in plan when its launcher lists that mode, and in default when it
// does not (secgate.EnforcedReadonlyMode). No setting loosens it, and the receipt names that mode (#46122).
func TestTaskPlanReceiptOnARuntimeThatGuardsItself(t *testing.T) {
	const launcher = "pi-companion"
	for _, setting := range []string{"sandbox", "prompt"} {
		for _, tc := range []struct {
			name, mode string
			listed     proto.PermissionModeSet
		}{
			{"lists plan", proto.ModePlan, proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)},
			{"lists no plan", proto.ModeDefault, proto.PermissionModeSetOf(proto.ModeDefault, proto.ModeBypass)},
			{"lists nothing", proto.ModeDefault, 0},
		} {
			t.Run(setting+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				e := newReadonlyModeEnv(t, setting)
				e.hub.launchers = append(e.hub.launchers, proto.Launcher{Name: launcher, Agent: "pi", Source: launcher, EnforceReadonly: true, PermissionModes: tc.listed})
				requireCleanupHTTP(t, e.svc, http.MethodPut, "/api/v1/execution/discovered", map[string]any{"machine": "box", "source": launcher, "launcher": launcher, "enabled": true})
				receipt, err := runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
					"title": "Audit the build", "goal": "Audit the target without modifying files", "role": "worker", "machine": "box",
					"cwd": "/code/app", "workspace": "none", "why": "box has the repository", "launcher": launcher, "readonly": true,
					"prompt": "Inspect the repository read-only and summarize findings.", "done_when": []string{"Audit summary reported"},
				}}})
				if err != nil {
					t.Fatalf("task_plan: %v (%s)", err, receipt)
				}
				if want := "[capability=readonly, readonly_mode=sandbox, permission_mode=" + tc.mode + "]"; !strings.Contains(receipt, want) {
					t.Errorf("receipt does not say %s:\n%s", want, receipt)
				}
				waitWorkspaceCond(t, "the Agent to start", func() bool { return e.hub.cleanupStarts() == 1 })
				if start := e.start(0); start["launcher"] != launcher {
					t.Errorf("the Agent starts on %v, want %s", start["launcher"], launcher)
				}
				assertReadonlyStart(t, "Agent", e.start(0), true)
			})
		}
	}
}

// startLabel is how a receipt has to name start: an enforced Agent by the mode its node runs it in.
func startLabel(start map[string]any) string {
	setting, mode := "prompt", start["permission_mode"]
	if start["enforce_readonly"] == true {
		setting, mode = "sandbox", proto.ModeDefault
		if start["launcher"] == "codex" {
			mode = proto.ModePlan
		}
	}
	return fmt.Sprintf("[capability=readonly, readonly_mode=%s, permission_mode=%v]", setting, mode)
}

// The receipt is written before the start settles its mode. It still names the mode that the start then carries, for a
// first Agent, for a role, and for a task dispatched again with continues, which may keep the last Agent's mode (#46122).
func TestTaskPlanReceiptNamesTheModeOfTheStart(t *testing.T) {
	for _, mode := range []string{"sandbox", "prompt"} {
		for _, before := range []string{"nothing", "claude", "claude in plan", "codex", "codex in plan"} {
			for _, worker := range []string{"claude", "codex", "@claude-ro", "@claude-rw", "@codex-ro", "@codex-rw"} {
				t.Run(strings.Join([]string{mode, before, worker}, "/"), func(t *testing.T) {
					t.Parallel()
					e := newReadonlyModeEnv(t, mode)
					e.setRoles(t, readonlyWorkerRoles)
					task := map[string]any{
						"title": "Audit the build", "goal": "Audit the target without modifying files", "role": "worker", "machine": "box",
						"cwd": "/code/app", "workspace": "none", "why": "box has the repository", "readonly": true,
						"prompt": "Inspect the repository read-only and summarize findings.", "done_when": []string{"Audit summary reported"},
					}
					if strings.HasPrefix(worker, "@") {
						task["tier"] = worker
					} else {
						task["launcher"] = worker
					}
					n := 0
					if launcher, planned := strings.CutSuffix(before, " in plan"); before != "nothing" {
						todoID, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", launcher, nil)
						if planned {
							e.edit(sid, func(c *proto.Session) { c.PermissionMode = proto.ModePlan })
						}
						e.stop(sid, "")
						task["continues"], task["continues_why"], n = todoID, "The first Agent stopped before it finished", 1
					}
					var receipt string
					var err error
					// The first Agent is listed a moment before its start has ended, and until then the task takes no other.
					waitWorkspaceCond(t, "the first start to end", func() bool {
						receipt, err = runToolJSON(t, e.svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{task}})
						return err == nil || !strings.Contains(err.Error(), startfailure.StartingAgain)
					})
					if err != nil {
						t.Fatalf("task_plan: %v (%s)", err, receipt)
					}
					waitWorkspaceCond(t, "the Agent to start", func() bool { return e.hub.cleanupStarts() == n+1 })
					start := e.start(n)
					if want := startLabel(start); !strings.Contains(receipt, want) {
						t.Errorf("the Agent starts as %s with %v, but the receipt says:\n%s", want, start, receipt)
					}
					if enforced := start["enforce_readonly"] == true; enforced != (mode == "sandbox") {
						t.Errorf("enforced = %t under %s", enforced, mode)
					}
				})
			}
		}
	}
}

// An assistant that tries to widen its read-only task's Agent is told how the task gets write access (#46122).
func TestAgentModesOnReadonlyTaskNamesTheNextStep(t *testing.T) {
	e := newReadonlyModeEnv(t, "sandbox")
	_, sid := dispatchReadonlyTask(t, e.svc, e.hub, "Audit the build", "claude", nil)
	e.edit(sid, func(c *proto.Session) { c.PermissionMode = proto.ModePlan }) // what a node reports for an enforced start
	out, err := runToolJSON(t, e.svc, "conv1", "agent_modes", map[string]any{"machine": "box", "session_id": sid, "permission_mode": "bypassPermissions"})
	if err == nil {
		t.Fatalf("agent_modes changed a read-only task: %s", out)
	}
	for _, part := range []string{"read-only task", "continues", "readonly: false", "Nothing changed"} {
		if !strings.Contains(err.Error()+out, part) {
			t.Errorf("refusal %q (%s) does not mention %q", err, out, part)
		}
	}
}
