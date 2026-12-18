package startfailure

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDedicatedWorkspaceDir(t *testing.T) {
	for _, tc := range []struct {
		name            string
		cwd             string
		hasResolved     bool
		resolvedPath    string
		prepared        bool
		newOrScratch    bool
		createdOrReused bool
		wantDir         string
		wantOK          bool
	}{
		{
			name:         "node-dispatched workspace uses allocated path not source cwd",
			cwd:          "/code/app",
			hasResolved:  true,
			resolvedPath: "/home/me/workspace/task-b",
			prepared:     true,
			newOrScratch: true,
			wantDir:      "/home/me/workspace/task-b",
			wantOK:       true,
		},
		{
			name:         "resolved with empty path never falls back to source cwd",
			cwd:          "/code/app",
			hasResolved:  true,
			resolvedPath: "",
			prepared:     true,
			newOrScratch: true,
			wantDir:      "",
			wantOK:       false,
		},
		{
			name:         "uncreated preview is not a dedicated workspace yet",
			cwd:          "/code/app",
			hasResolved:  true,
			resolvedPath: "/code/app",
			prepared:     false,
			newOrScratch: true,
			wantDir:      "",
			wantOK:       false,
		},
		{
			name:            "created legacy worktree uses resolved path",
			cwd:             "/code/app",
			hasResolved:     true,
			resolvedPath:    "/wt/branch-1",
			newOrScratch:    true,
			createdOrReused: true,
			wantDir:         "/wt/branch-1",
			wantOK:          true,
		},
		{
			name:         "nil resolved keeps dedicated cwd for legacy plan tasks",
			cwd:          "/wt/dedicated-branch",
			hasResolved:  false,
			newOrScratch: true,
			wantDir:      "/wt/dedicated-branch",
			wantOK:       true,
		},
		{
			name:        "existing shared checkout is not dedicated",
			cwd:         "/code/app",
			hasResolved: false,
			wantDir:     "",
			wantOK:      false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotDir, gotOK := DedicatedWorkspaceDir(tc.cwd, tc.hasResolved, tc.resolvedPath, tc.prepared, tc.newOrScratch, tc.createdOrReused)
			if gotDir != tc.wantDir || gotOK != tc.wantOK {
				t.Fatalf("DedicatedWorkspaceDir = (%q, %v), want (%q, %v)", gotDir, gotOK, tc.wantDir, tc.wantOK)
			}
		})
	}
}

func TestPreLaunchWorkspaceFailureAndLaunchCouldHaveStarted(t *testing.T) {
	for _, stage := range []string{"admission", "prepare", "plan", "capability", "source", "acquire", "manager", "validation"} {
		if !PreLaunchWorkspaceFailure(stage) {
			t.Errorf("PreLaunchWorkspaceFailure(%q) = false, want true", stage)
		}
		if LaunchCouldHaveStarted("op_1", "", time.Now(), true, stage) {
			t.Errorf("LaunchCouldHaveStarted should be false for pre-launch stage %q", stage)
		}
	}
	for _, stage := range []string{"", "start", "inspect"} {
		if PreLaunchWorkspaceFailure(stage) {
			t.Errorf("PreLaunchWorkspaceFailure(%q) = true, want false", stage)
		}
	}
	if LaunchCouldHaveStarted("", "", time.Time{}, false, "") {
		t.Error("LaunchCouldHaveStarted should be false when no op_id, handoff, timestamp, or snapshot exists")
	}
	if !LaunchCouldHaveStarted("op_1", "", time.Time{}, false, "start") {
		t.Error("LaunchCouldHaveStarted should be true when op_id exists and stage is start")
	}
}

func TestSessionBelongsToOtherTodo(t *testing.T) {
	known := map[string]bool{"sess-closed-todo": true, "alias-closed": true}

	closedDirect := proto.Session{SessionID: "sess-closed-todo"}
	if !SessionBelongsToOtherTodo(closedDirect, "todo_new", known) {
		t.Error("expected session linked to a closed todo to be rejected")
	}
	closedAlias := proto.Session{SessionID: "pane-row"}
	closedAlias.SetAliases([]string{"alias-closed"})
	if !SessionBelongsToOtherTodo(closedAlias, "todo_new", known) {
		t.Error("expected session whose alias belonged to a closed todo to be rejected")
	}
	otherCreation := proto.Session{SessionID: "sess-other"}
	otherCreation.SetCreationID("todo_other")
	if !SessionBelongsToOtherTodo(otherCreation, "todo_new", nil) {
		t.Error("expected session carrying another todo's creation_id to be rejected")
	}
	ownCreation := proto.Session{SessionID: "sess-own"}
	ownCreation.SetCreationID("todo_new")
	if SessionBelongsToOtherTodo(ownCreation, "todo_new", known) {
		t.Error("expected unlinked session carrying this todo's creation_id to be allowed")
	}
}

func TestFreshSince(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if !FreshSince(now.Add(time.Second), now) {
		t.Error("newer session should be fresh")
	}
	if !FreshSince(now.Add(-3*time.Second), now) {
		t.Error("session within clock skew should be fresh")
	}
	if FreshSince(now.Add(-time.Minute), now) {
		t.Error("older session should not be fresh")
	}
	if FreshSince(time.Time{}, now) {
		t.Error("zero updatedAt must fail closed when since is set")
	}
	if !FreshSince(time.Time{}, time.Time{}) {
		t.Error("zero since should allow unknown timestamp")
	}
	if !FreshForDedicatedReconcile(proto.Session{Status: proto.StatusWorking}, now) {
		t.Error("actively working session without timestamp yet should be allowed in dedicated workspace")
	}
	if FreshForDedicatedReconcile(proto.Session{Status: proto.StatusDone}, now) {
		t.Error("finished session without timestamp must not be adopted")
	}
	if FreshForDedicatedReconcile(proto.Session{Status: proto.StatusIdle}, now) {
		t.Error("idle session without timestamp must not be adopted")
	}
	if FreshForDedicatedReconcile(proto.Session{Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Minute)}, now) {
		t.Error("stale working session must not be adopted")
	}
}

func TestAutoRetryClearsRecordedAttempt(t *testing.T) {
	cases := []struct {
		name       string
		hasAttempt bool
		recorded   bool
		unknown    bool
		want       bool
	}{
		{"definite recorded failure clears", true, true, false, true},
		{"uncertain recorded outcome keeps key", true, true, true, false},
		{"unrecorded failure keeps key", true, false, false, false},
		{"no saved attempt has nothing to clear", false, true, false, false},
	}
	for _, tc := range cases {
		if got := AutoRetryClearsRecordedAttempt(tc.hasAttempt, tc.recorded, tc.unknown); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
