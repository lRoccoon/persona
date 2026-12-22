//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/testkit"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func workspaceCallDeadlineHub(hub Hub, observe func(context.Context, DeviceCall)) *hubOver {
	return &hubOver{Hub: hub, deviceCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
		observe(ctx, call)
		return hub.DeviceCall(ctx, call)
	}}
}

func TestTaskPlanContainerUsesOnDemandRepoMirrors(t *testing.T) {
	t.Run("inline refresh", func(t *testing.T) {
		testTaskPlanContainerMirrorPrepare(t, true)
	})
	t.Run("legacy pre-ensure", func(t *testing.T) {
		testTaskPlanContainerMirrorPrepare(t, false)
	})
}

func testTaskPlanContainerMirrorPrepare(t *testing.T, inline bool) {
	t.Helper()
	store := repositorystore.New(taskRecoveryDatabase(t))
	h := newWorkspaceTestHarness(t, store)
	h.f.nodes[taskworkspace.MethodPrefix+"capabilities"] = func(string, json.RawMessage) (any, error) {
		return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true, MirrorCacheOnly: inline}, nil
	}
	prepareMethod := taskworkspace.MethodPrefix + "prepare"
	prepare := h.f.nodes[prepareMethod]
	syncedAt := time.Now().UTC().Truncate(time.Microsecond)
	webMirror := repositorywire.MirrorInfo{
		RepoID: "repo_web", Exists: true, Fetched: true, HeadCommit: strings.Repeat("a", 40),
		DefaultRef: "refs/heads/main", LastSyncedAt: syncedAt,
	}
	h.f.nodes[repositorywire.MethodRepoMirrorEnsure] = func(_ string, raw json.RawMessage) (any, error) {
		var req repositorywire.MirrorEnsureRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.RepoID == webMirror.RepoID {
			return webMirror, nil
		}
		return nil, context.DeadlineExceeded
	}
	h.f.nodes[prepareMethod] = func(machine string, raw json.RawMessage) (any, error) {
		out, err := prepare(machine, raw)
		if err != nil || !inline {
			return out, err
		}
		result := out.(taskworkspace.Record)
		result.MirrorSyncResults = []repositorywire.MirrorInfo{
			webMirror,
			{RepoID: "repo_api", Error: "mirror sync failed before direct fallback"},
		}
		return result, nil
	}
	setHub(h.s, workspaceCallDeadlineHub(h.f, func(ctx context.Context, call DeviceCall) {
		if inline && call.Method == repositorywire.MethodRepoMirrorEnsure {
			t.Error("workspace dispatch sent a standalone mirror ensure")
		}
		if call.Method == prepareMethod {
			deadline, ok := ctx.Deadline()
			want := taskworkspace.PrepareTimeout(2)
			if inline {
				want += 2 * repositorywire.MirrorEnsureTimeout
			}
			if !ok || time.Until(deadline) > want || time.Until(deadline) < want-time.Second {
				t.Errorf("prepare deadline leaves %v, want %v for refresh plus fallback", time.Until(deadline), want)
			}
		}
	}))

	ctx := t.Context()
	args := `{"tasks":[{"title":"Prepare workspace","prompt":"Update the repositories","role":"worker","machine":"box","permission":"bypassPermissions","done_when":["Tests pass"],"workspace":{"container":{"selected_repo_ids":["repo_web","repo_api"]}}}]}`
	if _, err := h.s.toolTaskPlan(ctx, "mirror-chat", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	plan := readonlyFeedPlan(t, h.s, "mirror-chat")
	if _, err := h.s.startPlan(ctx, plan.ID, nil, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "workspace agent link", func() bool {
		todo, ok := h.s.todoNow(plan.Tasks[0].ReservedTodoID)
		return ok && len(todo.Agents) == 1
	})
	h.mu.Lock()
	hints, count, sentInline := slices.Clone(h.lastPrepare.MirrorRepos), h.prepareCalls, h.lastPrepare.InlineMirrorRefresh
	h.mu.Unlock()
	slices.Sort(hints)
	wantHints := []string{"repo_web"}
	if inline {
		wantHints = []string{"repo_api", "repo_web"}
	}
	if count != 1 || sentInline != inline || !slices.Equal(hints, wantHints) {
		t.Fatalf("prepare calls = %d, inline = %v, mirror hints = %v", count, sentInline, hints)
	}
	web, err := store.RepoMirror(ctx, "box", "repo_web")
	if err != nil || web == nil || !web.AutoSync || !web.NextSyncAt.After(syncedAt) ||
		!web.LastSyncedAt.Equal(syncedAt) || web.LastHeadCommit != strings.Repeat("a", 40) {
		t.Fatalf("mirror refresh result = %+v, %v", web, err)
	}
	api, err := store.RepoMirror(ctx, "box", "repo_api")
	if err != nil || api == nil || api.LastError == "" || !api.LastSyncedAt.IsZero() {
		t.Fatalf("mirror fallback result = %+v, %v", api, err)
	}
}

func TestTaskDispatchPreparesWorkspaceOnNode(t *testing.T) {
	for _, tc := range []struct {
		name         string
		preferNew    bool
		occupied     bool
		explicit     bool
		plain        bool
		boundCount   int
		explicitName string
		confirmed    bool
	}{
		{name: "prefer new", preferNew: true},
		{name: "occupied cwd", occupied: true},
		{name: "explicit new", explicit: true},
		{name: "confirmed new", explicit: true, confirmed: true},
		{name: "explicit branch", explicit: true, explicitName: "topic/requested"},
		{name: "folder only", explicit: true, plain: true},
		{name: "bound remote root", explicit: true, boundCount: 1},
		{name: "bound remote container", explicit: true, boundCount: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database := managerDB(t)
			st := repositorystore.New(database)
			h := newWorkspaceTestHarness(t, st)
			setHub(h.s, workspaceCallDeadlineHub(h.f, func(ctx context.Context, call DeviceCall) {
				if call.Method != taskworkspace.MethodPrefix+"prepare" {
					return
				}
				deadline, ok := ctx.Deadline()
				left := time.Until(deadline)
				if !ok || tc.boundCount > 0 && left <= time.Duration(tc.boundCount)*taskworkspace.ColdFetchTimeout {
					t.Errorf("prepare budget %v for %d bound repositories", left, tc.boundCount)
				}
				if tc.boundCount == 0 && left > taskworkspace.RPCTimeout {
					t.Errorf("local prepare budget increased to %v", left)
				}
			}))
			h.f.nodes["task.workspace.capabilities"] = func(string, json.RawMessage) (any, error) {
				return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true, LocalGit: true, EmptyRepositories: true}, nil
			}
			h.f.nodes["worktree.status"] = func(string, json.RawMessage) (any, error) {
				if tc.plain {
					return proto.WorktreeStatus{}, nil
				}
				return proto.WorktreeStatus{Path: "/code/app", Branch: "feature/base"}, nil
			}
			commit := strings.Repeat("a", 40)
			h.f.nodes[taskworkspace.LocalSourceMethod] = func(_ string, raw json.RawMessage) (any, error) {
				var in taskworkspace.LocalSourceRequest
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, err
				}
				if in.Cwd != "/code/app" || in.TaskBranch != tc.explicitName || tc.boundCount > 0 {
					return nil, errors.New("unexpected local source lookup")
				}
				if tc.plain {
					return taskworkspace.LocalSource{}, nil
				}
				return taskworkspace.LocalSource{Repository: &repositorywire.PreparationRepository{
					RepoID: "local", DirectoryAlias: "app", RequestedRef: repository.RequestedRef{Kind: "branch", Value: "feature/base"},
					Local: &repositorywire.LocalCheckout{CommonDir: "/code/app/.git", Commit: commit},
				}}, nil
			}
			if _, err := h.s.updateSettings(ctx, func(set *Settings) error {
				if tc.preferNew {
					set.TaskWorkspacePreference = preferNew
				}
				set.WorkspaceRules = workspacenaming.Rules{BaseDirectory: "{home}/projects",
					TaskDirectoryTemplate: "dispatch/{task-id}", BranchTemplate: "review/{base-branch}/{task-id}"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if tc.occupied {
				owner, err := h.s.createTodo(ctx, "Current writer", "", "other-chat", "")
				if err != nil || !h.s.preclaimWorkspace(ctx, "box", "/code/app", owner.ID) {
					t.Fatal("occupy source", err)
				}
			}
			task := map[string]any{"title": "Prepare an isolated task", "prompt": "Complete the task", "machine": "box",
				"cwd": "/code/app", "permission": "bypassPermissions"}
			if tc.explicit {
				task["workspace"] = "new"
			}
			if tc.explicitName != "" {
				task["workspace"] = map[string]any{"new": map[string]string{"branch": tc.explicitName}}
			}
			if tc.boundCount > 0 {
				todo, err := h.s.createTodo(ctx, "Bound task", "", "dispatch-chat", "")
				if err != nil {
					t.Fatal(err)
				}
				task["todo_id"] = todo.ID
				var inputs []repository.TaskInput
				for _, id := range []string{"repo_web", "repo_api"}[:tc.boundCount] {
					inputs = append(inputs, repository.TaskInput{RepoID: id, RequestedRef: repository.RequestedRef{Kind: "branch", Value: "feature/base"}})
				}
				if _, err := h.s.setTodoRepositories(ctx, todo.ID, repository.SetInput{ExpectedRevision: new(int64(0)), ExpectedCatalogRevision: new(int64(1)), Repositories: inputs}); err != nil {
					t.Fatal(err)
				}
				if _, err := st.SetTodoWorkspaceRules(ctx, todo.ID, 0, json.RawMessage(`{"task_directory_template":"bound/{task-id}"}`)); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.s.toolTaskPlan(ctx, "dispatch-chat", raw); err != nil {
				t.Fatal(err)
			}
			plan := readonlyFeedPlan(t, h.s, "dispatch-chat")
			id := plan.Tasks[0].ReservedTodoID
			dir, branch, count := "/home/example/projects/dispatch/"+id, "review/feature-base/"+id, 1
			if tc.explicitName != "" {
				branch = tc.explicitName
			}
			if tc.plain {
				branch, count = "", 0
			}
			if tc.boundCount > 0 {
				dir, count = "/home/example/projects/bound/"+id, tc.boundCount
				if count > 1 {
					branch = ""
				}
			}
			resolved := plan.Tasks[0].WorkspaceResolved
			require(t, resolved != nil && resolved.Path == dir && resolved.Branch == branch && len(resolved.Repositories) == count &&
				h.prepareCalls == 0 && h.startCalls == 0, "plan was not read-only or used the wrong path: %+v", resolved)
			var opts planStartOptions
			if tc.confirmed {
				ctx = ownerStart(ctx)
				rev, err := h.s.reviewPlanPermissions(ctx, plan, nil, opts)
				mustDo(t, err)
				opts.permissions = rev.Review().Permissions
				require(t, len(opts.permissions) == 1 && opts.permissions[0].Workspace == dir && opts.permissions[0].Effective == proto.ModeBypass, "preview: %+v", opts.permissions)
				// A changed source at the same destination must invalidate this card.
				commit = strings.Repeat("b", 40)
				_, err = h.s.startPlanWithOptions(ctx, plan.ID, nil, false, opts)
				_, conflict := permconfirm.ConflictReview(err)
				require(t, conflict && h.prepareCalls == 0 && h.startCalls == 0, "accepted a changed repository snapshot: %v", err)
				commit = strings.Repeat("a", 40)
			}
			_, err = h.s.startPlanWithOptions(ctx, plan.ID, nil, false, opts)
			mustDo(t, err)
			waitFor(t, "managed workspace launch", func() bool {
				todo, ok := h.s.todoNow(id)
				return ok && (len(todo.Agents) == 1 || todo.StartError != "")
			})
			todo, _ := h.s.todoNow(id)
			require(t, len(todo.Agents) == 1 && todo.Agents[0].Cwd == dir, "dispatch failed: %s, %+v", todo.StartError, todo.Agents)
			h.mu.Lock()
			start, prepared, prepares, starts := h.lastStart, h.lastPrepare, h.prepareCalls, h.startCalls
			h.mu.Unlock()
			h.f.mu.Lock()
			legacyCalls := len(h.f.worktrees)
			h.f.mu.Unlock()
			if legacyCalls != 0 || prepares != 1 || starts != 1 || start.cwd != dir || start.workspaceID != "" ||
				!start.workspace.TaskDispatch || start.workspace.UseID == "" || start.workspace.OperationID != prepared.OperationID {
				t.Fatalf("dispatch = %d engine calls, %d prepares, %d starts (%+v)", legacyCalls, prepares, starts, start)
			}
			got, err := st.TaskWorkspace(ctx, id, prepared.OperationID)
			if err != nil || got == nil || got.State != "ready" || len(got.Uses) != 1 || len(got.Repositories) != count {
				t.Fatal("workspace receipt missing", got, err)
			}
			for i, row := range got.Repositories {
				if tc.boundCount == 0 && (row.Input.Local == nil || row.ResolvedCommit != commit) ||
					tc.boundCount > 0 && (row.Input.Local != nil || row.Input.SourceSnapshot.CloneURL == "") {
					t.Fatal("wrong source for repository " + strconv.Itoa(i))
				}
			}
		})
	}
}

func TestTaskDispatchDoesNotFallBackAfterCapabilityTransportFailure(t *testing.T) {
	s, f := workspaceTaskService(t)
	f.nodes["task.workspace.capabilities"] = func(string, json.RawMessage) (any, error) {
		return nil, errors.New("node disconnected")
	}
	task := PlanTask{Title: "Isolated task", Machine: "box", Cwd: "/code/app", Workspace: &TaskWorkspace{Mode: workspaceNew}}
	err := s.resolveTaskWorkspace(t.Context(), &task)
	if p, ok := errors.AsType[*taskworkspace.Problem](err); !ok || p.Code != "node_unavailable" || len(f.worktrees) != 0 {
		t.Fatalf("unexpected engine fallback: %v, calls %v", err, f.worktrees)
	}
}

func TestTaskDispatchRecoversNamingPlanSavedBeforeTaskUpdate(t *testing.T) {
	ctx := t.Context()
	st := newContainerWorkspaceMemStore()
	h := newWorkspaceTestHarness(t, st)
	todo, err := h.s.createTodo(ctx, "Recover an isolated task", "", "dispatch-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	task := PlanTask{TodoID: todo.ID, planID: "plan-example", Machine: "box", Cwd: "/code/app", Workspace: &TaskWorkspace{Mode: workspaceNew}}
	op := "op_" + taskworkspace.Hash([]string{todo.ID, task.planID, "0", "new"})[:24]
	set, err := st.TodoRepositories(ctx, todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := repository.Snapshot(h.s.managerIdentity(), todo.ID, set.Revision, set.Repositories, nil)
	if err != nil {
		t.Fatal(err)
	}
	preview := workspacenaming.Resolve(workspacenaming.Source{Manager: h.s.managerIdentity(), TodoID: todo.ID,
		Title: todo.Title, MachineID: task.Machine, PlannedAt: time.Now(), Layout: repository.LayoutContainer,
		Rules: workspacenaming.Defaults(), Repositories: snapshot}, workspacenaming.NodeContext{Home: t.TempDir()})
	if preview.Plan == nil {
		t.Fatal(preview.Diagnostics)
	}
	if _, err := st.SaveWorkspaceNamingPlan(ctx, todo.ID, op, 0, *preview.Plan); err != nil {
		t.Fatal(err)
	}
	h.f.answerNode(taskworkspace.MethodPrefix+"capabilities", func(string, json.RawMessage) (any, error) {
		return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true}, nil
	})
	err = h.s.admitTaskWorkspace(ctx, &task)
	if p, ok := errors.AsType[*taskworkspace.Problem](err); !ok || p.Code != "unsupported" || p.OperationID != op ||
		task.WorkspaceResolved == nil || task.WorkspaceResolved.Path != preview.Plan.RootPath || len(h.f.worktrees) != 0 {
		t.Fatalf("lost the frozen operation during node rollback: workspace=%+v calls=%v err=%v", task.WorkspaceResolved, h.f.worktrees, err)
	}
}

func TestTaskDispatchLinkOnlyRepoUsesLocalCheckout(t *testing.T) {
	commit := strings.Repeat("b", 40)
	checkLocalCheckout := func(t *testing.T, url, role, state string, legacy bool) {
		ctx := t.Context()
		st := newContainerWorkspaceMemStore()
		h := newWorkspaceTestHarness(t, st)
		h.f.nodes["task.workspace.capabilities"] = func(string, json.RawMessage) (any, error) {
			return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true, LocalGit: true, EmptyRepositories: true}, nil
		}
		h.f.nodes["worktree.status"] = func(string, json.RawMessage) (any, error) {
			return proto.WorktreeStatus{Path: "/code/app", Branch: "main"}, nil
		}
		localLookups := 0
		h.f.nodes[taskworkspace.LocalSourceMethod] = func(_ string, raw json.RawMessage) (any, error) {
			localLookups++
			var in taskworkspace.LocalSourceRequest
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, err
			}
			return taskworkspace.LocalSource{Repository: &repositorywire.PreparationRepository{
				RepoID: "local", DirectoryAlias: "app", RequestedRef: repository.RequestedRef{Kind: "branch", Value: "main"},
				Local: &repositorywire.LocalCheckout{CommonDir: "/code/app/.git", Commit: commit},
			}}, nil
		}
		todo, err := h.s.createTodo(ctx, "Task with PR link", "", "dispatch-chat", "")
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := st.catalog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := repository.MergeTaskLinkDetails(nil, []repository.LinkInput{{URL: url, Role: role}}, catalog, repository.LinkProvenanceUnbound)
		if err != nil || len(rows) != 1 || repository.CatalogState(rows[0], catalog) != state {
			t.Fatalf("expected a link row in catalog state %q, got %+v (%v)", state, rows, err)
		}
		if legacy {
			rows[0].BindingOrigin = repository.RepositoryBindingUnknown
		}
		st.memRepoStore.mu.Lock()
		st.memRepoStore.sets[todo.ID] = repository.TaskSet{SchemaVersion: 1, TodoID: todo.ID, Revision: 1, Repositories: rows}
		st.memRepoStore.mu.Unlock()

		raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"todo_id": todo.ID, "title": todo.Title, "prompt": "Continue work", "machine": "box",
			"cwd": "/code/app", "workspace": "new", "permission": "bypassPermissions",
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.toolTaskPlan(ctx, "dispatch-chat", raw); err != nil {
			t.Fatal(err)
		}
		plan := readonlyFeedPlan(t, h.s, "dispatch-chat")
		if _, err := h.s.startPlan(ctx, plan.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "link-only dispatch uses local checkout", func() bool {
			got, ok := h.s.todoNow(todo.ID)
			return ok && (len(got.Agents) == 1 || got.StartError != "")
		})
		gotTodo, _ := h.s.todoNow(todo.ID)
		if gotTodo.StartError != "" || len(gotTodo.Agents) != 1 {
			t.Fatalf("dispatch failed: err=%q agents=%+v", gotTodo.StartError, gotTodo.Agents)
		}
		h.mu.Lock()
		prepared := h.lastPrepare
		h.mu.Unlock()
		if localLookups == 0 {
			t.Fatalf("expected local checkout lookup, but remote plan was prepared: %+v", prepared.Plan.Source.Repositories.Repositories)
		}
		repos := prepared.Plan.Source.Repositories.Repositories
		if len(repos) != 1 || repos[0].Local == nil || repos[0].Local.Commit != commit {
			t.Fatalf("expected local source preparation, got %+v", repos)
		}
	}
	t.Run("unlisted link", func(t *testing.T) {
		checkLocalCheckout(t, "https://github.com/example/unlisted/pull/42", "", "unlisted", false)
	})
	t.Run("catalog-matched reference", func(t *testing.T) {
		checkLocalCheckout(t, "https://github.com/example/web/issues/42", repository.LinkRoleReference, "current", false)
	})
	t.Run("catalog-matched reference saved before binding origins", func(t *testing.T) {
		checkLocalCheckout(t, "https://github.com/example/web/issues/42", repository.LinkRoleReference, "current", true)
	})

	t.Run("explicit binding with reference ignores sibling links", func(t *testing.T) {
		ctx := t.Context()
		st := newContainerWorkspaceMemStore()
		h := newWorkspaceTestHarness(t, st)
		h.f.nodes["task.workspace.capabilities"] = func(string, json.RawMessage) (any, error) {
			return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true, LocalGit: true, EmptyRepositories: true}, nil
		}
		h.f.nodes[taskworkspace.LocalSourceMethod] = func(string, json.RawMessage) (any, error) {
			return nil, errors.New("unexpected local source lookup for catalog-bound repo")
		}
		todo, err := h.s.createTodo(ctx, "Catalog task with external issue link", "", "dispatch-chat", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.setTodoRepositories(ctx, todo.ID, repository.SetInput{
			ExpectedRevision:        new(int64(0)),
			ExpectedCatalogRevision: new(int64(1)),
			Repositories: []repository.TaskInput{{
				RepoID: "repo_web",
				Links:  []repository.LinkInput{{URL: "https://github.com/example/web/issues/6", Role: repository.LinkRoleReference}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		catalog, err := st.catalog(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cur, err := st.TodoRepositories(ctx, todo.ID)
		if err != nil {
			t.Fatal(err)
		}
		merged, err := repository.MergeTaskLinkDetails(cur.Repositories, []repository.LinkInput{
			{URL: "https://github.com/other/ref/issues/7", Role: repository.LinkRoleReference},
			{URL: "https://github.com/example/api/issues/7", Role: repository.LinkRoleReference},
		}, catalog, repository.LinkProvenanceUnbound)
		if err != nil || len(merged) != 3 || repository.CatalogState(merged[2], catalog) != "current" {
			t.Fatalf("expected one bound repo, one unlisted link and one catalog-matched link, got %+v (%v)", merged, err)
		}
		st.memRepoStore.mu.Lock()
		st.memRepoStore.sets[todo.ID] = repository.TaskSet{SchemaVersion: 1, TodoID: todo.ID, Revision: cur.Revision + 1, Repositories: merged}
		st.memRepoStore.mu.Unlock()

		raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{{
			"todo_id": todo.ID, "title": todo.Title, "prompt": "Work on web", "machine": "box",
			"cwd": "/code/app", "workspace": "new", "permission": "bypassPermissions",
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.toolTaskPlan(ctx, "dispatch-chat", raw); err != nil {
			t.Fatal(err)
		}
		plan := readonlyFeedPlan(t, h.s, "dispatch-chat")
		if _, err := h.s.startPlan(ctx, plan.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "catalog repo with sibling links", func() bool {
			got, ok := h.s.todoNow(todo.ID)
			return ok && (len(got.Agents) == 1 || got.StartError != "")
		})
		h.mu.Lock()
		prepared := h.lastPrepare
		h.mu.Unlock()
		repos := prepared.Plan.Source.Repositories.Repositories
		if prepared.Plan.Source.Layout != repository.LayoutRoot || len(repos) != 1 || repos[0].RepoID != "repo_web" {
			t.Fatalf("expected only catalog repo_web in root layout, got layout=%q repos=%+v", prepared.Plan.Source.Layout, repos)
		}
	})
}

func TestDriftedDispatchReplacesWorkspaceOnRetryAndContinuation(t *testing.T) {
	testkit.Slow(t, "a new migrated database and service for each of 25 cases")
	for _, tc := range []struct {
		name          string
		retry         bool
		reuseTodo     bool
		expectedOnly  bool
		oldLive       bool
		clean         bool
		defaultBranch bool
		cancelled     bool
		dirty         bool
		crossHost     bool
		failed        bool
		refusal       string
	}{
		{name: "retry frozen operation", retry: true},
		{name: "continues with a different branch"},
		{name: "continues cannot release a live launch", oldLive: true},
		{name: "clean continuation default branch", clean: true, defaultBranch: true},
		{name: "clean continuation new branch", clean: true},
		{name: "clean continuation live owner", clean: true, oldLive: true},
		{name: "clean reuse todo default branch", clean: true, reuseTodo: true, defaultBranch: true},
		{name: "clean reuse todo live owner", clean: true, reuseTodo: true, defaultBranch: true, oldLive: true},
		{name: "clean continuation expected session stopped", clean: true, expectedOnly: true, defaultBranch: true},
		{name: "clean continuation expected session live", clean: true, expectedOnly: true, defaultBranch: true, oldLive: true},
		{name: "cancelled clean continuation", clean: true, cancelled: true, defaultBranch: true},
		{name: "cancelled clean new branch", clean: true, cancelled: true},
		{name: "cancelled live owner", clean: true, cancelled: true, oldLive: true},
		{name: "dirty continuation preserves ownership", clean: true, dirty: true},
		{name: "cross host clean continuation", crossHost: true, clean: true, defaultBranch: true},
		{name: "cross host clean reuse todo", crossHost: true, clean: true, reuseTodo: true},
		{name: "cross host clean failed head", crossHost: true, clean: true, failed: true},
		{name: "cross host clean cancelled head", crossHost: true, clean: true, cancelled: true},
		{name: "cross host dirty checkout", crossHost: true, clean: true, dirty: true, refusal: "worktree_dirty"},
		{name: "cross host missing checkout", crossHost: true, refusal: "workspace_drift"},
		{name: "cross host live launch", crossHost: true, clean: true, oldLive: true, refusal: "worktree_in_use"},
		{name: "cross host unreachable source", crossHost: true, clean: true, refusal: "operation_unknown"},
		{name: "cross host older source", crossHost: true, clean: true, refusal: "operation_unknown"},
		{name: "cross host unconfirmed launch", crossHost: true, clean: true, refusal: "worktree_in_use"},
		{name: "cross host concurrent claim", crossHost: true, clean: true, refusal: "operation_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			database := managerDB(t)
			st := repositorystore.New(database)
			h := newWorkspaceTestHarness(t, st)
			destination := "box"
			if tc.crossHost {
				destination = "other-box"
				h.f.sessions[destination] = nil
				h.f.devices = append(h.f.devices, Device{ID: destination, Name: destination, Home: "/home/example", Reachable: true, ClaudeVersion: "2.1.0"})
			}
			h.f.nodes["task.workspace.capabilities"] = func(string, json.RawMessage) (any, error) {
				return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true, LocalGit: true}, nil
			}
			sourceRepo := repositorywire.PreparationRepository{
				RepoID: "local", DirectoryAlias: "app", RequestedRef: repository.RequestedRef{Kind: "branch", Value: "main"},
				Local: &repositorywire.LocalCheckout{CommonDir: "/code/app/.git", Commit: strings.Repeat("a", 40)},
			}
			h.f.nodes[taskworkspace.LocalSourceMethod] = func(string, json.RawMessage) (any, error) {
				return taskworkspace.LocalSource{Repository: &sourceRepo}, nil
			}

			const chat, oldPlan, oldUse = "dispatch-chat", "plan_original", "launch_previous"
			todo, err := h.s.createTodo(ctx, "Recover a task", "Complete the task", chat, oldPlan)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := repositorywire.LocalSnapshot(h.s.managerIdentity(), todo.ID, sourceRepo)
			if err != nil {
				t.Fatal(err)
			}
			src := workspacenaming.Source{Manager: h.s.managerIdentity(), TodoID: todo.ID, Title: todo.Title, MachineID: "box",
				PlannedAt: time.Now(), Layout: repository.LayoutRoot, Rules: workspacenaming.Defaults(), Repositories: snapshot}
			view := workspacenaming.Resolve(src, workspacenaming.NodeContext{Home: "/home/example"})
			if view.Plan == nil {
				t.Fatal(view.Diagnostics)
			}
			task := PlanTask{TodoID: todo.ID, Title: todo.Title, Prompt: todo.Notes, Machine: "box",
				Launcher: "claude", Permission: "bypassPermissions", planID: oldPlan, Workspace: &TaskWorkspace{Mode: workspaceNew}}
			op := task.dispatchedWorkspaceOperationID()
			if _, err := st.SaveWorkspaceNamingPlan(ctx, todo.ID, op, 0, *view.Plan); err != nil {
				t.Fatal(err)
			}
			applySavedBackendPlan(&task, view.Plan, op)
			p := &TaskPlan{ID: oldPlan, Conversation: chat, State: planStarted, Tasks: []PlanTask{task},
				CreatedAt: time.Now(), UpdatedAt: time.Now()}
			if err := h.s.savePlan(ctx, p); err != nil {
				t.Fatal(err)
			}
			prepared, err := h.s.managedWorkspace().Prepare(ctx, todo.ID, op)
			if err != nil || prepared.State != "ready" {
				t.Fatal("prepare old workspace", prepared, err)
			}
			use, err := h.s.managedWorkspace().Acquire(ctx, todo.ID, op, oldUse)
			if err != nil {
				t.Fatal(err)
			}
			if tc.cancelled {
				if _, err := st.MutateTaskWorkspace(ctx, todo.ID, op, use.Revision, "cancel", ""); err != nil {
					t.Fatal(err)
				}
				h.mu.Lock()
				h.physical[op].State = "cancelled"
				h.mu.Unlock()
			}
			drift := taskworkspace.Failure("workspace_drift", "inspect", op, "local", prepared.Plan.RootPath)
			h.mu.Lock()
			if !tc.clean {
				h.physical[op].Error = drift
			}
			h.physical[op].Repositories[0].Dirty = tc.dirty
			if tc.expectedOnly {
				h.physical[op].Launch = &taskworkspace.Launch{UseID: oldUse, ExpectedSessionID: "previous-agent", TaskDispatch: true}
			} else {
				h.physical[op].Launch = &taskworkspace.Launch{UseID: oldUse, SessionID: "previous-agent", TaskDispatch: true}
			}
			if tc.name == "cross host unconfirmed launch" {
				h.physical[op].Launch.SessionID = ""
			}
			if tc.crossHost {
				h.physical[op].Uses = []string{oldUse}
			}
			h.mu.Unlock()
			if tc.crossHost {
				inspect := h.f.nodes["task.workspace.inspect"]
				h.f.nodes["task.workspace.inspect"] = func(machine string, raw json.RawMessage) (any, error) {
					var req taskworkspace.Request
					if err := json.Unmarshal(raw, &req); err != nil {
						return nil, err
					}
					answer, err := inspect(machine, raw)
					if err != nil || req.OperationID != op {
						return answer, err
					}
					if machine != "box" {
						t.Errorf("source inspection sent to %q", machine)
					}
					if tc.name == "cross host unreachable source" {
						return nil, errors.New("source disconnected")
					}
					observed := answer.(taskworkspace.Record)
					observed.IdleChecked = req.CheckIdle && tc.name != "cross host older source"
					if tc.name == "cross host concurrent claim" && req.CheckIdle && len(observed.Uses) == 0 {
						if _, err := st.MutateTaskWorkspace(ctx, todo.ID, op, 0, "acquire", "launch_concurrent"); err != nil {
							t.Errorf("reserve concurrent use: %v", err)
						}
					}
					return observed, nil
				}
				for _, method := range []string{"task.workspace.cancel", "task.workspace.cleanup"} {
					h.f.nodes[method] = func(machine string, raw json.RawMessage) (any, error) {
						t.Errorf("unexpected source mutation by %s on %s: %s", method, machine, raw)
						return nil, errors.New("unexpected workspace mutation")
					}
				}
			}
			release := h.f.nodes["task.workspace.release"]
			h.f.nodes["task.workspace.release"] = func(machine string, raw json.RawMessage) (any, error) {
				if tc.crossHost && machine != "box" {
					t.Errorf("source release sent to %q", machine)
				}
				if tc.oldLive {
					observed := *h.physical[op]
					observed.Error = taskworkspace.Failure("worktree_in_use", "release", op, "", "")
					return observed, nil
				}
				h.mu.Lock()
				h.physical[op].Error = nil
				h.physical[op].Uses = nil
				h.mu.Unlock()
				return release(machine, raw)
			}
			if tc.retry || tc.failed {
				use.State, use.Error = "failed", drift
				if _, err := st.SaveTaskWorkspaceResult(ctx, todo.ID, op, use.Revision, *use); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.s.failTodo(ctx, todo.ID, drift.Error()); err != nil {
				t.Fatal(err)
			}
			if tc.retry {
				if _, err := h.s.retryTask(ctx, todo.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				var workspace any = map[string]any{"new": map[string]any{"branch": "topic/replacement"}}
				if tc.defaultBranch {
					workspace = "new"
				}
				entry := map[string]any{
					"title": todo.Title, "prompt": todo.Notes, "machine": destination, "cwd": "/code/app",
					"readonly": true, "workspace": workspace,
				}
				if tc.reuseTodo {
					entry["todo_id"] = todo.ID
				} else {
					entry["continues"] = todo.ID
					entry["continues_why"] = "The previous checkout drifted"
				}
				raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{entry}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.s.toolTaskPlan(ctx, chat, raw); err != nil {
					t.Fatal(err)
				}
			}
			waitFor(t, "the start outcome", func() bool {
				todo, ok := h.s.todoNow(todo.ID)
				if !ok {
					return false
				}
				if tc.refusal != "" {
					return strings.Contains(todo.StartError, tc.refusal)
				}
				return len(todo.Agents) == 1 || tc.oldLive && strings.Contains(todo.StartError, "worktree_in_use") || tc.dirty && strings.Contains(todo.StartError, "operation_conflict")
			})
			head, err := st.TaskWorkspace(ctx, todo.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			prior, err := st.TaskWorkspace(ctx, todo.ID, op)
			if err != nil {
				t.Fatal(err)
			}
			if tc.crossHost {
				h.mu.Lock()
				source := *h.physical[op]
				prepares, starts := h.prepareCalls, h.startCalls
				h.mu.Unlock()
				if source.State == "removed" || source.Repositories[0].Removed {
					t.Fatalf("source checkout was removed: %+v", source)
				}
				if tc.refusal != "" {
					if head.OperationID != op || len(prior.Uses) != 1 || prepares != 1 || starts != 0 {
						t.Fatalf("refused move changed ownership: head=%+v prior=%+v prepares=%d starts=%d", head, prior, prepares, starts)
					}
					return
				}
				if head.Plan.Source.MachineID != destination || source.Plan.Source.MachineID != "box" ||
					head.WorkspaceID == prior.WorkspaceID || len(source.Uses) != 0 || source.Launch != nil || prepares != 2 || starts != 1 {
					t.Fatalf("move did not create an independent workspace: head=%+v source=%+v prepares=%d starts=%d", head, source, prepares, starts)
				}
			}
			if tc.oldLive || tc.dirty {
				if tc.clean && tc.oldLive {
					errText := todoNow(h.s, todo.ID).StartError
					if !strings.Contains(errText, "previous-agent") || !strings.Contains(errText, op) {
						t.Fatalf("missing owner and recovery guidance: %s", errText)
					}
				}
				if head.OperationID != op || len(prior.Uses) != 1 {
					t.Fatalf("the live launch lost its workspace: head=%+v prior=%+v", head, prior)
				}
				return
			}
			if head.OperationID == op || head.Plan.RootPath == prior.Plan.RootPath || head.State != "ready" ||
				prior.State != "cancelled" || len(prior.Uses) != 0 || head.PreviousOperationID != "" {
				t.Fatalf("workspace was not safely replaced: head=%+v prior=%+v", head, prior)
			}
			agent := todoNow(h.s, todo.ID).Agents[0]
			if agent.Cwd != head.Plan.RootPath || !strings.Contains(agent.Cwd, "-retry-") {
				t.Fatalf("agent did not start in the fresh checkout: %+v", agent)
			}
			if !tc.retry && !tc.defaultBranch && head.Repositories[0].TaskBranch != "topic/replacement" {
				t.Fatalf("continuation lost the requested branch: %+v", head.Repositories)
			}
			if tc.retry && head.Repositories[0].TaskBranch == prior.Repositories[0].TaskBranch {
				t.Fatal("automatic recovery reused the previous branch")
			}
		})
	}
}
