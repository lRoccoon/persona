// Dedicated integrations_v2 Data Flow view (#18077 Phase 3 PR 3).
// Replaces the legacy stacked Segmented controls (Integrations | Data flow + List | Relationships)
// with lightweight underline secondary tabs:
//   1. Flow overview (default when graph is available): legend + quick filters + semantic-token SourcesGraph
//   2. Rules & connected work (with live active-work badge): global PR/Issue forwarding, PolicySummaryRow per channel,
//      ConnectedWorkGroup (Phase 2B done_only + completed/cancelled), and Audit & records ("Records sent as you")
//   3. All subscription sources: embedded declarative SourcesUI list without inner Segmented
import { Suspense, useCallback, useEffect, useId, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { hubServes, moduleFeature } from "../../../core/module-host";
import type { MailAccount } from "../../../lib/agent-settings";
import { useMailboxEnabled } from "../../../lib/mail";
import { lazyPage } from "../../../lib/lazy-page";
import { useShownManager } from "../../../lib/manager-choice";
import { managerOf } from "../../../lib/managers";
import { ownedAssistant, type ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { useLarkOn, useStore } from "../../../lib/store";
import { useInboxSourcesGraphShown, useSubscriptionsShown } from "../../../lib/subscriptions";
import {
  isExternalSourcesUnsupported,
  normalizeExternalBindingSummary,
  type ExternalPolicy,
  type ExternalRef,
} from "../../../features/external-sources/api";
import type { ChannelChoice } from "../../../features/external-sources/ChannelDefaultsDialog";
import { ConnectedWorkGroup, useExternalBindingSummary } from "../../../features/external-sources/ConnectedWorkGroup";
import { channelInput, refKey } from "../../../features/external-sources/draft";
import { PolicySummaryGroup } from "../../../features/external-sources/PolicySummaryRow";
import { externalRefLabel, providerLabel } from "../../../features/external-sources/ReferenceFields";
import { Loading } from "../../../ui/atoms";
import { Icon, type IconName } from "../../../ui/icons";
import { tabElementId as sharedTabId, tabPanelElementId, Tabs } from "../../../ui/Tabs";
import { usePersona } from "../../assistant/Persona";
import { LazySourcesUI } from "../../subscriptions/lazy-sources";
import { askAssistant } from "../ExtensionView";
import { InboxForwardSetting } from "../InboxForwardSetting";
import { OwnerMark } from "../OwnerMark";
import { Group, Row } from "../SettingsParts";
import type { DataFlowTab } from "../../../lib/settings-href";
import { SectionHeading } from "./primitives";
import { useScopedAssistant } from "./useScopedAssistant";

const SourcesGraphView = lazyPage(() => import("../../subscriptions/SourcesGraph").then((m) => m.SourcesGraphView));

export type FlowTabId = DataFlowTab;

export interface FlowChannelEntry {
  ref: ExternalRef;
  label?: string;
  icon?: IconName;
}

export interface IntegrationsFlowProps {
  manager: string;
  reloadKey: number;
  onOpenSource?: (state: string) => void;
  onOpenSent?: () => void;
  /** Optional known channels passed from the parent Integrations catalog. */
  channels?: readonly FlowChannelEntry[];
  /** Controlled secondary tab backed by the Settings URL route. */
  tab?: FlowTabId;
  /** Called whenever the user switches Data Flow sub-pages so the URL route stays in sync. */
  onTabChange?: (tab: FlowTabId) => void;
  /** Optional initial secondary tab (defaults to `"overview"` when graph is supported, else `"rules"`). */
  initialTab?: FlowTabId;
}

function providerIcon(provider: string): IconName {
  switch (provider) {
    case "mail":
      return "mail";
    case "lark":
      return "chat";
    case "subscription":
      return "bell";
    default:
      return "link";
  }
}

export function IntegrationsFlow(props: IntegrationsFlowProps) {
  const owner = props.manager;
  const { client, roster } = useScopedAssistant(ownedAssistant(owner), "subscriptions", "data-flow");
  const shown = useShownManager();
  const personaName = usePersona().name;
  const assistantName = managerOf(roster, owner)?.name || (shown === owner ? personaName : "");
  return (
    <ScopedIntegrationsFlow
      key={client.key}
      {...props}
      client={client}
      assistantName={assistantName}
    />
  );
}

function ScopedIntegrationsFlow({
  manager,
  reloadKey,
  onOpenSource,
  onOpenSent,
  channels: providedChannels,
  tab: controlledTab,
  onTabChange,
  initialTab,
  client,
  assistantName,
}: IntegrationsFlowProps & { client: ScopedAssistantClient; assistantName: string }) {
  const hasGraph = useInboxSourcesGraphShown();
  const hasConnectors = useStore((s) => s.features.includes("connectors"));
  const hasLark = useLarkOn();
  const larkModule = useStore((s) => hubServes(moduleFeature("lark"), s));
  const hasMail = useMailboxEnabled();
  const hasSubscriptions = useSubscriptionsShown();

  const tabs = useMemo<{ id: FlowTabId; label: string }[]>(() => [
    ...(hasGraph ? [{ id: "overview" as const, label: t("subscriptions.flow_tab_overview") }] : []),
    { id: "rules" as const, label: t("subscriptions.flow_tab_rules") },
    { id: "sources" as const, label: t("subscriptions.flow_tab_sources") },
  ], [hasGraph]);

  const fallbackTab: FlowTabId = initialTab && tabs.some((tab) => tab.id === initialTab)
    ? initialTab
    : hasGraph
      ? "overview"
      : "rules";
  const [activeTab, setActiveTab] = useState<FlowTabId>(controlledTab ?? fallbackTab);
  const requestedTab = controlledTab ?? activeTab;
  const resolvedTab: FlowTabId = tabs.some((tab) => tab.id === requestedTab) ? requestedTab : fallbackTab;
  const selectTab = useCallback((next: FlowTabId) => {
    setActiveTab(next);
    setDrilledSource(null);
    onTabChange?.(next);
  }, [onTabChange]);
  const [drilledSource, setDrilledSource] = useState<string | null>(null);
  const [policyRevision, setPolicyRevision] = useState(0);
  const [mailAccounts, setMailAccounts] = useState<MailAccount[]>([]);

  const tabIdBase = useId();

  // Single summary request powers both the Tab 2 active count badge and the Connected work card.
  const summary = useExternalBindingSummary(client.managerId, undefined, undefined, reloadKey);
  const externalUnsupported = isExternalSourcesUnsupported(summary.error);
  const normalizedSummary = useMemo(() => normalizeExternalBindingSummary(summary.data), [summary.data]);
  const activeCount = summary.data && !externalUnsupported ? normalizedSummary.totalCount : 0;

  // Read connected mail accounts when mail is enabled and parent did not already supply mail channel entries.
  const hasProvidedMail = useMemo(
    () => (providedChannels ?? []).some((entry) => entry.ref.provider === "mail"),
    [providedChannels],
  );
  useEffect(() => {
    if (!hasMail || hasProvidedMail) {
      setMailAccounts([]);
      return;
    }
    let alive = true;
    void client.request<{ accounts?: MailAccount[] }>("/mail/accounts").then(
      (res) => { if (alive) setMailAccounts(res.accounts ?? []); },
      () => { if (alive) setMailAccounts([]); },
    );
    return () => { alive = false; };
  }, [client, hasMail, hasProvidedMail, reloadKey]);

  const policyChannels = useMemo<FlowChannelEntry[]>(() => {
    const entries = new Map<string, FlowChannelEntry>();
    const add = (ref: ExternalRef | null, label?: string, icon?: IconName) => {
      if (!ref) return;
      const key = refKey(ref);
      if (!entries.has(key)) {
        entries.set(key, {
          ref,
          label: label || (ref.channel ? externalRefLabel(ref) : providerLabel(ref.provider)),
          icon: icon ?? providerIcon(ref.provider),
        });
      }
    };

    for (const entry of providedChannels ?? []) add(entry.ref, entry.label, entry.icon);
    if (hasConnectors) add(channelInput("github", ""), providerLabel("github"), "link");
    if (hasLark || larkModule) add(channelInput("lark", ""), providerLabel("lark"), "chat");
    for (const acct of mailAccounts) {
      const ref = channelInput("mail", acct.id);
      const acctName = acct.email || acct.name || acct.id;
      add(ref, `${providerLabel("mail")} · ${acctName}`, "mail");
    }
    if (hasSubscriptions) add(channelInput("subscription", ""), providerLabel("subscription"), "bell");
    for (const binding of normalizedSummary.bindings) {
      const ref = channelInput(binding.external_ref.provider, binding.external_ref.channel ?? "");
      add(ref);
    }
    if (entries.size === 0) {
      add(channelInput("github", ""), providerLabel("github"), "link");
      add(channelInput("lark", ""), providerLabel("lark"), "chat");
    }
    return [...entries.values()];
  }, [providedChannels, hasConnectors, hasLark, larkModule, mailAccounts, hasSubscriptions, normalizedSummary.bindings]);

  const dialogChoices = useMemo<ChannelChoice[]>(
    () => policyChannels.map((entry) => ({ ref: entry.ref, label: entry.label ?? externalRefLabel(entry.ref) })),
    [policyChannels],
  );

  const handlePolicySaved = useCallback((_savedRef: ExternalRef, _savedPolicy: ExternalPolicy) => {
    setPolicyRevision((n) => n + 1);
  }, []);

  const handleAsk = useCallback(
    (text: string) => askAssistant(text, client.managerId),
    [client.managerId],
  );

  const handleOpenSource = useCallback(
    (state: string) => {
      if (onOpenSource) onOpenSource(state);
      else setDrilledSource(state);
    },
    [onOpenSource],
  );

  const tabElementId = (id: FlowTabId) => sharedTabId(tabIdBase, id);
  const panelElementId = (id: FlowTabId) => tabPanelElementId(tabIdBase, id);

  return (
    <div data-integrations-flow>
      {manager && (
        <div className="mb-3 flex items-center gap-2">
          <OwnerMark manager={manager} />
        </div>
      )}

      <Tabs
        idBase={tabIdBase}
        label={t("subscriptions.flow_tabs")}
        data-flow-tabs
        className="mb-5"
        value={resolvedTab}
        onChange={selectTab}
        items={tabs.map((tab) => ({ ...tab, count: tab.id === "rules" ? activeCount : undefined }))}
      />

      {resolvedTab === "overview" && hasGraph && (
        <div
          id={panelElementId("overview")}
          role="tabpanel"
          aria-labelledby={tabElementId("overview")}
          data-flow-panel="overview"
        >
          {drilledSource ? (
            <div>
              <button
                type="button"
                onClick={() => setDrilledSource(null)}
                className="mb-3 inline-flex h-8 items-center gap-1 rounded-control px-1.5 text-meta font-medium text-accent whitespace-nowrap hover:bg-hover"
              >
                <Icon name="chevronLeft" size={13} stroke={2.2} />
                {t("subscriptions.flow_tab_overview")}
              </button>
              <Suspense fallback={<Loading />}>
                <LazySourcesUI
                  key={`${client.managerId}:${drilledSource}:${reloadKey}`}
                  title={t("subscriptions.title_sources")}
                  state={drilledSource}
                  manager={client.managerId}
                  listOnly
                />
              </Suspense>
            </div>
          ) : (
            <Suspense fallback={<Loading />}>
              <SourcesGraphView
                key={`${client.managerId}:${reloadKey}`}
                v2
                assistant={assistantName}
                client={client}
                onOpen={handleOpenSource}
                onAsk={handleAsk}
              />
            </Suspense>
          )}
        </div>
      )}

      {resolvedTab === "rules" && (
        <div
          id={panelElementId("rules")}
          role="tabpanel"
          aria-labelledby={tabElementId("rules")}
          data-flow-panel="rules"
        >
          <section data-flow-section="rules">
            <SectionHeading title={t("external-sources.rules_section")} />
            <InboxForwardSetting manager={client.managerId} noTopMargin />
            {!externalUnsupported && (
              <PolicySummaryGroup
                manager={client.managerId}
                anchor="channel-defaults"
                title={t("external-sources.channel_defaults")}
                footer={t("external-sources.channel_hint")}
                items={policyChannels.map((entry) => ({
                  externalRef: entry.ref,
                  label: entry.label,
                  icon: entry.icon,
                }))}
                channels={dialogChoices}
                reloadKey={reloadKey + policyRevision}
                batch
                onSaved={handlePolicySaved}
              />
            )}
          </section>

          {!externalUnsupported && (
            <section data-flow-section="connected-work" data-external-source-settings>
              <ConnectedWorkGroup
                manager={client.managerId}
                summary={summary}
                separateFinishedSection
              />
            </section>
          )}

          {onOpenSent && (
            <section data-flow-section="audit" className="mt-6">
              <SectionHeading title={t("external-sources.audit_section")} />
              <Group anchor="sent">
                <Row
                  anchor="flow-sent-entry"
                  icon="send"
                  label={t("settings-sent.entry_label")}
                  hint={t("settings-sent.hint")}
                  wrapHint
                  onClick={onOpenSent}
                />
              </Group>
            </section>
          )}
        </div>
      )}

      {resolvedTab === "sources" && (
        <div
          id={panelElementId("sources")}
          role="tabpanel"
          aria-labelledby={tabElementId("sources")}
          data-flow-panel="sources"
        >
          <Suspense fallback={<Loading />}>
            <LazySourcesUI
              key={`${client.managerId}:sources:${reloadKey}`}
              title={t("subscriptions.title_sources")}
              manager={client.managerId}
              listOnly
            />
          </Suspense>
        </div>
      )}
    </div>
  );
}
