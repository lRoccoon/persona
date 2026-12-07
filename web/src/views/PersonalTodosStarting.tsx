// Personal To-dos' page while its module is not up, with To-dos already split (#24893, lib/todos-split.ts): never
// To-dos again, never a blank or "not found" page. It says how far Personal To-dos is, in plain words, with the one
// step left: show it again when hidden only in this browser (#24955), turn it on (saved, then the assistant restarts),
// or restart the assistant; while the assistant restarts, a spinner; if it does not come up, why, with Try again. Once
// the module is up the page itself takes over (views/TodosSplitGate.tsx, PersonalTodosGate). A lazy page: only this
// address loads it.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { moduleFeature } from "../core/module-flags";
import { hubServes, subscribeModules } from "../core/module-host";
import { moduleSwitchedOff } from "../core/module-switch";
import { setModuleSwitchedOff } from "../core/module-switch-write";
import { t } from "../i18n";
import { ApiError, errorText, isAbort } from "../lib/api";
import { useShownManager } from "../lib/manager-choice";
import { isOpen, reconnectNow, refreshAssistant } from "../lib/store";
import { PERSONAL_TODOS_PAGE, syncPersonalTodosModuleView } from "../lib/todos-split";
import { Button, IconButton, Spinner } from "../ui/atoms";
import { Empty } from "../ui/Empty";
import { getAssistantModules, isAssistantModulesUnsupported, isModuleSavedEnabled, restartManager, restartManagerError, setAssistantModuleState } from "./settings/assistant-modules";

/** How long a restart may take before the page says it did not come up. */
const START_TIMEOUT_MS = 90_000;
/** How often the page asks whether the restarted assistant has Personal To-dos. */
const START_POLL_MS = 2_000;

type Phase =
  | { k: "checking" }
  | { k: "hidden" }
  | { k: "off" }
  | { k: "restart" }
  | { k: "starting" }
  | { k: "failed"; why: string }
  | { k: "unsupported" };

const offline = (e: unknown) => e instanceof ApiError && e.status === 503;
const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

export function PersonalTodosStarting({ onToggleSidebar }: { onToggleSidebar?: () => void }) {
  const manager = useShownManager();
  const browserHidden = useSyncExternalStore(
    subscribeModules,
    () => moduleSwitchedOff(PERSONAL_TODOS_PAGE),
    () => false,
  );
  const [phase, setPhase] = useState<Phase>({ k: "checking" });
  const run = useRef(0);
  const serverLoaded = useRef(false);

  /** The assistant has loaded the module: the hello that names it is asked for, and the gate swaps the page in. */
  const loaded = useCallback(() => {
    void refreshAssistant().catch(() => {});
    if (isOpen()) reconnectNow();
  }, []);

  /** Waits for the restarted assistant to have Personal To-dos, saying so if it does not within START_TIMEOUT_MS. */
  const waitForStart = useCallback(async (mine: number) => {
    setPhase({ k: "starting" });
    const until = Date.now() + START_TIMEOUT_MS;
    while (run.current === mine && Date.now() < until) {
      await wait(START_POLL_MS);
      if (run.current !== mine) return;
      try {
        const view = await getAssistantModules(manager, { dedupe: false });
        if (run.current !== mine) return;
        syncPersonalTodosModuleView(manager, view);
        if (view.loaded.includes(PERSONAL_TODOS_PAGE)) {
          serverLoaded.current = true;
          if (moduleSwitchedOff(PERSONAL_TODOS_PAGE)) return setPhase({ k: "hidden" });
          return loaded();
        }
      } catch (e) {
        if (!offline(e) && !isAbort(e)) return setPhase({ k: "failed", why: errorText(e) });
      }
    }
    if (run.current === mine) setPhase({ k: "failed", why: t("todos-split.start_timeout") });
  }, [manager, loaded]);

  const restart = useCallback(async () => {
    const mine = ++run.current;
    if (moduleSwitchedOff(PERSONAL_TODOS_PAGE)) setModuleSwitchedOff(PERSONAL_TODOS_PAGE, false);
    setPhase({ k: "starting" });
    try {
      const res = await restartManager(manager);
      if (run.current !== mine) return;
      if (!res?.ok) return setPhase({ k: "failed", why: t("settings-labs.manager_restart_err_restart_unsupported") });
      await waitForStart(mine);
    } catch (e) {
      if (run.current === mine && !isAbort(e)) setPhase({ k: "failed", why: restartManagerError(e) });
    }
  }, [manager, waitForStart]);

  const turnOn = useCallback(async () => {
    const mine = ++run.current;
    if (moduleSwitchedOff(PERSONAL_TODOS_PAGE)) setModuleSwitchedOff(PERSONAL_TODOS_PAGE, false);
    setPhase({ k: "starting" });
    try {
      const view = await setAssistantModuleState(manager, PERSONAL_TODOS_PAGE, "enabled");
      syncPersonalTodosModuleView(manager, view);
      if (run.current === mine) await restart();
    } catch (e) {
      if (run.current === mine && !isAbort(e)) setPhase({ k: "failed", why: errorText(e) });
    }
  }, [manager, restart]);

  const showHere = useCallback(() => {
    setModuleSwitchedOff(PERSONAL_TODOS_PAGE, false);
    if (serverLoaded.current && !hubServes(moduleFeature(PERSONAL_TODOS_PAGE), undefined, manager)) {
      setPhase({ k: "starting" });
      loaded();
    }
  }, [manager, loaded]);

  const check = useCallback(async () => {
    const mine = ++run.current;
    serverLoaded.current = false;
    setPhase({ k: "checking" });
    try {
      const view = await getAssistantModules(manager, { dedupe: false });
      if (run.current !== mine) return;
      syncPersonalTodosModuleView(manager, view);
      if (view.loaded.includes(PERSONAL_TODOS_PAGE)) {
        serverLoaded.current = true;
        if (moduleSwitchedOff(PERSONAL_TODOS_PAGE)) return setPhase({ k: "hidden" });
        setPhase({ k: "starting" });
        return loaded();
      }
      setPhase({ k: isModuleSavedEnabled(view, PERSONAL_TODOS_PAGE) ? "restart" : "off" });
    } catch (e) {
      if (run.current !== mine || isAbort(e)) return;
      // a restart under way (the assistant is offline meanwhile), the version without the switch, or another failure
      if (offline(e)) return void waitForStart(mine);
      setPhase(isAssistantModulesUnsupported(e) ? { k: "unsupported" } : { k: "failed", why: errorText(e) });
    }
  }, [manager, loaded, waitForStart]);

  useEffect(() => {
    void check();
    return () => void run.current++;
  }, [check]);

  useEffect(() => {
    if (!serverLoaded.current) return;
    if (browserHidden) {
      if (phase.k !== "hidden") {
        run.current++;
        setPhase({ k: "hidden" });
      }
    } else if (phase.k === "hidden" && !hubServes(moduleFeature(PERSONAL_TODOS_PAGE), undefined, manager)) {
      setPhase({ k: "starting" });
      loaded();
    }
  }, [browserHidden, phase.k, manager, loaded]);

  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
        <h1 className="text-base font-semibold text-ink">{t("sidebar.nav_personal_todos")}</h1>
      </header>
      <div className="flex min-h-0 flex-1 flex-col pb-[10vh]" role="status" aria-live="polite" data-personal-todos-starting={phase.k}>
        {phase.k === "checking" || phase.k === "starting" ? (
          <div className="flex flex-1 flex-col items-center justify-center gap-3 px-6 text-center">
            <Spinner size={18} />
            <div className="text-sm text-ink-2">{t(phase.k === "checking" ? "todos-split.checking" : "todos-split.starting")}</div>
          </div>
        ) : phase.k === "hidden" ? (
          <Empty icon="checklist" title={t("todos-split.hidden_title")} detail={t("todos-split.hidden_detail")}
            action={<Button tone="primary" onClick={showHere}>{t("todos-split.show_here")}</Button>} />
        ) : phase.k === "off" ? (
          <Empty icon="checklist" title={t("todos-split.off_title")} detail={t("todos-split.off_detail")}
            action={<Button tone="primary" onClick={() => void turnOn()}>{t("todos-split.turn_on")}</Button>} />
        ) : phase.k === "restart" ? (
          <Empty icon="checklist" title={t("todos-split.restart_title")} detail={t("todos-split.restart_detail")}
            action={<Button tone="primary" onClick={() => void restart()}>{t("todos-split.restart")}</Button>} />
        ) : phase.k === "unsupported" ? (
          <Empty icon="checklist" title={t("todos-split.failed_title")} detail={t("todos-split.unsupported")} />
        ) : (
          <Empty icon="warning" title={t("todos-split.failed_title")} detail={phase.why}
            action={<Button tone="secondary" onClick={() => void check()}>{t("todos-split.retry")}</Button>} />
        )}
      </div>
    </div>
  );
}
