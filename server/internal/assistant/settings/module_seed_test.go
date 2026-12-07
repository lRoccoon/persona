package settings

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/execpoolhost"
)

type moduleUsageProbe struct {
	moduleSeedStore
	usage  db.TasksKernelModuleUsage
	err    error
	probes int
	reads  []string
}

func (s *moduleUsageProbe) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.reads = append(s.reads, key)
	return s.moduleSeedStore.Setting(ctx, key, out)
}

func (s *moduleUsageProbe) TasksKernelModuleUsage(context.Context) (db.TasksKernelModuleUsage, error) {
	s.probes++
	return s.usage, s.err
}

func TestTaskModuleSeedSkipsOffAndCompletedBoots(t *testing.T) {
	memory := &platformtest.MemStore{}
	probe := &moduleUsageProbe{moduleSeedStore: memory}
	ctx := t.Context()
	assertSeedModules(t, SeedModuleSwitch(ctx, probe, db.ModuleSwitch{}, false, true, t.Logf))
	if probe.probes != 0 || !slices.Equal(probe.reads, []string{execpoolhost.PoolsSettingKey}) || memory.Puts() != 0 {
		t.Fatalf("Task Kernel off: %d probes, read %v, %d writes", probe.probes, probe.reads, memory.Puts())
	}
	assertSeedModules(t, SeedModuleSwitch(ctx, probe, db.ModuleSwitch{}, true, false, t.Logf))
	assertTaskModuleSeeded(t, memory, true)
	probe.usage = db.TasksKernelModuleUsage{HasPersonalTodos: true, HasTaskWorkspace: true}
	assertSeedModules(t, SeedModuleSwitch(ctx, probe, db.ModuleSwitch{}, true, true, t.Logf))
	if probe.probes != 1 || memory.Puts() != 1 {
		t.Fatalf("empty first boot and later usage: %d probes, %d writes, want one of each", probe.probes, memory.Puts())
	}
}

func TestTaskModuleSeedWithSettingsOnly(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured bool
		notes      string
		want       []string
	}{
		{name: "empty store"},
		{name: "workspace configured", configured: true, want: []string{taskWorkspaceModule}},
		{name: "notes for a former direction", notes: "Review the release checklist", want: []string{taskWorkspaceModule}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			memory := &platformtest.MemStore{}
			st := struct{ moduleSeedStore }{memory}
			if tc.notes != "" {
				if err := st.PutSetting(ctx, DirectionsKey, map[string]map[string]string{"former": {"notes": tc.notes}}); err != nil {
					t.Fatal(err)
				}
			}
			assertSeedModules(t, SeedModuleSwitch(ctx, st, db.ModuleSwitch{}, true, tc.configured, t.Logf), tc.want...)
			var stored db.ModuleSwitch
			if found, err := st.Setting(ctx, db.ModulesSettingKey, &stored); err != nil || found != (len(tc.want) > 0) {
				t.Fatalf("read persisted switch: found %v, error %v", found, err)
			}
			assertSeedModules(t, stored, tc.want...)
			assertTaskModuleSeeded(t, memory, true)
		})
	}
}

func TestTaskModuleSeedKeepsExplicitChoices(t *testing.T) {
	memory := &platformtest.MemStore{}
	probe := &moduleUsageProbe{moduleSeedStore: memory, err: errors.New("usage unavailable")}
	sw := db.ModuleSwitch{Disabled: []string{personalTodosModule}, Enabled: []string{taskWorkspaceModule}}
	got := SeedModuleSwitch(t.Context(), probe, sw, true, false, t.Logf)
	if !slices.Equal(got.Disabled, sw.Disabled) || !slices.Equal(got.Enabled, sw.Enabled) || probe.probes != 0 || memory.Puts() != 1 {
		t.Fatalf("explicit choices: got %+v, %d probes and %d writes", got, probe.probes, memory.Puts())
	}
	assertTaskModuleSeeded(t, memory, true)
}

func TestTaskModuleSeedReadFailureKeepsOnlyAffectedModulesOn(t *testing.T) {
	t.Run("SQL probe fails with the personal module explicitly disabled", func(t *testing.T) {
		ctx := t.Context()
		memory := &platformtest.MemStore{}
		if err := memory.PutSetting(ctx, execpoolhost.PoolsSettingKey, []map[string]string{{"id": "default"}}); err != nil {
			t.Fatal(err)
		}
		probe := &moduleUsageProbe{moduleSeedStore: memory, err: errors.New("usage unavailable")}
		sw := db.ModuleSwitch{Disabled: []string{personalTodosModule}}
		assertSeedModules(t, SeedModuleSwitch(ctx, probe, sw, true, false, t.Logf), execpoolhost.ModuleID, taskWorkspaceModule)
		assertTaskModuleSeeded(t, memory, false)
		if probe.probes != 1 || memory.Puts() != 1 {
			t.Fatalf("failed probe: %d probes and %d writes including the original pools", probe.probes, memory.Puts())
		}
	})

	t.Run("direction notes read fails after a successful SQL probe", func(t *testing.T) {
		memory := &platformtest.MemStore{}
		memory.FailKey(DirectionsKey, errors.New("direction notes unavailable"))
		probe := &moduleUsageProbe{moduleSeedStore: memory}
		assertSeedModules(t, SeedModuleSwitch(t.Context(), probe, db.ModuleSwitch{}, true, false, t.Logf), taskWorkspaceModule)
		assertTaskModuleSeeded(t, memory, false)
		if memory.Puts() != 0 {
			t.Fatal("a partial read persisted module choices")
		}
	})

	t.Run("execution pools read fails while Task Kernel evaluates successfully", func(t *testing.T) {
		ctx := t.Context()
		memory := &platformtest.MemStore{}
		memory.FailKey(execpoolhost.PoolsSettingKey, errors.New("pools unavailable"))
		probe := &moduleUsageProbe{moduleSeedStore: memory, usage: db.TasksKernelModuleUsage{HasPersonalTodos: true}}
		assertSeedModules(t, SeedModuleSwitch(ctx, probe, db.ModuleSwitch{}, true, false, t.Logf), execpoolhost.ModuleID, personalTodosModule)
		assertTaskModuleSeeded(t, memory, true)
		var stored db.ModuleSwitch
		if found, err := memory.Setting(ctx, db.ModulesSettingKey, &stored); err != nil || !found {
			t.Fatalf("read persisted switch: found %v, error %v", found, err)
		}
		assertSeedModules(t, stored, personalTodosModule)
	})
}

func TestTaskModuleSeedFailedWriteCanRetry(t *testing.T) {
	ctx := t.Context()
	memory := &platformtest.MemStore{}
	memory.FailPuts(errors.New("write unavailable"))
	probe := &moduleUsageProbe{moduleSeedStore: memory, usage: db.TasksKernelModuleUsage{HasPersonalTodos: true}}
	assertSeedModules(t, SeedModuleSwitch(ctx, probe, db.ModuleSwitch{}, true, false, t.Logf), personalTodosModule)
	assertTaskModuleSeeded(t, memory, false)

	memory.FailPuts(nil)
	assertSeedModules(t, SeedModuleSwitch(ctx, probe, db.ModuleSwitch{}, true, false, t.Logf), personalTodosModule)
	assertTaskModuleSeeded(t, memory, true)
	if probe.probes != 2 || memory.Puts() != 2 {
		t.Fatalf("retry: %d probes and %d writes, want 2 of each", probe.probes, memory.Puts())
	}
}

func assertSeedModules(t *testing.T, sw db.ModuleSwitch, want ...string) {
	t.Helper()
	if !slices.Equal(sw.Enabled, want) {
		t.Fatalf("enabled modules = %v, want %v", sw.Enabled, want)
	}
}

func assertTaskModuleSeeded(t *testing.T, st moduleSeedStore, want bool) {
	t.Helper()
	var seeded bool
	if found, err := st.Setting(t.Context(), tasksKernelSeededKey, &seeded); err != nil || found != want || seeded != want {
		t.Fatalf("completion setting = %v (found %v, error %v), want %v", seeded, found, err, want)
	}
}
