// Subordinate module controls and Manager restart action nested under the tasks_kernel Labs card (#19908).
// Connects Personal To-dos and Task Workspace switches to GET/PUT /api/v1/assistant/modules (with explicit
// X-Persona-Manager targeting and 404 fallback for older Managers) and POST /api/v1/managers/{id}/restart.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { moduleFeature } from "../../core/module-flags";
import { hubServes, moduleOn, subscribeModules, useModuleStates } from "../../core/module-host";
import { moduleSwitchedOff } from "../../core/module-switch";
import { setModuleSwitchedOff } from "../../core/module-switch-write";
import { t } from "../../i18n";
import { ApiError, errorText, isAbort } from "../../lib/api";
import { getTasksKernelState, onTasksKernelTurnedOn, subscribeTasksKernelState } from "../../lib/labs-tasks-kernel";
import { sameManager, shownManager } from "../../lib/manager-choice";
import { currentRoster, loadRoster, managerOf, subscribeRoster, useRoster, type ManagerList } from "../../lib/managers";
import { navigate, parse } from "../../lib/router";
import { showTurnedOnPage } from "../../lib/sidebar-pages";
import { syncPersonalTodosModuleView } from "../../lib/todos-split";
import { isOpen, onHubEvent, reconnectNow, refreshAssistant, useStore } from "../../lib/store";
import { Button, Pill, Spinner, cx } from "../../ui/atoms";
import {
  getAssistantModules,
  isAssistantModulesUnsupported,
  isModuleSavedEnabled,
  restartManager,
  restartManagerError,
  setAssistantModuleState,
  type AssistantModulesView,
} from "./assistant-modules";
import { Switch, SettingMetaBadge } from "./SettingsParts";

const RESTART_POLL_MS = 1_500;
const RESTART_TIMEOUT_MS = 45_000;
const POST_RECONNECT_RETRY_MS = 500;

type ServerMode = "loading" | "ready" | "unsupported";
type RestartPhase = "idle" | "requesting" | "restarting" | "restarted" | "timeout";

/** The module the Task Kernel's switch turns on with it (#24893). */
const PERSONAL_TODOS = "personal-todos";

interface SubordinateModuleSpec {
  id: string;
  feature: string;
  openPath: string;
  hasSidebarPage: boolean;
  noteTestId: string;
  openTestId: string;
  keys: {
    title: string;
    hint: string;
    requiresKernelBadge: string;
    statusActive: string;
    statusHidden: string;
    restartBadge: string;
    requiresKernel: string;
    restartNote: string;
    pendingRestart: string;
    openLabel: string;
  };
}

const SUBORDINATE_MODULES: readonly SubordinateModuleSpec[] = [
  {
    id: "personal-todos",
    feature: moduleFeature("personal-todos"),
    openPath: "/personal-todos",
    hasSidebarPage: true,
    noteTestId: "personal-todos-module-note",
    openTestId: "personal-todos-open-module",
    keys: {
      title: "settings-labs.personal_todos_module_title",
      hint: "settings-labs.personal_todos_module_hint",
      requiresKernelBadge: "settings-labs.personal_todos_requires_kernel_badge",
      statusActive: "settings-labs.personal_todos_status_active",
      statusHidden: "settings-labs.personal_todos_status_hidden",
      restartBadge: "settings-labs.personal_todos_restart_badge",
      requiresKernel: "settings-labs.personal_todos_requires_kernel",
      restartNote: "settings-labs.personal_todos_restart_note",
      pendingRestart: "settings-labs.personal_todos_pending_restart",
      openLabel: "settings-labs.personal_todos_open",
    },
  },
  {
    id: "task-workspace",
    feature: moduleFeature("task-workspace"),
    openPath: "/tasks",
    hasSidebarPage: false,
    noteTestId: "task-workspace-module-note",
    openTestId: "task-workspace-open-module",
    keys: {
      title: "settings-labs.task_workspace_module_title",
      hint: "settings-labs.task_workspace_module_hint",
      requiresKernelBadge: "settings-labs.personal_todos_requires_kernel_badge",
      statusActive: "settings-labs.personal_todos_status_active",
      statusHidden: "settings-labs.personal_todos_status_hidden",
      restartBadge: "settings-labs.personal_todos_restart_badge",
      requiresKernel: "settings-labs.task_workspace_requires_kernel",
      restartNote: "settings-labs.task_workspace_restart_note",
      pendingRestart: "settings-labs.task_workspace_pending_restart",
      openLabel: "settings-labs.task_workspace_open",
    },
  },
];

function SubordinateModuleRow({
  spec,
  kernelSupported,
  kernelOn,
  serverView,
  saving,
  optimisticOn,
  restarting,
  onServerToggle,
  onBrowserSaved,
  onSaveError,
}: {
  spec: SubordinateModuleSpec;
  kernelSupported: boolean;
  kernelOn: boolean;
  serverView: AssistantModulesView | null;
  saving: boolean;
  optimisticOn: boolean | null;
  restarting: boolean;
  onServerToggle: (spec: SubordinateModuleSpec, nextOn: boolean) => void;
  onBrowserSaved: () => void;
  onSaveError: (msg: string | null) => void;
}) {
  const browserOff = useSyncExternalStore(
    subscribeModules,
    () => moduleSwitchedOff(spec.id),
    () => false,
  );
  const offeredByManager = useStore((s) => hubServes(spec.feature, s));

  // Server-backed mode when the Manager supports GET/PUT /api/v1/assistant/modules.
  if (serverView !== null) {
    const savedOn = optimisticOn ?? isModuleSavedEnabled(serverView, spec.id);
    const loadedOnServer = serverView.loaded.includes(spec.id);
    const pendingRestart = savedOn !== loadedOnServer;
    const canToggle = kernelOn && !saving && !restarting;
    const switchOn = kernelOn && savedOn;
    const activeInBrowser = kernelOn && savedOn && loadedOnServer && !browserOff;
    const openable = activeInBrowser && moduleOn(spec.id);

    const badge = !kernelOn ? (
      <Pill>{t(spec.keys.requiresKernelBadge)}</Pill>
    ) : pendingRestart ? (
      <Pill tone="orange">{t("settings-labs.module_pending_restart_badge")}</Pill>
    ) : savedOn && loadedOnServer ? (
      <Pill tone={browserOff ? undefined : "green"}>
        {browserOff ? t(spec.keys.statusHidden) : t(spec.keys.statusActive)}
      </Pill>
    ) : (
      <Pill>{t("settings-labs.module_status_off")}</Pill>
    );

    const note = !kernelSupported
      ? t("settings-labs.tasks_kernel_unsupported")
      : !kernelOn
        ? t(spec.keys.requiresKernel)
        : savedOn && !loadedOnServer
          ? t("settings-labs.module_saved_on_pending_restart")
          : !savedOn && loadedOnServer
            ? t("settings-labs.module_saved_off_pending_restart")
            : savedOn && loadedOnServer
              ? t("settings-labs.module_active_note")
              : t("settings-labs.module_off_note");

    return (
      <div
        data-tasks-kernel-module={spec.id}
        data-subordinate-disabled={!kernelOn ? "true" : undefined}
        data-module-pending-restart={kernelOn && pendingRestart ? "true" : undefined}
        className={cx(
          "flex flex-col gap-2 rounded-control border border-line bg-surface px-3 py-2.5 transition-opacity",
          !kernelOn && "opacity-60",
        )}
      >
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-meta font-medium text-ink">
                {t(spec.keys.title)}
              </span>
              {badge}
            </div>
            <p className="mt-0.5 text-submeta leading-snug text-ink-2">
              {t(spec.keys.hint)}
            </p>
          </div>
          <div className="flex shrink-0 items-center gap-2" aria-busy={saving || undefined}>
            {saving && <Spinner size={12} />}
            <Switch
              on={switchOn}
              onChange={(nextOn) => onServerToggle(spec, nextOn)}
              disabled={!canToggle}
              label={t(spec.keys.title)}
            />
          </div>
        </div>

        <p
          data-testid={spec.noteTestId}
          className="text-submeta leading-relaxed text-ink-3"
        >
          {note}
        </p>

        {openable && (
          <div className="flex justify-end pt-0.5">
            <Button
              size="sm"
              tone="secondary"
              icon="arrowUpRight"
              testId={spec.openTestId}
              onClick={() => navigate(parse(spec.openPath))}
            >
              {t(spec.keys.openLabel)}
            </Button>
          </div>
        )}
      </div>
    );
  }

  // Legacy fallback for older Managers without /api/v1/assistant/modules.
  const canToggle = kernelOn && offeredByManager && !restarting;
  const active = kernelOn && offeredByManager && !browserOff;
  const openable = active && moduleOn(spec.id);

  const handleBrowserToggle = (nextOn: boolean) => {
    if (!canToggle) return;
    onSaveError(null);
    const ok = setModuleSwitchedOff(spec.id, !nextOn);
    if (!ok) {
      onSaveError(t("settings-labs.save_failed"));
      return;
    }
    if (nextOn && spec.hasSidebarPage) showTurnedOnPage(spec.id);
    onBrowserSaved();
  };

  return (
    <div
      data-tasks-kernel-module={spec.id}
      data-subordinate-disabled={!kernelOn ? "true" : undefined}
      className={cx(
        "flex flex-col gap-2 rounded-control border border-line bg-surface px-3 py-2.5 transition-opacity",
        !kernelOn && "opacity-60",
      )}
    >
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-meta font-medium text-ink">
              {t(spec.keys.title)}
            </span>
            {!kernelOn ? (
              <Pill>{t(spec.keys.requiresKernelBadge)}</Pill>
            ) : offeredByManager ? (
              <Pill tone={active ? "green" : undefined}>
                {active ? t(spec.keys.statusActive) : t(spec.keys.statusHidden)}
              </Pill>
            ) : (
              <Pill>{t(spec.keys.restartBadge)}</Pill>
            )}
          </div>
          <p className="mt-0.5 text-submeta leading-snug text-ink-2">
            {t(spec.keys.hint)}
          </p>
        </div>
        <Switch
          on={active}
          onChange={handleBrowserToggle}
          disabled={!canToggle}
          label={t(spec.keys.title)}
        />
      </div>

      <p
        data-testid={spec.noteTestId}
        className="text-submeta leading-relaxed text-ink-3"
      >
        {!kernelSupported
          ? t("settings-labs.tasks_kernel_unsupported")
          : !kernelOn
            ? t(spec.keys.requiresKernel)
            : offeredByManager
              ? t(spec.keys.restartNote)
              : t(spec.keys.pendingRestart)}
      </p>

      {openable && (
        <div className="flex justify-end pt-0.5">
          <Button
            size="sm"
            tone="secondary"
            icon="arrowUpRight"
            testId={spec.openTestId}
            onClick={() => navigate(parse(spec.openPath))}
          >
            {t(spec.keys.openLabel)}
          </Button>
        </div>
      )}
    </div>
  );
}

interface RestartBaseline {
  beforeSince: string;
  startedAt: number;
  sawOffline: boolean;
}

function TasksKernelModulesBody({ manager }: { manager: string }) {
  const snapshot = useSyncExternalStore(
    subscribeTasksKernelState,
    () => getTasksKernelState(manager),
    () => null,
  );
  const storeAssistant = useStore((s) => s.assistant);
  const fallbackMatches = storeAssistant !== null && sameManager(storeAssistant.manager ?? shownManager(), manager);
  const kernelSupported = snapshot
    ? snapshot.supported
    : fallbackMatches && typeof storeAssistant.tasks_kernel === "boolean";
  const kernelOn = snapshot
    ? snapshot.enabled
    : fallbackMatches && storeAssistant.tasks_kernel === true;

  // Subscribe to hub feature updates, browser module switch changes, and the manager roster.
  useModuleStates();
  const roster = useRoster();
  const managerRecord = managerOf(roster, manager);
  const assistantName = managerRecord?.name || manager;

  const [serverMode, setServerMode] = useState<ServerMode>("loading");
  const [serverView, setServerView] = useState<AssistantModulesView | null>(null);
  const [savingModule, setSavingModule] = useState<string | null>(null);
  const [optimistic, setOptimistic] = useState<{ id: string; nextOn: boolean } | null>(null);
  const [savedNotice, setSavedNotice] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

  const [confirmOpen, setConfirmOpen] = useState(false);
  const [restartPhase, setRestartPhase] = useState<RestartPhase>("idle");
  const [restartError, setRestartError] = useState<string | null>(null);

  const mountedRef = useRef(true);
  const loadSeqRef = useRef(0);
  const restartBaselineRef = useRef<RestartBaseline | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const fetchModules = useCallback(
    async (opts: { signal?: AbortSignal; dedupe?: boolean } = {}): Promise<AssistantModulesView | null> => {
      if (!manager) return null;
      const seq = ++loadSeqRef.current;
      try {
        const view = await getAssistantModules(manager, opts);
        if (!mountedRef.current || seq !== loadSeqRef.current) return null;
        syncPersonalTodosModuleView(manager, view);
        setServerMode("ready");
        setServerView(view);
        return view;
      } catch (e) {
        if (!mountedRef.current || seq !== loadSeqRef.current || isAbort(e)) return null;
        if (isAssistantModulesUnsupported(e)) {
          setServerMode("unsupported");
          setServerView(null);
        }
        return null;
      }
    },
    [manager],
  );

  // Load current assistant module switches on mount and when tasks_kernel changes.
  useEffect(() => {
    if (!manager) return;
    const controller = new AbortController();
    void fetchModules({ signal: controller.signal });
    const offSettings = onHubEvent("assistant_settings", (event) => {
      if (event.manager === manager) void fetchModules({ dedupe: false });
    });
    return () => {
      controller.abort();
      offSettings();
    };
  }, [manager, kernelOn, fetchModules]);

  // Watch the roster for the restarted Manager to drop/reconnect, then refresh modules and features.
  useEffect(() => {
    if (restartPhase !== "restarting" || !manager) return;
    const baseline = restartBaselineRef.current ?? { beforeSince: "", startedAt: Date.now(), sawOffline: false };
    let cancelled = false;
    let finishing = false;
    let pollTimer: ReturnType<typeof setInterval> | null = null;
    let timeoutTimer: ReturnType<typeof setTimeout> | null = null;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;

    const clearTimers = () => {
      if (pollTimer !== null) clearInterval(pollTimer);
      if (timeoutTimer !== null) clearTimeout(timeoutTimer);
      if (retryTimer !== null) clearTimeout(retryTimer);
      pollTimer = null;
      timeoutTimer = null;
      retryTimer = null;
    };

    const finishReconnect = async () => {
      if (finishing || cancelled) return;
      finishing = true;
      clearTimers();

      let refreshed: AssistantModulesView | null = null;
      try {
        refreshed = await getAssistantModules(manager, { dedupe: false });
      } catch (e) {
        if (!cancelled && e instanceof ApiError && e.status === 503 && e.code === "assistant_offline") {
          await new Promise<void>((resolve) => {
            retryTimer = setTimeout(resolve, POST_RECONNECT_RETRY_MS);
          });
          if (!cancelled) {
            try {
              refreshed = await getAssistantModules(manager, { dedupe: false });
            } catch {
              // Keep graceful state below if still settling.
            }
          }
        } else if (!cancelled && isAssistantModulesUnsupported(e)) {
          setServerMode("unsupported");
          setServerView(null);
        }
      }
      if (cancelled || !mountedRef.current) return;
      if (refreshed) {
        loadSeqRef.current++;
        syncPersonalTodosModuleView(manager, refreshed);
        setServerMode("ready");
        setServerView(refreshed);
      }
      if (sameManager(manager, shownManager())) {
        void refreshAssistant().catch(() => {});
      }
      // Re-handshake the live WebSocket so hello refreshes hub-advertised module.* features immediately.
      if (isOpen()) reconnectNow();
      setRestartPhase("restarted");
      setRestartError(null);
    };

    const inspectRoster = (list: ManagerList | null) => {
      if (cancelled || finishing) return;
      const record = managerOf(list, manager);
      if (record && !record.online) {
        baseline.sawOffline = true;
        return;
      }
      if (!record?.online) return;
      const sinceMs = record.since ? Date.parse(record.since) : Number.NaN;
      const reconnected = baseline.sawOffline
        || (baseline.beforeSince !== "" && Boolean(record.since) && record.since !== baseline.beforeSince)
        || (Number.isFinite(sinceMs) && sinceMs >= baseline.startedAt);
      if (reconnected) void finishReconnect();
    };

    const unsubscribe = subscribeRoster(() => inspectRoster(currentRoster()));
    inspectRoster(currentRoster());

    pollTimer = setInterval(() => {
      if (!cancelled && !finishing) void loadRoster();
    }, RESTART_POLL_MS);

    timeoutTimer = setTimeout(() => {
      if (cancelled || finishing) return;
      finishing = true;
      clearTimers();
      void (async () => {
        const view = await fetchModules({ dedupe: false });
        if (cancelled || !mountedRef.current) return;
        if (view && !view.restart_required) {
          if (sameManager(manager, shownManager())) void refreshAssistant().catch(() => {});
          if (isOpen()) reconnectNow();
          setRestartPhase("restarted");
        } else {
          setRestartPhase("timeout");
        }
      })();
    }, RESTART_TIMEOUT_MS);

    return () => {
      cancelled = true;
      clearTimers();
      unsubscribe();
    };
  }, [restartPhase, manager, fetchModules]);

  const handleServerToggle = async (spec: SubordinateModuleSpec, nextOn: boolean) => {
    if (!kernelOn || savingModule !== null || restartPhase === "requesting" || restartPhase === "restarting") return;
    setSaveError(null);
    setSavedNotice(false);
    if (restartPhase === "restarted" || restartPhase === "timeout") setRestartPhase("idle");
    setSavingModule(spec.id);
    setOptimistic({ id: spec.id, nextOn });
    try {
      const updated = await setAssistantModuleState(manager, spec.id, nextOn ? "enabled" : "disabled");
      if (!mountedRef.current) return;
      loadSeqRef.current++;
      syncPersonalTodosModuleView(manager, updated);
      setServerMode("ready");
      setServerView(updated);
      setSavingModule(null);
      setOptimistic(null);
      if (nextOn) {
        if (moduleSwitchedOff(spec.id)) setModuleSwitchedOff(spec.id, false);
        if (spec.hasSidebarPage) showTurnedOnPage(spec.id);
      }
      setSavedNotice(true);
    } catch (e) {
      if (!mountedRef.current || isAbort(e)) return;
      setSavingModule(null);
      setOptimistic(null);
      setSaveError(errorText(e));
      setSavedNotice(false);
    }
  };

  const runRestart = async () => {
    if (!manager || restartPhase === "requesting" || restartPhase === "restarting") return;
    setRestartError(null);
    setRestartPhase("requesting");
    const current = managerOf(currentRoster(), manager);
    restartBaselineRef.current = {
      beforeSince: current?.since ?? "",
      startedAt: Date.now(),
      sawOffline: current ? !current.online : false,
    };
    try {
      const res = await restartManager(manager);
      if (!mountedRef.current) return;
      if (!res?.ok) {
        setRestartPhase("idle");
        setConfirmOpen(false);
        setRestartError(t("settings-labs.manager_restart_err_restart_unsupported"));
        return;
      }
      setConfirmOpen(false);
      setRestartPhase("restarting");
    } catch (e) {
      if (!mountedRef.current || isAbort(e)) return;
      setRestartPhase("idle");
      setConfirmOpen(false);
      setRestartError(restartManagerError(e));
    }
  };

  // One switch splits To-dos (#24893, K1): the Task Kernel just turned on here, so Personal To-dos is turned on too and
  // the assistant restarts in place, this bar saying how it goes (restarting, done, or why not, in plain words). A
  // Personal To-dos the owner turned off (`disabled`, #24980) stays off: only one never chosen is turned on.
  const runRestartRef = useRef(runRestart);
  runRestartRef.current = runRestart;
  useEffect(() => onTasksKernelTurnedOn((turned) => {
    if (!sameManager(turned, manager)) return;
    void (async () => {
      // read here, not through fetchModules: the switch also reloads the modules (kernelOn changed), and the newer load
      // would drop this one as stale
      let view: AssistantModulesView;
      try {
        view = await getAssistantModules(manager, { dedupe: false });
      } catch {
        return;
      }
      if (!mountedRef.current || view.loaded.includes(PERSONAL_TODOS) || view.disabled.includes(PERSONAL_TODOS)) return;
      if (!isModuleSavedEnabled(view, PERSONAL_TODOS)) {
        setSavingModule(PERSONAL_TODOS);
        try {
          const updated = await setAssistantModuleState(manager, PERSONAL_TODOS, "enabled");
          if (!mountedRef.current) return;
          loadSeqRef.current++;
          setServerView(updated);
          if (moduleSwitchedOff(PERSONAL_TODOS)) setModuleSwitchedOff(PERSONAL_TODOS, false);
        } catch (e) {
          if (mountedRef.current && !isAbort(e)) setSaveError(errorText(e));
          return;
        } finally {
          if (mountedRef.current) setSavingModule(null);
        }
      }
      await runRestartRef.current();
    })();
  }), [manager]);

  const activeServerView = serverMode === "ready" ? serverView : null;
  const restartRequired = activeServerView?.restart_required === true;
  const isRestarting = restartPhase === "requesting" || restartPhase === "restarting";

  const restartBadge = isRestarting ? (
    <Pill tone="orange">{t("settings-labs.manager_restart_restarting_badge")}</Pill>
  ) : restartPhase === "restarted" && !restartRequired ? (
    <Pill tone="green">{t("settings-labs.manager_restart_done_badge")}</Pill>
  ) : restartRequired ? (
    <SettingMetaBadge kind="restart" />
  ) : managerRecord && !managerRecord.online ? (
    <Pill>{t("settings-labs.manager_restart_offline_badge")}</Pill>
  ) : (
    <Pill tone="green">{t("settings-labs.manager_restart_online_badge")}</Pill>
  );

  const restartHint = confirmOpen
    ? t("settings-labs.manager_restart_confirm_hint", { name: assistantName })
    : isRestarting
      ? t("settings-labs.manager_restart_waiting_hint", { name: assistantName })
      : restartPhase === "restarted" && !restartRequired
        ? t("settings-labs.manager_restart_done_hint", { name: assistantName })
        : restartPhase === "timeout"
          ? t("settings-labs.manager_restart_timeout", { name: assistantName })
          : restartRequired
            ? t("settings-labs.manager_restart_needed_hint")
            : t("settings-labs.manager_restart_idle_hint");

  return (
    <div
      data-tasks-kernel-modules=""
      data-kernel-enabled={kernelOn ? "true" : "false"}
      className="border-t border-line bg-inset px-4 py-3"
    >
      <div className="mb-2 flex items-center justify-between gap-2">
        <h3 className="text-label font-medium text-ink-2">
          {t("settings-labs.tasks_kernel_modules_title")}
        </h3>
        <span aria-live="polite" className={savedNotice ? "text-submeta text-green" : "sr-only"}>
          {savedNotice && t("settings-configuration.saved")}
        </span>
      </div>

      {saveError && (
        <p role="alert" className="mb-2 text-submeta leading-snug text-red">
          {saveError}
        </p>
      )}

      <div className="flex flex-col gap-2.5">
        {SUBORDINATE_MODULES.map((spec) => (
          <SubordinateModuleRow
            key={spec.id}
            spec={spec}
            kernelSupported={kernelSupported}
            kernelOn={kernelOn}
            serverView={activeServerView}
            saving={savingModule === spec.id}
            optimisticOn={optimistic?.id === spec.id ? optimistic.nextOn : null}
            restarting={isRestarting}
            onServerToggle={(s, nextOn) => void handleServerToggle(s, nextOn)}
            onBrowserSaved={() => setSavedNotice(true)}
            onSaveError={(msg) => {
              setSaveError(msg);
              if (msg) setSavedNotice(false);
            }}
          />
        ))}
      </div>

      {manager && (
        <div
          data-manager-restart-bar=""
          data-restart-required={restartRequired ? "true" : "false"}
          data-restart-phase={restartPhase}
          className="mt-3 flex flex-col gap-2 rounded-control border border-line bg-surface px-3 py-2.5"
        >
          <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-1.5">
                <span data-testid="manager-restart-target" className="text-meta font-medium text-ink">
                  {t("settings-labs.manager_restart_title", { name: assistantName })}
                </span>
                {restartBadge}
              </div>
              <p
                data-testid="manager-restart-status"
                aria-live="polite"
                className="mt-0.5 text-submeta leading-snug text-ink-2"
              >
                {restartHint}
              </p>
            </div>

            <div
              className="flex shrink-0 items-center gap-1.5 self-end sm:self-center"
              onKeyDown={(e) => {
                if (e.key !== "Escape" || !confirmOpen || isRestarting) return;
                e.preventDefault();
                e.stopPropagation();
                setConfirmOpen(false);
              }}
            >
              {confirmOpen ? (
                <>
                  <Button
                    size="sm"
                    tone="quiet"
                    testId="manager-restart-cancel"
                    disabled={isRestarting}
                    onClick={() => setConfirmOpen(false)}
                  >
                    {t("common.cancel")}
                  </Button>
                  <Button
                    size="sm"
                    tone="danger"
                    testId="manager-restart-confirm"
                    busy={restartPhase === "requesting"}
                    onClick={() => void runRestart()}
                  >
                    {t("settings-labs.manager_restart_confirm")}
                  </Button>
                </>
              ) : (
                <Button
                  size="sm"
                  tone={restartRequired ? "accent" : "secondary"}
                  icon="retry"
                  testId="manager-restart-button"
                  busy={isRestarting}
                  disabled={isRestarting}
                  onClick={() => {
                    setRestartError(null);
                    setConfirmOpen(true);
                  }}
                >
                  {t("settings-labs.manager_restart_action")}
                </Button>
              )}
            </div>
          </div>

          {restartError && (
            <p role="alert" data-testid="manager-restart-error" className="text-submeta leading-snug text-red">
              {restartError}
            </p>
          )}
        </div>
      )}
    </div>
  );
}

export function TasksKernelModules({ manager }: { manager: string }) {
  return <TasksKernelModulesBody key={manager} manager={manager} />;
}
