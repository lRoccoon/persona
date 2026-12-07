// Settings v2 Shell (#23352, #24125):
// - Default-OFF full-screen focus mode (optional data-settings-focused on [data-app-shell] via lib/settings/focus-mode.ts)
// - 4 balanced groups x 18 concise categories, 100% visible without scroll at 1280x800
// - Left 228px sidebar: top Settings heading (with inline Back to Persona in focus mode) + Cmd+K / / cross-page search + 4x18 nav
// - No redundant desktop top bar; clean 20px in-content page header + lazy "Modified only", view-mode, and focus-mode chips
// - Unified <Group title> SSOT right-rail TOC across all pages (>= 2 groups & >= 780px scroller width)
// - Optional default-OFF continuous scroll mode wired to lib/settings/scroll-mode.ts
// - Crisp mobile (390x844) category list -> detail page back stack with zero horizontal overflow
import "./settings-v2.css";
import {
  Suspense,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { moduleOn, useModuleStates } from "../../core/module-host";
import { t } from "../../i18n";
import { takeOverlayEntry } from "../../lib/back-close";
import { BASE, stripBase } from "../../lib/base";
import { settingsTarget } from "../../lib/channels";
import { lazyPage } from "../../lib/lazy-page";
import { otherManager, pinManagerAt, useChosenManager, useShownManager } from "../../lib/manager-choice";
import { useHasUnseenLabs } from "../../lib/labs-seen";
import { href, navigate, subscribeRoute } from "../../lib/router";
import { useScrollMemory } from "../../lib/scroll-memory";
import { composing } from "../../lib/send-history";
import { isShortcutsHeld } from "../../lib/shortcuts";
import { resolveSettingsV2Route } from "../../lib/settings/compat-routes";
import {
  readSettingsFocusMode,
  subscribeSettingsFocusMode,
  writeSettingsFocusMode,
} from "../../lib/settings/focus-mode";
import { isSafeUiMode, preserveSafeUi } from "../../lib/settings/safe-ui";
import {
  readSettingsScrollMode,
  subscribeSettingsScrollMode,
  writeSettingsScrollMode,
} from "../../lib/settings/scroll-mode";
import {
  integrationHref,
  integrationManager,
  integrationScope,
  isIntegrationDetailRoute,
  SUB,
  type IntegrationsRoute,
} from "../../lib/settings-href";
import { useStore } from "../../lib/store";
import { useInboxSourcesShown } from "../../lib/subscriptions";
import { Button, cx, EASE, IconButton, Loading } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { NoticeDot } from "../../ui/NoticeDot";
import { SHEET_QUERY, useMedia } from "../../ui/overlay";
import { scrollBehavior } from "../../ui/stream/motion";
import { ASSISTANT_PREFIXES } from "../settings/assistant-prefixes";
import { readIntegrationsAddress, readIntegrationsLink } from "../settings/integrations/compat/legacy-routes";
import { MODELS_VIEW_PARAM, requestedModelsPage, type ModelsPage } from "../settings/models-pages";
import {
  categoryState,
  FROM_LIST,
  integrationChildState,
  integrationParent,
  stepsToList,
  type SettingsSection,
} from "../settings/nav";
import { CompactRowHints, Group, Row } from "../settings/SettingsParts";
import { SettingsTocLayout } from "../settings/SettingsToc";
import { useWebShells } from "../settings/WebShellPicker";
import { AssistantScopeBar } from "./AssistantScopeBar";
import { CategoryContent } from "./CategoryContent";
import type { ContinuousScrollApi } from "./ContinuousScrollStream";
import {
  categoryHint,
  categoryLabel,
  categoryMeta,
  detectModifiedCategories,
  findModuleSubpage,
  groupLabel,
  searchV2Settings,
  V2_CATEGORIES,
  V2_GROUPS,
  type V2CategoryId,
  type V2SearchResult,
} from "./registry";

const ContinuousScrollStream = lazyPage(() =>
  import("./ContinuousScrollStream").then((m) => m.ContinuousScrollStream),
);

function readLoc() {
  return {
    path: stripBase(location.pathname),
    search: location.search,
    hash: location.hash,
    state: history.state as unknown,
  };
}

function buildV2Href(
  category: V2CategoryId,
  opts?: { sub?: string | null; view?: ModelsPage; anchor?: string },
): string {
  const q = new URLSearchParams();
  q.set("tab", category);
  if (opts?.sub) {
    const param = category === "modules" ? "subpage" : SUB[category] ?? "sub";
    q.set(param, opts.sub);
  }
  if (category === "models" && opts?.view) q.set(MODELS_VIEW_PARAM, opts.view);
  const hash = opts?.anchor ? `#${opts.anchor}` : "";
  return preserveSafeUi(`/settings?${q.toString()}${hash}`, location);
}

function hasExplicitDestination(path: string, search: string, hash: string): boolean {
  const q = new URLSearchParams(search);
  if (q.get("tab") || q.get("subpage") || q.get("page")) return true;
  if (path !== "/settings" && path !== "/settings/") return true;
  return hash.length > 1;
}

export function SettingsV2Shell({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  useModuleStates();
  const phone = useMedia(SHEET_QUERY);
  const picked = useChosenManager();
  const targetManager = useShownManager();
  const assistantStore = useStore((s) => s.assistant);
  const hasInboxSources = useInboxSourcesShown() === true;
  const hasWebShells = useWebShells().length > 0;
  const taskWorkspace = assistantStore?.tasks_kernel === true && moduleOn("task-workspace");
  const scrollMode = useSyncExternalStore(subscribeSettingsScrollMode, readSettingsScrollMode, () => false);
  const focusMode = useSyncExternalStore(subscribeSettingsFocusMode, readSettingsFocusMode, () => false);

  const [loc, setLoc] = useState(readLoc);
  const [query, setQuery] = useState("");
  const [modifiedOnly, setModifiedOnly] = useState(false);
  const [extensionPageWide, setExtensionPageWide] = useState(false);
  const [wideIntegrations, setWideIntegrations] = useState(false);
  const [spiedCategory, setSpiedCategory] = useState<V2CategoryId | null>(null);
  const searchResults = useMemo(
    () => searchV2Settings(query, hasInboxSources, hasWebShells, taskWorkspace),
    [query, hasInboxSources, hasWebShells, taskWorkspace],
  );
  const scroller = useRef<HTMLDivElement>(null);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const streamApiRef = useRef<ContinuousScrollApi>(null);
  const contentId = useId();

  // Toggle outer desktop sidebar visibility only when full-screen focus mode is explicitly enabled on desktop.
  useLayoutEffect(() => {
    const shell = document.querySelector("[data-app-shell]");
    if (!shell) return;
    if (!phone && focusMode) {
      shell.setAttribute("data-settings-focused", "");
    } else {
      shell.removeAttribute("data-settings-focused");
    }
    return () => shell.removeAttribute("data-settings-focused");
  }, [phone, focusMode]);

  useEffect(() => {
    return subscribeRoute(() => {
      const p = stripBase(location.pathname);
      if (p === "/settings" || p.startsWith("/settings/")) setLoc(readLoc());
    });
  }, []);

  // Global Cmd+K / Ctrl+K (and `/` outside editable elements) focuses the Settings search box.
  useEffect(() => {
    if (phone) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (isShortcutsHeld() || e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        e.stopPropagation();
        searchInputRef.current?.focus();
        searchInputRef.current?.select();
        return;
      }
      if (e.key === "/" && !e.metaKey && !e.ctrlKey && !e.altKey) {
        const active = document.activeElement as HTMLElement | null;
        const tag = (active?.tagName ?? "").toLowerCase();
        if (tag === "input" || tag === "textarea" || tag === "select" || active?.isContentEditable) return;
        e.preventDefault();
        searchInputRef.current?.focus();
      }
    };
    window.addEventListener("keydown", onKeyDown, true);
    return () => window.removeEventListener("keydown", onKeyDown, true);
  }, [phone]);

  const integrationAddress = useMemo(
    () => readIntegrationsAddress(loc.search, loc.path, loc.hash),
    [loc.search, loc.path, loc.hash],
  );
  const integration = integrationAddress?.route;

  const resolvedRoute = useMemo(() => {
    return resolveSettingsV2Route(new URL(loc.path + loc.search + loc.hash, "https://example.invalid"), { taskWorkspace });
  }, [loc.path, loc.search, loc.hash, taskWorkspace]);

  const explicitTarget = hasExplicitDestination(loc.path, loc.search, loc.hash);
  const listed = phone && !explicitTarget && !integration;
  const queryParams = useMemo(() => new URLSearchParams(loc.search), [loc.search]);

  const routeCategory: V2CategoryId = integration ? "integrations" : (resolvedRoute?.category ?? "general");
  const sub =
    resolvedRoute?.category === "modules" && resolvedRoute.subpage
      ? resolvedRoute.subpage
      : queryParams.get("purpose") ?? queryParams.get("page") ?? queryParams.get("subpage") ?? queryParams.get("integration") ?? queryParams.get("sub");

  const activeModuleSub = routeCategory === "modules" && sub ? findModuleSubpage(sub) : null;
  const isRecoverySubpage = routeCategory === "hub" && (sub === "recovery" || resolvedRoute?.anchor === "hub-recovery");
  const isSubpage = activeModuleSub !== null || isRecoverySubpage;
  const isIntegrationDetail = Boolean(integration && isIntegrationDetailRoute(integration.view));

  // Continuous scroll mode activates only on desktop when toggled ON and not inside a deep subpage/detail view.
  const streamActive = !phone && !listed && scrollMode && !isSubpage && !isIntegrationDetail;
  const activeId: V2CategoryId = streamActive && spiedCategory ? spiedCategory : routeCategory;
  const activeMeta = categoryMeta(activeId);

  const modelsPage: ModelsPage =
    (routeCategory === "models" ? requestedModelsPage(loc.search, loc.hash, sub) : null) ?? "connections";
  const manager = otherManager(picked ?? undefined);
  const linkedManager = queryParams.get("manager") ?? undefined;
  const effectiveAssistantScoped = Boolean(activeMeta.assistantScoped || activeModuleSub?.assistantScoped);

  useEffect(() => {
    if (!streamActive) setSpiedCategory(null);
  }, [streamActive]);

  const pinAssistantManager = effectiveAssistantScoped || streamActive;
  useLayoutEffect(() => {
    if (pinAssistantManager) return pinManagerAt(ASSISTANT_PREFIXES, manager);
  }, [pinAssistantManager, manager]);

  useLayoutEffect(() => {
    const host = scroller.current;
    if (!host || routeCategory !== "integrations" || phone) return;
    const measure = () => setWideIntegrations(host.clientWidth >= 740);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const obs = new ResizeObserver(measure);
    obs.observe(host);
    return () => obs.disconnect();
  }, [routeCategory, phone]);

  useScrollMemory(
    scroller,
    listed ? "settings-v2/list" : streamActive ? "settings-v2/stream" : `settings-v2/${routeCategory}/${sub ?? ""}/${modelsPage}`,
    { visitAtTop: true },
  );

  // Anchor scroll & brief accent highlight (search jumps & #hash deep links).
  useEffect(() => {
    const target = resolvedRoute?.anchor;
    const box = scroller.current;
    if (!target || !box || listed) return;
    const find = () => {
      const page = streamActive ? box.querySelector(`[data-settings-v2-stream-section="${routeCategory}"]`) : box;
      return page?.querySelector<HTMLElement>(
        `[data-settings-group="${target}"], [data-settings-row="${target}"], [data-settings-chapter="${target}"], [id="${target}"]`,
      );
    };

    let card: HTMLElement | null = null;
    let prev = "";
    let timer: ReturnType<typeof setTimeout> | undefined;
    let observer: MutationObserver | undefined;
    let resize: ResizeObserver | undefined;

    const highlight = (el: HTMLElement) => {
      const row = el.hasAttribute("data-settings-row");
      const align = () => el.scrollIntoView?.({ block: row ? "center" : "start", behavior: scrollBehavior() });
      align();
      // A row can arrive before the settings above it, which move it after the first scroll.
      if (typeof ResizeObserver !== "undefined") {
        resize = new ResizeObserver(align);
        resize.observe(el);
        if (box.firstElementChild) resize.observe(box.firstElementChild);
      }
      card = row
        ? el
        : el.querySelector<HTMLElement>(":scope > .rounded-card") ?? el.querySelector<HTMLElement>(":scope > div") ?? el;
      prev = card.style.boxShadow;
      card.style.boxShadow = "inset 0 0 0 2px var(--accent)";
      timer = setTimeout(() => {
        resize?.disconnect();
        if (card) card.style.boxShadow = prev;
        card = null;
      }, 1200);
    };

    const found = find();
    if (found) {
      highlight(found);
    } else if (typeof MutationObserver !== "undefined") {
      observer = new MutationObserver(() => {
        const el = find();
        if (!el) return;
        observer?.disconnect();
        highlight(el);
      });
      observer.observe(box, { childList: true, subtree: true });
    }

    return () => {
      observer?.disconnect();
      resize?.disconnect();
      clearTimeout(timer);
      if (card) card.style.boxShadow = prev;
    };
  }, [loc, routeCategory, resolvedRoute?.anchor, listed, streamActive]);

  const navigateCategory = (
    cat: V2CategoryId,
    opts?: { sub?: string | null; view?: ModelsPage; anchor?: string },
  ) => {
    const to = cat === "integrations" && !opts?.sub
      ? preserveSafeUi(integrationHref({ kind: "list" }, undefined, "all") + (opts?.anchor ? `#${opts.anchor}` : ""), location)
      : buildV2Href(cat, opts);
    if (streamActive && !opts?.sub && !opts?.view && opts?.anchor !== "hub-recovery") {
      history.replaceState(categoryState(history.state), "", BASE + to);
      setLoc(readLoc());
      setSpiedCategory(cat);
      streamApiRef.current?.jumpTo(cat, opts?.anchor ? () => setLoc(readLoc()) : undefined);
      return;
    }

    if (listed) history.pushState({ [FROM_LIST]: true }, "", BASE + to);
    else history.replaceState(categoryState(history.state), "", BASE + to);
    setLoc(readLoc());
  };

  const openIntegration = (
    next: IntegrationsRoute,
    action: "push" | "replace" | "root" = "push",
    conflictingHref?: string,
    anchor?: string,
  ) => {
    let to = conflictingHref ?? integrationHref(next.view, integrationManager(next.scope), next.filter);
    if (anchor) to += `#${anchor}`;
    to = preserveSafeUi(to, location);
    if (listed) history.pushState({ [FROM_LIST]: true }, "", BASE + to);
    else if (action === "push" && integration) {
      const child = integrationChildState(history.state, integration);
      if (takeOverlayEntry()) history.replaceState(child, "", BASE + to);
      else history.pushState(child, "", BASE + to);
    } else {
      history.replaceState(action === "replace" ? history.state : categoryState(history.state), "", BASE + to);
    }
    setLoc(readLoc());
  };

  const openSettingsUrl = (url: string, owner?: string) => {
    const link = readIntegrationsLink(url, owner);
    if (link) {
      return openIntegration(link.route, "push", undefined, link.hash.slice(1) || undefined);
    }
    const target = settingsTarget(url);
    if (target) {
      const parsed = resolveSettingsV2Route(
        new URL(`/settings?tab=${encodeURIComponent(target.tab)}${target.anchor ? `#${encodeURIComponent(target.anchor)}` : ""}`, "https://example.invalid"),
        { taskWorkspace },
      );
      if (parsed) {
        const nextSub = parsed.category === "modules" ? parsed.subpage ?? target.sub : target.sub;
        navigateCategory(parsed.category, { sub: nextSub, anchor: target.anchor ?? parsed.anchor });
      }
    }
  };

  const toMobileList = () => {
    const steps = stepsToList(history.state);
    if (steps) return steps === 1 ? history.back() : history.go(-steps);
    history.replaceState(null, "", BASE + preserveSafeUi(href({ name: "settings" }), location));
    setLoc(readLoc());
  };

  const parent = integration ? integrationParent(loc.state) : null;
  const integrationsSplit =
    !listed &&
    !phone &&
    !streamActive &&
    wideIntegrations &&
    routeCategory === "integrations" &&
    isIntegrationDetail;

  const goBack = () => {
    if (activeModuleSub) return navigateCategory("modules");
    if (isRecoverySubpage) return navigateCategory("hub");
    if (routeCategory === "integrations" && integration && integration.view.kind !== "list") {
      return openIntegration({ scope: integrationScope(), view: { kind: "list" }, filter: integration.filter }, "root");
    }
    toMobileList();
  };

  // Lazy computation: only scan localStorage / assistant fields when the "Modified only" filter is turned ON.
  const modifiedSet = useMemo(
    () => (modifiedOnly ? detectModifiedCategories(assistantStore as unknown as Record<string, unknown> | null) : null),
    [modifiedOnly, assistantStore, loc.search, scrollMode],
  );

  const pageKey = effectiveAssistantScoped
    ? `${routeCategory}/${sub ?? ""}@${linkedManager ?? targetManager}`
    : `${routeCategory}/${sub ?? ""}`;
  const widePage = routeCategory === "integrations";
  const useTocLayout = !listed && !widePage && !streamActive;
  // An anchor scroll must measure the page without the entrance transform.
  const pageAnimation = resolvedRoute?.anchor ? undefined : { animation: `fade-up 240ms ${EASE} both` };
  const agentSection: SettingsSection | null =
    routeCategory === "agents" && (loc.hash.startsWith("#settings-") || resolvedRoute?.anchor?.startsWith("settings-"))
      ? ((resolvedRoute?.anchor ?? loc.hash.slice(1)).slice("settings-".length) as SettingsSection)
      : null;

  const pageTitle = activeModuleSub
    ? activeModuleSub.label()
    : isRecoverySubpage
      ? t("settings-recovery.title")
      : categoryLabel(activeMeta);

  const pageSubtitle = activeModuleSub
    ? activeModuleSub.hint()
    : isRecoverySubpage
      ? t("settings-v2.recovery_subtitle")
      : categoryHint(activeMeta);

  const headerControls = !phone ? (
    <>
      <button
        type="button"
        data-settings-modified-filter=""
        aria-pressed={modifiedOnly}
        onClick={() => setModifiedOnly((v) => !v)}
        className="sv2-header-chip"
      >
        <Icon name="filter" size={11} />
        <span>{t("settings-v2.filter_modified")}</span>
      </button>
      {!isSubpage && !isIntegrationDetail && (
        <button
          type="button"
          data-settings-scroll-mode-toggle=""
          aria-pressed={scrollMode}
          onClick={() => writeSettingsScrollMode(!scrollMode)}
          className="sv2-header-chip"
          title={t("settings-v2.scroll_mode_hint")}
        >
          <Icon name={scrollMode ? "layers" : "list"} size={11} />
          <span>{t(scrollMode ? "settings-v2.view_continuous" : "settings-v2.view_paginated")}</span>
        </button>
      )}
      <button
        type="button"
        data-settings-focus-mode-toggle=""
        aria-pressed={focusMode}
        onClick={() => writeSettingsFocusMode(!focusMode)}
        className="sv2-header-chip"
        title={t(focusMode ? "settings-v2.focus_mode_exit_hint" : "settings-v2.focus_mode_enter_hint")}
      >
        <Icon name={focusMode ? "collapse" : "expand"} size={11} />
        <span>{t(focusMode ? "settings-v2.focus_mode_exit" : "settings-v2.focus_mode_enter")}</span>
      </button>
    </>
  ) : null;

  const safeUi = isSafeUiMode(loc.search);
  const exitSafeUi = () => {
    const url = new URL(location.href);
    url.searchParams.delete("safe_ui");
    location.assign(url.toString());
  };
  const safeUiBanner = safeUi ? (
    <div data-safe-ui-banner="" className="sv2-safe-banner">
      <div className="flex min-w-0 flex-1 items-center gap-2">
        <Icon name="shield" size={15} className="shrink-0 text-orange" />
        <span>{t("settings-v2.safe_ui_banner")}</span>
      </div>
      <Button size="sm" tone="secondary" onClick={exitSafeUi}>
        {t("settings-v2.safe_ui_exit")}
      </Button>
    </div>
  ) : null;

  const pageHeader = !phone ? (
    <div data-settings-page-header="" className="sv2-page-header">
      {isSubpage && (
        <button
          type="button"
          data-settings-subpage-back=""
          onClick={() => navigateCategory(activeModuleSub ? "modules" : "hub")}
          className="sv2-subpage-back"
        >
          <Icon name="chevronLeft" size={12} stroke={2.2} />
          <span>
            {activeModuleSub ? t("settings-v2.back_to_modules") : t("settings-v2.back_to_hub")}
          </span>
        </button>
      )}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 flex-1">
          <h1 data-settings-page-title="" className="sv2-page-title">
            {pageTitle}
          </h1>
          <p data-settings-page-subtitle="" className="sv2-page-subtitle truncate">
            {pageSubtitle}
          </p>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">{headerControls}</div>
      </div>
    </div>
  ) : null;

  const renderCategory = (cat: V2CategoryId, isCurrentRoute: boolean) => (
    <CategoryContent
      category={cat}
      sub={isCurrentRoute ? sub : null}
      activeModuleSub={isCurrentRoute ? activeModuleSub : null}
      isRecoverySubpage={isCurrentRoute ? isRecoverySubpage : false}
      modelsPage={isCurrentRoute ? modelsPage : "connections"}
      agentSection={isCurrentRoute ? agentSection : null}
      manager={manager}
      linkedManager={isCurrentRoute ? linkedManager : undefined}
      search={isCurrentRoute ? loc.search : ""}
      phone={phone}
      integration={isCurrentRoute ? integration : undefined}
      integrationsSplit={isCurrentRoute ? integrationsSplit : false}
      parentView={isCurrentRoute ? parent?.view : undefined}
      onNavigate={navigateCategory}
      onOpenIntegration={openIntegration}
      onGoBack={goBack}
      onPageWide={setExtensionPageWide}
      onOpenSettingsUrl={openSettingsUrl}
    />
  );

  const handleSpyCategory = (cat: V2CategoryId) => {
    setSpiedCategory(cat);
    const to = buildV2Href(cat);
    if (stripBase(location.pathname) + location.search !== to) {
      history.replaceState(categoryState(history.state), "", BASE + to);
      setLoc(readLoc());
    }
  };

  const handleSearchPick = (item: V2SearchResult) => {
    setQuery("");
    navigateCategory(item.category, { sub: item.integrationSub ?? item.subpage, anchor: item.anchor });
  };
  const search: SearchProps = {
    query,
    results: searchResults,
    onQuery: setQuery,
    onSearchItem: handleSearchPick,
    onPick: (category) => {
      setQuery("");
      navigateCategory(category);
    },
  };

  return (
    <CompactRowHints.Provider value={true}>
      <div className="flex h-full min-h-0 min-w-0 flex-col overflow-hidden" data-settings-v2="">
        {/* Mobile-only top header (matches repo h-14 px-3 page top bar contract); desktop uses clean in-content header. */}
        {phone && (
          <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3">
            {!listed ? (
              <>
                <IconButton icon="chevronLeft" label={t("settings.back")} onClick={goBack} />
                <h1 className="sv2-mobile-title min-w-0 truncate">{pageTitle}</h1>
              </>
            ) : (
              <>
                <IconButton icon="sidebar" label={t("settings.sidebar")} onClick={onToggleSidebar} />
                <h1 className="sv2-mobile-title shrink-0 whitespace-nowrap">{t("settings.title")}</h1>
              </>
            )}
          </header>
        )}

        <div className="flex min-h-0 min-w-0 flex-1">
          {!phone && (
            <V2Sidebar
              activeId={activeId}
              focusMode={focusMode}
              modifiedOnly={modifiedOnly}
              modifiedSet={modifiedSet}
              search={search}
              searchInputRef={searchInputRef}
              contentId={contentId}
            />
          )}

          <div
            ref={scroller}
            id={contentId}
            role={listed ? undefined : "region"}
            aria-label={listed ? undefined : streamActive ? t("settings.title") : pageTitle}
            tabIndex={0}
            data-integrations-split-host={integrationsSplit ? "" : undefined}
            className={cx(
              "min-h-0 min-w-0 flex-1 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent",
              integrationsSplit ? "flex h-full overflow-hidden" : "overflow-y-auto overscroll-contain",
            )}
          >
            {listed ? (
              <div className="px-4 py-5" style={pageAnimation}>
                <div className="mb-4"><SettingsSearchBox {...search} /></div>
                {query.trim() ? (
                  <nav aria-label={t("settings.search_settings")}>
                    <SettingsSearchResults {...search} contentId={contentId} />
                  </nav>
                ) : (
                  <V2MobileList onPick={search.onPick} />
                )}
              </div>
            ) : streamActive ? (
              <Suspense fallback={<div className="px-4 py-5"><Loading /></div>}>
                <ContinuousScrollStream
                  api={streamApiRef}
                  scrollerRef={scroller}
                  initialCategory={routeCategory}
                  modifiedOnly={modifiedOnly}
                  modifiedSet={modifiedSet}
                  headerControls={headerControls}
                  onShowAll={() => setModifiedOnly(false)}
                  onSpyCategory={handleSpyCategory}
                  renderCategory={(cat) => renderCategory(cat, cat === routeCategory)}
                />
              </Suspense>
            ) : useTocLayout ? (
              <SettingsTocLayout
                key={pageKey}
                scrollerRef={scroller}
                activeAnchor={resolvedRoute?.anchor}
                wideMinWidth={780}
                minChapters={2}
                autoGroupToc
                railOnly
                header={pageHeader}
                contentStyle={pageAnimation}
              >
                {safeUiBanner}
                <AssistantScopeBar assistantScoped={effectiveAssistantScoped} />
                {renderCategory(routeCategory, true)}
              </SettingsTocLayout>
            ) : (
              <div
                key={pageKey}
                data-extra-wide={integration?.view.kind === "page" && extensionPageWide ? "true" : undefined}
                className={integrationsSplit ? "flex h-full min-h-0 min-w-0 flex-1 overflow-hidden" : "sv2-wide-wrap"}
                style={pageAnimation}
              >
                <div className="min-w-0 flex-1">
                  {!integrationsSplit && pageHeader && <div className="mb-5">{pageHeader}</div>}
                  {!integrationsSplit && <AssistantScopeBar assistantScoped={effectiveAssistantScoped} />}
                  {renderCategory(routeCategory, true)}
                </div>
              </div>
            )}
          </div>
        </div>
      </div>
    </CompactRowHints.Provider>
  );
}

// ── Left Desktop Sidebar (228px: Settings heading + inline Back to Persona + Cmd+K Search + 4x18 Nav) ──

interface SearchProps {
  query: string;
  results: ReturnType<typeof searchV2Settings>;
  onQuery: (query: string) => void;
  onPick: (id: V2CategoryId) => void;
  onSearchItem: (item: V2SearchResult) => void;
}

function V2Sidebar({
  activeId,
  focusMode,
  modifiedOnly,
  modifiedSet,
  search,
  searchInputRef,
  contentId,
}: {
  activeId: V2CategoryId;
  focusMode: boolean;
  modifiedOnly: boolean;
  modifiedSet: Set<V2CategoryId> | null;
  search: SearchProps;
  searchInputRef: React.RefObject<HTMLInputElement | null>;
  contentId: string;
}) {
  const navRef = useRef<HTMLElement>(null);
  const labsUnseen = useHasUnseenLabs();
  const { query, onPick } = search;

  useEffect(() => {
    navRef.current?.querySelector('[aria-current="page"]')?.scrollIntoView?.({ block: "nearest" });
  }, [activeId, query]);

  return (
    <aside data-settings-v2-sidebar="" className="sv2-sidebar">
      <div className="sv2-sidebar-top">
        <div className="sv2-sidebar-head">
          <h2 data-settings-sidebar-title="" className="sv2-sidebar-title">
            {t("settings.title")}
          </h2>
          {focusMode && (
            <button
              type="button"
              data-settings-back-home=""
              onClick={() => navigate({ name: "persona" })}
              className="sv2-back-btn"
            >
              <Icon name="chevronLeft" size={12} stroke={2.2} className="shrink-0" />
              <span>{t("settings-v2.back_to_persona")}</span>
            </button>
          )}
        </div>

        <SettingsSearchBox {...search} inputRef={searchInputRef} />
      </div>

      <nav ref={navRef} aria-label={t("settings.categories")} className="sv2-nav">
        {query.trim() ? (
          <SettingsSearchResults {...search} activeId={activeId} modifiedSet={modifiedSet} contentId={contentId} />
        ) : (
          <div className="sv2-nav-groups">
            {V2_GROUPS.map((group) => {
              const items = V2_CATEGORIES.filter(
                (c) => c.group === group.id && (!modifiedOnly || (modifiedSet?.has(c.id) ?? false)),
              );
              if (!items.length) return null;
              return (
                <div key={group.id} data-settings-nav-group={group.id}>
                  <div data-settings-nav-group-label="" className="sv2-nav-group-label">
                    {groupLabel(group)}
                  </div>
                  <div className="sv2-nav-items">
                    {items.map((c) => (
                      <SidebarItemRow
                        key={c.id}
                        id={c.id}
                        icon={c.icon}
                        label={categoryLabel(c)}
                        hint={categoryHint(c)}
                        selected={activeId === c.id}
                        modified={modifiedOnly && (modifiedSet?.has(c.id) ?? false)}
                        notice={c.id === "labs" && labsUnseen}
                        contentId={contentId}
                        onPick={onPick}
                      />
                    ))}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </nav>
    </aside>
  );
}

function SettingsSearchBox({
  query,
  results,
  onQuery,
  onPick,
  onSearchItem,
  inputRef,
}: SearchProps & { inputRef?: React.RefObject<HTMLInputElement | null> }) {
  return (
    <label className="sv2-search-box max-sm:min-h-11">
      <Icon name="search" size={13} stroke={2} className="shrink-0 text-ink-3" />
      <input
        ref={inputRef}
        data-settings-search-input=""
        value={query}
        onChange={(e) => onQuery(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Escape" && query) {
            e.preventDefault();
            e.stopPropagation();
            onQuery("");
          } else if (e.key === "Enter" && query.trim() && !composing(e.nativeEvent)) {
            e.preventDefault();
            if (results.categories.length) onPick(results.categories[0].id);
            else if (results.items.length) onSearchItem(results.items[0]);
          }
        }}
        placeholder={t("settings.search_placeholder_settings")}
        aria-label={t("settings.search_settings")}
        enterKeyHint="search"
        className="sv2-search-input"
      />
      {query ? (
        <IconButton icon="x" label={t("settings.clear")} size={20} iconSize={11} className="max-sm:min-h-11 max-sm:min-w-11" onClick={() => onQuery("")} />
      ) : inputRef && (
        <kbd data-settings-search-kbd="" className="sv2-search-kbd">⌘K</kbd>
      )}
    </label>
  );
}

function SettingsSearchResults({
  results,
  onPick,
  onSearchItem,
  activeId,
  modifiedSet,
  contentId,
}: Pick<SearchProps, "results" | "onPick" | "onSearchItem"> & {
  activeId?: V2CategoryId;
  modifiedSet?: Set<V2CategoryId> | null;
  contentId: string;
}) {
  const labsUnseen = useHasUnseenLabs();
  return (
    <>
      {results.categories.map((c) => (
        <SidebarItemRow
          key={c.id}
          id={c.id}
          icon={c.icon}
          label={categoryLabel(c)}
          hint={categoryHint(c)}
          selected={activeId === c.id}
          modified={modifiedSet?.has(c.id) ?? false}
          notice={c.id === "labs" && labsUnseen}
          contentId={contentId}
          onPick={onPick}
        />
      ))}
      {results.items.length > 0 && (
        <div className="sv2-search-section-label">{t("settings.search_in_page")}</div>
      )}
      {results.items.map((item) => (
        <button
          key={item.key}
          type="button"
          onClick={() => onSearchItem(item)}
          className="sv2-search-result max-sm:min-h-11"
        >
          <span className="min-w-0 break-words">
            <span className="font-medium text-ink">{categoryLabel(categoryMeta(item.category))}</span>
            <span className="mx-1 text-ink-3">›</span>
            <span>{item.title}</span>
          </span>
        </button>
      ))}
      {!results.categories.length && !results.items.length && (
        <p className="sv2-search-empty">{t("settings.search_no_results")}</p>
      )}
    </>
  );
}

function SidebarItemRow({
  id,
  icon,
  label,
  hint,
  selected,
  modified,
  notice,
  contentId,
  onPick,
}: {
  id: V2CategoryId;
  icon: IconName;
  label: string;
  hint: string;
  selected: boolean;
  modified: boolean;
  notice: boolean;
  contentId: string;
  onPick: (id: V2CategoryId) => void;
}) {
  return (
    <button
      type="button"
      data-settings-v2-tab={id}
      data-selected={selected ? "true" : undefined}
      title={hint}
      onClick={() => onPick(id)}
      aria-current={selected ? "page" : undefined}
      aria-controls={contentId}
      className="sv2-nav-item max-sm:min-h-11"
    >
      {selected && <span aria-hidden="true" className="sv2-nav-indicator" />}
      <Icon name={icon} size={14} className="shrink-0" />
      <span className="min-w-0 flex-1 truncate">{label}</span>
      {modified && <span aria-hidden="true" className="sv2-modified-dot" />}
      {notice && <NoticeDot />}
    </button>
  );
}

function V2MobileList({ onPick }: { onPick: (id: V2CategoryId) => void }) {
  const labsUnseen = useHasUnseenLabs();
  return (
    <nav aria-label={t("settings.categories")} data-settings-v2-mobile-list="">
      {V2_GROUPS.map((group) => {
        const items = V2_CATEGORIES.filter((c) => c.group === group.id);
        if (!items.length) return null;
        return (
          <Group key={group.id} anchor={`nav-${group.id}`} title={groupLabel(group)}>
            {items.map((c) => (
              <Row
                key={c.id}
                icon={c.icon}
                label={categoryLabel(c)}
                hint={categoryHint(c)}
                onClick={() => onPick(c.id)}
              >
                {c.id === "labs" && labsUnseen ? <NoticeDot /> : undefined}
              </Row>
            ))}
          </Group>
        );
      })}
    </nav>
  );
}
