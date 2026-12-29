// The shell's side of the keyboard shortcuts (lib/shortcuts.ts, docs/web/web.md "Keyboard shortcuts"): what each command does here,
// and the one keydown listener that dispatches them. Mounted once, by the shell.
import { t } from "../i18n";
import { useEffect, useRef } from "react";
import { toast } from "../ui/atoms";
import { AGENT_GROUPINGS, type AgentGrouping } from "./agent-groups";
import { highlightsEnabled } from "./agents-grouping";
import { adjacentTab, machineAt, panelToggle, terminalChat, type PaneRef } from "./shortcut-nav";
import { closeHelp, toggleHelp } from "./shortcut-help";
import { focusInColumn, toggleMaximized, toggleSidebarColumn } from "./layout";
import { workspaceLab } from "./labs";
import { closePalette, getPalette, togglePalette, type PaletteMode } from "./palette-state";
import { closePanel, getPanel, openPanel, type Panel } from "./panel";
import { splitSubagentLink } from "./subagent-link";
import { inWorkView, navigate, withWorkView, type Route } from "./router";
import { agentDefaultView } from "./agent-default-view";
import { canShowTerminal, readView, rememberView, resolveView } from "./session-view";
import { cycleGrouping, groupingLabel, locateInSidebar, setAllFolded, stepSidebarRow, type SidebarLocateTarget } from "./sidebar-api";
import { focusWaitingCard } from "./waiting-card-focus";
import { COMPOSER_INPUT, focusComposerInput } from "./dock-focus";
import { dispatchKey, registerShortcut } from "./shortcuts";
import { HOME_FEATURE } from "./shell-entry";
import { getSession, getState } from "./store";

export interface ShortcutContext {
  route: Route;
  /** The conversation on the page. */
  pane?: PaneRef;
  locateTarget?: SidebarLocateTarget | null;
  workPaneAvailable?: (pane: PaneRef) => boolean;
  /** A phone-width screen: the sidebar is a drawer, there is no column to hide. */
  narrow: boolean;
  toggleDrawer: () => void;
  /** Closes the drawer (a no-op when it is shut), as a tap on one of its rows does. */
  closeDrawer?: () => void;
}

/** ⌘K / ⌘⇧P and ⌘/: the palette and the shortcut help take each other's place, never one over the other (with two
 *  modals stacked Esc and Tab serve only the top one, and the one under it waits behind for its own Esc). Closing one and
 *  opening the other in one render gives the focus back where the first was opened from (ui/overlay.ts useModalFocus). */
export function paletteKey(mode: PaletteMode) {
  closeHelp();
  togglePalette(mode);
}
export function helpKey() {
  if (getPalette().open) closePalette();
  toggleHelp();
}

/** The panel ⌘B closed last, to bring back. */
let lastPanel: Panel | null = null;

/** An overview-origin detail is valid only while that overview is open. Invalidate its visible and Cmd+B-remembered
 * states together when the origin goes away; a list-origin detail and an unrelated remembered panel stay untouched. */
export function invalidateOverviewPanel(mid: string, sid: string) {
  const dependent = (p: Panel | null) =>
    (p?.kind === "background" && p.from === "overview" && p.mid === mid && p.sid === sid) ||
    (p?.kind === "subagent" && p.from === "overview" && (p.parentMid ?? p.mid) === mid && (p.parentSid ?? splitSubagentLink(p.sid)?.parent) === sid);
  if (dependent(lastPanel)) lastPanel = null;
  if (dependent(getPanel())) closePanel();
}

/** The narrow layout's sidebar drawer's label (App.tsx): a modal dialog the page's shortcuts don't stand aside for. */
export const SIDEBAR_LABEL = t("lib-use-shortcuts.sidebar");

/** What stands over the page for the shortcut dispatcher: the sidebar drawer is exempt from overlay gating (as
 *  before); the narrow side panel is a modal overlay that only its own panel/sidebar toggle commands may act on; a
 *  palette, another modal dialog or a menu over the panel blocks every command without `overlay: true`. */
export type OverlayState = "none" | "drawer" | "panel" | "blocked";

const openOverlay = (el: Element) => !el.closest("[data-closing], [inert]");

export function overlayState(doc: Pick<Document, "querySelector" | "querySelectorAll"> = document): OverlayState {
  if (doc.querySelector("[data-shortcut-layer]")) return "blocked";
  const modals = [...doc.querySelectorAll('[role="dialog"][aria-modal="true"]')].filter(openOverlay);
  const panels = modals.filter((el) => el.matches("aside[data-side-panel]"));
  const others = modals.filter((el) => !el.matches("aside[data-side-panel]") && el.getAttribute("aria-label") !== SIDEBAR_LABEL);
  if (others.length) return "blocked";
  if (!panels.length) return modals.length ? "drawer" : "none";
  if (panels.length !== 1) return "blocked";
  // A menu, alertdialog or native dialog above the panel blocks even the panel's own toggles.
  if ([...doc.querySelectorAll('[role="menu"], [role="alertdialog"], dialog[open]')].some(openOverlay)) return "blocked";
  return "panel";
}

/** Commands that still run while the narrow side panel is the active modal overlay: Mod+B closes it, Mod+Alt+B
 *  hands off to the drawer. Everything else waits for the panel to close, as over any other modal. */
const PANEL_OVERLAY_EXEMPT = ["right-panel", "left-sidebar"] as const;

const visible = (el: Element) => el.getClientRects().length > 0 && !el.closest("[inert]") && getComputedStyle(el).visibility !== "hidden";
const enabledInput = (el: HTMLElement) => !el.matches(":disabled,[aria-disabled=true]") && !el.closest("fieldset:disabled") && visible(el);

/** ⌘I: the conversation's input box, else the terminal that is showing. */
function focusInput(route: Route): boolean {
  const chat = ["session", "tab", "persona", "persona-new", "agent-new", "agents", "split"].includes(route.name);
  let box: HTMLElement | undefined;
  if (chat) {
    const scopeRoot: ParentNode =
      route.name === "split"
        ? document.querySelector('[data-split-pane][data-focused="true"]') ??
          document.querySelector("[data-split-pane]") ??
          document.querySelector("main") ??
          document
        : document.querySelector("main") ?? document;
    const composers = [...scopeRoot.querySelectorAll<HTMLElement>(COMPOSER_INPUT)];
    box = composers.length
      ? composers.find(enabledInput)
      : [...scopeRoot.querySelectorAll<HTMLTextAreaElement>("textarea:not(.xterm-helper-textarea)")].find(enabledInput);
    if (!box && scopeRoot.querySelector("[data-composer-collapsed-bar]")) {
      window.dispatchEvent(
        new CustomEvent("persona:expand-composer", {
          detail: { targetContainer: scopeRoot instanceof Element ? scopeRoot : null },
        }),
      );
      return true;
    }
  }
  const el = box ?? [...document.querySelectorAll<HTMLTextAreaElement>(".xterm-helper-textarea")].find((t) => visible(t.closest(".xterm") ?? t));
  if (!el) return false;
  focusComposerInput(el);
  return true;
}

/** Registers the commands while the shell is mounted, and listens for the keys that run them. */
export function useShortcuts(ctx: ShortcutContext) {
  const at = useRef(ctx);
  at.current = ctx;

  useEffect(() => {
    const off = [
      registerShortcut("jump", () => paletteKey("jump")),
      registerShortcut("commands", () => paletteKey("command")),
      registerShortcut("help", helpKey),
      registerShortcut("settings", () => navigate({ name: "settings" })),
      // what a click on the sidebar's Persona row does: the main conversation (#5581)
      registerShortcut("persona", () => {
        navigate({ name: "persona" });
        // a route change closes the drawer (App.tsx); already on Persona it would stay open over it
        if (at.current.narrow) at.current.closeDrawer?.();
      }),
      // the Terminal page (/shell), where the hub opens My terminals; else the key is left to the page. On the page
      // already it takes the place of the shell on screen (which the page puts back), so Back does not repeat it.
      registerShortcut("open-terminal", () => {
        if (!getState().features.includes(HOME_FEATURE)) return false;
        navigate({ name: "shell" }, at.current.route.name === "shell");
        if (at.current.narrow) at.current.closeDrawer?.();
      }),
      registerShortcut("machine", ({ digit }) => {
        const m = machineAt(getState().machines, digit ?? 0);
        if (!m) return false;
        navigate({ name: "machine", mid: m.id });
      }),
      registerShortcut("left-sidebar", () => {
        if (at.current.narrow) at.current.toggleDrawer();
        else toggleSidebarColumn(focusInColumn());
      }),
      registerShortcut("maximize", () => (at.current.narrow ? false : void toggleMaximized())),
      registerShortcut("terminal-chat", () => {
        const { route, pane, workPaneAvailable } = at.current;
        const inWork = inWorkView(route);
        const can = !!pane && canShowTerminal(getSession(pane.mid, pane.sid)) && (!inWork || workPaneAvailable?.(pane) === true);
        const url = route.name === "session" || route.name === "tab" ? route.view : undefined;
        const to = terminalChat(route, pane ? resolveView(url, readView(pane.mid, pane.sid), can, agentDefaultView()) : "chat", can);
        if (!to) return false;
        if (pane && (to.go.name === "session" || to.go.name === "tab") && to.go.view) rememberView(pane.mid, pane.sid, to.go.view);
        // on an agent's page the view changes in place: Back leaves the page, it does not undo each ⌘J
        navigate(to.go, route.name === "session" || route.name === "tab");
      }),
      registerShortcut("right-panel", () => {
        const current = getPanel();
        const pane = at.current.pane;
        const session = pane ? getSession(pane.mid, pane.sid) : undefined;
        const to = panelToggle(current, lastPanel, pane, session?.cwd, Boolean(session && !session.assistant) && workspaceLab());
        if (!to) return false;
        if ("close" in to) {
          lastPanel = current;
          closePanel();
        } else openPanel(to.open, { push: false });
      }),
      registerShortcut("focus-input", () => focusInput(at.current.route)),
      // the card then answers on its own keys (lib/card-keys.ts, Interactions.tsx)
      registerShortcut("focus-card", () => focusWaitingCard()),
      registerShortcut("prev-tab", () => step(-1)),
      registerShortcut("next-tab", () => step(1)),
      registerShortcut("locate-in-sidebar", () => {
        const target = at.current.locateTarget;
        if (!target) return false;
        locateInSidebar(target);
      }),
      registerShortcut("sidebar-grouping", () => {
        const st = getState();
        const offered: AgentGrouping[] = [
          ...(highlightsEnabled() ? ["highlights" as const] : []),
          ...AGENT_GROUPINGS.map((g) => g.key).filter((k) => st.todosSupported !== false || k !== "todo"),
        ];
        toast(t("lib-use-shortcuts.grouping_toast", { grouping: groupingLabel(cycleGrouping(offered)) }));
      }),
      registerShortcut("prev-row", () => stepSidebarRow(-1)),
      registerShortcut("next-row", () => stepSidebarRow(1)),
      registerShortcut("collapse-tree", () => setAllFolded(true)),
      registerShortcut("expand-tree", () => setAllFolded(false)),
    ];
    function step(dir: 1 | -1): boolean | void {
      const s = getState();
      const to = adjacentTab(s.machines, Object.values(s.sessions).flat().filter((x) => !x.unlisted), at.current.pane, dir);
      if (!to) return false;
      navigate(withWorkView(to, inWorkView(at.current.route)));
    }
    const key = (e: KeyboardEvent) => {
      const state = overlayState();
      void dispatchKey(e, {
        overlay: state !== "none" && state !== "drawer",
        overlayExempt: state === "panel" ? PANEL_OVERLAY_EXEMPT : undefined,
      });
    };
    addEventListener("keydown", key);
    return () => {
      removeEventListener("keydown", key);
      off.forEach((f) => f());
    };
  }, []);
}
