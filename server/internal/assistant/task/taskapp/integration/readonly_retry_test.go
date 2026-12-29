package integration_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskRetryReadonlyPiStartsOnce(t *testing.T) {
	const launcher = "pi-companion"
	hub := newPermTestHub(
		proto.Launcher{Name: "claude", Agent: "claude", Source: "builtin"},
		proto.Launcher{Name: launcher, Agent: "pi", Source: launcher, EnforceReadonly: true,
			PermissionModes: proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan, proto.ModeBypass)},
	)
	hub.failStart = errors.New("initial launcher unavailable")
	svc, _ := setupPermService(t, hub)
	permHTTP(t, svc, http.MethodPut, "/api/v1/execution/discovered", map[string]any{
		"machine": "box", "source": launcher, "launcher": launcher, "enabled": true,
	}, "", http.StatusOK)
	out, err := runToolOn(t, svc, "server", "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Inspect", "prompt": "Inspect the logs", "role": "worker", "goal": "Report findings",
		"machine": "box", "cwd": "/code/app", "why": "The logs are on box",
		"launcher": "claude", "readonly": true, "permission": proto.ModePlan,
	}}})
	if err != nil {
		t.Fatalf("task_plan: %v (%s)", err, out)
	}
	id := waitFailedStartTodo(t, svc)
	if todos := listTodosHTTP(t, svc).Todos; len(todos) != 1 || todos[0].ID != id || len(todos[0].Agents) != 0 {
		t.Fatalf("failed launch attached an Agent: %v", todos)
	}
	hub.mu.Lock()
	hub.failStart = nil
	hub.mu.Unlock()
	path := "/api/v1/todos/" + id + "/retry"
	retry := map[string]any{"launcher": launcher}
	permHTTP(t, svc, http.MethodPost, path, retry, "", http.StatusOK)
	waitWorkspaceCond(t, "one Agent on the original task", func() bool {
		todos := listTodosHTTP(t, svc).Todos
		return len(todos) == 1 && todos[0].ID == id && len(todos[0].Agents) == 1 && todos[0].StartError == ""
	})
	permHTTP(t, svc, http.MethodPost, path, retry, "", http.StatusConflict)
	starts := hub.startedList()
	if len(starts) != 2 || starts[1]["launcher"] != launcher || starts[1]["permission_mode"] != proto.ModePlan ||
		starts[1]["enforce_readonly"] != true || starts[1]["cwd"] != starts[0]["cwd"] {
		t.Fatalf("want one failed start and one enforced retry on the same task, got %v", starts)
	}
}
