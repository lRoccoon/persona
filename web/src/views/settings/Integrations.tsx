// Lazy-loaded unified Settings › Integrations & Extensions view (integrations_v2, #14874 / Refs #14802).
// Aggregates built-in services, channels, connectors, standalone push sources, and installed extensions
// into one deduplicated list with capability filter chips, subscription health alerts, Extension Market access,
// inline IntegrationDetail (#14868) mounting, and a lazy-loaded Data Flow view (#15423).
import { Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { connectorBrand } from "../../lib/connectors";
import { extensionDetail, type HubExtensionDetail, type JsonObject } from "../../lib/extensions";
import { ExtensionOwnerScope } from "../../lib/extension-owner";
import type { IntegrationFilterCapability as IntegrationCapability } from "../../lib/integrations-projection-wire";
import { lazyPage } from "../../lib/lazy-page";
import { chooseManager, otherManager, useShownManager } from "../../lib/manager-choice";
import { managerOf, useRoster } from "../../lib/managers";
import { Button, cx, IconButton, Loading } from "../../ui/atoms";
import { BrandMark } from "../../ui/BrandMark";
import { ChannelMark } from "../../ui/ChannelMark";
import { Empty } from "../../ui/Empty";
import { ExtensionLogo } from "../../ui/ExtensionLogo";
import { Icon } from "../../ui/icons";
import { ListError } from "../../ui/ListError";
import { Segmented } from "../assistant/parts";
import { OfflineState, useShownOffline } from "../ManagerParts";
import { LazySourcesUI } from "../subscriptions/lazy-sources";
import { SentSettings } from "./SentSettings";
import { Group, Row, SettingsHint } from "./SettingsParts";
import {
  integrationManager,
  integrationScope,
  isIntegrationDetailRoute,
  type DataFlowTab,
  type IntegrationFilter,
  type IntegrationsRoute,
  type IntegrationView,
} from "../../lib/settings-href";
import {
  classifyIntegrationAttention,
  countIntegrationItems,
  effectiveAlertTone,
  filterIntegrationItems,
  groupIntegrationItemsByCapability,
  isIntegrationUnconfigured,
  orderFlatIntegrationItems,
  type IntegrationItem,
  type IntegrationListFilter,
  type IntegrationListLayout,
  type IntegrationTone,
  type SubscriptionAlertSummary,
} from "./integrations/catalog";
import { ownedAssistant } from "../../lib/scoped-assistant-api";
import { useExtensionBinding } from "./integrations/extensionDrafts";
import { IntegrationReadProblem, type IntegrationDetailModel } from "./integrations/detailModel";
import { IntegrationDetailCloseProvider, IntegrationDetailShell, originBadgeLabel } from "./integrations/DetailShell";
import { CrossAssistantBanner } from "./integrations/primitives";
import { useIntegrationData } from "./integrations/useIntegrationData";

const IntegrationDetail = lazyPage(() => import("./IntegrationDetail").then((m) => m.IntegrationDetail));
const MarketCatalog = lazyPage(() => import("./ExtensionMarket").then((m) => m.MarketCatalog));
const MarketItem = lazyPage(() => import("./ExtensionMarket").then((m) => m.MarketItem));
const Markets = lazyPage(() => import("./ExtensionMarket").then((m) => m.Markets));
const ExtensionUI = lazyPage(() => import("./ExtensionView").then((m) => m.ExtensionUI));

const LazyIntegrationsFlow = lazyPage(() => import("./integrations/IntegrationsFlow").then((m) => m.IntegrationsFlow));

export interface IntegrationsProps {
  route: IntegrationsRoute;
  prefill?: JsonObject;
  onOpen: (route: IntegrationsRoute, action?: "push" | "replace" | "root") => void;
  onBack: () => void;
  /** Desktop split-pane layout (when the Settings host has room): list stays beside the open integration detail. */
  twoCol?: boolean;
  /** The page's top bar already provides Back (phone), so subviews omit their own Back button. */
  headerBack?: boolean;
  parentView?: IntegrationView;
  /** Navigate to a Settings URL linked from a channel override notice. */
  onSettings?: (url: string, manager?: string) => void;
  /** Report whether an open extension plugin_page needs the wide page container. */
  onPageWide?: (wide: boolean) => void;
}

const DOT_CLASS: Record<IntegrationTone, string> = {
  green: "bg-green",
  orange: "bg-orange",
  red: "bg-red",
  idle: "bg-line-strong",
};

const EXT_TILE: Record<IntegrationTone, string> = {
  red: "bg-red-tint text-red",
  orange: "bg-orange-tint text-orange",
  green: "bg-accent-tint text-accent-ink",
  idle: "bg-inset text-ink-3 shadow-hairline",
};

const HIDE_UNCONFIGURED_KEY = "persona.integrations.hideUnconfigured";
const LIST_LAYOUT_KEY = "persona.integrations.layout";

function readHideUnconfigured(): boolean {
  try {
    return typeof localStorage !== "undefined" && localStorage.getItem(HIDE_UNCONFIGURED_KEY) === "1";
  } catch {
    return false;
  }
}

function writeHideUnconfigured(hide: boolean) {
  try {
    if (typeof localStorage === "undefined") return;
    if (hide) localStorage.setItem(HIDE_UNCONFIGURED_KEY, "1");
    else localStorage.removeItem(HIDE_UNCONFIGURED_KEY);
  } catch {
    // Ignore storage errors (e.g. private browsing).
  }
}

function readListLayout(): IntegrationListLayout {
  try {
    return typeof localStorage !== "undefined" && localStorage.getItem(LIST_LAYOUT_KEY) === "grouped" ? "grouped" : "flat";
  } catch {
    return "flat";
  }
}

function writeListLayout(layout: IntegrationListLayout) {
  try {
    if (typeof localStorage === "undefined") return;
    if (layout === "grouped") localStorage.setItem(LIST_LAYOUT_KEY, "grouped");
    else localStorage.removeItem(LIST_LAYOUT_KEY);
  } catch {
    // Ignore storage errors (e.g. private browsing).
  }
}

const CAPABILITY_LABEL_KEY: Record<IntegrationCapability, string> = {
  channels: "settings-integrations.filter_channels",
  data: "settings-integrations.filter_data",
  tools: "settings-integrations.filter_tools",
};

const FILTER_CHIPS: readonly { id: IntegrationFilter; labelKey: string }[] = [
  { id: "all", labelKey: "settings-integrations.filter_all" },
  { id: "channels", labelKey: "settings-integrations.filter_channels" },
  { id: "data", labelKey: "settings-integrations.filter_data" },
  { id: "tools", labelKey: "settings-integrations.filter_tools" },
];

function ItemMark({ item }: { item: IntegrationItem }) {
  if (item.kind === "extension") {
    return (
      <ExtensionLogo
        url={item.extension?.icon_url}
        manager={item.extension?.manager ?? item.manager ?? ""}
        iconSize={15}
        className={cx("flex size-8 shrink-0 items-center justify-center rounded-control", EXT_TILE[item.tone])}
      />
    );
  }
  if (item.kind === "source") {
    const toneClass =
      item.alertTone === "red"
        ? "bg-red-tint text-red"
        : item.alertTone === "orange"
          ? "bg-orange-tint text-orange"
          : "bg-accent-tint text-accent-ink";
    return (
      <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-control", toneClass)}>
        <Icon name="bell" size={15} />
      </span>
    );
  }
  if (item.channel) {
    return <ChannelMark c={item.channel} size={32} />;
  }
  const brand = connectorBrand(item.id === "feishu-bot" ? "lark" : item.id);
  if (brand) {
    return (
      <span className="flex size-8 shrink-0 items-center justify-center rounded-control bg-surface shadow-hairline">
        <BrandMark brand={brand} size={32} fit="tile" />
      </span>
    );
  }
  const icon = item.id === "mail" ? "mail" : item.id === "imessage" || item.id === "lark" ? "chat" : item.id === "feishu-bot" ? "send" : "link";
  return (
    <span className="flex size-8 shrink-0 items-center justify-center rounded-control bg-accent-tint text-accent-ink">
      <Icon name={icon} size={15} />
    </span>
  );
}

function SubscriptionAlertBadge({ alert, compact = false }: { alert: SubscriptionAlertSummary; compact?: boolean }) {
  return (
    <span
      data-subscription-alert-badge={alert.state}
      className={cx(
        "inline-flex max-w-full shrink-0 items-center gap-1 rounded-full py-0.5 text-submeta font-medium whitespace-nowrap",
        compact ? "px-1.5" : "px-2",
        alert.tone === "red" ? "bg-red-tint text-red" : "bg-orange-tint text-orange",
      )}
    >
      <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", DOT_CLASS[alert.tone])} />
      <span className="truncate">{alert.badgeText}</span>
    </span>
  );
}

/** Detail pane for a standalone push source (or single source deep link), composed through IntegrationDetailShell. */
function PushSourceDetailPane({
  state,
  item,
  manager,
  onBack,
  backLabel,
  onClose,
  onSwitchAssistant,
  onOpenDataFlow,
  reloadKey,
  onReload,
  model,
  resourceKey,
  editable,
}: {
  state: string;
  item: IntegrationItem | null;
  manager: string;
  onBack?: () => void;
  backLabel?: string;
  onClose?: () => void;
  onSwitchAssistant?: () => void;
  onOpenDataFlow?: () => void;
  reloadKey: number;
  onReload: () => void;
  model?: IntegrationDetailModel;
  resourceKey: string;
  editable: boolean;
}) {
  const title = item?.name ?? t("subscriptions.title_sources");

  const sourceContent = (
    <>
      {!editable && <Group><SettingsHint>{t("settings-integrations.projection_read_only")}</SettingsHint></Group>}
      {editable && (
        <Suspense fallback={<Loading />}>
          <LazySourcesUI key={`${manager ?? ""}:${state}:${reloadKey}`} title={title} state={state} manager={manager} />
        </Suspense>
      )}
      {onOpenDataFlow && (
        <Group anchor="source-data-flow">
          <Row
            anchor="source-data-flow-entry"
            icon="loop"
            label={t("settings-integrations.view_sources")}
            hint={t("settings-integrations.source_data_flow_hint")}
            wrapHint
            onClick={onOpenDataFlow}
          />
        </Group>
      )}
    </>
  );

  return (
    <IntegrationDetailShell
      id={item?.id ?? "source"}
      kind="source"
      resourceKey={resourceKey}
      manager={manager}
      onBack={onBack}
      backLabel={backLabel}
      onClose={onClose}
      onSwitchAssistant={onSwitchAssistant}
      onRefresh={onReload}
      hideHeaderCard={!item}
      mark={item ? <ItemMark item={item} /> : undefined}
      title={item?.name}
      badge={item ? originBadgeLabel(item.origin, "source", { subscription: item.ref?.kind === "subscription" }) : undefined}
      status={item ? (
        <>
          <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", DOT_CLASS[item.tone])} />
          <span className="truncate">{item.statusText}</span>
        </>
      ) : undefined}
      headerBody={item?.description ? <p className="text-meta leading-relaxed text-ink-2">{item.description}</p> : undefined}
      model={model}
      slots={{ inbox: sourceContent }}
    />
  );
}

/** Full-width v2 Data Flow pane for the route's assistant. */
function SourcesFlowPane({
  onOpenSource,
  onOpenSent,
  manager,
  reloadKey,
  tab,
  onTabChange,
}: {
  manager: string;
  reloadKey: number;
  tab?: DataFlowTab;
  onTabChange?: (tab: DataFlowTab) => void;
  onOpenSource?: (page: string) => void;
  onOpenSent?: () => void;
}) {
  return (
    <Suspense fallback={<Loading />}>
      <LazyIntegrationsFlow
        key={manager ?? ""}
        manager={manager}
        reloadKey={reloadKey}
        tab={tab}
        onTabChange={onTabChange}
        onOpenSource={onOpenSource}
        onOpenSent={onOpenSent}
      />
    </Suspense>
  );
}

/** A declarative page contributed by an extension, rendered under Settings › Integrations. */
function IntegrationExtensionPage({
  id,
  ui,
  manager,
  onBack,
  onWide,
}: {
  id: string;
  ui: string;
  manager: string;
  onBack?: () => void;
  onWide?: (wide: boolean) => void;
}) {
  const { client } = useExtensionBinding(id, ownedAssistant(manager));
  const [detail, setDetail] = useState<HubExtensionDetail | null>(null);
  const [reloadCount, setReloadCount] = useState(0);
  useEffect(() => {
    extensionDetail(id, undefined, client).then(setDetail, () => {});
  }, [id, client]);
  useEffect(() => () => onWide?.(false), [onWide]);
  const title = detail?.ui?.find((u) => u.id === ui)?.title;
  return (
    <>
      <div className="mb-3 flex items-center gap-2">
        {onBack && (
          <Button tone="quiet" icon="chevronLeft" onClick={onBack} className="-ml-2">
            <span className="max-w-[240px] truncate">{detail?.name ?? id}</span>
          </Button>
        )}
        <span className="flex-1" />
        <IconButton icon="retry" label={t("settings-extensions.redraw")} onClick={() => setReloadCount((x) => x + 1)} />
      </div>
      <ExtensionOwnerScope owner={id}>
        <Suspense fallback={<Loading />}>
          <ExtensionUI key={reloadCount} extension={id} ui={ui} title={title} client={client} onWide={onWide} />
        </Suspense>
      </ExtensionOwnerScope>
    </>
  );
}

export function Integrations(props: IntegrationsProps) {
  const current = useShownManager();
  const owner = integrationManager(props.route.scope) ?? otherManager(current);
  const credential = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return <IntegrationsForManager key={JSON.stringify([credential, owner ?? current])} {...props} owner={owner} current={current} />;
}

function IntegrationsForManager({
  current,
  owner,
  route,
  prefill,
  onOpen,
  onBack,
  twoCol = false,
  headerBack = false,
  parentView,
  onSettings,
  onPageWide,
}: IntegrationsProps & { owner?: string; current: string }) {
  const { view, filter } = route;
  const roster = useRoster();
  const shownOffline = useShownOffline();
  const offline = shownOffline?.manager.id === (owner ?? current) ? shownOffline : null;
  const named = integrationManager(route.scope);
  const isCrossAssistant = named !== undefined && named !== current;
  const navigationOwner = named === current ? undefined : named;
  const go = useCallback((view: IntegrationView, action?: "push" | "replace" | "root") => {
    onOpen({ scope: integrationScope(navigationOwner), view, filter }, action);
  }, [navigationOwner, onOpen, filter]);

  const showDetail = isIntegrationDetailRoute(view);
  const compactList = showDetail && twoCol && !isCrossAssistant;
  const managerId = owner ?? current;
  const data = useIntegrationData(route, managerId, compactList, isCrossAssistant);
  const { items, loaded, loading, markets, hasInboxSources } = data;
  const [sourcesReload, setSourcesReload] = useState(0);

  const [attentionFilter, setAttentionFilter] = useState(false);
  const prevRouteFilter = useRef(filter);
  useEffect(() => {
    if (prevRouteFilter.current !== filter) {
      prevRouteFilter.current = filter;
      setAttentionFilter(false);
    }
  }, [filter]);
  const activeFilter: IntegrationListFilter = attentionFilter ? "attention" : filter;
  const setFilter = (next: IntegrationListFilter) => {
    if (next === "attention") {
      setAttentionFilter(true);
      return;
    }
    setAttentionFilter(false);
    onOpen({ scope: integrationScope(navigationOwner), view, filter: next }, "replace");
  };

  const [hideUnconfigured, setHideUnconfiguredState] = useState<boolean>(readHideUnconfigured);
  const setHideUnconfigured = useCallback((next: boolean) => {
    setHideUnconfiguredState(next);
    writeHideUnconfigured(next);
  }, []);
  const [listLayout, setListLayoutState] = useState<IntegrationListLayout>(readListLayout);
  const setListLayout = useCallback((next: IntegrationListLayout) => {
    setListLayoutState(next);
    writeListLayout(next);
  }, []);

  const visibleItems = useMemo(
    () => (hideUnconfigured ? items.filter((it) => !isIntegrationUnconfigured(it)) : items),
    [items, hideUnconfigured],
  );
  const counts = useMemo(
    () => (!hideUnconfigured && data.counts ? data.counts : countIntegrationItems(visibleItems)),
    [hideUnconfigured, data.counts, visibleItems],
  );

  const attentionItems = useMemo(() => visibleItems.filter((it) => effectiveAlertTone(it) !== undefined), [visibleItems]);
  const attentionCount = attentionItems.length;
  const hasRedAttention = useMemo(() => attentionItems.some((it) => effectiveAlertTone(it) === "red"), [attentionItems]);

  const filtered = useMemo(() => filterIntegrationItems(visibleItems, activeFilter), [visibleItems, activeFilter]);
  const unconfiguredHiddenCount = useMemo(
    () => (hideUnconfigured ? filterIntegrationItems(items, activeFilter).length - filtered.length : 0),
    [hideUnconfigured, items, activeFilter, filtered.length],
  );
  const flatOrdered = useMemo(() => orderFlatIntegrationItems(filtered), [filtered]);
  const capabilityGrouped = useMemo(
    () => groupIntegrationItemsByCapability(filtered, activeFilter),
    [filtered, activeFilter],
  );

  const isSourcesView = view.kind === "data-flow";
  const stackedRow = compactList || headerBack;
  const listScrollRef = useRef<HTMLDivElement>(null);
  const detailScrollRef = useRef<HTMLDivElement>(null);
  const viewKey = view.kind === "source" ? view.state : "id" in view ? `${view.kind}:${view.id}` : view.kind;

  const closeDetail = useCallback(() => {
    go({ kind: "list" }, "replace");
  }, [go]);

  const returnToCurrentList = useCallback(() => {
    onOpen({ scope: integrationScope(), view: { kind: "list" }, filter: "all" }, "root");
  }, [onOpen]);

  const crossAssistantBack = useCallback(() => {
    if (parentView && parentView.kind !== "list") onBack();
    else returnToCurrentList();
  }, [parentView, onBack, returnToCurrentList]);

  useLayoutEffect(() => {
    if (compactList && detailScrollRef.current) {
      detailScrollRef.current.scrollTop = 0;
    }
  }, [compactList, view.kind, viewKey]);

  const canEscapeDetail = compactList || (!headerBack && showDetail && isCrossAssistant);
  const escapeDetail = compactList ? closeDetail : crossAssistantBack;

  // Allow closing desktop split-pane detail or returning from a cross-assistant deep link with Escape
  // when no modal dialog or editable field owns focus.
  useEffect(() => {
    if (!canEscapeDetail) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.isComposing) return;
      if (event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
      if (document.querySelector('[role="dialog"], [role="alertdialog"], dialog[open]')) return;
      const active = document.activeElement;
      if (active instanceof HTMLElement) {
        const tag = active.tagName;
        if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || active.isContentEditable) return;
        if (active.closest('[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"], [contenteditable="true"]')) return;
      }
      event.preventDefault();
      escapeDetail();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [canEscapeDetail, escapeDetail]);

  // Full-width subviews (Market catalog, Market item, Manage markets, Extension UI page, Sent records).
  if (view.kind === "catalog") {
    return (
      <Suspense fallback={<Loading />}>
        <MarketCatalog
          manager={owner}
          backLabel={t("settings-integrations.back")}
          onBack={headerBack ? undefined : onBack}
          onOpen={(it) => go({ kind: "item", market: it.market, id: it.id })}
          onManageMarkets={() => go({ kind: "markets" })}
        />
      </Suspense>
    );
  }
  if (view.kind === "item") {
    return (
      <Suspense fallback={<Loading />}>
        <MarketItem
          key={`${view.market}/${view.id}`}
          market={view.market}
          id={view.id}
          manager={owner}
          onBack={headerBack ? undefined : onBack}
          onOpenSettings={(id) => {
            if (parentView?.kind === "extension" && parentView.id === id) onBack();
            else go({ kind: "extension", id });
          }}
          onInstalled={(id) => {
            if (parentView?.kind === "extension" && parentView.id === id) onBack();
            else go({ kind: "extension", id }, "replace");
          }}
        />
      </Suspense>
    );
  }
  if (view.kind === "markets") {
    return (
      <Suspense fallback={<Loading />}>
        <Markets manager={owner} onBack={headerBack ? undefined : onBack} />
      </Suspense>
    );
  }
  if (view.kind === "page") {
    return (
      <IntegrationExtensionPage
        key={`${view.id}/${view.ui}`}
        id={view.id}
        ui={view.ui}
        manager={managerId}
        onBack={headerBack ? undefined : onBack}
        onWide={onPageWide}
      />
    );
  }
  if (view.kind === "sent") {
    const sentBackLabel = parentView?.kind === "data-flow"
      ? parentView.tab === "rules"
        ? t("subscriptions.flow_tab_rules")
        : t("settings-integrations.view_sources")
      : t("settings-integrations.back");
    return (
      <>
        {!headerBack && (
          <Button tone="quiet" icon="chevronLeft" onClick={onBack} className="-ml-2 mb-3">
            {sentBackLabel}
          </Button>
        )}
        <h2 id="sent" className="mb-2 px-1 text-card-title font-semibold text-ink">{t("settings-sent.entry_label")}</h2>
        <SentSettings manager={named} />
      </>
    );
  }

  const renderRow = (item: IntegrationItem) => {
    const selected = data.selected(item);
    const alertTone = effectiveAlertTone(item);
    const dotTone: IntegrationTone = alertTone === "red"
      ? "red"
      : item.tone === "red"
        ? "red"
        : alertTone === "orange" || item.tone === "orange"
          ? "orange"
          : item.tone;
    const rowSubtitle = item.subtitle || item.subscriptionAlert?.detailText;
    const attentionGroup = classifyIntegrationAttention(item);
    const status = (
      <span
        className={cx(
          "flex items-center gap-1.5 whitespace-nowrap",
          stackedRow ? "min-w-0 text-submeta" : "shrink-0 text-label",
          alertTone === "red" ? "text-red" : alertTone === "orange" ? "text-orange" : "text-ink-2",
        )}
      >
        <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", DOT_CLASS[dotTone])} />
        <span className={cx(stackedRow && "truncate")}>{item.statusText}</span>
      </span>
    );
    return (
      <button
        key={item.key}
        type="button"
        data-integration-row={item.key}
        data-integration-kind={item.kind}
        data-integration-source={item.origin ?? item.extension?.source}
        data-integration-id={item.id}
        data-integration-capabilities={item.capabilities.join(",")}
        data-integration-group-key={attentionGroup}
        data-integration-sub-alert={item.subscriptionAlert?.state}
        data-integration-stacked={stackedRow ? "" : undefined}
        aria-current={selected || undefined}
        onClick={() => go(item.view, compactList ? "replace" : "push")}
        className={cx(
          "relative flex w-full items-center gap-3 px-4 py-2.5 text-left transition-colors",
          selected ? "bg-hover ring-1 ring-inset ring-line-strong" : "hover:bg-hover",
        )}
      >
        {selected && (
          <span
            aria-hidden
            data-integration-selected-indicator
            className="absolute inset-y-0 left-0 w-[3px] rounded-r-full bg-accent"
          />
        )}
        <ItemMark item={item} />
        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1">
            <span className="max-w-full truncate text-meta font-medium text-ink">{item.name}</span>
            {!stackedRow && item.subscriptionAlert && item.kind !== "source" && (
              <SubscriptionAlertBadge alert={item.subscriptionAlert} />
            )}
          </div>
          {stackedRow && (
            <div data-integration-row-status className="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1">
              {status}
              {item.subscriptionAlert && item.kind !== "source" && (
                <SubscriptionAlertBadge alert={item.subscriptionAlert} compact />
              )}
            </div>
          )}
          {rowSubtitle && (!compactList || alertTone) && (
            <div
              className={cx(
                "mt-0.5 truncate text-submeta",
                alertTone === "red" ? "text-red" : alertTone === "orange" ? "text-orange" : "text-ink-3",
              )}
            >
              {rowSubtitle}
            </div>
          )}
        </div>
        {!stackedRow && status}
        <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
      </button>
    );
  };

  const targetAssistantName = named ? managerOf(roster, named)?.name ?? named : "";
  const currentAssistantName = managerOf(roster, current)?.name ?? "";
  const returnToCurrentLabel = currentAssistantName
    ? t("settings-integrations.back_to_assistant", { name: currentAssistantName })
    : t("settings-integrations.back");
  const crossAssistantReturnLabel = parentView && parentView.kind !== "list"
    ? (parentView.kind === "data-flow" ? t("subscriptions.view_graph") : t("settings-extensionview.back"))
    : returnToCurrentLabel;
  const switchDetailAssistant = managerId !== current
    ? () => chooseManager(otherManager(managerId) ?? null)
    : undefined;

  const crossAssistantNav = isCrossAssistant ? (
    <div className="mb-3" data-integrations-cross-assistant-nav>
      {!headerBack && (
        <div className="mb-2 flex items-center">
          <Button
            tone="quiet"
            icon="chevronLeft"
            testId="integrations-cross-assistant-back"
            onClick={crossAssistantBack}
            className="touch-hit -ml-2 whitespace-nowrap"
          >
            {crossAssistantReturnLabel}
          </Button>
        </div>
      )}
      <CrossAssistantBanner
        manager={managerId}
        ownerName={targetAssistantName}
        onSwitchAssistant={switchDetailAssistant}
        switchTestId="integrations-switch-assistant"
      />
    </div>
  ) : null;

  const viewSwitch = hasInboxSources ? (
    <div className="shrink-0" data-integrations-view-switch>
      <Segmented
        label={t("settings-integrations.view_label")}
        value={isSourcesView ? "sources" : "list"}
        compact
        options={[
          { v: "list", label: t("settings-integrations.view_list") },
          { v: "sources", label: t("settings-integrations.view_sources") },
        ]}
        onChange={(v) => {
          if (v === "sources") go({ kind: "data-flow" });
          else if (parentView?.kind === "list") onBack();
          else go({ kind: "list" }, "root");
        }}
      />
    </div>
  ) : null;

  const compactMarket = headerBack;
  const marketButton = markets ? (
    <Button
      tone="secondary"
      size={compactMarket ? "sm" : undefined}
      icon="search"
      title={compactMarket ? t("settings-integrations.browse_market_action") : undefined}
      testId="integrations-market-entry"
      onClick={() => go({ kind: "catalog" })}
      className={cx("shrink-0 whitespace-nowrap", compactMarket && "px-2")}
    >
      {t(compactMarket ? "settings-integrations.browse_market_compact" : "settings-integrations.browse_market_action")}
    </Button>
  ) : null;

  const showTopBarSwitch = Boolean(viewSwitch && !isCrossAssistant);
  const showMarketButton = Boolean(marketButton && !isCrossAssistant);
  const topBarTitle = isSourcesView && isCrossAssistant
    ? t("settings-integrations.view_sources")
    : t("settings-integrations.list_title");
  const topBar = (
    <div data-integrations-topbar className="mb-3 flex flex-wrap items-center gap-2">
      {!headerBack && (
        <h1 className="truncate text-card-title font-semibold text-ink">{topBarTitle}</h1>
      )}
      {showTopBarSwitch && viewSwitch}
      <span className="flex-1" />
      {showMarketButton && marketButton}
      <IconButton
        icon="retry"
        label={t("settings-integrations.refresh")}
        onClick={() => isSourcesView ? setSourcesReload((n) => n + 1) : data.refresh()}
        disabled={!isSourcesView && loading}
      />
    </div>
  );

  // Full-width Data Flow view:
  // natural single-scroll container so SourcesGraph can use the full wide canvas, with the forwarding setting.
  if (isSourcesView) {
    return (
      <div data-integrations-sources-view>
        {crossAssistantNav}
        {topBar}
        <SourcesFlowPane
          manager={managerId}
          reloadKey={sourcesReload}
          tab={view.tab}
          onTabChange={(tab) => go({ kind: "data-flow", tab }, "replace")}
          onOpenSource={(state) => go({ kind: "source", state })}
          onOpenSent={() => go({ kind: "sent" })}
        />
      </div>
    );
  }

  const filterChips: { id: IntegrationListFilter; labelKey: string; count?: number; dot?: "red" | "orange" }[] = [
    { id: "all", labelKey: "settings-integrations.filter_all", count: counts?.all },
    ...(attentionCount > 0 || activeFilter === "attention"
      ? [{
          id: "attention" as const,
          labelKey: "settings-integrations.filter_attention",
          count: attentionCount,
          dot: (hasRedAttention ? "red" : "orange") as "red" | "orange",
        }]
      : []),
    ...FILTER_CHIPS.slice(1).map((chip) => ({
      id: chip.id,
      labelKey: chip.labelKey,
      count: counts?.[chip.id],
    })),
  ];

  const filterBar = (
    <div
      role="group"
      aria-label={t("settings-integrations.filter_label")}
      data-integrations-filters
      className="flex flex-wrap items-center gap-1.5"
    >
      {filterChips.map((chip) => {
        const active = activeFilter === chip.id;
        return (
          <button
            key={chip.id}
            type="button"
            data-integration-filter={chip.id}
            aria-pressed={active}
            onClick={() => setFilter(chip.id)}
            className={cx(
              "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-full px-3 text-label whitespace-nowrap transition-colors",
              active
                ? "bg-ink font-medium text-surface"
                : "bg-surface text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
            )}
          >
            {chip.dot && (
              <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", DOT_CLASS[chip.dot])} />
            )}
            <span>{t(chip.labelKey)}</span>
            {loaded && chip.count !== undefined && <span className={cx("tabular-nums", active ? "opacity-80" : "text-ink-3")}>{chip.count}</span>}
          </button>
        );
      })}
    </div>
  );

  const controlsBar = (
    <div data-integrations-controls className="flex flex-wrap items-center justify-between gap-2">
      {filterBar}
      <div data-integrations-view-prefs className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          role="switch"
          aria-checked={hideUnconfigured}
          data-integrations-hide-unconfigured
          onClick={() => setHideUnconfigured(!hideUnconfigured)}
          className={cx(
            "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-full px-2.5 text-label whitespace-nowrap transition-colors",
            hideUnconfigured
              ? "bg-accent-tint font-medium text-accent-ink ring-1 ring-inset ring-accent/40"
              : "bg-surface text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
          )}
        >
          <Icon name={hideUnconfigured ? "eyeOff" : "eye"} size={13} className="shrink-0" />
          <span>{t("settings-integrations.hide_unconfigured")}</span>
        </button>
        <div
          role="radiogroup"
          aria-label={t("settings-integrations.layout_label")}
          data-integrations-layout-switch
          className="inline-flex h-7 shrink-0 items-center rounded-full bg-inset p-0.5 shadow-hairline"
        >
          {(
            [
              { id: "flat", icon: "list", labelKey: "settings-integrations.layout_flat" },
              { id: "grouped", icon: "layers", labelKey: "settings-integrations.layout_grouped" },
            ] as const
          ).map((option) => {
            const active = listLayout === option.id;
            return (
              <button
                key={option.id}
                type="button"
                role="radio"
                aria-checked={active}
                data-integration-layout={option.id}
                onClick={() => setListLayout(option.id)}
                className={cx(
                  "inline-flex h-6 shrink-0 items-center gap-1 rounded-full px-2.5 text-label whitespace-nowrap transition-colors",
                  active
                    ? "bg-surface font-medium text-ink shadow-hairline"
                    : "text-ink-3 hover:text-ink-2",
                )}
              >
                <Icon name={option.icon} size={12} className="shrink-0" />
                <span>{t(option.labelKey)}</span>
              </button>
            );
          })}
        </div>
      </div>
    </div>
  );

  const { errors: loadErrors, error: catalogError, errorRaw: catalogErrorRaw, refresh: retryCatalog } = data;
  const hiddenByToggle = hideUnconfigured && unconfiguredHiddenCount > 0;
  const attentionRows = listLayout === "grouped" ? capabilityGrouped.attention : flatOrdered.attention;
  const flatOtherLabelKey =
    activeFilter === "channels" || activeFilter === "data" || activeFilter === "tools"
      ? CAPABILITY_LABEL_KEY[activeFilter]
      : "settings-integrations.group_other";

  const listBody = (
    <>
      {catalogError && (
        !loaded && items.length === 0 ? (
          <Group anchor="integrations">
            <div className="px-2 py-1">
              {/* the page's own reason ("This assistant is temporarily unavailable.") is plain words, said in the red line;
                  the hub's or the network's text is folded under Original (DESIGN_SYSTEM.md 3.10.1, #24539) */}
              {catalogErrorRaw
                ? <ListError text={t("settings-integrations.projection_load_failed")} original={catalogError} onRetry={retryCatalog} />
                : <ListError text={t("settings-integrations.projection_load_error", { error: catalogError })} onRetry={retryCatalog} />}
            </div>
          </Group>
        ) : (
          <IntegrationReadProblem text={t("settings-integrations.projection_load_error", { error: catalogError })} retry={retryCatalog} />
        )
      )}
      {loadErrors.length > 0 && (
        <div className="mb-4">
          <IntegrationReadProblem text={t("settings-integrations.list_partial_error", { error: loadErrors.join(" · ") })} retry={retryCatalog} busy={loading} />
        </div>
      )}

      {!loaded && !catalogError && filtered.length === 0 && (
        <Group anchor="integrations">
          <div className="px-4 py-3">
            <Loading />
          </div>
        </Group>
      )}

      {data.canShowEmpty && filtered.length === 0 && !catalogError && (
        <Group anchor="integrations">
          {offline && items.length === 0 ? (
            <OfflineState offline={offline} ring="ring-surface" className="py-8" />
          ) : (
            <div data-integrations-empty>
              <Empty
                icon={hiddenByToggle ? "eyeOff" : "plug"}
                title={t(
                  hiddenByToggle
                    ? "settings-integrations.empty_hidden_title"
                    : activeFilter === "all"
                      ? "settings-integrations.empty_all_title"
                      : "settings-integrations.empty_filtered_title",
                )}
                detail={t(
                  hiddenByToggle
                    ? "settings-integrations.empty_hidden_detail"
                    : activeFilter === "all"
                      ? "settings-integrations.empty_all_detail"
                      : "settings-integrations.empty_filtered_detail",
                )}
                action={
                  hiddenByToggle || activeFilter !== "all" || (!hiddenByToggle && markets) ? (
                    <div className="flex flex-wrap items-center justify-center gap-2">
                      {hiddenByToggle && (
                        <Button tone="secondary" onClick={() => setHideUnconfigured(false)}>
                          {t("settings-integrations.show_unconfigured")}
                        </Button>
                      )}
                      {activeFilter !== "all" && (
                        <Button tone={hiddenByToggle ? "quiet" : "secondary"} onClick={() => setFilter("all")}>
                          {t("settings-integrations.show_all")}
                        </Button>
                      )}
                      {!hiddenByToggle && markets && (
                        <Button tone="accent" icon="search" onClick={() => go({ kind: "catalog" })}>
                          {t("settings-integrations.browse_market_action")}
                        </Button>
                      )}
                    </div>
                  ) : undefined
                }
              />
            </div>
          )}
        </Group>
      )}

      {attentionRows.length > 0 && (
        <div data-integration-group="attention">
          <Group
            anchor="integrations"
            title={
              <span className="flex items-center gap-1.5">
                <span
                  aria-hidden
                  className={cx(
                    "size-1.5 shrink-0 rounded-full",
                    attentionRows.some((it) => effectiveAlertTone(it) === "red") ? "bg-red" : "bg-orange",
                  )}
                />
                <span
                  className={cx(
                    "font-semibold",
                    attentionRows.some((it) => effectiveAlertTone(it) === "red") ? "text-red" : "text-orange",
                  )}
                >
                  {t("settings-integrations.group_attention")}
                </span>
                <span className="font-normal text-ink-3">{t("settings-integrations.count", { count: attentionRows.length })}</span>
              </span>
            }
          >
            {attentionRows.map((item) => renderRow(item))}
          </Group>
        </div>
      )}

      {listLayout === "flat" && flatOrdered.items.length > 0 && (
        <div data-integration-group="flat">
          <Group
            anchor={attentionRows.length === 0 ? "integrations" : "flat-items"}
            title={
              attentionRows.length > 0 ? (
                <span className="flex items-center gap-2">
                  {t(flatOtherLabelKey)}
                  <span className="font-normal">{t("settings-integrations.count", { count: flatOrdered.items.length })}</span>
                </span>
              ) : undefined
            }
          >
            {flatOrdered.items.map((item) => renderRow(item))}
          </Group>
        </div>
      )}

      {listLayout === "grouped" && capabilityGrouped.groups.map((section, idx) => (
        <div key={section.capability} data-integration-group={section.capability}>
          <Group
            anchor={attentionRows.length === 0 && idx === 0 ? "integrations" : section.capability}
            title={
              <span className="flex items-center gap-2">
                {t(CAPABILITY_LABEL_KEY[section.capability])}
                <span className="font-normal">{t("settings-integrations.count", { count: section.items.length })}</span>
              </span>
            }
          >
            {section.items.map((item) => renderRow(item))}
          </Group>
        </div>
      ))}

      {!hasInboxSources && (
        <Group anchor="sent">
          <Row icon="send" label={t("settings-sent.entry_label")} hint={t("settings-sent.hint")} onClick={() => go({ kind: "sent" })} />
        </Group>
      )}
    </>
  );

  const detailBackAction = isCrossAssistant ? crossAssistantBack : onBack;
  const detailBack = !headerBack && (!compactList || parentView?.kind !== "list") ? detailBackAction : undefined;
  const detailBackLabel = isCrossAssistant ? crossAssistantReturnLabel : undefined;
  const pushSourceBackLabel = isCrossAssistant
    ? crossAssistantReturnLabel
    : parentView?.kind === "data-flow" ? t("subscriptions.view_graph")
    : parentView && parentView.kind !== "list" ? t("settings-extensionview.back")
    : t("settings-integrations.back");

  const { error: detailError, refresh: detailRetry, source, target, model } = data.detail;
  const detailProblem = detailError && (
    <IntegrationReadProblem text={t("settings-integrations.projection_detail_error", { error: detailError })} retry={detailRetry} />
  );
  const pendingBack = detailBack ?? (detailError && !headerBack ? detailBackAction : undefined);

  const detailOwner = managerId;

  const openSourceDataFlow = !compactList && hasInboxSources && parentView?.kind !== "data-flow"
    ? () => go({ kind: "data-flow" })
    : undefined;
  const detailClose = compactList ? closeDetail : undefined;

  const detailPane = showDetail && !data.detail.ready ? (
    <>
      {(pendingBack || detailClose) && (
        <div data-integration-detail-bar className="mb-3 flex flex-wrap items-center gap-2">
          {pendingBack && (
            <Button tone="quiet" icon="chevronLeft" onClick={pendingBack} className="touch-hit -ml-2 whitespace-nowrap">
              {detailBackLabel ?? t("settings-integrations.back")}
            </Button>
          )}
          <span className="flex-1" />
          {detailClose && (
            <span data-integration-detail-close className="inline-flex">
              <IconButton icon="x" label={t("settings-integrations.close_detail")} onClick={detailClose} />
            </span>
          )}
        </div>
      )}
      {isCrossAssistant && (
        <CrossAssistantBanner
          manager={detailOwner}
          ownerName={targetAssistantName}
          onSwitchAssistant={switchDetailAssistant}
        />
      )}
      {detailProblem || <Loading />}
    </>
  ) : source ? (
    <>
      {detailProblem}
      <PushSourceDetailPane
        state={source.state}
        item={source.item}
        manager={detailOwner}
        onBack={detailBack}
        backLabel={pushSourceBackLabel}
        onClose={detailClose}
        onSwitchAssistant={switchDetailAssistant}
        onOpenDataFlow={openSourceDataFlow}
        reloadKey={sourcesReload}
        onReload={() => {
          detailRetry();
          setSourcesReload((n) => n + 1);
        }}
        model={source.model}
        resourceKey={source.key}
        editable={source.editable}
      />
    </>
  ) : showDetail && target && model ? (
    <Suspense fallback={<Loading />}>
      {detailProblem}
      <IntegrationDetail
        target={target}
        model={model}
        prefill={prefill}
        onBack={detailBack}
        onClose={detailClose}
        onUnavailableBack={headerBack ? undefined : detailBackAction}
        onSwitchAssistant={switchDetailAssistant}
        onUninstalled={detailBackAction}
        onPage={(id, ui) => go({ kind: "page", id, ui })}
        onUpgrade={(market, id) => go({ kind: "item", market, id })}
        onSettings={onSettings && ((url) => onSettings(url, detailOwner))}
        onOpenConnector={(id) => go({ kind: "connector", id })}
        onOpenBuiltin={(id) => go({ kind: "builtin", id })}
        hasFeishuBot={data.hasFeishuBot}
        onOpenChannel={(id) => go({ kind: "channel", id })}
        onOpenSources={(state) => go(state ? { kind: "source", state } : { kind: "data-flow" })}
      />
    </Suspense>
  ) : null;

  if (detailPane) {
    return (
      <div
        className={compactList ? "flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden" : undefined}
        data-integrations-split={compactList ? "" : undefined}
        data-integrations-cross-assistant-detail={isCrossAssistant ? detailOwner : undefined}
      >
        {compactList && (
          <div
            data-integrations-toolbar
            className="shrink-0 border-b border-line px-5 pt-4 pb-3 sm:px-6"
          >
            {topBar}
            {controlsBar}
          </div>
        )}
        <div className={compactList ? "flex min-h-0 min-w-0 flex-1 overflow-hidden" : undefined}>
          {compactList && (
            <div
              data-integrations-list
              className="flex h-full min-h-0 w-[300px] shrink-0 flex-col border-r border-line"
            >
              <div
                ref={listScrollRef}
                data-integrations-list-scroll
                className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-3 pt-3 pb-8"
              >
                {listBody}
              </div>
            </div>
          )}
          <div
            ref={detailScrollRef}
            data-integrations-detail-scroll={compactList ? "" : undefined}
            className={compactList ? "min-h-0 min-w-0 flex-1 overflow-y-auto overscroll-contain" : undefined}
          >
            <div className={compactList ? "mx-auto max-w-[820px] px-6 pt-4 pb-12 sm:px-8" : isCrossAssistant ? "mx-auto max-w-[820px]" : undefined}>
              <IntegrationDetailCloseProvider onClose={detailClose} backLabel={detailBackLabel}>
                {detailPane}
              </IntegrationDetailCloseProvider>
            </div>
          </div>
        </div>
      </div>
    );
  }

  return (
    <div data-integrations-list>
      {crossAssistantNav}
      <div id="integrations" data-integrations-toolbar className="mb-4">
        {topBar}
        {controlsBar}
      </div>
      {listBody}
    </div>
  );
}

export default Integrations;
