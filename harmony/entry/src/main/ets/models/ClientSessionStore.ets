import { requestHome } from '../core/RequestSource';
import type { HarmonyManagerCapabilitiesEntry } from '../core/IntegrationsV2';
import { extractHarmonyManagerCapabilitiesEntry, supportsHarmonyCapabilitiesCatalog } from '../core/IntegrationsV2';
import {
  TURN_CHANGES_SETTINGS_PATH,
  buildTurnChangesSettingsPayload,
  canShowTurnChangesCard,
  isTurnChangesUnsupportedStatus,
  parseTurnChangesSettings
} from '../core/TurnChanges';
import {
  BOTMUX_DISPLAY_MODE_KEY,
  normalizeBotmuxDisplayMode,
  parseAgentsDisplaySettings
} from '../core/BotmuxSettings';
import {
  conversationPinsOrthogonal,
  conversationPinsSupported,
  pinnedConversationIds,
  readConversationPins,
  removeConversationFromSidebarConfig,
  serializeConversationPins,
  syncSidebarConfigGroups
} from '../core/ConversationPins';
import {
  CONVERSATION_ORDER_UNSUPPORTED,
  ConversationOrderCoordinator,
  afterConversationMove,
  afterConversationStep,
  moveConversationIndices,
  parseConversationOrder,
  sortByConversationOrder
} from '../core/ConversationOrder';
import { machineSessionCacheKey, managerHeaderMap } from './ClientBootstrap';
import type { CachedComputerStatus, OptimisticArchiveState, SidebarChatTotal } from './ClientBootstrap';
import type { BotmuxDisplayMode } from '../core/BotmuxPresentation';
import { type ActivePendingSignals, compareIsoNano } from '../core/BackgroundActivity';
import { BoundedLruMap } from '../core/RuntimeMemoryBudget';
import { hilog } from '@kit.PerformanceAnalysisKit';
import {
  buildHttpSeenBody,
  buildSeenReceiptPayload,
  CONTROL_CHAR_REGEX,
  copyUnreadQuietDisplayState,
  doesRawAckMatchQuietField,
  emptyUnreadQuietDisplayState,
  hasAckForQuietField,
  hasSelectiveUnreadRules as hasSelectiveUnreadRulesState,
  isAnyQuietUnreadActive as isAnyQuietUnreadActiveState,
  isSelectiveOnlyUnread as isSelectiveOnlyUnreadState,
  isValidUnreadSettleHours,
  parseUnreadQuietDisplayState,
  UNREAD_QUIET_ORIGINS,
  MAX_UNREAD_QUIET_PREFIXES,
  MAX_UNREAD_QUIET_PREFIX_RUNES
} from '../core/UnreadQuietRules';
import type { UnreadQuietDisplayState } from '../core/UnreadQuietRules';
import { ChatSendFeedback } from '../core/ChatSendFeedback';
import { DemoRepository } from './DemoRepository';
import { decodeSessionSnapshot, sanitizeSnapshotSidebarConfig } from '../core/SessionSnapshot';
import type { OutboxTargetIdPair } from './ChatDraftStore';
import { ChatDraftStore, ChatOutboxEntry } from './ChatDraftStore';
import { SnapshotIndexCache } from '../core/ChatDiagnostics';
import { AgentAttentionCard, assistantQuestionEvidenceRows, waitingAgentBadge } from './AgentAttention';
import type { AssistantQuestionEvidenceRow } from './AgentAttention';
import { nativeLiveView } from '../platform/NativeLiveView';
import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { HttpFailure } from '../platform/HubTransport';
import { LocalStore } from '../platform/LocalStore';
import { sessionRelations, SessionRelations, unavailableSessionSources } from './SessionRelations';
import { applyOptimisticArchivedToRows, canDeleteSessionRecord, acceptConversationTrayRecord, parseConversationTrayRecord } from './SessionArchive';
import type { TraySyncDecision, TraySyncSnapshot } from './AssistantTrays';
import type { ConversationTray } from './ConversationTrayWire';
import { HubRepository, segment } from './HubRepository';
import { UIPlacementReads } from '../core/UIPlacementReads';
import { UI_PLACEMENTS_FEATURE } from '../core/UIPlacementsLegacyCompat';
import { mergeWithdrawnQueuedIdsIntoSummary, withdrawnQueuedIdSet } from '../core/WithdrawnMessages';
import { RosterMembershipRead } from './ConversationMembership';
import { Wire, ResourceRow, ChatMessage, HubProfile, HeldAgentMessage } from './Wire';
import { tr } from '../design/Strings';
import { TranscriptModel } from './TranscriptModel';
import { scopeKey } from '../core/Domain';
import { parseHiddenHubPages } from '../core/HubModules';
import { canonicalAgentsNeedsYouCount, canonicalPersonaCardsCount, canonicalTodosNeedsYouCount, countsRosterEntryFromData, encodeStoredCountsViews, parseCountsFrame, reconcileCountsViewsWithRoster, reduceCountsViews } from '../core/CountsView';
import type { AssistantLaunchComputer, AssistantLeaderInfo, ConversationSwitchReport, ConversationSwitchesRequestOptions, RawMachineRecordLike } from '../core/MultiComputerLaunch';
import {
  buildConversationSwitchesPayload,
  eligibleAssistantLaunchComputers,
  parseAssistantLeadersResponse,
  parseConversationSwitchReport
} from '../core/MultiComputerLaunch';
import type { CountsManagerRosterEntry } from '../core/CountsView';
import { scheduleWidgetSnapshotSync } from '../platform/NativeFormSync';
import { todayTokensFromMetrics, todayTokensFromUsageDays } from '../core/TokenUsage';
import { ARCHIVE_SEARCH_FEATURE, isShortArchivedSessionPrefix, readSessionDetail } from '../core/AssistantSearch';
import type { RuntimeSessionSearchItem } from '../core/AssistantSearch';
import {
  SIDEBAR_VISIBILITY_V1_FEATURE,
  SIDEBAR_VISIBILITY_V2_FEATURE,
  arrangeHarmonyNavigationPages,
  buildNavigationPutPayload,
  emptySidebarPagesConfig,
  isValidNavigationPageKey,
  mergeNavigationRecord,
  readSidebarEnabled,
  readSidebarOmitted,
  readSidebarPages,
  removeHiddenSidebarPage,
  sharedSidebarPageKey
} from '../core/SidebarNavigation';
import { SessionArchive } from './SessionArchive';
import type { NavigationPatchOptions, NavigationSyncStatus, SidebarPagesConfig } from '../core/SidebarNavigation';
import type { ArchiveConversationInput } from '../platform/IndexedArchiveStore';
import { decodeArchiveChatKey, encodeArchiveChatKey } from '../core/OfflineArchiveSearch';
import type { ArchiveSearchHit } from '../core/OfflineArchiveSearch';
import { toAlphanumericVisionScope } from '../core/LocalRagEngine';
import type { LocalRagCitation, VisualSearchHit } from '../core/LocalRagEngine';
import type { ClientModel } from './ClientModel';

const FRESH_MANAGERS_PROBE_TTL_MS: number = 5000;

interface ManagersFetchOutcome {
  readonly rows: ResourceRow[] | undefined;
  readonly ok: boolean;
  readonly defaultId: string | undefined;
}

/** Retain the first eligible row when a legacy conversation omits the machine. */
class ConversationRowIndex {
  private source: readonly ResourceRow[] | undefined;
  private readonly first: Map<string, ResourceRow> = new Map();
  private readonly exact: Map<string, ResourceRow> = new Map();
  private readonly legacy: Map<string, ResourceRow> = new Map();
  private readonly idOf: (row: ResourceRow) => string;

  constructor(idOf: (row: ResourceRow) => string) { this.idOf = idOf; }

  get(rows: readonly ResourceRow[], id: string, machine: string = ''): ResourceRow | undefined {
    if (this.source !== rows) {
      this.first.clear();
      this.exact.clear();
      this.legacy.clear();
      for (const row of rows) {
        const rowId = this.idOf(row);
        if (!this.first.has(rowId)) this.first.set(rowId, row);
        // A machine-less row matches every machine before any later row can.
        if (this.legacy.has(rowId)) continue;
        if (!row.machine) {
          this.legacy.set(rowId, row);
        } else {
          const key = machineSessionCacheKey(row.machine, rowId);
          if (!this.exact.has(key)) this.exact.set(key, row);
        }
      }
      this.source = rows;
    }
    if (!machine) return this.first.get(id);
    return this.exact.get(machineSessionCacheKey(machine, id)) || this.legacy.get(id);
  }
}

interface DirectoryCopy { row: ResourceRow; key: string; assistant: boolean; }
export interface HeldActionReceipt { scope: string; pairing: number; target: string; expected: HeldAgentMessage; deleted: boolean; }

interface PendingComputerStatus {
  readonly current: () => boolean;
  work: Promise<Record<string, Object> | undefined>;
}

interface QueuedRosterRefresh {
  readonly current: () => boolean;
  canWait: boolean;
  dueAt: number;
}

interface DeletedConversation {
  scope: string;
  machine: string;
  id: string;
  session: string;
  epoch: number;
}

interface PlanAuthorityEntry {
  open: boolean;
  seq: number;
  isFeed: boolean;
  order: number;
}

interface PlanAliasReconciliation {
  origCanonicalSet: ReadonlySet<string> | undefined;
  baseSet: Set<string>;
  changed: boolean;
}

interface PendingSessionRead {
  source: ResourceRow;
  provisional?: ResourceRow;
  timer: number;
  current: () => boolean;
  cancel: () => void;
}

// The switch belongs to a Hub. Each manager still owns its own receipt requests and row snapshots.
class HubReadPolicy {
  manual: boolean = false;
  deferred: boolean = false;
  loading?: () => boolean;
  readonly waiting = new Map<ClientSessionStore, () => void>();
  readonly active = new Set<PendingSessionRead>();
}

/** Live access to model-owned state; detached views can replace their repository and storage. */
export interface ClientSessionStoreHost {
  resetMainBackgroundState: (clearMap?: boolean) => void;
  resetPendingSignalState: (isDemo?: boolean) => void;
  directoryParent: () => ClientModel | undefined;
  peerSessionStore: (view: ClientModel) => ClientSessionStore;
  countsViewsKey: (hubId: string) => string;
  local: () => LocalStore;
  notifyStatusHooks: (view?: ClientModel) => void;
  heldReceipts: (view?: ClientModel) => HeldActionReceipt[];
  replaceHeldReceipts: (owner: ClientModel, receipts: HeldActionReceipt[]) => void;
  navPendingUpload: () => boolean;
  setNavPendingUpload: (value: boolean) => void;
  feedTimer: () => number;
  setFeedTimer: (value: number) => void;
  directoryTask: () => Promise<void> | undefined;
  setDirectoryTask: (value: Promise<void> | undefined) => void;
  chatTotal: () => SidebarChatTotal | undefined;
  repository: (view?: ClientModel) => HubRepository | undefined;
  demoRepository: () => DemoRepository | undefined;
  views: () => Map<string, ClientModel>;
  retired: (view?: ClientModel) => boolean;
  forgettingProfiles: () => Set<string>;
  workspaceNames: () => Map<string, string>;
  pairingRequired: (view?: ClientModel) => boolean;
  publishDirectory: () => void;
  attentionOwner: () => string;
  attentionCards: () => AgentAttentionCard[];
  heldOwner: () => ClientModel;
  heldRevision: (scope: string, view?: ClientModel) => number;
  updatePrivatePlacementAvailability: () => void;
  applyCountsRosterReconcile: (hub: string) => void;
  transcript: (view?: ClientModel) => TranscriptModel | undefined;
  failure: (error: Error) => void;
  refreshCurrent: (directoryEvent?: boolean) => Promise<void>;
  refreshDemo: () => void;
  chatVisible: () => boolean;
  assistantSettingsReadRev: () => number;
  queueRefresh: (background?: boolean) => void;
  preserveWithdrawnQueuedSummaries: (previous: readonly ResourceRow[], incoming: readonly ResourceRow[]) => ResourceRow[];
  placementReads: () => UIPlacementReads;
  updateSendFeedbackSessions: (rows: ResourceRow[]) => void;
  settleWithdrawnQueuedForSessions: (rows: readonly ResourceRow[]) => void;
  reconcileHeldReceipts: (owner: ClientModel, scope: string, kind: 'session' | 'conversation') => void;
  clearPendingDecisions: () => void;
  reconcileMessageCopies: () => void;
  transcriptKey: () => string;
  decisionsVisible: () => boolean;
  readInteractionSnapshot: () => Promise<Record<string, Object>[]>;
  refreshPhoneList: (kind: string, repo: HubRepository, generation: number, scope: string, force: boolean) => Promise<void>;
  syncSideViews: () => void;
  renderedMessages: (view?: ClientModel) => ChatMessage[];
  publishMessages: (view?: ClientModel) => void;
  agentsDisplayKey: (hubId: string) => string;
  context: () => common.UIAbilityContext | undefined;
  persistAgentsDisplayCache: (profileId: string) => Promise<void>;
  advanceAssistantSettingsRead: () => void;
  refreshMainBackgroundProjection: () => void;
  rawPendingInteractions: () => Record<string, Object>[];
  pendingDecisionTarget: () => string;
  rawPendingInteractionsLoaded: () => boolean;
  clearPendingSeen: (key?: string) => void;
  echoedMessageIdsLower: () => Set<string>;
  sendAttempts: () => Map<string, ChatSendFeedback>;
  localMessages: () => ChatOutboxEntry[];
  feedbackChanged: () => void;
  syncOutboxState: () => void;
  completeLocalDelivery: (entry: ChatOutboxEntry, scope: string, repository?: HubRepository, generation?: number) => Promise<void>;
  heldMessages: (row?: ResourceRow) => HeldAgentMessage[];
  computerStatusCache: () => BoundedLruMap<string, CachedComputerStatus>;
  setChatTotal: (value: SidebarChatTotal | undefined) => void;
  setLocalMessages: (value: ChatOutboxEntry[]) => void;
}

export class ClientSessionStore {
  private readonly model: ClientModel;
  private readonly host: ClientSessionStoreHost;
  agentsDisplayRevision: number = 0;
  private agentsDisplaySaveSeq: number = 0;
  private hideAgentIntroducedSaveSeq: number = 0;
  private unreadQuietSaveSeq: number = 0;
  private turnChangesRevision: number = 0;
  private turnChangesPendingWrite: boolean | undefined = undefined;
  private savedConversationOrder: string[] = [];
  private conversationArrange: ConversationOrderCoordinator = new ConversationOrderCoordinator();
  private botmuxDisplayModeRevision: number = 0;
  private hydratedRoster?: () => boolean;
  private refreshStartedWithSessionsList: boolean = false;
  private helloHydrationOwner?: () => boolean;
  private helloHydrationPromise: Promise<void> | undefined = undefined;
  private openPlanIdsByConversation: Map<string, Set<string>> = new Map();
  private planAuthoritySeq: number = 0;
  private planWriteOrder: number = 0;
  private wsPlanAuthorityByKey: Map<string, PlanAuthorityEntry> = new Map();
  private optimisticArchivedSessions: Map<string, OptimisticArchiveState> = new Map();
  private optimisticArchiveEpoch: number = 0;
  private settlingWithdrawnQueued: Set<string> = new Set<string>();
  private directoryOwner?: () => boolean;
  private launchDisplayModels: Map<string, string> = new Map();
  private chatTotalSequence: number = 0;
  private chatTotalApplied: number = 0;
  private navEditSequence: number = 0;
  private navPagesPendingUpload: boolean = false;
  private navStartPendingUpload: boolean = false;
  private navSidebarEnabledPendingUpload: boolean = false;
  private navSidebarOmittedPendingUpload: boolean = false;
  private navAuthoritativeConfig: string = '';
  private todayTokensRefreshing: boolean = false;
  private todayTokensEpoch: number = 0;
  private readonly conversationByIdCache: ConversationRowIndex = new ConversationRowIndex((row: ResourceRow): string => row.id);
  private readonly conversationBySessionCache: ConversationRowIndex = new ConversationRowIndex((row: ResourceRow): string => row.session || row.id);
  private sessionByTargetCache: SnapshotIndexCache<ResourceRow> = new SnapshotIndexCache<ResourceRow>();
  private sessionByTargetScope: string = '';
  private readonly sessionByMachineSessionCache: SnapshotIndexCache<ResourceRow> = new SnapshotIndexCache<ResourceRow>();
  private directoryCopies = new WeakMap<ResourceRow, DirectoryCopy>();
  private refreshTask: Promise<void> | undefined;
  private refreshOwner?: () => boolean;
  private queuedRefresh?: QueuedRosterRefresh;
  private heldRefreshOwner?: () => boolean;
  get heldRefresh(): boolean { return this.heldRefreshOwner?.() === true; }
  set heldRefresh(value: boolean) { this.heldRefreshOwner = value ? this.captureRosterOwner() : undefined; }
  private syncedGeneration: number = -1;
  private savedSnapshotStamp: string = '';
  private lastSnapshotSaveAt: number = 0;
  private lastArchiveIndexAt: number = 0;
  private lastBackgroundRefreshAt: number = 0;
  private backgroundBurstCount: number = 0;
  private lastRosterRefreshAt: number = 0;
  private lastTodoRefreshAt: number = 0;
  private lastInboxRefreshAt: number = 0;
  private lastSettingsRefreshAt: number = 0;
  private lastInteractionsRefreshAt: number = 0;
  private rosterRefreshDirty: boolean = true;
  private rosterRefreshDirtyEpoch: number = 0;
  private managerRosterRequestSeq: number = 0;
  private managerRosterCommittedSeq: number = 0;
  private managersProbeGeneration: number = -1;
  private managersProbeScope: string = '';
  private managersProbeTransport: Object | undefined = undefined;
  private managersProbeAtMs: number = 0;
  private managersProbeRequestSeq: number = 0;
  private todoRefreshDirty: boolean = true;
  private inboxRefreshDirty: boolean = true;
  private settingsRefreshDirty: boolean = true;
  private interactionsRefreshDirty: boolean = true;
  private directoryRefreshOnly: boolean = false;
  private readonly readPolicies = new BoundedLruMap<string, HubReadPolicy>(64);
  private readonly pendingReads = new Map<string, PendingSessionRead>();
  private recordedReads = new WeakMap<ResourceRow, string>();
  private rosterSlots: WeakMap<ResourceRow[], number> = new WeakMap<ResourceRow[], number>();
  private lastMachineRaw: string | undefined;
  private lastMachineOnline: boolean = true;
  private readonly detailRefreshPending = new Map<string, () => boolean>();
  private rosterPublicationEpoch: number = 0;
  private computerStatusPending: Map<string, PendingComputerStatus> = new Map();
  private deletedConversationTombstones: Map<string, DeletedConversation> = new Map();
  private deletionEpoch: number = 0;
  private openingConversation?: ResourceRow;

  constructor(model: ClientModel, host: ClientSessionStoreHost) {
    this.model = model;
    this.host = host;
  }

  get navPendingUpload(): boolean { return this.host.navPendingUpload(); }
  set navPendingUpload(value: boolean) { this.host.setNavPendingUpload(value); }
  private get feedTimer(): number { return this.host.feedTimer(); }
  private set feedTimer(value: number) { this.host.setFeedTimer(value); }
  private get directoryTask(): Promise<void> | undefined { return this.host.directoryTask(); }
  private set directoryTask(value: Promise<void> | undefined) { this.host.setDirectoryTask(value); }
  private get chatTotal(): SidebarChatTotal | undefined { return this.host.chatTotal(); }
  private set chatTotal(value: SidebarChatTotal | undefined) { this.host.setChatTotal(value); }
  private get repository(): HubRepository | undefined { return this.host.repository(); }
  private get demoRepository(): DemoRepository | undefined { return this.host.demoRepository(); }
  private get pairingRequired(): boolean { return this.host.pairingRequired(); }
  private get transcript(): TranscriptModel | undefined { return this.host.transcript(); }
  private get context(): common.UIAbilityContext | undefined { return this.host.context(); }
  private get rawPendingInteractions(): Record<string, Object>[] { return this.host.rawPendingInteractions(); }
  private get rawPendingInteractionsLoaded(): boolean { return this.host.rawPendingInteractionsLoaded(); }
  private get localMessages(): ChatOutboxEntry[] { return this.host.localMessages(); }
  private set localMessages(value: ChatOutboxEntry[]) { this.host.setLocalMessages(value); }

  resetArchives(): void {
    this.clearManagersProbe();
    this.model.archives = new SessionArchive();
    this.model.conversationTrays.clear();
    this.model.conversationTrayRevision++;
    this.optimisticArchivedSessions.clear();
    this.deletedConversationTombstones.clear();
    this.detailRefreshPending.clear();
    this.computerStatusPending.clear();
  }

  resetRefreshThrottles(preserveGeneration?: number, preserveScope?: string, preserveTransport?: Object): void {
    this.lastBackgroundRefreshAt = 0;
    this.backgroundBurstCount = 0;
    this.lastRosterRefreshAt = 0;
    this.lastTodoRefreshAt = 0;
    this.lastInboxRefreshAt = 0;
    this.lastSettingsRefreshAt = 0;
    this.lastInteractionsRefreshAt = 0;
    this.lastSnapshotSaveAt = 0;
    this.lastArchiveIndexAt = 0;
    this.rosterRefreshDirty = true;
    this.rosterRefreshDirtyEpoch++;
    const keepProbe = preserveGeneration !== undefined &&
      preserveScope !== undefined &&
      this.managersProbeGeneration === preserveGeneration &&
      this.managersProbeScope === preserveScope &&
      (this.managersProbeTransport === undefined || this.managersProbeTransport === preserveTransport);
    if (!keepProbe) {
      this.clearManagersProbe();
    }
    this.todoRefreshDirty = true;
    this.inboxRefreshDirty = true;
    this.settingsRefreshDirty = true;
    this.interactionsRefreshDirty = true;
  }

  markTodoRefreshDirty(): void { this.todoRefreshDirty = true; }
  markInboxRefreshDirty(): void { this.inboxRefreshDirty = true; }
  markRosterRefreshDirty(): void {
    this.rosterRefreshDirty = true;
    this.rosterRefreshDirtyEpoch++;
    this.clearManagersProbe();
  }

  /** Record a fresh `/api/v1/managers` probe from `selectProfile()` so the immediate post-hello sync skips a duplicate fetch. */
  recordManagersProbe(generation: number, scope: string, transport?: Object, atMs: number = Date.now()): void {
    const seq = ++this.managerRosterRequestSeq;
    this.managerRosterCommittedSeq = Math.max(this.managerRosterCommittedSeq, seq);
    this.managersProbeGeneration = generation;
    this.managersProbeScope = scope;
    this.managersProbeTransport = transport;
    this.managersProbeAtMs = Number.isFinite(atMs) && atMs > 0 ? atMs : 0;
    this.managersProbeRequestSeq = seq;
  }

  clearManagersProbe(): void {
    this.managersProbeGeneration = -1;
    this.managersProbeScope = '';
    this.managersProbeTransport = undefined;
    this.managersProbeAtMs = 0;
    this.managersProbeRequestSeq = 0;
  }

  private consumeFreshManagersProbe(generation: number, scope: string, transport: Object | undefined, nowMs: number): number {
    const transportMatches = this.managersProbeTransport === undefined || this.managersProbeTransport === transport;
    const matched = this.managersProbeGeneration === generation &&
      this.managersProbeScope === scope &&
      transportMatches &&
      this.managersProbeRequestSeq > 0 &&
      this.managersProbeAtMs > 0 &&
      nowMs >= this.managersProbeAtMs &&
      (nowMs - this.managersProbeAtMs) <= FRESH_MANAGERS_PROBE_TTL_MS;
    if (!matched) return 0;
    const seq = this.managersProbeRequestSeq;
    this.clearManagersProbe();
    return seq;
  }
  markSettingsRefreshDirty(): void { this.settingsRefreshDirty = true; }
  markInteractionsRefreshDirty(): void { this.interactionsRefreshDirty = true; }

  invalidateTodayTokens(): void {
    this.todayTokensRefreshing = false;
    this.todayTokensEpoch++;
  }

  private clearPendingNavigationUpload(): void {
    this.navPendingUpload = false;
    this.navPagesPendingUpload = false;
    this.navStartPendingUpload = false;
    this.navSidebarEnabledPendingUpload = false;
    this.navSidebarOmittedPendingUpload = false;
  }

  resetNavigation(status: NavigationSyncStatus, invalidateEdits: boolean): void {
    this.model.sidebarConfig = '';
    this.model.navigationSyncStatus = status;
    this.model.navigationError = '';
    this.model.startPageKey = '';
    this.navAuthoritativeConfig = '';
    this.clearPendingNavigationUpload();
    if (invalidateEdits) this.navEditSequence++;
  }

  resetDisplayState(demo: boolean): void {
    this.model.useHerdrTabName = false;
    this.model.agentsDisplaySupported = false;
    this.model.keepSeenUnread = false;
    this.model.keepSeenUnreadSupported = demo;
    this.model.hideAgentIntroducedUnread = false;
    this.model.hideAgentIntroducedUnreadSupported = false;
    this.model.hideAgentIntroducedUnreadSaving = false;
    this.resetUnreadQuietState();
    this.host.resetMainBackgroundState(true);
    this.host.resetPendingSignalState(demo);
    this.model.agentsDisplaySaving = false;
    this.agentsDisplayRevision++;
    this.model.showBotmux = true;
    this.model.showBotmuxSupported = false;
    this.model.botmuxOwnerUnionId = undefined;
    this.model.turnChangesShown = null;
    this.model.turnChangesConfigured = false;
    this.model.turnChangesCanWrite = false;
    this.model.turnChangesUnsupported = false;
    this.model.turnChangesSaving = false;
    this.model.turnChangesError = '';
    this.turnChangesPendingWrite = undefined;
    this.turnChangesRevision++;
    this.model.conversationOrder = [];
    this.savedConversationOrder = [];
    this.conversationArrange.resetPending();
    this.hydratedRoster = undefined;
    this.refreshStartedWithSessionsList = false;
    this.helloHydrationOwner = undefined;
    this.helloHydrationPromise = undefined;
    if (this.feedTimer !== -1) clearTimeout(this.feedTimer);
    this.feedTimer = -1;
    this.queuedRefresh = undefined;
    this.heldRefreshOwner = undefined;
  }

  resetPlanAuthority(): void {
    this.openPlanIdsByConversation.clear();
    this.wsPlanAuthorityByKey.clear();
    this.planAuthoritySeq = 0;
    this.planWriteOrder = 0;
  }

  resetLaunchDisplay(): void {
    this.launchDisplayModels.clear();
    this.model.launchDisplayRevision++;
  }

  countsViewsKey(hubId: string): string {
    return 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':counts-view-v1';
  }
  activeHubKey(): string {
    return this.model.profile.hubId || this.model.profile.id;
  }
  countsAuthority(): ClientModel {
    const parent = this.host.directoryParent();
    if (parent && this.host.peerSessionStore(parent).activeHubKey() === this.activeHubKey()) return parent;
    return this.model;
  }
  countsRosterEntries(): CountsManagerRosterEntry[] {
    return this.model.managers.map((row: ResourceRow): CountsManagerRosterEntry =>
      countsRosterEntryFromData(row.id, row.readData(), row.isInstallingManager())
    );
  }
  persistCountsViews(hub: string): void {
    if (!hub || this.model.demo || this.model.isDetached()) return;
    const encoded = encodeStoredCountsViews(this.model.countsViews, hub);
    const key = this.host.countsViewsKey(hub);
    if (encoded) {
      this.host.local().put(key, encoded).catch((): void => {});
    } else {
      this.host.local().remove(key).catch((): void => {});
    }
  }
  applyCountsRosterReconcile(hub: string): void {
    const target = this.countsAuthority();
    const activeHub = hub || this.host.peerSessionStore(target).activeHubKey();
    if (!activeHub) return;
    const features = target.features.length > 0 ? target.features : this.model.features;
    const roster = this.model !== target && this.model.managers.length > 0
      ? this.countsRosterEntries()
      : this.host.peerSessionStore(target).countsRosterEntries();
    const next = reconcileCountsViewsWithRoster(target.countsViews, activeHub, features, roster);
    if (next !== target.countsViews) {
      target.countsViews = next;
      target.countsRevision++;
      this.host.peerSessionStore(target).persistCountsViews(activeHub);
      this.host.notifyStatusHooks(target);
    }
  }
  agentsDisplayKey(hubId: string): string {
    return 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':agents-display';
  }
  private cachedHeldReceiptKind(targetKey: string): 'conversation' | 'session' {
    try {
      const parts = JSON.parse(targetKey) as Object;
      if (Array.isArray(parts) && (parts as Object[])[1] === 'conversation') return 'conversation';
    } catch (_) {}
    return 'session';
  }
  reconcileHeldReceipts(owner: ClientModel, scope: string, kind: 'session' | 'conversation'): void {
    if (!this.host.heldReceipts(owner).length) return;
    this.host.replaceHeldReceipts(owner, this.host.heldReceipts(owner).filter((receipt: HeldActionReceipt): boolean => {
      if (receipt.scope !== scope) return true;
      if (this.cachedHeldReceiptKind(receipt.target) !== kind) return true;
      if (receipt.pairing !== this.model.pairingRevision()) return false;
      const row = kind === 'conversation'
        ? this.model.conversations.find((item: ResourceRow): boolean => this.model.target(item) === receipt.target)
        : this.cachedSessionByTarget(receipt.target);
      // The Hub can omit an entire computer while its manager still holds this operation.
      if (!row) return true;
      if (receipt.deleted) {
        const removed = this.removeHeldMessage(row, receipt.expected.id);
        if (kind === 'conversation') {
          const backing = this.sessionRow(row);
          if (backing !== row) this.removeHeldMessage(backing, receipt.expected.id);
        }
        return removed;
      }
      // The Hub can return the same cached failure after the manager has already started checking.
      return !!this.matchingHeldInstruction(receipt.expected, row);
    }));
  }

  private chatTotalOwner(): string {
    return JSON.stringify([this.model.connectionGeneration(), this.model.profile.id, this.model.profile.hubId, this.model.profile.manager || this.model.rosterDefaultId]);
  }

  allChatsTotal(): string {
    const total = this.chatTotal;
    return total && total.owner === this.chatTotalOwner() ? String(total.value) : '';
  }

  // Directory and settings reads overlap. A newer push wins even if it repeats the same number.
  beginChatTotalRead(): (snapshot: Record<string, Object>) => void {
    const sequence = ++this.chatTotalSequence, owner = this.chatTotalOwner();
    const current = this.captureRosterOwner();
    return (snapshot: Record<string, Object>): void => {
      if (current() && owner === this.chatTotalOwner() && sequence > this.chatTotalApplied) {
        this.acceptChatTotal(snapshot, sequence, false);
      }
    };
  }

  acceptPushedChatTotal(data: Record<string, Object>): void {
    this.acceptChatTotal(data, ++this.chatTotalSequence, true);
  }

  private acceptChatTotal(data: Record<string, Object>, sequence: number, pushed: boolean): void {
    const manager = Wire.text(data, 'manager');
    if (manager && manager !== (this.model.profile.manager || this.model.rosterDefaultId)) return;
    const value = Wire.number(Wire.object(data, 'sidebar'), 'unarchived_chat_count', -1);
    if (!manager || !Number.isSafeInteger(value) || value < 0) {
      if (pushed) return;
      // Older hubs omit sidebar. Never infer a total from a partial or filtered list.
      this.chatTotal = undefined;
    } else {
      this.chatTotal = { owner: this.chatTotalOwner(), value };
    }
    this.chatTotalApplied = sequence;
  }

  acceptSidebarConfig(assistant: Record<string,Object>, confirmedEdit: boolean = false): void {
    const payload = Wire.parse(this.model.sidebarConfig);
    payload['main'] = Wire.text(assistant, 'main');
    payload['main_machine_id'] = Wire.text(assistant, 'main_machine_id', Wire.text(assistant, 'machine_id'));
    payload['leaders'] = Wire.strings(assistant, 'leaders');
    payload['background_supervisor'] = Wire.text(assistant, 'background_supervisor');
    payload['recent_task_chats'] = Wire.bool(assistant, 'recent_task_chats');
    const pins = readConversationPins(assistant);
    payload['conversation_pins_supported'] = pins.supported;
    payload['conversation_pins_orthogonal'] = pins.orthogonal;
    payload['pinned_conversations'] = serializeConversationPins(pins.pins);
    const syncedPayload = Array.isArray(assistant['conversation_groups'])
      ? syncSidebarConfigGroups(payload, assistant['conversation_groups'] as Record<string, Object>[])
      : Wire.has(assistant, 'conversation_groups')
        ? syncSidebarConfigGroups(payload, undefined, assistant)
        : payload;
    for (const navKey of ['pages', 'hidden', 'hidden_pages', 'start', 'overview']) {
      if (Wire.has(assistant, navKey)) syncedPayload[navKey] = assistant[navKey];
    }
    if (Array.isArray(assistant['sidebar_omitted'])) syncedPayload['sidebar_omitted'] = readSidebarOmitted(assistant['sidebar_omitted']);
    if (Array.isArray(assistant['sidebar_enabled'])) syncedPayload['sidebar_enabled'] = readSidebarEnabled(assistant['sidebar_enabled']);
    const config = JSON.stringify(syncedPayload);
    if (this.model.sidebarConfig !== config) this.model.sidebarConfig = config;
    if (Wire.has(syncedPayload, 'start') && typeof syncedPayload['start'] === 'string') {
      this.model.startPageKey = syncedPayload['start'] as string;
    }
    // A scoped settings page can use a detached model. Publish its confirmed Hub preference to the visible drawer only for the same owner.
    const parent = this.host.directoryParent();
    if (confirmedEdit && parent && parent.scope() === this.model.scope() && parent.profile.hubId === this.model.profile.hubId) {
      const current = Wire.parse(parent.sidebarConfig);
      current['recent_task_chats'] = Wire.bool(assistant,'recent_task_chats');
      current['conversation_pins_supported'] = pins.supported;
      current['conversation_pins_orthogonal'] = pins.orthogonal;
      current['pinned_conversations'] = serializeConversationPins(pins.pins);
      const syncedParent = Array.isArray(assistant['conversation_groups'])
        ? syncSidebarConfigGroups(current, assistant['conversation_groups'] as Record<string, Object>[])
        : Wire.has(assistant, 'conversation_groups')
          ? syncSidebarConfigGroups(current, undefined, assistant)
          : current;
      parent.sidebarConfig = JSON.stringify(syncedParent);
    }
  }
  conversationPinsSupported(): boolean {
    return (this.model.demo && !!this.demoRepository) || conversationPinsSupported(Wire.parse(this.model.sidebarConfig));
  }
  conversationPinsOrthogonal(): boolean {
    return conversationPinsOrthogonal(Wire.parse(this.model.sidebarConfig));
  }
  pinnedConversationIds(): string[] {
    return pinnedConversationIds(Wire.parse(this.model.sidebarConfig));
  }
  applyNavigationConfig(data: Record<string, Object>, fromServer: boolean = true): void {
    const pending = fromServer && (this.navPendingUpload || this.model.navigationSaving);
    const preserveVisibility = pending && (this.navSidebarEnabledPendingUpload || this.navSidebarOmittedPendingUpload);
    const existing = Wire.parse(this.model.sidebarConfig);
    const merged = mergeNavigationRecord(existing, data, pending, preserveVisibility);
    const next = JSON.stringify(merged);
    if (this.model.sidebarConfig !== next) this.model.sidebarConfig = next;
    const nextStart = typeof merged['start'] === 'string' ? (merged['start'] as string) : '';
    if (nextStart !== this.model.startPageKey) this.model.startPageKey = nextStart;
    if (fromServer && !pending) {
      this.navAuthoritativeConfig = next;
      if (this.model.navigationSyncStatus !== 'readOnly') {
        this.model.navigationSyncStatus = 'synced';
      }
      this.model.navigationError = '';
    }
  }
  sidebarPagesConfig(): SidebarPagesConfig {
    const parsed = Wire.parse(this.model.sidebarConfig);
    return readSidebarPages(parsed['pages']) || emptySidebarPagesConfig();
  }
  sidebarOmitted(): string[] {
    return readSidebarOmitted(Wire.parse(this.model.sidebarConfig)['sidebar_omitted']);
  }
  sidebarEnabled(): string[] {
    return readSidebarEnabled(Wire.parse(this.model.sidebarConfig)['sidebar_enabled']);
  }
  supportsSidebarVisibility(): boolean {
    return this.model.features.includes(SIDEBAR_VISIBILITY_V1_FEATURE) || this.model.features.includes(SIDEBAR_VISIBILITY_V2_FEATURE);
  }
  supportsSidebarVisibilityV2(): boolean {
    return this.model.features.includes(SIDEBAR_VISIBILITY_V2_FEATURE);
  }
  canEditSidebarVisibility(): boolean {
    return this.model.supportsSidebarVisibility() && this.model.connected && !this.model.demo && this.model.viewerRole === 'full' &&
      !this.model.navigationSaving && !this.model.sidebarVisibilitySaving && this.model.navigationSyncStatus !== 'readOnly';
  }
  canEditSidebarVisibilityV2(): boolean {
    return this.model.supportsSidebarVisibilityV2() && this.model.connected && !this.model.demo && this.model.viewerRole === 'full' &&
      !this.model.navigationSaving && !this.model.sidebarVisibilitySaving && this.model.navigationSyncStatus !== 'readOnly';
  }
  async setSidebarOmitted(key: string, omitted: boolean): Promise<boolean> {
    const page = sharedSidebarPageKey(key);
    if (this.model.supportsSidebarVisibilityV2()) {
      return await this.setSidebarEnabled(page, !omitted);
    }
    const repo = this.repository;
    if (!repo || !this.model.canEditSidebarVisibility() || !page || !isValidNavigationPageKey(page)) return false;
    const previous = this.model.sidebarOmitted();
    const previousPages = this.model.sidebarPagesConfig();
    const clearedHiddenPages = !omitted ? removeHiddenSidebarPage(previousPages, page) : undefined;
    const needsOmitPatch = previous.includes(page) !== omitted;
    if (!needsOmitPatch && !clearedHiddenPages) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    this.model.sidebarVisibilitySaving = true;
    this.model.sidebarVisibilityError = '';
    this.navEditSequence++;
    try {
      const change: Record<string, Object> = {};
      if (needsOmitPatch) {
        const edit: Record<string, Object> = {};
        edit['op'] = omitted ? 'omit_page' : 'restore_page';
        edit['page'] = page;
        const response = await repo.call('/api/v1/navigation', 'PATCH', edit);
        if (!current()) return false;
        if (!Array.isArray(response['sidebar_omitted'])) throw new Error('sidebar_omitted');
        change['sidebar_omitted'] = response['sidebar_omitted'];
      }
      if (clearedHiddenPages) {
        const pagesPayload = buildNavigationPutPayload(
          { pages: clearedHiddenPages },
          Wire.parse(this.model.sidebarConfig),
          this.model.supportsSidebarVisibility()
        );
        const pagesResponse = await repo.call('/api/v1/navigation', 'PUT', pagesPayload);
        if (!current()) return false;
        change['pages'] = Wire.has(pagesResponse, 'pages') ? pagesResponse['pages'] : pagesPayload['pages'];
      }
      const unchanged = (model: ClientModel): boolean =>
        (!needsOmitPatch || JSON.stringify(model.sidebarOmitted()) === JSON.stringify(previous)) &&
        (!clearedHiddenPages || JSON.stringify(model.sidebarPagesConfig()) === JSON.stringify(previousPages));
      if (unchanged(this.model)) this.model.applyNavigationConfig(change);
      const parent = this.host.directoryParent();
      if (parent && parent.scope() === scope && parent.profile.hubId === this.model.profile.hubId && unchanged(parent)) {
        parent.applyNavigationConfig(change);
      }
      return true;
    } catch (error) {
      if (!current()) return false;
      if (error instanceof HttpFailure && error.status === 403) this.model.navigationSyncStatus = 'readOnly';
      this.model.sidebarVisibilityError = this.model.navigationSyncStatus === 'readOnly' ? 'navigation_read_only' : 'conversation_layout_unconfirmed';
      return false;
    } finally {
      if (current()) {
        this.navEditSequence++;
        this.model.sidebarVisibilitySaving = false;
      }
    }
  }
  async setSidebarEnabled(key: string, enabled: boolean): Promise<boolean> {
    const page = sharedSidebarPageKey(key);
    const repo = this.repository;
    if (!repo || !this.model.canEditSidebarVisibilityV2() || !page || !isValidNavigationPageKey(page)) return false;
    const previousEnabled = this.model.sidebarEnabled();
    const previousOmitted = this.model.sidebarOmitted();
    const previousPages = this.model.sidebarPagesConfig();
    const supportsV1 = this.model.supportsSidebarVisibility();
    const healthExtKey = 'p:health/home';
    const hasHealthExtEnabled = page === 'health' && previousEnabled.includes(healthExtKey);
    const clearedHiddenPages = enabled ? removeHiddenSidebarPage(previousPages, page) : undefined;
    const enableTargets: string[] = [];
    if (previousEnabled.includes(page) !== enabled) enableTargets.push(page);
    if (!enabled && hasHealthExtEnabled) enableTargets.push(healthExtKey);
    const restoreTargets: string[] = [];
    if (enabled && supportsV1) {
      if (previousOmitted.includes(page)) restoreTargets.push(page);
      if (page === 'health' && previousOmitted.includes(healthExtKey)) restoreTargets.push(healthExtKey);
    }
    const omitMirrorTargets: string[] = [];
    if (!enabled && supportsV1) {
      if (page.startsWith('p:') && !previousOmitted.includes(page)) omitMirrorTargets.push(page);
      if (hasHealthExtEnabled && !previousOmitted.includes(healthExtKey)) omitMirrorTargets.push(healthExtKey);
    }
    const needsEnable = enableTargets.length > 0;
    const needsOmitSync = restoreTargets.length > 0 || omitMirrorTargets.length > 0;
    if (!needsEnable && !needsOmitSync && !clearedHiddenPages) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    this.model.sidebarVisibilitySaving = true;
    this.model.sidebarVisibilityError = '';
    this.navEditSequence++;
    try {
      const change: Record<string, Object> = {};
      for (const target of enableTargets) {
        const edit: Record<string, Object> = {};
        edit['op'] = enabled ? 'enable_page' : 'disable_page';
        edit['page'] = target;
        const response = await repo.call('/api/v1/navigation', 'PATCH', edit);
        if (!current()) return false;
        if (!Array.isArray(response['sidebar_enabled'])) throw new Error('sidebar_enabled');
        change['sidebar_enabled'] = response['sidebar_enabled'];
      }
      for (const target of restoreTargets) {
        const restoreEdit: Record<string, Object> = {};
        restoreEdit['op'] = 'restore_page';
        restoreEdit['page'] = target;
        const restoreResponse = await repo.call('/api/v1/navigation', 'PATCH', restoreEdit);
        if (!current()) return false;
        if (!Array.isArray(restoreResponse['sidebar_omitted'])) throw new Error('sidebar_omitted');
        change['sidebar_omitted'] = restoreResponse['sidebar_omitted'];
      }
      // Mirror extension hides into v1 sidebar_omitted so N-1 clients also hide the extension.
      for (const target of omitMirrorTargets) {
        const omitEdit: Record<string, Object> = {};
        omitEdit['op'] = 'omit_page';
        omitEdit['page'] = target;
        const omitResponse = await repo.call('/api/v1/navigation', 'PATCH', omitEdit);
        if (!current()) return false;
        if (!Array.isArray(omitResponse['sidebar_omitted'])) throw new Error('sidebar_omitted');
        change['sidebar_omitted'] = omitResponse['sidebar_omitted'];
      }
      if (clearedHiddenPages) {
        const pagesPayload = buildNavigationPutPayload(
          { pages: clearedHiddenPages },
          Wire.parse(this.model.sidebarConfig),
          supportsV1
        );
        const pagesResponse = await repo.call('/api/v1/navigation', 'PUT', pagesPayload);
        if (!current()) return false;
        change['pages'] = Wire.has(pagesResponse, 'pages') ? pagesResponse['pages'] : pagesPayload['pages'];
      }
      const unchanged = (model: ClientModel): boolean =>
        (!needsEnable || JSON.stringify(model.sidebarEnabled()) === JSON.stringify(previousEnabled)) &&
        (!needsOmitSync || JSON.stringify(model.sidebarOmitted()) === JSON.stringify(previousOmitted)) &&
        (!clearedHiddenPages || JSON.stringify(model.sidebarPagesConfig()) === JSON.stringify(previousPages));
      if (unchanged(this.model)) this.model.applyNavigationConfig(change);
      const parent = this.host.directoryParent();
      if (parent && parent.scope() === scope && parent.profile.hubId === this.model.profile.hubId && unchanged(parent)) {
        parent.applyNavigationConfig(change);
      }
      return true;
    } catch (error) {
      if (!current()) return false;
      if (error instanceof HttpFailure && error.status === 403) this.model.navigationSyncStatus = 'readOnly';
      this.model.sidebarVisibilityError = this.model.navigationSyncStatus === 'readOnly' ? 'navigation_read_only' : 'conversation_layout_unconfirmed';
      return false;
    } finally {
      if (current()) {
        this.navEditSequence++;
        this.model.sidebarVisibilitySaving = false;
      }
    }
  }
  async resetSidebarVisibility(): Promise<boolean> {
    const repo = this.repository;
    if (!repo || !this.model.canEditSidebarVisibility()) return false;
    const previousEnabled = this.model.sidebarEnabled();
    const previousOmitted = this.model.sidebarOmitted();
    const supportsV2 = this.model.supportsSidebarVisibilityV2();
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    this.model.sidebarVisibilitySaving = true;
    this.model.sidebarVisibilityError = '';
    this.navEditSequence++;
    try {
      const body: Record<string, Object> = {};
      if (supportsV2) body['sidebar_enabled'] = [];
      body['sidebar_omitted'] = [];
      const response = await repo.call('/api/v1/navigation', 'PUT', body);
      if (!current()) return false;
      const change: Record<string, Object> = {};
      if (supportsV2) {
        if (!Array.isArray(response['sidebar_enabled'])) throw new Error('sidebar_enabled');
        change['sidebar_enabled'] = response['sidebar_enabled'];
      }
      if (!Array.isArray(response['sidebar_omitted'])) throw new Error('sidebar_omitted');
      change['sidebar_omitted'] = response['sidebar_omitted'];
      const unchanged = (model: ClientModel): boolean =>
        (!supportsV2 || JSON.stringify(model.sidebarEnabled()) === JSON.stringify(previousEnabled)) &&
        JSON.stringify(model.sidebarOmitted()) === JSON.stringify(previousOmitted);
      if (unchanged(this.model)) this.model.applyNavigationConfig(change);
      const parent = this.host.directoryParent();
      if (parent && parent.scope() === scope && parent.profile.hubId === this.model.profile.hubId && unchanged(parent)) {
        parent.applyNavigationConfig(change);
      }
      return true;
    } catch (error) {
      if (!current()) return false;
      if (error instanceof HttpFailure && error.status === 403) this.model.navigationSyncStatus = 'readOnly';
      this.model.sidebarVisibilityError = this.model.navigationSyncStatus === 'readOnly' ? 'navigation_read_only' : 'conversation_layout_unconfirmed';
      return false;
    } finally {
      if (current()) {
        this.navEditSequence++;
        this.model.sidebarVisibilitySaving = false;
      }
    }
  }
  arrangedSidebarSpaces(available: string[]): string[] {
    const config = Wire.parse(this.model.sidebarConfig);
    return arrangeHarmonyNavigationPages(available, readSidebarPages(config['pages']),
      parseHiddenHubPages(this.model.sidebarConfig), readSidebarOmitted(config['sidebar_omitted']),
      readSidebarEnabled(config['sidebar_enabled']), this.model.supportsSidebarVisibilityV2()).shownSpaces;
  }
  isDirectoryChildOf(parent: ClientModel): boolean {
    return this.host.directoryParent() === parent;
  }
  async saveNavigationPatch(options: NavigationPatchOptions): Promise<boolean> {
    if (this.model.sidebarVisibilitySaving) return false;
    const seq = ++this.navEditSequence;
    const nextPages = options.resetPages ? emptySidebarPagesConfig() : options.pages;
    let payload: Record<string, Object>;
    try {
      payload = buildNavigationPutPayload({
        pages: nextPages,
        start: options.start,
        sidebar_omitted: options.sidebar_omitted,
        sidebar_enabled: options.sidebar_enabled
      }, Wire.parse(this.model.sidebarConfig), this.model.supportsSidebarVisibility());
    } catch (error) {
      this.model.navigationError = error instanceof Error ? error.message : 'failed';
      return false;
    }
    const previousConfig = this.model.sidebarConfig;
    const previousStart = this.model.startPageKey;
    this.model.applyNavigationConfig(payload, false);
    this.model.navigationError = '';

    if (this.model.demo) {
      this.model.navigationSyncStatus = 'localOnly';
      this.clearPendingNavigationUpload();
      this.publishNavigationToParent();
      return true;
    }
    if (!this.model.connected || !this.repository) {
      this.navPendingUpload = true;
      if (nextPages !== undefined) this.navPagesPendingUpload = true;
      if (options.start !== undefined) this.navStartPendingUpload = true;
      if (options.sidebar_enabled !== undefined) this.navSidebarEnabledPendingUpload = true;
      if (options.sidebar_omitted !== undefined) this.navSidebarOmittedPendingUpload = true;
      this.model.navigationSyncStatus = 'error';
      this.publishNavigationToParent();
      return false;
    }
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    this.model.navigationSaving = true;
    try {
      const response = await repo.call('/api/v1/navigation', 'PUT', payload);
      if (!this.model.owns(generation, scope) || this.repository !== repo || seq !== this.navEditSequence) return false;
      this.clearPendingNavigationUpload();
      this.model.navigationSaving = false;
      this.model.applyNavigationConfig(response, true);
      this.publishNavigationToParent();
      return true;
    } catch (error) {
      if (!this.model.owns(generation, scope) || this.repository !== repo || seq !== this.navEditSequence) return false;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.clearPendingNavigationUpload();
        this.model.navigationSyncStatus = 'localOnly';
        this.model.navigationError = '';
        this.publishNavigationToParent();
        return true;
      }
      if (error instanceof HttpFailure && error.status === 403) {
        this.clearPendingNavigationUpload();
        this.model.navigationSyncStatus = 'readOnly';
        this.model.navigationError = 'navigation_read_only';
        if (this.navAuthoritativeConfig) {
          this.model.sidebarConfig = this.navAuthoritativeConfig;
          const authParsed = Wire.parse(this.navAuthoritativeConfig);
          this.model.startPageKey = typeof authParsed['start'] === 'string' ? (authParsed['start'] as string) : '';
        } else {
          this.model.sidebarConfig = previousConfig;
          this.model.startPageKey = previousStart;
        }
        this.publishNavigationToParent();
        return false;
      }
      this.navPendingUpload = true;
      if (nextPages !== undefined) this.navPagesPendingUpload = true;
      if (options.start !== undefined) this.navStartPendingUpload = true;
      if (options.sidebar_enabled !== undefined) this.navSidebarEnabledPendingUpload = true;
      if (options.sidebar_omitted !== undefined) this.navSidebarOmittedPendingUpload = true;
      this.model.navigationSyncStatus = 'error';
      this.model.navigationError = error instanceof Error && error.message ? error.message : 'failed';
      return false;
    } finally {
      if (this.model.owns(generation, scope) && seq === this.navEditSequence) {
        this.model.navigationSaving = false;
      }
    }
  }
  private publishNavigationToParent(): void {
    const parent = this.host.directoryParent();
    if (parent && parent.scope() === this.model.scope() && parent.profile.hubId === this.model.profile.hubId) {
      parent.sidebarConfig = this.model.sidebarConfig;
      parent.startPageKey = this.model.startPageKey;
      parent.navigationSyncStatus = this.model.navigationSyncStatus;
      this.host.peerSessionStore(parent).navAuthoritativeConfig = this.navAuthoritativeConfig;
    }
  }
  conversationBySession(sid: string, machine: string): ResourceRow | undefined {
    return this.conversationBySessionCache.get(this.model.conversations, sid, machine);
  }

  conversationById(id: string, machine: string): ResourceRow | undefined {
    return this.conversationByIdCache.get(this.model.conversations, id, machine);
  }

  revisionSessionRow(row: ResourceRow = this.model.selected): ResourceRow { return this.sessionRow(row); }
  revisionConversationRow(row: ResourceRow = this.model.selected): ResourceRow | undefined {
    return this.conversationBySession(row.session || row.id, row.machine);
  }

  cachedSessionByTarget(targetKey: string): ResourceRow | undefined {
    const scope = this.model.scope();
    if (scope !== this.sessionByTargetScope) {
      this.sessionByTargetScope = scope;
      this.sessionByTargetCache = new SnapshotIndexCache<ResourceRow>();
    }
    return this.sessionByTargetCache.get(this.model.sessions, targetKey, (item: ResourceRow): string => this.model.target(item));
  }

  cachedSessionByMachineSession(machine: string, sid: string): ResourceRow | undefined {
    return this.sessionByMachineSessionCache.get(this.model.sessions, machineSessionCacheKey(machine, sid),
      (item: ResourceRow): string => machineSessionCacheKey(item.machine, item.session || item.id));
  }

  mainActivityRow(): ResourceRow | undefined {
    if (!this.model.mainId) return undefined;
    const hit = this.conversationById(this.model.mainId, this.model.mainMachineId);
    if (!hit || this.isMainActivityRow(hit)) return hit;
    return this.model.conversations.find((row: ResourceRow): boolean => this.isMainActivityRow(row));
  }

  isMainActivityRow(row: ResourceRow): boolean {
    return row.kind === 'conversation' && !!this.model.mainId && row.id === this.model.mainId &&
      (!this.model.mainMachineId || row.machine === this.model.mainMachineId) && (!row.group || row.group === this.model.profile.id) &&
      (!row.manager || row.manager === this.model.profile.manager);
  }
  directoryOwnerFor(row: ResourceRow): ClientModel | undefined {
    const group = row.group || this.model.profile.id;
    if (group === this.model.profile.id && row.manager === this.model.profile.manager) return this.model;
    return Array.from(this.host.views().values()).find((view: ClientModel): boolean => !this.host.retired(view) && view.profile.id === group && view.profile.manager === row.manager);
  }
  directoryOwners(): ClientModel[] { const owners: ClientModel[] = [this.model]; for (const owner of this.host.views().values()) if (!this.host.retired(owner) && !this.host.forgettingProfiles().has(owner.profile.id)) owners.push(owner); return owners; }
  workspaceName(profile: HubProfile): string {
    return this.host.workspaceNames().get(profile.id) || profile.name || tr('hub');
  }
  workspaceStatus(profile: HubProfile): string {
    if (profile.id === this.model.profile.id) {
      if (this.pairingRequired) return 'workspace_pair_again';
      return this.model.connected ? 'online' : this.model.error ? 'offline' : 'workspace_disconnected';
    }
    const views = Array.from(this.host.views().values()).filter((view: ClientModel): boolean => !this.host.retired(view) && view.profile.id === profile.id);
    if (views.some((view: ClientModel): boolean => view.connected)) return 'online';
    if (views.some((view: ClientModel): boolean => this.host.pairingRequired(view))) return 'workspace_pair_again';
    return views.some((view: ClientModel): boolean => !!view.error) ? 'offline' : 'workspace_disconnected';
  }
  groupName(row: ResourceRow): string {
    const profile = this.model.profiles.find((p: HubProfile): boolean => p.id === (row.group || this.model.profile.id)) || this.model.profile;
    return (this.host.directoryParent() || this.model).workspaceName(profile);
  }
  async refreshDirectory(): Promise<void> {
    if (this.model.isDetached() || this.model.demo) { this.host.publishDirectory(); return; }
    if (this.directoryTask && this.directoryOwner?.()) return this.directoryTask;
    const current = this.captureRosterOwner();
    const task = this.loadDirectory(current);
    this.directoryTask = task;
    this.directoryOwner = current;
    try { await task; } finally {
      if (this.directoryTask === task) {
        this.directoryTask = undefined;
        this.directoryOwner = undefined;
        this.model.directoryLoading = false;
      }
    }
  }
  private async loadDirectory(current: () => boolean): Promise<void> {
    this.model.directoryLoading = true; let unavailable = 0;
    const failedHubs: ResourceRow[] = [];
    const seenFailedProfileIds = new Set<string>();
    const noteUnavailable = (profile: HubProfile): void => {
      unavailable++;
      if (!seenFailedProfileIds.has(profile.id)) {
        seenFailedProfileIds.add(profile.id);
        const errRow = new ResourceRow();
        errRow.id = profile.id;
        errRow.title = this.model.workspaceName(profile);
        errRow.detail = 'directory_partly_unavailable';
        failedHubs.push(errRow);
      }
    };
    const profiles = this.model.profiles.slice();
    try {
      for (const profile of profiles) {
        if (!current()) return;
        if (this.host.forgettingProfiles().has(profile.id)) continue;
        const target = new ResourceRow(); target.group = profile.id; target.manager = profile.manager;
        let view: ClientModel;
        try {
          view = await this.model.viewFor(target);
          if (!current()) return;
          if (view.connected) await view.refresh(); else noteUnavailable(profile);
        } catch (_) { if (current()) noteUnavailable(profile); continue; }
        if (!current()) return;
        const managers = view.managers.slice();
        for (const manager of managers) {
          if (!current()) return;
          if (manager.id === view.profile.manager) continue;
          const scoped = new ResourceRow(); scoped.group = profile.id; scoped.manager = manager.id;
          try {
            const child = await this.model.viewFor(scoped);
            if (!current()) return;
            if (child.connected) await child.refresh(); else noteUnavailable(profile);
          } catch (_) { if (current()) noteUnavailable(profile); }
        }
      }
    } finally {
      if (current()) {
        this.model.directoryUnavailable = unavailable;
        this.model.directoryUnavailableHubs = failedHubs;
        this.model.directoryReady = true;
        this.host.publishDirectory();
      }
    }
  }
  private directoryRow(row: ResourceRow, view: ClientModel): DirectoryCopy {
    const group = view.profile.id, state = view.connected ? row.state : 'offline';
    const prior = this.directoryCopies.get(row);
    if (prior && prior.row.matches(row, group, state)) return prior;
    const copy = row.copy(group, state);
    const entry: DirectoryCopy = { row: copy, key: copy.key(), assistant: row.kind === 'session' && Wire.bool(row.readData(), 'assistant') };
    this.directoryCopies.set(row, entry);
    return entry;
  }
  publishDirectory(): void {
    const parent = this.host.directoryParent();
    if (parent) { this.host.peerSessionStore(parent).publishDirectory(); return; }
    const sessions = new Map<string, ResourceRow>(), machines = new Map<string, ResourceRow>();
    const profiles = new Set<string>(this.model.profiles.map((profile: HubProfile): string => profile.id));
    if (this.model.demo || this.model.profile.debugMock) profiles.add(this.model.profile.id);
    const views: ClientModel[] = [this.model]; for (const view of this.host.views().values()) views.push(view);
    for (const view of views) {
      if (this.host.retired(view) || !profiles.has(view.profile.id) || this.host.forgettingProfiles().has(view.profile.id)) continue;
      for (const row of view.sessions) { if (Wire.bool(row.readData(), 'deleted')) continue; const entry = this.directoryRow(row, view); if (!entry.assistant) sessions.set(entry.key, entry.row); }
      for (const row of view.machines) { const entry = this.directoryRow(row, view); machines.set(entry.key, entry.row); }
    }
    this.model.directorySessions = ResourceRow.reconcile(this.model.directorySessions, Array.from(sessions.values()));
    this.model.directoryMachines = ResourceRow.reconcile(this.model.directoryMachines, Array.from(machines.values()));
  }
  // Old briefing rows name a waiting card without its chat. Resolve it only from this owner's current snapshot.
  briefWaitingSession(cardID: string): ResourceRow | undefined {
    if (!cardID || !this.model.connected || this.host.attentionOwner() !== JSON.stringify([this.model.connectionGeneration(), this.model.scope()])) return undefined;
    const matches = this.host.attentionCards().filter((card: AgentAttentionCard): boolean => card.id === cardID && !!card.session);
    if (matches.length !== 1) return undefined;
    const card = matches[0];
    return this.model.sessions.find((row: ResourceRow): boolean => row.manager === this.model.profile.manager &&
      (!row.group || row.group === this.model.profile.id) && row.machine === card.machine && (row.session || row.id) === card.session);
  }

  needsYouQuestionEvidence(): AssistantQuestionEvidenceRow[] {
    if (!this.model.connected || this.host.attentionOwner() !== JSON.stringify([this.model.connectionGeneration(), this.model.scope()])) return [];
    return assistantQuestionEvidenceRows(this.host.attentionCards(), this.model.conversations, this.model.selected,
      this.model.profile.id, this.model.profile.manager);
  }

  phoneAgentBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    if (!this.model.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalAgentsNeedsYouCount(auth.countsViews, hub, auth.features, this.host.peerSessionStore(auth).countsRosterEntries(), this.model.profile.manager);
    if (canonical !== undefined) return canonical;
    const current = this.host.attentionOwner() === JSON.stringify([this.model.connectionGeneration(), this.model.scope()]);
    return waitingAgentBadge(this.model.sessions, this.model.todos, current ? this.host.attentionCards() : [],
      this.model.profile.id, this.model.profile.manager, muted, current);
  }
  phonePersonaCardsBadge(): number {
    if (!this.model.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalPersonaCardsCount(auth.countsViews, hub, auth.features, this.host.peerSessionStore(auth).countsRosterEntries(), this.model.profile.manager);
    if (canonical !== undefined) return canonical;
    if (this.host.attentionOwner() !== JSON.stringify([this.model.connectionGeneration(), this.model.scope()])) return 0;
    const conversationKeys = new Set<string>();
    for (const conv of this.model.conversations) {
      if (Wire.bool(conv.readData(), 'archived')) continue;
      if (conv.group && conv.group !== this.model.profile.id) continue;
      if (conv.manager && conv.manager !== this.model.profile.manager) continue;
      conversationKeys.add((conv.machine || '') + '/' + (conv.session || conv.id));
    }
    for (const todo of this.model.todos) {
      if (todo.group && todo.group !== this.model.profile.id || todo.manager && todo.manager !== this.model.profile.manager) continue;
      const data = todo.readData();
      if (!Wire.bool(data, 'quiet')) continue;
      for (const agent of Wire.rows(data, 'agents')) {
        conversationKeys.add(Wire.text(agent, 'machine_id') + '/' + Wire.text(agent, 'session_id'));
      }
    }
    let count = 0;
    for (const card of this.host.attentionCards()) {
      if (card.held || card.hidden || !card.session) continue;
      if (conversationKeys.has(card.machine + '/' + card.session)) count++;
    }
    return count;
  }
  /** The Agents badge's number over every assistant this directory lists: the dock, the widget and the tab draw it. */
  agentsNeedsYouTotal(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.model.directoryOwners().reduce((total: number, owner: ClientModel): number => total + owner.phoneAgentBadge(muted), 0);
  }
  /** The Persona dot's number (`persona_cards`) over every assistant this directory lists. */
  personaCardsTotal(): number {
    return this.model.directoryOwners().reduce((total: number, owner: ClientModel): number => total + owner.phonePersonaCardsBadge(), 0);
  }
  phoneNeedsYouBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.model.phoneAgentBadge(muted) + this.model.phonePersonaCardsBadge();
  }
  async restoreSnapshot(generation: number, scope: string): Promise<void> {
    try {
      const owner = this.host.heldOwner(), heldRevision = this.host.heldRevision(scope, owner);
      const deletion = this.deletionEpoch;
      const snapshot = decodeSessionSnapshot(await new ChatDraftStore(this.host.local()).readSessionSnapshot(scope));
      // An unreadable snapshot (one stored before it was bounded was cut at 8 MiB) is no snapshot; the next sync replaces it.
      if (deletion !== this.deletionEpoch || !this.model.owns(generation, scope) || heldRevision !== this.host.heldRevision(scope, owner) || !snapshot) return;
      const restored = this.host.heldReceipts(owner).filter((receipt: HeldActionReceipt): boolean => receipt.scope !== scope);
      for (const saved of Wire.rows(snapshot, 'heldActions')) {
        const target = Wire.text(saved, 'target'), expected = new HeldAgentMessage();
        expected.id = Wire.text(saved, 'id'); if (!target || !expected.id) continue;
        expected.state = Wire.text(saved, 'state'); expected.line = Wire.text(saved, 'line'); expected.deleteOnly = Wire.bool(saved, 'deleteOnly');
        expected.queued = Wire.bool(saved, 'queued') && expected.state !== 'failed';
        expected.blocker = expected.state === 'failed' ? '' : Wire.text(saved, 'blocker');
        restored.push({ scope: scope, pairing: this.model.pairingRevision(), target: target, expected: expected, deleted: Wire.bool(saved, 'deleted') });
      }
      this.host.replaceHeldReceipts(owner, restored);
      this.model.sessionsReady = Wire.has(snapshot, 'sessions');
      this.model.sessions = Wire.rows(snapshot, 'sessions').map((data: Record<string, Object>): ResourceRow => this.cachedRow(data, 'session')).filter((row: ResourceRow): boolean => !Wire.bool(row.readData(), 'deleted'));
      this.rosterPublicationEpoch++;
      const restoredSidebar = sanitizeSnapshotSidebarConfig(Wire.text(snapshot, 'sidebarConfig')) || '';
      this.model.sidebarConfig = restoredSidebar;
      if (this.model.sidebarConfig) {
        const config=Wire.parse(this.model.sidebarConfig);
        this.model.mainId=Wire.text(config,'main'); this.model.mainMachineId=Wire.text(config,'main_machine_id');
        this.model.startPageKey = typeof config['start'] === 'string' ? (config['start'] as string) : '';
      }
      this.model.conversations = Wire.rows(snapshot, 'conversations').map((data: Record<string, Object>): ResourceRow => this.cachedRow(data, 'conversation')).filter((row: ResourceRow): boolean => !Wire.bool(row.readData(), 'deleted')); this.host.publishDirectory();
    } catch (_) { if (this.model.owns(generation, scope)) this.model.error = 'cache_unavailable'; }
  }
  managerCapabilitiesRoster(): HarmonyManagerCapabilitiesEntry[] {
    return this.model.managers.map((row: ResourceRow): HarmonyManagerCapabilitiesEntry =>
      extractHarmonyManagerCapabilitiesEntry(row.id, row.readData())
    );
  }
  managerSupportsCapabilitiesCatalog(managerId?: string): boolean {
    const target = ((managerId !== undefined ? managerId : '') || this.model.profile.manager || this.model.rosterDefaultId || '').trim();
    return supportsHarmonyCapabilitiesCatalog(this.model.managerCapabilitiesRoster(), target);
  }
  managerDisplayName(managerId?: string): string {
    const target = ((managerId !== undefined ? managerId : '') || this.model.profile.manager || this.model.rosterDefaultId || '').trim();
    const row = this.model.managers.find((item: ResourceRow): boolean => item.id.trim() === target);
    if (row) {
      const title = (row.title || Wire.text(row.readData(), 'name')).trim();
      if (title) return title;
    }
    return target;
  }
  async refreshManagerRoster(): Promise<void> {
    if (!this.model.connected && !this.model.demo) return;
    const current = this.captureRosterOwner();
    const repo = this.model.repo();
    const requestSeq = ++this.managerRosterRequestSeq;
    let rosterDefault: string = '';
    try {
      const managers = await repo.list('/api/v1/managers', 'managers', 'manager', false, (roster: Record<string, Object>): void => {
        const def = Wire.text(roster, 'default');
        if (def) rosterDefault = def;
      });
      if (!current() || requestSeq < this.managerRosterCommittedSeq) return;
      this.clearManagersProbe();
      this.managerRosterCommittedSeq = requestSeq;
      this.model.managers = ResourceRow.reconcile(this.model.managers, managers);
      if (rosterDefault) this.model.rosterDefaultId = rosterDefault;
      this.rememberRunningModules();
      this.host.updatePrivatePlacementAvailability();
      this.host.applyCountsRosterReconcile(this.activeHubKey());
    } catch (_) {
      // Older hubs without /api/v1/managers keep existing roster state.
    }
  }
  /** Keeps the default assistant's module flags for while it is offline, when the roster lists none. */
  private rememberRunningModules(): void {
    const running = this.model.defaultManagerModules();
    if (running) this.model.rememberedHubModules = running;
  }
  applyCountsFrame(payload: string): void {
    const target = this.countsAuthority();
    const hub = this.host.peerSessionStore(target).activeHubKey();
    if (!hub) return;
    const parsed = parseCountsFrame(payload);
    if (!parsed.valid) return;
    if (parsed.view === null) {
      const next = reduceCountsViews(target.countsViews, { event: 'arrivedEmpty', hub: hub, manager: parsed.manager });
      if (next !== target.countsViews) {
        target.countsViews = next;
        target.countsRevision++;
      }
      return;
    }
    const next = reduceCountsViews(target.countsViews, { event: 'arrived', hub: hub, manager: parsed.manager, view: parsed.view });
    if (next !== target.countsViews) {
      target.countsViews = next;
      target.countsRevision++;
      this.host.peerSessionStore(target).persistCountsViews(hub);
      this.host.notifyStatusHooks(target);
    }
  }
  // Socket handoff retains the repository, generation and scope. All readers
  // of the directory, including timers and hello dedupe, share this lifetime.
  private captureRosterOwner(): () => boolean {
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const repo = this.repository, transport = repo?.transport, epoch = repo?.sessionReadEpoch;
    return (): boolean => this.model.owns(generation, scope) && this.repository === repo &&
      repo?.transport === transport && repo?.sessionReadEpoch === epoch;
  }

  queueRefresh(background: boolean = false): void {
    const pending = this.queuedRefresh;
    if (pending && pending.current()) {
      // Keep the first deadline. An urgent push can advance a throttled
      // deadline, including while we wait for the previous read to finish.
      if (background || !pending.canWait) return;
      pending.canWait = false;
      if (this.feedTimer === -1 || pending.dueAt <= Date.now() + 100) return;
      clearTimeout(this.feedTimer);
      this.armRosterRefresh(pending, 100);
      return;
    }
    if (this.feedTimer !== -1) clearTimeout(this.feedTimer);
    let delayMs = 100;
    if (background && this.lastBackgroundRefreshAt > 0) {
      const elapsed = Date.now() - this.lastBackgroundRefreshAt;
      if (elapsed > 10000) {
        this.backgroundBurstCount = 0;
      }
      const minIntervalMs = this.backgroundBurstCount >= 6 ? 5000 : this.backgroundBurstCount >= 3 ? 2500 : 800;
      if (elapsed < minIntervalMs) {
        delayMs = Math.max(100, minIntervalMs - elapsed);
      }
    }
    const queued: QueuedRosterRefresh = { current: this.captureRosterOwner(), canWait: background, dueAt: 0 };
    this.queuedRefresh = queued;
    this.armRosterRefresh(queued, delayMs);
  }

  private armRosterRefresh(queued: QueuedRosterRefresh, delayMs: number): void {
    queued.dueAt = Date.now() + delayMs;
    const timer: number = setTimeout((): void => {
      if (this.queuedRefresh !== queued || this.feedTimer !== timer) return;
      this.feedTimer = -1;
      void this.runRosterRefresh(queued);
    }, delayMs);
    this.feedTimer = timer;
  }

  private async runRosterRefresh(queued: QueuedRosterRefresh): Promise<void> {
    try {
      // One trailing read covers every push that arrived after the in-flight
      // GET. Never join a previous route's promise, even for the same Hub.
      if (!queued.current()) return;
      if (this.refreshTask && this.refreshOwner?.()) await this.refreshTask;
      if (this.queuedRefresh !== queued || !queued.current()) return;
      this.queuedRefresh = undefined;
      if (queued.canWait && this.transcript?.readingHistory) { this.heldRefreshOwner = queued.current; return; }
      if (queued.canWait) {
        const now = Date.now();
        this.backgroundBurstCount = this.lastBackgroundRefreshAt > 0 && now - this.lastBackgroundRefreshAt <= 10000 ?
          Math.min(10, this.backgroundBurstCount + 1) : 1;
        this.lastBackgroundRefreshAt = now;
      }
      this.heldRefreshOwner = undefined;
      await this.model.refresh(queued.canWait);
    } catch (error) {
      if (queued.current()) this.host.failure(error as Error);
    } finally {
      if (this.queuedRefresh === queued) this.queuedRefresh = undefined;
    }
  }
  async refresh(directoryEvent: boolean = false): Promise<void> {
    const owner = this.refreshOwner;
    if (this.refreshTask && owner && owner()) {
      if (directoryEvent || !this.directoryRefreshOnly) return this.refreshTask;
      await this.refreshTask;
      if (owner()) await this.refresh(false);
      return;
    }
    this.directoryRefreshOnly = directoryEvent;
    this.refreshOwner = this.captureRosterOwner();
    const task = this.host.refreshCurrent(directoryEvent);
    this.refreshTask = task;
    try { await task; } finally {
      if (this.refreshTask === task) {
        this.refreshTask = undefined;
        this.refreshOwner = undefined;
      }
    }
  }
  async refreshCurrent(directoryEvent: boolean = false): Promise<void> {
    if (this.model.demo && this.demoRepository) { this.host.refreshDemo(); if (this.model.isForegroundChat()) await this.model.loadChat(this.model.selected); return; }
    if (!this.model.connected || !this.repository) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, owner = this.host.heldOwner(), heldRevision = this.host.heldRevision(scope, owner);
    const membership = new RosterMembershipRead();
    const currentRoute = this.captureRosterOwner();
    const ownsRead = (): boolean => this.model.connected && currentRoute();
    this.model.rosterMembershipRead = membership;
    let directoryDone = false, assistantDone = false;
    const retireRead = (): void => {
      if (directoryDone && assistantDone && this.model.rosterMembershipRead === membership) this.model.rosterMembershipRead = undefined;
    };
    this.model.busy = true;
    try {
      const startAssistantRev = this.host.assistantSettingsReadRev();
      const startArchiveEpoch = this.optimisticArchiveEpoch, startDeletionEpoch = this.deletionEpoch;
      const previousSessions = this.model.sessions, previousChats = this.model.conversations;
      const paged = this.model.features.includes('sessions_list');
      this.refreshStartedWithSessionsList = paged;
      const sessionsPromise = repo.sessions(paged);
      const acceptTotal = this.beginChatTotalRead();
      const assistantPromise = repo.call('/api/v1/assistant').then((snapshot: Record<string, Object>): Record<string, Object> => {
        acceptTotal(snapshot);
        if (this.model.rosterMembershipRead === membership && ownsRead() &&
            (paged || !this.model.sessionsReady || this.model.conversations.length === 0)) {
          this.landAssistantSnapshot(snapshot, true, this.host.assistantSettingsReadRev() === startAssistantRev, membership);
        }
        return snapshot;
      }).finally((): void => { assistantDone = true; retireRead(); });
      const fetched = await Promise.all([sessionsPromise, assistantPromise]);
      if (!ownsRead() || this.model.rosterMembershipRead !== membership) return;
      const sessions = fetched[0], assistant = fetched[1];
      const nowMs = Date.now();
      const dirtyEpochAtStart = this.rosterRefreshDirtyEpoch;
      const shouldFetchRoster = !directoryEvent || this.rosterRefreshDirty || !this.model.machines.length || (nowMs - this.lastRosterRefreshAt >= 30000);
      const probeSeq = (shouldFetchRoster && !directoryEvent && this.model.managers.length > 0)
        ? this.consumeFreshManagersProbe(generation, scope, repo.transport, nowMs)
        : 0;
      const canReuseProbeManagers = probeSeq > 0;
      const shouldFetchManagers = shouldFetchRoster && !canReuseProbeManagers &&
        (this.model.managers.length > 0 || this.model.features.includes('sessions_manager') || this.model.features.includes('managers'));
      const managersRequestSeq = shouldFetchManagers ? ++this.managerRosterRequestSeq : probeSeq;
      const machinesPromise: Promise<ResourceRow[] | undefined> = shouldFetchRoster ? repo.machines() : Promise.resolve(undefined);
      let fetchedRosterDefault: string | undefined = undefined;
      const managersPromise: Promise<ManagersFetchOutcome | undefined> = shouldFetchManagers
        ? repo.list('/api/v1/managers', 'managers', 'manager', false, (roster: Record<string, Object>): void => {
            fetchedRosterDefault = Wire.text(roster, 'default');
          }).then((rows: ResourceRow[]): ManagersFetchOutcome => ({
            rows: rows,
            ok: true,
            defaultId: fetchedRosterDefault
          })).catch((error: Error): ManagersFetchOutcome => {
            if (error instanceof HttpFailure && (error.status === 404 || error.status === 501)) {
              return { rows: undefined, ok: false, defaultId: undefined };
            }
            throw error;
          })
        : Promise.resolve(undefined);
      const rosterFetched = await Promise.all([machinesPromise, managersPromise]);
      if (!ownsRead() || this.model.rosterMembershipRead !== membership) return;
      const machines: ResourceRow[] = rosterFetched[0] ?? this.model.machines;
      const managersOutcome = rosterFetched[1];
      // Symmetric Lamport request ordering: commit managers only when no newer managers request
      // (from either `refreshManagerRoster()` or a later `refreshCurrent()`) has already committed.
      const managersFresh = managersRequestSeq > 0 && managersRequestSeq >= this.managerRosterCommittedSeq;
      const fetchedRows = managersOutcome?.rows;
      const applyFetchedManagers = managersFresh && managersOutcome !== undefined && managersOutcome.ok && fetchedRows !== undefined;
      if (applyFetchedManagers) {
        this.managerRosterCommittedSeq = managersRequestSeq;
      }
      const managers: ResourceRow[] = applyFetchedManagers ? fetchedRows : this.model.managers;
      const managersReadOk: boolean = applyFetchedManagers || (canReuseProbeManagers && managersFresh);
      const rosterDefault: string = (applyFetchedManagers && managersOutcome.defaultId !== undefined)
        ? managersOutcome.defaultId
        : this.model.rosterDefaultId;
      if (shouldFetchRoster) {
        if (this.rosterRefreshDirtyEpoch === dirtyEpochAtStart) {
          this.rosterRefreshDirty = false;
        }
        this.lastRosterRefreshAt = nowMs;
      }
      if (heldRevision !== this.host.heldRevision(scope, owner)) { this.host.queueRefresh(); return; }
      const rawSessions = sessions.filter((row: ResourceRow): boolean => !Wire.bool(row.readData(), 'deleted'));
      const deleted = this.deletedConversationIds(assistant);
      const visibleSessions = this.withoutDeletedSessions(rawSessions, deleted);
      const liveSessions = this.host.preserveWithdrawnQueuedSummaries(
        this.model.sessions, this.applyOptimisticArchiveState(visibleSessions)
      );
      liveSessions.forEach((row: ResourceRow): string => row.group = this.model.profile.id); machines.forEach((row: ResourceRow): string => row.group = this.model.profile.id);
      this.model.sessions = ResourceRow.reconcile(this.model.sessions, liveSessions);
      this.rosterPublicationEpoch++;
      this.model.sessionsReady = true;
      if (paged) this.hydratedRoster = currentRoute;
      this.model.machines = ResourceRow.reconcile(this.model.machines, machines);
      this.model.managers = ResourceRow.reconcile(this.model.managers, managers);
      this.model.rosterDefaultId = rosterDefault;
      if (managersReadOk) {
        this.rememberRunningModules();
        this.host.applyCountsRosterReconcile(this.activeHubKey());
      }
      if (managersReadOk && ownsRead()) {
        const carrier = this.model.managers.find((row: ResourceRow): boolean => row.id === this.host.placementReads().carrier);
        if (carrier) void this.host.placementReads().setCarrierAvailable(carrier.id, Wire.bool(carrier.readData(), UI_PLACEMENTS_FEATURE));
        this.host.updatePrivatePlacementAvailability();
      }
      if (!this.model.isDetached() && this.syncedGeneration !== generation) {
        this.syncedGeneration = generation;
        try {
          hilog.info(0x0000, 'PersonaNet', 'initial_sync_complete %{public}s', this.model.features.includes('sessions_list') ? 'paged' : 'legacy');
        } catch (_) { /* Diagnostics must not interrupt synchronization. */ }
      }
      this.host.updateSendFeedbackSessions(this.model.sessions);
      this.host.settleWithdrawnQueuedForSessions(this.model.sessions);
      this.host.notifyStatusHooks();
      this.host.reconcileHeldReceipts(owner, scope, 'session');
      this.host.publishDirectory();
      if (!this.model.isDetached()) nativeLiveView.syncFromModel(this.model).catch((): void => {});
      const beforeSelection = this.model.selected, beforeRaw = beforeSelection.raw, beforeState = beforeSelection.state;
      if (this.model.selected.kind === 'session') {
        const archived = Wire.bool(this.model.selected.readData(), 'archived');
        const selected = this.cachedSessionByTarget(this.model.target(this.model.selected)) ||
          (archived || this.model.selected.session.includes('@') ? this.model.sessionFamily(this.model.selected).find(this.model.selected) : undefined);
        if (selected) {
          if (!this.model.selected.matches(selected)) this.model.selected = selected;
          this.host.settleWithdrawnQueuedForSessions([selected]);
        }
        else if (archived) this.host.clearPendingDecisions();
        else {
          // The directory can still share this row with a detached window. Publish a new snapshot.
          const missing = beforeSelection.copy(beforeSelection.group, 'unknown');
          missing.raw = JSON.stringify(Wire.payload(['read_only'], [true]));
          if (!beforeSelection.matches(missing)) this.model.selected = missing;
          this.host.clearPendingDecisions();
        }
        this.host.reconcileMessageCopies();
      }
      const rawConversations = this.landAssistantSnapshot(assistant, false,
        this.host.assistantSettingsReadRev() === startAssistantRev, membership, deleted);
      if (Array.isArray(assistant['conversations'])) {
        this.reconcileOptimisticArchiveSnapshot(startArchiveEpoch, rawSessions, rawConversations);
        this.reconcileDeletedConversations(startDeletionEpoch, rawSessions, rawConversations);
      }
      this.host.reconcileHeldReceipts(owner, scope, 'conversation');
      const archiveNow = Date.now();
      if (!directoryEvent || this.lastArchiveIndexAt === 0 || (archiveNow - this.lastArchiveIndexAt >= 30000)) {
        this.lastArchiveIndexAt = archiveNow;
        this.indexDirectoryArchive();
      }
      if (this.model.selected.kind === 'conversation') {
        const current = this.conversationById(this.model.selected.id, this.model.selected.machine);
        if (current) this.model.selected = current;
      }
      const heldActions = this.host.heldReceipts(owner).filter((receipt: HeldActionReceipt): boolean => receipt.scope === scope)
        .map((receipt: HeldActionReceipt): Record<string, Object> => this.cachedHeldAction(receipt));
      const revision = repo.sessionListRevision;
      const stamp = revision ? JSON.stringify([generation, revision, heldRevision, heldActions.length, this.model.sidebarConfig]) : '';
      const rowsChanged = previousSessions !== this.model.sessions || previousChats !== this.model.conversations;
      const snapshotChanged = !stamp || stamp !== this.savedSnapshotStamp || rowsChanged;
      const snapshotNow = Date.now();
      const allowSnapshotWrite = snapshotChanged && (!directoryEvent || this.lastSnapshotSaveAt === 0 || (snapshotNow - this.lastSnapshotSaveAt >= 15000));
      if (allowSnapshotWrite) {
        this.savedSnapshotStamp = '';
        const snapshotEpoch = this.deletionEpoch;
        const current = (): boolean => ownsRead() && this.host.heldRevision(scope, owner) === heldRevision && this.deletionEpoch === snapshotEpoch;
        try {
          await new ChatDraftStore(this.host.local()).saveSessionSnapshot(scope, this.model.sessions, this.model.conversations, heldActions, current, this.model.sidebarConfig);
          if (current()) {
            this.savedSnapshotStamp = stamp;
            this.lastSnapshotSaveAt = Date.now();
          }
        } catch (_) { if (ownsRead()) this.model.error = 'cache_unavailable'; }
      }
      if (!ownsRead()) return;
      const sameChat = (this.model.selected.kind === 'session' || this.model.selected.kind === 'conversation') &&
        this.model.selected === beforeSelection &&
        this.model.selected.raw === beforeRaw && this.model.selected.state === beforeState;
      const subscribed = directoryEvent && sameChat && this.host.transcriptKey() === this.model.target() && this.transcript?.canDeferDirectoryRead();
      // Retained transports may refresh the directory while the window is hidden.
      // A selected route alone does not mean its new messages have been viewed.
      if (this.model.isForegroundChat() && !subscribed) await this.model.loadChat(this.model.selected);
      else if (this.model.isAppInForeground() && this.model.isChat() && (this.host.decisionsVisible() || this.host.chatVisible())) {
        const ixNow = Date.now();
        if (!directoryEvent || this.interactionsRefreshDirty || this.lastInteractionsRefreshAt === 0 || (ixNow - this.lastInteractionsRefreshAt >= 30000)) {
          this.interactionsRefreshDirty = false;
          try {
            await this.model.refreshDecisions();
            if (ownsRead()) this.lastInteractionsRefreshAt = Date.now();
          } catch (err) {
            if (ownsRead()) this.interactionsRefreshDirty = true;
            throw err as Error;
          }
        }
      } else {
        const ixNow = Date.now();
        if (!directoryEvent || this.interactionsRefreshDirty || this.lastInteractionsRefreshAt === 0 || (ixNow - this.lastInteractionsRefreshAt >= 30000)) {
          this.interactionsRefreshDirty = false;
          this.host.readInteractionSnapshot().then((): void => {
            if (ownsRead()) this.lastInteractionsRefreshAt = Date.now();
          }).catch((): void => {
            if (ownsRead()) this.interactionsRefreshDirty = true;
          });
        }
      }
      if (!ownsRead()) return;
      const listNow = Date.now();
      const todoIntervalMs = this.model.section === 5 ? 30000 : 60000;
      const shouldRefreshTodo = !directoryEvent || this.todoRefreshDirty || this.lastTodoRefreshAt === 0 || (listNow - this.lastTodoRefreshAt >= todoIntervalMs);
      if (shouldRefreshTodo) {
        this.todoRefreshDirty = false;
        this.host.refreshPhoneList('todo', repo, generation, scope, false).then((): void => {
          if (ownsRead()) this.lastTodoRefreshAt = Date.now();
        }).catch((): void => {
          if (ownsRead()) this.todoRefreshDirty = true;
        });
      }
      const inboxWasDirty = this.inboxRefreshDirty;
      const inboxIntervalMs = this.model.section === 2 ? 30000 : 60000;
      const shouldRefreshInbox = !directoryEvent || inboxWasDirty || this.lastInboxRefreshAt === 0 || (listNow - this.lastInboxRefreshAt >= inboxIntervalMs);
      if (shouldRefreshInbox) {
        this.inboxRefreshDirty = false;
        if (this.model.section === 2) {
          try {
            await this.host.refreshPhoneList('inbox', repo, generation, scope, !directoryEvent || inboxWasDirty);
            if (ownsRead()) this.lastInboxRefreshAt = Date.now();
          } catch (err) {
            if (ownsRead()) this.inboxRefreshDirty = true;
            throw err as Error;
          }
        } else if (!this.model.isDetached()) {
          this.host.refreshPhoneList('inbox', repo, generation, scope, false).then((): void => {
            if (ownsRead()) this.lastInboxRefreshAt = Date.now();
          }).catch((): void => {
            if (ownsRead()) this.inboxRefreshDirty = true;
          });
        }
      }
      if (!ownsRead()) return;
      const shouldRefreshSettings = !directoryEvent || this.settingsRefreshDirty || (listNow - this.lastSettingsRefreshAt >= 60000);
      if (shouldRefreshSettings) {
        this.settingsRefreshDirty = false;
        this.lastSettingsRefreshAt = listNow;
        this.model.refreshAgentsDisplay(repo, generation, scope).catch((): void => {});
        this.model.refreshTurnChangesSettings(repo, generation, scope).catch((): void => {});
        this.model.refreshNavigation(repo, generation, scope).catch((): void => {});
        this.model.refreshTodayTokens(repo, generation, scope).catch((): void => {});
      }
    } catch (error) { if (ownsRead()) this.host.failure(error as Error); }
    finally {
      // Closing a route can retire this result without starting another
      // request. Release only our own indicator, independently of publishing.
      const latest = this.model.rosterMembershipRead === membership;
      directoryDone = true; retireRead();
      if (latest) this.model.busy = false;
      if (latest && ownsRead()) { this.host.publishDirectory(); this.host.syncSideViews(); }
    }
  }
  private syncViewsAgentsDisplay(profileId: string, supported: boolean, enabled: boolean, keepSeenSupported: boolean = this.model.keepSeenUnreadSupported, keepSeen: boolean = this.model.keepSeenUnread): void {
    for (const view of this.host.views().values()) {
      if (view.profile.id === profileId && !this.host.retired(view)) {
        view.agentsDisplaySupported = supported;
        view.useHerdrTabName = enabled;
        view.keepSeenUnreadSupported = keepSeenSupported;
        view.keepSeenUnread = keepSeen;
      }
    }
  }
  anyDisplaySettingSaving(): boolean {
    return this.model.agentsDisplaySaving || this.model.hideAgentIntroducedUnreadSaving || this.model.unreadQuietSaving;
  }
  unreadQuietDisplayStateView(): UnreadQuietDisplayState {
    return {
      hideBackgroundUnreadSupported: this.model.hideBackgroundUnreadSupported,
      hideBackgroundUnread: this.model.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: this.model.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: this.model.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: this.model.unreadQuietOriginsSupported,
      unreadQuietOrigins: this.model.unreadQuietOrigins,
      unreadQuietPrefixesSupported: this.model.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: this.model.unreadQuietPrefixes,
      unreadSettleHoursSupported: this.model.unreadSettleHoursSupported,
      unreadSettleHours: this.model.unreadSettleHours
    };
  }
  private applyHideAgentIntroduced(profileId: string, supported: boolean, enabled: boolean): void {
    if (profileId !== this.model.profile.id) return;
    this.model.hideAgentIntroducedUnreadSupported = supported;
    this.model.broadHideAgentIntroducedUnread = enabled;
    const effective = isAnyQuietUnreadActiveState(this.unreadQuietDisplayStateView(), enabled);
    this.model.hideAgentIntroducedUnread = effective;
    for (const v of this.host.views().values()) if (v.profile.id === profileId && !this.host.retired(v)) {
      v.hideAgentIntroducedUnreadSupported = supported;
      v.broadHideAgentIntroducedUnread = enabled;
      v.hideAgentIntroducedUnread = effective;
    }
  }
  unreadQuietDisplayState(): UnreadQuietDisplayState {
    return copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
  }
  hasSelectiveUnreadRules(): boolean {
    return hasSelectiveUnreadRulesState(this.unreadQuietDisplayStateView());
  }
  isSelectiveOnlyUnread(): boolean {
    return isSelectiveOnlyUnreadState(this.unreadQuietDisplayStateView(), this.model.broadHideAgentIntroducedUnread);
  }
  hasAnyQuietUnreadActive(): boolean {
    return isAnyQuietUnreadActiveState(this.unreadQuietDisplayStateView(), this.model.broadHideAgentIntroducedUnread);
  }
  hasAnyUnreadQuietSettingsSupported(): boolean {
    return this.model.hideBackgroundUnreadSupported ||
      this.model.hideRoutineTaskUnreadSupported ||
      this.model.unreadQuietOriginsSupported ||
      this.model.unreadQuietPrefixesSupported ||
      this.model.unreadSettleHoursSupported;
  }
  private resetUnreadQuietState(): void {
    const empty = emptyUnreadQuietDisplayState();
    this.model.broadHideAgentIntroducedUnread = false;
    this.model.hideAgentIntroducedUnread = false;
    this.model.hideBackgroundUnreadSupported = empty.hideBackgroundUnreadSupported;
    this.model.hideBackgroundUnread = empty.hideBackgroundUnread;
    this.model.hideRoutineTaskUnreadSupported = empty.hideRoutineTaskUnreadSupported;
    this.model.hideRoutineTaskUnread = empty.hideRoutineTaskUnread;
    this.model.unreadQuietOriginsSupported = empty.unreadQuietOriginsSupported;
    this.model.unreadQuietOrigins = [];
    this.model.unreadQuietPrefixesSupported = empty.unreadQuietPrefixesSupported;
    this.model.unreadQuietPrefixes = [];
    this.model.unreadSettleHoursSupported = empty.unreadSettleHoursSupported;
    this.model.unreadSettleHours = 0;
    this.model.agentsDisplaySaving = false;
    this.model.hideAgentIntroducedUnreadSaving = false;
    this.model.unreadQuietSaving = false;
    this.agentsDisplaySaveSeq++;
    this.hideAgentIntroducedSaveSeq++;
    this.unreadQuietSaveSeq++;
  }
  applyUnreadQuietState(profileId: string, next: UnreadQuietDisplayState): void {
    if (profileId !== this.model.profile.id) return;
    this.model.hideBackgroundUnreadSupported = next.hideBackgroundUnreadSupported;
    this.model.hideBackgroundUnread = next.hideBackgroundUnread;
    this.model.hideRoutineTaskUnreadSupported = next.hideRoutineTaskUnreadSupported;
    this.model.hideRoutineTaskUnread = next.hideRoutineTaskUnread;
    this.model.unreadQuietOriginsSupported = next.unreadQuietOriginsSupported;
    this.model.unreadQuietOrigins = next.unreadQuietOrigins.slice();
    this.model.unreadQuietPrefixesSupported = next.unreadQuietPrefixesSupported;
    this.model.unreadQuietPrefixes = next.unreadQuietPrefixes.slice();
    this.model.unreadSettleHoursSupported = next.unreadSettleHoursSupported;
    this.model.unreadSettleHours = next.unreadSettleHours;
    const effective = isAnyQuietUnreadActiveState(next, this.model.broadHideAgentIntroducedUnread);
    this.model.hideAgentIntroducedUnread = effective;
    for (const v of this.host.views().values()) {
      if (v.profile.id === profileId && !this.host.retired(v)) {
        v.hideBackgroundUnreadSupported = next.hideBackgroundUnreadSupported;
        v.hideBackgroundUnread = next.hideBackgroundUnread;
        v.hideRoutineTaskUnreadSupported = next.hideRoutineTaskUnreadSupported;
        v.hideRoutineTaskUnread = next.hideRoutineTaskUnread;
        v.unreadQuietOriginsSupported = next.unreadQuietOriginsSupported;
        v.unreadQuietOrigins = next.unreadQuietOrigins.slice();
        v.unreadQuietPrefixesSupported = next.unreadQuietPrefixesSupported;
        v.unreadQuietPrefixes = next.unreadQuietPrefixes.slice();
        v.unreadSettleHoursSupported = next.unreadSettleHoursSupported;
        v.unreadSettleHours = next.unreadSettleHours;
        v.hideAgentIntroducedUnread = effective;
      }
    }
  }
  private syncViewsBotmuxDisplayMode(profileId: string, mode: BotmuxDisplayMode): void {
    for (const view of this.host.views().values()) {
      if (view.profile.id === profileId && !this.host.retired(view)) {
        this.host.peerSessionStore(view).botmuxDisplayModeRevision++;
        view.botmuxDisplayMode = mode;
      }
    }
  }
  private syncViewsShowBotmux(profileId: string, supported: boolean, showBotmux: boolean, ownerUnionId?: string): void {
    for (const view of this.host.views().values()) {
      if (view.profile.id === profileId && !this.host.retired(view)) {
        view.showBotmuxSupported = supported;
        view.showBotmux = showBotmux;
        view.botmuxOwnerUnionId = ownerUnionId;
      }
    }
  }
  private syncViewsTurnChanges(profileId: string): void {
    for (const view of this.host.views().values()) {
      if (view.profile.id === profileId && !this.host.retired(view)) {
        const prev = view.turnChangesShown;
        view.turnChangesShown = this.model.turnChangesShown;
        view.turnChangesConfigured = this.model.turnChangesConfigured;
        view.turnChangesCanWrite = this.model.turnChangesCanWrite;
        view.turnChangesUnsupported = this.model.turnChangesUnsupported;
        view.turnChangesError = this.model.turnChangesError;
        if (prev !== view.turnChangesShown && this.host.renderedMessages(view).length > 0) {
          this.host.publishMessages(view);
        }
      }
    }
  }
  persistAgentsDisplayCache(profileId: string): Promise<void> {
    if (this.model.demo) return Promise.resolve();
    const k: string[] = [], v: Object[] = [];
    if (this.model.agentsDisplaySupported) { k.push('use_herdr_tab_name'); v.push(this.model.useHerdrTabName); }
    if (this.model.keepSeenUnreadSupported) { k.push('keep_seen_unread'); v.push(this.model.keepSeenUnread); }
    if (this.model.hideAgentIntroducedUnreadSupported) { k.push('hide_agent_introduced_unread'); v.push(this.model.broadHideAgentIntroducedUnread); }
    if (this.model.hideBackgroundUnreadSupported) { k.push('hide_background_unread'); v.push(this.model.hideBackgroundUnread); }
    if (this.model.hideRoutineTaskUnreadSupported) { k.push('hide_routine_task_unread'); v.push(this.model.hideRoutineTaskUnread); }
    if (this.model.unreadQuietOriginsSupported) { k.push('unread_quiet_origins'); v.push(this.model.unreadQuietOrigins.slice()); }
    if (this.model.unreadQuietPrefixesSupported) { k.push('unread_quiet_prefixes'); v.push(this.model.unreadQuietPrefixes.slice()); }
    if (this.model.unreadSettleHoursSupported) { k.push('unread_settle_hours'); v.push(this.model.unreadSettleHours); }
    if (this.model.showBotmuxSupported) { k.push('show_botmux'); v.push(this.model.showBotmux); }
    if (this.model.turnChangesShown !== null && !this.model.turnChangesUnsupported) { k.push('turn_changes_shown'); v.push(this.model.turnChangesShown === true); }
    return this.host.local().put(this.host.agentsDisplayKey(profileId), k.length ? JSON.stringify(Wire.payload(k, v)) : '{}').catch((): void => {});
  }
  dismissAgentIntroducedUnreadHint(): void { this.model.agentIntroducedUnreadHintDismissed = true; this.host.local().put('agents-introduced-unread-hint-dismissed', '1').catch((): void => {}); }

  async refreshNavigation(repo: HubRepository, generation: number, scope: string): Promise<void> {
    const seqAtStart = this.navEditSequence;
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo && this.navEditSequence === seqAtStart;
    if (this.model.demo || !current()) return;
    if (this.navPendingUpload) {
      const pages = this.model.sidebarPagesConfig();
      const hasVisibilityPending = this.navSidebarEnabledPendingUpload || this.navSidebarOmittedPendingUpload;
      const sendPages = this.navPagesPendingUpload || (!this.navStartPendingUpload && !hasVisibilityPending);
      const sendEnabled = this.navSidebarEnabledPendingUpload && this.model.supportsSidebarVisibilityV2();
      const sendOmitted = this.navSidebarOmittedPendingUpload && this.model.supportsSidebarVisibility();
      try {
        const patch: Record<string, Object> = buildNavigationPutPayload({
          pages: sendPages ? pages : undefined,
          start: this.navStartPendingUpload ? this.model.startPageKey : (this.model.startPageKey || undefined),
          sidebar_enabled: sendEnabled ? this.model.sidebarEnabled() : undefined,
          sidebar_omitted: sendOmitted ? this.model.sidebarOmitted() : undefined
        }, Wire.parse(this.model.sidebarConfig), this.model.supportsSidebarVisibility());
        const pushed = await repo.call('/api/v1/navigation', 'PUT', patch, '', current);
        if (!current()) return;
        this.clearPendingNavigationUpload();
        this.model.applyNavigationConfig(pushed, true);
        return;
      } catch (error) {
        if (!current()) return;
        if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
          this.clearPendingNavigationUpload();
          this.model.navigationSyncStatus = 'localOnly';
          return;
        }
        if (error instanceof HttpFailure && error.status === 403) {
          this.clearPendingNavigationUpload();
          this.model.navigationSyncStatus = 'readOnly';
        }
      }
    }
    try {
      const result = await repo.call('/api/v1/navigation');
      if (!current() || this.navPendingUpload) return;
      this.model.applyNavigationConfig(result, true);
    } catch (error) {
      if (!current()) return;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.model.navigationSyncStatus = 'localOnly';
      } else if (error instanceof HttpFailure && error.status === 403) {
        this.model.navigationSyncStatus = 'readOnly';
      }
      /* Older hubs omit /api/v1/navigation; leave existing page visibility untouched. */
    }
  }
  async refreshTodayTokens(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.todayTokensRefreshing || !this.model.connected) return;
    const tokenEpoch = ++this.todayTokensEpoch;
    this.todayTokensRefreshing = true;
    try {
      let total = 0;
      try {
        const rawDays = await repo.call('/api/v1/usage/days?days=2');
        if (!this.model.owns(generation, scope) || this.repository !== repo) return;
        total = todayTokensFromUsageDays(rawDays, Date.now());
      } catch (_) {
        total = 0;
      }
      if (total <= 0) {
        try {
          const rawMetrics = await repo.call('/api/v1/metrics');
          if (!this.model.owns(generation, scope) || this.repository !== repo) return;
          total = todayTokensFromMetrics(rawMetrics);
        } catch (_) {}
      }
      if (!this.model.owns(generation, scope) || this.repository !== repo) return;
      if (total !== this.model.todayTokens) {
        this.model.todayTokens = total;
        if (this.context && !this.model.isDetached() && this.model.ready) {
          scheduleWidgetSnapshotSync(this.context, this.model);
        }
      }
    } finally {
      if (tokenEpoch === this.todayTokensEpoch) {
        this.todayTokensRefreshing = false;
      }
    }
  }
  async refreshAgentsDisplay(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.model.agentsDisplaySaving || this.model.hideAgentIntroducedUnreadSaving || this.model.unreadQuietSaving) return;
    const rev = this.agentsDisplayRevision;
    try {
      const result = await repo.call('/api/v1/agents/display-settings');
      if (!this.model.owns(generation, scope) || rev !== this.agentsDisplayRevision || this.model.agentsDisplaySaving || this.model.hideAgentIntroducedUnreadSaving || this.model.unreadQuietSaving) return;
      const keepSupported = typeof result['keep_seen_unread'] === 'boolean';
      const keepEnabled = keepSupported ? result['keep_seen_unread'] === true : false;
      this.model.keepSeenUnreadSupported = keepSupported;
      this.model.keepSeenUnread = keepEnabled;
      if (typeof result['use_herdr_tab_name'] === 'boolean') {
        const enabled = result['use_herdr_tab_name'] === true;
        this.model.agentsDisplaySupported = true;
        this.model.useHerdrTabName = enabled;
        this.syncViewsAgentsDisplay(this.model.profile.id, true, enabled, keepSupported, keepEnabled);
      } else {
        this.model.agentsDisplaySupported = false;
        this.model.useHerdrTabName = false;
        this.syncViewsAgentsDisplay(this.model.profile.id, false, false, keepSupported, keepEnabled);
      }
      const parsedDisplay = parseAgentsDisplaySettings(result);
      this.model.showBotmuxSupported = parsedDisplay.showBotmuxSupported;
      this.model.showBotmux = parsedDisplay.showBotmux;
      this.model.botmuxOwnerUnionId = parsedDisplay.botmuxOwnerUnionId;
      this.syncViewsShowBotmux(this.model.profile.id, this.model.showBotmuxSupported, this.model.showBotmux, this.model.botmuxOwnerUnionId);
      const hasHide = typeof result['hide_agent_introduced_unread'] === 'boolean';
      this.applyHideAgentIntroduced(this.model.profile.id, hasHide, hasHide && result['hide_agent_introduced_unread'] === true);
      this.applyUnreadQuietState(this.model.profile.id, parseUnreadQuietDisplayState(result));
      if (this.model.showBotmuxSupported) this.host.publishDirectory();
      this.host.persistAgentsDisplayCache(this.model.profile.id);
    } catch (error) {
      if (error instanceof HttpFailure && [404, 501].includes(error.status) && this.model.owns(generation, scope) && rev === this.agentsDisplayRevision) {
        this.model.agentsDisplaySupported = false;
        this.model.useHerdrTabName = false;
        this.model.keepSeenUnreadSupported = false;
        this.model.keepSeenUnread = false;
        this.model.showBotmuxSupported = false;
        this.model.showBotmux = true;
        this.model.botmuxOwnerUnionId = undefined;
        this.syncViewsAgentsDisplay(this.model.profile.id, false, false, false, false);
        this.syncViewsShowBotmux(this.model.profile.id, false, true, undefined);
        this.applyHideAgentIntroduced(this.model.profile.id, false, false);
        this.applyUnreadQuietState(this.model.profile.id, emptyUnreadQuietDisplayState());
        void this.host.persistAgentsDisplayCache(this.model.profile.id);
        this.host.publishDirectory();
      }
    }
  }
  async setUseHerdrTabName(enabled: boolean): Promise<boolean> {
    if (this.model.demo || !this.model.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const previous = this.model.useHerdrTabName;
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.agentsDisplaySaveSeq;
    this.model.agentsDisplaySaving = true;
    this.model.useHerdrTabName = enabled;
    this.syncViewsAgentsDisplay(profileId, true, enabled, this.model.keepSeenUnreadSupported, this.model.keepSeenUnread);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['use_herdr_tab_name'], [enabled]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const acknowledged = typeof result['use_herdr_tab_name'] === 'boolean' ? result['use_herdr_tab_name'] === true : enabled;
      this.model.agentsDisplaySupported = true;
      this.model.useHerdrTabName = acknowledged;
      this.syncViewsAgentsDisplay(profileId, true, acknowledged, this.model.keepSeenUnreadSupported, this.model.keepSeenUnread);
      await this.host.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.model.useHerdrTabName = previous;
        this.syncViewsAgentsDisplay(profileId, true, previous, this.model.keepSeenUnreadSupported, this.model.keepSeenUnread);
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.agentsDisplaySaveSeq) this.model.agentsDisplaySaving = false;
    }
  }
  async setKeepSeenUnread(enabled: boolean): Promise<boolean> {
    if ((!this.model.connected && !this.model.demo) || !this.repository || !this.model.keepSeenUnreadSupported || this.anyDisplaySettingSaving()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const previous = this.model.keepSeenUnread;
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.agentsDisplaySaveSeq;
    this.model.agentsDisplaySaving = true;
    this.model.keepSeenUnread = enabled;
    this.syncViewsAgentsDisplay(profileId, this.model.agentsDisplaySupported, this.model.useHerdrTabName, true, enabled);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['keep_seen_unread'], [enabled]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const acknowledged = typeof result['keep_seen_unread'] === 'boolean' ? result['keep_seen_unread'] === true : enabled;
      this.model.keepSeenUnreadSupported = true;
      this.model.keepSeenUnread = acknowledged;
      this.syncViewsAgentsDisplay(profileId, this.model.agentsDisplaySupported, this.model.useHerdrTabName, true, acknowledged);
      await this.host.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.model.keepSeenUnread = previous;
        this.syncViewsAgentsDisplay(profileId, this.model.agentsDisplaySupported, this.model.useHerdrTabName, true, previous);
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.agentsDisplaySaveSeq) this.model.agentsDisplaySaving = false;
    }
  }
  async setHideAgentIntroducedUnread(enabled: boolean): Promise<boolean> {
    if (this.model.demo || !this.model.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id, rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.hideAgentIntroducedSaveSeq;
    this.model.hideAgentIntroducedUnreadSaving = true;
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['hide_agent_introduced_unread'], [enabled]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const ack = typeof result['hide_agent_introduced_unread'] === 'boolean' ? result['hide_agent_introduced_unread'] === true : enabled;
      this.applyHideAgentIntroduced(profileId, true, ack);
      this.host.publishDirectory();
      await this.host.persistAgentsDisplayCache(profileId);
      return this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision;
    } catch (error) {
      if (this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) this.host.failure(error as Error);
      return false;
    } finally {
      if (saveSeq === this.hideAgentIntroducedSaveSeq) this.model.hideAgentIntroducedUnreadSaving = false;
    }
  }
  private withoutQuietFieldSupport(base: UnreadQuietDisplayState, field: string): UnreadQuietDisplayState {
    const next = copyUnreadQuietDisplayState(base);
    return {
      hideBackgroundUnreadSupported: field === 'hide_background_unread' ? false : next.hideBackgroundUnreadSupported,
      hideBackgroundUnread: field === 'hide_background_unread' ? false : next.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: field === 'hide_routine_task_unread' ? false : next.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: field === 'hide_routine_task_unread' ? false : next.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: field === 'unread_quiet_origins' ? false : next.unreadQuietOriginsSupported,
      unreadQuietOrigins: field === 'unread_quiet_origins' ? [] : next.unreadQuietOrigins,
      unreadQuietPrefixesSupported: field === 'unread_quiet_prefixes' ? false : next.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: field === 'unread_quiet_prefixes' ? [] : next.unreadQuietPrefixes,
      unreadSettleHoursSupported: field === 'unread_settle_hours' ? false : next.unreadSettleHoursSupported,
      unreadSettleHours: field === 'unread_settle_hours' ? 0 : next.unreadSettleHours
    };
  }
  private async saveUnreadQuietSetting(field: string, value: Object, optimistic: UnreadQuietDisplayState): Promise<boolean> {
    if (this.model.demo || !this.model.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const previous = this.model.unreadQuietDisplayState();
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.unreadQuietSaveSeq;
    let shouldRefresh = false;
    let serverApplied = false;
    this.model.unreadQuietSaving = true;
    this.applyUnreadQuietState(profileId, optimistic);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload([field], [value]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const ack = parseUnreadQuietDisplayState(result);
      if (!hasAckForQuietField(ack, field)) {
        // Do not persist an unconfirmed optimistic value if the hub omitted the target field.
        this.applyUnreadQuietState(profileId, this.withoutQuietFieldSupport(previous, field));
        this.host.publishDirectory();
        serverApplied = true;
        await this.host.persistAgentsDisplayCache(profileId).catch((): void => {});
        shouldRefresh = true;
        return false;
      }
      const merged: UnreadQuietDisplayState = {
        hideBackgroundUnreadSupported: ack.hideBackgroundUnreadSupported || optimistic.hideBackgroundUnreadSupported,
        hideBackgroundUnread: ack.hideBackgroundUnreadSupported ? ack.hideBackgroundUnread : optimistic.hideBackgroundUnread,
        hideRoutineTaskUnreadSupported: ack.hideRoutineTaskUnreadSupported || optimistic.hideRoutineTaskUnreadSupported,
        hideRoutineTaskUnread: ack.hideRoutineTaskUnreadSupported ? ack.hideRoutineTaskUnread : optimistic.hideRoutineTaskUnread,
        unreadQuietOriginsSupported: ack.unreadQuietOriginsSupported || optimistic.unreadQuietOriginsSupported,
        unreadQuietOrigins: ack.unreadQuietOriginsSupported ? ack.unreadQuietOrigins : optimistic.unreadQuietOrigins.slice(),
        unreadQuietPrefixesSupported: ack.unreadQuietPrefixesSupported || optimistic.unreadQuietPrefixesSupported,
        unreadQuietPrefixes: ack.unreadQuietPrefixesSupported ? ack.unreadQuietPrefixes : optimistic.unreadQuietPrefixes.slice(),
        unreadSettleHoursSupported: ack.unreadSettleHoursSupported || optimistic.unreadSettleHoursSupported,
        unreadSettleHours: ack.unreadSettleHoursSupported ? ack.unreadSettleHours : optimistic.unreadSettleHours
      };
      this.applyUnreadQuietState(profileId, merged);
      this.host.publishDirectory();
      serverApplied = true;
      await this.host.persistAgentsDisplayCache(profileId).catch((): void => {});
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      shouldRefresh = true;
      // Verify raw wire acknowledgement before lossy display normalization while retaining authoritative display state.
      return doesRawAckMatchQuietField(result, field, value);
    } catch (error) {
      if (!serverApplied && this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.applyUnreadQuietState(profileId, previous);
        this.host.publishDirectory();
        void this.host.persistAgentsDisplayCache(profileId).catch((): void => {});
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.unreadQuietSaveSeq) this.model.unreadQuietSaving = false;
      if (shouldRefresh && this.model.owns(generation, scope) && this.repository === repo) {
        this.model.refresh().catch((): void => {});
      }
    }
  }
  async setHideBackgroundUnread(enabled: boolean): Promise<boolean> {
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('hide_background_unread', enabled, {
      hideBackgroundUnreadSupported: true,
      hideBackgroundUnread: enabled,
      hideRoutineTaskUnreadSupported: cur.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: cur.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: cur.unreadQuietOriginsSupported,
      unreadQuietOrigins: cur.unreadQuietOrigins,
      unreadQuietPrefixesSupported: cur.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: cur.unreadQuietPrefixes,
      unreadSettleHoursSupported: cur.unreadSettleHoursSupported,
      unreadSettleHours: cur.unreadSettleHours
    });
  }
  async setHideRoutineTaskUnread(enabled: boolean): Promise<boolean> {
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('hide_routine_task_unread', enabled, {
      hideBackgroundUnreadSupported: cur.hideBackgroundUnreadSupported,
      hideBackgroundUnread: cur.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: true,
      hideRoutineTaskUnread: enabled,
      unreadQuietOriginsSupported: cur.unreadQuietOriginsSupported,
      unreadQuietOrigins: cur.unreadQuietOrigins,
      unreadQuietPrefixesSupported: cur.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: cur.unreadQuietPrefixes,
      unreadSettleHoursSupported: cur.unreadSettleHoursSupported,
      unreadSettleHours: cur.unreadSettleHours
    });
  }
  async setUnreadQuietOrigins(origins: string[]): Promise<boolean> {
    const uniqueInput = new Set<string>(origins);
    const clean = UNREAD_QUIET_ORIGINS.filter((item: string): boolean => uniqueInput.has(item));
    if (clean.length !== uniqueInput.size) return false;
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('unread_quiet_origins', clean, {
      hideBackgroundUnreadSupported: cur.hideBackgroundUnreadSupported,
      hideBackgroundUnread: cur.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: cur.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: cur.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: true,
      unreadQuietOrigins: clean.slice(),
      unreadQuietPrefixesSupported: cur.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: cur.unreadQuietPrefixes,
      unreadSettleHoursSupported: cur.unreadSettleHoursSupported,
      unreadSettleHours: cur.unreadSettleHours
    });
  }
  async setUnreadQuietPrefixes(prefixes: string[]): Promise<boolean> {
    const clean: string[] = [];
    const seen = new Set<string>();
    for (let i = 0; i < prefixes.length; i++) {
      const trimmed = (prefixes[i] || '').trim();
      if (!trimmed) continue;
      if (CONTROL_CHAR_REGEX.test(trimmed)) return false;
      if (Array.from(trimmed).length > MAX_UNREAD_QUIET_PREFIX_RUNES) return false;
      if (!seen.has(trimmed)) {
        if (clean.length >= MAX_UNREAD_QUIET_PREFIXES) return false;
        seen.add(trimmed);
        clean.push(trimmed);
      }
    }
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('unread_quiet_prefixes', clean, {
      hideBackgroundUnreadSupported: cur.hideBackgroundUnreadSupported,
      hideBackgroundUnread: cur.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: cur.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: cur.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: cur.unreadQuietOriginsSupported,
      unreadQuietOrigins: cur.unreadQuietOrigins,
      unreadQuietPrefixesSupported: true,
      unreadQuietPrefixes: clean.slice(),
      unreadSettleHoursSupported: cur.unreadSettleHoursSupported,
      unreadSettleHours: cur.unreadSettleHours
    });
  }
  async setUnreadSettleHours(hours: number): Promise<boolean> {
    if (!isValidUnreadSettleHours(hours)) return false;
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('unread_settle_hours', hours, {
      hideBackgroundUnreadSupported: cur.hideBackgroundUnreadSupported,
      hideBackgroundUnread: cur.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: cur.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: cur.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: cur.unreadQuietOriginsSupported,
      unreadQuietOrigins: cur.unreadQuietOrigins,
      unreadQuietPrefixesSupported: cur.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: cur.unreadQuietPrefixes,
      unreadSettleHoursSupported: true,
      unreadSettleHours: hours
    });
  }
  private landAssistantSnapshot(assistant: Record<string, Object>, immediate: boolean, applySettings: boolean,
    membership: RosterMembershipRead, deleted: Set<string> = this.deletedConversationIds(assistant)): ResourceRow[] {
    if (applySettings) {
      let settings = assistant;
      for (const id of deleted) settings = removeConversationFromSidebarConfig(settings, id);
      this.model.acceptSidebarConfig(settings);
      this.model.acceptAssistantSettings(settings, false, true);
      this.model.acceptConversationOrder(settings, true);
    }
    this.model.mainId = Wire.text(assistant, 'main');
    this.model.mainMachineId = Wire.text(assistant, 'main_machine_id', Wire.text(assistant, 'machine_id'));
    const conversations = Wire.rows(assistant, 'conversations')
      .filter((data: Record<string, Object>): boolean => !Wire.bool(data, 'deleted'))
      .map((data: Record<string, Object>): ResourceRow => {
        const row = ResourceRow.from(data, 'conversation'); row.group = this.model.profile.id; row.manager = this.model.profile.manager;
        if (!row.machine) row.machine = Wire.text(assistant, 'machine_id');
        if (!row.session) row.session = row.id;
        return membership.apply(this.model.profile.id, this.model.profile.manager || this.model.rosterDefaultId, row);
      });
    let visible = conversations;
    if (deleted.size) {
      const isDeleted = this.deletedRowMatcher(deleted);
      visible = conversations.filter((row: ResourceRow): boolean => !isDeleted(row));
    }
    if (immediate && visible.length === 0 && this.model.conversations.length > 0) return conversations;
    this.model.conversations = ResourceRow.reconcile(this.model.conversations, this.applyOptimisticArchiveState(visible));
    membership.publishedRows(this.model.conversations);
    return conversations;
  }
  isHydratingSessionList(): boolean {
    return !!this.helloHydrationPromise && this.helloHydrationOwner?.() === true;
  }

  async hydrateSessionListAfterHello(generation: number, scope: string): Promise<void> {
    if (!this.model.owns(generation, scope)) return;
    const paged = this.model.features.includes('sessions_list');
    if (!paged) {
      await this.model.refresh();
      return;
    }
    if (this.hydratedRoster?.()) return;
    if (this.helloHydrationPromise && this.helloHydrationOwner?.()) return this.helloHydrationPromise;
    const current = this.captureRosterOwner();
    const task = (async (): Promise<void> => {
      if (this.refreshTask && this.refreshOwner?.() && !this.refreshStartedWithSessionsList) {
        await this.refreshTask;
      }
      if (!current() || !this.model.connected) return;
      await this.model.refresh();
    })();
    this.helloHydrationOwner = current;
    this.helloHydrationPromise = task;
    try {
      await task;
    } finally {
      if (this.helloHydrationPromise === task) {
        this.helloHydrationPromise = undefined;
        this.helloHydrationOwner = undefined;
      }
    }
  }
  async loadBotmuxDisplayMode(): Promise<void> {
    const rev = this.botmuxDisplayModeRevision;
    try {
      const saved = await this.host.local().get(BOTMUX_DISPLAY_MODE_KEY);
      if (rev === this.botmuxDisplayModeRevision && saved) {
        this.model.botmuxDisplayMode = normalizeBotmuxDisplayMode(saved);
      }
    } catch (_) {}
  }
  async setBotmuxDisplayMode(mode: BotmuxDisplayMode): Promise<void> {
    const next = normalizeBotmuxDisplayMode(mode);
    this.botmuxDisplayModeRevision++;
    this.model.botmuxDisplayMode = next;
    this.syncViewsBotmuxDisplayMode(this.model.profile.id, next);
    await this.host.local().put(BOTMUX_DISPLAY_MODE_KEY, next).catch((): void => {});
  }
  async setShowBotmux(enabled: boolean): Promise<boolean> {
    if (this.model.demo || !this.model.connected || !this.repository || this.model.agentsDisplaySaving) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const previous = this.model.showBotmux;
    const rev = ++this.agentsDisplayRevision;
    this.model.agentsDisplaySaving = true;
    this.model.showBotmux = enabled;
    this.syncViewsShowBotmux(profileId, this.model.showBotmuxSupported, enabled, this.model.botmuxOwnerUnionId);
    this.host.publishDirectory();
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['show_botmux'], [enabled]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const parsed = parseAgentsDisplaySettings(result);
      this.model.showBotmuxSupported = parsed.showBotmuxSupported || true;
      this.model.showBotmux = parsed.showBotmuxSupported ? parsed.showBotmux : enabled;
      if (parsed.botmuxOwnerUnionId !== undefined) this.model.botmuxOwnerUnionId = parsed.botmuxOwnerUnionId;
      this.syncViewsShowBotmux(profileId, this.model.showBotmuxSupported, this.model.showBotmux, this.model.botmuxOwnerUnionId);
      this.host.publishDirectory();
      await this.host.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.model.showBotmux = previous;
        this.syncViewsShowBotmux(profileId, this.model.showBotmuxSupported, previous, this.model.botmuxOwnerUnionId);
        this.host.publishDirectory();
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (this.model.owns(generation, scope) && rev === this.agentsDisplayRevision) this.model.agentsDisplaySaving = false;
    }
  }
  showsTurnChanges(): boolean {
    const row = this.sessionRow();
    const data: Record<string, Object> = row.kind ? row.readData() : Wire.parse('{}');
    return canShowTurnChangesCard(
      this.model.turnChangesShown,
      this.model.demo,
      this.model.selected.kind,
      Wire.bool(data, 'assistant'),
      Wire.text(data, 'source_kind'),
      this.model.selected.session || this.model.selected.id
    );
  }
  async refreshTurnChangesSettings(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.model.demo || this.model.turnChangesSaving || !this.model.owns(generation, scope)) return;
    const rev = this.turnChangesRevision;
    try {
      const result = await repo.call(TURN_CHANGES_SETTINGS_PATH);
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision || this.model.turnChangesSaving) return;
      const parsed = parseTurnChangesSettings(result);
      if (!parsed) return;
      const prev = this.model.turnChangesShown;
      this.model.turnChangesShown = parsed.shown;
      this.model.turnChangesConfigured = parsed.configured;
      this.model.turnChangesCanWrite = parsed.canWrite;
      this.model.turnChangesUnsupported = false;
      if (this.turnChangesPendingWrite === undefined) this.model.turnChangesError = '';
      if (prev !== this.model.turnChangesShown) this.host.publishMessages();
      this.syncViewsTurnChanges(this.model.profile.id);
      await this.host.persistAgentsDisplayCache(this.model.profile.id);
    } catch (error) {
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision || this.model.turnChangesSaving) return;
      if (error instanceof HttpFailure && isTurnChangesUnsupportedStatus(error.status)) {
        const prev = this.model.turnChangesShown;
        this.model.turnChangesShown = null;
        this.model.turnChangesConfigured = false;
        this.model.turnChangesCanWrite = false;
        this.model.turnChangesUnsupported = true;
        this.turnChangesPendingWrite = undefined;
        this.model.turnChangesError = '';
        if (prev !== null) this.host.publishMessages();
        this.syncViewsTurnChanges(this.model.profile.id);
        await this.host.persistAgentsDisplayCache(this.model.profile.id);
      }
    }
  }
  async setTurnChangesShown(enabled: boolean): Promise<boolean> {
    if (this.model.demo || this.model.turnChangesSaving || this.model.turnChangesUnsupported || !this.model.turnChangesCanWrite) return false;
    if (!this.model.connected || !this.repository) {
      this.turnChangesPendingWrite = enabled;
      this.model.turnChangesError = 'offline';
      this.syncViewsTurnChanges(this.model.profile.id);
      return false;
    }
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const rev = ++this.turnChangesRevision;
    const previous = this.model.turnChangesShown;
    this.model.turnChangesSaving = true;
    this.model.turnChangesError = '';
    this.turnChangesPendingWrite = enabled;
    try {
      const result = await repo.call(TURN_CHANGES_SETTINGS_PATH, 'PUT', buildTurnChangesSettingsPayload(enabled));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision) return false;
      const parsed = parseTurnChangesSettings(result);
      const nextShown = parsed ? parsed.shown : enabled;
      this.model.turnChangesShown = nextShown;
      this.model.turnChangesConfigured = parsed ? parsed.configured : true;
      this.model.turnChangesCanWrite = parsed ? parsed.canWrite : true;
      this.model.turnChangesUnsupported = false;
      this.turnChangesPendingWrite = undefined;
      this.model.turnChangesError = '';
      if (previous !== nextShown) this.host.publishMessages();
      this.syncViewsTurnChanges(profileId);
      await this.host.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision) return false;
      if (error instanceof HttpFailure && isTurnChangesUnsupportedStatus(error.status)) {
        this.model.turnChangesShown = null;
        this.model.turnChangesConfigured = false;
        this.model.turnChangesCanWrite = false;
        this.model.turnChangesUnsupported = true;
        this.turnChangesPendingWrite = undefined;
        this.model.turnChangesError = '';
        if (previous !== null) this.host.publishMessages();
        this.syncViewsTurnChanges(profileId);
        await this.host.persistAgentsDisplayCache(profileId);
        return false;
      }
      this.model.turnChangesShown = previous;
      this.model.turnChangesError = error instanceof HttpFailure
        ? (error.status === 401 || error.status === 403 ? 'permission_denied' : (error.code || 'failed'))
        : 'failed';
      this.syncViewsTurnChanges(profileId);
      return false;
    } finally {
      if (this.model.owns(generation, scope) && rev === this.turnChangesRevision) this.model.turnChangesSaving = false;
    }
  }
  async retryTurnChanges(): Promise<boolean> {
    if (this.turnChangesPendingWrite !== undefined) return this.model.setTurnChangesShown(this.turnChangesPendingWrite);
    if (!this.repository) return false;
    this.model.turnChangesError = '';
    await this.model.refreshTurnChangesSettings(this.repository, this.model.connectionGeneration(), this.model.scope());
    return !this.model.turnChangesError;
  }
  conversationOrderScope(): string {
    return (this.model.profile.id || '') + '|' + (this.model.profile.manager || '');
  }
  private syncDisplayedConversationOrder(): void {
    this.model.conversationOrder = this.conversationArrange.shown(this.model.conversationOrderScope(), this.savedConversationOrder);
  }
  acceptConversationOrder(assistant: Record<string, Object> | undefined, fullSnapshot: boolean = false): void {
    if (!assistant) return;
    const hasField = Wire.has(assistant, 'conversation_order');
    if (!hasField && !fullSnapshot) return;
    const parsed = parseConversationOrder(assistant['conversation_order']);
    this.savedConversationOrder = parsed ?? [];
    this.syncDisplayedConversationOrder();
  }
  private arrangedConversationIds(): string[] {
    const main = this.model.mainId, mainMachine = this.model.mainMachineId, group = this.model.profile.id, manager = this.model.profile.manager;
    const open = this.model.conversations.filter((row: ResourceRow): boolean => {
      const id = row.session || row.id;
      const data = row.readData();
      return id.length > 0 && (!row.group || row.group === group) && (!row.manager || row.manager === manager) &&
        !(id === main && (!mainMachine || row.machine === mainMachine)) && !Wire.bool(data, 'archived') &&
        Wire.text(data, 'origin').trim() !== 'aside';
    });
    const timestamp = (row: ResourceRow): number => {
      const data = row.readData();
      const raw = Wire.text(data, 'updated_at', Wire.text(data, 'created_at'));
      const stamp = Date.parse(raw);
      if (!Number.isFinite(stamp)) return Number.NEGATIVE_INFINITY;
      const fraction = raw.match(/:\d{2}\.\d{3}(\d+)/);
      return stamp + (fraction ? Number('0.' + fraction[1]) : 0);
    };
    const byActivity = open.slice().sort((a: ResourceRow, b: ResourceRow): number => {
      const diff = timestamp(b) - timestamp(a);
      if (diff !== 0) return diff;
      const left = a.session || a.id, right = b.session || b.id;
      return left < right ? -1 : left > right ? 1 : 0;
    });
    return sortByConversationOrder(byActivity, this.model.conversationOrder, (row: ResourceRow): string => row.session || row.id)
      .map((row: ResourceRow): string => row.session || row.id);
  }
  async moveConversation(shown: readonly string[], fromIndex: number, toIndex: number): Promise<boolean> {
    const move = moveConversationIndices(shown, fromIndex, toIndex);
    if (!move) return false;
    const order = afterConversationMove(this.arrangedConversationIds(), this.model.conversationOrder, move.from, move.to);
    return this.model.saveConversationOrder(order);
  }
  async stepConversation(id: string, step: -1 | 1, shown: readonly string[]): Promise<boolean> {
    const order = afterConversationStep(this.arrangedConversationIds(), shown, this.model.conversationOrder, id, step);
    if (!order) return false;
    return this.model.saveConversationOrder(order);
  }
  async resetConversationOrder(): Promise<string[] | undefined> {
    const before = this.model.conversationOrder.slice();
    if (before.length === 0) return undefined;
    const ok = await this.model.saveConversationOrder([]);
    return ok ? before : undefined;
  }
  async saveConversationOrder(order: readonly string[]): Promise<boolean> {
    if ((!this.model.connected && !this.model.demo) || !this.repository) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, orderScope = this.model.conversationOrderScope();
    const manager = this.model.profile.manager || this.model.rosterDefaultId || '';
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    this.host.advanceAssistantSettingsRead();
    try {
      const saveTask = this.conversationArrange.save(
        order,
        orderScope,
        async (nextOrder: string[]): Promise<Record<string, Object> | undefined> => {
          const result = await repo.call(path, 'PUT', { 'conversation_order': nextOrder }, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
          if (!this.model.owns(generation, scope) || this.repository !== repo) throw new Error('stale_owner');
          return result;
        },
        (saved: string[]): void => {
          if (this.model.owns(generation, scope) && this.model.conversationOrderScope() === orderScope) {
            this.savedConversationOrder = saved;
            this.host.advanceAssistantSettingsRead();
            this.syncDisplayedConversationOrder();
          }
        }
      );
      this.syncDisplayedConversationOrder();
      const res = await saveTask;
      if (res.outcome === 'superseded') return true;
      if (res.outcome === 'saved' && this.model.owns(generation, scope) && this.model.conversationOrderScope() === orderScope) {
        this.syncDisplayedConversationOrder();
      }
      return res.outcome === 'saved';
    } catch (error) {
      if (this.model.owns(generation, scope) && this.model.conversationOrderScope() === orderScope) {
        this.syncDisplayedConversationOrder();
        this.model.refreshAssistantSettings().catch((): void => {});
        const msg = (error as Error).message || '';
        this.model.error = msg === CONVERSATION_ORDER_UNSUPPORTED ? CONVERSATION_ORDER_UNSUPPORTED : 'failed';
      }
      return false;
    }
  }

  resolveAssistantManager(explicit: string = ''): string {
    return (explicit || this.model.profile.manager || this.model.rosterDefaultId || '').trim();
  }

  currentPlanAuthoritySeq(): number {
    return this.planAuthoritySeq;
  }

  private planScopeKey(conversation: string, managerId: string = ''): string {
    const conv = (conversation || '').trim();
    if (!conv) return '';
    return this.resolveAssistantManager(managerId) + '\u0000' + conv;
  }

  private canonicalPlanConversationId(idOrSession: string, managerId: string = ''): string {
    const raw = (idOrSession || '').trim();
    if (!raw) return '';
    const mgr = this.resolveAssistantManager(managerId);
    const convRows: ResourceRow[] = [];
    const sessRows: ResourceRow[] = [];
    if (this.model.selected && (this.model.selected.id || this.model.selected.session)) {
      if (this.model.selected.kind === 'conversation') convRows.push(this.model.selected);
      else sessRows.push(this.model.selected);
    }
    for (let i = 0; i < this.model.conversations.length; i++) convRows.push(this.model.conversations[i]);
    for (let i = 0; i < this.model.sessions.length; i++) sessRows.push(this.model.sessions[i]);
    const tiers: ResourceRow[][] = [convRows, sessRows];
    for (let t = 0; t < tiers.length; t++) {
      const rows = tiers[t];
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        if (!row || (row.manager && mgr && row.manager !== mgr)) continue;
        if ((row.id || '').trim() === raw) return raw;
      }
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        if (!row || (row.manager && mgr && row.manager !== mgr)) continue;
        const cid = (row.id || '').trim();
        const rsid = (row.session || '').trim();
        if (rsid === raw && cid) return cid;
      }
    }
    return raw;
  }

  private planAliasesFor(canonicalConv: string, managerId: string = ''): string[] {
    const out: string[] = [];
    const seen = new Set<string>();
    const mgr = this.resolveAssistantManager(managerId);
    const convRows: ResourceRow[] = [];
    const sessRows: ResourceRow[] = [];
    if (this.model.selected && (this.model.selected.id || this.model.selected.session)) {
      if (this.model.selected.kind === 'conversation') convRows.push(this.model.selected);
      else sessRows.push(this.model.selected);
    }
    for (let i = 0; i < this.model.conversations.length; i++) convRows.push(this.model.conversations[i]);
    for (let i = 0; i < this.model.sessions.length; i++) sessRows.push(this.model.sessions[i]);
    const tiers: ResourceRow[][] = [convRows, sessRows];
    for (let t = 0; t < tiers.length; t++) {
      const rows = tiers[t];
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        if (!row || (row.manager && mgr && row.manager !== mgr)) continue;
        if ((row.id || '').trim() !== canonicalConv) continue;
        const rsid = (row.session || '').trim();
        if (rsid && rsid !== canonicalConv && !seen.has(rsid)) {
          seen.add(rsid);
          out.push(rsid);
        }
      }
    }
    return out;
  }

  private setsEqual(a: ReadonlySet<string> | undefined, b: ReadonlySet<string>): boolean {
    const aSize = a ? a.size : 0;
    if (aSize !== b.size) return false;
    if (!a) return true;
    let equal = true;
    b.forEach((v: string): void => {
      if (!a.has(v)) equal = false;
    });
    return equal;
  }

  private isPlanAuthorityNewer(a: PlanAuthorityEntry, b: PlanAuthorityEntry): boolean {
    if (a.seq !== b.seq) return a.seq > b.seq;
    if (a.isFeed !== b.isFeed) return a.isFeed;
    return a.order > b.order;
  }

  private reconcilePlanAliasKeys(canonicalConv: string, managerId: string = ''): PlanAliasReconciliation {
    const canonicalScopeKey = this.planScopeKey(canonicalConv, managerId);
    const origCanonicalSet = this.openPlanIdsByConversation.get(canonicalScopeKey);
    const baseSet = new Set<string>(origCanonicalSet ? Array.from(origCanonicalSet) : []);
    let changed = false;
    const aliases = this.planAliasesFor(canonicalConv, managerId);
    const candidatePids = new Set<string>();
    baseSet.forEach((pid: string): Set<string> => candidatePids.add(pid));
    const canonPrefix = canonicalScopeKey + '\u0000';
    const existingKeys = Array.from(this.wsPlanAuthorityByKey.keys());
    for (let j = 0; j < existingKeys.length; j++) {
      const sk = existingKeys[j];
      if (sk.startsWith(canonPrefix)) candidatePids.add(sk.slice(canonPrefix.length));
    }
    for (let i = 0; i < aliases.length; i++) {
      const aliasScopeKey = this.planScopeKey(aliases[i], managerId);
      if (!aliasScopeKey || aliasScopeKey === canonicalScopeKey) continue;
      const aliasSet = this.openPlanIdsByConversation.get(aliasScopeKey);
      if (aliasSet) {
        aliasSet.forEach((pid: string): void => {
          candidatePids.add(pid);
          baseSet.add(pid);
        });
        this.openPlanIdsByConversation.delete(aliasScopeKey);
        changed = true;
      }
      const aliasPrefix = aliasScopeKey + '\u0000';
      const seqKeys = Array.from(this.wsPlanAuthorityByKey.keys());
      for (let j = 0; j < seqKeys.length; j++) {
        const sk = seqKeys[j];
        if (!sk.startsWith(aliasPrefix)) continue;
        const pid = sk.slice(aliasPrefix.length);
        candidatePids.add(pid);
        const aliasEntry = this.wsPlanAuthorityByKey.get(sk);
        if (aliasEntry) {
          const canonPlanKey = canonPrefix + pid;
          const prevEntry = this.wsPlanAuthorityByKey.get(canonPlanKey);
          if (!prevEntry || this.isPlanAuthorityNewer(aliasEntry, prevEntry)) {
            this.wsPlanAuthorityByKey.set(canonPlanKey, aliasEntry);
          }
        }
        this.wsPlanAuthorityByKey.delete(sk);
      }
    }
    candidatePids.forEach((pid: string): void => {
      const canonAuth = this.wsPlanAuthorityByKey.get(canonPrefix + pid);
      if (canonAuth) {
        if (canonAuth.open) baseSet.add(pid);
        else baseSet.delete(pid);
      }
    });
    if (!this.setsEqual(origCanonicalSet, baseSet)) changed = true;
    return { origCanonicalSet: origCanonicalSet, baseSet: baseSet, changed: changed };
  }

  recordFeedPlans(
    conversation: string,
    planIndex: Record<string, Record<string, Object>>,
    managerId: string = '',
    observedSeq: number = -1
  ): void {
    const rawConv = (conversation || '').trim();
    if (!rawConv || !planIndex) return;
    const conv = this.canonicalPlanConversationId(rawConv, managerId);
    const scopeKey = this.planScopeKey(conv, managerId);
    if (!scopeKey) return;
    const keys = Object.keys(planIndex);
    if (keys.length === 0) return;
    const merged = this.reconcilePlanAliasKeys(conv, managerId);
    const nextSet = new Set<string>(merged.baseSet);
    const aliases = new Set<string>(this.planAliasesFor(conv, managerId));
    let authorityChanged = false;
    for (let i = 0; i < keys.length; i++) {
      const plan = planIndex[keys[i]];
      if (!plan) continue;
      const planConv = Wire.text(plan, 'conversation').trim();
      if (planConv && planConv !== conv && planConv !== rawConv && !aliases.has(planConv)) continue;
      const pid = (Wire.text(plan, 'id') || keys[i]).trim();
      const state = Wire.text(plan, 'state').trim();
      if (!pid || !state) continue;
      const planKey = scopeKey + '\u0000' + pid;
      const prevAuth = this.wsPlanAuthorityByKey.get(planKey);
      if (observedSeq >= 0 && prevAuth && prevAuth.seq > observedSeq) continue;
      const isOpen = state === 'open';
      if (!prevAuth || prevAuth.open !== isOpen) authorityChanged = true;
      if (isOpen) nextSet.add(pid);
      else nextSet.delete(pid);
      const effSeq = observedSeq >= 0 ? observedSeq : this.planAuthoritySeq;
      const nextSeq = prevAuth ? Math.max(prevAuth.seq, effSeq) : effSeq;
      this.wsPlanAuthorityByKey.set(planKey, {
        open: isOpen,
        seq: nextSeq,
        isFeed: true,
        order: ++this.planWriteOrder
      });
    }
    const setChanged = merged.changed || !this.setsEqual(merged.origCanonicalSet, nextSet);
    if (setChanged) {
      if (nextSet.size > 0) this.openPlanIdsByConversation.set(scopeKey, nextSet);
      else this.openPlanIdsByConversation.delete(scopeKey);
    }
    if (setChanged || authorityChanged) {
      this.model.pendingSignalsRev++;
      this.host.refreshMainBackgroundProjection();
    }
  }

  activePendingSignalsFor(row: ResourceRow): ActivePendingSignals {
    const convId = (row.id || '').trim();
    const sid = row.session || row.id;
    const rowMgr = this.resolveAssistantManager(row.manager || Wire.text(row.readData(), 'manager'));
    const activeToolUseIds = new Set<string>();
    const activeInteractionIds = new Set<string>();
    const activePlanIds = new Set<string>();
    const sideFold = this.model.features.includes('sessions_side_fold');
    for (let i = 0; i < this.rawPendingInteractions.length; i++) {
      const data = this.rawPendingInteractions[i];
      const nested = Wire.object(data, 'interaction');
      const status = Wire.text(data, 'status', Wire.text(nested, 'status'));
      if (status === 'resolved') continue;
      const manager = Wire.text(data, 'manager', Wire.text(data, 'manager_id', Wire.text(nested, 'manager', Wire.text(nested, 'manager_id'))));
      if (manager && rowMgr && manager !== rowMgr) continue;
      const machine = Wire.text(data, 'machine_id', Wire.text(nested, 'machine_id'));
      const sessionId = Wire.text(data, 'session_id', Wire.text(nested, 'session_id'));
      const matchesOwn = (!machine && !sessionId) || (machine === row.machine && sessionId === sid) || (!machine && sessionId === sid);
      const home = matchesOwn ? undefined : requestHome(data, sideFold);
      if (!matchesOwn && !(home && home.machine === row.machine && home.session === sid)) continue;
      const iid = Wire.text(data, 'id', Wire.text(nested, 'id'));
      if (iid) activeInteractionIds.add(iid);
      const tid = Wire.text(data, 'tool_use_id', Wire.text(nested, 'tool_use_id'));
      if (tid) activeToolUseIds.add(tid);
    }
    const rowTarget = this.model.target(row);
    for (let i = 0; i < this.model.pendingDecisions.length; i++) {
      const d = this.model.pendingDecisions[i];
      if (d.status === 'resolved') continue;
      if (this.host.pendingDecisionTarget() !== rowTarget && d.session !== sid) continue;
      if (d.id) activeInteractionIds.add(d.id);
      try {
        const parsed = Wire.parse(d.raw);
        const tid = Wire.text(parsed, 'tool_use_id');
        if (tid) activeToolUseIds.add(tid);
      } catch (_) {}
    }
    const canonicalConv = this.canonicalPlanConversationId(convId || sid, rowMgr);
    const planScopeKeys: string[] = [];
    const seenPlanScopes = new Set<string>();
    const pushPlanScope = (id: string): void => {
      const sk = this.planScopeKey(id, rowMgr);
      if (sk && !seenPlanScopes.has(sk)) {
        seenPlanScopes.add(sk);
        planScopeKeys.push(sk);
      }
    };
    pushPlanScope(canonicalConv);
    const aliases = this.planAliasesFor(canonicalConv, rowMgr);
    for (let i = 0; i < aliases.length; i++) pushPlanScope(aliases[i]);
    if (sid && sid !== canonicalConv) pushPlanScope(sid);
    const candidatePlanIds = new Set<string>();
    for (let i = 0; i < planScopeKeys.length; i++) {
      const storedPlans = this.openPlanIdsByConversation.get(planScopeKeys[i]);
      if (storedPlans) {
        storedPlans.forEach((pid: string): void => {
          candidatePlanIds.add(pid);
          activePlanIds.add(pid);
        });
      }
    }
    const authKeys = Array.from(this.wsPlanAuthorityByKey.keys());
    for (let i = 0; i < planScopeKeys.length; i++) {
      const prefix = planScopeKeys[i] + '\u0000';
      for (let j = 0; j < authKeys.length; j++) {
        const ak = authKeys[j];
        if (ak.startsWith(prefix)) candidatePlanIds.add(ak.slice(prefix.length));
      }
    }
    const resolvedPlanIds = new Set<string>();
    candidatePlanIds.forEach((pid: string): void => {
      let winning: PlanAuthorityEntry | undefined;
      for (let i = 0; i < planScopeKeys.length; i++) {
        const entry = this.wsPlanAuthorityByKey.get(planScopeKeys[i] + '\u0000' + pid);
        if (entry && (!winning || this.isPlanAuthorityNewer(entry, winning))) winning = entry;
      }
      if (winning) {
        resolvedPlanIds.add(pid);
        if (winning.open) activePlanIds.add(pid);
        else activePlanIds.delete(pid);
      }
    });
    const matchedPlanConvs = new Set<string>();
    if (convId) matchedPlanConvs.add(convId);
    if (sid) matchedPlanConvs.add(sid);
    if (canonicalConv) matchedPlanConvs.add(canonicalConv);
    for (let i = 0; i < aliases.length; i++) matchedPlanConvs.add(aliases[i]);
    for (let i = 0; i < this.model.todos.length; i++) {
      const todo = this.model.todos[i];
      const tData = todo.readData();
      const tMgr = todo.manager || Wire.text(tData, 'manager');
      if (tMgr && rowMgr && tMgr !== rowMgr) continue;
      const tSid = Wire.text(tData, 'conversation', Wire.text(tData, 'session_id'));
      if (tSid && !matchedPlanConvs.has(tSid)) continue;
      const pid = Wire.text(tData, 'plan_id');
      if (pid && !resolvedPlanIds.has(pid) && Wire.text(tData, 'plan_state') === 'open') activePlanIds.add(pid);
    }
    const rowData = row.readData();
    const pendingStateUnknown = !this.model.demo && (
      !this.rawPendingInteractionsLoaded ||
      ((Wire.number(rowData, 'pending_interactions') > 0 || row.state === 'needs_you') &&
        activeInteractionIds.size === 0 && activeToolUseIds.size === 0)
    );
    return { activeToolUseIds, activeInteractionIds, activePlanIds, pendingStateUnknown };
  }
  phoneTodoBadge(): number {
    if (!this.model.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalTodosNeedsYouCount(auth.countsViews, hub, auth.features, this.host.peerSessionStore(auth).countsRosterEntries(), this.model.profile.manager);
    if (canonical !== undefined) return canonical;
    return this.model.todos.filter((row: ResourceRow): boolean =>
      (!row.manager || row.manager === this.model.profile.manager) && !row.isDone() && !Wire.bool(row.readData(), 'quiet')).length;
  }
  private newOperationId(): string {
    try { return util.generateRandomUUID(); }
    catch (error) { throw error as Error; }
  }

  async openMain(): Promise<ResourceRow> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repository = this.repository;
    await this.model.refresh();
    if (!this.model.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    let row = this.model.conversations.find((item: ResourceRow): boolean => item.id === this.model.mainId && (!this.model.mainMachineId || item.machine === this.model.mainMachineId));
    if (!row) {
      const token = this.model.startGate.tryAcquire(scope, 'typed');
      if (token === 0) throw new Error('start_in_progress');
      try {
        row = await this.model.repo().newConversation(true, this.newOperationId());
        if (!this.model.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
        row.group = this.model.profile.id;
        await this.model.refresh();
      } finally {
        this.model.startGate.release(scope, token);
      }
    }
    if (!this.model.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    if (!row.title) row.title = tr('main_chat'); await this.model.select(row);
    if (!this.model.owns(generation, scope) || this.model.selected.key() !== row.key()) throw new Error('request_updated'); return row;
  }
  eligibleLaunchComputers(): AssistantLaunchComputer[] {
    const pool = this.model.machines.length > 0 ? this.model.machines : this.model.directoryMachines;
    const mapped: RawMachineRecordLike[] = pool.map((row: ResourceRow): RawMachineRecordLike => {
      const data = row.readData();
      const pending = Wire.text(data, 'trust') === 'pending' ||
        Wire.bool(data, 'pending_confirm') || Wire.bool(data, 'pending');
      return {
        id: row.id,
        title: row.title || Wire.text(data, 'name') || row.id,
        manager: row.manager || Wire.text(data, 'manager'),
        online: Wire.bool(data, 'online', row.state === 'online'),
        pending,
        os: Wire.text(data, 'os')
      };
    });
    return eligibleAssistantLaunchComputers(mapped, this.model.profile.manager, this.model.mainMachineId);
  }
  async fetchAssistantLeaders(): Promise<AssistantLeaderInfo[]> {
    if ((!this.model.connected && !this.model.demo) || !this.repository) return [];
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    const raw = await repo.assistantLeaders();
    if (!this.model.owns(generation, scope) || this.repository !== repo) return [];
    return parseAssistantLeadersResponse(raw);
  }
  async switchConversationsBatch(options: ConversationSwitchesRequestOptions): Promise<ConversationSwitchReport | undefined> {
    if ((!this.model.connected && !this.model.demo) || !this.repository) return undefined;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    const body = buildConversationSwitchesPayload(options);
    const raw = await repo.switchConversationsBatch(body, this.newOperationId());
    if (!this.model.owns(generation, scope) || this.repository !== repo) return undefined;
    const report = parseConversationSwitchReport(raw);
    if (!options.preview) {
      if (this.model.demo) this.host.refreshDemo();
      else this.host.queueRefresh(true);
    }
    return report;
  }
  private makeResolvedSessionRow(entry: Record<string, Object>, fallbackArchived: boolean = false): ResourceRow {
    const data: Record<string, Object> = Wire.record(JSON.parse(JSON.stringify(entry)) as Object);
    if (fallbackArchived && !Wire.has(data, 'archived')) data['archived'] = true;
    const isAssistant = Wire.bool(data, 'assistant');
    const row = ResourceRow.from(data, isAssistant ? 'conversation' : 'session');
    row.group = this.model.profile.id;
    if (!row.manager) row.manager = this.model.profile.manager;
    if (!row.session) row.session = row.id;
    return row;
  }

  mergeArchivedSearchRow(entry: RuntimeSessionSearchItem): ResourceRow {
    const row = this.makeResolvedSessionRow(entry.rawRecord, entry.archived);
    if (!row.machine) row.machine = entry.machine_id;
    if (!row.id) row.id = entry.session_id;
    if (!row.session) row.session = entry.session_id;
    if (!row.title) row.title = entry.title;
    if (!row.path && entry.cwd) row.path = entry.cwd;
    return row;
  }

  /**
   * Resolve a target session for deep links / notifications, honoring `agent_session_archives`
   * (`include_archived=1` exact lookup -> `/info` -> archived prefix list) without polluting active `sessions`.
   */
  async resolveSessionByIds(machine: string, session: string, allowPrefix: boolean = false): Promise<ResourceRow | undefined> {
    if (!machine || !session) return undefined;
    const inMemory = this.model.conversations.concat(this.model.sessions).concat(this.model.archives.rows)
      .find((item: ResourceRow): boolean => item.machine === machine && (item.session || item.id) === session);
    if (inMemory) return inMemory;
    if (!this.model.connected || !this.repository || this.model.demo) return undefined;

    const repo = this.repository, owner = this.captureRosterOwner();
    const current = (): boolean => this.model.connected && owner();
    const includeArchived = this.model.features.includes(ARCHIVE_SEARCH_FEATURE);
    if (this.model.features.includes('sessions_lookup') || includeArchived) {
      try {
        const detail = await readSessionDetail({
          machine, session, manager: this.model.profile.manager, title: '', exact: true, includeArchived
        }, current, (path: string): Promise<Record<string, Object>> => repo.call(path, 'GET', {}, '', current));
        if (!current()) return undefined;
        if (detail) return this.makeResolvedSessionRow(detail);
      } catch (_) {
        // Archive-capable Hubs can still resolve an exact key via /info.
        if (!current() || !includeArchived) return undefined;
      }
    }

    if (!includeArchived || !current()) return undefined;
    let infoMissing = false;
    try {
      const infoPath = '/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/info';
      const info = await repo.call(infoPath, 'GET', {}, '', current);
      if (!current()) return undefined;
      const actualMachine = Wire.text(info, 'machine_id', Wire.text(info, 'machine'));
      const actualId = Wire.text(info, 'session_id', Wire.text(info, 'id'));
      if ((actualMachine && actualMachine !== machine) || (actualId && actualId !== session)) return undefined;
      if (Wire.bool(info, 'archived') || actualId === session) {
        if (!Wire.text(info, 'machine_id')) info['machine_id'] = machine;
        if (!Wire.text(info, 'session_id')) info['session_id'] = session;
        return this.makeResolvedSessionRow(info);
      }
    } catch (error) {
      if (error instanceof HttpFailure && error.status === 404) infoMissing = true;
    }

    if (infoMissing && allowPrefix && isShortArchivedSessionPrefix(session) && current()) {
      try {
        const res = await repo.call('/api/v1/sessions/archived?machine_id=' + segment(machine), 'GET', {}, '', current);
        if (!current()) return undefined;
        const rows = Wire.rows(res, 'sessions').filter((entry: Record<string, Object>): boolean =>
          !Wire.bool(entry, 'assistant') &&
          Wire.text(entry, 'machine_id') === machine &&
          Wire.text(entry, 'session_id', Wire.text(entry, 'id')).startsWith(session));
        if (rows.length === 1) {
          return this.makeResolvedSessionRow(rows[0], true);
        }
      } catch (_) {
        // The prefix is never a valid substitute for a confirmed identity.
        return undefined;
      }
    }
    return undefined;
  }
  private cachedRow(data: Record<string, Object>, kind: string): ResourceRow {
    const row = ResourceRow.from(data, kind); row.group = this.model.profile.id; row.raw = Wire.text(data, 'raw', '{}'); row.session = Wire.text(data, 'session', row.id); return row;
  }
  private readPolicy(): HubReadPolicy {
    let store: ClientSessionStore = this;
    const seen = new Set<ClientSessionStore>([store]);
    while (true) {
      const parent = store.host.directoryParent();
      if (!parent) break;
      const next = store.host.peerSessionStore(parent);
      if (seen.has(next)) break;
      seen.add(next);
      store = next;
    }
    const policies = store.readPolicies;
    const hub = this.activeHubKey();
    const known = policies.get(hub);
    if (known) return known;
    const policy = new HubReadPolicy();
    policies.set(hub, policy);
    return policy;
  }

  async refreshReadSettings(forLook: boolean = false): Promise<void> {
    const repo = this.repository;
    if (!repo || this.model.demo || !this.model.connected) return;
    const policy = this.readPolicy();
    if (policy.loading?.()) return;
    // Background directory sockets need no settings request until their first automatic look.
    policy.deferred = !forLook && !this.model.isForegroundChat();
    if (policy.deferred) return;
    const owner = this.captureRosterOwner();
    policy.loading = owner;
    let manual = policy.manual;
    try {
      const response = await repo.call('/api/v1/read-settings', 'GET', {}, '', owner);
      if (typeof response['manual'] === 'boolean') manual = Wire.bool(response, 'manual');
    } catch (error) {
      // Old Hubs have no switch. A transient failure keeps the previous policy until the next hello.
      if (error instanceof HttpFailure && error.status === 404) manual = false;
    }
    if (policy.loading !== owner) return; // A newer socket event or handshake won.
    if (owner() && this.model.connected) this.applyReadPolicy(policy, manual);
    else policy.loading = undefined;
  }

  acceptReadSettings(data: Record<string, Object>): void {
    if (typeof data['manual'] === 'boolean') this.applyReadPolicy(this.readPolicy(), Wire.bool(data, 'manual'));
  }

  private applyReadPolicy(policy: HubReadPolicy, manual: boolean): void {
    const wasManual = policy.manual;
    policy.deferred = false;
    policy.loading = undefined;
    policy.manual = manual;
    const waiting = Array.from(policy.waiting.values());
    policy.waiting.clear();
    if (manual) {
      policy.active.forEach((mark: PendingSessionRead): void => mark.cancel());
      return;
    }
    waiting.forEach((resume: () => void): void => resume());
    if (wasManual && this.model.isForegroundChat()) void this.acknowledgeVisibleSession(this.model.selected);
  }

  clearPendingSeen(key?: string): void {
    if (key !== undefined) {
      this.pendingReads.get(key)?.cancel();
      return;
    }
    this.readPolicy().waiting.delete(this);
    this.pendingReads.forEach((mark: PendingSessionRead): void => mark.cancel());
    this.recordedReads = new WeakMap<ResourceRow, string>();
  }
  private sessionNeedsSeen(row: ResourceRow): boolean {
    if (row.kind !== 'session') return false;
    const view = row.badgeFields().view;
    if (view) {
      if (Wire.text(view, 'phase') !== 'done') return false;
      const reason = Wire.object(view, 'reason'), kind = Wire.text(reason, 'kind');
      return kind === 'unseen' || kind === 'just_finished' || (kind === 'asks' && Wire.bool(reason, 'unseen'));
    }
    return row.state === 'unread' || (row.state === 'idle' && Wire.bool(Wire.object(row.readData(), 'work'), 'just_finished'));
  }
  // Only legacy rows lack a Hub-authored view. Never invent a reason or rank for a projected row.
  private legacySeenRow(row: ResourceRow): ResourceRow | undefined {
    if (row.badgeFields().view) return undefined;
    const next = row.copy(row.group, 'idle'), data = row.data();
    data['state'] = 'idle';
    if (Wire.has(data, 'unread')) data['unread'] = false;
    const work = Wire.object(data, 'work');
    if (Wire.bool(work, 'just_finished')) { work['just_finished'] = false; data['work'] = work; }
    next.raw = JSON.stringify(data);
    return next;
  }
  private replaceSeenRow(before: ResourceRow, after: ResourceRow, rollback: boolean = false): void {
    // Roll back our provisional objects only. A similar-looking new snapshot wins.
    const slot = this.model.sessions.indexOf(before);
    if (this.model.selected === before || (!rollback && this.model.selected.matches(before))) this.model.selected = after;
    if (slot < 0) return;
    const rows = this.model.sessions.slice();
    rows[slot] = after;
    this.model.sessions = rows;
    this.rosterPublicationEpoch++;
    this.host.publishDirectory();
  }
  markSessionSeenOnOpen(row: ResourceRow): void {
    void this.recordSessionLook(row, true);
  }
  private async recordSessionLook(row: ResourceRow, socketFirst: boolean): Promise<void> {
    if (!this.model.isAppInForeground()) return;
    const repo = this.model.demo ? this.demoRepository : this.repository;
    if (!repo || (!this.model.connected && !this.model.demo) || row.kind !== 'session') return;
    if (row.group && row.group !== this.model.profile.id && row.group !== this.activeHubKey()) return;
    if (row.manager && this.model.profile.manager && row.manager !== this.model.profile.manager) return;
    const source = this.sessionRow(row);
    if (!this.sessionNeedsSeen(source) || this.recordedReads.get(source) === source.raw) return;
    const data = source.readData();
    const observedAt = Wire.text(data, 'updated_at'), seenBefore = Wire.text(data, 'seen_at');
    // A delayed loadChat callback can still name this target after the directory has advanced.
    if (row !== source && Wire.text(row.readData(), 'updated_at') !== observedAt) return;
    const machine = source.machine || Wire.text(data, 'machine_id');
    const session = source.session || Wire.text(data, 'session_id') || source.id;
    if (!machine || !session || session.includes('@')) return;
    const path = '/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/seen';
    if (this.model.operationBlocked(path)) return;
    const policy = this.readPolicy(), owner = this.captureRosterOwner();
    if (policy.deferred) void this.refreshReadSettings(true);
    if (policy.loading?.()) {
      // Defer one visible look per view until hello resolves the Hub switch.
      policy.waiting.set(this, (): void => {
        if (owner() && this.model.isForegroundChat() && this.model.target() === this.model.target(source) &&
          this.sessionRow(source).matches(source)) void this.recordSessionLook(source, socketFirst);
      });
      return;
    }
    if (policy.manual || !owner()) return;
    const key = JSON.stringify([this.model.scope(), machine, session]);
    const previous = this.pendingReads.get(key);
    if (previous?.current() && (previous.provisional || previous.source).matches(source)) return;
    previous?.cancel();
    const target = this.model.target(source);
    const current = (): boolean => owner() && this.model.isAppInForeground() && (this.model.connected || this.model.demo) &&
      !policy.manual && this.pendingReads.get(key) === mark;
    const finish = (accepted: boolean): void => {
      if (this.pendingReads.get(key) !== mark) return;
      this.pendingReads.delete(key);
      policy.active.delete(mark);
      if (mark.timer !== -1) clearTimeout(mark.timer);
      if (!accepted && mark.provisional) this.replaceSeenRow(mark.provisional, source, true);
      if (accepted && !mark.provisional) {
        const read = this.legacySeenRow(source);
        if (read) this.replaceSeenRow(source, read);
        else this.recordedReads.set(source, source.raw);
      }
    };
    const mark: PendingSessionRead = { source, timer: -1, current, cancel: (): void => finish(false) };
    this.pendingReads.set(key, mark);
    policy.active.add(mark);
    if (socketFirst) {
      mark.provisional = this.legacySeenRow(source);
      if (mark.provisional) this.replaceSeenRow(source, mark.provisional);
    }
    const confirm = async (): Promise<void> => {
      if (!current()) { finish(false); return; }
      const latest = this.sessionRow(source), snapshot = latest.readData();
      const seen = Wire.text(snapshot, 'seen_at'), updated = Wire.text(snapshot, 'updated_at');
      if (Date.parse(seen) > 0 && compareIsoNano(seen, seenBefore) > 0) { finish(true); return; }
      if (updated !== observedAt || latest.state === 'working' || latest.state === 'needs_you') { finish(false); return; }
      // The mutation journal can defer dispatch. Recheck the exact result as well as its owner.
      const raw = latest.raw, state = latest.state;
      const admit = (): boolean => current() && this.sessionRow(source).raw === raw && this.sessionRow(source).state === state;
      try {
        const reply = await repo.call(path, 'POST', buildHttpSeenBody(observedAt), '', admit);
        const accepted = !Wire.has(reply, 'recorded') || reply['recorded'] === true;
        const repair = admit() && !accepted && mark.provisional !== undefined;
        finish(admit() && accepted);
        if (repair) await this.model.refresh();
      } catch (error) {
        const visible = owner() && this.model.isForegroundChat() && this.model.target() === target;
        finish(false);
        if (visible && !policy.manual) this.host.failure(error as Error);
      }
    };
    let sent = false;
    if (socketFirst && !this.model.demo) {
      try {
        sent = repo.transport.send(JSON.stringify(buildSeenReceiptPayload(machine, session, observedAt)));
      } catch (_) { sent = false; }
    }
    if (sent && current()) mark.timer = setTimeout((): void => { void confirm(); }, 4000) as number;
    else await confirm();
  }
  private currentRosterRow(rows: ResourceRow[], matches: (row: ResourceRow) => boolean): ResourceRow | undefined {
    const slot = this.rosterSlots.get(rows);
    if (slot !== undefined && rows[slot] && matches(rows[slot])) return rows[slot];
    const index = rows.findIndex(matches);
    if (index < 0) return undefined;
    this.rosterSlots.set(rows, index);
    return rows[index];
  }

  sessionRow(row: ResourceRow = this.model.selected): ResourceRow {
    const machine = row.machine, session = row.session || row.id;
    return this.currentRosterRow(this.model.sessions, (item: ResourceRow): boolean =>
      item.machine === machine && (item.session || item.id) === session) || row;
  }

  inputMachine(id: string): ResourceRow | undefined {
    return this.currentRosterRow(this.model.machines, (item: ResourceRow): boolean => item.id === id);
  }
  inputMachineOnline(machine: ResourceRow): boolean {
    if (machine.raw !== this.lastMachineRaw) {
      this.lastMachineOnline = Wire.bool(machine.readData(), 'online', true);
      this.lastMachineRaw = machine.raw;
    }
    return this.lastMachineOnline;
  }

  preserveWithdrawnQueuedSummaries(previous: readonly ResourceRow[], incoming: readonly ResourceRow[]): ResourceRow[] {
    if (!previous.length || !incoming.length) return incoming.slice();
    const priorByTarget = new Map<string, Record<string, Object>>();
    for (let i = 0; i < previous.length; i++) {
      const row = previous[i];
      if (row.kind !== 'session') continue;
      priorByTarget.set(this.model.target(row), row.readData());
    }
    return incoming.map((row: ResourceRow): ResourceRow => {
      if (row.kind !== 'session') return row;
      const prevData = priorByTarget.get(this.model.target(row));
      if (!prevData) return row;
      const nextData = row.readData();
      if (Wire.has(nextData, 'withdrawn_queued_ids') && Array.isArray(nextData['withdrawn_queued_ids'])) return row;
      const merged = mergeWithdrawnQueuedIdsIntoSummary(prevData, nextData);
      if (!merged || !merged.length) return row;
      const copy = row.copy(row.group, row.state);
      const cloned: Record<string, Object> = {};
      const keys = Object.keys(nextData);
      for (let k = 0; k < keys.length; k++) cloned[keys[k]] = nextData[keys[k]];
      cloned['withdrawn_queued_ids'] = merged;
      copy.raw = JSON.stringify(cloned);
      return copy;
    });
  }

  settleWithdrawnQueuedForSessions(rows: readonly ResourceRow[]): void {
    const scope = this.model.scope();
    const generation = this.model.connectionGeneration();
    const repository = this.repository;
    const echoedLower = this.host.echoedMessageIdsLower();
    const activeTarget = this.model.target();
    const toDrop: ChatOutboxEntry[] = [];
    const dropKeys = new Set<string>();
    const settlingKeys: string[] = [];
    let feedbackTouched = false;
    for (let i = 0; i < rows.length; i++) {
      const row = rows[i];
      if (row.kind !== 'session') continue;
      const withdrawn = withdrawnQueuedIdSet(row.readData());
      if (!withdrawn.size) continue;
      const rowTarget = this.model.target(row);
      const feedback = this.host.sendAttempts().get(rowTarget);
      if (feedback && withdrawn.has(feedback.id.trim().toLowerCase())) {
        feedback.finish();
        feedbackTouched = true;
      }
      for (let j = 0; j < this.localMessages.length; j++) {
        const entry = this.localMessages[j];
        if (entry.target !== rowTarget) continue;
        const lower = entry.id.trim().toLowerCase();
        if (!withdrawn.has(lower)) continue;
        if (rowTarget === activeTarget && echoedLower.has(lower)) continue;
        const targetIdKey = JSON.stringify([rowTarget, lower]);
        const settleKey = JSON.stringify([scope, rowTarget, lower]);
        if (this.settlingWithdrawnQueued.has(settleKey) || dropKeys.has(targetIdKey)) continue;
        this.settlingWithdrawnQueued.add(settleKey);
        settlingKeys.push(settleKey);
        dropKeys.add(targetIdKey);
        toDrop.push(entry);
      }
    }
    if (feedbackTouched) this.host.feedbackChanged();
    if (!toDrop.length) return;
    // Settle optimistic local bubbles & outbox rows silently: NEVER restore draft and NEVER hide transcript items (#32591).
    this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry): boolean => !dropKeys.has(JSON.stringify([entry.target, entry.id.trim().toLowerCase()])));
    this.host.syncOutboxState();
    this.host.publishMessages();
    Promise.allSettled(toDrop.map((entry: ChatOutboxEntry): Promise<void> => this.host.completeLocalDelivery(entry, scope, repository, generation)))
      .then(async (results: PromiseSettledResult<void>[]): Promise<void> => {
        const succeededPairs: OutboxTargetIdPair[] = [];
        const failedEntries: ChatOutboxEntry[] = [];
        for (let k = 0; k < toDrop.length; k++) {
          if (results[k].status === 'fulfilled') {
            succeededPairs.push({ target: toDrop[k].target, id: toDrop[k].id });
          } else {
            failedEntries.push(toDrop[k]);
          }
        }
        let discardFailed = false;
        if (succeededPairs.length > 0) {
          try {
            await new ChatDraftStore(this.host.local()).discardEchoedForTargets(scope, succeededPairs);
          } catch (_) {
            discardFailed = true;
          }
        }
        if (this.model.owns(generation, scope)) {
          const toRestore = discardFailed ? toDrop : failedEntries;
          if (toRestore.length > 0) {
            const present = new Set<string>(this.localMessages.map((e: ChatOutboxEntry): string => JSON.stringify([e.target, e.id.trim().toLowerCase()])));
            const restored: ChatOutboxEntry[] = [];
            for (let k = 0; k < toRestore.length; k++) {
              const e = toRestore[k];
              const key = JSON.stringify([e.target, e.id.trim().toLowerCase()]);
              if (!present.has(key)) restored.push(e);
            }
            if (restored.length) {
              this.localMessages = this.localMessages.concat(restored);
              this.model.localOutboxRevision++;
            }
            this.model.error = 'cache_unavailable';
          }
          this.host.syncOutboxState();
          this.host.publishMessages();
        }
      })
      .finally((): void => {
        for (let k = 0; k < settlingKeys.length; k++) this.settlingWithdrawnQueued.delete(settlingKeys[k]);
      });
  }

  async refreshSessionDetail(row: ResourceRow = this.model.selected): Promise<boolean> {
    if (row.kind !== 'session' || !this.model.connected || !this.repository || !row.machine) return false;
    const sid = row.session || row.id;
    if (!sid || (row.group && row.group !== this.model.profile.id)) return false;
    const target = this.model.target(row), repo = this.repository;
    if (this.detailRefreshPending.get(target)?.()) return false;
    const owner = this.captureRosterOwner();
    const rosterEpoch = this.rosterPublicationEpoch;
    const current = (): boolean => this.model.connected && owner() &&
      this.detailRefreshPending.get(target) === owner && this.rosterPublicationEpoch === rosterEpoch;
    const archiveKey = this.optimisticArchiveKey(row.machine, sid);
    const pendingAtStart = this.optimisticArchivedSessions.has(archiveKey);
    const archivedAtStart = Wire.bool(this.sessionRow(row).readData(), 'archived');
    const withdrawnAtStart = withdrawnQueuedIdSet(this.sessionRow(row).readData());
    this.detailRefreshPending.set(target, owner);
    try {
      const detail = await readSessionDetail({
        machine: row.machine, session: sid, manager: row.manager || this.model.profile.manager, title: row.title,
        exact: this.model.features.includes('sessions_lookup'),
        includeArchived: archivedAtStart && this.model.features.includes(ARCHIVE_SEARCH_FEATURE)
      }, current, (path: string): Promise<Record<string, Object>> => repo.call(path, 'GET', {}, '', current));
      if (!current() || !detail) return false;
      const latestData = this.sessionRow(row).readData();
      const latestUpdated = Wire.text(latestData, 'updated_at');
      const detailUpdated = Wire.text(detail, 'updated_at');
      if (latestUpdated && detailUpdated && compareIsoNano(detailUpdated, latestUpdated) < 0) return false;
      const applyDetail = (item: ResourceRow): ResourceRow => {
        if (this.model.target(item) !== target) return item;
        const copy = item.copy(item.group, Wire.text(detail, 'state', Wire.text(detail, 'status', item.state)));
        copy.title = Wire.text(detail, 'title', copy.title);
        copy.path = Wire.text(detail, 'cwd', copy.path);
        const previous = item.readData(), merged: Record<string, Object> = {};
        for (const field of Object.keys(detail)) merged[field] = detail[field];
        const withdrawn = mergeWithdrawnQueuedIdsIntoSummary(previous, detail);
        if (Array.isArray(detail['withdrawn_queued_ids'])) {
          const nextIds = Wire.strings(detail, 'withdrawn_queued_ids');
          const nextLower = new Set<string>(nextIds.map((id: string): string => id.toLowerCase()));
          const addedDuringRead = Wire.strings(previous, 'withdrawn_queued_ids').filter((id: string): boolean => {
            const lower = id.toLowerCase();
            return !withdrawnAtStart.has(lower) && !nextLower.has(lower);
          });
          if (addedDuringRead.length > 0) merged['withdrawn_queued_ids'] = nextIds.concat(addedDuringRead);
        } else if (withdrawn) {
          merged['withdrawn_queued_ids'] = withdrawn;
        }
        // Both rosters may already have confirmed the edit and retired the overlay during this GET.
        const pending = this.optimisticArchivedSessions.get(archiveKey);
        const archived = Wire.bool(previous, 'archived');
        if (pending) merged['archived'] = pending.archived;
        else if (pendingAtStart || archived !== archivedAtStart) merged['archived'] = archived;
        copy.raw = JSON.stringify(merged);
        return copy;
      };
      this.model.sessions = this.model.sessions.map(applyDetail);
      if (this.model.target() === target) {
        this.model.selected = this.cachedSessionByTarget(target) || applyDetail(this.model.selected);
      }
      this.host.publishDirectory();
      return true;
    } catch (_) {
      return false;
    } finally {
      if (this.detailRefreshPending.get(target) === owner) this.detailRefreshPending.delete(target);
    }
  }

  async acknowledgeVisibleSession(row: ResourceRow): Promise<void> {
    if (!this.model.isForegroundChat() || this.model.target(row) !== this.model.target()) return;
    await this.recordSessionLook(row, false);
  }

  sessionFamily(row: ResourceRow): SessionRelations {
    const foldGroups = this.model.features.includes('sessions_side_fold') ? new Set<string>([this.model.profile.id, row.group].filter((v: string): boolean => !!v)) : new Set<string>();
    return sessionRelations(Wire.bool(row.readData(), 'archived') ? this.model.archives.rows : this.model.sessions, unavailableSessionSources([this.model]), undefined, foldGroups);
  }
  // An accepted Retry follows the manager's instruction even if the displayed message changes.
  matchingHeldInstruction(expected: HeldAgentMessage, row: ResourceRow): HeldAgentMessage | undefined {
    return this.host.heldMessages(row).find((item: HeldAgentMessage): boolean => item.id === expected.id && item.state === expected.state &&
      item.line === expected.line && item.deleteOnly === expected.deleteOnly && item.blocker === expected.blocker);
  }
  removeHeldMessage(row: ResourceRow, id: string): boolean {
    const data = row.data(), previous = Wire.rows(data, 'undelivered');
    const kept = previous.filter((value: Record<string, Object>): boolean => Wire.text(value, 'id') !== id);
    if (kept.length === previous.length) return false;
    data['undelivered'] = kept; row.raw = JSON.stringify(data); return true;
  }
  cachedHeldAction(receipt: HeldActionReceipt): Record<string, Object> {
    const expected = receipt.expected;
    if (receipt.deleted) return Wire.payload(['target', 'id', 'deleted'], [receipt.target, expected.id, true]);
    return Wire.payload(['target', 'id', 'state', 'line', 'deleteOnly', 'queued', 'blocker'],
      [receipt.target, expected.id, expected.state, expected.line, expected.deleteOnly, expected.queued, expected.blocker]);
  }

  supportsAssistantTray(): boolean {
    return this.model.features.includes('assistant_tray') || this.model.features.includes('assistant_tray_v1');
  }

  private conversationTrayKey(conversationId: string): string {
    return this.model.scope() + ':' + conversationId;
  }

  conversationTraySnapshot(conversationId: string): TraySyncSnapshot | undefined {
    void this.model.conversationTrayRevision;
    return conversationId ? this.model.conversationTrays.get(this.conversationTrayKey(conversationId)) : undefined;
  }

  acceptConversationTrayPayload(conversationId: string, rawTray: Object | undefined | null): TraySyncSnapshot | undefined {
    if (!conversationId) return undefined;
    const parsed: ConversationTray | undefined = parseConversationTrayRecord(rawTray);
    if (!parsed) return undefined;
    const key = this.conversationTrayKey(conversationId);
    const decision: TraySyncDecision = acceptConversationTrayRecord(this.model.conversationTrays.get(key), parsed);
    if (!decision.accepted || !decision.snapshot) return decision.snapshot;
    this.model.conversationTrays.set(key, decision.snapshot);
    this.model.conversationTrayRevision++;
    return decision.snapshot;
  }

  private optimisticArchiveKey(machineId: string, sessionId: string): string {
    return JSON.stringify([(machineId || '').trim(), (sessionId || '').trim()]);
  }

  private applyOptimisticArchiveState(rows: readonly ResourceRow[]): ResourceRow[] {
    if (!this.optimisticArchivedSessions.size) return rows.slice();
    return rows.map((row: ResourceRow): ResourceRow => {
      const sid = row.session || row.id;
      const key = this.optimisticArchiveKey(row.machine, sid);
      const pending = this.optimisticArchivedSessions.get(key);
      if (pending === undefined) return row;
      const data = row.data();
      if (Wire.bool(data, 'archived') === pending.archived) return row;
      data['archived'] = pending.archived;
      const updated = row.copy(row.group, row.state);
      updated.raw = JSON.stringify(data);
      return updated;
    });
  }

  private reconcileOptimisticArchiveSnapshot(
    startEpoch: number,
    sessions: readonly ResourceRow[],
    conversations: readonly ResourceRow[]
  ): void {
    if (!this.optimisticArchivedSessions.size) return;
    // An early assistant publication or a detail read cannot confirm the other snapshot.
    const seen = new Set<string>();
    const conflicts = new Set<string>();
    const check = (row: ResourceRow): void => {
      const key = this.optimisticArchiveKey(row.machine, row.session || row.id);
      const pending = this.optimisticArchivedSessions.get(key);
      if (!pending) return;
      seen.add(key);
      if (Wire.bool(row.readData(), 'archived') !== pending.archived) conflicts.add(key);
    };
    sessions.forEach(check);
    conversations.forEach(check);
    this.optimisticArchivedSessions.forEach((state: OptimisticArchiveState, key: string): void => {
      if (state.epoch > startEpoch || conflicts.has(key)) return;
      // Absence from active rosters never confirms an unarchive; require a matching live row.
      if (!state.archived && !seen.has(key)) return;
      this.optimisticArchivedSessions.delete(key);
    });
  }

  /** Optimistically marks a session/conversation archived until the next Hub snapshot agrees (#26006). */
  setConversationArchived(machineId: string, sessionId: string, archived: boolean): void {
    const cleanSession = (sessionId || '').trim();
    if (!cleanSession) return;
    const cleanMachine = (machineId || '').trim();
    const epoch = ++this.optimisticArchiveEpoch;
    this.optimisticArchivedSessions.set(this.optimisticArchiveKey(cleanMachine, cleanSession), { archived, epoch });
    const nextSessions = applyOptimisticArchivedToRows(this.model.sessions, cleanMachine, cleanSession, archived);
    if (nextSessions.changed) this.model.sessions = nextSessions.rows;
    const nextDirectory = applyOptimisticArchivedToRows(this.model.directorySessions, cleanMachine, cleanSession, archived);
    if (nextDirectory.changed) this.model.directorySessions = nextDirectory.rows;
    const nextConversations = applyOptimisticArchivedToRows(this.model.conversations, cleanMachine, cleanSession, archived);
    if (nextConversations.changed) this.model.conversations = nextConversations.rows;
    if (nextSessions.changed || nextDirectory.changed || nextConversations.changed) this.host.publishDirectory();
  }

  canDeleteSessionRow(row: ResourceRow): boolean { return canDeleteSessionRecord(row); }
  private autoRenameKey(row: ResourceRow): string {
    const sid = row.session || row.id;
    return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), row.machine, sid]);
  }
  canAutoRenameAgent(row: ResourceRow): boolean {
    if (!this.model.connected || row.kind !== 'session') return false;
    const data = row.readData();
    if (Wire.bool(data, 'assistant')) return false;
    const sid = row.session || row.id;
    if (sid.includes('@') || Wire.bool(data, 'is_subagent') || Wire.text(data, 'source_kind') === 'subagent_transcript') return false;
    if (!this.model.demo && !this.model.features.includes('agent_autoname')) return false;
    return !!row.machine && !!sid;
  }
  isAutoRenamingRow(row: ResourceRow): boolean {
    if (!row || row.kind !== 'session') return false;
    return this.model.namingAgentKeys.includes(this.autoRenameKey(row));
  }
  async autoRenameAgent(row: ResourceRow): Promise<string> {
    if (!this.model.canAutoRenameAgent(row)) return '';
    const key = this.autoRenameKey(row);
    if (this.model.namingAgentKeys.includes(key)) return '';
    const machine = row.machine, sid = row.session || row.id;
    const path = '/api/v1/sessions/' + segment(machine) + '/' + segment(sid) + '/autoname';
    if (this.model.operationBlocked(path)) return 'pending_action';
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    this.model.namingAgentKeys = this.model.namingAgentKeys.concat([key]);
    try {
      await this.model.repo().call(path, 'POST', {}, '', (): boolean => this.model.owns(generation, scope));
      if (!this.model.owns(generation, scope)) return '';
      if (this.model.demo) await this.model.refresh();
      return '';
    } catch (error) {
      if (!this.model.owns(generation, scope)) return '';
      const msg = error instanceof Error ? error.message : 'failed';
      return msg || 'failed';
    } finally {
      this.model.namingAgentKeys = this.model.namingAgentKeys.filter((entry: string): boolean => entry !== key);
    }
  }
  private launchDisplayKey(machine: string, session: string): string {
    return (machine || '').trim() + '\0' + (session || '').trim();
  }
  recordLaunchDisplayModel(machine: string, session: string, displayModel: string): void {
    const clean = (displayModel || '').trim();
    const key = this.launchDisplayKey(machine, session);
    if (!clean || !machine.trim() || !session.trim()) return;
    this.launchDisplayModels.set(key, clean);
    this.model.launchDisplayRevision++;
  }
  optimisticLaunchDisplayModel(row: ResourceRow = this.model.selected): string {
    const _rev = this.model.launchDisplayRevision;
    void _rev;
    if (!row || !row.id) return '';
    const data = row.readData();
    const key = this.launchDisplayKey(row.machine, row.session || row.id);
    const cached = this.launchDisplayModels.get(key) || '';
    if (Wire.text(data, 'model').trim() || Wire.has(data, 'requested_model')) {
      if (cached) {
        this.launchDisplayModels.delete(key);
      }
      return '';
    }
    return cached.trim();
  }

  cachedComputerStatus(row: ResourceRow, maxAgeMs: number = 30000): Record<string, Object> | undefined {
    if (!row || !row.id) return undefined;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    const entry = this.host.computerStatusCache().peek(key);
    if (!entry) return undefined;
    if (entry.generation !== this.model.connectionGeneration() || entry.scope !== this.model.scope()) {
      this.host.computerStatusCache().delete(key);
      return undefined;
    }
    if (Date.now() - entry.fetchedAt > maxAgeMs) return undefined;
    this.host.computerStatusCache().get(key);
    return entry.data;
  }

  updateComputerStatusCache(row: ResourceRow, data: Record<string, Object>): void {
    if (!row || !row.id) return;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    this.computerStatusPending.delete(key);
    this.host.computerStatusCache().set(key, {
      data,
      fetchedAt: Date.now(),
      generation: this.model.connectionGeneration(),
      scope: this.model.scope()
    });
  }

  invalidateComputerStatus(machineId: string): void {
    this.computerStatusPending.delete('computer:' + machineId);
    this.computerStatusPending.delete('desktop:' + machineId);
    this.host.computerStatusCache().delete('computer:' + machineId);
    this.host.computerStatusCache().delete('desktop:' + machineId);
  }

  async prefetchComputerStatus(row: ResourceRow, force: boolean = false): Promise<Record<string, Object> | undefined> {
    if (!row || !row.id || this.model.demo || !this.model.connected) return undefined;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const cacheKey = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    if (!force) {
      const cached = this.model.cachedComputerStatus(row);
      if (cached) return cached;
      const inflight = this.computerStatusPending.get(cacheKey);
      if (inflight?.current()) return inflight.work;
    }
    const current = this.captureRosterOwner();
    const ownsSlot = (): boolean => this.computerStatusPending.get(cacheKey)?.current === current;
    const encId = segment((row.id || '').trim());
    const path = row.isLinuxDesktop()
      ? '/api/v1/machines/' + encId + '/desktop'
      : '/api/v1/machines/' + encId + '/computer';
    const work = repo.call(path, 'GET', {}, '', current).then((res: Record<string, Object>): Record<string, Object> | undefined => {
      if (!current() || !ownsSlot() || !this.model.connected) return undefined;
      this.host.computerStatusCache().set(cacheKey, { data: res, fetchedAt: Date.now(), generation, scope });
      return res;
    }, (error: Object): Promise<Record<string, Object> | undefined> => {
      if (!current() || !ownsSlot() || !this.model.connected) return Promise.resolve(undefined);
      return Promise.reject(error);
    }).finally((): void => {
      if (ownsSlot()) this.computerStatusPending.delete(cacheKey);
    });
    this.computerStatusPending.set(cacheKey, { current, work });
    return work;
  }

  rowUpdatedTimestamp(row: ResourceRow): number {
    const data = row.readData();
    const raw = Wire.text(data, 'updated_at', Wire.text(data, 'last_at', Wire.text(data, 'created_at')));
    const parsed = raw ? Date.parse(raw) : NaN;
    return Number.isFinite(parsed) ? parsed : Date.now();
  }

  indexDirectoryArchive(): void {
    if (!this.model.archiveStore.isOpen()) return;
    const scope = this.model.archiveScope();
    if (!scope || !this.model.archiveStore.isScopeCurrent(scope)) return;
    const items: ArchiveConversationInput[] = [];
    const combined = this.model.conversations.concat(this.model.sessions);
    for (let i = 0; i < combined.length; i++) {
      const row = combined[i];
      const sid = row.session || row.id;
      if (!sid) continue;
      const data = row.readData();
      const chatKey = encodeArchiveChatKey(row.kind || 'conversation', row.machine || '', sid);
      const summary = Wire.text(data, 'last_text') || row.detail || Wire.text(data, 'cwd') || '';
      const title = row.title || sid;
      items.push({
        id: chatKey,
        title,
        summary,
        updatedAt: this.rowUpdatedTimestamp(row)
      });
    }
    if (items.length > 0) {
      void this.model.archiveStore.indexConversations(scope, items).catch((): void => {});
    }
  }

  rowFromArchiveHit(hit: ArchiveSearchHit): ResourceRow | undefined {
    if (hit.scope && hit.scope !== this.model.archiveScope()) return undefined;
    if (hit.kind === 'knowledge') {
      const found = this.model.knowledge.find((r: ResourceRow): boolean => r.id === hit.refId);
      if (found) return found;
      const row = ResourceRow.from(
        Wire.payload(['id', 'title', 'content', 'kind'], [hit.refId, hit.title, hit.body, hit.chatKey]),
        'knowledge'
      );
      row.group = this.model.profile.id;
      row.manager = this.model.profile.manager;
      return row;
    }
    const parts = decodeArchiveChatKey(hit.chatKey);
    if (!parts) return undefined;
    const pool = parts.kind === 'session' ? this.model.sessions.concat(this.model.archives.rows) : this.model.conversations;
    const existing = pool.find((r: ResourceRow): boolean =>
      (!parts.machineId || r.machine === parts.machineId) && (r.session || r.id) === parts.sessionId
    );
    if (existing) return existing;
    const data = Wire.payload(
      ['id', 'session_id', 'machine_id', 'title', 'last_text'],
      [parts.sessionId, parts.sessionId, parts.machineId, hit.title || parts.sessionId, hit.snippet || hit.body]
    );
    const row = ResourceRow.from(data, parts.kind === 'session' ? 'session' : 'conversation');
    row.group = this.model.profile.id;
    row.manager = this.model.profile.manager;
    return row;
  }

  rowFromRagCitation(citation: LocalRagCitation): ResourceRow | undefined {
    const syntheticHit: ArchiveSearchHit = {
      scope: citation.scope,
      kind: citation.kind,
      refId: citation.itemId,
      chatKey: citation.targetKey,
      title: citation.title,
      body: citation.excerpt,
      timestamp: 0,
      score: 1,
      snippet: citation.excerpt,
      ranges: []
    };
    return this.rowFromArchiveHit(syntheticHit);
  }

  rowFromVisualHit(hit: VisualSearchHit): ResourceRow | undefined {
    if (!hit.sessionId) return undefined;
    // VisionKit uses a different key from the epoch-scoped text archive.
    const scope = toAlphanumericVisionScope(this.model.demo ? 'demo' : this.model.profile.id,
      this.model.demo ? 'demo' : this.model.profile.manager);
    const payload = Wire.object(Wire.record(hit), 'payload');
    if ((hit.scope !== undefined && hit.scope !== scope) ||
        (Wire.has(payload, 'scope') && payload['scope'] !== scope)) return undefined;
    const pool = this.model.conversations.concat(this.model.sessions).concat(this.model.archives.rows);
    const existing = pool.find((r: ResourceRow): boolean =>
      (!hit.machineId || r.machine === hit.machineId) && (r.session || r.id) === hit.sessionId
    );
    if (existing) return existing;
    const data = Wire.payload(
      ['id', 'session_id', 'machine_id', 'title', 'last_text'],
      [hit.sessionId, hit.sessionId, hit.machineId, hit.title || hit.sessionId, hit.snippet]
    );
    const row = ResourceRow.from(data, 'conversation');
    row.group = this.model.profile.id;
    row.manager = this.model.profile.manager;
    return row;
  }
  acceptPlanEvent(data: Record<string, Object>): void {
    const planObj = Wire.object(data, 'plan');
    const planId = (Wire.text(planObj, 'id') || Wire.text(data, 'plan_id') || Wire.text(data, 'id')).trim();
    const conv = (Wire.text(planObj, 'conversation') || Wire.text(data, 'conversation')).trim();
    const planMgr = Wire.text(planObj, 'manager') || Wire.text(data, 'manager') || '';
    const planState = (Wire.text(planObj, 'state') || Wire.text(data, 'state')).trim();
    if (planId && conv) {
      const canonicalConv = this.canonicalPlanConversationId(conv, planMgr);
      const scopeKey = this.planScopeKey(canonicalConv, planMgr);
      if (scopeKey) {
        const prevMerged = this.reconcilePlanAliasKeys(canonicalConv, planMgr);
        const planKey = scopeKey + '\u0000' + planId;
        const nextSet = new Set<string>(prevMerged.baseSet);
        let nextOpen: boolean | undefined;
        if (planState === 'open') {
          nextOpen = true;
          nextSet.add(planId);
        } else if (planState) {
          nextOpen = false;
          nextSet.delete(planId);
        }
        const prevAuth = this.wsPlanAuthorityByKey.get(planKey);
        let authorityChanged = false;
        if (nextOpen !== undefined) {
          if (!prevAuth || prevAuth.open !== nextOpen) authorityChanged = true;
          this.wsPlanAuthorityByKey.set(planKey, {
            open: nextOpen,
            seq: ++this.planAuthoritySeq,
            isFeed: false,
            order: ++this.planWriteOrder
          });
        }
        const setChanged = prevMerged.changed || !this.setsEqual(prevMerged.origCanonicalSet, nextSet);
        if (setChanged) {
          if (nextSet.size > 0) this.openPlanIdsByConversation.set(scopeKey, nextSet);
          else this.openPlanIdsByConversation.delete(scopeKey);
        }
        if (setChanged || authorityChanged) {
          this.model.pendingSignalsRev++;
          this.host.refreshMainBackgroundProjection();
        }
      }
    }
  }

  private deletedConversationIds(assistant: Record<string, Object>): Set<string> {
    const ids = new Set<string>();
    if (!this.deletedConversationTombstones.size) return ids;
    const scope = this.model.scope();
    const incoming = Wire.rows(assistant, 'conversations');
    const defaultMachine = Wire.text(assistant, 'machine_id');
    const byIdAny = new Map<string, number>();
    const bySidAny = new Map<string, number>();
    const byIdWildcard = new Map<string, number>();
    const bySidWildcard = new Map<string, number>();
    const byMachineId = new Map<string, number>();
    const byMachineSid = new Map<string, number>();
    for (let i = 0; i < incoming.length; i++) {
      const data = incoming[i];
      const machine = Wire.text(data, 'machine_id', defaultMachine);
      const cid = Wire.text(data, 'id'), sid = Wire.text(data, 'session_id');
      if (cid) {
        if (!byIdAny.has(cid)) byIdAny.set(cid, i);
        if (!machine) {
          if (!byIdWildcard.has(cid)) byIdWildcard.set(cid, i);
        } else {
          const mk = machine + '\0' + cid;
          if (!byMachineId.has(mk)) byMachineId.set(mk, i);
        }
      }
      if (sid) {
        if (!bySidAny.has(sid)) bySidAny.set(sid, i);
        if (!machine) {
          if (!bySidWildcard.has(sid)) bySidWildcard.set(sid, i);
        } else {
          const mk = machine + '\0' + sid;
          if (!byMachineSid.has(mk)) byMachineSid.set(mk, i);
        }
      }
    }
    const earliestIndex = (a: number | undefined, b: number | undefined): number => {
      if (a === undefined) return b === undefined ? -1 : b;
      if (b === undefined) return a;
      return a < b ? a : b;
    };
    this.deletedConversationTombstones.forEach((entry: DeletedConversation): void => {
      if (entry.scope !== scope) return;
      // An early tombstone can name only the backing session or only the public id.
      let idx = -1;
      if (!entry.machine) {
        idx = earliestIndex(
          entry.id ? byIdAny.get(entry.id) : undefined,
          entry.session ? bySidAny.get(entry.session) : undefined
        );
      } else {
        const exactIdx = earliestIndex(
          entry.id ? byMachineId.get(entry.machine + '\0' + entry.id) : undefined,
          entry.session ? byMachineSid.get(entry.machine + '\0' + entry.session) : undefined
        );
        const wildIdx = earliestIndex(
          entry.id ? byIdWildcard.get(entry.id) : undefined,
          entry.session ? bySidWildcard.get(entry.session) : undefined
        );
        idx = earliestIndex(exactIdx >= 0 ? exactIdx : undefined, wildIdx >= 0 ? wildIdx : undefined);
      }
      const record = idx >= 0 ? incoming[idx] : undefined;
      if (record) {
        entry.session = Wire.text(record, 'session_id') || entry.session;
        entry.id = Wire.text(record, 'id') || entry.id;
      }
      ids.add(entry.id);
      ids.add(entry.session);
    });
    return ids;
  }

  private deletionMatches(entry: DeletedConversation, row: ResourceRow): boolean {
    if (entry.machine && row.machine && entry.machine !== row.machine) return false;
    if (row.manager && row.manager !== this.model.profile.manager) return false;
    return row.id === entry.id || row.id === entry.session || row.session === entry.session || row.session === entry.id;
  }

  private deletedRowMatcher(ids: Set<string>): (row: ResourceRow) => boolean {
    const scope = this.model.scope(), manager = this.model.profile.manager;
    const wildcardIds = new Set<string>(), allIds = new Set<string>(), machineIds = new Set<string>();
    this.deletedConversationTombstones.forEach((entry: DeletedConversation): void => {
      if (entry.scope !== scope) return;
      const tokens: string[] = entry.session && entry.session !== entry.id ? [entry.id, entry.session] : [entry.id];
      for (let i = 0; i < tokens.length; i++) {
        const tok = tokens[i];
        if (!tok || !ids.has(tok)) continue;
        if (!entry.machine) wildcardIds.add(tok);
        else {
          allIds.add(tok);
          machineIds.add(entry.machine + '\0' + tok);
        }
      }
    });
    const matchesToken = (machine: string, tok: string): boolean => {
      if (!tok) return false;
      if (wildcardIds.has(tok)) return true;
      return !machine ? allIds.has(tok) : machineIds.has(machine + '\0' + tok);
    };
    return (row: ResourceRow): boolean => {
      if (row.manager && row.manager !== manager) return false;
      return matchesToken(row.machine, row.id) || (row.session !== row.id && matchesToken(row.machine, row.session));
    };
  }

  private deletedRow(row: ResourceRow, ids: Set<string>): boolean {
    if (!ids.has(row.id) && !ids.has(row.session)) return false;
    return this.deletedRowMatcher(ids)(row);
  }

  private withoutDeletedSessions(rows: ResourceRow[], ids: Set<string>): ResourceRow[] {
    if (!ids.size) return rows;
    const isDeleted = this.deletedRowMatcher(ids);
    // An unrelated Agent session can share the conversation's ID.
    return rows.filter((row: ResourceRow): boolean =>
      !Wire.bool(row.readData(), 'assistant') || !isDeleted(row));
  }

  private reconcileDeletedConversations(startEpoch: number, sessions: ResourceRow[], conversations: ResourceRow[]): void {
    if (!this.deletedConversationTombstones.size) return;
    const scope = this.model.scope(), manager = this.model.profile.manager;
    const liveAny = new Set<string>(), liveWildcard = new Set<string>(), liveByMachine = new Set<string>();
    const indexRow = (row: ResourceRow): void => {
      if (row.manager && row.manager !== manager) return;
      const tokens: string[] = row.session && row.session !== row.id ? [row.id, row.session] : [row.id];
      for (let i = 0; i < tokens.length; i++) {
        const tok = tokens[i];
        if (!tok) continue;
        liveAny.add(tok);
        if (!row.machine) liveWildcard.add(tok);
        else liveByMachine.add(row.machine + '\0' + tok);
      }
    };
    for (let i = 0; i < conversations.length; i++) indexRow(conversations[i]);
    for (let i = 0; i < sessions.length; i++) {
      if (Wire.bool(sessions[i].readData(), 'assistant')) indexRow(sessions[i]);
    }
    const stillPresent = (entry: DeletedConversation): boolean => {
      const tokens: string[] = entry.session && entry.session !== entry.id ? [entry.id, entry.session] : [entry.id];
      for (let i = 0; i < tokens.length; i++) {
        const tok = tokens[i];
        if (!tok) continue;
        if (!entry.machine ? liveAny.has(tok) : (liveWildcard.has(tok) || liveByMachine.has(entry.machine + '\0' + tok))) {
          return true;
        }
      }
      return false;
    };
    this.deletedConversationTombstones.forEach((entry: DeletedConversation, key: string): void => {
      if (entry.scope !== scope || entry.epoch > startEpoch) return;
      if (stillPresent(entry)) return;
      this.deletedConversationTombstones.delete(key);
    });
  }

  /** A pending select cannot commit an identity retired during its outgoing draft write. */
  selectionFence(row: ResourceRow): () => boolean {
    const assistant = row.kind === 'conversation' || (row.kind === 'session' && Wire.bool(row.data(), 'assistant'));
    if (!assistant) return (): boolean => true;
    const listed = row.kind === 'conversation' ? this.model.conversations : this.model.sessions;
    const retired = !listed.includes(row) && this.deletedRow(row, new Set<string>([row.id, row.session]));
    this.openingConversation = retired ? undefined : row;
    return (): boolean => this.openingConversation === row;
  }

  /** Session aliases are eligible only when the roster actually identifies an assistant. */
  deletionAliases(machine: string, id: string, session: string): string[] {
    const aliases: string[] = [];
    const scope = this.model.scope();
    for (const row of this.model.sessions) {
      if (Wire.bool(row.readData(), 'assistant') && this.deletionMatches({ scope, machine, id, session, epoch: 0 }, row)) {
        aliases.push(this.model.target(row));
      }
    }
    return aliases;
  }

  async persistDeletion(scope: string, id: string, session: string, machine: string, keys: Set<string>): Promise<void> {
    const owner = this.host.heldOwner();
    this.host.replaceHeldReceipts(owner, this.host.heldReceipts(owner).filter((receipt: HeldActionReceipt): boolean =>
      receipt.scope !== scope || !keys.has(receipt.target)));
    const matches = (row: Record<string, Object>): boolean => {
      const mid = Wire.text(row, 'machine');
      if (machine && mid && machine !== mid) return false;
      return Wire.text(row, 'id') === id || (Wire.text(row, 'session') || Wire.text(row, 'id')) === session;
    };
    await new ChatDraftStore(this.host.local()).pruneSessionSnapshot(scope, (snapshot: Record<string, Object>): void => {
      snapshot['conversations'] = Wire.rows(snapshot, 'conversations').filter((row: Record<string, Object>): boolean => !matches(row));
      snapshot['sessions'] = Wire.rows(snapshot, 'sessions').filter((row: Record<string, Object>): boolean =>
        !matches(row) || !Wire.bool(Wire.parse(Wire.text(row, 'raw', '{}')), 'assistant'));
      snapshot['heldActions'] = Wire.rows(snapshot, 'heldActions').filter((action: Record<string, Object>): boolean =>
        !keys.has(Wire.text(action, 'target')));
      const sidebar = Wire.text(snapshot, 'sidebarConfig');
      if (sidebar) snapshot['sidebarConfig'] = JSON.stringify(removeConversationFromSidebarConfig(Wire.parse(sidebar), id));
    });
  }

  /** Apply exactly once until an authoritative post-delete roster confirms absence. */
  removeConversation(convId: string, machine: string = '', sessionId: string = ''): boolean {
    if (!convId) return false;
    const row = this.conversationById(convId, machine);
    const session = sessionId || row?.session || convId;
    const owner = machine || row?.machine || '';
    const scope = this.model.scope();
    const key = JSON.stringify([scope, owner, session]);
    if (this.deletedConversationTombstones.has(key)) return false;
    const removed: DeletedConversation = { scope, id: convId, machine: owner, session, epoch: ++this.deletionEpoch };
    this.deletedConversationTombstones.set(key, removed);
    if (this.openingConversation && this.deletionMatches(removed, this.openingConversation)) this.openingConversation = undefined;
    this.savedSnapshotStamp = '';
    this.lastSnapshotSaveAt = 0;
    const deleted = new Set<string>([convId, session]);
    const isDeleted = this.deletedRowMatcher(deleted);
    this.model.conversations = this.model.conversations.filter((item: ResourceRow): boolean => !isDeleted(item));
    this.model.sessions = this.withoutDeletedSessions(this.model.sessions, deleted);
    this.rosterPublicationEpoch++;
    // The tray and sidebar are keyed by public ID, not by machine.
    if (!this.conversationById(convId, '')) {
      this.model.conversationTrays.delete(this.conversationTrayKey(convId));
      this.model.conversationTrayRevision++;
      if (this.model.sidebarConfig) {
        const cleaned = JSON.stringify(removeConversationFromSidebarConfig(Wire.parse(this.model.sidebarConfig), convId));
        if (cleaned !== this.model.sidebarConfig) this.model.sidebarConfig = cleaned;
      }
    }
    this.host.publishDirectory();
    return true;
  }
}
