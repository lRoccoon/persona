// Grouped Sidebar Navigation editor (`core/navigation.sidebar-pages`) backed by sidebar-pages.ts,
// browser-local sidebar-display.ts masks (Phase 10-7), and capability-gated atomic `sidebar_omitted`
// visibility edits (Phase 11-9).
import { useState } from "react";
import { t } from "../../../i18n";
import { isProtectedNavPage } from "../../../lib/sidebar-display";
import { Icon } from "../../../ui/icons";
import { MORE_GROUP } from "../../SidebarPageList";
import { SIDEBAR_PAGE_MANAGEMENT, type WorkbenchManagementLink } from "../interface-layout-catalog";
import { navPagePlacementId } from "./preview/previewShared";
import type { WorkbenchController } from "./useWorkbenchController";
import { OMITTED_DESTINATION } from "./useWorkbenchSidebar";
import { formatManagementLinkText, formatManagementLinkTitle } from "./workbenchFormatters";

export interface SidebarPagesEditorProps {
  regionId: string;
  compact: boolean;
  assistantName: string;
  focusedItemId: string | null;
  sidebar: WorkbenchController["sidebar"];
  syncCanvasToRegion: (regionId: string) => void;
  jumpToManagement: (link: WorkbenchManagementLink, sourceLabel: string) => void;
}

export function SidebarPagesEditor({
  regionId,
  compact,
  assistantName,
  focusedItemId,
  sidebar,
  syncCanvasToRegion,
  jumpToManagement,
}: SidebarPagesEditorProps) {
  const {
    editorArrangement,
    navGroupOptions,
    navPageGroupOf,
    creatingGroup,
    setCreatingGroup,
    newGroupName,
    setNewGroupName,
    renamingGroupId,
    setRenamingGroupId,
    renameGroupValue,
    setRenameGroupValue,
    handlePlaceNavPage,
    handleStepNavPage,
    handleCreateNavGroup,
    handleCommitRenameGroup,
    handleDeleteNavGroup,
    sidebarVisibilitySupported,
    sharedOmittedEntries,
    localHiddenPageEntries,
    localHiddenRowEntries,
    hasLocalMasks,
    pendingOmissionKeys,
    omissionError,
    dismissOmissionError,
    handleOmitNavPage,
    handleRestoreOmittedNavPage,
    handleSelectNavDestination,
    handleShowLocalNavPage,
    handleShowLocalRowMeta,
    handleClearLocalMasks,
  } = sidebar;

  const [dragId, setDragId] = useState<string | null>(null);
  const [dropTarget, setDropTarget] = useState<{ id: string; pos: "before" | "after" } | null>(null);
  const [dropGroupId, setDropGroupId] = useState<string | null>(null);

  const sharedOmittedByKey = new Map(sharedOmittedEntries.map((entry) => [entry.page.k, entry]));
  const localMaskTotal = localHiddenPageEntries.length + localHiddenRowEntries.length;
  const handleRestore = (pageKey: string) => {
    syncCanvasToRegion(regionId);
    void handleRestoreOmittedNavPage(pageKey);
  };

  return (
    <div className="uil-list-section" data-testid="uil-placements-section">
      {creatingGroup && (
        <form
          className="uil-new-group-bar"
          data-testid="uil-new-group-form"
          onSubmit={(e) => {
            e.preventDefault();
            syncCanvasToRegion(regionId);
            handleCreateNavGroup();
          }}
        >
          <input
            type="text"
            className="uil-new-group-input"
            data-testid="uil-new-group-input"
            autoFocus
            value={newGroupName}
            placeholder={t("settings-ui-layout.nav_new_group_placeholder")}
            onChange={(e) => setNewGroupName(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Escape") {
                e.stopPropagation();
                setCreatingGroup(false);
                setNewGroupName("");
              }
            }}
          />
          <button
            type="submit"
            className="uil-new-group-submit"
            data-testid="uil-new-group-submit"
            disabled={!newGroupName.trim()}
          >
            {t("settings-ui-layout.nav_group_create")}
          </button>
          <button
            type="button"
            className="uil-subtle-btn"
            onClick={() => {
              setCreatingGroup(false);
              setNewGroupName("");
            }}
          >
            {t("settings-ui-layout.nav_group_cancel")}
          </button>
        </form>
      )}

      <div className="uil-list-head">
        <span className="uil-block-label">{t("settings-ui-layout.deck_placements_title")}</span>
        <button
          type="button"
          className="uil-subtle-btn uil-new-group-trigger"
          data-testid="uil-new-group-btn"
          onClick={() => {
            syncCanvasToRegion(regionId);
            setCreatingGroup((v) => !v);
          }}
        >
          <Icon name="plus" size={11} stroke={2.2} />
          <span>{t("settings-ui-layout.nav_new_group")}</span>
        </button>
      </div>

      {/* Clear semantic guidance: hiding removes only the sidebar shortcut, or explains legacy Hub fallback */}
      <div
        className="uil-nav-semantic-note"
        data-testid={sidebarVisibilitySupported ? "uil-nav-semantic-note" : "uil-nav-legacy-hub-note"}
      >
        <Icon name="info" size={12} className="mt-0.5 shrink-0 text-ink-3" />
        <span>
          {sidebarVisibilitySupported
            ? t("settings-ui-layout.nav_semantic_note")
            : t("settings-ui-layout.nav_legacy_hub_note")}
        </span>
      </div>

      {omissionError && (
        <div className="uil-nav-error-banner" role="alert" data-testid="uil-nav-omission-error">
          <span className="min-w-0 flex-1">{omissionError}</span>
          <button
            type="button"
            className="uil-nav-group-action shrink-0"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={dismissOmissionError}
          >
            <Icon name="x" size={12} />
          </button>
        </div>
      )}

      {/* Loop A (10.9): Explicit browser-local masks (sidebar-display.ts) with 1-click recovery & Use Synced Settings */}
      {hasLocalMasks && (
        <div className="uil-local-masks-card" data-testid="uil-local-masks-section">
          <div className="uil-local-masks-head">
            <div className="uil-local-masks-title-wrap">
              <Icon name="monitor" size={13} className="shrink-0 text-ink-2" />
              <span className="uil-local-masks-title">{t("settings-ui-layout.nav_local_section_title")}</span>
              <span className="uil-nav-group-count">{localMaskTotal}</span>
              <span className="uil-nav-scope-pill uil-nav-scope-pill-local">
                {t("settings-ui-layout.nav_hidden_badge_local")}
              </span>
            </div>
            <button
              type="button"
              className="uil-subtle-btn uil-local-mask-sync-btn"
              data-testid="uil-clear-local-masks"
              onClick={() => {
                syncCanvasToRegion(regionId);
                handleClearLocalMasks();
              }}
            >
              <Icon name="undo" size={11} />
              <span>{t("settings-ui-layout.nav_local_clear_btn")}</span>
            </button>
          </div>
          <p className="uil-local-masks-desc">{t("settings-ui-layout.nav_local_desc")}</p>

          {localHiddenPageEntries.length > 0 && (
            <div className="uil-local-masks-group" data-testid="uil-local-hidden-pages">
              <div className="uil-local-masks-subhead">
                <span>{t("settings-ui-layout.nav_local_pages_heading")}</span>
                <span className="uil-nav-group-count">{localHiddenPageEntries.length}</span>
              </div>
              <div className="uil-linear-list" role="list">
                {localHiddenPageEntries.map((entry) => {
                  const itemId = navPagePlacementId(entry.page.k);
                  const isFocused = focusedItemId === itemId;
                  const deckRowId = sharedOmittedByKey.has(entry.page.k) ? undefined : itemId;
                  return (
                    <div
                      key={entry.page.k}
                      role="listitem"
                      className="uil-local-mask-row"
                      data-deck-row={deckRowId}
                      data-local-hidden-page={entry.page.k}
                      data-focused={isFocused ? "true" : undefined}
                    >
                      <div className="uil-linear-main" title={entry.page.label}>
                        <span className="uil-linear-icon uil-omitted-icon">
                          <Icon name={entry.page.icon} size={14} stroke={1.85} />
                        </span>
                        <span className="uil-linear-name">{entry.page.label}</span>
                        <span className="uil-nav-scope-pill uil-nav-scope-pill-local">
                          {t("settings-ui-layout.nav_hidden_badge_local")}
                        </span>
                        {!compact && entry.source === "both" && (
                          <span className="uil-linear-sub">{t("settings-ui-layout.nav_hidden_badge_shared")}</span>
                        )}
                      </div>
                      <button
                        type="button"
                        className="uil-subtle-btn uil-nav-restore-btn"
                        data-restore-local-nav={entry.page.k}
                        onClick={() => {
                          syncCanvasToRegion(regionId);
                          handleShowLocalNavPage(entry.page.k);
                        }}
                      >
                        <Icon name="eye" size={12} />
                        <span>{t("settings-ui-layout.nav_local_restore_btn")}</span>
                      </button>
                    </div>
                  );
                })}
              </div>
            </div>
          )}

          {localHiddenRowEntries.length > 0 && (
            <div className="uil-local-masks-group" data-testid="uil-local-hidden-rows">
              <div className="uil-local-masks-subhead">
                <span>{t("settings-ui-layout.nav_local_rows_heading")}</span>
                <span className="uil-nav-group-count">{localHiddenRowEntries.length}</span>
              </div>
              <div className="uil-linear-list" role="list">
                {localHiddenRowEntries.map((row) => (
                  <div
                    key={row.key}
                    role="listitem"
                    className="uil-local-mask-row"
                    data-local-hidden-row={row.key}
                  >
                    <div className="uil-linear-main" title={t(row.labelKey)}>
                      <span className="uil-linear-icon uil-omitted-icon">
                        <Icon name={row.icon} size={14} stroke={1.85} />
                      </span>
                      <span className="uil-linear-name">{t(row.labelKey)}</span>
                      <span className="uil-nav-scope-pill uil-nav-scope-pill-local">
                        {t("settings-ui-layout.nav_hidden_badge_local")}
                      </span>
                    </div>
                    <button
                      type="button"
                      className="uil-subtle-btn uil-nav-restore-btn"
                      data-restore-local-row={row.key}
                      onClick={() => {
                        syncCanvasToRegion("core/navigation.sidebar-conversations");
                        handleShowLocalRowMeta(row.key);
                      }}
                    >
                      <Icon name="eye" size={12} />
                      <span>{t("settings-ui-layout.nav_local_restore_btn")}</span>
                    </button>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}

      {/* Loop B (11.9): Sidebar page arrangement (Top / Groups / More) with in-place hidden state (no jump section) */}
      <div className="uil-nav-groups" data-testid="uil-nav-groups">
        {[
          { id: "", label: t("settings-ui-layout.nav_group_top"), custom: false, pages: editorArrangement.top },
          ...editorArrangement.groups.map((g) => ({
            id: g.id,
            label: g.title || g.id,
            custom: g.id.startsWith("u:"),
            pages: g.pages,
          })),
          { id: MORE_GROUP, label: t("settings-ui-layout.nav_group_more"), custom: false, pages: editorArrangement.more },
        ].map((group) => (
          <div
            key={group.id || "__top__"}
            className="uil-nav-group-sec"
            data-nav-group-section={group.id || "top"}
            data-group-drop={dropGroupId === group.id ? "true" : undefined}
            onDragOver={(e) => {
              if (!dragId) return;
              e.preventDefault();
              e.dataTransfer.dropEffect = "move";
              if (dropGroupId !== group.id) setDropGroupId(group.id);
            }}
            onDragLeave={(e) => {
              if (e.currentTarget.contains(e.relatedTarget as Node | null)) return;
              if (dropGroupId === group.id) setDropGroupId(null);
            }}
            onDrop={(e) => {
              e.preventDefault();
              const sourceKey = dragId || e.dataTransfer.getData("text/plain");
              if (sourceKey && !dropTarget) {
                syncCanvasToRegion(regionId);
                handlePlaceNavPage(sourceKey, { to: group.id, first: true });
              }
              setDragId(null);
              setDropTarget(null);
              setDropGroupId(null);
            }}
          >
            <div className="uil-nav-group-head">
              {renamingGroupId === group.id ? (
                <form
                  className="flex flex-1 items-center gap-1.5"
                  onSubmit={(e) => {
                    e.preventDefault();
                    handleCommitRenameGroup(group.id);
                  }}
                >
                  <input
                    type="text"
                    className="uil-new-group-input h-5"
                    autoFocus
                    value={renameGroupValue}
                    onChange={(e) => setRenameGroupValue(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Escape") {
                        e.stopPropagation();
                        setRenamingGroupId(null);
                      }
                    }}
                  />
                  <button type="submit" className="uil-subtle-btn">
                    {t("settings-ui-layout.nav_group_save")}
                  </button>
                </form>
              ) : (
                <>
                  <span className="uil-nav-group-name">{group.label}</span>
                  <span className="uil-nav-group-count">{group.pages.length}</span>
                  {group.custom && (
                    <div className="ml-auto flex items-center gap-0.5">
                      <button
                        type="button"
                        className="uil-nav-group-action"
                        data-rename-group={group.id}
                        aria-label={t("settings-ui-layout.nav_group_rename")}
                        title={t("settings-ui-layout.nav_group_rename")}
                        onClick={() => {
                          setRenamingGroupId(group.id);
                          setRenameGroupValue(group.label);
                        }}
                      >
                        <Icon name="pencil" size={11} />
                      </button>
                      <button
                        type="button"
                        className="uil-nav-group-del"
                        data-delete-group={group.id}
                        aria-label={t("settings-ui-layout.nav_group_delete")}
                        title={t("settings-ui-layout.nav_group_delete")}
                        onClick={() => {
                          syncCanvasToRegion(regionId);
                          handleDeleteNavGroup(group.id);
                        }}
                      >
                        <Icon name="trash" size={12} />
                      </button>
                    </div>
                  )}
                </>
              )}
            </div>

            {group.pages.length === 0 ? (
              <div className="uil-nav-group-empty">{t("settings-ui-layout.nav_group_empty")}</div>
            ) : (
              <div className="uil-linear-list" role="list">
                {group.pages.map((page) => {
                  const itemId = navPagePlacementId(page.k);
                  const management = SIDEBAR_PAGE_MANAGEMENT[page.k];
                  const isFocused = focusedItemId === itemId;
                  const isDragging = dragId === page.k;
                  const dropPos = dropTarget?.id === page.k ? dropTarget.pos : undefined;
                  const currentGroup = navPageGroupOf(page.k);
                  const isProtected = isProtectedNavPage(page.k);
                  const isPending = pendingOmissionKeys.has(page.k);
                  const omittedEntry = sharedOmittedByKey.get(page.k);
                  const isOmitted = Boolean(omittedEntry);
                  const canDrag = !isOmitted;
                  const rowChoices = [
                    ...navGroupOptions,
                    ...(isOmitted || !isProtected
                      ? [{ id: OMITTED_DESTINATION, label: t("settings-ui-layout.nav_dest_omit") }]
                      : []),
                  ];

                  return (
                    <div
                      key={page.k}
                      role="listitem"
                      draggable={canDrag}
                      className={`uil-linear-row uil-linear-nav-row${isOmitted ? " uil-omitted-nav-row" : ""}`}
                      data-deck-row={itemId}
                      data-nav-page-key={page.k}
                      data-omitted-nav-page={isOmitted ? page.k : undefined}
                      data-nav-hidden={isOmitted ? "true" : undefined}
                      data-focused={isFocused ? "true" : undefined}
                      data-dragging={isDragging ? "true" : undefined}
                      data-drop-pos={dropPos}
                      onDragStart={(e) => {
                        if (!canDrag) return;
                        setDragId(page.k);
                        e.dataTransfer.effectAllowed = "move";
                        e.dataTransfer.setData("text/plain", page.k);
                      }}
                      onDragOver={(e) => {
                        if (!canDrag || !dragId || dragId === page.k) return;
                        e.preventDefault();
                        e.stopPropagation();
                        e.dataTransfer.dropEffect = "move";
                        const rect = e.currentTarget.getBoundingClientRect();
                        const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
                        setDropTarget((prev) => (prev && prev.id === page.k && prev.pos === pos ? prev : { id: page.k, pos }));
                        if (dropGroupId !== group.id) setDropGroupId(group.id);
                      }}
                      onDrop={(e) => {
                        if (!canDrag) return;
                        e.preventDefault();
                        e.stopPropagation();
                        const sourceKey = dragId || e.dataTransfer.getData("text/plain");
                        if (sourceKey && sourceKey !== page.k) {
                          syncCanvasToRegion(regionId);
                          handlePlaceNavPage(sourceKey, { near: page.k, after: dropPos === "after" });
                        }
                        setDragId(null);
                        setDropTarget(null);
                        setDropGroupId(null);
                      }}
                      onDragEnd={() => {
                        setDragId(null);
                        setDropTarget(null);
                        setDropGroupId(null);
                      }}
                    >
                      <div className="uil-linear-main" title={page.label}>
                        <button
                          type="button"
                          className="uil-drag-handle"
                          disabled={!canDrag}
                          aria-label={t("settings-ui-layout.drag_reorder_hint")}
                          title={t("settings-ui-layout.drag_reorder_hint")}
                          onKeyDown={(e) => {
                            if (!canDrag) return;
                            if (e.key === "ArrowUp") {
                              e.preventDefault();
                              syncCanvasToRegion(regionId);
                              handleStepNavPage(page.k, -1);
                            } else if (e.key === "ArrowDown") {
                              e.preventDefault();
                              syncCanvasToRegion(regionId);
                              handleStepNavPage(page.k, 1);
                            }
                          }}
                        >
                          <Icon name="grip" size={12} />
                        </button>
                        <span className={`uil-linear-icon${isOmitted ? " uil-omitted-icon" : ""}`}>
                          <Icon name={page.icon} size={14} stroke={1.85} />
                        </span>
                        <span className="uil-linear-name">{page.label}</span>
                        {isOmitted && (
                          <span className="uil-nav-scope-pill uil-nav-scope-pill-hidden">
                            {t("settings-ui-layout.search_status_hidden")}
                          </span>
                        )}
                        {omittedEntry?.source === "both" && (
                          <span className="uil-nav-scope-pill uil-nav-scope-pill-local">
                            {t("settings-ui-layout.nav_omitted_also_local")}
                          </span>
                        )}
                        {!isOmitted && !compact && isProtected && (
                          <span className="uil-linear-sub">{t("settings-ui-layout.nav_protected_settings_hint")}</span>
                        )}
                      </div>

                      <div className="uil-linear-state uil-nav-state-controls">
                        {isOmitted && !sidebarVisibilitySupported && omittedEntry?.source !== "default" ? (
                          <span className="uil-lock-pill" data-omitted-readonly={page.k}>
                            {t("settings-ui-layout.nav_omitted_readonly")}
                          </span>
                        ) : (
                          <>
                            <select
                              className="uil-group-select"
                              data-group-select={page.k}
                              aria-label={`${page.label} · ${t("settings-ui-layout.nav_move_group_aria")}`}
                              disabled={isPending}
                              value={isOmitted ? OMITTED_DESTINATION : currentGroup}
                              onChange={(e) => {
                                syncCanvasToRegion(regionId);
                                handleSelectNavDestination(page.k, e.target.value);
                              }}
                            >
                              {rowChoices.map((opt) => (
                                <option key={opt.id || "__top__"} value={opt.id}>
                                  {opt.label}
                                </option>
                              ))}
                            </select>
                            {isOmitted ? (
                              <button
                                type="button"
                                className={compact ? "uil-nav-omit-btn uil-nav-omit-btn-restore" : "uil-subtle-btn uil-nav-restore-btn"}
                                data-restore-omitted-nav={page.k}
                                disabled={isPending}
                                aria-label={`${page.label} · ${t("settings-ui-layout.nav_restore_btn")}`}
                                title={t("settings-ui-layout.nav_restore_btn")}
                                onClick={() => handleRestore(page.k)}
                              >
                                <Icon name="eye" size={compact ? 13 : 12} />
                                {!compact && <span>{t("settings-ui-layout.nav_restore_btn")}</span>}
                              </button>
                            ) : isProtected ? (
                              <span
                                className="uil-lock-pill uil-nav-protected-pill"
                                data-nav-protected={page.k}
                                title={t("settings-ui-layout.nav_protected_settings_hint")}
                              >
                                <Icon name="lock" size={11} />
                                <span>{t("settings-ui-layout.nav_protected_short")}</span>
                              </span>
                            ) : sidebarVisibilitySupported ? (
                              <button
                                type="button"
                                className="uil-nav-omit-btn"
                                data-omit-nav-page={page.k}
                                disabled={isPending}
                                aria-label={`${page.label} · ${t("settings-ui-layout.nav_dest_omit")}`}
                                title={t("settings-ui-layout.nav_omit_btn_hint")}
                                onClick={() => {
                                  syncCanvasToRegion(regionId);
                                  void handleOmitNavPage(page.k);
                                }}
                              >
                                <Icon name="eyeOff" size={13} />
                              </button>
                            ) : null}
                          </>
                        )}
                      </div>

                      <div className="uil-setting-col">
                        {management && (
                          <button
                            type="button"
                            className="uil-setting-link"
                            data-jump-setting={management.route.category}
                            title={formatManagementLinkTitle(management, assistantName)}
                            onClick={() => jumpToManagement(management, page.label)}
                          >
                            <span>{formatManagementLinkText(management, assistantName, compact)}</span>
                            <Icon name="arrowUpRight" size={11} stroke={2} />
                          </button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        ))}
      </div>
    </div>
  );
}
