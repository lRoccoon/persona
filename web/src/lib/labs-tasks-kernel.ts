// Adapt the selected Assistant's tasks_kernel Labs setting to the Labs form (#19908).
import { t } from "../i18n";
import { api, ApiError, onCredentialChange } from "./api";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { onHubEvent, patchAssistant } from "./store";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";

const field = "tasks_kernel";
type Settings = { manager?: string; tasks_kernel?: boolean };

export interface TasksKernelManagerSnapshot {
  supported: boolean;
  enabled: boolean;
}

const stateByManager = new Map<string, TasksKernelManagerSnapshot>();
const listeners = new Set<() => void>();
const notify = () => listeners.forEach((l) => l());

onCredentialChange(() => {
  stateByManager.clear();
  notify();
});

function recordState(manager: string, state: Settings) {
  const next: TasksKernelManagerSnapshot = {
    supported: typeof state.tasks_kernel === "boolean",
    enabled: state.tasks_kernel === true,
  };
  const prev = stateByManager.get(manager);
  if (prev && prev.supported === next.supported && prev.enabled === next.enabled) return;
  stateByManager.set(manager, next);
  notify();
}

export function getTasksKernelState(manager: string): TasksKernelManagerSnapshot | null {
  return stateByManager.get(manager) ?? null;
}

export function subscribeTasksKernelState(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

const turnedOn = new Set<(manager: string) => void>();

/** Calls `listener` with the assistant's id when this page switches the Task Kernel on (#24893): one switch splits
 *  To-dos, so the Labs card under it then turns Personal To-dos on and restarts the assistant
 *  (views/settings/TasksKernelModules.tsx). */
export function onTasksKernelTurnedOn(listener: (manager: string) => void): () => void {
  turnedOn.add(listener);
  return () => {
    turnedOn.delete(listener);
  };
}

export function resetTasksKernelStateForTest() {
  stateByManager.clear();
  notify();
}

function document(manager: string, state: Settings, saved = false): ConfigurationDocument {
  if (state.manager !== manager) throw new ConfigurationError("configuration_unavailable");
  const supported = typeof state.tasks_kernel === "boolean";
  return {
    schema_version: CONFIGURATION_VERSION,
    id: "assistant-tasks-kernel",
    revision: String(state.tasks_kernel),
    title: t("settings-labs.work_area"),
    groups: [{
      id: "tasks-kernel",
      title: t("settings-labs.trial"),
      fields: [{
        id: field,
        kind: "toggle",
        default: false,
        title: t("settings-labs.tasks_kernel_title"),
        description: t("settings-labs.tasks_kernel_hint"),
        ...(!supported && { read_only: true, disabled_reason: t("settings-labs.tasks_kernel_unsupported") }),
        details: [
          { title: t("settings-labs.scope"), description: t("settings-labs.tasks_kernel_scope") },
          { title: t("settings-labs.activation"), description: t("settings-labs.tasks_kernel_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.tasks_kernel_rollback") },
        ],
      }],
    }],
    values: { [field]: state.tasks_kernel === true },
    ...(saved && { notices: { [field]: { kind: "info", message: t("settings-labs.tasks_kernel_saved") } } }),
  };
}

export function tasksKernelLabsSource(manager: string): ConfigurationSource {
  const headers = { [MANAGER_HEADER]: manager };
  return {
    key: `labs:assistant-tasks-kernel:${manager}`,
    subscribe: (changed) => onHubEvent("assistant_settings", (event) => {
      if (event.manager === manager) changed();
    }),
    read: async (signal) => {
      const state = await api<Settings>("/assistant", { headers, signal });
      const doc = document(manager, state);
      recordState(manager, state);
      return doc;
    },
    update: async (update, signal) => {
      const expected = update.revision === "true";
      const refused = checkUpdate(document(manager, { manager, tasks_kernel: expected }), update);
      if (refused) throw refused;
      const value = update.reset?.includes(field) ? false : update.changes?.[field];
      try {
        const state = await api<Settings>("/assistant", {
          method: "PUT",
          headers,
          signal,
          json: { tasks_kernel: value },
        });
        if (state.tasks_kernel !== value) throw new ConfigurationError("configuration_unavailable");
        const saved = document(manager, state, true);
        recordState(manager, state);
        if (sameManager(manager, shownManager())) {
          patchAssistant({ tasks_kernel: state.tasks_kernel === true });
        }
        if (value === true && !expected) turnedOn.forEach((l) => l(manager));
        return saved;
      } catch (e) {
        if (e instanceof ApiError) throw ConfigurationError.fromBody(e.body, e.status);
        throw e;
      }
    },
  };
}
