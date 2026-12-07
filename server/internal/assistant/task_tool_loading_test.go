//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestCoreTaskToolLoading(t *testing.T) {
	ft := newFleetTest(t)
	ft.f.hello.Assistant.MachineID = "mac"
	s := ft.s
	setSettings(t, s, func(v *Settings) {
		v.Main = "main0001"
		v.Leaders = []string{"lead0001"}
		v.ToolFolding = ptr(false) // exact legacy eager/deferred sets are asserted below
	})
	discover := func(ctx context.Context, session, revision string) ([]proto.Tool, string) {
		t.Helper()
		in, err := json.Marshal(map[string]any{"assistant": true, "session_id": session, "revision": revision})
		if err != nil {
			t.Fatal(err)
		}
		list := visibilityDiscovery(t, s, ctx, string(in))
		return list.Tools, list.Revision
	}
	setKernel := func(body string) {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", body)
		if w.Code != http.StatusOK {
			t.Fatalf("update Task Kernel: %d %s", w.Code, w.Body)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	beforeMain, revision := discover(ctx, "main0001", "")
	beforeLeader, _ := discover(ctx, "lead0001", "")
	for _, name := range []string{"task_get", "task_list"} {
		if toolListed(beforeMain, name) || toolListed(beforeLeader, name) || s.isOwnTool(ctx, name) {
			t.Fatalf("%s is visible with Task Kernel off", name)
		}
	}

	setKernel(`{"tasks_kernel":true}`)
	main, next := discover(ctx, "main0001", revision)
	if next == revision {
		t.Fatal("enabling Task Kernel did not refresh discovery")
	}
	leader, _ := discover(ctx, "lead0001", "")
	for _, name := range toolfold.TaskKernelToolNames {
		if !toolListed(main, name) || !s.isOwnTool(ctx, name) {
			t.Errorf("Task Kernel tool %s is unavailable", name)
		}
	}
	newEager := []string{"task_create", "task_get", "task_list", "task_update"}
	newDeferred := []string{"agent_archive", "agent_supervise", "agent_transfer", "direction_name",
		"task_scope", "todo_get", "todo_list", "todo_update", "todo_create"}
	for _, tc := range []struct {
		role        string
		before, on  []proto.Tool
		legacyEager []string
	}{
		{"main", beforeMain, main, toolfold.LegacyCoreTools},
		{"leader", beforeLeader, leader, slices.Concat(toolfold.LegacyCoreTools, toolfold.LegacyLeaderCoreTools)},
	} {
		t.Run(tc.role, func(t *testing.T) {
			var want []string
			for _, tool := range tc.before {
				eager := slices.Contains(tc.legacyEager, tool.Name) && tool.Name != toolfold.SettingsToolName // Settings v2 (#25006)
				if tool.DeferLoading == eager {
					t.Errorf("Task Kernel off: %s deferred=%v", tool.Name, tool.DeferLoading)
				}
				if !toolListed(tc.on, tool.Name) || (strings.HasPrefix(tool.Name, "todo_") && !s.isOwnTool(ctx, tool.Name)) {
					t.Errorf("legacy tool %s is unavailable", tool.Name)
				}
				if eager && !slices.Contains(newDeferred, tool.Name) {
					want = append(want, tool.Name)
				}
			}
			want = append(want, newEager...)
			slices.Sort(want)
			var got []string
			for _, tool := range tc.on {
				if !tool.DeferLoading {
					got = append(got, tool.Name)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("Task Kernel on: eager tools = %v, want %v", got, want)
			}
			// Measure the complete eager definitions, including their schemas.
			beforeBytes, onBytes := eagerToolBytes(t, tc.before), eagerToolBytes(t, tc.on)
			t.Logf("eager definitions: %d -> %d JSON bytes", beforeBytes, onBytes)
			if onBytes >= beforeBytes {
				t.Errorf("eager definitions grew: %d -> %d bytes", beforeBytes, onBytes)
			}
		})
	}

	// A consumer without tool discovery uses all of the same definitions.
	catalog := s.withToolLoading(ctx, "main0001", main, false)
	for i, tool := range catalog {
		if tool.DeferLoading || tool.Name != main[i].Name {
			t.Errorf("non-deferred catalog entry %d: %s (deferred=%v)", i, tool.Name, tool.DeferLoading)
		}
	}
	setSettings(t, s, func(v *Settings) { v.LoadAllTools = ptr(true) })
	full, _ := discover(ctx, "main0001", "")
	for _, tool := range full {
		if tool.DeferLoading {
			t.Errorf("load_all_tools deferred %s", tool.Name)
		}
	}
	if len(full) != len(main) || !toolListed(full, "task_list") || !toolListed(full, "todo_create") {
		t.Fatal("load_all_tools changed the visible inventory")
	}
	setSettings(t, s, func(v *Settings) { v.LoadAllTools = nil })
	setKernel(`{"tasks_kernel":false}`)
	rolledBackMain, _ := discover(ctx, "main0001", next)
	rolledBackLeader, _ := discover(ctx, "lead0001", "")
	if !reflect.DeepEqual(rolledBackMain, beforeMain) || !reflect.DeepEqual(rolledBackLeader, beforeLeader) {
		t.Fatal("disabling Task Kernel did not restore the default catalogs")
	}
}

func eagerToolBytes(t *testing.T, tools []proto.Tool) int {
	t.Helper()
	eager := slices.DeleteFunc(slices.Clone(tools), func(tool proto.Tool) bool { return tool.DeferLoading })
	raw, err := json.Marshal(eager)
	if err != nil {
		t.Fatal(err)
	}
	return len(raw)
}
