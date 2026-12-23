// Loaded when a sidebar conversation menu opens; the first screen does not carry its delete and arrange controls (#12017).
import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { canStartFreshSession, COMPACT_FEATURE, NEW_MAIN_FEATURE } from "../lib/compaction";
import { canConvertDirectionToPin, canPinConversation, endDirectionAndPin, setConversationPinned } from "../lib/assistant-conversation-pin-actions";
import { conversationPinsOrthogonal, isConversationPinned } from "../lib/assistant-conversation-pins";
import { groupOf } from "../lib/conversation-group-actions";
import { groupWriteCurrent, type GroupWriteContext } from "../lib/conversation-groups-scope";
import type { GroupEditorSource } from "./use-sidebar-groups";
import { useCanDeleteConversation } from "../lib/conversation-delete";
import { canFileSessionToDirection, useDirectionSessionsOn } from "../lib/direction-sessions-gate";
import { useDirectionTree } from "../lib/direction-tree";
import { CLEAR_MAIN_FEATURE, clearMainContext, useMainClearing } from "../lib/main-clear";
import { formerMainMenuItems, useFormerMainChats } from "../lib/former-main";
import { leaderOrderAfterStep, saveLeaderOrder } from "../lib/leader-order-save";
import { navigate, routeAt, type Route } from "../lib/router";
import { sameValue } from "../lib/stable-lines";
import { channelChoice } from "../lib/labs-catalog";
import { getState, hubHas, useStore } from "../lib/store";
import { hue } from "../lib/extension-ui-colors";
import type { ConversationGroup, Session } from "../lib/types";
import { useSidebarTimeSort } from "../lib/sidebar-time-sort";
import { useConversationArrange } from "../lib/use-conversation-arrange";
import { usePublicUIPlacements } from "../lib/ui-placements-client";
import { NARROW, useMedia } from "../lib/viewport";
import { Dialog, Loading, Menu, type MenuItem, type ToastAction } from "../ui/atoms";
import type { MenuAt } from "../ui/menu-model";
import { t } from "../i18n";
import { groupMainSidebarMenu } from "./agent-menu-layout";
import { CONVERSATION_NEW_SEGMENT, resolveChatHeaderPlacement } from "./chat/conversation-header-placements";
import { useAssistantMenu } from "./assistant/AssistantChat";
import { assistantContextItems, conversationMenuDeps, type ConversationMenuDeps, type ConversationMenuOptions } from "./ConversationMenu";
import { ConversationDeleteConfirmation, conversationMenuItems } from "./ConversationMenuItems";
import {
  applySidebarConversationMenuPlacements,
  placementIDForConversationMenuKey,
  resolveSidebarConversationMenuPlacements,
  type ResolvedSidebarConversationMenuPlacements,
} from "./sidebar-conversation-menu-placements";
import type { DeleteConversationDialogDeps } from "./DeleteConversationDialog";
import { lazyDialog } from "./LazyOverlay";
import type { NewMainDialogDeps } from "./assistant/NewMainDialog";

const LazyDeleteConversationDialog = lazy(() => import("./DeleteConversationDialog").then((m) => ({ default: m.DeleteConversationDialog })));
const LazyNewMainDialog = lazyDialog(() => import("./assistant/NewMainDialog").then((m) => m.NewMainDialog));
const LazyMoveToDirectionDialog = lazyDialog(() => import("./MoveToDirectionDialog").then((m) => m.MoveToDirectionDialog));
const LazyDirectionAssignmentDialog = lazyDialog(() => import("./DirectionAssignmentDialog").then((m) => m.DirectionAssignmentDialog));

export interface MainCapabilities {
  canCompact: boolean;
  canClearMain: boolean;
  canNewMain: boolean;
  clearingMain: boolean;
}

const NO_MAIN_CAPABILITIES: MainCapabilities = {
  canCompact: false,
  canClearMain: false,
  canNewMain: false,
  clearingMain: false,
};

export interface ConversationRowMenuViewProps {
  s: Session;
  at: MenuAt;
  items: MenuItem[];
  deleting: boolean;
  startingNewMain?: boolean;
  movingToDirection?: boolean;
  managingDirection?: boolean;
  leader?: boolean;
  onLead?: (s: Session, on: boolean) => Promise<unknown>;
  onRefresh?: () => Promise<unknown>;
  onNavigateTo?: (to: Route) => void;
  onClose: () => void;
  onNewMainClose?: () => void;
  onNavigate?: () => void;
  menuKey?: string | number;
  dialogKey?: string | number;
  newMainDialogKey?: string | number;
  newMainScopeKey?: string;
  deleteDialogDeps?: DeleteConversationDialogDeps;
  newMainDialogDeps?: NewMainDialogDeps;
  renderMenu?: (props: {
    anchor: HTMLElement | null;
    point?: { x: number; y: number };
    onClose: () => void;
    items: MenuItem[];
    menuKey?: string | number;
  }) => ReactNode;
  renderDeleteConfirmation?: (props: {
    s: Session;
    onClose: () => void;
    dialogKey?: string | number;
  }) => ReactNode;
  renderNewMainDialog?: (props: {
    s: Session;
    onClose: () => void;
    dialogKey?: string | number;
  }) => ReactNode;
}

export interface ConversationRowMenuDeps {
  /** Optional scope partition (value or getter); switching it resets dialogs and fences stale callbacks. */
  scopeKey?: string | (() => string);
  /** Subscribe to scope changes when `scopeKey` is a getter. */
  subscribeScopeKey?: (listener: () => void) => () => void;
  /** Controlled delete eligibility or reader (bypasses `useCanDeleteConversation` when supplied). */
  canDelete?: boolean | ((s: Session, options: { main: boolean; builtIn?: boolean }) => boolean);
  /** Controlled direction-filing eligibility (bypasses `useDirectionSessionsOn` / `useDirectionTree` when supplied). */
  canMoveToDirection?: boolean;
  /** Subscribe to delete eligibility updates when `canDelete` is a reader. */
  subscribeCanDelete?: (listener: () => void) => () => void;
  /** Controlled main-chat capabilities or reader (bypasses `useStore` when supplied). */
  mainCapabilities?: Partial<MainCapabilities> | ((s: Session, options: { main: boolean; builtIn?: boolean }) => Partial<MainCapabilities>);
  /** Subscribe to main-chat capability updates when `mainCapabilities` is a reader. */
  subscribeMainCapabilities?: (listener: () => void) => () => void;
  /** Controlled delete-confirmation mode. */
  deleting?: boolean;
  /** Invoked when delete-confirmation mode toggles or resets on scope change. */
  onDeletingChange?: (deleting: boolean) => void;
  /** Controlled new-main confirmation mode. */
  startingNewMain?: boolean;
  /** Invoked when new-main confirmation mode toggles or resets on scope change. */
  onStartingNewMainChange?: (starting: boolean) => void;
  /** Partial or full overrides for `ConversationMenuDeps` passed to `conversationMenuItems`. */
  menuDeps?: Partial<ConversationMenuDeps>;
  /** Controlled pre-built base menu items or reader (bypasses `conversationMenuItems` when supplied). */
  items?: readonly MenuItem[] | (() => readonly MenuItem[]);
  /** Subscribe to controlled items updates when `items` is a getter. */
  subscribeItems?: (listener: () => void) => () => void;
  /** Custom menu item builder (replaces `conversationMenuItems` when `items` is omitted). */
  buildItems?: (
    s: Session,
    options: ConversationMenuOptions & { canDelete: boolean; onDelete: () => void },
    deps: ConversationMenuDeps,
  ) => MenuItem[];
  /** Navigate to another route (defaults to `router.navigate`). */
  navigate?: (to: Route) => void;
  /** Controlled dependencies forwarded to `DeleteConversationDialog` when confirming deletion. */
  deleteDialogDeps?: DeleteConversationDialogDeps;
  /** Controlled dependencies forwarded to `NewMainDialog` when confirming a new main chat. */
  newMainDialogDeps?: NewMainDialogDeps;
  /** Optional override for saving pinned direction leader order in tests. */
  saveLeaderOrder?: (order: string[]) => Promise<void>;
  /** Custom outer view renderer (defaults to `<ConversationRowMenuView>`). */
  renderView?: (props: ConversationRowMenuViewProps) => ReactNode;
  renderMenu?: ConversationRowMenuViewProps["renderMenu"];
  renderDeleteConfirmation?: ConversationRowMenuViewProps["renderDeleteConfirmation"];
  renderNewMainDialog?: ConversationRowMenuViewProps["renderNewMainDialog"];
}

export interface ConversationRowMenuProps {
  s: Session;
  main: boolean;
  leader?: boolean;
  pinned?: boolean;
  builtIn?: boolean;
  anchor: HTMLElement;
  at?: MenuAt;
  onClose: () => void;
  /** The ordinary conversations this one is ordered among (the sidebar's Recent): Move up / Move down / Use activity
   *  time, the keyboard's and a finger's way to what a press and hold does (hold-arrange.ts). */
  order?: readonly Session[];
  /** Visible pinned direction IDs when reordering a pinned direction from the menu (#25389). */
  leaderOrder?: readonly string[];
  /** The sidebar's groups (#25940), given when this chat may be grouped and the hub edits groups, with the group the
   *  chat is in (""): New group… / Move to group › / Remove from group. `onGroup`'s "" takes it out of its group. */
  groups?: readonly ConversationGroup[];
  group?: string;
  /** Captured at menu open. The row may have been decorated or replaced before this module loads. */
  groupSource?: {
    action: GroupWriteContext;
    chat: Session;
    onChoose?: () => void;
    edit: (source: GroupEditorSource) => void;
  };
  onGroup?: (action: { kind: "new" } | { kind: "move"; tag: string }) => void;
  onNavigate?: () => void;
  deps?: ConversationRowMenuDeps;
}

const noopSubscribe = () => () => {};

function isThenable(value: unknown): value is PromiseLike<unknown> {
  return value !== null && (typeof value === "object" || typeof value === "function") && typeof (value as PromiseLike<unknown>).then === "function";
}

function useTrackedScope(
  source: string | (() => string) | undefined,
  subscribe: ((listener: () => void) => () => void) | undefined,
) {
  const isGetter = typeof source === "function";
  const read = useCallback(() => (typeof source === "function" ? source() : (source ?? "")), [source]);
  const committedRef = useRef<{ value: string; version: number } | null>(null);
  const snapRef = useRef<{ value: string; version: number } | null>(null);
  const sub = useCallback((listener: () => void) => {
    if (!subscribe || !isGetter) return noopSubscribe();
    return subscribe(() => {
      const next = read();
      const cur = committedRef.current;
      if (!cur || next !== cur.value) {
        committedRef.current = { value: next, version: (cur?.version ?? 0) + 1 };
      }
      listener();
    });
  }, [subscribe, isGetter, read]);
  const getSnapshot = useCallback(() => {
    const next = read();
    const cur = committedRef.current;
    if (cur && next === cur.value) return cur;
    const nextVersion = cur ? cur.version + 1 : 0;
    if (snapRef.current && snapRef.current.value === next && snapRef.current.version === nextVersion) {
      return snapRef.current;
    }
    snapRef.current = { value: next, version: nextVersion };
    return snapRef.current;
  }, [read]);
  const snap = useSyncExternalStore(sub, getSnapshot, getSnapshot);
  useLayoutEffect(() => {
    committedRef.current = snap;
  }, [snap]);
  const readToken = useCallback(() => {
    const cur = read();
    const committed = committedRef.current;
    return committed && committed.value === cur ? `${committed.version}:${cur}` : `drift:${cur}`;
  }, [read]);
  return { value: snap.value, token: `${snap.version}:${snap.value}`, readToken };
}

function useCachedExternalValue<T>(
  source: T | (() => T) | undefined,
  subscribe: ((listener: () => void) => () => void) | undefined,
): T | undefined {
  const cache = useRef<{ has: boolean; value: T | undefined }>({ has: false, value: undefined });
  const getSnapshot = useCallback((): T | undefined => {
    const next = typeof source === "function" ? (source as () => T)() : source;
    if (cache.current.has && sameValue(cache.current.value, next)) {
      return cache.current.value;
    }
    cache.current = { has: true, value: next };
    return next;
  }, [source]);
  const sub = subscribe && typeof source === "function" ? subscribe : noopSubscribe;
  return useSyncExternalStore(sub, getSnapshot, getSnapshot);
}

function fenceAsync<T>(isCurrent: () => boolean, run: () => Promise<T>, fallback: T): Promise<T> {
  if (!isCurrent()) return Promise.resolve(fallback);
  let pending: Promise<T>;
  try {
    pending = Promise.resolve(run());
  } catch (error) {
    return isCurrent() ? Promise.reject(error) : Promise.resolve(fallback);
  }
  return pending.then(
    (value) => (isCurrent() ? value : fallback),
    (error) => (isCurrent() ? Promise.reject(error) : fallback),
  );
}

function runSingleFlight<T>(
  pending: Set<string>,
  key: string,
  isCurrent: () => boolean,
  isOpCurrent: () => boolean,
  run: () => T,
): T | Promise<unknown> | undefined {
  if (!isCurrent() || pending.has(key)) return undefined;
  pending.add(key);
  let result: T;
  try {
    result = run();
  } catch (error) {
    pending.delete(key);
    if (isOpCurrent()) throw error;
    return undefined;
  }
  if (!isThenable(result)) {
    pending.delete(key);
    return result;
  }
  return Promise.resolve(result).then(
    (value) => {
      pending.delete(key);
      return isOpCurrent() ? value : undefined;
    },
    (error) => {
      pending.delete(key);
      if (isOpCurrent()) return Promise.reject(error);
      return undefined;
    },
  );
}

function fenceMenuItem(
  item: MenuItem,
  epoch: number,
  pending: Set<string>,
  isMenuCurrent: () => boolean,
  isOpCurrent: () => boolean,
): MenuItem {
  const selectKey = `${epoch}:select:${item.key}`;
  const renameKey = `${epoch}:rename:${item.key}`;
  const onSelect = () => runSingleFlight(pending, selectKey, isMenuCurrent, isOpCurrent, () => item.onSelect());
  const children = !item.children
    ? undefined
    : typeof item.children === "function"
      ? () => fenceAsync(isMenuCurrent, () => (item.children as () => Promise<MenuItem[]>)(), [])
          .then((sub) => (isMenuCurrent() ? fenceMenuItems(sub, epoch, pending, isMenuCurrent, isOpCurrent) : []))
      : fenceMenuItems(item.children, epoch, pending, isMenuCurrent, isOpCurrent);
  const rename = item.rename
    ? {
        ...item.rename,
        commit: (name: string) =>
          Promise.resolve(runSingleFlight(pending, renameKey, isMenuCurrent, isOpCurrent, () => item.rename!.commit(name))) as Promise<void>,
      }
    : undefined;
  return {
    ...item,
    onSelect,
    ...(children !== undefined ? { children } : {}),
    ...(rename !== undefined ? { rename } : {}),
  };
}

function fenceMenuItems(
  items: readonly MenuItem[],
  epoch: number,
  pending: Set<string>,
  isMenuCurrent: () => boolean,
  isOpCurrent: () => boolean,
): MenuItem[] {
  return items.map((item) => fenceMenuItem(item, epoch, pending, isMenuCurrent, isOpCurrent));
}

/** Pure presentational view for a sidebar conversation row menu and its confirmation dialogs. */
export function ConversationRowMenuView({
  s,
  at,
  items,
  deleting,
  startingNewMain,
  movingToDirection,
  managingDirection,
  leader,
  onLead,
  onRefresh,
  onNavigateTo,
  onClose,
  onNewMainClose,
  onNavigate,
  menuKey,
  dialogKey,
  newMainDialogKey,
  newMainScopeKey,
  deleteDialogDeps,
  newMainDialogDeps,
  renderMenu,
  renderDeleteConfirmation,
  renderNewMainDialog,
}: ConversationRowMenuViewProps) {
  const emptyMenu = !deleting && !startingNewMain && !movingToDirection && !managingDirection && !renderMenu && items.length === 0;
  const latestOnCloseRef = useRef(onClose);
  latestOnCloseRef.current = onClose;
  useEffect(() => {
    if (emptyMenu) latestOnCloseRef.current();
  }, [emptyMenu, menuKey]);

  if (deleting) {
    if (renderDeleteConfirmation) {
      return <>{renderDeleteConfirmation({ s, onClose, dialogKey })}</>;
    }
    if (deleteDialogDeps) {
      return (
        <Suspense fallback={<Dialog open title={t("conversation-menu.delete")} onClose={onClose}><Loading /></Dialog>}>
          <LazyDeleteConversationDialog key={dialogKey} s={s} onClose={onClose} deps={deleteDialogDeps} />
        </Suspense>
      );
    }
    return <ConversationDeleteConfirmation key={dialogKey} s={s} onClose={onClose} />;
  }
  if (startingNewMain) {
    const closeNewMain = onNewMainClose ?? onClose;
    if (renderNewMainDialog) {
      return <>{renderNewMainDialog({ s, onClose: closeNewMain, dialogKey: newMainDialogKey })}</>;
    }
    return (
      <LazyNewMainDialog
        key={newMainDialogKey}
        open
        onClose={closeNewMain}
        onNavigate={onNavigate}
        session={s}
        scopeKey={newMainScopeKey}
        deps={newMainDialogDeps}
      />
    );
  }
  if (managingDirection) {
    return (
      <LazyDirectionAssignmentDialog
        key={menuKey}
        open
        session={s}
        leader={leader}
        onClose={onClose}
        onNavigate={onNavigateTo}
        onLead={onLead}
        onRefresh={onRefresh}
      />
    );
  }
  if (movingToDirection) {
    return <LazyMoveToDirectionDialog key={menuKey} open session={s} onClose={onClose} />;
  }
  if (renderMenu) {
    return <>{renderMenu({ anchor: at.anchor ?? null, point: at.point, onClose, items, menuKey })}</>;
  }
  if (items.length === 0) return null;
  return (
    // renders projected core/navigation.sidebar-conversation-menu items
    <Menu key={menuKey} anchor={at.anchor ?? null} point={at.point} onClose={onClose} align="right" width={200} items={items} />
  );
}

function DefaultCanDeleteBridge({
  s,
  main,
  builtIn,
  render,
}: {
  s: Session;
  main: boolean;
  builtIn?: boolean;
  render: (canDelete: boolean) => ReactNode;
}) {
  const canDelete = useCanDeleteConversation(s, main, builtIn);
  return <>{render(canDelete)}</>;
}

function DefaultMainCapabilitiesBridge({
  s,
  active = true,
  render,
}: {
  s: Session;
  active?: boolean;
  render: (caps: MainCapabilities) => ReactNode;
}) {
  const canCompact = useStore((st) => active && hubHas(st.features, COMPACT_FEATURE));
  const canClearMain = useStore((st) => active && hubHas(st.features, CLEAR_MAIN_FEATURE));
  const canNewMain = useStore((st) => active && hubHas(st.features, NEW_MAIN_FEATURE));
  const clearingMain = useMainClearing(s.session_id);
  return <>{render(active ? { canCompact, canClearMain, canNewMain, clearingMain } : NO_MAIN_CAPABILITIES)}</>;
}

function DefaultMoveDirectionBridge({
  s,
  active = true,
  render,
}: {
  s: Session;
  active?: boolean;
  render: (canMove: boolean) => ReactNode;
}) {
  const enabled = useDirectionSessionsOn();
  const tree = useDirectionTree(active);
  const assistant = useStore((st) => st.assistant);
  const canMove = active && enabled && canFileSessionToDirection(s, { tree, assistant });
  return <>{render(canMove)}</>;
}

interface ConversationRowMenuBodyProps {
  s: Session;
  main: boolean;
  leader?: boolean;
  pinned?: boolean;
  canPin: boolean;
  canConvertToPin: boolean;
  orthogonalPins: boolean;
  builtIn?: boolean;
  anchor: HTMLElement;
  at: MenuAt;
  canDelete: boolean;
  canMoveToDirection: boolean;
  mainCaps: MainCapabilities;
  deleting: boolean;
  startingNewMain: boolean;
  movingToDirection: boolean;
  managingDirection: boolean;
  hasCustomItems: boolean;
  controlledItems?: readonly MenuItem[];
  orderItems: MenuItem[];
  groupMenu?: { groups: readonly ConversationGroup[]; group: string; choose: NonNullable<ConversationRowMenuProps["onGroup"]> };
  menuPlacements: ResolvedSidebarConversationMenuPlacements;
  effectiveEpoch: number;
  deletingGen: number;
  newMainGen: number;
  deps?: ConversationRowMenuDeps;
  depsRef: { current?: ConversationRowMenuDeps };
  onCloseRef: { current: () => void };
  onNavigateRef: { current?: () => void };
  canDeleteRef: { current: boolean };
  mainCapsRef: { current: MainCapabilities };
  pendingActionsRef: { current: Set<string> };
  isMenuCurrent: () => boolean;
  isOpCurrent: () => boolean;
  isScopeCurrent: () => boolean;
  scopeToken: string;
  openDelete: () => void;
  openNewMain: () => void;
  openMoveToDirection: () => void;
  openManageDirection: () => void;
  canSubmitNewMain: () => boolean;
}

function ConversationRowMenuBody({
  s,
  main,
  leader,
  pinned,
  canPin,
  canConvertToPin,
  orthogonalPins,
  builtIn,
  anchor,
  at,
  canDelete,
  canMoveToDirection,
  mainCaps,
  deleting,
  startingNewMain,
  movingToDirection,
  managingDirection,
  hasCustomItems,
  controlledItems,
  orderItems,
  groupMenu,
  menuPlacements,
  effectiveEpoch,
  deletingGen,
  newMainGen,
  deps,
  depsRef,
  onCloseRef,
  onNavigateRef,
  canDeleteRef,
  mainCapsRef,
  pendingActionsRef,
  isMenuCurrent,
  isOpCurrent,
  isScopeCurrent,
  scopeToken,
  openDelete,
  openNewMain,
  openMoveToDirection,
  openManageDirection,
  canSubmitNewMain,
}: ConversationRowMenuBodyProps) {
  useLayoutEffect(() => {
    canDeleteRef.current = canDelete;
    mainCapsRef.current = mainCaps;
    if (startingNewMain && !mainCaps.canNewMain) onCloseRef.current();
  }, [canDelete, canDeleteRef, mainCaps, mainCapsRef, onCloseRef, startingNewMain]);

  const menuDeps: ConversationMenuDeps = {
    rename: (session, title) =>
      fenceAsync(isOpCurrent, () => Promise.resolve((depsRef.current?.menuDeps?.rename ?? conversationMenuDeps.rename)(session, title)), undefined),
    archive: (session) =>
      fenceAsync(isOpCurrent, () => Promise.resolve((depsRef.current?.menuDeps?.archive ?? conversationMenuDeps.archive)(session)), undefined),
    unarchive: (session) => {
      const unarchiveKey = `${effectiveEpoch}:unarchive`;
      if (!isOpCurrent() || pendingActionsRef.current.has(unarchiveKey)) return Promise.resolve(undefined);
      pendingActionsRef.current.add(unarchiveKey);
      return fenceAsync(
        isOpCurrent,
        () => Promise.resolve((depsRef.current?.menuDeps?.unarchive ?? conversationMenuDeps.unarchive)(session)),
        undefined,
      ).finally(() => {
        pendingActionsRef.current.delete(unarchiveKey);
      });
    },
    end: (session) =>
      fenceAsync(isOpCurrent, () => Promise.resolve((depsRef.current?.menuDeps?.end ?? conversationMenuDeps.end)(session)), undefined),
    refresh: () =>
      fenceAsync(isOpCurrent, () => Promise.resolve((depsRef.current?.menuDeps?.refresh ?? conversationMenuDeps.refresh)()), undefined),
    lead: (session, on) =>
      fenceAsync(isOpCurrent, () => Promise.resolve((depsRef.current?.menuDeps?.lead ?? conversationMenuDeps.lead)(session, on)), undefined),
    pin: (session, on) =>
      fenceAsync(isOpCurrent, () => Promise.resolve((depsRef.current?.menuDeps?.pin ?? setConversationPinned)(session, on)), undefined),
    endAndPin: (session) =>
      fenceAsync(isOpCurrent, () => Promise.resolve((depsRef.current?.menuDeps?.endAndPin ?? endDirectionAndPin)(session)), undefined),
    compact: (session) =>
      fenceAsync(isOpCurrent, () => Promise.resolve((depsRef.current?.menuDeps?.compact ?? conversationMenuDeps.compact!)(session)), undefined),
    clearMain: (session) =>
      fenceAsync(
        isOpCurrent,
        () => {
          const override = depsRef.current?.menuDeps?.clearMain;
          if (override) return Promise.resolve(override(session));
          const customNav = depsRef.current?.navigate;
          const route = routeAt(location.href);
          const viewingMain = route?.name === "persona" && (!route.sid || route.sid === session.session_id);
          return clearMainContext(session.session_id, {
            home: (changedElsewhere) => {
              if (viewingMain || changedElsewhere) {
                (customNav ?? navigate)({ name: "persona" });
              }
            },
            afterHome: () => onNavigateRef.current?.(),
            isScopeCurrent,
          });
        },
        undefined,
      ),
    copy: (text) => {
      if (!isMenuCurrent()) return undefined;
      return (depsRef.current?.menuDeps?.copy ?? conversationMenuDeps.copy)(text);
    },
    notify: (text, tone, action?: ToastAction) => {
      if (!isOpCurrent()) return;
      const unarchiveKey = `${effectiveEpoch}:unarchive`;
      const fencedAction: ToastAction | undefined = action
        ? {
            ...action,
            run: () => {
              if (!isOpCurrent() || pendingActionsRef.current.has(unarchiveKey)) return;
              void runSingleFlight(pendingActionsRef.current, `${effectiveEpoch}:toast:${action.label}`, isOpCurrent, isOpCurrent, () => action.run());
            },
          }
        : undefined;
      (depsRef.current?.menuDeps?.notify ?? conversationMenuDeps.notify)(text, tone, fencedAction);
    },
  };

  const sideChat = useStore((st) => Boolean(!main && !builtIn && !hasCustomItems &&
    canStartFreshSession(st.assistant, s) && !st.readOnlySession && !s.deleted && !s.read_only_reason &&
    (!s.manager || !st.assistant?.manager || s.manager === st.assistant.manager)));
  const assistantMenu = useAssistantMenu(sideChat ? s : undefined, {
    scope: effectiveEpoch,
    onClose: () => { if (isMenuCurrent()) onCloseRef.current(); },
  });
  const hostingDialog = deleting || startingNewMain || movingToDirection || managingDirection || assistantMenu.dialogOpen;
  const closedDetachedAnchorRef = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    if (anchor.isConnected) {
      closedDetachedAnchorRef.current = null;
      return;
    }
    if (hostingDialog || !isMenuCurrent() || closedDetachedAnchorRef.current === anchor) return;
    closedDetachedAnchorRef.current = anchor;
    onCloseRef.current();
  });
  const baseItems: MenuItem[] = hasCustomItems
    ? [...(controlledItems ?? [])]
    : (deps?.buildItems ?? conversationMenuItems)(
        s,
        {
          main,
          leader,
          pinned,
          canPin,
          canConvertToPin,
          orthogonalPins,
          builtIn,
          canDelete,
          onDelete: openDelete,
          ...(orthogonalPins && !main && !builtIn ? { onManageDirection: openManageDirection } : {}),
          ...(!orthogonalPins && canMoveToDirection ? { onMoveToDirection: openMoveToDirection } : {}),
          canCompact: mainCaps.canCompact,
          canClearMain: mainCaps.canClearMain,
          canNewMain: mainCaps.canNewMain,
          clearingMain: mainCaps.clearingMain,
          onNewMain: openNewMain,
        },
        menuDeps,
      );

  if (sideChat) {
    const context = assistantContextItems(s, { canCompact: mainCaps.canCompact }, true, menuDeps);
    const { newSegment } = assistantMenu;
    if (newSegment && menuPlacements.showNewSegment) {
      const { overflow } = resolveChatHeaderPlacement(0, { id: CONVERSATION_NEW_SEGMENT, ...newSegment });
      for (const action of overflow) context.push({ ...action, keepOpen: true });
    }
    baseItems.unshift(...context);
    const project = leader && menuPlacements.showProject && assistantMenu.items.find((item) => item.key === "conversation-project");
    if (project) baseItems.unshift({ ...project, keepOpen: true });
  }
  if (leader && !main && !builtIn && !orthogonalPins) {
    baseItems.unshift(
      // host-owned direction details shortcut
      {
      key: "direction-detail",
      label: t("external-sources.direction_details"),
      icon: "target",
      onSelect: () => {
        if (!isMenuCurrent()) return;
        (depsRef.current?.navigate ?? navigate)({ name: "todos", direction: s.session_id, manager: s.manager });
      },
    });
  }
  const grouping = conversationGroupItems(groupMenu, builtIn, isMenuCurrent);
  if (grouping.length) {
    if (baseItems[0]) baseItems[0] = { ...baseItems[0], divider: true };
    baseItems.unshift(...grouping);
  }
  // "Open in new tab" heads the menu, above the groups; the direction's details, another way to open, stay beside it
  const tabAt = baseItems.findIndex((it) => it.key === "open-tab");
  if (tabAt > 0) {
    const [tab] = baseItems.splice(tabAt, 1);
    baseItems.unshift({ ...tab, divider: false });
    baseItems[1] = { ...baseItems[1], divider: baseItems[1].key !== "direction-detail" };
  }
  if (orderItems.length && !builtIn) {
    // before the destructive end, set off by a hairline
    const at = baseItems.findIndex((it) => it.danger);
    const moves = orderItems.map((it, i) => ({ ...it, divider: i === 0, onSelect: () => (isMenuCurrent() ? it.onSelect() : undefined) }));
    baseItems.splice(at < 0 ? baseItems.length : at, 0, ...moves);
  }

  const mainContextMenuOn = useStore((st) => Boolean(main && !builtIn && !hasCustomItems && (st.assistant?.main_context_menu ?? channelChoice(st.assistant, "main_context_menu"))));
  const { items: priorMainSessions, loading: priorMainsLoading } = useFormerMainChats(mainContextMenuOn, s.manager, s.session_id);
  const priorMainItems = useMemo(
    () => formerMainMenuItems(priorMainSessions, s.manager, (to) => {
      (depsRef.current?.navigate ?? navigate)(to);
      onNavigateRef.current?.();
    }),
    [priorMainSessions, s.manager],
  );
  const projectedItems = applySidebarConversationMenuPlacements(baseItems, menuPlacements);
  const groupedItems = mainContextMenuOn || sideChat
    ? groupMainSidebarMenu(
        projectedItems,
        new Set(
          projectedItems
            .filter((item) => {
              const id = placementIDForConversationMenuKey(item.key);
              return Boolean(id && menuPlacements.pinned.includes(id));
            })
            .map((item) => item.key),
        ),
        mainContextMenuOn ? priorMainItems : [],
        mainContextMenuOn && priorMainsLoading,
        mainContextMenuOn,
      )
    : projectedItems;
  const items = fenceMenuItems(groupedItems, effectiveEpoch, pendingActionsRef.current, isMenuCurrent, isOpCurrent);
  const viewProps: ConversationRowMenuViewProps = {
    s,
    at,
    items,
    deleting,
    startingNewMain: startingNewMain && mainCaps.canNewMain,
    movingToDirection,
    managingDirection,
    leader,
    onLead: menuDeps.lead,
    onRefresh: menuDeps.refresh,
    onNavigateTo: (to) => {
      if (!isScopeCurrent()) return;
      (depsRef.current?.navigate ?? navigate)(to);
      onNavigateRef.current?.();
    },
    onClose: () => {
      if (isMenuCurrent()) onCloseRef.current();
    },
    onNewMainClose: () => {
      if (isScopeCurrent()) onCloseRef.current();
    },
    onNavigate: () => {
      if (isScopeCurrent()) onNavigateRef.current?.();
    },
    menuKey: effectiveEpoch,
    dialogKey: `${effectiveEpoch}:${deletingGen}`,
    newMainDialogKey: `${effectiveEpoch}:${newMainGen}`,
    newMainScopeKey: scopeToken,
    deleteDialogDeps: deps?.deleteDialogDeps,
    newMainDialogDeps: { ...deps?.newMainDialogDeps, canStart: canSubmitNewMain },
    renderMenu: deps?.renderMenu,
    renderDeleteConfirmation: deps?.renderDeleteConfirmation,
    renderNewMainDialog: deps?.renderNewMainDialog,
  };
  if (assistantMenu.dialogOpen) return <>{assistantMenu.dialogs}</>;
  if (deps?.renderView) return <>{deps.renderView(viewProps)}</>;
  return <ConversationRowMenuView {...viewProps} />;
}

function conversationGroupItems(
  groupMenu: ConversationRowMenuBodyProps["groupMenu"],
  builtIn: boolean | undefined,
  isMenuCurrent: () => boolean,
): MenuItem[] {
  if (groupMenu && !builtIn) {
    const pick = (action: { kind: "new" } | { kind: "move"; tag: string }) => () => {
      if (isMenuCurrent()) groupMenu.choose(action);
    };
    const groupItems: MenuItem[] = [
      // projected through core/navigation.conversation-group
      { key: "group-new", label: t("conversation-groups.new_group"), icon: "tag", onSelect: pick({ kind: "new" }) },
    ];
    if (groupMenu.groups.length > 0) {
      groupItems.push(
        // projected through core/navigation.conversation-group
        {
          key: "group-move",
          label: t("conversation-groups.move_to_group"),
          icon: "cornerDownRight",
          onSelect: () => {},
          children: [
            ...groupMenu.groups.map((g): MenuItem => ({
              key: `group:${g.tag}`,
              label: g.tag,
              lead: <span aria-hidden className="size-2.5 shrink-0 rounded-full" style={{ background: hue(g.color) }} />,
              radio: true,
              checked: g.tag === groupMenu.group,
              onSelect: pick({ kind: "move", tag: g.tag }),
            })),
            // projected through core/navigation.conversation-group
            { key: "group-new-sub", label: t("conversation-groups.new_group"), icon: "tag", divider: true, onSelect: pick({ kind: "new" }) },
          ],
        },
      );
    }
    if (groupMenu.group) {
      groupItems.push(
        // projected through core/navigation.conversation-group
        { key: "group-out", label: t("conversation-groups.remove_from_group"), icon: "logout", onSelect: pick({ kind: "move", tag: "" }) },
      );
    }
    return groupItems;
  }
  return [];
}

export function conversationGroupMenuItems(source: NonNullable<ConversationRowMenuProps["groupSource"]>, anchor: HTMLElement): MenuItem[] {
  const menu = sidebarGroupMenu(source, anchor);
  return conversationGroupItems(menu, false, () => groupWriteCurrent(source.action));
}

function sidebarGroupMenu(source: NonNullable<ConversationRowMenuProps["groupSource"]>, anchor: HTMLElement): ConversationRowMenuBodyProps["groupMenu"] {
  const { action, chat, onChoose, edit } = source;
  if (!groupWriteCurrent(action)) return;
  return {
    groups: action.expected,
    group: groupOf(chat.tags, action.expected),
    choose: choice => {
      if (!groupWriteCurrent(action)) return;
      onChoose?.();
      if (choice.kind === "new") edit({ action, anchor, chat });
      else void import("../lib/conversation-groups-save").then(m => m.moveToGroup(action, chat, choice.tag));
    },
  };
}

/** The menu of a row (`at`: where a right click opened it; without it, beside `anchor`). */
export function ConversationRowMenu({ s, main, leader, pinned, builtIn, anchor, at, onClose, order, leaderOrder, groups, group, onGroup, groupSource, onNavigate, deps }: ConversationRowMenuProps) {
  const assistant = useStore((st) => st.assistant);
  const readOnlySession = useStore((st) => st.readOnlySession);
  const orthogonalPins = conversationPinsOrthogonal(assistant);
  const effectivePinned = pinned ?? isConversationPinned(assistant, s.session_id);
  const canPin = canPinConversation(s, { assistant, main, leader, builtIn, readOnly: readOnlySession });
  const canConvertToPin = canConvertDirectionToPin(s, { assistant, main, leader, builtIn, readOnly: readOnlySession });
  const trackedScope = useTrackedScope(deps?.scopeKey, deps?.subscribeScopeKey);
  const rowScope = JSON.stringify([trackedScope.token, s.machine_id, s.session_id, s.manager ?? "", main, Boolean(builtIn)]);
  const [scope, setScope] = useState<{ key: string; epoch: number }>(() => ({ key: rowScope, epoch: 1 }));
  const effectiveEpoch = scope.key === rowScope ? scope.epoch : scope.epoch + 1;
  if (scope.key !== rowScope) {
    setScope({ key: rowScope, epoch: effectiveEpoch });
  }

  const controlledDeletingMode = deps?.deleting !== undefined;
  const [deletingSource, setDeletingSource] = useState<{ epoch: number; controlled: boolean; gen: number }>(() => ({
    epoch: effectiveEpoch,
    controlled: controlledDeletingMode,
    gen: 1,
  }));
  const deletingSourceChanged = deletingSource.epoch !== effectiveEpoch || deletingSource.controlled !== controlledDeletingMode;
  const deletingGen = deletingSourceChanged ? deletingSource.gen + 1 : deletingSource.gen;
  if (deletingSourceChanged) {
    setDeletingSource({ epoch: effectiveEpoch, controlled: controlledDeletingMode, gen: deletingGen });
  }

  const [localDeletingState, setLocalDeletingState] = useState<{ epoch: number; gen: number; deleting: boolean }>(() => ({
    epoch: effectiveEpoch,
    gen: deletingGen,
    deleting: false,
  }));
  const deleting = controlledDeletingMode
    ? Boolean(deps?.deleting)
    : (localDeletingState.epoch === effectiveEpoch && localDeletingState.gen === deletingGen && localDeletingState.deleting);

  const controlledNewMainMode = deps?.startingNewMain !== undefined;
  const [newMainSource, setNewMainSource] = useState<{ epoch: number; controlled: boolean; gen: number }>(() => ({
    epoch: effectiveEpoch,
    controlled: controlledNewMainMode,
    gen: 1,
  }));
  const newMainSourceChanged = newMainSource.epoch !== effectiveEpoch || newMainSource.controlled !== controlledNewMainMode;
  const newMainGen = newMainSourceChanged ? newMainSource.gen + 1 : newMainSource.gen;
  if (newMainSourceChanged) {
    setNewMainSource({ epoch: effectiveEpoch, controlled: controlledNewMainMode, gen: newMainGen });
  }

  const [localNewMainState, setLocalNewMainState] = useState<{ epoch: number; gen: number; open: boolean }>(() => ({
    epoch: effectiveEpoch,
    gen: newMainGen,
    open: false,
  }));
  const startingNewMain = controlledNewMainMode
    ? Boolean(deps?.startingNewMain)
    : (localNewMainState.epoch === effectiveEpoch && localNewMainState.gen === newMainGen && localNewMainState.open);

  const [localMoveDirection, setLocalMoveDirection] = useState<{ epoch: number; open: boolean }>(() => ({
    epoch: effectiveEpoch,
    open: false,
  }));
  const movingToDirection = localMoveDirection.epoch === effectiveEpoch && localMoveDirection.open;

  const [localManageDirection, setLocalManageDirection] = useState<{ epoch: number; open: boolean }>(() => ({
    epoch: effectiveEpoch,
    open: false,
  }));
  const managingDirection = localManageDirection.epoch === effectiveEpoch && localManageDirection.open;

  const canDeleteDep = deps?.canDelete;
  const readControlledCanDelete = useCallback((): boolean | undefined => {
    if (canDeleteDep === undefined) return undefined;
    if (typeof canDeleteDep === "function") return Boolean(canDeleteDep(s, { main, builtIn }));
    return Boolean(canDeleteDep);
  }, [canDeleteDep, s, main, builtIn]);
  const canDeleteSub = typeof canDeleteDep === "function" ? (deps?.subscribeCanDelete ?? noopSubscribe) : noopSubscribe;
  const controlledCanDelete = useSyncExternalStore(canDeleteSub, readControlledCanDelete, readControlledCanDelete);

  const mainCapsDep = deps?.mainCapabilities;
  const readControlledMainCaps = useCallback((): MainCapabilities | undefined => {
    if (mainCapsDep === undefined) return undefined;
    const raw = typeof mainCapsDep === "function" ? mainCapsDep(s, { main, builtIn }) : mainCapsDep;
    return {
      canCompact: Boolean(raw.canCompact),
      canClearMain: Boolean(raw.canClearMain),
      canNewMain: Boolean(raw.canNewMain),
      clearingMain: Boolean(raw.clearingMain),
    };
  }, [mainCapsDep, s, main, builtIn]);
  const controlledMainCaps = useCachedExternalValue(
    mainCapsDep !== undefined ? readControlledMainCaps : undefined,
    typeof mainCapsDep === "function" ? deps?.subscribeMainCapabilities : undefined,
  );

  const controlledItems = useCachedExternalValue(deps?.items, deps?.subscribeItems);

  const activeEpochRef = useRef(effectiveEpoch);
  const minValidEpochRef = useRef(effectiveEpoch);
  const prevCommittedEpochRef = useRef(0);
  const activeDeletingGenRef = useRef(deletingGen);
  const activeNewMainGenRef = useRef(newMainGen);
  const depsRef = useRef(deps);
  const onCloseRef = useRef(onClose);
  const onNavigateRef = useRef(onNavigate);
  const canDeleteRef = useRef(controlledCanDelete ?? false);
  const mainCapsRef = useRef<MainCapabilities>(controlledMainCaps ?? NO_MAIN_CAPABILITIES);
  const readScopeTokenRef = useRef(trackedScope.readToken);
  const pendingActionsRef = useRef(new Set<string>());

  const sRef = useRef(s);
  const mainRef = useRef(main);
  const builtInRef = useRef(builtIn);

  useLayoutEffect(() => {
    depsRef.current = deps;
    onCloseRef.current = onClose;
    onNavigateRef.current = onNavigate;
    sRef.current = s;
    mainRef.current = main;
    builtInRef.current = builtIn;
    activeDeletingGenRef.current = deletingGen;
    activeNewMainGenRef.current = newMainGen;
    readScopeTokenRef.current = trackedScope.readToken;
  });

  useLayoutEffect(() => {
    const previous = prevCommittedEpochRef.current;
    prevCommittedEpochRef.current = effectiveEpoch;
    activeEpochRef.current = effectiveEpoch;
    if (effectiveEpoch > minValidEpochRef.current) {
      minValidEpochRef.current = effectiveEpoch;
    }
    if (previous !== 0 && previous !== effectiveEpoch) {
      depsRef.current?.onDeletingChange?.(false);
      depsRef.current?.onStartingNewMainChange?.(false);
    }
    const pending = pendingActionsRef.current;
    const prefix = `${effectiveEpoch}:`;
    return () => {
      if (activeEpochRef.current === effectiveEpoch) activeEpochRef.current = 0;
      for (const k of pending) {
        if (k.startsWith(prefix)) pending.delete(k);
      }
    };
  }, [effectiveEpoch]);

  const capturedEpoch = effectiveEpoch;
  const capturedGen = deletingGen;
  const capturedNewMainGen = newMainGen;
  const capturedScopeToken = trackedScope.token;

  const isScopeCurrent = () => readScopeTokenRef.current() === capturedScopeToken;
  const isMenuCurrent = () =>
    activeEpochRef.current === capturedEpoch && isScopeCurrent();
  const isOpCurrent = () =>
    capturedEpoch >= minValidEpochRef.current
    && (activeEpochRef.current === 0 || activeEpochRef.current === capturedEpoch)
    && isScopeCurrent();

  const liveCanDelete = () => {
    const dep = depsRef.current?.canDelete;
    if (dep !== undefined) {
      return typeof dep === "function" ? Boolean(dep(sRef.current, { main: mainRef.current, builtIn: builtInRef.current })) : Boolean(dep);
    }
    return canDeleteRef.current;
  };

  const liveCanNewMain = () => {
    const dep = depsRef.current?.mainCapabilities;
    if (dep !== undefined) {
      const raw = typeof dep === "function" ? dep(sRef.current, { main: mainRef.current, builtIn: builtInRef.current }) : dep;
      return Boolean(raw.canNewMain);
    }
    return hubHas(getState().features, NEW_MAIN_FEATURE) && getState().assistant?.main === sRef.current.session_id;
  };

  const openDelete = () => {
    if (!isMenuCurrent() || !liveCanDelete() || mainRef.current || builtInRef.current) return;
    if (depsRef.current?.deleting === undefined) {
      setLocalDeletingState({ epoch: capturedEpoch, gen: activeDeletingGenRef.current, deleting: true });
    }
    depsRef.current?.onDeletingChange?.(true);
  };

  const openNewMain = () => {
    if (!isMenuCurrent() || !liveCanNewMain() || !mainRef.current || builtInRef.current) return;
    if (depsRef.current?.startingNewMain === undefined) {
      setLocalNewMainState({ epoch: capturedEpoch, gen: activeNewMainGenRef.current, open: true });
    }
    depsRef.current?.onStartingNewMainChange?.(true);
  };

  const openMoveToDirection = () => {
    if (!isMenuCurrent() || mainRef.current || builtInRef.current || leader) return;
    setLocalMoveDirection({ epoch: capturedEpoch, open: true });
  };

  const openManageDirection = () => {
    if (!isMenuCurrent() || mainRef.current || builtInRef.current) return;
    setLocalManageDirection({ epoch: capturedEpoch, open: true });
  };

  const p = at ?? { anchor };
  const hasCustomItems = deps?.items !== undefined;
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const menuPlacements = useMemo(
    () => resolveSidebarConversationMenuPlacements(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const recentOrderItems = useOrderItems(s, order);
  const pinnedOrderItems = useLeaderOrderItems(s, leader, main, builtIn, leaderOrder, () => depsRef.current?.saveLeaderOrder ?? saveLeaderOrder);
  const orderItems = recentOrderItems.length ? recentOrderItems : pinnedOrderItems;
  const groupMenu = groupSource ? sidebarGroupMenu(groupSource, anchor)
    : groups && onGroup ? { groups, group: group ?? "", choose: onGroup } : undefined;
  const renderBody = (canDelete: boolean, mainCaps: MainCapabilities, canMoveToDirection: boolean) => (
    <ConversationRowMenuBody
      s={s}
      main={main}
      leader={leader}
      pinned={effectivePinned}
      canPin={canPin}
      canConvertToPin={canConvertToPin}
      orthogonalPins={orthogonalPins}
      builtIn={builtIn}
      anchor={anchor}
      at={p}
      canDelete={canDelete}
      canMoveToDirection={canMoveToDirection}
      mainCaps={mainCaps}
      deleting={deleting}
      startingNewMain={startingNewMain}
      movingToDirection={movingToDirection}
      managingDirection={managingDirection}
      hasCustomItems={hasCustomItems}
      controlledItems={controlledItems}
      orderItems={orderItems}
      groupMenu={groupMenu}
      menuPlacements={menuPlacements}
      effectiveEpoch={effectiveEpoch}
      deletingGen={capturedGen}
      newMainGen={capturedNewMainGen}
      deps={deps}
      depsRef={depsRef}
      onCloseRef={onCloseRef}
      onNavigateRef={onNavigateRef}
      canDeleteRef={canDeleteRef}
      mainCapsRef={mainCapsRef}
      pendingActionsRef={pendingActionsRef}
      isMenuCurrent={isMenuCurrent}
      isOpCurrent={isOpCurrent}
      isScopeCurrent={isScopeCurrent}
      scopeToken={trackedScope.token}
      openDelete={openDelete}
      openNewMain={openNewMain}
      openMoveToDirection={openMoveToDirection}
      openManageDirection={openManageDirection}
      canSubmitNewMain={() => isMenuCurrent() && mainRef.current && liveCanNewMain()}
    />
  );

  const withMoveDirection = (canDelete: boolean, mainCaps: MainCapabilities) => {
    // Keep the bridge mounted across `leader` / `orthogonalPins` flips so ConversationRowMenuBody and <Menu> never remount.
    if (!main && !builtIn && !hasCustomItems && deps?.canMoveToDirection === undefined) {
      return (
        <DefaultMoveDirectionBridge
          s={s}
          active={!orthogonalPins && !leader}
          render={(canMove) => renderBody(canDelete, mainCaps, canMove)}
        />
      );
    }
    return renderBody(canDelete, mainCaps, Boolean(deps?.canMoveToDirection));
  };

  const withMainCaps = (canDelete: boolean) => {
    if (!builtIn && !hasCustomItems && mainCapsDep === undefined) {
      return (
        <DefaultMainCapabilitiesBridge
          s={s}
          active={Boolean(main || s.assistant)}
          render={(caps) => withMoveDirection(canDelete, caps)}
        />
      );
    }
    return withMoveDirection(canDelete, controlledMainCaps ?? NO_MAIN_CAPABILITIES);
  };

  if (canDeleteDep === undefined && !hasCustomItems) {
    return <DefaultCanDeleteBridge s={s} main={main} builtIn={builtIn} render={withMainCaps} />;
  }
  return withMainCaps(Boolean(controlledCanDelete));
}

export default ConversationRowMenu;

/** Move up / Move down among `order` and, once the order is the user's own, Use activity time (#12017): what a press and
 *  hold on a row does (hold-arrange.ts), for the keyboard and a finger. */
function useOrderItems(s: Session, order: readonly Session[] | undefined): MenuItem[] {
  const timeSort = useSidebarTimeSort();
  const rows = order ?? NO_ROWS;
  const { saved, step, reset } = useConversationArrange(rows);
  if (timeSort !== "off") return [];
  const index = rows.findIndex((row) => row.session_id === s.session_id);
  if (index < 0) return [];
  const tip = t("conversation-order.hold_hint");
  return [
    // host-owned keyboard and touch fallback for row reordering
    { key: "move-up", label: t("conversation-order.menu_move_up"), icon: "up", tip, disabled: index === 0, onSelect: () => step(s.session_id, -1) },
    // host-owned keyboard and touch fallback for row reordering
    { key: "move-down", label: t("conversation-order.menu_move_down"), icon: "arrowDown", tip, disabled: index === rows.length - 1, onSelect: () => step(s.session_id, 1) },
    ...(saved?.length
      ? [
          // host-owned reset for manual row ordering
          { key: "order-reset", label: t("conversation-order.order_reset"), icon: "clock" as const, onSelect: reset },
        ]
      : []),
  ];
}

const NO_ROWS: readonly Session[] = [];

/** Move up / Move down for pinned direction chats (#25389): keyboard and touch fallback for direct drag reordering. */
function useLeaderOrderItems(
  s: Session,
  leader: boolean | undefined,
  main: boolean,
  builtIn: boolean | undefined,
  leaderOrder: readonly string[] | undefined,
  getSave: () => (order: string[]) => Promise<void>,
): MenuItem[] {
  if (!leader || main || builtIn || !leaderOrder || leaderOrder.length < 2) return [];
  const index = leaderOrder.indexOf(s.session_id);
  if (index < 0) return [];
  const tip = t("conversation-order.drag_pinned_hint");
  const moveBy = (by: -1 | 1) => {
    const next = leaderOrderAfterStep(leaderOrder, getState().assistant?.leaders, s.session_id, by);
    void getSave()(next).catch(() => {});
  };
  return [
    // host-owned keyboard and touch fallback for pinned direction reordering
    { key: "leader-move-up", label: t("conversation-order.menu_move_up"), icon: "up", tip, disabled: index === 0, onSelect: () => moveBy(-1) },
    // host-owned keyboard and touch fallback for pinned direction reordering
    { key: "leader-move-down", label: t("conversation-order.menu_move_down"), icon: "arrowDown", tip, disabled: index === leaderOrder.length - 1, onSelect: () => moveBy(1) },
  ];
}
