// Settings › Appearance › Sidebar pages (#44725):
// Unified 3-state management for sidebar page visibility and placement (Sidebar / More / Hidden),
// replacing the duplicate SidebarPagesGroup + SidebarNavVisibilityGroup cards.
// Visible pages (Sidebar / More) stay in their group hierarchy with drag-and-drop, ↑ / ↓ ordering,
// group assignment, and New group / rename / reorder / remove controls.
// Hidden pages stay separated in a quiet collapsible section at the bottom of the same card so hidden
// pages never display active switches, while still allowing one-click promotion to Sidebar or More.
// Reset to defaults restores both visibility (all built-in and extension pages hidden by default)
// and arrangement/groups, with a single Undo toast restoring both.
import { useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { feedCacheScope } from "../../lib/feed-cache";
import {
  isProtectedNavPage,
  resetHiddenNavPages,
  resetLocalEnabledNavPages,
  restoreHiddenNavPages,
  restoreLocalEnabledNavPages,
  setLocalEnabledNavPage,
  toggleNavPageHidden,
} from "../../lib/sidebar-display";
import {
  arrangeSections,
  chosen,
  EXTENSION_CAP,
  getSidebarPrefs,
  isBuiltInSidebarPage,
  isSidebarPageVisible,
  ordered,
  pageGroups,
  placePage,
  projectLegacyHealthPrefs,
  removePageGroup,
  resetSidebarPrefs,
  setPageGroup,
  setPageShown,
  sidebarPageEnabled,
  useSidebarPrefs,
} from "../../lib/sidebar-pages";
import {
  addPageGroup,
  inList,
  movePageGroup,
  renamePageGroup,
  restoreSidebarPrefs,
  setPageOrder,
  undoSidebarPrefsReset,
} from "../../lib/sidebar-page-more";
import { patchSidebarEnabled, patchSidebarVisibility, putSidebarVisibility } from "../../lib/sidebar-visibility-write";
import { useStartPageSynced } from "../../lib/start-page-choice";
import { Button, Collapse, cx, IconButton, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { onSegmentKey, SegmentedTrack } from "../../ui/Segmented";
import { useNavPages, type NavPage } from "../SidebarParts";
import { NavPageIcon } from "../extensions/NavPageIcon";
import { Group, settingsFieldClass, settingsInputClass } from "../settings/SettingsParts";

export type PagePlacement = "sidebar" | "more" | "hidden";

const PLACEMENT_OPTIONS: readonly PagePlacement[] = ["sidebar", "more", "hidden"];

/** A group's name as typed: a new group's, or a new name for one (blank: an extension's group takes its own back). */
function NameField({
  initial,
  label,
  onDone,
  onCancel,
}: {
  initial: string;
  label: string;
  onDone: (name: string) => void;
  onCancel: () => void;
}) {
  const [name, setName] = useState(initial);
  return (
    <form
      className="flex min-w-0 flex-1 items-center gap-2"
      onSubmit={(e) => {
        e.preventDefault();
        onDone(name);
      }}
    >
      {/* focused as it opens: it opens on the user's own press */}
      <input
        autoFocus
        value={name}
        maxLength={40}
        onChange={(e) => setName(e.target.value)}
        onKeyDown={(e) => e.key === "Escape" && onCancel()}
        aria-label={label}
        className={cx(settingsInputClass, "min-w-0 flex-1")}
      />
      <Button tone="primary" type="submit" disabled={!name.trim() && !initial} className="h-8">
        {t("settings.sidebar_groups_save")}
      </Button>
      <Button tone="quiet" onClick={onCancel} className="h-8">
        {t("settings.sidebar_groups_cancel")}
      </Button>
    </form>
  );
}

function PlacementControl({
  page,
  value,
  disabled,
  required,
  onChange,
}: {
  page: NavPage;
  value: PagePlacement;
  disabled: boolean;
  required: boolean;
  onChange: (next: PagePlacement) => void;
}) {
  const labelOf = (v: PagePlacement) =>
    v === "sidebar"
      ? t("settings.sidebar_pages_state_sidebar")
      : v === "more"
        ? t("settings.sidebar_pages_state_more")
        : t("settings.sidebar_pages_state_hidden");

  return (
    <SegmentedTrack
      role="radiogroup"
      label={t("settings.sidebar_pages_placement", { name: page.label })}
      data-placement-control={page.k}
      aria-busy={disabled || undefined}
      className={cx("inline-flex shrink-0 gap-0.5 rounded-control p-0.5", disabled && "opacity-60")}
      thumbClassName="rounded-chip"
    >
      {PLACEMENT_OPTIONS.map((option, idx) => {
        const selected = value === option;
        const optionDisabled = disabled || (required && option === "hidden");
        return (
          <button
            key={option}
            type="button"
            role="radio"
            disabled={optionDisabled}
            tabIndex={selected ? 0 : -1}
            aria-checked={selected}
            data-selected={selected ? "true" : undefined}
            data-placement-option={option}
            onClick={() => {
              if (!optionDisabled && option !== value) onChange(option);
            }}
            onKeyDown={(e) =>
              onSegmentKey(e, idx, PLACEMENT_OPTIONS.length, (j) => {
                const target = PLACEMENT_OPTIONS[j];
                if (target && !(required && target === "hidden") && !disabled && target !== value) {
                  onChange(target);
                }
              })
            }
            className={cx(
              "relative z-[1] min-h-7 whitespace-nowrap rounded-chip px-2 py-1 text-label transition-colors duration-150 pointer-coarse:min-h-11 disabled:cursor-default disabled:opacity-60",
              selected ? "font-medium text-ink" : "text-ink-3 hover:text-ink-2",
            )}
          >
            {labelOf(option)}
          </button>
        );
      })}
    </SegmentedTrack>
  );
}

/** Extension origin subtitle for extension pages (NavPage.title is "Page · Extension"). */
function extensionOrigin(page: NavPage): string {
  return page.k.startsWith("p:") && page.title?.startsWith(`${page.label} · `)
    ? page.title.slice(page.label.length + 3)
    : "";
}

export function SidebarPagesGroup() {
  const {
    all,
    hiddenNavPages: rawHidden,
    enabledBuiltInPages: enabledBuiltIns,
    rawHiddenNavPages,
    rawEnabledPages,
    syncedVisibility,
    syncedVisibilityV2,
  } = useNavPages();
  const storedHidden = rawHiddenNavPages ?? rawHidden;
  const storedEnabled = rawEnabledPages ?? enabledBuiltIns;
  const prefs = useSidebarPrefs();
  const effectivePrefs = projectLegacyHealthPrefs(all.map((p) => p.k), prefs);
  const synced = useStartPageSynced() !== false;
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scope = feedCacheScope();
  const scopeKey = JSON.stringify([scope, owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);

  const keys = ordered(all.map((p) => p.k), effectivePrefs.order);
  const byKey = new Map(all.map((p) => [p.k, p]));
  const listed = inList(keys.map((k) => byKey.get(k)!), effectivePrefs);
  const groups = pageGroups(all, effectivePrefs);
  const ids = groups.map((g) => g.id);

  // Visible pages arranged into their groups (both Sidebar and More stay in their group hierarchy).
  const { sections } = arrangeSections(
    all.map((p) => ({ ...p })),
    { ...effectivePrefs, hidden: [], shown: keys },
    rawHidden,
    enabledBuiltIns,
  );
  const visibleSections = sections.filter((s) => s.id === "" || s.id.startsWith("u:") || s.pages.length > 0);
  const visibleIds = visibleSections.map((s) => s.id);
  const groupOf = new Map(visibleSections.flatMap((s) => s.pages.map((p) => [p.k, s.id] as const)));
  const visibleKeySet = new Set(groupOf.keys());
  const hiddenPages = keys.map((k) => byKey.get(k)!).filter((p) => !visibleKeySet.has(p.k));

  const name = (id: string) => groups.find((g) => g.id === id)?.title ?? t("sidebar.pages");

  const hasVisibilityChanges = enabledBuiltIns.size > 0 || rawHidden.size > 0;
  const canReset = chosen(prefs) || hasVisibilityChanges;

  const [dragging, setDragging] = useState<string | null>(null);
  const [over, setOver] = useState<string | null>(null);
  const [editing, setEditing] = useState<string | null>(null); // a group's id, or "+" for a new one
  const [pending, setPending] = useState(false);
  const [hiddenOpen, setHiddenOpen] = useState(true);
  const hiddenPanelId = useId();

  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(scopeKey);
  const pendingRef = useRef(false);

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setDragging(null);
    setOver(null);
    setEditing(null);
    setPending(false);
  }

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scopeKey) {
      activeScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      pendingRef.current = false;
    }
  }, [scopeKey]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      pendingRef.current = false;
    };
  }, []);

  const isSameScope = (targetScope: string | null, targetOwner: string, epoch: number) =>
    scopeEpochRef.current === epoch &&
    feedCacheScope() === targetScope &&
    credentialOwner() === targetOwner;

  const isLiveScope = (targetScope: string | null, targetOwner: string, epoch: number) =>
    mountedRef.current && isSameScope(targetScope, targetOwner, epoch);

  const runSerialized = async <T,>(
    targetScope: string | null,
    targetOwner: string,
    epoch: number,
    fn: () => Promise<T>,
    fallback: T,
  ): Promise<T> => {
    if (pendingRef.current || !isLiveScope(targetScope, targetOwner, epoch)) return fallback;
    pendingRef.current = true;
    setPending(true);
    try {
      return await fn();
    } finally {
      if (scopeEpochRef.current === epoch) {
        pendingRef.current = false;
        if (mountedRef.current) setPending(false);
      }
    }
  };

  const saveOmitUnlocked = async (
    targetKeys: string[],
    hide: boolean,
    targetScope: string | null,
    targetOwner: string,
    epoch: number,
    fromUserToast = false,
  ) => {
    if (!targetKeys.length) return true;
    try {
      for (const key of targetKeys) {
        const current = fromUserToast
          ? feedCacheScope() === targetScope && credentialOwner() === targetOwner
          : isSameScope(targetScope, targetOwner, epoch);
        const result = current && (await patchSidebarVisibility(hide ? "omit_page" : "restore_page", key));
        const stillLive = fromUserToast
          ? feedCacheScope() === targetScope && credentialOwner() === targetOwner
          : isLiveScope(targetScope, targetOwner, epoch);
        if (result !== "saved") {
          if (stillLive) toast(t("sidebar-display.save_failed"), "error");
          return false;
        }
      }
      return true;
    } catch {
      const stillLive = fromUserToast
        ? feedCacheScope() === targetScope && credentialOwner() === targetOwner
        : isLiveScope(targetScope, targetOwner, epoch);
      if (stillLive) toast(t("sidebar-display.save_failed"), "error");
      return false;
    }
  };

  const saveEnabledUnlocked = async (
    targetKeys: string[],
    enable: boolean,
    targetScope: string | null,
    targetOwner: string,
    epoch: number,
  ) => {
    if (!targetKeys.length) return true;
    try {
      for (const key of targetKeys) {
        const result =
          isSameScope(targetScope, targetOwner, epoch) &&
          (await patchSidebarEnabled(enable ? "enable_page" : "disable_page", key));
        if (result !== "saved") {
          if (isLiveScope(targetScope, targetOwner, epoch)) toast(t("sidebar-display.save_failed"), "error");
          return false;
        }
      }
      return true;
    } catch {
      if (isLiveScope(targetScope, targetOwner, epoch)) toast(t("sidebar-display.save_failed"), "error");
      return false;
    }
  };

  const placementOf = (page: NavPage): PagePlacement => {
    const eligible = sidebarPageEnabled(page, effectivePrefs);
    const visible = eligible && (isProtectedNavPage(page.k) || isSidebarPageVisible(page.k, enabledBuiltIns, rawHidden));
    if (!visible) return "hidden";
    return listed.has(page.k) ? "sidebar" : "more";
  };

  const setPlacement = async (page: NavPage, next: PagePlacement) => {
    const current = placementOf(page);
    if (next === current) return;
    if (next === "hidden" && isProtectedNavPage(page.k)) return;

    // Switching an already-visible page between Sidebar and More updates placement only.
    if (current !== "hidden" && next !== "hidden") {
      if (pendingRef.current) return;
      setPageShown(page.k, next === "sidebar");
      return;
    }

    const targetScope = scope;
    const targetOwner = owner;
    const epoch = scopeEpochRef.current;

    // Promoting Hidden -> Sidebar or More atomically enables visibility (and clears any prior omission) AND sets placement.
    if (current === "hidden") {
      const needsEnable = !enabledBuiltIns.has(page.k);
      const needsUnomit = rawHidden.has(page.k);
      const needsNetwork =
        (needsEnable && syncedVisibilityV2) ||
        (needsUnomit && syncedVisibility);
      if (!needsNetwork) {
        if (pendingRef.current) return;
        if (needsUnomit) toggleNavPageHidden(page.k, true);
        if (needsEnable) setLocalEnabledNavPage(page.k, true);
        setPageShown(page.k, next === "sidebar");
        return;
      }
      await runSerialized(
        targetScope,
        targetOwner,
        epoch,
        async () => {
          if (needsEnable) {
            if (syncedVisibilityV2) {
              if (!(await saveEnabledUnlocked([page.k], true, targetScope, targetOwner, epoch)) || !isSameScope(targetScope, targetOwner, epoch)) return;
            } else {
              if (needsUnomit) {
                if (!(await saveOmitUnlocked([page.k], false, targetScope, targetOwner, epoch)) || !isSameScope(targetScope, targetOwner, epoch)) return;
              }
              setLocalEnabledNavPage(page.k, true);
              setPageShown(page.k, next === "sidebar");
              return;
            }
          }
          if (needsUnomit && syncedVisibility) {
            if (!(await saveOmitUnlocked([page.k], false, targetScope, targetOwner, epoch)) || !isSameScope(targetScope, targetOwner, epoch)) return;
          }
          setPageShown(page.k, next === "sidebar");
        },
        undefined,
      );
      return;
    }

    // Hiding a visible page disables it in sidebar_enabled on v2 hubs (clearing legacy "health" when hiding
    // p:health/home) and mirrors extension hides to v1 sidebar_omitted so N-1 clients also hide the extension.
    if (syncedVisibilityV2) {
      const mirrorOmit = !isBuiltInSidebarPage(page.k) && syncedVisibility && !storedHidden.has(page.k);
      await runSerialized(
        targetScope,
        targetOwner,
        epoch,
        async () => {
          if (!(await saveEnabledUnlocked([page.k], false, targetScope, targetOwner, epoch)) || !isSameScope(targetScope, targetOwner, epoch)) return;
          if (mirrorOmit) {
            await saveOmitUnlocked([page.k], true, targetScope, targetOwner, epoch);
          }
        },
        undefined,
      );
    } else if (syncedVisibility && !isBuiltInSidebarPage(page.k)) {
      await runSerialized(
        targetScope,
        targetOwner,
        epoch,
        async () => {
          if (await saveOmitUnlocked([page.k], true, targetScope, targetOwner, epoch) && isSameScope(targetScope, targetOwner, epoch)) {
            setLocalEnabledNavPage(page.k, false);
          }
        },
        undefined,
      );
    } else if (!pendingRef.current) {
      setLocalEnabledNavPage(page.k, false);
    }
  };

  const drop = (target: string) => {
    if (!dragging || dragging === target) return;
    // dropped on a page of another group: it goes there too, in the same change
    const to = groupOf.get(target) ?? "";
    placePage(keys, dragging, { near: target, ...(to !== (groupOf.get(dragging) ?? "") ? { group: to } : {}) });
  };

  // ↑ / ↓ swap a visible page with the one beside it in its group, in the whole list's order
  const move = (k: string, inGroup: string[], by: -1 | 1) => {
    const other = inGroup[inGroup.indexOf(k) + by];
    if (!other) return;
    const next = [...keys];
    const [i, j] = [next.indexOf(k), next.indexOf(other)];
    [next[i], next[j]] = [next[j], next[i]];
    setPageOrder(next);
  };

  const remove = (id: string) => {
    const targetScope = scope;
    const targetOwner = owner;
    const before = getSidebarPrefs();
    const named = name(id);
    removePageGroup(id);
    let undone = false;
    toast(t("settings.sidebar_groups_removed", { name: named }), "info", {
      label: t("settings.sidebar_groups_undo"),
      run: () => {
        if (undone || feedCacheScope() !== targetScope || credentialOwner() !== targetOwner) return;
        undone = true;
        restoreSidebarPrefs(before);
      },
    });
  };

  const resetAll = async () => {
    if (pendingRef.current || !mountedRef.current) return;
    const targetScope = scope;
    const targetOwner = owner;
    const epoch = scopeEpochRef.current;
    const beforePrefs = getSidebarPrefs();
    const hadArrangement = chosen(beforePrefs);
    const beforeEnabled = [...storedEnabled];
    const beforeOmitted = syncedVisibility ? [...storedHidden] : resetHiddenNavPages();

    const saveVisibility = async (restore: boolean, fromUserToast = false) => {
      const stillInScope = () =>
        fromUserToast
          ? feedCacheScope() === targetScope && credentialOwner() === targetOwner
          : isSameScope(targetScope, targetOwner, epoch);
      if (restore && !syncedVisibilityV2) {
        if (!stillInScope()) return false;
        restoreLocalEnabledNavPages(beforeEnabled);
      }
      if (syncedVisibilityV2 && beforeEnabled.length > 0) {
        try {
          const result =
            stillInScope() &&
            (await putSidebarVisibility({
              sidebar_enabled: restore ? beforeEnabled : [],
              ...(beforeOmitted.length > 0 ? { sidebar_omitted: restore ? beforeOmitted : [] } : {}),
            }));
          const showToast = fromUserToast
            ? feedCacheScope() === targetScope && credentialOwner() === targetOwner
            : isLiveScope(targetScope, targetOwner, epoch);
          if (result !== "saved") {
            if (showToast) toast(t("sidebar-display.save_failed"), "error");
            return false;
          }
          return true;
        } catch {
          const showToast = fromUserToast
            ? feedCacheScope() === targetScope && credentialOwner() === targetOwner
            : isLiveScope(targetScope, targetOwner, epoch);
          if (showToast) toast(t("sidebar-display.save_failed"), "error");
          return false;
        }
      }
      return saveOmitUnlocked(beforeOmitted, restore, targetScope, targetOwner, epoch, fromUserToast);
    };

    const runReset = async () => {
      if (syncedVisibility && (!(await saveVisibility(false)) || !isSameScope(targetScope, targetOwner, epoch))) return;
      if (!syncedVisibilityV2) resetLocalEnabledNavPages();
      if (hadArrangement) resetSidebarPrefs();

      if (!isLiveScope(targetScope, targetOwner, epoch)) return;
      let undone = false;
      toast(t("settings.sidebar_pages_reset_done"), "info", {
        label: t("settings.sidebar_groups_undo"),
        run: () => {
          if (
            undone ||
            (mountedRef.current && pendingRef.current) ||
            feedCacheScope() !== targetScope ||
            credentialOwner() !== targetOwner
          ) {
            return;
          }
          undone = true;
          if (syncedVisibility) {
            if (mountedRef.current && scopeEpochRef.current === epoch) {
              void runSerialized(targetScope, targetOwner, epoch, () => saveVisibility(true, true), false);
            } else {
              void saveVisibility(true, true);
            }
          } else {
            restoreHiddenNavPages(beforeOmitted, beforeEnabled);
          }
          if (hadArrangement && !undoSidebarPrefsReset(beforePrefs)) {
            toast(t("sidebar.pages_reset_undo_stale"), "info");
          }
        },
      });
    };

    if (syncedVisibility) {
      await runSerialized(targetScope, targetOwner, epoch, runReset, undefined);
    } else {
      await runReset();
    }
  };

  const totalVisible = visibleKeySet.size;

  return (
    <Group
      anchor="sidebar-pages"
      id="sidebar-visibility"
      title={t("settings.sidebar_pages")}
      footer={`${t("settings.sidebar_pages_footer", { cap: EXTENSION_CAP })} ${synced ? t("settings.start_page_footer_synced") : t("settings.start_page_footer_local")}`}
      right={
        canReset ? (
          <Button tone="quiet" disabled={pending} onClick={resetAll} className="-mb-1 h-6 px-2 text-submeta">
            {t("settings.sidebar_pages_reset")}
          </Button>
        ) : undefined
      }
    >
      {visibleSections.map((s, gi) => {
        const inGroup = s.pages.map((p) => p.k);
        return (
          <div key={s.id || "pages"} data-page-group={s.id}>
            <div className="flex min-h-11 items-center gap-2 bg-inset px-3 py-1.5">
              {editing === s.id ? (
                <NameField
                  initial={s.title ?? ""}
                  label={t("settings.sidebar_groups_name")}
                  onCancel={() => setEditing(null)}
                  onDone={(v) => {
                    renamePageGroup(ids, s.id, v);
                    setEditing(null);
                  }}
                />
              ) : (
                <>
                  <h3 className="min-w-0 flex-1 break-words text-meta font-medium text-ink-2">{name(s.id)}</h3>
                  {s.id && (
                    <IconButton
                      icon="pencil"
                      label={t("settings.sidebar_groups_rename", { name: name(s.id) })}
                      onClick={() => setEditing(s.id)}
                      size={26}
                      iconSize={13}
                    />
                  )}
                  {visibleSections.length > 1 && (
                    <>
                      <IconButton
                        icon="up"
                        label={t("settings.sidebar_pages_up", { name: name(s.id) })}
                        disabled={gi === 0}
                        onClick={() => movePageGroup(visibleIds, s.id, -1)}
                        size={26}
                        iconSize={13}
                      />
                      <IconButton
                        icon="arrowDown"
                        label={t("settings.sidebar_pages_down", { name: name(s.id) })}
                        disabled={gi === visibleSections.length - 1}
                        onClick={() => movePageGroup(visibleIds, s.id, 1)}
                        size={26}
                        iconSize={13}
                      />
                    </>
                  )}
                  {s.id && (
                    <IconButton
                      icon="trash"
                      label={t("settings.sidebar_groups_remove", { name: name(s.id) })}
                      onClick={() => remove(s.id)}
                      size={26}
                      iconSize={13}
                    />
                  )}
                </>
              )}
            </div>
            {!inGroup.length && (
              <p className="px-3 py-2.5 text-submeta text-ink-3">
                {!s.id && totalVisible === 0
                  ? t("settings.sidebar_pages_none_visible")
                  : t("settings.sidebar_groups_empty")}
              </p>
            )}
            {inGroup.length > 0 && (
              <ul aria-label={name(s.id)} className="divide-y divide-line">
                {inGroup.map((k, i) => {
                  const p = byKey.get(k)!;
                  const placement = placementOf(p);
                  const required = isProtectedNavPage(k);
                  const from = extensionOrigin(p);
                  return (
                    <li
                      key={k}
                      data-page={k}
                      data-page-state={placement}
                      data-nav-visibility={k}
                      draggable
                      onDragStart={(e) => {
                        setDragging(k);
                        e.dataTransfer.effectAllowed = "move";
                        e.dataTransfer.setData("text/plain", k);
                      }}
                      onDragOver={(e) => {
                        if (!dragging) return;
                        e.preventDefault();
                        setOver(k);
                      }}
                      onDragLeave={() => setOver((o) => (o === k ? null : o))}
                      onDrop={(e) => {
                        e.preventDefault();
                        drop(k);
                        setDragging(null);
                        setOver(null);
                      }}
                      onDragEnd={() => {
                        setDragging(null);
                        setOver(null);
                      }}
                      className={cx(
                        "flex flex-wrap items-center gap-x-3 gap-y-1.5 px-3 py-2 transition-colors",
                        dragging === k && "opacity-50",
                        over === k && dragging !== k && "bg-accent-tint ring-1 ring-inset ring-accent",
                      )}
                    >
                      <span
                        aria-hidden
                        className="cursor-grab text-ink-3 active:cursor-grabbing"
                        title={t("settings.sidebar_pages_drag")}
                      >
                        <Icon name="menu" size={14} />
                      </span>
                      <span className="flex size-7 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline">
                        <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={14} templateSize={15} />
                      </span>
                      <div className="min-w-32 flex-1">
                        <div className="break-words text-meta text-ink">{p.label}</div>
                        {(from || required) && (
                          <div className="mt-0.5 break-words text-submeta text-ink-3">
                            {[from, required ? t("sidebar-display.required") : ""].filter(Boolean).join(" · ")}
                          </div>
                        )}
                      </div>
                      <div className="ml-auto flex flex-wrap items-center justify-end gap-1.5">
                        {visibleSections.length > 1 && (
                          <select
                            value={s.id}
                            disabled={pending}
                            onChange={(e) => setPageGroup(k, e.target.value)}
                            aria-label={t("settings.sidebar_groups_page_group", { name: p.label })}
                            className={cx(settingsFieldClass, "max-w-36")}
                          >
                            {visibleSections.map((g) => (
                              <option key={g.id || "pages"} value={g.id}>
                                {name(g.id)}
                              </option>
                            ))}
                          </select>
                        )}
                        <IconButton
                          icon="up"
                          label={t("settings.sidebar_pages_up", { name: p.label })}
                          disabled={i === 0}
                          onClick={() => move(k, inGroup, -1)}
                          size={26}
                          iconSize={13}
                        />
                        <IconButton
                          icon="arrowDown"
                          label={t("settings.sidebar_pages_down", { name: p.label })}
                          disabled={i === inGroup.length - 1}
                          onClick={() => move(k, inGroup, 1)}
                          size={26}
                          iconSize={13}
                        />
                        <PlacementControl
                          page={p}
                          value={placement}
                          disabled={pending}
                          required={required}
                          onChange={(next) => void setPlacement(p, next)}
                        />
                      </div>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        );
      })}

      <div className="flex min-h-11 items-center px-3 py-1.5">
        {editing === "+" ? (
          <NameField
            initial=""
            label={t("settings.sidebar_groups_name")}
            onCancel={() => setEditing(null)}
            onDone={(v) => {
              if (v.trim()) addPageGroup(ids, v);
              setEditing(null);
            }}
          />
        ) : (
          <Button tone="quiet" icon="plus" onClick={() => setEditing("+")} className="h-8">
            {t("settings.sidebar_groups_new")}
          </Button>
        )}
      </div>

      {hiddenPages.length > 0 && (
        <div data-page-section="hidden">
          <div className="flex min-h-11 items-center gap-2 bg-inset px-3 py-1.5">
            <button
              type="button"
              aria-expanded={hiddenOpen}
              aria-controls={hiddenPanelId}
              onClick={() => setHiddenOpen((open) => !open)}
              className="touch-hit flex min-w-0 flex-1 items-center gap-2 text-left text-meta font-medium text-ink-3 transition-colors hover:text-ink-2"
            >
              <Icon
                name="chevron"
                size={10}
                stroke={2.4}
                className="shrink-0 transition-transform duration-150"
                style={{ transform: hiddenOpen ? "none" : "rotate(-90deg)" }}
              />
              <span className="min-w-0 truncate">{t("settings.sidebar_pages_hidden_group")}</span>
              <span className="shrink-0 text-submeta font-normal text-ink-3 tabular-nums">{hiddenPages.length}</span>
            </button>
          </div>
          <div id={hiddenPanelId}>
            <Collapse open={hiddenOpen}>
              <ul aria-label={t("settings.sidebar_pages_hidden_group")} className="divide-y divide-line">
                {hiddenPages.map((p) => {
                  const from = extensionOrigin(p);
                  return (
                    <li
                      key={p.k}
                      data-page={p.k}
                      data-page-state="hidden"
                      data-nav-visibility={p.k}
                      className="flex flex-wrap items-center gap-x-3 gap-y-1.5 px-3 py-2"
                    >
                      <span className="flex size-7 shrink-0 items-center justify-center rounded-control bg-inset text-ink-3 opacity-75 shadow-hairline">
                        <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={14} templateSize={15} />
                      </span>
                      <div className="min-w-0 flex-1">
                        <div className="break-words text-meta text-ink-2">{p.label}</div>
                        {from && <div className="mt-0.5 break-words text-submeta text-ink-3">{from}</div>}
                      </div>
                      <div className="ml-auto flex shrink-0 items-center">
                        <PlacementControl
                          page={p}
                          value="hidden"
                          disabled={pending}
                          required={isProtectedNavPage(p.k)}
                          onChange={(next) => void setPlacement(p, next)}
                        />
                      </div>
                    </li>
                  );
                })}
              </ul>
            </Collapse>
          </div>
        </div>
      )}
    </Group>
  );
}
