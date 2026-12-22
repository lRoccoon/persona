//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func workspacePlan(t *testing.T, s *Service, choice string) *TaskPlan {
	t.Helper()
	args := `{"tasks":[{"title":"Fix login","prompt":"Fix login and add tests","machine":"box","cwd":"/code/app","permission":"bypassPermissions"`
	if choice != "" {
		args += `,"workspace":` + choice
	}
	_, err := s.toolTaskPlan(context.Background(), "workspace-chat", json.RawMessage(args+`}]}`))
	mustDo(t, err)
	return readonlyFeedPlan(t, s, "workspace-chat")
}

func TestTaskWorkspaceNewUsesEngineOnOlderNodeAndPersistsActualCwd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		f.nodes["task.workspace.capabilities"] = func(string, json.RawMessage) (any, error) {
			return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true}, nil
		}
		p := workspacePlan(t, s, `"new"`)
		require(t, len(f.starts) == 0, "preview started an agent")
		p, err := s.startPlan(context.Background(), p.ID, nil, false)
		mustDo(t, err)
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		wantBranch := "task/" + p.Tasks[0].TodoID
		require(t, len(f.worktrees) >= 2, "task did not use the machine engine: %v", f.worktrees)
		create := f.worktrees[len(f.worktrees)-1]
		if create["branch"] != wantBranch || len(f.starts) != 1 || f.starts[0]["workspace_id"] != "ws-new" || f.starts[0]["reopen_worktree_workspace"] != true {
			t.Fatalf("create=%v starts=%v; want branch %s", create, f.starts, wantBranch)
		}
		path := create["path"].(string)
		if !strings.HasPrefix(path, "/wt/app/") || saved.Tasks[0].Cwd != path || onlyTodo(s).Agents[0].Cwd != path {
			t.Fatalf("actual path lost: plan=%+v todo=%+v", saved, onlyTodo(s))
		}
	})
}

func TestTaskWorkspaceCreateFailureStartsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		f.failWorktree = errors.New("branch already checked out")
		p := workspacePlan(t, s, `"new"`)
		_, err := s.startPlan(context.Background(), p.ID, nil, false)
		mustDo(t, err)
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		if len(f.starts) != 0 || !strings.Contains(saved.Tasks[0].Error, "branch already checked out") || onlyTodo(s).StartError == "" {
			t.Fatalf("failed creation was not a dispatch failure: starts=%v plan=%+v", f.starts, saved)
		}
	})
}

func engineIdentity(_ string, raw json.RawMessage) (any, error) {
	var in proto.GitIdentityParams
	if err := json.Unmarshal(raw, &in); err != nil || !in.IdentityOnly {
		return nil, errors.New("expected identity probe")
	}
	return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: in.Cwd, Root: in.Cwd, CommonDir: "/code/app/.git", CommonDirFingerprint: "1:2"}, nil
}

func TestTaskWorkspaceConfirmedEngineSourceDrift(t *testing.T) {
	for _, action := range []string{"create", "reuse"} {
		for _, drift := range []string{"replace", "symlink"} {
			t.Run(action+"/"+drift, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s, f := workspaceTaskService(t)
					ctx := ownerStart(t.Context())
					changed := false
					f.nodes[proto.MethodGitStatus] = func(m string, raw json.RawMessage) (any, error) {
						out, err := engineIdentity(m, raw)
						if !changed || err != nil {
							return out, err
						}
						id := out.(proto.RepositoryIdentity)
						if drift == "symlink" {
							id.Cwd, id.Root, id.CommonDir = "/other", "/other", "/other/.git"
						} else {
							id.CommonDirFingerprint = "1:3"
						}
						return id, nil
					}
					f.nodes[DeviceWorktreePrepare] = ownBranchPrepare(func(branch string) (map[string]any, error) {
						if action == "create" {
							return nil, nil
						}
						changed = true
						return map[string]any{"branch": branch, "path": "/wt/app/retained"}, nil
					})
					f.nodes[DeviceWorktreeCreate] = func(string, json.RawMessage) (any, error) {
						changed = true
						return proto.WorktreeCreateResult{Path: "/wt/app/new", Branch: "fix/login"}, nil
					}
					p := workspacePlan(t, s, `{"new":{"branch":"fix/login"}}`)
					review, err := s.reviewPlanPermissions(ctx, p, nil, planStartOptions{})
					mustDo(t, err)
					mustDo(t, s.confirmPlanPermissions(ctx, p, nil, &planStartOptions{permissions: review.Review().Permissions}))
					_, _, err = s.startTaskAgent(ctx, &p.Tasks[0], false)
					synctest.Wait()
					require(t, changed && errors.Is(err, permconfirm.ErrExecutionPermissionChanged) && len(f.starts) == 0, "changed=%v err=%v starts=%v", changed, err, f.starts)
				})
			})
		}
	}
}

func TestTaskWorkspaceUsesReturnedEnginePathNotPreview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		f.nodes[proto.MethodGitStatus] = engineIdentity
		f.nodes[DeviceWorktreeCreate] = func(_ string, raw json.RawMessage) (any, error) {
			var in struct{ Branch string }
			_ = json.Unmarshal(raw, &in)
			return proto.WorktreeCreateResult{Path: "/engine/actual-checkout", Branch: in.Branch, WorkspaceID: "engine-id"}, nil
		}
		p := workspacePlan(t, s, `"new"`)
		ctx := ownerStart(t.Context())
		review, err := s.reviewPlanPermissions(ctx, p, nil, planStartOptions{})
		mustDo(t, err)
		perms := review.Review().Permissions
		require(t, len(perms) == 1 && perms[0].Workspace != "/engine/actual-checkout", "preview %+v", perms)
		_, err = s.startPlanWithOptions(ctx, p.ID, nil, false, planStartOptions{permissions: perms})
		mustDo(t, err)
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		task := saved.Tasks[0]
		require(t, len(f.starts) == 1 && task.Cwd == "/engine/actual-checkout" && onlyTodo(s).Agents[0].Cwd == task.Cwd && f.starts[0]["cwd"] == task.Cwd && f.starts[0]["workspace_id"] == "engine-id", "engine answer lost: %+v", task)
		for _, params := range []map[string]any{{"cwd": perms[0].Workspace, "permission_mode": perms[0].Effective}, {"cwd": task.Cwd, "permission_mode": "other"}} {
			require(t, errors.Is(task.checkReplacementParams(params), permconfirm.ErrExecutionPermissionChanged), "accepted drift: %v", params)
		}
	})
}

func TestTaskWorkspaceOwnershipIsMachineLocalAndOnlyActiveLinks(t *testing.T) {
	s, _ := workspaceTaskService(t)
	ctx := context.Background()
	owner, _ := s.createTodo(ctx, "Writer", "", "other-chat", "")
	if err := s.linkTodoAgent(ctx, owner.ID, "box", "writer", "", "/code/app", ""); err != nil {
		t.Fatal(err)
	}
	if s.taskWorkspaceOwner(ctx, "another-machine", "/code/app", "") != nil ||
		s.taskWorkspaceOwner(ctx, "box", "/code/other", "") != nil ||
		s.taskWorkspaceOwner(ctx, "box", "/code/app", owner.ID) != nil {
		t.Fatal("ownership leaked across machine, path, or the same task")
	}
	if s.taskWorkspaceOwner(ctx, "box", "/code/app/", "") == nil {
		t.Fatal("active canonical path was not occupied")
	}
	s.todos.mu.Lock()
	s.todos.todos[owner.ID].Agents[0].ReleasedAt = &owner.CreatedAt
	s.todos.mu.Unlock()
	if s.taskWorkspaceOwner(ctx, "box", "/code/app", "") != nil {
		t.Fatal("released task still occupies the checkout")
	}
}

func TestTaskWorkspaceExistingBusyRefusesWithOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		ctx := context.Background()
		owner, err := s.createTodo(ctx, "Existing writer", "", "other-chat", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.linkTodoAgent(ctx, owner.ID, "box", "writer", owner.Title, "/code/app", ""); err != nil {
			t.Fatal(err)
		}
		p := workspacePlan(t, s, `{"existing":"/code/app/"}`)
		_, err = s.startPlan(ctx, p.ID, nil, false)
		synctest.Wait()
		saved, _ := s.loadPlan(ctx, p.ID)
		reason := saved.Tasks[0].Error
		if err != nil {
			reason = err.Error()
		}
		if len(f.starts) != 0 || !strings.Contains(reason, owner.ID) || !strings.Contains(reason, owner.Title) {
			t.Fatalf("busy workspace was not refused with owner: err=%v plan=%+v starts=%v", err, saved, f.starts)
		}
	})
}

func TestTaskWorkspaceNoneDoesNotCreate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		p := workspacePlan(t, s, `"none"`)
		if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(f.worktrees) != 0 || len(f.starts) != 1 || f.starts[0]["cwd"] != "/code/app" {
			t.Fatalf("none created a workspace: %v %v", f.worktrees, f.starts)
		}
	})
}

func TestTaskWorkspaceDefaultsAndPreference(t *testing.T) {
	for _, tc := range []struct {
		name, preference, explicit, want string
		readonly, git, busy              bool
	}{
		{name: "default reuses free cwd", git: true, want: `"existing":"/code/app"`},
		{name: "prefer new isolates", preference: preferNew, git: true, want: `"workspace":"new"`},
		{name: "busy defaults new", git: true, busy: true, want: `"workspace":"new"`},
		{name: "readonly wins preference", preference: preferNew, git: true, readonly: true, want: `"workspace":"none"`},
		{name: "non git needs none", preference: preferNew, want: `"workspace":"none"`},
		{name: "explicit existing wins", preference: preferNew, git: true, explicit: `{"existing":"/code/other"}`, want: `"existing":"/code/other"`},
		{name: "explicit none wins", preference: preferNew, git: true, explicit: `"none"`, want: `"workspace":"none"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := workspaceTaskService(t)
			ctx := context.Background()
			if tc.preference != "" {
				setSettings(t, s, func(v *Settings) { v.TaskWorkspacePreference = tc.preference })
			}
			if !tc.git {
				f.nodes["worktree.status"] = func(string, json.RawMessage) (any, error) { return proto.WorktreeStatus{}, nil }
			}
			if tc.busy {
				owner, _ := s.createTodo(ctx, "writer", "", "owner-chat", "")
				if err := s.linkTodoAgent(ctx, owner.ID, "box", "writer", "", "/code/app", ""); err != nil {
					t.Fatal(err)
				}
			}
			task := PlanTask{Machine: "box", Cwd: "/code/app", Readonly: tc.readonly}
			if tc.explicit != "" {
				if err := json.Unmarshal([]byte(tc.explicit), &task.Workspace); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.resolveTaskWorkspace(ctx, &task); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(task)
			if !strings.Contains(string(raw), tc.want) {
				t.Fatalf("got %s, want %s", raw, tc.want)
			}
		})
	}
}

func TestTaskWorkspacePreferenceIsRecheckedWhenDispatching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		p := workspacePlan(t, s, "")
		if p.Tasks[0].Workspace.Mode != workspaceExisting {
			t.Fatal("default preference did not reuse the free checkout")
		}
		setSettings(t, s, func(v *Settings) { v.TaskWorkspacePreference = preferNew })
		if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		if !saved.Tasks[0].WorkspaceResolved.Created || len(f.starts) != 1 || f.starts[0]["cwd"] == "/code/app" {
			t.Fatalf("dispatch ignored the saved preference: plan=%+v starts=%v", saved, f.starts)
		}
	})
}

func TestTaskWorkspaceExistingCatalogIDsAndCanonicalPath(t *testing.T) {
	for _, id := range []string{"ws-one", qualifyWorkspace("box", proto.Workspace{ID: "ws-one", Source: "herdr", SourceID: "ws-one"}).ID} {
		t.Run(id, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := workspaceTaskService(t)
				p := workspacePlan(t, s, `{"existing":"`+id+`"}`)
				if p.Tasks[0].WorkspaceResolved.Path != "/code/other" {
					t.Fatalf("catalog ID did not resolve: %+v", p.Tasks[0])
				}
				if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if len(f.starts) != 1 || f.starts[0]["cwd"] != "/code/other" || f.starts[0]["workspace_id"] != "ws-one" {
					t.Fatalf("catalog selection lost: %v", f.starts)
				}
				if len(f.worktrees) != 0 {
					t.Fatalf("existing created a tree: %v", f.worktrees)
				}
			})
		})
	}
}

func TestTaskWorkspacePreviewEditsAreReadOnlyAndServerOwned(t *testing.T) {
	s, f := workspaceTaskService(t)
	p := workspacePlan(t, s, `"none"`)
	body := `{"tasks":[{"workspace":{"new":{"branch":"fix/Login"}},"reserved_todo_id":"forged","workspace_resolved":{"path":"/forged","created":true}}]}`
	w := request(s, http.MethodPost, "/api/v1/task-plans/"+p.ID+"/workspace-preview", body)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"path":"/wt/app/fix-login"`) || strings.Contains(w.Body.String(), "forged") {
		t.Fatalf("preview = %d %s", w.Code, w.Body.String())
	}
	saved, _ := s.loadPlan(context.Background(), p.ID)
	if saved.Tasks[0].Workspace.Mode != workspaceNone || len(f.starts) != 0 {
		t.Fatalf("preview mutated plan: %+v starts=%v", saved, f.starts)
	}
	require(t, countCreates(f) == 0, "preview created a workspace: %v", f.worktrees)
	for _, choice := range []string{`"invalid"`, `{}`, `{"existing":""}`, `{"existing":"x","new":{}}`} {
		w := request(s, http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", `{"tasks":[{"workspace":`+choice+`}]}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", choice, w.Code, w.Body.String())
		}
	}
}

func TestTaskWorkspaceRetryKeepsCreatedCheckout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		f.nodes[proto.MethodGitStatus] = engineIdentity
		f.failStart = errors.New("launcher failed")
		p := workspacePlan(t, s, `{"new":{"branch":"fix/Login"}}`)
		ctx := ownerStart(t.Context())
		review, err := s.reviewPlanPermissions(ctx, p, nil, planStartOptions{})
		mustDo(t, err)
		_, err = s.startPlanWithOptions(ctx, p.ID, nil, false, planStartOptions{permissions: review.Review().Permissions})
		mustDo(t, err)
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		require(t, saved.Tasks[0].WorkspaceResolved.Created && saved.Tasks[0].PermissionConfirmation != nil, "missing confirmed checkout: %+v", saved)
		f.failStart = nil
		_, err = s.retryTask(ctx, saved.Tasks[0].TodoID)
		mustDo(t, err)
		synctest.Wait()
		creates := countCreates(f)
		if creates != 1 || len(f.starts) != 2 || f.starts[1]["cwd"] != "/wt/app/fix-login" || len(onlyTodo(s).Agents) != 1 {
			t.Fatalf("retry made another checkout or lost cwd: creates=%d starts=%v", creates, f.starts)
		}
	})
}

func TestTaskWorkspaceConcurrentExistingStartsCannotBothWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		args := `{"tasks":[
			{"title":"Writer one","prompt":"Write one","machine":"box","cwd":"/code/app","permission":"bypassPermissions","workspace":{"existing":"/code/app"}},
			{"title":"Writer two","prompt":"Write two","machine":"box","cwd":"/code/app","permission":"bypassPermissions","workspace":{"existing":"/code/app"}}
		]}`
		if _, err := s.toolTaskPlan(context.Background(), "workspace-chat", json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
		p := readonlyFeedPlan(t, s, "workspace-chat")
		if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		failures := 0
		for _, task := range saved.Tasks {
			if strings.Contains(task.Error, "occupied by task") {
				failures++
			}
		}
		if failures != 1 || len(f.starts) != 1 {
			t.Fatalf("writers were not serialized: starts=%v plan=%+v", f.starts, saved)
		}
	})
}

func TestTaskWorkspaceSettingsHTTPAndApproval(t *testing.T) {
	s, f := workspaceTaskService(t)
	f.settings = nil
	s = newTestService(t, f)
	if s.view(context.Background(), false).TaskWorkspacePreference != preferExisting {
		t.Fatal("default is not prefer-existing")
	}
	for _, v := range []string{preferNew, preferExisting} {
		w := request(s, http.MethodPut, "/api/v1/assistant", `{"task_workspace_preference":"`+v+`"}`)
		if w.Code != http.StatusOK || s.taskWorkspacePreference(context.Background()) != v {
			t.Fatalf("PUT %s: %d %s", v, w.Code, w.Body.String())
		}
	}
	w := request(s, http.MethodPut, "/api/v1/assistant", `{"task_workspace_preference":"invented-root"}`)
	if w.Code != http.StatusBadRequest || s.taskWorkspacePreference(context.Background()) != preferExisting {
		t.Fatalf("invalid preference changed settings: %d %s", w.Code, w.Body.String())
	}
	change, err := s.setTaskWorkspacePreference(context.Background(), json.RawMessage(`"prefer-new"`))
	if err != nil {
		t.Fatal(err)
	}
	if s.taskWorkspacePreference(context.Background()) != preferExisting {
		t.Fatal("tool changed preference before approval")
	}
	if _, err := change.apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	task := PlanTask{Machine: "box", Cwd: "/code/app"}
	if err := s.resolveTaskWorkspace(context.Background(), &task); err != nil || task.Workspace.Mode != workspaceNew {
		t.Fatalf("saved preference did not affect dispatch: %+v, %v", task, err)
	}
}

// cannotPrepare is the node's answer to worktree.prepare on an engine without checkouts, as it crosses the wire:
// the default engine is a runtime such as Paseo (no terminal host on the node) or a host without checkout support.
func cannotPrepare(kind string) error {
	return &rpc.Error{Code: "worktree_unsupported", Message: "unsupported: " + kind + " cannot do this"}
}

// busyCwdService is a machine whose worktree.prepare answers prepareErr (nil: it prepares checkouts), with /code/app
// already written in by another task.
func busyCwdService(t *testing.T, prepareErr error) (*Service, *fakeHub) {
	t.Helper()
	s, f := workspaceTaskService(t)
	if prepareErr != nil {
		f.nodes[DeviceWorktreePrepare] = func(string, json.RawMessage) (any, error) { return nil, prepareErr }
	}
	owner, err := s.createTodo(context.Background(), "Other writer", "", "other-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(context.Background(), owner.ID, "box", "writer", owner.Title, "/code/app", ""); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func TestTaskWorkspaceInferredFallsBackToCwdWhenEngineCannotPrepare(t *testing.T) {
	for _, kind := range []string{"paseo", "herdr-core"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := busyCwdService(t, cannotPrepare(kind))
				p := workspacePlan(t, s, "")
				if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				saved, _ := s.loadPlan(context.Background(), p.ID)
				task := saved.Tasks[0]
				if task.Error != "" || len(f.starts) != 1 || f.starts[0]["cwd"] != "/code/app" {
					t.Fatalf("inferred task did not start in its cwd: error=%q starts=%v", task.Error, f.starts)
				}
				if task.Workspace.Mode != workspaceNone || task.WorkspaceResolved == nil || !task.WorkspaceResolved.Shared ||
					task.WorkspaceResolved.Path != "/code/app" || task.WorkspaceResolved.Created {
					t.Fatalf("fallback not recorded as a shared cwd: workspace=%+v resolved=%+v", task.Workspace, task.WorkspaceResolved)
				}
				for _, call := range f.worktrees {
					if call["method"] == DeviceWorktreeCreate {
						t.Fatalf("created a checkout on an engine that cannot: %v", f.worktrees)
					}
				}
			})
		})
	}
}

func TestTaskWorkspaceSharedFallbackPersistsWhenBusyAppearsAtAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		f.nodes[DeviceWorktreePrepare] = func(string, json.RawMessage) (any, error) {
			return nil, cannotPrepare("paseo")
		}
		args := `{"tasks":[
			{"title":"Writer one","prompt":"Write one","machine":"box","cwd":"/code/app","permission":"bypassPermissions"},
			{"title":"Writer two","prompt":"Write two","machine":"box","cwd":"/code/app","permission":"bypassPermissions"}
		]}`
		if _, err := s.toolTaskPlan(context.Background(), "workspace-chat", json.RawMessage(args)); err != nil {
			t.Fatal(err)
		}
		p := readonlyFeedPlan(t, s, "workspace-chat")
		if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		if len(f.starts) != 2 {
			t.Fatalf("starts=%v", f.starts)
		}
		shared := 0
		for i, task := range saved.Tasks {
			t.Logf("saved task %d: mode=%s resolved=%+v", i, task.Workspace.Mode, task.WorkspaceResolved)
			if task.WorkspaceResolved != nil && task.WorkspaceResolved.Shared {
				shared++
				if task.Workspace.Mode != workspaceNone {
					t.Fatalf("shared task is not none: %+v", task)
				}
			}
		}
		if shared != 1 {
			t.Fatalf("one task actually shared the cwd, but saved plans mark %d shared: tasks=%+v", shared, saved.Tasks)
		}
	})
}

func TestTaskWorkspaceInferredPreferNewFallsBackToFreeCwd(t *testing.T) {
	s, f := workspaceTaskService(t)
	f.nodes[DeviceWorktreePrepare] = func(string, json.RawMessage) (any, error) { return nil, cannotPrepare("paseo") }
	setSettings(t, s, func(v *Settings) { v.TaskWorkspacePreference = preferNew })
	task := PlanTask{Machine: "box", Cwd: "/code/app"}
	if err := s.resolveTaskWorkspace(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	if task.Workspace.Mode != workspaceExisting || task.Workspace.Existing != "/code/app" ||
		task.WorkspaceResolved.Path != "/code/app" || task.WorkspaceResolved.Shared {
		t.Fatalf("free cwd not reused: workspace=%+v resolved=%+v", task.Workspace, task.WorkspaceResolved)
	}
}

// Only the node's "cannot" code falls back: any other failure to prepare (a host missing from the machine, an old node
// that sends no code) still stops the task rather than silently sharing a directory.
func TestTaskWorkspaceInferredOtherPrepareFailuresStillFail(t *testing.T) {
	for _, prepareErr := range []error{errors.New("no orca host on this machine"), errors.New("unsupported: herdr-core cannot do this")} {
		s, f := workspaceTaskService(t)
		f.nodes[DeviceWorktreePrepare] = func(string, json.RawMessage) (any, error) { return nil, prepareErr }
		setSettings(t, s, func(v *Settings) { v.TaskWorkspacePreference = preferNew })
		task := PlanTask{Machine: "box", Cwd: "/code/app"}
		if err := s.resolveTaskWorkspace(context.Background(), &task); err == nil || !strings.Contains(err.Error(), prepareErr.Error()) {
			t.Fatalf("%v: fell back instead of failing: err=%v workspace=%+v", prepareErr, err, task.Workspace)
		}
	}
}

func TestTaskWorkspaceExplicitNewStillFailsWhenEngineCannotPrepare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := busyCwdService(t, cannotPrepare("paseo"))
		args := `{"tasks":[{"title":"Fix login","prompt":"Fix login and add tests","machine":"box","cwd":"/code/app","permission":"bypassPermissions","workspace":"new"}]}`
		_, err := s.toolTaskPlan(context.Background(), "workspace-chat", json.RawMessage(args))
		reason := ""
		if err != nil {
			reason = err.Error()
		} else {
			p := readonlyFeedPlan(t, s, "workspace-chat")
			if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
				reason = err.Error()
			}
			synctest.Wait()
			saved, _ := s.loadPlan(context.Background(), p.ID)
			reason += saved.Tasks[0].Error
		}
		if len(f.starts) != 0 || !strings.Contains(reason, "unsupported: paseo cannot do this") {
			t.Fatalf("explicit new did not refuse: reason=%q starts=%v", reason, f.starts)
		}
	})
}

func TestTaskWorkspaceInferredBusyStillCreatesWhenEngineCanPrepare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := busyCwdService(t, nil)
		p := workspacePlan(t, s, "")
		if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		task := saved.Tasks[0]
		if task.Workspace.Mode != workspaceNew || !task.WorkspaceResolved.Created || task.WorkspaceResolved.Shared ||
			!strings.HasPrefix(task.WorkspaceResolved.Path, "/wt/app/") || len(f.starts) != 1 || f.starts[0]["cwd"] != task.WorkspaceResolved.Path {
			t.Fatalf("supported engine lost its new checkout: workspace=%+v resolved=%+v starts=%v", task.Workspace, task.WorkspaceResolved, f.starts)
		}
	})
}

// noCommits is the node's answer to worktree.prepare in a repository nobody has committed to (#5548).
func noCommits() error {
	return &rpc.Error{Code: "worktree_no_commits", Message: "/code/app has no commits yet, so a new worktree cannot be made from it"}
}

// An occupied folder without commits cannot get a checkout: the task is refused with the owner named, never with
// git's "invalid reference", and nothing starts or shares the folder.
func TestTaskWorkspaceInferredBusyWithoutCommitsNamesTheOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := busyCwdService(t, noCommits())
		args := `{"tasks":[{"title":"Fix login","prompt":"Fix login and add tests","machine":"box","cwd":"/code/app","permission":"bypassPermissions"}]}`
		_, err := s.toolTaskPlan(context.Background(), "workspace-chat", json.RawMessage(args))
		reason := ""
		if err != nil {
			reason = err.Error()
		} else {
			p := readonlyFeedPlan(t, s, "workspace-chat")
			if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
				reason = err.Error()
			}
			synctest.Wait()
			saved, _ := s.loadPlan(context.Background(), p.ID)
			reason += saved.Tasks[0].Error
		}
		if len(f.starts) != 0 || !strings.Contains(reason, "is in use by task") || !strings.Contains(reason, "Other writer") ||
			!strings.Contains(reason, "/code/app") || strings.Contains(reason, "invalid reference") {
			t.Fatalf("busy folder without commits: reason=%q starts=%v", reason, f.starts)
		}
	})
}

// A free folder without commits is used as it is, even when new checkouts are preferred.
func TestTaskWorkspaceInferredPreferNewWithoutCommitsUsesFreeCwd(t *testing.T) {
	s, f := workspaceTaskService(t)
	f.nodes[DeviceWorktreePrepare] = func(string, json.RawMessage) (any, error) { return nil, noCommits() }
	setSettings(t, s, func(v *Settings) { v.TaskWorkspacePreference = preferNew })
	task := PlanTask{Machine: "box", Cwd: "/code/app"}
	if err := s.resolveTaskWorkspace(context.Background(), &task); err != nil {
		t.Fatal(err)
	}
	if task.Workspace.Mode != workspaceExisting || task.WorkspaceResolved.Path != "/code/app" ||
		task.WorkspaceResolved.Branch != "" || task.WorkspaceResolved.Shared {
		t.Fatalf("free folder without commits not reused: workspace=%+v resolved=%+v", task.Workspace, task.WorkspaceResolved)
	}
}

func TestTaskWorkspaceExplicitNewWithoutCommitsSaysWhy(t *testing.T) {
	s, f := workspaceTaskService(t)
	f.nodes[DeviceWorktreePrepare] = func(string, json.RawMessage) (any, error) { return nil, noCommits() }
	task := PlanTask{Machine: "box", Cwd: "/code/app", Workspace: &TaskWorkspace{Mode: workspaceNew}}
	err := s.resolveTaskWorkspace(context.Background(), &task)
	if err == nil || !strings.Contains(err.Error(), "a new task workspace cannot be made from it") {
		t.Fatalf("explicit new in a folder without commits: %v", err)
	}
}

// Only the node's "no commits" code falls back to the folder: a failure to look at the repository (git missing or
// timing out, a corrupt HEAD) stops an inferred task instead of quietly reusing the folder.
func TestTaskWorkspaceInferredGitFailureIsNotNoCommits(t *testing.T) {
	s, f := workspaceTaskService(t)
	f.nodes[DeviceWorktreePrepare] = func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Message: "git rev-list: signal: killed"}
	}
	setSettings(t, s, func(v *Settings) { v.TaskWorkspacePreference = preferNew })
	task := PlanTask{Machine: "box", Cwd: "/code/app"}
	if err := s.resolveTaskWorkspace(context.Background(), &task); err == nil || !strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("a git failure fell back instead of failing: err=%v workspace=%+v", err, task.Workspace)
	}
}

// A new plan for a to-do whose earlier start failed (or whose earlier Agent stopped) gets the same task/<todo id>
// branch and checkout path; the checkout that start left is this to-do's own, and is reused when the node finds it
// clean and idle in the checkouts folder (#10365). Explicit branches keep #8357's rules.

// ownBranchPrepare answers worktree.prepare: with branch task/<todo>, existing (made by the fake's create) when
// existing returns one; any other branch is not checked out.
func ownBranchPrepare(existing func(branch string) (map[string]any, error)) nodeAnswer {
	return func(_ string, raw json.RawMessage) (any, error) {
		var in struct{ Branch string }
		_ = json.Unmarshal(raw, &in)
		prep := map[string]any{"root": "/code/app", "repoName": "app", "branch": "main", "path": "/wt/app"}
		if in.Branch != "" && existing != nil {
			at, err := existing(in.Branch)
			if err != nil {
				return nil, err
			}
			if at != nil {
				prep["existing"] = at
			}
		}
		return prep, nil
	}
}

// continuePlan plans a writable task that continues to-do from in a new workspace, and starts it.
func continuePlan(t *testing.T, s *Service, from string) {
	t.Helper()
	args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{"title": "Fix login again", "prompt": "Carry on fixing login",
		"machine": "box", "cwd": "/code/app", "permission": "bypassPermissions", "why": "the repository is on box",
		"workspace": "new", "continues": from, "continues_why": "The first start failed",
		"goal": "login works", "done_when": []string{"a test covers it"}, "expect_minutes": 20}}})
	if _, err := s.toolTaskPlan(context.Background(), "workspace-chat", args); err != nil {
		t.Fatal(err)
	}
	_, plans, err := s.feed(context.Background(), "workspace-chat", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if p.State == planOpen {
			if _, err := s.startPlan(context.Background(), p.ID, nil, false); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("no open plan to start: %v", plans)
}

func countCreates(f *fakeHub) int {
	n := 0
	for _, call := range f.worktrees {
		if call["method"] == DeviceWorktreeCreate {
			n++
		}
	}
	return n
}

func TestTaskWorkspaceOwnBranchContinuesWithUntrackedDrafts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		f.failStart = errors.New("launcher failed")
		p := workspacePlan(t, s, `"new"`)
		_, err := s.startPlan(context.Background(), p.ID, nil, false)
		mustDo(t, err)
		synctest.Wait()
		todo := onlyTodo(s)
		branch, path := "task/"+todo.ID, f.worktrees[len(f.worktrees)-1]["path"].(string)
		if countCreates(f) != 1 || todo.StartError == "" {
			t.Fatalf("fixture: the first start should have made a checkout and failed: %v %+v", f.worktrees, todo)
		}
		asked := ""
		prepare := ownBranchPrepare(func(b string) (map[string]any, error) {
			asked = b
			if b != branch {
				return nil, nil
			}
			return map[string]any{"path": path, "branch": b, "in_checkouts": true}, nil
		})
		f.nodes[DeviceWorktreePrepare] = func(machine string, raw json.RawMessage) (any, error) {
			var in struct {
				Branch         string
				AllowUntracked bool `json:"allow_untracked"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, err
			}
			if in.Branch == branch && !in.AllowUntracked {
				return nil, &rpc.Error{Code: proto.CodeCheckoutDirty, Message: "Untracked draft blocks strict reuse"}
			}
			return prepare(machine, raw)
		}
		f.failStart = nil
		continuePlan(t, s, todo.ID)
		synctest.Wait()
		if asked != branch || countCreates(f) != 1 || len(f.starts) != 2 || f.starts[1]["cwd"] != path {
			t.Fatalf("the leftover was not reused: asked %q creates=%d starts=%v", asked, countCreates(f), f.starts)
		}
		var task PlanTask
		_, plans, _ := s.feed(context.Background(), "workspace-chat", time.Time{})
		for _, p := range plans {
			if p.Tasks[0].Title == "Fix login again" {
				task = p.Tasks[0]
			}
		}
		if r := task.WorkspaceResolved; r == nil || !r.Reused || r.Created || r.Path != path || task.MachinePolicy != machineFixed {
			t.Fatalf("reused checkout not saved truthfully: %+v policy %s", task.WorkspaceResolved, task.MachinePolicy)
		}
	})
}

func TestTaskWorkspaceOwnBranchRefusals(t *testing.T) {
	coded := func(code string, data map[string]string) error {
		b, _ := json.Marshal(data)
		return &rpc.Error{Code: code, Message: code, Data: b}
	}
	for _, tc := range []struct {
		name     string
		existing map[string]any
		err      error
		ownerCwd string
		want     []string
	}{
		{name: "outside the checkouts folder", existing: map[string]any{"path": "/code/app", "in_checkouts": false},
			want: []string{"/code/app", `{"existing": "/code/app"}`, "outside the folder"}},
		{name: "dirty", err: coded(proto.CodeCheckoutDirty, map[string]string{"path": "/wt/app/left", "branch": "b", "files": `"app.txt"`}),
			want: []string{"/wt/app/left", "app.txt", "Commit or stash", "task_retry", "different branch"}},
		{name: "in use", err: coded(proto.CodeCheckoutInUse, map[string]string{"path": "/wt/app/left", "branch": "b", "owner": "writer"}),
			want: []string{"/wt/app/left", "writer"}},
		{name: "unverified", err: coded(proto.CodeCheckoutUnverified, map[string]string{"path": "/wt/app/left", "branch": "b"}),
			want: []string{"/wt/app/left", `{"existing": "/wt/app/left"}`}},
		{name: "another to-do works under it", existing: map[string]any{"path": "/wt/app/left", "in_checkouts": true},
			ownerCwd: "/wt/app/left/sub", want: []string{"Other writer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := workspaceTaskService(t)
				ctx := context.Background()
				if tc.ownerCwd != "" {
					owner, err := s.createTodo(ctx, "Other writer", "", "other-chat", "")
					mustDo(t, err)
					mustDo(t, s.linkTodoAgent(ctx, owner.ID, "box", "writer", owner.Title, tc.ownerCwd, ""))
				}
				f.answerNode(DeviceWorktreePrepare, ownBranchPrepare(func(b string) (map[string]any, error) {
					if tc.err != nil {
						return nil, tc.err
					}
					at := map[string]any{"branch": b}
					for k, v := range tc.existing {
						at[k] = v
					}
					return at, nil
				}))
				p := workspacePlan(t, s, `"new"`)
				_, err := s.startPlan(ctx, p.ID, nil, false)
				mustDo(t, err)
				synctest.Wait()
				saved, _ := s.loadPlan(ctx, p.ID)
				msg := saved.Tasks[0].Error
				if creates := countCreates(f); len(f.starts) != 0 || creates != 0 {
					t.Fatalf("an unusable leftover was taken over or replaced: creates=%d starts=%v", creates, f.starts)
				}
				for _, w := range tc.want {
					if !strings.Contains(msg, w) {
						t.Errorf("refusal %q lacks %q", msg, w)
					}
				}
				if tc.name == "dirty" {
					todo := onlyTodo(s)
					if saved.Tasks[0].ErrorCode != proto.CodeCheckoutDirty || !strings.Contains(todo.StartError, "app.txt") ||
						!strings.Contains(todo.StartError, "task_retry") || !strings.Contains(todo.StartError, "另选分支") {
						t.Fatalf("failed card lost its localized recovery info: %q (code %q)", todo.StartError, saved.Tasks[0].ErrorCode)
					}
				}
			})
		})
	}
}

// A brand-new to-do has no checkout of its branch: the lookup finds none (or an older node ignores the branch) and
// the checkout is made as before, once.
func TestTaskWorkspaceNewTodoBranchStillCreates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		var branches []string
		f.nodes[DeviceWorktreePrepare] = ownBranchPrepare(func(b string) (map[string]any, error) {
			branches = append(branches, b)
			return nil, nil
		})
		p := workspacePlan(t, s, `"new"`)
		_, err := s.startPlan(context.Background(), p.ID, nil, false)
		mustDo(t, err)
		synctest.Wait()
		todo := onlyTodo(s)
		if creates := countCreates(f); creates != 1 || len(f.starts) != 1 || len(branches) != 1 || branches[0] != "task/"+todo.ID {
			t.Fatalf("a new to-do: creates=%d starts=%v lookups=%v", creates, f.starts, branches)
		}
	})
}

// A lookup that fails for another reason (an older node, git unable to list) falls back to making the checkout, and
// a folder already there is then refused with its path and the {existing} next step, the node's code kept.
func TestTaskWorkspaceOwnBranchLookupErrorFallsBackToCreate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		f.nodes[DeviceWorktreePrepare] = ownBranchPrepare(func(string) (map[string]any, error) {
			return nil, errors.New("git worktree list failed")
		})
		creates := 0
		f.nodes[DeviceWorktreeCreate] = func(_ string, raw json.RawMessage) (any, error) {
			creates++
			var in struct{ Path string }
			_ = json.Unmarshal(raw, &in)
			data, _ := json.Marshal(map[string]string{"path": in.Path})
			return nil, &rpc.Error{Code: proto.CodeWorktreePathTaken, Message: "taken", Data: data}
		}
		p := workspacePlan(t, s, `"new"`)
		_, err := s.startPlan(context.Background(), p.ID, nil, false)
		mustDo(t, err)
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		path := saved.Tasks[0].WorkspaceResolved.Path
		if msg := saved.Tasks[0].Error; creates != 1 || len(f.starts) != 0 || !strings.Contains(msg, `{"existing": "`+path+`"}`) {
			t.Fatalf("lookup failure: creates=%d starts=%v error %q", creates, f.starts, msg)
		}
	})
}

func TestTaskWorkspaceExplicitBranchReusesIdleCheckout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		f.nodes[proto.MethodGitStatus] = engineIdentity
		f.nodes[DeviceWorktreePrepare] = ownBranchPrepare(func(branch string) (map[string]any, error) {
			return map[string]any{"path": "/code/retained", "branch": branch}, nil
		})
		p := workspacePlan(t, s, `{"new":{"branch":"fix/login"}}`)
		ctx := ownerStart(t.Context())
		review, err := s.reviewPlanPermissions(ctx, p, nil, planStartOptions{})
		mustDo(t, err)
		require(t, len(f.starts) == 0 && countCreates(f) == 0, "preview started or created a checkout")
		_, err = s.startPlanWithOptions(ctx, p.ID, nil, false, planStartOptions{permissions: review.Review().Permissions})
		mustDo(t, err)
		synctest.Wait()
		saved, _ := s.loadPlan(context.Background(), p.ID)
		if countCreates(f) != 0 || len(f.starts) != 1 || f.starts[0]["cwd"] != "/code/retained" ||
			saved.Tasks[0].Cwd != "/code/retained" || onlyTodo(s).Agents[0].Cwd != "/code/retained" {
			t.Fatalf("clean branch checkout was not reused: creates=%d starts=%v task=%+v", countCreates(f), f.starts, saved.Tasks[0])
		}
		task := saved.Tasks[0]
		if !task.WorkspaceResolved.Reused || task.WorkspaceResolved.Created || task.MachinePolicy != machineFixed ||
			task.WorkspaceResolved.Origin != repositorywire.WorkspaceOriginBorrowedLocal || task.WorkspaceResolved.OperationID != "" {
			t.Fatalf("reused checkout was not saved truthfully and machine-local: %+v", task.WorkspaceResolved)
		}
		f.nodes[DeviceWorktreePrepare] = func(string, json.RawMessage) (any, error) {
			t.Fatal("retry must keep the already allocated checkout")
			return nil, nil
		}
		if err := s.admitTaskWorkspace(context.Background(), &task); err != nil || task.Cwd != "/code/retained" {
			t.Fatalf("retry lost the reused checkout: %+v %v", task, err)
		}
		task.Machine = "another-machine"
		if err := s.admitTaskWorkspace(context.Background(), &task); err == nil {
			t.Fatal("a reused checkout must not move to a different machine")
		}
	})
}

func TestTaskWorkspaceExplicitBranchReuseRefusals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing map[string]any
		err      error
		ownerCwd string
		reserved bool
		want     string
	}{
		{name: "inspection fails", err: errors.New("cannot inspect /code/retained"), want: "/code/retained"},
		{name: "relative path", existing: map[string]any{"path": "relative", "branch": "fix/login"}, want: "checkout"},
		{name: "wrong branch", existing: map[string]any{"path": "/code/retained", "branch": "fix/other"}, want: "checkout"},
		{name: "task owns checkout", existing: map[string]any{"path": "/code/retained", "branch": "fix/login"}, ownerCwd: "/code/retained", want: "Other writer"},
		{name: "task owns subdirectory", existing: map[string]any{"path": "/code/retained", "branch": "fix/login"}, ownerCwd: "/code/retained/sub", want: "Other writer"},
		{name: "subdirectory admission is reserved", existing: map[string]any{"path": "/code/retained", "branch": "fix/login"}, ownerCwd: "/code/retained/sub", reserved: true, want: "Other writer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, f := workspaceTaskService(t)
				ctx := context.Background()
				if tc.ownerCwd != "" {
					owner, err := s.createTodo(ctx, "Other writer", "", "other-chat", "")
					mustDo(t, err)
					if tc.reserved {
						s.tasks.workspaceClaims = map[string]string{"box\x00" + tc.ownerCwd: owner.ID}
					} else {
						mustDo(t, s.linkTodoAgent(ctx, owner.ID, "box", "writer", owner.Title, tc.ownerCwd, ""))
					}
				}
				f.answerNode(DeviceWorktreePrepare, ownBranchPrepare(func(string) (map[string]any, error) { return tc.existing, tc.err }))
				p := workspacePlan(t, s, `{"new":{"branch":"fix/login"}}`)
				_, err := s.startPlan(ctx, p.ID, nil, false)
				mustDo(t, err)
				synctest.Wait()
				saved, _ := s.loadPlan(ctx, p.ID)
				if len(f.starts) != 0 || countCreates(f) != 0 || !strings.Contains(saved.Tasks[0].Error, tc.want) {
					t.Fatalf("unsafe reuse did not refuse: creates=%d starts=%v task=%+v", countCreates(f), f.starts, saved.Tasks[0])
				}
			})
		})
	}
}

func TestTaskWorkspaceExplicitBranchOlderNodeStillCreates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceTaskService(t)
		p := workspacePlan(t, s, `{"new":{"branch":"fix/login"}}`)
		_, err := s.startPlan(context.Background(), p.ID, nil, false)
		mustDo(t, err)
		synctest.Wait()
		if len(f.starts) != 1 || f.starts[0]["cwd"] != "/wt/app/fix-login" {
			t.Fatalf("a node without branch lookup must retain normal creation: %v", f.starts)
		}
	})
}

// Occupancy is folder overlap (#22426): a claim inside a folder occupies it, and a claim on a folder occupies the
// folders inside it; a prefix look-alike sibling does neither.
func TestTaskCheckoutOwnershipOverlapsNestedClaims(t *testing.T) {
	for _, tc := range []struct {
		root, dir string
		owned     bool
	}{
		{"/code/app", "/code/app/sub", true},
		{"/code/app", "/code/app-other", false},
		{`C:\code\app`, `c:\CODE\APP\sub`, true},
		{`C:\code\app`, `C:\code\app-other`, false},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			s, _ := workspaceTaskService(t)
			ctx := context.Background()
			owner, err := s.createTodo(ctx, "Reserved writer", "", "other-chat", "")
			if err != nil {
				t.Fatal(err)
			}
			self, err := s.createTodo(ctx, "This task", "", "workspace-chat", "")
			if err != nil {
				t.Fatal(err)
			}
			s.tasks.workspaceClaims = map[string]string{
				"box\x00" + proto.NodeKey(tc.root): self.ID,
				"box\x00" + proto.NodeKey(tc.dir):  owner.ID,
			}
			if got := s.taskWorkspaceOwner(ctx, "box", tc.root, self.ID); (got != nil) != tc.owned {
				t.Fatalf("checkout ownership at %s for %s = %+v; want owned=%v", tc.root, tc.dir, got, tc.owned)
			}
			if got := s.taskWorkspaceOwner(ctx, "box", tc.dir, owner.ID); (got != nil && got.ID == self.ID) != tc.owned {
				t.Fatalf("ownership of %s from the claim on %s = %+v; want owned=%v", tc.dir, tc.root, got, tc.owned)
			}
		})
	}
}

// Opt-in browser fixture: real plan/settings HTTP handlers and dispatch, with a
// synthetic machine engine. All unrelated UI routes go to the repository mock.
// Run the mock hub on 18772 and this test with TASK_WORKSPACE_QA=1; point Vite's
// PERSONA_HUB_URL at http://127.0.0.1:18773. POST /_qa/stop ends the fixture.
func TestTaskWorkspaceBrowserHarness(t *testing.T) {
	if os.Getenv("TASK_WORKSPACE_QA") != "1" {
		t.Skip("opt-in isolated browser fixture")
	}
	const chat = "b2e4d6f8-0000-4000-8000-000000000001"
	s, f := workspaceTaskService(t)
	f.sessions["macbook"] = nil
	f.hello.Assistant.MachineID = "macbook"
	f.hello.Assistant.Machines = []string{"macbook"}
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "macbook", chat })
	raw := `{"tasks":[
		{"title":"Isolate the login fix","prompt":"Fix the example login","machine":"macbook","cwd":"/code/app","permission":"bypassPermissions","workspace":"new"},
		{"title":"Reuse the review checkout","prompt":"Update the example tests","machine":"macbook","cwd":"/code/app","permission":"bypassPermissions","workspace":{"existing":"/code/other"}},
		{"title":"Read the release notes","prompt":"Summarize the example release","machine":"macbook","cwd":"/code/app","readonly":true,"workspace":"none"}
	]}`
	if _, err := s.toolTaskPlan(context.Background(), chat, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse("http://127.0.0.1:18772")
	fallback := httputil.NewSingleHostReverseProxy(target)
	done := make(chan struct{}, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_qa/stop":
			done <- struct{}{}
			apierr.WriteJSON(w, map[string]bool{"stopped": true})
		case r.URL.Path == "/_qa/dispatch":
			f.mu.Lock()
			defer f.mu.Unlock()
			apierr.WriteJSON(w, map[string]any{"starts": f.starts, "worktrees": f.worktrees})
		case r.URL.Path == "/api/v1/workspaces":
			ws := qualifyWorkspace("macbook", proto.Workspace{ID: "ws-one", Source: "herdr", SourceID: "ws-one",
				Title: "Review checkout", Cwd: "/code/other", Branch: "fix/login", Available: true, Online: true})
			apierr.WriteJSON(w, proto.WorkspacesResponse{Workspaces: []proto.Workspace{ws}})
		case r.URL.Path == "/api/v1/assistant",
			strings.HasPrefix(r.URL.Path, "/api/v1/task-plans/"),
			strings.HasPrefix(r.URL.Path, "/api/v1/todos"),
			r.URL.Path == "/api/v1/assistant/conversations/"+chat+"/feed":
			r.Header.Set(RoleHeader, roleFull)
			s.ServeHTTP(w, r)
		default:
			fallback.ServeHTTP(w, r)
		}
	})
	listener, err := net.Listen("tcp", "127.0.0.1:18773")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	defer srv.Close()
	go srv.Serve(listener)
	t.Log("workspace plan/settings fixture ready at http://127.0.0.1:18773")
	select {
	case <-done:
	case <-time.After(30 * time.Minute):
		t.Fatal("browser fixture deadline exceeded")
	}
}
