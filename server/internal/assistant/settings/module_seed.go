package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/execpoolhost"
)

// DirectionsKey holds the saved direction book, including directions with no current leader.
const DirectionsKey = "assistant.directions"

const (
	tasksKernelSeededKey = "modules.tasks_kernel_seeded"
	personalTodosModule  = "personal-todos"
	taskWorkspaceModule  = "task-workspace"
)

type moduleSeedStore interface {
	Setting(context.Context, string, any) (bool, error)
	PutSetting(context.Context, string, any) error
}

type tasksKernelUsageStore interface {
	TasksKernelModuleUsage(context.Context) (db.TasksKernelModuleUsage, error)
}

// SeedModuleSwitch retains opt-in modules with saved usage at startup. The caller holds the manager's writer lease
// and passes the effective Task Kernel setting and workspace preferences from the assistant settings row.
func SeedModuleSwitch(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch, tasksKernelOn, workspaceConfigured bool, logf func(string, ...any)) db.ModuleSwitch {
	var add []string
	var markSeeded bool
	var taskErr error
	if tasksKernelOn {
		add, markSeeded, taskErr = tasksKernelSeed(ctx, st, sw, workspaceConfigured)
	}
	savedPools, poolErr := savedExecutionPools(ctx, st, sw)
	if savedPools {
		add = append(add, execpoolhost.ModuleID)
	}
	next := withModulesEnabled(sw, add...)
	if taskErr != nil {
		if logf != nil {
			logf("modules: %v; keeping affected modules on for this start", taskErr)
		}
	} else if err := persistModuleSeed(ctx, st, next, len(add) > 0, markSeeded); err != nil && logf != nil {
		logf("modules: saving inherited module choices: %v", err)
	}
	if poolErr != nil {
		if logf != nil {
			logf("modules: reading %s: %v; keeping %s on for this start", execpoolhost.PoolsSettingKey, poolErr, execpoolhost.ModuleID)
		}
		return withModulesEnabled(next, execpoolhost.ModuleID)
	}
	return next
}

func tasksKernelSeed(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch, workspaceConfigured bool) (add []string, complete bool, err error) {
	var seeded bool
	_, err = st.Setting(ctx, tasksKernelSeededKey, &seeded)
	if err == nil && seeded {
		return nil, false, nil
	}
	personalPending := !hasModuleChoice(sw, personalTodosModule)
	workspacePending := !hasModuleChoice(sw, taskWorkspaceModule)
	var usage db.TasksKernelModuleUsage
	if err != nil {
		err = fmt.Errorf("reading %s: %w", tasksKernelSeededKey, err)
	} else if probe, ok := st.(tasksKernelUsageStore); ok && (personalPending || (workspacePending && !workspaceConfigured)) {
		usage, err = probe.TasksKernelModuleUsage(ctx)
		if err != nil {
			err = fmt.Errorf("checking saved Tasks Kernel data: %w", err)
		}
	}
	if personalPending && (usage.HasPersonalTodos || err != nil) {
		add = append(add, personalTodosModule)
	}
	if workspacePending {
		workspaceUsed := workspaceConfigured || usage.HasTaskWorkspace
		if !workspaceUsed && err == nil {
			workspaceUsed, err = hasDirectionNotes(ctx, st)
		}
		if workspaceUsed || err != nil {
			add = append(add, taskWorkspaceModule)
		}
	}
	return add, err == nil, err
}

func hasDirectionNotes(ctx context.Context, st moduleSeedStore) (bool, error) {
	var directions map[string]struct {
		Notes string `json:"notes"`
	}
	if _, err := st.Setting(ctx, DirectionsKey, &directions); err != nil {
		return false, fmt.Errorf("reading %s: %w", DirectionsKey, err)
	}
	for _, direction := range directions {
		if strings.TrimSpace(direction.Notes) != "" {
			return true, nil
		}
	}
	return false, nil
}

// savedExecutionPools retains the pre-existing execution pools inheritance policy (#18707).
func savedExecutionPools(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch) (bool, error) {
	if hasModuleChoice(sw, execpoolhost.ModuleID) {
		return false, nil
	}
	var pools []json.RawMessage
	found, err := st.Setting(ctx, execpoolhost.PoolsSettingKey, &pools)
	return err == nil && found && len(pools) > 0, err
}

func persistModuleSeed(ctx context.Context, st moduleSeedStore, sw db.ModuleSwitch, changed, markSeeded bool) error {
	if changed && markSeeded {
		if batch, ok := st.(interface {
			PutSettings(context.Context, map[string]any) error
		}); ok {
			return batch.PutSettings(ctx, map[string]any{db.ModulesSettingKey: sw, tasksKernelSeededKey: true})
		}
	}
	if changed {
		if err := st.PutSetting(ctx, db.ModulesSettingKey, sw); err != nil {
			return err
		}
	}
	if markSeeded {
		return st.PutSetting(ctx, tasksKernelSeededKey, true)
	}
	return nil
}

func hasModuleChoice(sw db.ModuleSwitch, id string) bool {
	return slices.Contains(sw.Enabled, id) || slices.Contains(sw.Disabled, id)
}

func withModulesEnabled(sw db.ModuleSwitch, ids ...string) db.ModuleSwitch {
	if len(ids) == 0 {
		return sw
	}
	sw.Enabled = slices.Concat(sw.Enabled, ids)
	return CanonicalModuleSwitch(sw)
}

// CanonicalModuleSwitch returns the switch with sorted lists and its default JSON shape.
func CanonicalModuleSwitch(sw db.ModuleSwitch) db.ModuleSwitch {
	sw.Disabled = slices.Clone(sw.Disabled)
	if sw.Disabled == nil {
		sw.Disabled = []string{}
	}
	slices.Sort(sw.Disabled)
	sw.Enabled = slices.Clone(sw.Enabled)
	slices.Sort(sw.Enabled)
	if len(sw.Enabled) == 0 {
		sw.Enabled = nil
	}
	return sw
}
