import { turnChangesFromWork } from '../core/WorkPresentation';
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
  CONVERSATION_ORDER_UNSUPPORTED,
  ConversationOrderCoordinator,
  afterConversationMove,
  afterConversationStep,
  moveConversationIndices,
  parseConversationOrder,
  sortByConversationOrder
} from '../core/ConversationOrder';
import type { ShareHandoffEnvelope } from '../core/ShareExtensionFlow';
import {
  emptyColdStartMetrics,
  executeColdStartStages,
  finalizeColdStartMetrics,
  formatColdStartMetricsSummary
} from './ClientBootstrap';
import type { ColdStartMetrics } from './ClientBootstrap';
import type { BotmuxAttachmentMeta, BotmuxDisplayMode, BotmuxMessage } from '../core/BotmuxPresentation';
import type { BackgroundRound } from '../core/BackgroundActivity';
import { activityFeedRound, splitBackgroundRounds } from '../core/BackgroundActivity';
import type { TailBranchSummary, ViewerRole } from '../core/RewindEdit';
import type { MentionContextPayload } from '../core/MentionMenu';
import { parseBranchGroup } from '../core/RewindEdit';
import type { HubAccess } from '../core/HubAccess';
import { liftedMessageWords, markdownVisibleText, parseMarkdown } from '../core/Markdown';
import type { ConversationRecapItem } from './Wire';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { AssistantViewModel } from './AssistantView';
import { SshTunnel } from './SshTunnel';
import type { SshProxyLease } from './SshTunnel';
import type { PairingSshRoute } from './PairingSsh';
import { KnowledgeRecording } from './KnowledgeRecording';
import { deviceLook } from './DeviceLook';
import { storedPhoneInterfaceStyle } from '../core/PhoneInterfaceStyle';
import { clientLocale, initializeClientLanguage, setClientLanguage } from '../core/ClientLocale';
import { dictationLocale, dictationTexts } from '../core/DictationLanguage';
import { ChatSendFeedback } from '../core/ChatSendFeedback';
import { dictationPreference } from '../platform/DictationPreference';
import { i18n } from '@kit.LocalizationKit';
import { DemoRepository } from './DemoRepository';
import { NavigationContext } from './NavigationContext';
import { utf8Bytes } from '../core/TranscriptCache';
import { decodeSessionSnapshot } from '../core/SessionSnapshot';
import { ChatDraftStore, ChatDraft, ChatOutboxEntry, DraftForwardImage, draftForwardRows } from './ChatDraftStore';
import { clearImagePreviews } from '../platform/NativePreview';
import { forwardPrefix, forwardOrigin, forwardGroups } from '../core/ChatForwardWire';
import { parseReplyTokenUsage } from '../core/ChatDiagnostics';
import { evaluateHubCompat } from '../core/HubCompat';
import type { HubCompatState } from '../core/HubCompat';
import type { HealthSnapshotBacking } from '../platform/NativeHealthSync';
import { replyTranslationStore, ReplyTranslationOwner } from './ReplyTranslationStore';
import type { ReplyTranslationMode, TranslationPrefsData } from '../core/ReplyTranslation';
import { conversationTopicsStore } from './ConversationTopicsStore';
import { parseMessageContent } from '../core/MessageContent';
import {
  DELEGATED_KEPT_MAX,
  SECRET_HANDOFF_REFUSED_CODE,
  SECRET_RUN_ENV_REFUSED_CODE,
  buildOwnerApprovalReplyBody,
  decodeInteractionDecision,
  extractOwnerApprovalPhrase,
  firstBlockingDecision,
  interactionCanSubmit,
  interactionCanUseOwnerApprovalPhrase,
  interactionRawData,
  interactionResolution,
  isPersonaAskUserQuestion,
  outboundSenderErrorKey,
  parseDelegatedQuestions,
  parseInteractionReansweredEvent,
  parseResolutionInfo,
  reanswerErrorKey
} from './InteractionDecision';
import type { DelegatedAnswer, DelegatedQuestion } from '../core/DelegateDecisions';
import { answeredViaToWire, parseAnsweredVia } from '../core/SupervisionFleet';
import { ChatAttachments } from './ChatAttachments';
import { AgentAttentionCard, agentAttentionCards, assistantQuestionEvidenceRows, waitingAgentBadge } from './AgentAttention';
import type { AssistantQuestionEvidenceRow } from './AgentAttention';
import type { PreparedAttachmentSend } from './ChatAttachments';
import { nativeNotifications } from '../platform/NativeNotifications';
import { nativeLiveView } from '../platform/NativeLiveView';
import type { LiveViewPrefsStorage } from '../platform/NativeLiveView';
import { resolveManagerScope } from '../core/ScopePolicy';
import { SessionWorkspace } from './SessionWorkspace';
import { bundleManager, common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import { HubTransport, EndpointConfig, HttpFailure } from '../platform/HubTransport';
import { CredentialVault } from '../platform/CredentialVault';
import { LocalStore } from '../platform/LocalStore';
import { sessionRelations, SessionRelations, unavailableSessionSources } from './SessionRelations';
import { SessionArchive } from './SessionArchive';
import { HubRepository, segment } from './HubRepository';
import { groupUserImages, transcriptItemImageVersion, transcriptItemSourceMachine } from '../core/MessageImageGallery';
import { Wire, ResourceRow, ChatMessage, Decision, HubProfile, HeldAgentMessage, ImageLimits } from './Wire';
import { tr, Strings } from '../design/Strings';
import { withSourceContext, messageDisplay } from './Compatibility';
import { MutationRecord, MutationStore } from './MutationStore';
import { TranscriptModel } from './TranscriptModel';
import type { TranscriptLoadState } from './TranscriptModel';
import type { ItemsErrorKind } from '../core/ItemsLoadRecovery';
import { Pairing, PairingTarget } from '../platform/Pairing';
import type { NetBearerKind } from '../platform/NativeNetResilience';
import {
  CENTER_RECHECK_MS,
  buildMeshRouteCandidates,
  canonicalUrlKey,
  candidateTlsPin,
  isAllowedAltAddress,
  isPrivateOrLanHost,
  normalizeAltCandidateUrl,
  resolveHelloHubIdentity
} from '../core/MeshPairing';
import type { MeshRouteCandidate } from '../core/MeshPairing';
import { HubRoutePreferences } from '../core/HubRoutePreferences';
import type { HubRouteTransport } from '../core/HubRoutePreferences';
import type { RouteMeasurement } from '../core/HubRouteSelection';
import { ConversationPlanReplay } from '../core/ConversationPlan';
import type { ConversationPlan } from '../core/ConversationPlan';
import { isAgentInput, recordedDuration } from '../core/AgentEvents';
import { scopeKey, sessionCapabilities, projectToolTurn, TranscriptReducer, projectTranscriptRows, transcriptRecord, displayQuestionReply } from '../core/Domain';
import type { TranscriptProjectionMemory, TranscriptDisplayRow, SessionCapabilityInput, EffectiveSessionCapabilities, TranscriptItem, TranscriptSnapshot, JsonObject, ToolTurnProjection, WorkInspectionStep } from '../core/Domain';
import { extractPublishedModules, isRecordingModuleAllowed, parseStoredHubModules, serializeStoredHubModules } from '../core/XiaoYiActions';
import { LARK_MODULE_FEATURE, MAIL_MODULE_FEATURE, hasRegisteredPushRoute, isHubModuleAllowed, parseHiddenHubPages } from '../core/HubModules';
import { buildNextSuggestionsPayload, parseAssistantNextSuggestions, resolveAuthoritativeNextSuggestions } from '../core/NextSuggestions';
import { decodeContinuationState } from '../core/ContinuationState';
import {
  COUNTS_VIEW_FEATURE,
  canonicalAgentsNeedsYouCount,
  canonicalPersonaCardsCount,
  canonicalTodosNeedsYouCount,
  countsRosterEntryFromData,
  decodeStoredCountsViews,
  encodeStoredCountsViews,
  parseCountsFrame,
  reconcileCountsViewsWithRoster,
  reduceCountsViews
} from '../core/CountsView';
import {
  buildIntegrationsV2TogglePayload,
  shouldUseIntegrationsV2,
  supportsIntegrationsProjectionFromRoster
} from '../core/IntegrationsV2';
import { buildTimelineHighlightsTogglePayload } from '../core/LabsSettings';
import {
  buildIntelligentUIV1TogglePayload,
  buildVisualAnswersDensityPayload,
  isIntelligentUIV1Supported,
  isVisualAnswersDensitySupported,
  resolveIntelligentUIV1Enabled,
  resolveVisualAnswersDensity
} from '../core/LabsSettings';
import type { VisualAnswersDensity } from '../core/LabsSettings';
import type { AssistantLaunchComputer, AssistantLeaderInfo, ConversationSwitchReport, ConversationSwitchesRequestOptions, RawMachineRecordLike } from '../core/MultiComputerLaunch';
import {
  buildConversationSwitchesPayload,
  eligibleAssistantLaunchComputers,
  parseAssistantLeadersResponse,
  parseConversationSwitchReport
} from '../core/MultiComputerLaunch';
import type { ClaudeTakeoverCapability, ClaudeTakeoverPlan } from '../core/ClaudeTakeover';
import {
  canForkFallbackForClaudeTakeover,
  extractClaudeTakeoverCapability,
  isClaudeTakeoverOffered,
  parseClaudeTakeoverPlan
} from '../core/ClaudeTakeover';
import type { CountsManagerRosterEntry, KeptHubCountsViews } from '../core/CountsView';
import type { EngineSwitchContext } from '../core/EngineSwitch';
import { buildDeviceRegisterPayload, deviceRegisterPath } from '../core/NotificationSettings';
import { clearWidgetSnapshot, scheduleWidgetSnapshotSync } from '../platform/NativeFormSync';
import { todayTokensFromMetrics, todayTokensFromUsageDays } from '../core/TokenUsage';
import { QuestionReadsBook } from '../core/QuestionReads';
import type { QuestionReadsSnapshot } from '../core/QuestionReads';
import {
  ARCHIVE_SEARCH_FEATURE,
  isShortArchivedSessionPrefix,
  parseArchiveSource,
  runtimeSessionExactLookupPath
} from '../core/AssistantSearch';
import type { RuntimeSessionSearchItem } from '../core/AssistantSearch';
import {
  buildNavigationPutPayload,
  emptySidebarPagesConfig,
  mergeNavigationRecord,
  readSidebarPages,
  serializeSidebarPagesForWire
} from '../core/SidebarNavigation';
import type { NavigationPatchOptions, NavigationSyncStatus, SidebarPagesConfig } from '../core/SidebarNavigation';
import { assistantWatchesEventMatchesManager } from '../core/AssistantWatches';
import { IndexedArchiveStore } from '../platform/IndexedArchiveStore';
import type {
  ArchiveConversationInput,
  ArchiveKnowledgeInput,
  ArchiveMessageInput
} from '../platform/IndexedArchiveStore';
import { decodeArchiveChatKey, encodeArchiveChatKey } from '../core/OfflineArchiveSearch';
import type { ArchiveSearchHit, ArchiveSearchKind } from '../core/OfflineArchiveSearch';
import {
  OfflineOutboxQueue,
  canAutoSendOfflineItem,
  canManualSendOfflineItem
} from '../core/OfflineOutboxQueue';
import type { OfflineOutboxItem } from '../core/OfflineOutboxQueue';
import { LocalAiBridge } from '../platform/LocalAiBridge';
import type { LocalAiDiagnostics } from '../platform/LocalAiBridge';
import { ConfidentialVault } from '../platform/ConfidentialVault';
import type { ConfidentialVaultStatus } from '../platform/ConfidentialVault';
import type { LocalRagAnswer, LocalRagCitation, VisualSearchHit } from '../core/LocalRagEngine';
import { nativePushKit } from '../platform/NativePushKit';
import type { PushKitDiagnosticsSnapshot } from '../core/PushKitDiagnostics';

export interface LocalAiDiagnosticsSnapshot {
  readonly ai: LocalAiDiagnostics;
  readonly vault: ConfidentialVaultStatus;
}

const CLIENT_CLOSEOUT_MARKDOWN_FEATURE: string = 'closeout.markdown.v1';

const TODOS_V2_AUTO_SEEN_CHOICES: string[] = ['off', 'subtasks', 'all_autonomous'];
const TODOS_V2_REVIEW_SLA_CHOICES: number[] = [0, 12, 24, 48];
const TODOS_V2_CAN_WAIT_SLA_CHOICES: number[] = [0, 24, 48, 72];
const TODOS_V2_DIGEST_CHOICES: number[] = [0, 30, 60, 120];
const TODOS_V2_QUIET_RE: RegExp = /^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$/;

export interface ClientTodosV2AttentionPrefs {
  readonly todos_v2_auto_seen: string;
  readonly todos_v2_pending_review_sla_hours: number;
  readonly todos_v2_can_wait_sla_hours: number;
  readonly todos_v2_fold_children: boolean;
  readonly todos_v2_quiet_hours: string;
  readonly todos_v2_digest_window_minutes: number;
}

function validTodosV2QuietHours(raw: string): boolean {
  if (raw === '') return true;
  const m = TODOS_V2_QUIET_RE.exec(raw);
  return !!m && `${m[1]}:${m[2]}` !== `${m[3]}:${m[4]}`;
}

function defaultClientTodosV2Prefs(): ClientTodosV2AttentionPrefs {
  return {
    todos_v2_auto_seen: 'all_autonomous',
    todos_v2_pending_review_sla_hours: 24,
    todos_v2_can_wait_sla_hours: 48,
    todos_v2_fold_children: true,
    todos_v2_quiet_hours: '',
    todos_v2_digest_window_minutes: 0
  };
}

function resolveClientTodosV2Prefs(raw: Record<string, Object> | undefined, prev?: ClientTodosV2AttentionPrefs): ClientTodosV2AttentionPrefs {
  const base = prev || defaultClientTodosV2Prefs();
  if (!raw) return base;
  const autoRaw = raw['todos_v2_auto_seen'];
  const autoSeen = typeof autoRaw === 'string' && TODOS_V2_AUTO_SEEN_CHOICES.includes(autoRaw) ? autoRaw : base.todos_v2_auto_seen;
  const pendingRaw = raw['todos_v2_pending_review_sla_hours'];
  const pending = typeof pendingRaw === 'number' && TODOS_V2_REVIEW_SLA_CHOICES.includes(pendingRaw) ? pendingRaw : base.todos_v2_pending_review_sla_hours;
  const waitRaw = raw['todos_v2_can_wait_sla_hours'];
  const wait = typeof waitRaw === 'number' && TODOS_V2_CAN_WAIT_SLA_CHOICES.includes(waitRaw) ? waitRaw : base.todos_v2_can_wait_sla_hours;
  const foldRaw = raw['todos_v2_fold_children'];
  const fold = typeof foldRaw === 'boolean' ? foldRaw : base.todos_v2_fold_children;
  const quietRaw = raw['todos_v2_quiet_hours'];
  const quiet = typeof quietRaw === 'string' && validTodosV2QuietHours(quietRaw.trim()) ? quietRaw.trim() : base.todos_v2_quiet_hours;
  const digestRaw = raw['todos_v2_digest_window_minutes'];
  const digest = typeof digestRaw === 'number' && TODOS_V2_DIGEST_CHOICES.includes(digestRaw) ? digestRaw : base.todos_v2_digest_window_minutes;
  return {
    todos_v2_auto_seen: autoSeen,
    todos_v2_pending_review_sla_hours: pending,
    todos_v2_can_wait_sla_hours: wait,
    todos_v2_fold_children: fold,
    todos_v2_quiet_hours: quiet,
    todos_v2_digest_window_minutes: digest
  };
}

function managerHeaderMap(managerId: string): Record<string, string> {
  const clean = (managerId || '').trim();
  const headers: Record<string, string> = {};
  if (clean) headers['X-Persona-Manager'] = clean;
  return headers;
}

function isTasksKernelSupported(raw: Record<string, Object> | undefined): boolean {
  return !!raw && typeof raw['tasks_kernel'] === 'boolean';
}

function resolveTasksKernelEnabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['tasks_kernel'];
  return typeof flag === 'boolean' ? flag : fallback;
}

function buildTasksKernelTogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['tasks_kernel'] = value;
  payload['expected_tasks_kernel'] = expected;
  return payload;
}

function parseAssistantLabsSeen(raw: Record<string, Object> | undefined): string[] | null {
  if (!raw || !Array.isArray(raw['labs_seen'])) return null;
  const out: string[] = [];
  for (const item of raw['labs_seen'] as Object[]) {
    if (typeof item === 'string' && item.trim() && !out.includes(item.trim())) out.push(item.trim());
  }
  return out;
}




interface ExpandedAttachmentList {
  attachmentOnly: boolean;
  history: string;
  seq: number;
  at: number;
  preview: string;
  images: string[];
  files: string[];
}

interface ComposerSessionSnapshot {
  row: ResourceRow;
  raw: string;
  data: Record<string, Object>;
  capabilities: EffectiveSessionCapabilities;
}

interface DirectoryCopy { row: ResourceRow; key: string; assistant: boolean; }
interface DevicePreferenceChange { appearance?: number; style?: string; alerts?: boolean; }
interface HeldActionReceipt { scope: string; pairing: number; target: string; expected: HeldAgentMessage; deleted: boolean; }

export interface ClientViewLease {
  readonly storageKey?:string;
  readonly epoch: number;
  valid: () => boolean;
  read: () => Promise<string>;
  write: (value: string) => Promise<void>;
  clearIfUnchanged: (expected: string) => Promise<void>;
}

class LocalLiveViewPrefsStorage implements LiveViewPrefsStorage {
  private readonly store: LocalStore;
  constructor(store: LocalStore) { this.store = store; }
  get(key: string): Promise<string | undefined> { return this.store.get(key); }
  put(key: string, value: string): Promise<void> { return this.store.put(key, value); }
}

class LocalHealthSnapshotStorage implements HealthSnapshotBacking {
  private readonly store: LocalStore;
  constructor(store: LocalStore) { this.store = store; }
  get(key: string): Promise<string> { return this.store.get(key); }
  put(key: string, value: string): Promise<void> { return this.store.put(key, value); }
  remove(key: string): Promise<void> { return this.store.remove(key); }
}

class PhoneListRead {
  change: number = 0;
  snapshot: string = '';
  pendingKey: string = '';
  pending: Promise<void> | undefined;
}

class PendingContinuationDraft {
  readonly profileScope: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly draft: string;
  constructor(profileScope: string, machineId: string, sessionId: string, draft: string) {
    this.profileScope = profileScope;
    this.machineId = machineId;
    this.sessionId = sessionId;
    this.draft = draft;
  }
}

export class SideLandingTarget {
  readonly parentKey: string;
  readonly sideRow: ResourceRow;
  constructor(parentKey: string, sideRow: ResourceRow) {
    this.parentKey = parentKey;
    this.sideRow = sideRow;
  }
}

export type WidgetTodoToggleResult = 'applied' | 'drop' | 'retry';

interface CachedComputerStatus {
  data: Record<string, Object>;
  fetchedAt: number;
  generation: number;
  scope: string;
}

@ObservedV2
export class ClientModel {
  readonly ssh: SshTunnel = new SshTunnel();
  private static pairingEpochs: Map<string, number> = new Map();
  pairingRevision(profileId: string = this.profile.id): number { return ClientModel.pairingEpochs.get(profileId) || 0; }
  private static forgetHooks: Set<(hubId: string, context: common.Context) => Promise<void>> = new Set();
  static registerForgetHook(hook: (hubId: string, context: common.Context) => Promise<void>): void {
    ClientModel.forgetHooks.add(hook);
  }
  private static statusHooks: Set<(pendingCount: number, workingCount: number, context: common.Context) => void> = new Set();
  static registerStatusHook(hook: (pendingCount: number, workingCount: number, context: common.Context) => void): void {
    ClientModel.statusHooks.add(hook);
  }
  private static memoryTrimHooks: Set<(level: number) => void> = new Set();
  static registerMemoryTrimHook(hook: (level: number) => void): void {
    ClientModel.memoryTrimHooks.add(hook);
  }
  private static modelSyncHooks: Set<(model: ClientModel, context: common.Context) => void> = new Set();
  static registerModelSyncHook(hook: (model: ClientModel, context: common.Context) => void): void {
    ClientModel.modelSyncHooks.add(hook);
  }
  private notifyModelSyncHooks(): void {
    if (!this.context || this.detached) return;
    for (const hook of ClientModel.modelSyncHooks) {
      try { hook(this, this.context); } catch (_) {}
    }
  }
  private notifyStatusHooks(): void {
    if (this.context && !this.detached && this.ready) {
      scheduleWidgetSnapshotSync(this.context, this);
      this.notifyModelSyncHooks();
    }
    if (this.detached || this.demo || !this.connected || !this.context || ClientModel.statusHooks.size === 0) return;
    const workingCount = this.sessions.filter((s: ResourceRow): boolean => s.state === 'working').length;
    const pendingCount = this.phoneAgentBadge((): boolean => false);
    for (const hook of ClientModel.statusHooks) {
      try { hook(pendingCount, workingCount, this.context); } catch (_) {}
    }
  }
  private retirePairing(id: string): void { ClientModel.pairingEpochs.set(id, (ClientModel.pairingEpochs.get(id) || 0) + 1); }
  retireHubConnections(id: string): void {
    const root = this.directoryParent || this;
    if (root.profile.id === id) {
      root.stopReconnect(); root.reconnectAttempt = 0; root.generation++; root.selectionGeneration++; root.connected = false;
      root.closePendingRoute();
      root.transcript?.clearLive(); root.transcript?.pauseAutoRetry(); root.clearPendingDecisions();
      root.ssh.stop(); root.repository?.close(); root.repository = undefined;
      root.releaseTerminal();
      root.scheduleReconnect();
    }
    root.retireViews(id);
    root.publishDirectory();
  }
  @Trace ready: boolean = false;
  @Trace bootstrapMetrics: ColdStartMetrics = emptyColdStartMetrics();
  bootstrapDiagnosticsSummary(): string {
    return formatColdStartMetricsSummary(this.bootstrapMetrics);
  }
  @Trace projectsRequested: boolean = false;
  @Trace pairingLink: string = '';
  @Trace notificationTarget: string = '';
  @Trace pendingXiaoYiRoute: string = '';
  @Trace pendingShareHandoffRevision: number = 0;
  @Trace pendingShareTodoRevision: number = 0;
  @Trace pendingContinuation: string = '';
  @Trace continuationWorkbenchTab: number = 0;
  private pendingShareHandoff: ShareHandoffEnvelope | undefined = undefined;
  private pendingShareDraft: PendingContinuationDraft | undefined = undefined;
  private pendingShareTodo: ShareHandoffEnvelope | undefined = undefined;
  private pendingShareTodoLocationPrefix: string = '';
  private flushingShareTodo: boolean = false;
  private consumedShareHandoffTokens: Set<string> = new Set();
  private pendingContinuationDraft: PendingContinuationDraft | undefined = undefined;
  private pendingComposeDraft: PendingContinuationDraft | undefined = undefined;
  @Trace rememberedHubModules: string[] | null = null;
  @Trace useHerdrTabName: boolean = false;
  @Trace agentsDisplaySupported: boolean = false;
  @Trace keepSeenUnread: boolean = false;
  @Trace keepSeenUnreadSupported: boolean = false;
  @Trace hideAgentIntroducedUnread: boolean = false;
  @Trace hideAgentIntroducedUnreadSupported: boolean = false;
  @Trace agentIntroducedUnreadHintDismissed: boolean = false;
  @Trace agentsDisplaySaving: boolean = false;
  hideAgentIntroducedUnreadSaving: boolean = false;
  private agentsDisplayRevision: number = 0;
  @Trace showBotmux: boolean = true;
  @Trace showBotmuxSupported: boolean = false;
  @Trace botmuxOwnerUnionId: string | undefined = undefined;
  @Trace botmuxDisplayMode: BotmuxDisplayMode = 'decode';
  @Trace turnChangesShown: boolean | null = null;
  @Trace turnChangesConfigured: boolean = false;
  @Trace turnChangesCanWrite: boolean = false;
  @Trace turnChangesUnsupported: boolean = false;
  @Trace turnChangesSaving: boolean = false;
  @Trace turnChangesError: string = '';
  private turnChangesRevision: number = 0;
  private turnChangesPendingWrite: boolean | undefined = undefined;
  @Trace conversationOrder: string[] = [];
  private savedConversationOrder: string[] = [];
  private conversationArrange: ConversationOrderCoordinator = new ConversationOrderCoordinator();
  private botmuxDisplayModeRevision: number = 0;
  private initialSessionsListHydrated: boolean = false;
  private initialHydratedKey: string = '';
  private refreshStartedWithSessionsList: boolean = false;
  private helloHydrationKey: string = '';
  private helloHydrationPromise: Promise<void> | undefined = undefined;
  @Trace nextSuggestionsValue: boolean | null = null;
  @Trace nextSuggestionsLoaded: boolean = false;
  @Trace nextSuggestionsSaving: boolean = false;
  @Trace nextSuggestionsError: string = '';
  private nextSuggestionsRevision: number = 0;
  @Trace todosV2: boolean = true;
  @Trace todosV2Supported: boolean = false;
  @Trace todosV2Prefs: ClientTodosV2AttentionPrefs = defaultClientTodosV2Prefs();
  @Trace labsSeen: string[] | null = null;
  @Trace todosV2Saving: boolean = false;
  @Trace todosV2Conflict: boolean = false;
  @Trace todosV2Error: string = '';
  @Trace integrationsV2: boolean = true;
  @Trace integrationsV2Supported: boolean = false;
  @Trace integrationsV2Saving: boolean = false;
  @Trace integrationsV2Conflict: boolean = false;
  @Trace integrationsV2Error: string = '';
  @Trace integrationsProjectionCapable: boolean = false;
  @Trace timelineHighlights: boolean = false;
  @Trace timelineHighlightsSupported: boolean = false;
  @Trace timelineHighlightsSaving: boolean = false;
  @Trace timelineHighlightsConflict: boolean = false;
  @Trace timelineHighlightsError: string = '';
  @Trace timelineHighlightsRevision: number = 0;
  timelineHighlightsEventConversation: string = '';
  @Trace tasksKernel: boolean = false;
  @Trace tasksKernelSupported: boolean = false;
  @Trace tasksKernelSaving: boolean = false;
  @Trace tasksKernelConflict: boolean = false;
  @Trace tasksKernelError: string = '';
  @Trace intelligentUIV1: boolean = false;
  @Trace intelligentUIV1Supported: boolean = false;
  @Trace intelligentUIV1Saving: boolean = false;
  @Trace intelligentUIV1Conflict: boolean = false;
  @Trace intelligentUIV1Error: string = '';
  @Trace visualAnswersDensity: VisualAnswersDensity = 'auto';
  @Trace visualAnswersDensitySupported: boolean = false;
  @Trace visualAnswersDensitySaving: boolean = false;
  @Trace visualAnswersDensityConflict: boolean = false;
  @Trace visualAnswersDensityError: string = '';
  @Trace assistantSettingsRevision: number = 0;
  private assistantLabsRevision: number = 0;
  private assistantSettingsReadRev: number = 0;
  @Trace countsViews: KeptHubCountsViews = {};
  @Trace countsRevision: number = 0;
  @Trace pushGradingEnabled: boolean | undefined = undefined;
  private cachedPushDeviceId: string = '';
  private countsViewsKey(hubId: string): string {
    return 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':counts-view-v1';
  }
  private activeHubKey(): string {
    return this.profile.hubId || this.profile.id;
  }
  private countsAuthority(): ClientModel {
    const parent = this.directoryParent;
    if (parent && parent.activeHubKey() === this.activeHubKey()) return parent;
    return this;
  }
  private countsRosterEntries(): CountsManagerRosterEntry[] {
    return this.managers.map((row: ResourceRow): CountsManagerRosterEntry =>
      countsRosterEntryFromData(row.id, row.data(), row.isInstallingManager())
    );
  }
  helloFeaturesList(includeNotify: boolean = !this.detached && this.alerts): string[] {
    const features = nativeNotifications.features(includeNotify).slice();
    const extra: string[] = [
      COUNTS_VIEW_FEATURE,
      CLIENT_CLOSEOUT_MARKDOWN_FEATURE,
      'sessions_side_fold',
      'assistant_model_pick',
      'launcher_switch',
      'engine_switch',
      'urgent_call_ring'
    ];
    if (this.viewerRole !== 'answer_only') {
      extra.push('assistant_aside', 'session_side');
    }
    for (const f of extra) {
      if (!features.includes(f)) features.push(f);
    }
    return features;
  }
  private persistCountsViews(hub: string): void {
    if (!hub || this.demo || this.detached) return;
    const encoded = encodeStoredCountsViews(this.countsViews, hub);
    const key = this.countsViewsKey(hub);
    if (encoded) {
      this.local.put(key, encoded).catch(() => {});
    } else {
      this.local.remove(key).catch(() => {});
    }
  }
  private applyCountsRosterReconcile(hub: string): void {
    const target = this.countsAuthority();
    const activeHub = hub || target.activeHubKey();
    if (!activeHub) return;
    const features = target.features.length > 0 ? target.features : this.features;
    const roster = this !== target && this.managers.length > 0
      ? this.countsRosterEntries()
      : target.countsRosterEntries();
    const next = reconcileCountsViewsWithRoster(target.countsViews, activeHub, features, roster);
    if (next !== target.countsViews) {
      target.countsViews = next;
      target.countsRevision++;
      target.persistCountsViews(activeHub);
      target.notifyStatusHooks();
    }
  }
  async pushDeviceId(): Promise<string> {
    if (this.cachedPushDeviceId) return this.cachedPushDeviceId;
    let stored = '';
    try { stored = await this.local.get('device:push-device-id'); } catch (_) { stored = ''; }
    const clean = stored.trim();
    if (clean) {
      this.cachedPushDeviceId = clean;
      return clean;
    }
    const generated = 'harmony-' + util.generateRandomUUID();
    this.cachedPushDeviceId = generated;
    try { await this.local.put('device:push-device-id', generated); } catch (_) {}
    return generated;
  }
  async registerPushDevice(): Promise<boolean> {
    if (!this.connected && !this.demo) return false;
    const repo = this.repo();
    const generation = this.generation, scope = this.scope();
    const deviceId = await this.pushDeviceId();
    if (!this.owns(generation, scope)) return false;
    const locale = this.language === 'default' ? clientLocale(i18n.getSystemLanguage()) : this.language;
    const payload = buildDeviceRegisterPayload(deviceId, tr('phone') || 'HarmonyOS', locale);
    try {
      await repo.call(deviceRegisterPath(), 'POST', payload, '', () => this.owns(generation, scope));
      return true;
    } catch (_) {
      return false;
    }
  }
  openXiaoYiRoute(routeJson: string): void {
    if (!routeJson || routeJson.length > 16384) return;
    this.pendingXiaoYiRoute = routeJson;
  }
  receiveShareHandoff(envelope: ShareHandoffEnvelope | undefined): boolean {
    if (!envelope || !envelope.token || envelope.autoSend !== false) return false;
    if (this.consumedShareHandoffTokens.has(envelope.token)) return false;
    this.consumedShareHandoffTokens.add(envelope.token);
    if (this.consumedShareHandoffTokens.size > 64) {
      const oldest = Array.from(this.consumedShareHandoffTokens)[0];
      if (oldest !== undefined) this.consumedShareHandoffTokens.delete(oldest);
    }
    this.pendingShareHandoff = envelope;
    this.pendingShareHandoffRevision++;
    return true;
  }
  hasPendingShareHandoff(): boolean {
    return !!this.pendingShareHandoff;
  }
  consumePendingShareHandoff(): ShareHandoffEnvelope | undefined {
    const current = this.pendingShareHandoff;
    this.pendingShareHandoff = undefined;
    return current;
  }
  setPendingShareDraft(profileScope: string, machineId: string, sessionId: string, draft: string): void {
    if (!draft) {
      this.pendingShareDraft = undefined;
      return;
    }
    this.pendingShareDraft = new PendingContinuationDraft(profileScope, machineId, sessionId, draft);
  }
  clearPendingShareDraft(): void {
    this.pendingShareDraft = undefined;
  }
  hasPendingShareDraft(): boolean {
    return !!this.pendingShareDraft;
  }
  consumePendingShareDraftNow(): boolean {
    const pending = this.pendingShareDraft;
    if (!pending) return false;
    const currentScope = this.demo ? 'demo' : this.profile.id;
    const rowSid = this.selected.session || this.selected.id;
    const matchesMain = !pending.machineId && !pending.sessionId &&
      this.selected.kind === 'conversation' && (!this.mainId || this.selected.id === this.mainId);
    const matchesSession = !!pending.machineId && !!pending.sessionId &&
      this.selected.machine === pending.machineId && rowSid === pending.sessionId;
    if (pending.profileScope !== currentScope || this.draftLoading || (!matchesMain && !matchesSession)) {
      return false;
    }
    this.pendingShareDraft = undefined;
    if (!pending.draft || utf8Bytes(pending.draft) > 100000) return false;
    const existing = this.draft.trim();
    this.draft = !existing ? pending.draft : existing.includes(pending.draft) ? this.draft : this.draft.trimEnd() + '\n\n' + pending.draft;
    this.draftRevision = util.generateRandomUUID();
    this.persistDraft().catch(() => {});
    return true;
  }
  setPendingShareTodo(envelope: ShareHandoffEnvelope | undefined, locationPrefix: string = ''): void {
    if (!envelope || envelope.mode !== 'todo' || envelope.autoSend !== false) {
      this.pendingShareTodo = undefined;
      this.pendingShareTodoLocationPrefix = '';
      return;
    }
    this.pendingShareTodo = envelope;
    this.pendingShareTodoLocationPrefix = locationPrefix;
    this.pendingShareTodoRevision++;
  }
  hasPendingShareTodo(): boolean {
    return !!this.pendingShareTodo;
  }
  async prepareShareHandoffTarget(targetProfileId: string, targetManagerId: string = ''): Promise<boolean> {
    if (!targetProfileId || this.demo) return false;
    if (this.profile.id === targetProfileId && (!targetManagerId || this.profile.manager === targetManagerId)) return true;
    const saved = this.profiles.find((item: HubProfile) => item.id === targetProfileId);
    if (!saved || this.forgettingProfiles.has(saved.id) || this.cleanupProfiles.has(saved.id)) return false;
    const profile = new HubProfile(saved.id, saved.name, saved.baseUrl);
    profile.addresses = saved.addresses.slice();
    profile.manualAddressOrder = saved.manualAddressOrder;
    profile.viaAddresses = (saved.viaAddresses || []).slice();
    profile.hubId = saved.hubId;
    profile.pin = saved.pin;
    profile.manager = targetManagerId || saved.manager;
    await this.selectProfile(profile, this.profile.id === saved.id && this.profile.manager === profile.manager, true);
    return this.profile.id === targetProfileId;
  }
  async flushPendingShareTodo(): Promise<boolean> {
    if (this.flushingShareTodo || !this.pendingShareTodo) return false;
    if (!this.connected && !this.demo) return false;
    const todo = this.pendingShareTodo;
    if (todo.targetProfileId && !this.demo && this.profile.id !== todo.targetProfileId) return false;
    if (this.forgettingProfiles.has(this.profile.id)) return false;
    const prefix = this.pendingShareTodoLocationPrefix;
    this.pendingShareTodo = undefined;
    this.pendingShareTodoLocationPrefix = '';
    this.flushingShareTodo = true;
    try {
      const ok = await this.createTodoFromText(
        todo.todoTitle || todo.draftText,
        todo.title,
        todo.todoDueDate,
        todo.todoDueAt,
        todo.todoLocation,
        prefix
      );
      if (!ok && !this.connected && !this.demo && !this.pendingShareTodo && !this.forgettingProfiles.has(this.profile.id)) {
        this.pendingShareTodo = todo;
        this.pendingShareTodoLocationPrefix = prefix;
        this.pendingShareTodoRevision++;
      }
      return ok;
    } finally {
      this.flushingShareTodo = false;
    }
  }
  queueContinuation(raw: Object | string | undefined): void {
    const decoded = decodeContinuationState(raw);
    if (!decoded) return;
    this.pendingContinuation = JSON.stringify(decoded);
  }
  setPendingContinuationDraft(profileScope: string, machineId: string, sessionId: string, draft: string): void {
    if (!draft) {
      this.pendingContinuationDraft = undefined;
      return;
    }
    this.pendingContinuationDraft = new PendingContinuationDraft(profileScope, machineId, sessionId, draft);
  }
  clearPendingContinuationDraft(): void {
    this.pendingContinuationDraft = undefined;
  }
  setPendingComposeDraft(profileScope: string, draft: string): void {
    if (!draft) {
      this.pendingComposeDraft = undefined;
      return;
    }
    this.pendingComposeDraft = new PendingContinuationDraft(profileScope, '', '', draft);
  }
  clearPendingComposeDraft(): void {
    this.pendingComposeDraft = undefined;
  }
  hasPendingComposeDraft(): boolean {
    return !!this.pendingComposeDraft;
  }
  consumePendingComposeDraftNow(): boolean {
    const pending = this.pendingComposeDraft;
    if (!pending) return false;
    const currentScope = this.demo ? 'demo' : this.profile.id;
    const isMainRow = this.selected.kind === 'conversation' && (!this.mainId || this.selected.id === this.mainId);
    if (!isMainRow || pending.profileScope !== currentScope || this.draftLoading) return false;
    this.pendingComposeDraft = undefined;
    if (!pending.draft || utf8Bytes(pending.draft) > 100000) return false;
    this.draft = pending.draft;
    this.draftRevision = util.generateRandomUUID();
    this.persistDraft().catch(() => {});
    return true;
  }
  private hubModulesKey(hubId: string): string {
    return 'xiaoyi:' + scopeKey({ groupId: hubId, managerId: '' }) + ':hub-modules';
  }
  private agentsDisplayKey(hubId: string): string {
    return 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':agents-display';
  }
  isRecordingModuleAllowed(): boolean {
    return isRecordingModuleAllowed(this.features, this.rememberedHubModules);
  }
  canPreviewDemoRecordings(): boolean {
    return this.demo;
  }
  mailModuleAllowed(): boolean {
    return this.demo || isHubModuleAllowed(MAIL_MODULE_FEATURE, this.features, this.rememberedHubModules);
  }
  larkModuleAllowed(): boolean {
    return this.demo || isHubModuleAllowed(LARK_MODULE_FEATURE, this.features, this.rememberedHubModules);
  }
  inboxPageVisible(): boolean {
    return this.demo || !parseHiddenHubPages(this.sidebarConfig).has('inbox');
  }
  todosPageVisible(): boolean {
    const hidden = parseHiddenHubPages(this.sidebarConfig);
    return this.demo || (!hidden.has('todos') && !hidden.has('todo'));
  }
  knowledgePageVisible(): boolean {
    return this.demo || !parseHiddenHubPages(this.sidebarConfig).has('knowledge');
  }
  /**
   * Whether this device has a registered Hub background push route (#16783, PushHealth).
   * Returns `true` for Demo mode or when Push Kit token registration succeeded on this device;
   * safely falls back to `false` on unsigned/emulator builds so LiveViews don't freeze stale.
   */
  @Trace pushRegistered: boolean = false;
  @Trace networkOnline: boolean = true;
  @Trace networkBearer: NetBearerKind | '' = '';
  setPushRouteRegistered(registered: boolean): void {
    this.pushRegistered = registered;
    for (const view of this.views.values()) view.setPushRouteRegistered(registered);
  }
  hasPushRoute(): boolean {
    return this.demo || hasRegisteredPushRoute(this.pushRegistered);
  }
  pushKitDiagnosticsSnapshot(): PushKitDiagnosticsSnapshot {
    return nativePushKit.diagnosticsSnapshot();
  }
  async inspectPushKitToken(): Promise<PushKitDiagnosticsSnapshot> {
    return await nativePushKit.inspectToken();
  }
  getPushKitTokenForCopy(): string {
    return nativePushKit.getTokenForCopy();
  }
  @Trace forgottenProfile: string = '';
  @Trace forgottenEpoch: number = 0;
  @Trace busy: boolean = false;
  @Trace error: string = '';
  @Trace diagnosticCode: string = '';
  @Trace connected: boolean = false;
  @Trace demo: boolean = false;
  @Trace profiles: HubProfile[] = [];
  @Trace private pairingRequired: boolean = false;
  @Trace private workspaceNames: Map<string, string> = new Map();
  @Trace profile: HubProfile = new HubProfile();
  @Trace activeUrl: string = '';
  @Trace activeRouteVia: boolean = false;
  @Trace managers: ResourceRow[] = [];
  @Trace rosterDefaultId: string = '';
  @Trace features: string[] = [];
  @Trace starredRevision: number = 0;
  @Trace assistantWatchesRevision: number = 0;
  @Trace assistantWatchesEventManager: string = '';
  @Trace private publishedImageLimits: Record<string, Object> = {};
  private helloHub: string = '';
  private helloScope: string = '';
  private helloGeneration: number = -1;
  private helloVersion: string = '';
  private helloFeatures: string[] = [];
  @Trace hubCompat: HubCompatState = 'ok';
  @Trace hubCompatNoticeDismissed: boolean = false;
  private cachedDeviceId: string = '';
  @Trace section: number = 0;
  @Trace sessions: ResourceRow[] = [];
  @Trace sessionsReady: boolean = false;
  @Trace private attentionCards: AgentAttentionCard[] = [];
  @Trace private attentionOwner: string = '';
  private attentionReadRevision: number = 0;
  @Trace archives: SessionArchive = new SessionArchive();
  @Trace conversations: ResourceRow[] = [];
  @Trace namingAgentKeys: string[] = [];
  @Trace machines: ResourceRow[] = [];
  @Trace directorySessions: ResourceRow[] = [];
  @Trace directoryMachines: ResourceRow[] = [];
  @Trace directoryLoading: boolean = false;
  @Trace directoryUnavailable: number = 0;
  @Trace directoryReady: boolean = false;
  private directoryTask: Promise<void> | undefined;
  private directoryOwner: string = '';
  private directoryParent: ClientModel | undefined;
  @Trace todos: ResourceRow[] = [];
  @Trace knowledge: ResourceRow[] = [];
  @Trace knowledgeKind: string = 'projects';
  @Trace inbox: ResourceRow[] = [];
  private inboxRead: PhoneListRead = new PhoneListRead();
  private todoRead: PhoneListRead = new PhoneListRead();
  @Trace selected: ResourceRow = new ResourceRow();
  @Trace messages: ChatMessage[] = [];
  @Trace cards: ResourceRow[] = [];
  @Trace decision: Decision | undefined;
  @Trace pendingDecisions: Decision[] = [];
  @Trace personaQuestions: Decision[] = [];
  private pendingDecisionTarget: string = '';
  @Trace private decisionReadyTarget: string = '';
  private decisionRefreshSequence: number = 0;
  @Trace draft: string = '';
  @Trace draftRevision: string = '';
  private localMessages: ChatOutboxEntry[] = [];
  private activeMessages: Set<string> = new Set();
  private sendAttempts: Map<string, ChatSendFeedback> = new Map();
  @Trace private sendFeedbackRevision: number = 0;
  private feedbackTimer: number = -1;
  private feedbackDeadline: number = 0;
  private renderedMessages: ChatMessage[] = [];
  private liveTranscriptText: string = '';
  private echoedMessages: Set<string> = new Set();
  @Trace private heldActions: string[] = [];
  @Trace private heldReceipts: HeldActionReceipt[] = [];
  private heldRevisions: Map<string, number> = new Map();
  private heldOwner(): ClientModel { return this.directoryParent ? this.directoryParent.heldOwner() : this; }
  private heldRevision(scope: string): number { return this.heldRevisions.get(scope) || 0; }
  private heldChanged(scope: string): void { this.heldRevisions.set(scope, this.heldRevision(scope) + 1); }
  @Trace draftLoading: boolean = false;
  @Trace sourceContext: string = '';
  @Trace reply: string = '';
  @Trace operationState: string = '';
  @Trace mainId: string = '';
  @Trace mainMachineId: string = '';
  @Trace sidebarConfig: string = '';
  @Trace navigationSyncStatus: NavigationSyncStatus = 'unknown';
  @Trace navigationSaving: boolean = false;
  @Trace navigationError: string = '';
  @Trace startPageKey: string = '';
  private navEditSequence: number = 0;
  private navPendingUpload: boolean = false;
  private navPagesPendingUpload: boolean = false;
  private navStartPendingUpload: boolean = false;
  private navAuthoritativeConfig: string = '';
  @Trace todayTokens: number = 0;
  private todayTokensRefreshing: boolean = false;
  private todayTokensEpoch: number = 0;
  readonly questionReadsBook: QuestionReadsBook = new QuestionReadsBook();
  @Trace questionReadsRevision: number = 0;
  readonly archiveStore: IndexedArchiveStore = new IndexedArchiveStore();
  readonly localAiBridge: LocalAiBridge = new LocalAiBridge();
  confidentialVault: ConfidentialVault | undefined;
  @Trace offlineQueueItems: OfflineOutboxItem[] = [];
  @Trace offlineQueueOptIn: boolean = false;
  @Trace offlineQueueBusy: boolean = false;
  private offlineDrainRunning: boolean = false;
  @Trace delegatedRevision: number = 0;
  private delegatedAnswersList: DelegatedAnswer[] = [];
  private reansweredAnswers: Map<string, Record<string, string>> = new Map();

  delegatedForSelected(): DelegatedAnswer[] {
    if (!this.isChat()) return [];
    const machine = this.selected.machine;
    const session = this.selected.session || this.selected.id;
    const group = this.profile.id;
    const _rev = this.delegatedRevision;
    return this.delegatedAnswersList.filter((item: DelegatedAnswer) =>
      item.machineId === machine && item.sessionId === session && (!item.group || item.group === group)
    );
  }

  reansweredFor(uid: string): Record<string, string> | undefined {
    const _rev = this.delegatedRevision;
    return this.reansweredAnswers.get(uid);
  }

  dropDelegated(uid: string): void {
    const next = this.delegatedAnswersList.filter((item: DelegatedAnswer) => item.id !== uid);
    if (next.length !== this.delegatedAnswersList.length) {
      this.delegatedAnswersList = next;
      this.delegatedRevision++;
    }
  }

  private clearDelegatedState(): void {
    this.delegatedAnswersList = [];
    this.reansweredAnswers.clear();
    this.delegatedRevision++;
  }

  private keepDelegatedAnswer(decision: Decision, answeredBy: string, reason: string, answers: Record<string, string>): void {
    if (decision.kind !== 'question' || answeredBy !== 'assistant') return;
    const group = this.profile.id;
    const uid = group ? group + '|' + decision.id : decision.id;
    if (this.delegatedAnswersList.some((item: DelegatedAnswer) => item.id === uid)) return;
    const raw = interactionRawData(decision);
    const questions: DelegatedQuestion[] = parseDelegatedQuestions(raw);
    const manager = Wire.text(raw, 'manager') || this.profile.manager;
    const entry: DelegatedAnswer = {
      id: uid,
      interactionId: decision.id,
      group,
      machineId: decision.machine,
      sessionId: decision.session,
      manager,
      questions,
      answers,
      reason,
      at: Date.now(),
      reanswerable: questions.length > 0,
      rawInteraction: raw
    };
    const next = this.delegatedAnswersList.concat([entry]);
    if (next.length > DELEGATED_KEPT_MAX) {
      next.splice(0, next.length - DELEGATED_KEPT_MAX);
    }
    this.delegatedAnswersList = next;
    this.delegatedRevision++;
  }

  noteReanswered(uidOrId: string, answers: Record<string, string>): void {
    const keys = Object.keys(answers);
    if (!uidOrId || keys.length === 0) return;
    const candidates: string[] = [uidOrId];
    if (this.profile.id && !uidOrId.includes('|')) {
      candidates.push(this.profile.id + '|' + uidOrId);
    }
    for (const targetUid of candidates) {
      const existing = this.reansweredAnswers.get(targetUid) || {};
      const merged: Record<string, string> = {};
      for (const k of Object.keys(existing)) merged[k] = existing[k];
      for (const k of keys) merged[k] = answers[k];
      this.reansweredAnswers.set(targetUid, merged);
    }
    this.delegatedRevision++;
  }

  canChangeDelegatedAnswer(answer: DelegatedAnswer): boolean {
    if (!this.connected && !this.demo) return false;
    const machine = answer.machineId;
    const sid = answer.sessionId;
    const row = this.sessions.find((item: ResourceRow) =>
      item.machine === machine && (item.session || item.id) === sid
    ) || this.conversations.find((item: ResourceRow) =>
      (item.session || item.id) === sid && (!item.machine || !machine || item.machine === machine)
    );
    if (!row) {
      return this.isChat() && this.selected.machine === machine && (this.selected.session || this.selected.id) === sid && this.canCompose();
    }
    return this.capabilities(row).canSend;
  }

  async reanswerDelegated(answer: DelegatedAnswer, changedAnswers: Record<string, string>): Promise<string> {
    if (Object.keys(changedAnswers).length === 0) return tr('delegate_error_no_answer');
    if ((!this.connected && !this.demo) || !this.repository) return tr('delegate_error_offline');
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    try {
      await repo.reanswer(answer.interactionId, changedAnswers, answer.manager, (): boolean => this.owns(generation, scope));
      if (!this.owns(generation, scope)) return tr('delegate_error_offline');
      this.noteReanswered(answer.id, changedAnswers);
      return '';
    } catch (error) {
      if (error instanceof HttpFailure) {
        const key = reanswerErrorKey(error.status, error.code, error.userMessage);
        const translated = tr(key);
        return translated !== key ? translated : (error.userMessage || tr('delegate_error_failed'));
      }
      return tr('delegate_error_failed');
    }
  }

  acceptSidebarConfig(assistant: Record<string,Object>, confirmedEdit: boolean = false): void {
    const existing = Wire.parse(this.sidebarConfig);
    const payload = Wire.payload(['main','main_machine_id','leaders','background_supervisor','recent_task_chats'],
      [Wire.text(assistant,'main'),Wire.text(assistant,'main_machine_id',Wire.text(assistant,'machine_id')),
        Wire.strings(assistant,'leaders'),Wire.text(assistant,'background_supervisor'),Wire.bool(assistant,'recent_task_chats')]);
    for (const navKey of ['pages', 'hidden', 'hidden_pages', 'start', 'overview']) {
      if (Wire.has(assistant, navKey)) payload[navKey] = assistant[navKey];
      else if (Wire.has(existing, navKey)) payload[navKey] = existing[navKey];
    }
    const config = JSON.stringify(payload);
    if (this.sidebarConfig !== config) this.sidebarConfig = config;
    if (Wire.has(payload, 'start') && typeof payload['start'] === 'string') {
      this.startPageKey = payload['start'] as string;
    }
    // A scoped settings page can use a detached model. Publish its confirmed Hub preference to the visible drawer only for the same owner.
    const parent = this.directoryParent;
    if (confirmedEdit && parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      const current = Wire.parse(parent.sidebarConfig);
      current['recent_task_chats'] = Wire.bool(assistant,'recent_task_chats');
      parent.sidebarConfig = JSON.stringify(current);
    }
  }
  applyNavigationConfig(data: Record<string, Object>, fromServer: boolean = true): void {
    if (fromServer && (this.navPendingUpload || this.navigationSaving)) return;
    const existing = Wire.parse(this.sidebarConfig);
    const merged = mergeNavigationRecord(existing, data);
    const next = JSON.stringify(merged);
    if (this.sidebarConfig !== next) this.sidebarConfig = next;
    const nextStart = typeof merged['start'] === 'string' ? (merged['start'] as string) : '';
    if (nextStart !== this.startPageKey) this.startPageKey = nextStart;
    if (fromServer) {
      this.navAuthoritativeConfig = next;
      if (this.navigationSyncStatus !== 'readOnly') {
        this.navigationSyncStatus = 'synced';
      }
      this.navigationError = '';
    }
  }
  sidebarPagesConfig(): SidebarPagesConfig {
    const parsed = Wire.parse(this.sidebarConfig);
    return readSidebarPages(parsed['pages']) || emptySidebarPagesConfig();
  }
  isDirectoryChildOf(parent: ClientModel): boolean {
    return this.directoryParent === parent;
  }
  async saveNavigationPatch(options: NavigationPatchOptions): Promise<boolean> {
    const seq = ++this.navEditSequence;
    const nextPages = options.resetPages ? emptySidebarPagesConfig() : options.pages;
    let payload: Record<string, Object>;
    try {
      payload = buildNavigationPutPayload({
        pages: nextPages,
        start: options.start
      });
    } catch (error) {
      this.navigationError = error instanceof Error ? error.message : 'failed';
      return false;
    }
    const previousConfig = this.sidebarConfig;
    const previousStart = this.startPageKey;
    const localPatch: Record<string, Object> = {};
    if (nextPages !== undefined) localPatch['pages'] = serializeSidebarPagesForWire(nextPages);
    if (options.start !== undefined) localPatch['start'] = options.start;
    this.applyNavigationConfig(localPatch, false);
    this.navigationError = '';

    if (this.demo) {
      this.navigationSyncStatus = 'localOnly';
      this.navPendingUpload = false;
      this.navPagesPendingUpload = false;
      this.navStartPendingUpload = false;
      this.publishNavigationToParent();
      return true;
    }
    if (!this.connected || !this.repository) {
      this.navPendingUpload = true;
      if (nextPages !== undefined) this.navPagesPendingUpload = true;
      if (options.start !== undefined) this.navStartPendingUpload = true;
      this.navigationSyncStatus = 'error';
      this.publishNavigationToParent();
      return false;
    }
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    this.navigationSaving = true;
    try {
      const response = await repo.call('/api/v1/navigation', 'PUT', payload);
      if (!this.owns(generation, scope) || this.repository !== repo || seq !== this.navEditSequence) return false;
      this.navPendingUpload = false;
      this.navPagesPendingUpload = false;
      this.navStartPendingUpload = false;
      this.applyNavigationConfig(response, true);
      this.publishNavigationToParent();
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || seq !== this.navEditSequence) return false;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.navigationSyncStatus = 'localOnly';
        this.navigationError = '';
        this.publishNavigationToParent();
        return true;
      }
      if (error instanceof HttpFailure && error.status === 403) {
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.navigationSyncStatus = 'readOnly';
        this.navigationError = 'navigation_read_only';
        if (this.navAuthoritativeConfig) {
          this.sidebarConfig = this.navAuthoritativeConfig;
          const authParsed = Wire.parse(this.navAuthoritativeConfig);
          this.startPageKey = typeof authParsed['start'] === 'string' ? (authParsed['start'] as string) : '';
        } else {
          this.sidebarConfig = previousConfig;
          this.startPageKey = previousStart;
        }
        this.publishNavigationToParent();
        return false;
      }
      this.navPendingUpload = true;
      if (nextPages !== undefined) this.navPagesPendingUpload = true;
      if (options.start !== undefined) this.navStartPendingUpload = true;
      this.navigationSyncStatus = 'error';
      this.navigationError = error instanceof Error && error.message ? error.message : 'failed';
      return false;
    } finally {
      if (this.owns(generation, scope) && seq === this.navEditSequence) {
        this.navigationSaving = false;
      }
    }
  }
  private publishNavigationToParent(): void {
    const parent = this.directoryParent;
    if (parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      parent.sidebarConfig = this.sidebarConfig;
      parent.startPageKey = this.startPageKey;
      parent.navigationSyncStatus = this.navigationSyncStatus;
      parent.navAuthoritativeConfig = this.navAuthoritativeConfig;
    }
  }
  private preferenceTask: Promise<void> = Promise.resolve();
  private async changePreferences(action: () => Promise<void>): Promise<void> { const task = this.preferenceTask.then(action, action); this.preferenceTask = task.catch(() => {}); await task; }
  @Trace language: string = 'default';
  @Trace languageChanging: boolean = false;
  @Trace appearance: number = 0;
  @Trace style: string = 'system';
  @Trace alerts: boolean = true;
  @Trace terminalText: string = '';
  @Trace terminalControl: boolean = false;
  @Trace resourceRows: ResourceRow[] = [];
  @Trace detail: string = '';
  @Trace hasMoreMessages: boolean = false;
  private deviceEvent: ((payload: string) => void) | undefined;
  private callEvent: ((type: string, data: Record<string, Object>) => void) | undefined;
  private eventListeners: Set<(payload: string, type: string) => void> = new Set();
  observeEvents(listener: (payload: string, type: string) => void): () => void { this.eventListeners.add(listener); return (): void => { this.eventListeners.delete(listener); }; }
  setDeviceEvents(handler: ((payload: string) => void) | undefined): void { this.deviceEvent = handler; }
  setCallEvents(handler: ((type: string, data: Record<string, Object>) => void) | undefined): void { this.callEvent = handler; }
  private workspace: SessionWorkspace | undefined;
  setWorkspace(workspace: SessionWorkspace | undefined): void { if (this.workspace && this.workspace !== workspace) this.workspace.hide(); this.workspace = workspace; }
  selectWorkspaceTab(index: number): void { this.workspace?.selectTab(index); }
  @Trace transcriptHistoryReady: boolean = false;
  @Trace itemsPageError: string = '';
  @Trace itemsPageErrorKind: ItemsErrorKind | '' = '';
  @Trace itemsPageErrorDetail: string = '';
  @Trace itemsAnchored: boolean = false;
  @Trace itemsPartial: boolean = false;
  @Trace itemsRetrying: boolean = false;
  @Trace itemsAutoRetryPending: boolean = false;
  @Trace tailBranches: TailBranchSummary[] = [];
  @Trace viewerRole: ViewerRole = 'full';
  private revisionHistory: string = '';
  private publishedBranchSource?: readonly TailBranchSummary[];
  @Trace chatHistoryLoading: boolean = false;
  private transcript: TranscriptModel | undefined;
  private transcriptKey: string = '';
  private revisionItems: TranscriptItem[] = [];
  private publishedSource?: readonly TranscriptItem[];
  private messageProjectionScope: string = '';
  private exchangeProjection?: TranscriptProjectionMemory;
  private projectedMessages?: WeakMap<TranscriptDisplayRow, ChatMessage>;
  private publishedRunning: boolean = false;
  private revisionItemsVersion: number = 0;
  get transcriptVersion(): number { return this.revisionItemsVersion; }
  private expandedAttachments: Map<string, ExpandedAttachmentList> = new Map();
  private planReplay: ConversationPlanReplay | undefined;
  private planFromStart: boolean = true;
  executionPlan(report?: JsonObject): ConversationPlan | undefined {
    if (!this.planReplay) {
      this.planReplay = new ConversationPlanReplay();
      this.planReplay.accept(this.revisionItems);
    }
    return this.planReplay.view(report, this.planFromStart);
  }
  async readPlanDetails(plan: ConversationPlan, stillOpen: () => boolean): Promise<ConversationPlan | undefined> {
    const transcript = this.transcript, target = this.target();
    if (!transcript || !this.connected) throw new Error('offline');
    return transcript.readPlanDetails(plan, () => stillOpen() && this.transcript === transcript && this.target() === target);
  }
  transcriptItems(): readonly TranscriptItem[] { return this.revisionItems.slice(); }
  transcriptHistory(): string { return this.revisionHistory; }
  hasLocalSendInFlight(): boolean { return this.operationState === 'pending' || this.activeMessages.size > 0; }
  hasCompactionInFlight(): boolean { return this.transcript?.liveCompacting === true; }
  revisionSessionRow(row: ResourceRow = this.selected): ResourceRow { return this.sessionRow(row); }
  revisionConversationRow(row: ResourceRow = this.selected): ResourceRow | undefined {
    const sid = row.session || row.id;
    return this.conversations.find((item: ResourceRow) => (item.session || item.id) === sid &&
      (!row.machine || !item.machine || item.machine === row.machine));
  }

  private activityOwner: string = '';
  private activityRounds: readonly BackgroundRound[] = [];

  mainActivityRow(): ResourceRow | undefined {
    if (!this.mainId) return undefined;
    return this.conversations.find((row: ResourceRow): boolean => this.isMainActivityRow(row));
  }

  private isMainActivityRow(row: ResourceRow): boolean {
    return row.kind === 'conversation' && !!this.mainId && row.id === this.mainId &&
      (!this.mainMachineId || row.machine === this.mainMachineId) && (!row.group || row.group === this.profile.id) &&
      (!row.manager || row.manager === this.profile.manager);
  }

  readActivityTranscript(row: ResourceRow, publish: (items: readonly TranscriptItem[], more: boolean, ready: boolean) => void,
    failure: (error: Error) => void): TranscriptModel | undefined {
    const main = this.mainActivityRow();
    if (!main || this.target(main) !== this.target(row)) throw new Error('request_updated');
    if (this.demo && this.demoRepository) {
      publish(this.demoRepository.historyItems(row) as Object as TranscriptItem[], false, true);
      return undefined;
    }
    return new TranscriptModel(row, this.repo(), this.local, this.target(row), publish, failure, undefined, undefined, false);
  }

  feedInBackground(kind: string, at: number): boolean {
    return this.activityOwner === this.target() && !!activityFeedRound(this.activityRounds, kind, at);
  }
  private repository: HubRepository | undefined;
  private demoRepository: DemoRepository | undefined;
  private detached: boolean = false;
  private retired: boolean = false;
  private views: Map<string, ClientModel> = new Map();
  private viewTasks: Map<string, Promise<ClientModel>> = new Map();
  private sideViews: Set<ClientModel> = new Set();
  @Trace sideLanding: SideLandingTarget | undefined = undefined;

  createSideOverlayModel(sideRow: ResourceRow): ClientModel {
    const view = new ClientModel();
    view.detached = true;
    view.local = this.local;
    view.vault = this.vault;
    view.context = this.context;
    view.demo = this.demo;
    view.demoRepository = this.demoRepository;
    view.repository = this.repository;
    view.ready = this.ready;
    view.foreground = this.foreground;
    view.appearance = this.appearance;
    view.style = this.style;
    view.language = this.language;
    view.alerts = false;
    view.profile = this.profile;
    view.profiles = this.profiles.slice();
    view.features = this.features.slice();
    view.viewerRole = this.viewerRole;
    view.connected = this.connected;
    view.mainId = this.mainId;
    view.mainMachineId = this.mainMachineId;
    view.sidebarConfig = this.sidebarConfig;
    view.sessions = this.sessions;
    view.conversations = this.conversations;
    view.machines = this.machines;
    view.todos = this.todos;
    view.sessionsReady = this.sessionsReady;
    view.directoryReady = this.directoryReady;
    view.directoryParent = this;
    this.sideViews.add(view);
    void view.select(sideRow, true);
    return view;
  }

  releaseSideOverlayModel(sideModel: ClientModel): void {
    this.sideViews.delete(sideModel);
    sideModel.hideConversation();
    sideModel.retired = true;
  }

  private syncSideViews(): void {
    this.sideViews.forEach((view: ClientModel) => {
      if (view.retired) return;
      view.connected = this.connected;
      view.features = this.features.slice();
      view.viewerRole = this.viewerRole;
      view.sessions = this.sessions;
      view.conversations = this.conversations;
      view.machines = this.machines;
      view.todos = this.todos;
      view.sidebarConfig = this.sidebarConfig;
      const sel = view.selected;
      if (sel.kind === 'session') {
        const latest = this.sessions.find((r: ResourceRow) => r.id === sel.id && r.machine === sel.machine);
        if (latest && !sel.matches(latest)) view.selected = latest;
      } else if (sel.kind === 'conversation') {
        const latest = this.conversations.find((r: ResourceRow) => r.id === sel.id && (!r.machine || !sel.machine || r.machine === sel.machine));
        if (latest && !sel.matches(latest)) view.selected = latest;
      }
      if (view.demo && view.isChat() && view.chatVisible) {
        void view.loadChat(view.selected);
      } else if (view.isChat() && view.selected.kind === 'session' && (view.connected || view.demo)) {
        view.refreshDecisions().catch(() => {});
      }
    });
  }

  // A detail context retains its paired Hub and manager without changing the workspace selection.
  async viewFor(row: ResourceRow, allowCachedSession: boolean = false): Promise<ClientModel> {
    const group = row.group || this.profile.id;
    if (group === this.profile.id && (!row.manager || row.manager === this.profile.manager)) return this;
    if (this.retired || !this.profile.id || this.demo || this.forgettingProfiles.has(group) || this.cleanupProfiles.has(group)) throw new Error('request_updated');
    const source = group === this.profile.id ? this.profile : this.profiles.find((profile: HubProfile) => profile.id === group);
    if (!source) throw new Error('request_updated');
    const manager = row.manager || source.manager, key = JSON.stringify([group, manager]), existing = this.views.get(key);
    const cached = allowCachedSession && row.kind === 'session' && row.state === 'offline' &&
      existing?.profile.id === group && existing.profile.manager === manager;
    if (existing && !existing.retired && (existing.connected || cached)) return existing;
    const taskKey = JSON.stringify([this.generation, key]), pending = this.viewTasks.get(taskKey); if (pending) return pending;
    const generation = this.generation, scope = this.scope();
    const task = this.connectView(manager, key, generation, scope, source);
    this.viewTasks.set(taskKey, task);
    try { return await task; } finally { if (this.viewTasks.get(taskKey) === task) this.viewTasks.delete(taskKey); }
  }
  private async connectView(manager: string, key: string, generation: number, scope: string, source: HubProfile = this.profile): Promise<ClientModel> {
    let view = this.views.get(key);
    if (!view || view.retired) {
      view = new ClientModel(); view.detached = true; view.local = this.local; view.vault = this.vault; view.context = this.context;
      if (this.context) view.ssh.initialize(this.context);
      view.ready = this.ready; view.foreground = this.foreground; view.appearance = this.appearance; view.style = this.style; view.alerts = false;
      view.networkOnline = this.networkOnline; view.networkBearer = this.networkBearer;
      view.profiles = this.profiles.slice(); view.directoryParent = this; this.views.set(key, view);
    }
    const profile = new HubProfile(source.id, source.name, source.baseUrl);
    profile.addresses = source.addresses.slice(); profile.manualAddressOrder = source.manualAddressOrder; profile.viaAddresses = (source.viaAddresses || []).slice(); profile.hubId = source.hubId; profile.pin = source.pin; profile.manager = manager;
    await view.selectProfile(profile, true);
    this.publishDirectory();
    if (!this.owns(generation, scope) || this.forgettingProfiles.has(source.id) || view.retired || !view.connected) throw new Error(view.error || 'request_updated');
    return view;
  }
  directoryOwnerFor(row: ResourceRow): ClientModel | undefined {
    const group = row.group || this.profile.id;
    if (group === this.profile.id && row.manager === this.profile.manager) return this;
    return Array.from(this.views.values()).find((view: ClientModel) => !view.retired && view.profile.id === group && view.profile.manager === row.manager);
  }
  directoryOwners(): ClientModel[] { const owners: ClientModel[] = [this]; for (const owner of this.views.values()) if (!owner.retired && !this.forgettingProfiles.has(owner.profile.id)) owners.push(owner); return owners; }
  workspaceName(profile: HubProfile): string {
    return this.workspaceNames.get(profile.id) || profile.name || tr('hub');
  }
  workspaceStatus(profile: HubProfile): string {
    if (profile.id === this.profile.id) {
      if (this.pairingRequired) return 'workspace_pair_again';
      return this.connected ? 'online' : this.error ? 'offline' : 'workspace_disconnected';
    }
    const views = Array.from(this.views.values()).filter((view: ClientModel) => !view.retired && view.profile.id === profile.id);
    if (views.some((view: ClientModel) => view.connected)) return 'online';
    if (views.some((view: ClientModel) => view.pairingRequired)) return 'workspace_pair_again';
    return views.some((view: ClientModel) => !!view.error) ? 'offline' : 'workspace_disconnected';
  }
  groupName(row: ResourceRow): string {
    const profile = this.profiles.find((p: HubProfile) => p.id === (row.group || this.profile.id)) || this.profile;
    return (this.directoryParent || this).workspaceName(profile);
  }
  async renameWorkspace(profile: HubProfile, name: string): Promise<void> {
    if (!this.profiles.includes(profile) || this.forgettingProfiles.has(profile.id)) throw new Error('request_updated');
    const previous = this.workspaceNames.get(profile.id);
    const alias = name.trim();
    if (alias && alias !== profile.name) this.workspaceNames.set(profile.id, alias);
    else this.workspaceNames.delete(profile.id);
    try { await this.saveProfiles(); }
    catch (error) {
      if (this.profiles.includes(profile) && this.workspaceName(profile) === (alias || profile.name)) {
        if (previous) this.workspaceNames.set(profile.id, previous);
        else this.workspaceNames.delete(profile.id);
      }
      throw error as Error;
    }
  }
  async refreshDirectory(): Promise<void> {
    if (this.detached || this.demo) { this.publishDirectory(); return; }
    const generation = this.generation, scope = this.scope(), owner = JSON.stringify([generation, scope]);
    if (this.directoryTask && this.directoryOwner === owner) return this.directoryTask;
    const task = this.loadDirectory(generation, scope); this.directoryTask = task; this.directoryOwner = owner;
    try { await task; } finally { if (this.directoryTask === task) this.directoryTask = undefined; }
  }
  private async loadDirectory(generation: number, scope: string): Promise<void> {
    this.directoryLoading = true; let unavailable = 0;
    const profiles = this.profiles.slice();
    try {
      for (const profile of profiles) {
        if (!this.owns(generation, scope)) return;
        if (this.forgettingProfiles.has(profile.id)) continue;
        const target = new ResourceRow(); target.group = profile.id; target.manager = profile.manager;
        let view: ClientModel;
        try { view = await this.viewFor(target); if (view.connected) await view.refresh(); else unavailable++; }
        catch (_) { unavailable++; continue; }
        if (!this.owns(generation, scope)) return;
        const managers = view.managers.slice();
        for (const manager of managers) {
          if (!this.owns(generation, scope)) return;
          if (manager.id === view.profile.manager) continue;
          const scoped = new ResourceRow(); scoped.group = profile.id; scoped.manager = manager.id;
          try { const child = await this.viewFor(scoped); if (child.connected) await child.refresh(); else unavailable++; } catch (_) { unavailable++; }
        }
      }
    } finally {
      if (this.owns(generation, scope)) { this.directoryLoading = false; this.directoryUnavailable = unavailable; this.directoryReady = true; this.publishDirectory(); }
    }
  }
  private directoryCopies = new WeakMap<ResourceRow, DirectoryCopy>();
  private directoryRow(row: ResourceRow, view: ClientModel): DirectoryCopy {
    const group = view.profile.id, state = view.connected ? row.state : 'offline';
    const prior = this.directoryCopies.get(row);
    if (prior && prior.row.matches(row, group, state)) return prior;
    const copy = row.copy(group, state);
    const entry: DirectoryCopy = { row: copy, key: copy.key(), assistant: row.kind === 'session' && Wire.bool(row.data(), 'assistant') };
    this.directoryCopies.set(row, entry);
    return entry;
  }
  private publishDirectory(): void {
    if (this.directoryParent) { this.directoryParent.publishDirectory(); return; }
    const sessions = new Map<string, ResourceRow>(), machines = new Map<string, ResourceRow>();
    const profiles = new Set<string>(this.profiles.map((profile: HubProfile) => profile.id));
    if (this.demo) profiles.add(this.profile.id);
    const views: ClientModel[] = [this]; for (const view of this.views.values()) views.push(view);
    for (const view of views) {
      if (view.retired || !profiles.has(view.profile.id) || this.forgettingProfiles.has(view.profile.id)) continue;
      for (const row of view.sessions) { const entry = this.directoryRow(row, view); if (!entry.assistant) sessions.set(entry.key, entry.row); }
      for (const row of view.machines) { const entry = this.directoryRow(row, view); machines.set(entry.key, entry.row); }
    }
    this.directorySessions = ResourceRow.reconcile(this.directorySessions, Array.from(sessions.values()));
    this.directoryMachines = ResourceRow.reconcile(this.directoryMachines, Array.from(machines.values()));
  }
  private retireViews(id: string = ''): void {
    for (const key of this.views.keys()) {
      const view = this.views.get(key); if (!view || id && view.profile.id !== id) continue;
      view.retired = true; view.generation++; view.selectionGeneration++;
      view.background().catch(() => {}); this.views.delete(key);
    }
    this.viewTasks.clear();
  }
  private refreshTask: Promise<void> | undefined;
  private refreshOwner: string = '';
  private vault: CredentialVault | undefined;
  private local: LocalStore = new LocalStore();
  private readonly offlineOutbox: OfflineOutboxQueue = new OfflineOutboxQueue(this.local);
  private context: common.UIAbilityContext | undefined;
  private generation: number = 0;
  private selectionGeneration: number = 0;
  @Trace unresolvedWrites: MutationRecord[] = [];

  private forgettingProfiles: Set<string> = new Set();
  private cleanupProfiles: Map<string, string> = new Map();
  @Trace pendingCleanupCount: number = 0;
  private async saveCleanup(): Promise<void> {
    await this.changePreferences(async (): Promise<void> => {
      await this.local.put('hub-cleanup', JSON.stringify(Array.from(this.cleanupProfiles.entries())));
    });
    this.pendingCleanupCount = this.cleanupProfiles.size;
  }
  private async restoreCleanup(): Promise<void> {
    const pendingCleanup = await this.local.get('hub-cleanup');
    if (pendingCleanup) {
      if (pendingCleanup.length > 65536) throw new Error('cleanup_incomplete');
      const pending = JSON.parse(pendingCleanup) as string[][];
      if (!Array.isArray(pending) || pending.length > 128) throw new Error('cleanup_incomplete');
      for (const pair of pending) {
        if (!Array.isArray(pair) || pair.length !== 2 || pair.some((value: string): boolean => typeof value !== 'string' || !value || value.length > 128 || /[\u0000-\u001f\u007f]/.test(value))) throw new Error('cleanup_incomplete');
        this.cleanupProfiles.set(pair[0], pair[1]);
      }
      this.pendingCleanupCount = this.cleanupProfiles.size;
    }
  }
  async retryCleanup(): Promise<void> {
    for (const id of Array.from(this.cleanupProfiles.keys())) { try { await this.forgetProfile(id); } catch (_) {} }
  }
  private pairingProfiles: Set<string> = new Set();
  private forgetEpochs: Map<string, number> = new Map();
  private credentialWrites: Map<string, Promise<void>> = new Map();
  private pendingNotification: Record<string, Object> | undefined;
  private notificationEpoch: number = 0;
  private async credentialChange(id: string, action: () => Promise<void>): Promise<void> {
    const previous = this.credentialWrites.get(id) || Promise.resolve();
    const work = previous.catch(() => {}).then(action), tail = work.catch(() => {});
    this.credentialWrites.set(id, tail);
    try { await work; } finally { if (this.credentialWrites.get(id) === tail) this.credentialWrites.delete(id); }
  }
  private feedTimer: number = -1;
  private queuedRefreshCanWait: boolean = false;
  private heldRefresh: boolean = false;
  private draftTimer: number = -1;
  private backgroundFlushers: Set<() => Promise<void>> = new Set();
  registerBackgroundFlush(flusher: () => Promise<void>): void { this.backgroundFlushers.add(flusher); }
  unregisterBackgroundFlush(flusher: () => Promise<void>): void { this.backgroundFlushers.delete(flusher); }
  private flushBackgroundCallbacks(): Promise<void> {
    if (!this.backgroundFlushers.size) return Promise.resolve();
    const flushes = Array.from(this.backgroundFlushers.values()).map((flusher: () => Promise<void>): Promise<void> => flusher().catch(() => {}));
    return Promise.all(flushes).then(() => undefined);
  }
  private foreground: boolean = true;
  private reconnectTimer: number = -1;
  private reconnectAttempt: number = 0;
  private reconnectPaused: boolean = false;
  private centerRecheckTimer: number = -1;
  private centerRechecking: boolean = false;
  private routeCheckRevision: number = 0;
  private networkRouteRevision: number = 0;
  private routePreferences = new HubRoutePreferences();
  private routeProfileKey: string = '';
  private activeRouteProxied: boolean = false;
  private cancelPendingRoute: (() => void) | undefined;
  private syncedGeneration: number = -1;
  private savedSnapshotStamp: string = '';
  activeRouteUrl(): string { return this.activeUrl || this.profile.baseUrl; }
  isUsingViaRoute(): boolean { return this.activeRouteVia; }
  private clearCenterRecheckTimer(): void {
    if (this.centerRecheckTimer !== -1) {
      clearTimeout(this.centerRecheckTimer);
      this.centerRecheckTimer = -1;
    }
  }
  private stopCenterRecheck(): void {
    this.clearCenterRecheckTimer();
    this.routeCheckRevision++;
    this.routePreferences.resetRecheck();
  }
  private routeTransport(): HubRouteTransport {
    const bearer = this.networkBearer;
    return bearer === 'wifi' || bearer === 'cellular' || bearer === 'ethernet' ? bearer : 'other';
  }
  private routeCandidates(profile: HubProfile): MeshRouteCandidate[] {
    const via = profile.hubId ? profile.viaAddresses || [] : [];
    const alternate = profile.hubId && (profile.pin || via.length > 0) ? profile.addresses : [];
    return buildMeshRouteCandidates(profile.baseUrl, alternate, via, profile.pin, profile.manualAddressOrder);
  }
  private canRecheckRoutes(): boolean {
    return this.foreground && this.networkOnline && !this.demo && !this.retired && this.connected &&
      !this.activeRouteProxied && !!this.profile.hubId && !this.profile.manualAddressOrder &&
      ((!!this.profile.pin && this.profile.addresses.length > 0) || (this.profile.viaAddresses || []).length > 0) &&
      !(this.ssh.configuration?.enabled && this.ssh.configuration?.routePolicy === 'always');
  }
  private scheduleCenterRecheck(): void {
    this.clearCenterRecheckTimer();
    if (!this.canRecheckRoutes()) return;
    const generation = this.generation, scope = this.scope();
    this.centerRecheckTimer = setTimeout(() => {
      this.centerRecheckTimer = -1;
      if (this.owns(generation, scope)) {
        this.recheckPreferredRoute().catch(() => {});
      }
    }, CENTER_RECHECK_MS);
  }
  private hasInFlightRouteWrites(): boolean {
    return this.hasLocalSendInFlight() ||
      this.navigationSaving ||
      this.unresolvedWrites.some((record: MutationRecord) => record.state === 'pending') ||
      Array.from(this.sideViews.values()).some((view: ClientModel): boolean => !view.retired && view.hasInFlightRouteWrites());
  }
  async recheckPreferredRoute(): Promise<boolean> {
    if (!this.canRecheckRoutes() || this.centerRechecking) return false;
    if (this.cleanupProfiles.has(this.profile.id) || this.pairingProfiles.size > 0 || this.hasInFlightRouteWrites()) {
      this.routePreferences.resetRecheck();
      this.scheduleCenterRecheck();
      return false;
    }
    const generation = this.generation, scope = this.scope(), targetProfile = this.profile;
    const revision = this.routeCheckRevision, transport = this.routeTransport();
    const active = canonicalUrlKey(this.activeRouteUrl());
    const current = (): boolean => this.owns(generation, scope) && this.canRecheckRoutes() &&
      this.routeCheckRevision === revision && this.profile === targetProfile;
    this.centerRechecking = true;
    let challenger: MeshRouteCandidate | undefined;
    try {
      const candidates = this.routeCandidates(targetProfile);
      if (candidates.length < 2 || !candidates.some((candidate: MeshRouteCandidate): boolean => canonicalUrlKey(candidate.url) === active)) return false;
      let access: HubAccess | undefined;
      const token = await this.vault?.get(targetProfile.id, (value: HubAccess | undefined): void => { access = value; });
      if (!current() || this.hasInFlightRouteWrites() || !token) return false;
      const attempts = await Pairing.measureRoutes(candidates, targetProfile.hubId, current, access);
      if (!current()) return false;
      if (this.hasInFlightRouteWrites()) { this.routePreferences.resetRecheck(); return false; }
      const key = this.routePreferences.recheck(transport, active, this.routeSamples(attempts));
      challenger = candidates.find((route: MeshRouteCandidate): boolean => canonicalUrlKey(route.url) === key);
      if (!challenger) return false;
      return await this.handoffRoute(challenger, token, access, transport, current);
    } catch (_) {
      if (current()) {
        if (challenger) this.routePreferences.defer(transport, canonicalUrlKey(challenger.url));
        this.routePreferences.resetRecheck();
      }
      return false;
    } finally {
      this.centerRechecking = false;
      if (current()) this.scheduleCenterRecheck();
    }
  }
  private handoffRoute(route: MeshRouteCandidate, token: string, access: HubAccess | undefined,
    transport: HubRouteTransport, current: () => boolean): Promise<boolean> {
    const repository = this.repository;
    if (!repository) return Promise.resolve(false);
    const profile = this.profile, scope = this.scope(), key = canonicalUrlKey(route.url);
    const generation = this.generation;
    let installed = false;
    const config = new EndpointConfig(route.url, profile.hubId, token, route.pin, profile.manager, [], undefined, access);
    const replacement = new HubTransport(config);
    // Publish the verified WebSocket itself, while the old route can still serve requests.
    return this.connectHubSocket(replacement, profile.hubId, (): boolean =>
      this.owns(generation, scope) && this.repository === repository && (!installed || repository.transport === replacement),
      (): boolean => {
        if (!current() || this.repository !== repository || this.cleanupProfiles.has(profile.id) ||
          this.pairingProfiles.size > 0 || this.hasInFlightRouteWrites()) {
          if (current()) this.routePreferences.resetRecheck();
          return false;
        }
        installed = true;
        repository.replaceTransport(replacement);
        this.clearPendingDecisions();
        this.releaseTerminal();
        this.transcript?.clearLive();
        this.activeUrl = route.url;
        this.activeRouteVia = route.isVia;
        this.routePreferences.prefer(transport, key);
        for (const view of this.sideViews) {
          if (!view.retired && view.repository === repository) {
            view.transcript?.clearLive();
            view.resumeSocketChat(true);
          }
        }
        return true;
      }, (_error: Error): void => {
        if (current()) this.routePreferences.defer(transport, key);
      });
  }
  private routeSamples(attempts: RouteMeasurement<PairingTarget>[]): Map<string, number> {
    const samples = new Map<string, number>();
    for (const attempt of attempts) {
      if (attempt.ok) samples.set(canonicalUrlKey(attempt.candidate.url), attempt.rttMs);
    }
    return samples;
  }
  private stopReconnect(): void { if (this.reconnectTimer !== -1) clearTimeout(this.reconnectTimer); this.reconnectTimer = -1; this.stopCenterRecheck(); }
  private scheduleReconnect(): void {
    if (this.error === 'cloudflare_access_required' || this.error === 'cloudflare_access_rejected') return;
    if (!this.foreground || this.demo || this.reconnectPaused || this.pairingRequired || !this.profile.id || this.cleanupProfiles.has(this.profile.id) || this.reconnectTimer !== -1 || this.pairingProfiles.size > 0) return;
    const generation = this.generation, scope = this.scope(), delay = Math.min(30000, 1000 * Math.pow(2, Math.min(5, this.reconnectAttempt++)));
    this.reconnectTimer = setTimeout(() => { this.reconnectTimer = -1;
      if (this.foreground && this.owns(generation, scope) && !this.connected) this.selectProfile(this.profile, true).catch((error: Error) => this.failure(error));
    }, delay);
  }
  /**
   * Reacts immediately to OS network reachability (`netAvailable` / `netCapabilitiesChange`) and
   * NetworkBoostKit handover transitions instead of waiting out 30s backoff or 120s SSH direct polls.
   */
  handleNetworkResilienceEvent(kind: string, online: boolean, shouldReconnect: boolean, shouldProbeDirect: boolean, bearer: NetBearerKind | '' = ''): void {
    const previousTransport = this.routeTransport();
    const wasOnline = this.networkOnline;
    this.networkOnline = online;
    if (bearer) this.networkBearer = bearer;
    const networkChanged = online !== wasOnline || previousTransport !== this.routeTransport() || kind === 'handover_complete';
    if (networkChanged) {
      this.networkRouteRevision++;
      this.stopCenterRecheck();
      if (this.connected || !online) this.closePendingRoute();
    }
    for (const view of this.views.values()) {
      view.handleNetworkResilienceEvent(kind, online, shouldReconnect, shouldProbeDirect, bearer);
    }
    if (!online) return;
    if (this.retired || !this.foreground || this.demo || !this.profile.id) return;
    if (shouldProbeDirect) {
      if (typeof this.ssh?.probeDirectNow === 'function') {
        this.ssh.probeDirectNow().catch(() => false);
      }
    }
    if ((shouldReconnect || networkChanged) && !this.reconnectPaused && !this.pairingRequired &&
      this.error !== 'cloudflare_access_required' && this.error !== 'cloudflare_access_rejected' &&
      !this.cleanupProfiles.has(this.profile.id) && this.pairingProfiles.size === 0) {
      this.reconnectAttempt = 0;
      if (!this.connected) {
        this.stopReconnect();
        this.selectProfile(this.profile, true).catch((error: Error) => this.failure(error));
      } else if (kind === 'handover_complete') {
        this.queueRefresh();
      }
    }
    if (networkChanged && this.canRecheckRoutes()) {
      this.scheduleCenterRecheck();
      this.recheckPreferredRoute().catch(() => false);
    }
  }
  /** Trims truly disposable in-memory caches in response to `UIAbility.onMemoryLevel` without touching authoritative send/echo state. */
  trimMemory(level: number): void {
    if (!this.detached) {
      for (const hook of ClientModel.memoryTrimHooks) {
        try { hook(level); } catch (_) {}
      }
    }
    if (level >= 1 && !this.chatVisible && this.context && (this.profile.hubId || this.profile.id)) {
      try { clearImagePreviews(this.context, this.profile.hubId || this.profile.id); } catch (_) {}
    }
    for (const view of this.views.values()) view.trimMemory(level);
  }
  private connectionFailure(error: Error): void {
    const code = error instanceof HttpFailure ? error.code : error.message;
    if (['frame_too_large', 'message_too_large', 'response_too_large'].includes(code)) {
      this.error = 'hub_sync_too_large';
    } else if (['hub_identity_mismatch', 'hub_pin_mismatch', 'tls_pin_mismatch'].includes(code)) {
      const failedUrl = this.activeRouteUrl();
      const hasNonPrivateRoute = (this.profile.addresses || []).concat(this.profile.viaAddresses || [])
        .some((candidate: string) => !!candidate && !isPrivateOrLanHost(candidate));
      if (failedUrl && isPrivateOrLanHost(failedUrl) && hasNonPrivateRoute) {
        this.error = 'offline';
        this.scheduleReconnect();
        return;
      }
      this.error = 'hub_identity_error';
    } else if (error instanceof HttpFailure && (error.status === 401 || error.status === 403)) {
      this.pairingRequired = error.status === 401;
      this.error = this.pairingRequired ? 'workspace_pair_again' : 'permission_denied';
    } else {
      this.error = 'offline';
      this.scheduleReconnect();
      return;
    }
    this.reconnectPaused = true;
    this.stopReconnect();
  }
  private chatVisible: boolean = false;
  private chatVisibilityRevision: number = 0;
  private decisionsVisible: boolean = false;
  watchDecisions(visible: boolean): void { this.decisionsVisible = visible; if (visible && this.connected && this.isChat()) this.refreshDecisions().catch((error: Error) => this.failure(error)); }
  private clearPendingDecisions(): void {
    this.decisionRefreshSequence++;
    this.pendingDecisionTarget = '';
    this.decisionReadyTarget = '';
    this.pendingDecisions = [];
    this.personaQuestions = [];
    this.decision = undefined;
  }
  private async readInteractionSnapshot(): Promise<Record<string, Object>[]> {
    const generation = this.generation, scope = this.scope(), revision = ++this.attentionReadRevision;
    const values = await this.repo().decisions();
    if (revision === this.attentionReadRevision && this.owns(generation, scope)) {
      this.attentionCards = agentAttentionCards(values, this.profile.manager);
      this.attentionOwner = JSON.stringify([generation, scope]);
      this.notifyStatusHooks();
    }
    return values;
  }
  // Old briefing rows name a waiting card without its chat. Resolve it only from this owner's current snapshot.
  briefWaitingSession(cardID: string): ResourceRow | undefined {
    if (!cardID || !this.connected || this.attentionOwner !== JSON.stringify([this.generation, this.scope()])) return undefined;
    const matches = this.attentionCards.filter((card: AgentAttentionCard) => card.id === cardID && !!card.session);
    if (matches.length !== 1) return undefined;
    const card = matches[0];
    return this.sessions.find((row: ResourceRow) => row.manager === this.profile.manager &&
      (!row.group || row.group === this.profile.id) && row.machine === card.machine && (row.session || row.id) === card.session);
  }

  needsYouQuestionEvidence(): AssistantQuestionEvidenceRow[] {
    if (!this.connected || this.attentionOwner !== JSON.stringify([this.generation, this.scope()])) return [];
    return assistantQuestionEvidenceRows(this.attentionCards, this.conversations, this.selected,
      this.profile.id, this.profile.manager);
  }

  phoneAgentBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    if (!this.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalAgentsNeedsYouCount(auth.countsViews, hub, auth.features, auth.countsRosterEntries(), this.profile.manager);
    if (canonical !== undefined) return canonical;
    const current = this.attentionOwner === JSON.stringify([this.generation, this.scope()]);
    return waitingAgentBadge(this.sessions, this.todos, current ? this.attentionCards : [],
      this.profile.id, this.profile.manager, muted, current);
  }
  phonePersonaCardsBadge(): number {
    if (!this.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalPersonaCardsCount(auth.countsViews, hub, auth.features, auth.countsRosterEntries(), this.profile.manager);
    if (canonical !== undefined) return canonical;
    if (this.attentionOwner !== JSON.stringify([this.generation, this.scope()])) return 0;
    const conversationKeys = new Set<string>();
    for (const conv of this.conversations) {
      if (Wire.bool(conv.data(), 'archived')) continue;
      if (conv.group && conv.group !== this.profile.id) continue;
      if (conv.manager && conv.manager !== this.profile.manager) continue;
      conversationKeys.add((conv.machine || '') + '/' + (conv.session || conv.id));
    }
    for (const todo of this.todos) {
      if (todo.group && todo.group !== this.profile.id || todo.manager && todo.manager !== this.profile.manager) continue;
      const data = todo.data();
      if (!Wire.bool(data, 'quiet')) continue;
      for (const agent of Wire.rows(data, 'agents')) {
        conversationKeys.add(Wire.text(agent, 'machine_id') + '/' + Wire.text(agent, 'session_id'));
      }
    }
    let count = 0;
    for (const card of this.attentionCards) {
      if (card.held || card.hidden || !card.session) continue;
      if (conversationKeys.has(card.machine + '/' + card.session)) count++;
    }
    return count;
  }
  phoneNeedsYouBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.phoneAgentBadge(muted) + this.phonePersonaCardsBadge();
  }
  private replacePendingDecisions(interactions: Record<string, Object>[], row: ResourceRow, target: string,
    generation: number, scope: string, sequence: number): void {
    if (!this.owns(generation, scope) || this.target() !== target || sequence !== this.decisionRefreshSequence) return;
    const next: Decision[] = [], seen = new Set<string>(), previous = this.pendingDecisions;
    const session = row.session || row.id;
    for (const data of interactions) {
      const nested = Wire.object(data, 'interaction');
      const machine = Wire.text(data, 'machine_id', Wire.text(nested, 'machine_id'));
      const sessionId = Wire.text(data, 'session_id', Wire.text(nested, 'session_id'));
      const manager = Wire.text(data, 'manager', Wire.text(data, 'manager_id'));
      if (machine !== row.machine || sessionId !== session || manager && manager !== this.profile.manager) continue;
      let request = this.decodeDecision(data);
      request.machine = machine; request.session = sessionId;
      if (!request.id || seen.has(request.id)) continue;
      seen.add(request.id);
      const old = previous.find((item: Decision): boolean => item.id === request.id);
      if (old && old.revision === request.revision && old.raw === request.raw) {
        if (old.status === 'resolved' && request.status === 'open' || old.status === 'pending' && request.status === 'open') {
          request = old;
        } else {
          old.status = request.status;
          request = old;
        }
      }
      next.push(request);
    }
    this.pendingDecisionTarget = target;
    this.pendingDecisions = next;
    this.personaQuestions = next.filter((request: Decision): boolean => isPersonaAskUserQuestion(request, this.selected.kind));
    this.decision = firstBlockingDecision(next, this.selected.kind);
    this.decisionReadyTarget = target;
    if (this.transcript?.liveActive || this.transcript?.liveThinking) this.publishMessages();
  }
  async refreshDecisions(): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target(), row = this.selected;
    const sequence = ++this.decisionRefreshSequence;
    try {
      const interactions = await this.readInteractionSnapshot();
      this.replacePendingDecisions(interactions, row, target, generation, scope, sequence);
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target && sequence === this.decisionRefreshSequence) this.failure(error as Error);
      throw error as Error;
    }
  }

  // A device preference shared by Persona's conversation docks across Hubs and rotations.
  @Trace questionCardHeightShare: number = -1;
  async setQuestionCardHeight(share: number): Promise<void> {
    if (!Number.isFinite(share)) return;
    this.questionCardHeightShare = share < 0 ? -1 : Math.max(0,Math.min(1,share));
    const stored = this.questionCardHeightShare;
    await this.changePreferences(async (): Promise<void> => {
      if (stored < 0) await this.local.remove('ui.questionCardHeight');
      else await this.local.put('ui.questionCardHeight',String(stored));
    });
  }

  async initialize(context: common.UIAbilityContext): Promise<void> {
    const bootStart = Date.now();
    this.context = context;
    dictationPreference.load(context);
    this.ssh.initialize(context);
    this.vault = new CredentialVault(context);
    this.confidentialVault = new ConfidentialVault(context);
    const phase = await executeColdStartStages({
      openStore: (): Promise<void> => this.local.open(context),
      readQuestionCardHeight: (): Promise<string> => this.local.get('ui.questionCardHeight'),
      readPreferences: (): Promise<string> => this.local.get('preferences'),
      initializeNotifications: (): Promise<void> => nativeNotifications.initialize(context),
      readProfiles: (): Promise<string> => this.local.get('profiles'),
      restoreCleanup: (): Promise<void> => this.restoreCleanup(),
      openArchiveStore: (): Promise<void> => this.archiveStore.open(context).catch(() => {}),
      warmBackgroundCaches: (): void => {
        if (!this.detached) {
          nativeLiveView.initialize(context, new LocalLiveViewPrefsStorage(this.local)).catch(() => {});
          replyTranslationStore.loadLocalPrefs(this.local).catch(() => {});
          this.localAiBridge.initialize(context).catch(() => {});
        }
      }
    });
    const share = Number(phase.questionCardHeight);
    if (phase.questionCardHeight && Number.isFinite(share)) this.questionCardHeightShare = Math.max(0, Math.min(1, share));
    const preferences = Wire.parse(phase.preferencesRaw);
    this.appearance = Wire.number(preferences, 'appearance');
    const savedStyle = Wire.text(preferences, 'style', 'system');
    this.style = storedPhoneInterfaceStyle(savedStyle);
    this.alerts = Wire.bool(preferences, 'alerts', true); this.language = Wire.text(preferences, 'language', 'default');
    if (!['default', 'en-US', 'zh-CN', 'ja-JP'].includes(this.language)) this.language = 'default';
    i18n.System.setAppPreferredLanguage(this.language); initializeClientLanguage(this.language);
    const saved = Wire.parse(phase.profilesRaw);
    this.profiles = Wire.rows(saved, 'profiles').map((item: Record<string, Object>) => {
      const profile = new HubProfile(Wire.text(item, 'id'), Wire.text(item, 'name'), Wire.text(item, 'baseUrl'));
      const label = Wire.text(item, 'label');
      if (label) this.workspaceNames.set(profile.id, label);
      profile.addresses = Wire.strings(item, 'addresses'); profile.manualAddressOrder = Wire.bool(item, 'manualAddressOrder'); profile.viaAddresses = Wire.strings(item, 'viaAddresses'); profile.hubId = Wire.text(item, 'hubId'); profile.pin = Wire.text(item, 'pin'); profile.manager = Wire.text(item, 'manager');
      return profile;
    });
    this.ready = true;
    this.bootstrapMetrics = finalizeColdStartMetrics(
      phase.openMs,
      phase.parallelStageMs,
      0,
      Math.max(0, Date.now() - bootStart),
      phase.failedTasks
    );
    const profileSelectStart = Date.now();
    try {
      await this.retryCleanup();
      const active = Wire.text(saved, 'active');
      const profile = this.profiles.find((item: HubProfile) => item.id === active) || this.profiles.find((item: HubProfile) => !this.cleanupProfiles.has(item.id));
      if (profile) { if (this.foreground) await this.selectProfile(profile); else this.profile = profile; }
    } finally {
      const profileSelectMs = Math.max(0, Date.now() - profileSelectStart);
      const totalMs = Math.max(0, Date.now() - bootStart);
      this.bootstrapMetrics = finalizeColdStartMetrics(
        phase.openMs,
        phase.parallelStageMs,
        profileSelectMs,
        totalMs,
        phase.failedTasks
      );
      hilog.info(0x0000, 'PersonaBootstrap', 'coldStart open=%{public}dms parallel=%{public}dms select=%{public}dms total=%{public}dms',
        this.bootstrapMetrics.openMs, this.bootstrapMetrics.parallelStageMs, this.bootstrapMetrics.profileSelectMs, this.bootstrapMetrics.totalMs);
    }
  }
  scope(): string { return scopeKey({ groupId: this.profile.id, managerId: this.profile.manager }); }
  target(row: ResourceRow = this.selected): string { return JSON.stringify([this.scope(), row.kind, row.machine, row.id]); }
  repo(): HubRepository {
    if (!this.repository || !this.connected) throw new Error('offline');
    return this.repository;
  }
  connectionGeneration(): number { return this.generation; }
  appBuildNumber(): number {
    try {
      const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
      return typeof info?.versionCode === 'number' && Number.isFinite(info.versionCode) ? info.versionCode : 0;
    } catch (_) {
      return 0;
    }
  }
  dismissHubCompatNotice(): void { this.hubCompatNoticeDismissed = true; }
  showHubCompatBanner(): boolean {
    return !this.demo && this.connected &&
      (this.hubCompat === 'appTooOld' || (this.hubCompat === 'hubTooOld' && !this.hubCompatNoticeDismissed));
  }
  replyTranslationTarget(): string {
    return clientLocale(this.language === 'default' ? i18n.getSystemLanguage() : this.language);
  }
  private translationOwner(): ReplyTranslationOwner {
    return new ReplyTranslationOwner(
      this.scope(),
      (path: string, method: string, body: Record<string, Object>, timeout: number): Promise<Record<string, Object>> =>
        this.repo().requestDirect(path, method, body, timeout),
      (): Promise<string> => this.ensureDeviceId()
    );
  }
  toggleReplyTranslation(rowId: string, text: string, historical: boolean = false): void {
    replyTranslationStore.toggle(this.translationOwner(), rowId, text, this.replyTranslationTarget(), historical);
  }
  retryReplyTranslation(rowId: string, text: string, historical: boolean = false): void {
    replyTranslationStore.retry(this.translationOwner(), rowId, text, this.replyTranslationTarget(), historical);
  }
  async loadTranslationLocalPrefs(): Promise<void> {
    await replyTranslationStore.loadLocalPrefs(this.local);
  }
  async setReplyTranslationMode(next: ReplyTranslationMode): Promise<void> {
    await replyTranslationStore.setDefaultReplyMode(this.local, next);
  }
  async fetchTranslatePrefs(): Promise<TranslationPrefsData> {
    return replyTranslationStore.fetchRemotePrefs(this.translationOwner());
  }
  async saveTranslatePrefs(next: TranslationPrefsData): Promise<boolean> {
    return replyTranslationStore.saveRemotePrefs(this.translationOwner(), this.local, next);
  }
  async ensureDeviceId(): Promise<string> {
    if (this.cachedDeviceId) return this.cachedDeviceId;
    if (this.context) {
      try {
        const store = await preferences.getPreferences(this.context, 'persona.device-features');
        const existing = (store.getSync('device_id', '') as string || '').trim();
        if (existing) {
          this.cachedDeviceId = existing;
          return existing;
        }
      } catch (_) {}
    }
    try {
      const localExisting = (await this.local.get('device:id')).trim();
      if (localExisting) {
        this.cachedDeviceId = localExisting;
        return localExisting;
      }
    } catch (_) {}
    if (this.demo) {
      this.cachedDeviceId = 'demo-device';
      return this.cachedDeviceId;
    }
    const generated = util.generateRandomUUID(true);
    this.cachedDeviceId = generated;
    if (this.context) {
      try {
        const store = await preferences.getPreferences(this.context, 'persona.device-features');
        store.putSync('device_id', generated);
        await store.flush();
      } catch (_) {}
    }
    try { await this.local.put('device:id', generated); } catch (_) {}
    return generated;
  }
  verifiedServerVersion(feature: string): string {
    return this.connected && !!this.helloHub && this.helloHub === this.profile.hubId &&
      this.owns(this.helloGeneration, this.helloScope) && this.helloFeatures.includes(feature) ? this.helloVersion : '';
  }
  owns(generation: number, scope: string): boolean { return !this.retired && generation === this.generation && scope === this.scope(); }
  selectedScreenMachine(): ResourceRow | undefined {
    const chat = this.selected, profile = this.profile;
    if (!this.connected || this.demo || !this.isChat() || !chat.machine || !profile.id ||
      (chat.group && chat.group !== profile.id) || (chat.manager && chat.manager !== profile.manager)) return undefined;
    const machine = ResourceRow.ownedMachine(this.machines, chat.machine, profile.id, profile.manager);
    if (!machine?.supportsScreen()) return undefined;
    const target = machine.copy(profile.id);
    target.manager = profile.manager;
    return target;
  }
  isChat(): boolean { return this.selected.kind === 'conversation' || this.selected.kind === 'session'; }
  isAppInForeground(): boolean { return !this.retired && this.foreground; }
  isForegroundChat(): boolean { return !this.retired && this.foreground && this.chatVisible && this.isChat(); }
  reportError(error: Error | HttpFailure): void { this.failure(error as Error); }
  operationBlocked(path: string): boolean { return this.unresolvedWrites.some((record: MutationRecord) => record.path === path); }
  private failure(error: Error): void {
    // Reads cancelled by a rejected socket must not replace the reason already shown for this connection.
    if (!this.connected && this.reconnectPaused && this.error &&
      !(error instanceof HttpFailure && (error.resultUnknown || error.resultPending))) return;
    if (error instanceof HttpFailure) {
      if (['secret_handoff_elsewhere', 'secret_run_env_elsewhere', 'secret_run_card_only', 'secret_handoff_card_only', 'outbound_card_only'].includes(error.code)) {
        this.error = error.userMessage || error.code; return;
      }
      const senderErr = outboundSenderErrorKey(error.status, error.code, error.rawBody, error.message);
      if (senderErr) {
        this.error = senderErr; return;
      }
      if (error.code === 'cloudflare_access_required' || error.code === 'cloudflare_access_rejected') {
        this.stopReconnect(); this.error = error.resultUnknown ? 'result_unknown' : error.code; return;
      }
      if (error.status === 401 || error.status === 403) this.stopReconnect();
      if (error.status === 401) { this.pairingRequired = true; this.reconnectPaused = true; }
      this.error = error.resultPending ? 'pending' : error.userMessage ? error.userMessage : error.resultUnknown ? 'result_unknown' : error.code === 'response_too_large' ? 'hub_sync_too_large' : error.status === 401 ? 'welcome' :
        error.status === 403 ? 'permission_denied' : error.status === 409 || error.status === 410 ? 'request_updated' : 'failed';
    } else this.error = ['offline', 'pending_action'].includes(error.message) ? error.message : 'failed';
  }
  private async saveProfiles(): Promise<void> {
    if (this.detached) return;
    const profiles = this.profiles.map((p: HubProfile) => Wire.payload(
      ['id', 'name', 'baseUrl', 'addresses', 'viaAddresses', 'hubId', 'pin', 'manager', 'label', 'manualAddressOrder'],
      [p.id, p.name, p.baseUrl, p.addresses, p.viaAddresses || [], p.hubId, p.pin, p.manager, this.workspaceNames.get(p.id) || '', p.manualAddressOrder]));
    await this.local.put('profiles', JSON.stringify({ profiles: profiles, active: this.profile.id }));
  }
  private async applyAppearance(change: DevicePreferenceChange): Promise<boolean> {
    let saved = false;
    await this.changePreferences(async (): Promise<void> => {
      const mode = change.appearance === undefined ? this.appearance : change.appearance;
      const requested = change.style === undefined ? this.style : change.style;
      const style = storedPhoneInterfaceStyle(requested);
      const alerts = change.alerts === undefined ? this.alerts : change.alerts;
      try { await this.local.put('preferences', JSON.stringify({ appearance: mode, style: style, alerts: alerts, language: this.language })); }
      catch (_) { this.error = 'cache_unavailable'; return; }
      this.appearance = mode; this.style = style; this.alerts = alerts;
      for (const view of this.views.values()) { view.appearance = mode; view.style = style; }
      saved = true;
    });
    return saved;
  }
  async setAppearance(mode: number, style?: string, alerts?: boolean): Promise<boolean> { return await this.applyAppearance({ appearance: mode, style: style, alerts: alerts }); }
  async setStyle(style: string): Promise<void> { await this.applyAppearance({ style: style }); }
  async setAlerts(alerts: boolean): Promise<void> { await this.applyAppearance({ alerts: alerts }); }
  async setLanguage(language: string): Promise<void> {
    if (this.languageChanging || !['default', 'en-US', 'zh-CN', 'ja-JP'].includes(language)) return;
    this.languageChanging = true; let applied = false;
    try {
      await this.changePreferences(async (): Promise<void> => {
        const previous = this.language;
        const effective = clientLocale(i18n.getSystemLanguage());
        const previousNative = previous === 'default' ? (effective === 'zh-Hans' ? 'zh-CN' : effective === 'ja' ? 'ja-JP' : 'en-US') : previous;
        i18n.System.setAppPreferredLanguage(language); applied = true;
        try { await this.local.put('preferences', JSON.stringify({ appearance: this.appearance, style: this.style, alerts: this.alerts, language: language })); }
        catch (error) {
          i18n.System.setAppPreferredLanguage(previousNative);
          if (previous === 'default') i18n.System.setAppPreferredLanguage('default');
          setClientLanguage(previousNative); Strings.refresh(); throw error as Error;
        }
        this.language = language;
        // Native 'default' changes resources only after a cold start. Keep this
        // launch's effective wire language until the UI actually follows it.
        if (language !== 'default') setClientLanguage(language);
        Strings.refresh();
        if (!this.detached) replyTranslationStore.resetAll();
        for (const view of this.views.values()) view.language = language;
        this.announceLanguage();
      });
    } catch (_) { this.error = applied ? 'cache_unavailable' : 'language_change_failed'; }
    finally { this.languageChanging = false; }
  }
  announceLanguage(): void {
    for (const owner of this.directoryOwners()) {
      if (owner.connected && !owner.demo) {
        try { owner.repo().transport.hello(owner.helloFeaturesList()); } catch (_) {}
      }
    }
  }
  async useEndpoint(config: EndpointConfig, name: string, admit?: () => boolean, route?: PairingSshRoute): Promise<void> {
    if (this.forgettingProfiles.has(config.hubId) || this.cleanupProfiles.has(config.hubId)) throw new Error('pending_action');
    if (!this.vault) throw new Error('storage_unavailable');
    if (this.pairingProfiles.size > 0) throw new Error('pending_action');
    if (admit && !admit()) throw new Error('request_updated');
    this.pairingProfiles.add(config.hubId); this.stopReconnect();
    try {
    this.retirePairing(config.hubId);
    this.retireViews(config.hubId);
    if (this.profile.id === config.hubId) this.ssh.stop();
    const epoch = this.forgetEpochs.get(config.hubId) || 0, vault = this.vault;
    const current = (): boolean => epoch === (this.forgetEpochs.get(config.hubId) || 0) && !this.forgettingProfiles.has(config.hubId) && (!admit || admit());
    let previous: string | null = null, written = false;
    let previousAccess: HubAccess | undefined;
    let settleRoute: ((committed: boolean) => Promise<void>) | undefined;
    const rollback = async (): Promise<void> => {
      let installedAccess: HubAccess | undefined;
      const installed = await vault.get(config.hubId, (value: HubAccess | undefined): void => { installedAccess = value; });
      if (installed !== config.token || (config.access ? !config.access.equals(installedAccess) : !!installedAccess)) return;
      if (previous && epoch === (this.forgetEpochs.get(config.hubId) || 0) && !this.forgettingProfiles.has(config.hubId)) await vault.put(config.hubId, previous, previousAccess);
      else await vault.remove(config.hubId);
    };
    await this.credentialChange(config.hubId, async (): Promise<void> => {
      if (!current()) throw new Error('request_updated');
      previous = await vault.get(config.hubId, (value: HubAccess | undefined): void => { previousAccess = value; }); if (!current()) throw new Error('request_updated');
      try {
        if (route) {
          this.local.allowHub(config.hubId);
          const state = this.captureViewPath(this.sshViewKey(config.hubId));
          settleRoute = await route.install(config.hubId, config.baseUrl, config.pin, state, current);
        }
        if (!current()) throw new Error('request_updated');
        await vault.put(config.hubId, config.token, config.access); written = true;
        if (!current()) throw new Error('request_updated');
      } catch (error) {
        try { if (written) await rollback(); } finally { if (settleRoute) await settleRoute(false); }
        throw error as Error;
      }
    });
    if (!current()) {
      try { if (written) await this.credentialChange(config.hubId, rollback); }
      finally { if (settleRoute) await settleRoute(false); }
      throw new Error('request_updated');
    }
    this.retireHubConnections(config.hubId);
    const profile = new HubProfile(config.hubId, name, config.baseUrl);
    profile.addresses = config.alternateUrls?.slice() || []; profile.viaAddresses = config.viaUrls?.slice() || []; profile.hubId = config.hubId; profile.pin = config.pin; profile.manager = config.managerId;
    this.profiles = this.profiles.filter((item: HubProfile) => item.id !== profile.id).concat([profile]);
    if (settleRoute) await settleRoute(true);
    await this.selectProfile(profile);
    } finally {
      this.pairingProfiles.delete(config.hubId);
      if (!this.connected) this.scheduleReconnect();
    }
  }
  async selectProfile(profile: HubProfile, preserve: boolean = false, notification: boolean = false): Promise<void> {
    if (this.retired || this.forgettingProfiles.has(profile.id) || this.cleanupProfiles.has(profile.id)) throw new Error('pending_action');
    if (!this.detached && this.profile.id && (this.profile.id !== profile.id || this.profile.manager !== profile.manager)) this.retireViews();
    if (!notification && this.pendingNotification && (Wire.text(this.pendingNotification, 'profile') !== profile.id || Wire.text(this.pendingNotification, 'manager') !== profile.manager)) {
      this.pendingNotification = undefined; this.notificationEpoch++;
    }
    if (this.demo) {
      void this.clearOnDemo();
    }
    this.local.allowHub(profile.id); ChatAttachments.allowHub(profile.hubId || profile.id);
    this.archiveStore.allowHub(profile.id);
    this.localAiBridge.allowHub(profile.id);
    if (profile.hubId && profile.hubId !== profile.id) this.localAiBridge.allowHub(profile.hubId);
    this.offlineOutbox.allowScope(scopeKey({ groupId: profile.id, managerId: profile.manager }));
    this.ssh.stop(); this.stopReconnect(); this.cancelDraftTimer(); this.clearPendingSeen(); const keep = preserve && profile.id === this.profile.id && profile.manager === this.profile.manager;
    const routeProfileKey = JSON.stringify([profile.id, profile.hubId, profile.pin]);
    if (this.routeProfileKey !== routeProfileKey) {
      this.routeProfileKey = routeProfileKey;
      this.routePreferences = new HubRoutePreferences();
    }
    this.reconnectPaused = false; this.pairingRequired = false;
    if (!keep) { this.reconnectAttempt = 0; this.archives = new SessionArchive(); }
    if (!keep) { this.pendingContinuationDraft = undefined; this.pendingComposeDraft = undefined; }
    const targetScope = this.demo ? 'demo' : profile.id;
    if (this.pendingShareDraft && this.pendingShareDraft.profileScope !== targetScope) {
      this.pendingShareDraft = undefined;
    }
    if (this.pendingShareTodo && this.pendingShareTodo.targetProfileId && this.pendingShareTodo.targetProfileId !== profile.id) {
      this.pendingShareTodo = undefined;
      this.pendingShareTodoLocationPrefix = '';
    }
    this.todayTokensRefreshing = false; this.todayTokensEpoch++;
    const saved = this.persistDraft(); const flushed = this.flushBackgroundCallbacks();
    const generation = ++this.generation; this.selectionGeneration++; const selection = this.selected;
    this.closePendingRoute();
    this.closeTranscript(); this.releaseTerminal(); this.repository?.close(); this.repository = undefined;
    this.sendAttempts.clear(); this.feedbackChanged();
    const previousHub = this.activeHubKey();
    this.profile = profile; this.activeUrl = profile.baseUrl; this.activeRouteVia = false; this.activeRouteProxied = false;
    const scope = this.scope(); this.connected = false;
    this.clearPendingDecisions();
    this.unresolvedWrites = []; this.operationState = '';
    if (!keep) { this.sidebarConfig = ''; this.navigationSyncStatus = 'unknown'; this.navigationError = ''; this.startPageKey = ''; this.navAuthoritativeConfig = ''; this.navPendingUpload = false; this.navPagesPendingUpload = false; this.navStartPendingUpload = false; this.navEditSequence++; this.todayTokens = 0; this.questionReadsBook.reset(); this.questionReadsRevision++; this.rosterDefaultId = ''; this.mainId = ''; this.mainMachineId = ''; this.features = []; this.rememberedHubModules = null; this.useHerdrTabName = false; this.agentsDisplaySupported = false; this.keepSeenUnread = false; this.keepSeenUnreadSupported = false; this.hideAgentIntroducedUnread = false; this.hideAgentIntroducedUnreadSupported = false; this.hideAgentIntroducedUnreadSaving = false; this.agentsDisplaySaving = false; this.agentsDisplayRevision++; this.showBotmux = true; this.showBotmuxSupported = false; this.botmuxOwnerUnionId = undefined; this.turnChangesShown = null; this.turnChangesConfigured = false; this.turnChangesCanWrite = false; this.turnChangesUnsupported = false; this.turnChangesSaving = false; this.turnChangesError = ''; this.turnChangesPendingWrite = undefined; this.turnChangesRevision++; this.conversationOrder = []; this.savedConversationOrder = []; this.conversationArrange.resetPending(); this.initialSessionsListHydrated = false; this.initialHydratedKey = ''; this.refreshStartedWithSessionsList = false; this.helloHydrationKey = ''; this.helloHydrationPromise = undefined; this.publishedImageLimits = {}; this.managers = []; this.pushGradingEnabled = undefined; this.error = ''; this.hubCompat = 'ok'; this.hubCompatNoticeDismissed = false; if (!this.detached) replyTranslationStore.resetAll(); }
    void this.loadBotmuxDisplayMode();
    if (!keep && previousHub !== this.activeHubKey()) { this.countsViews = {}; this.countsRevision++; }
    this.demo = false; this.demoRepository = undefined;
    this.nextSuggestionsValue = null; this.nextSuggestionsLoaded = false; this.nextSuggestionsSaving = false; this.nextSuggestionsError = ''; this.nextSuggestionsRevision++;
    if (!keep) {
      this.todosV2 = true; this.todosV2Supported = false; this.todosV2Prefs = defaultClientTodosV2Prefs();
      this.labsSeen = null; this.todosV2Saving = false; this.todosV2Conflict = false; this.todosV2Error = '';
      this.integrationsV2 = true; this.integrationsV2Supported = false; this.integrationsV2Saving = false; this.integrationsV2Conflict = false; this.integrationsV2Error = ''; this.integrationsProjectionCapable = false;
      this.timelineHighlights = false; this.timelineHighlightsSupported = false; this.timelineHighlightsSaving = false; this.timelineHighlightsConflict = false; this.timelineHighlightsError = ''; this.timelineHighlightsEventConversation = ''; this.timelineHighlightsRevision++;
      this.tasksKernel = false; this.tasksKernelSupported = false; this.tasksKernelSaving = false; this.tasksKernelConflict = false; this.tasksKernelError = '';
      this.intelligentUIV1 = false; this.intelligentUIV1Supported = false; this.intelligentUIV1Saving = false; this.intelligentUIV1Conflict = false; this.intelligentUIV1Error = '';
      this.visualAnswersDensity = 'auto'; this.visualAnswersDensitySupported = false; this.visualAnswersDensitySaving = false; this.visualAnswersDensityConflict = false; this.visualAnswersDensityError = '';
      this.assistantSettingsRevision++; this.assistantLabsRevision++;
    }
    this.namingAgentKeys = [];
    if (!keep) { this.sessionsReady = false; this.sessions = []; this.machines = []; this.conversations = []; this.todos = []; this.inbox = []; this.knowledge = []; this.messages = []; } this.selected = keep ? selection : new ResourceRow(); this.draftLoading = false;
    if (!keep && !this.detached) { this.directoryReady = false; this.directoryLoading = false; this.directoryUnavailable = 0; this.publishDirectory(); }
    if (!keep) { this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false; }
    await Promise.all([saved, flushed]); if (!this.owns(generation, scope)) return;
    const hubKey = this.activeHubKey();
    const shouldLoadCounts = !this.detached && !!hubKey && !this.countsViews[hubKey];
    const profileReads = await Promise.allSettled([
      this.local.get(this.hubModulesKey(profile.id)),
      shouldLoadCounts ? this.local.get(this.countsViewsKey(hubKey)) : Promise.resolve(''),
      this.local.get('agents-introduced-unread-hint-dismissed'),
      this.local.get(this.agentsDisplayKey(profile.id))
    ]);
    if (!this.owns(generation, scope)) return;
    const displayRes = profileReads[3] as PromiseSettledResult<string>;
    if (displayRes.status === 'fulfilled' && displayRes.value) {
      try {
        const p = Wire.parse(displayRes.value);
        if (typeof p['use_herdr_tab_name'] === 'boolean') {
          this.useHerdrTabName = p['use_herdr_tab_name'] === true;
          this.agentsDisplaySupported = true;
        }
        if (typeof p['keep_seen_unread'] === 'boolean') {
          this.keepSeenUnread = p['keep_seen_unread'] === true;
          this.keepSeenUnreadSupported = true;
        }
        if (typeof p['hide_agent_introduced_unread'] === 'boolean') {
          this.hideAgentIntroducedUnread = p['hide_agent_introduced_unread'] === true;
          this.hideAgentIntroducedUnreadSupported = true;
        }
        if (typeof p['show_botmux'] === 'boolean') {
          this.showBotmux = p['show_botmux'] === true;
          this.showBotmuxSupported = true;
        }
        if (typeof p['turn_changes_shown'] === 'boolean' && this.turnChangesShown === null && !this.turnChangesUnsupported) {
          this.turnChangesShown = p['turn_changes_shown'] === true;
        }
      } catch (_) {}
    }
    const hubModulesRes = profileReads[0] as PromiseSettledResult<string>;
    const countsRes = profileReads[1] as PromiseSettledResult<string>;
    const hintRes = profileReads[2] as PromiseSettledResult<string>;
    if (hubModulesRes.status === 'fulfilled') {
      try { this.rememberedHubModules = parseStoredHubModules(hubModulesRes.value); } catch (_) { this.rememberedHubModules = null; }
    } else {
      this.rememberedHubModules = null;
    }
    if (shouldLoadCounts && countsRes.status === 'fulfilled' && countsRes.value) {
      try {
        const decodedCounts = decodeStoredCountsViews(countsRes.value, hubKey);
        if (decodedCounts[hubKey]) {
          this.countsViews = decodedCounts;
          this.countsRevision++;
        }
      } catch (_) {}
    }
    if (hintRes.status === 'fulfilled' && hintRes.value === '1') {
      this.agentIntroducedUnreadHintDismissed = true;
    }
    await this.saveProfiles(); if (!this.owns(generation, scope) || !this.foreground) return;
    let access: HubAccess | undefined;
    const token = await this.vault?.get(profile.id, (value: HubAccess | undefined): void => { access = value; });
    if (!this.owns(generation, scope)) return;
    if (!token) { this.error = 'workspace_pair_again'; this.pairingRequired = true; this.reconnectPaused = true; return; }
    const restore = !keep || !this.sessionsReady;
    if (profile.manager && restore) await this.restoreSnapshot(generation, scope);
    let proxy: SshProxyLease | undefined;
    const networkRevision = this.networkRouteRevision, transport = this.routeTransport();
    let activeAddress = profile.baseUrl;
    let activePin = candidateTlsPin(profile.pin, false, profile.baseUrl);
    let activeIsVia = false;
    let automaticRoute = false;
    const ownsSelection = (): boolean => this.owns(generation, scope) && this.foreground;
    const current = (): boolean => ownsSelection() && this.networkRouteRevision === networkRevision;
    try {
      await this.ssh.bind(this, (): boolean => this.foreground && !this.retired && !this.forgettingProfiles.has(profile.id));
      if (!current()) return;
      const candidates = this.routeCandidates(profile);
      const allowAutomatic = !profile.manualAddressOrder && candidates.length > 1;
      const direct = async (required: boolean, admit: () => boolean, bearer: HubRouteTransport): Promise<MeshRouteCandidate> => {
        if (candidates.length === 1 && !required) return candidates[0];
        const ordered = allowAutomatic ? this.routePreferences.order(bearer, candidates) : candidates;
        const eligible = allowAutomatic ? ordered.filter((route: MeshRouteCandidate): boolean =>
          !this.routePreferences.isDeferred(bearer, canonicalUrlKey(route.url))) : ordered;
        const result = await Pairing.selectRoutes(eligible.length ? eligible : ordered, profile.hubId,
          profile.manualAddressOrder, admit, access).catch(async (error: Error) => {
          if (!admit() || !eligible.length || eligible.length === ordered.length) throw error;
          const deferred = ordered.filter((route: MeshRouteCandidate): boolean => !eligible.includes(route));
          return Pairing.selectRoutes(deferred, profile.hubId, false, admit, access);
        });
        if (allowAutomatic && admit()) this.routePreferences.observe(bearer, this.routeSamples(result.attempts));
        if (!result.winner) throw new Error('hub_unavailable');
        return result.winner;
      };
      const config = this.ssh.configuration, policy = config?.enabled ? config.routePolicy : 'legacy';
      let chosen: MeshRouteCandidate | undefined;
      if (policy === 'fallback') {
        try { chosen = await direct(true, current, transport); }
        catch (error) {
          if (!current()) return;
          proxy = await this.ssh.acquire(current);
          if (!proxy) throw error as Error;
          this.ssh.watchDirect(async (): Promise<string> => {
            const revision = this.networkRouteRevision;
            const route = await direct(true, (): boolean => ownsSelection() && this.networkRouteRevision === revision, this.routeTransport());
            return route.url;
          }, (): void => {
            if (ownsSelection()) this.selectProfile(profile,true).catch((failure: Error) => this.failure(failure));
          });
        }
      } else {
        try { proxy = await this.ssh.acquire(); }
        catch (error) { if (policy !== 'always' || !current()) throw error as Error; }
        if (!proxy) chosen = await direct(policy === 'always', current, transport);
      }
      if (!current()) return;
      if (!proxy && (policy === 'always' || policy === 'fallback')) this.ssh.usingDirectAddress();
      if (chosen) {
        activeAddress = chosen.url; activePin = chosen.pin; activeIsVia = chosen.isVia;
        automaticRoute = allowAutomatic;
      } else if (proxy) {
        activePin = profile.pin;
      }
      this.activeUrl = activeAddress;
      this.activeRouteVia = activeIsVia;
      this.activeRouteProxied = !!proxy;
    } catch (error) { if (current()) this.connectionFailure(error as Error); return; }
    if (!current()) return;
    const routeKey = canonicalUrlKey(activeAddress);
    const dialFailure = (error: Error): void => {
      if (automaticRoute && current()) {
        this.routePreferences.defer(transport, routeKey);
        if (this.routeCandidates(profile).some((route: MeshRouteCandidate): boolean =>
          !this.routePreferences.isDeferred(transport, canonicalUrlKey(route.url)))) {
          this.error = 'offline';
          this.scheduleReconnect();
          return;
        }
      }
      this.connectionFailure(error);
    };
    let defaultOwner = '';
    const probe = new HubTransport(new EndpointConfig(activeAddress, profile.hubId, token, activePin, '', [], proxy, access));
    try {
      const roster = Wire.parse(await probe.request('/api/v1/managers'));
      if (!current()) return;
      defaultOwner = Wire.text(roster, 'default'); this.rosterDefaultId = defaultOwner;
      const managerId = resolveManagerScope(profile.manager, defaultOwner, Wire.rows(roster, 'managers').map((item: Record<string, Object>) => Wire.text(item, 'id')));
      if (managerId !== profile.manager) {
        const canonical = new HubProfile(profile.id, profile.name, profile.baseUrl);
        canonical.manualAddressOrder = profile.manualAddressOrder;
        canonical.addresses = profile.addresses.slice(); canonical.viaAddresses = (profile.viaAddresses || []).slice(); canonical.hubId = profile.hubId; canonical.pin = profile.pin; canonical.manager = managerId;
        this.profiles = this.profiles.map((item: HubProfile) => item.id === canonical.id ? canonical : item);
        await this.selectProfile(canonical); return;
      }
      this.managers = Wire.rows(roster, 'managers').map((item: Record<string,Object>) => ResourceRow.from(item,'manager'));
      this.syncIntegrationsProjectionCapability();
      this.applyCountsRosterReconcile(this.activeHubKey());
    } catch (error) {
      if (!current()) return;
      // A hub without manager support has one legacy scope. Never downgrade a named manager.
      if (!(error instanceof HttpFailure && error.status === 404 && !profile.manager)) { dialFailure(error as Error); return; }
    } finally { probe.close(); }
    if (!profile.manager && restore) await this.restoreSnapshot(generation, scope);
    if (!current()) return;
    const config = new EndpointConfig(activeAddress, profile.hubId, token, activePin, profile.manager, [], proxy, access);
    const repository = new HubRepository(config, this.local, () => { if (this.owns(generation, scope)) this.unresolvedWrites = this.repository?.mutations?.blocked() || []; }, defaultOwner);
    if (!automaticRoute) this.repository = repository;
    await repository.mutations?.load(); if (!current()) { repository.close(); return; }
    this.unresolvedWrites = repository.mutations?.blocked() || [];
    const confirm = (): boolean => {
      if (!current()) return false;
      this.repository = repository;
      this.routePreferences.prefer(transport, routeKey);
      return true;
    };
    const socket = repository.transport;
    await this.connectHubSocket(socket, profile.hubId, (): boolean =>
      this.owns(generation, scope) && repository.transport === socket,
      automaticRoute ? confirm : undefined, (error: Error): void => {
        if (current()) dialFailure(error);
      });
    if (this.owns(generation, scope)) await this.flushNotification();
  }
  private connectHubSocket(transport: HubTransport, hubId: string, owns: () => boolean,
    confirm: (() => boolean) | undefined, dialFailure: (cause: Error) => void): Promise<boolean> {
    return new Promise<boolean>((resolve) => {
      let confirmed = !confirm, closed = false, onlineSince = 0, readyPublished = false, timer = -1;
      const cancel = (): void => {
        closed = true;
        finish(false);
        transport.close();
      };
      const finish = (ready: boolean): void => {
        if (timer !== -1) clearTimeout(timer);
        timer = -1;
        if (this.cancelPendingRoute === cancel) this.cancelPendingRoute = undefined;
        resolve(ready);
      };
      const failed = (cause: Error): void => {
        if (closed) return;
        closed = true;
        finish(false);
        if (!owns()) return;
        if (!confirmed) dialFailure(cause);
        else {
          this.connected = false;
          this.helloGeneration = -1; this.hubCompat = 'ok';
          this.stopCenterRecheck();
          // Keep backing off across short-lived sockets.
          if (onlineSince && Date.now() - onlineSince >= 30000) this.reconnectAttempt = 0;
          this.transcript?.clearLive(); this.transcript?.pauseAutoRetry();
          this.clearPendingDecisions(); this.releaseTerminal();
          this.connectionFailure(cause);
          this.publishConnectionState();
        }
      };
      const ready = (): void => {
        if (readyPublished || !owns()) return;
        readyPublished = true;
        onlineSince = Date.now();
        finish(true);
        this.hubSocketReady();
      };
      if (confirm) {
        this.cancelPendingRoute = cancel;
        timer = setTimeout((): void => {
          failed(new Error('hub_unavailable'));
          transport.close();
        }, 10000);
      }
      transport.connect((payload: string): void => {
        if (closed || !owns()) return;
        if (!confirmed) {
          if (!resolveHelloHubIdentity(payload, hubId).valid) return;
          if (!confirm?.()) { cancel(); return; }
          confirmed = true;
          ready();
        }
        this.event(payload);
      }, (state: string, cause?: Error): void => {
        if (state === 'offline' || state === 'closed') failed(cause || new Error('offline'));
        else if (confirmed && (state === 'ready' || state === 'online')) ready();
      }).catch((error: Error): void => failed(error));
    });
  }
  private hubSocketReady(): void {
    const wasConnected = this.connected;
    this.connected = true;
    this.stopReconnect();
    this.scheduleCenterRecheck();
    if (!wasConnected) this.notifyModelSyncHooks();
    this.resumeSocketChat(wasConnected);
    this.publishConnectionState();
  }
  private resumeSocketChat(replacedRoute: boolean): void {
    if (this.isChat() && (this.chatVisible || this.decisionsVisible)) {
      const row = this.selected;
      if (this.chatVisible) {
        if (this.transcript && this.transcriptKey === this.target(row) && (replacedRoute || !this.transcript.anchored)) {
          this.transcript.onSocketReconnected().catch((error: Error) => {
            if (!this.itemsPageError) this.failure(error);
          });
          this.refreshDecisions().catch(() => {});
        } else {
          this.loadChat(row).catch((error: Error) => this.failure(error));
        }
      }
      else this.refreshDecisions().catch((error: Error) => this.failure(error));
    }
  }
  private publishConnectionState(): void {
    this.publishDirectory();
    if (!this.detached) nativeLiveView.syncFromModel(this).catch(() => {});
  }
  private closePendingRoute(): void {
    this.cancelPendingRoute?.();
  }
  private async restoreSnapshot(generation: number, scope: string): Promise<void> {
    try {
      const owner = this.heldOwner(), heldRevision = owner.heldRevision(scope);
      const snapshot = decodeSessionSnapshot(await new ChatDraftStore(this.local).readSessionSnapshot(scope));
      // An unreadable snapshot (one stored before it was bounded was cut at 8 MiB) is no snapshot; the next sync replaces it.
      if (!this.owns(generation, scope) || heldRevision !== owner.heldRevision(scope) || !snapshot) return;
      const restored = owner.heldReceipts.filter((receipt: HeldActionReceipt) => receipt.scope !== scope);
      for (const saved of Wire.rows(snapshot, 'heldActions')) {
        const target = Wire.text(saved, 'target'), expected = new HeldAgentMessage();
        expected.id = Wire.text(saved, 'id'); if (!target || !expected.id) continue;
        expected.state = Wire.text(saved, 'state'); expected.line = Wire.text(saved, 'line'); expected.deleteOnly = Wire.bool(saved, 'deleteOnly');
        expected.queued = Wire.bool(saved, 'queued') && expected.state !== 'failed';
        restored.push({ scope: scope, pairing: this.pairingRevision(), target: target, expected: expected, deleted: Wire.bool(saved, 'deleted') });
      }
      owner.heldReceipts = restored;
      this.sessionsReady = Wire.has(snapshot, 'sessions');
      this.sessions = Wire.rows(snapshot, 'sessions').map((data: Record<string, Object>) => this.cachedRow(data, 'session'));
      this.sidebarConfig = Wire.text(snapshot, 'sidebarConfig');
      if (this.sidebarConfig) {
        const config=Wire.parse(this.sidebarConfig);
        this.mainId=Wire.text(config,'main'); this.mainMachineId=Wire.text(config,'main_machine_id');
        this.startPageKey = typeof config['start'] === 'string' ? (config['start'] as string) : '';
      }
      this.conversations = Wire.rows(snapshot, 'conversations').map((data: Record<string, Object>) => this.cachedRow(data, 'conversation')); this.publishDirectory();
    } catch (_) { if (this.owns(generation, scope)) this.error = 'cache_unavailable'; }
  }
  listedManagers(): ResourceRow[] {
    return this.managers.filter((row: ResourceRow) => !!row.id && !Wire.bool(row.data(), 'hidden'));
  }
  async selectListedManager(id: string, sourceScope: string): Promise<void> {
    if (sourceScope !== this.scope() || this.profile.manager === id) return;
    const row = this.listedManagers().find((item: ResourceRow) => item.id === id);
    if (!row || row.isInstallingManager()) return;
    const group = this.profile.id;
    try { await this.selectManager(id); }
    catch (error) {
      if (this.profile.id === group && (this.scope() === sourceScope || this.profile.manager === id)) this.reportError(error as Error);
    }
  }
  async selectManager(id: string): Promise<void> {
    if (this.demo && id === this.profile.manager) return;
    const profile = new HubProfile(this.profile.id, this.profile.name, this.profile.baseUrl);
    profile.addresses = this.profile.addresses.slice(); profile.manualAddressOrder = this.profile.manualAddressOrder; profile.viaAddresses = (this.profile.viaAddresses || []).slice(); profile.hubId = this.profile.hubId; profile.pin = this.profile.pin; profile.manager = id;
    this.profiles = this.profiles.map((item: HubProfile) => item.id === profile.id ? profile : item);
    await this.selectProfile(profile);
  }
  async forgetProfile(id: string): Promise<void> {
    if (this.directoryParent) return this.directoryParent.forgetProfile(id);
    let profile = this.profiles.find((item: HubProfile) => item.id === id);
    if (!profile && this.cleanupProfiles.has(id)) { profile = new HubProfile(id); profile.hubId = this.cleanupProfiles.get(id) || id; }
    if (!profile || this.forgettingProfiles.has(id)) return;
    this.cleanupProfiles.set(id, profile.hubId || id); this.pendingCleanupCount = this.cleanupProfiles.size;
    this.forgettingProfiles.add(id); AssistantViewModel.forgetProfile(id); conversationTopicsStore.forgetHub(id); this.retireViews(id);
    this.retirePairing(id);
    const profileHubId = profile.hubId;
    const sharedHubElsewhere = !!profileHubId && profileHubId !== id &&
      this.profiles.some((item: HubProfile) => item.id !== id && item.hubId === profileHubId);
    let nextCounts = reduceCountsViews(this.countsViews, { event: 'signedOut', hub: id });
    if (profileHubId && profileHubId !== id && !sharedHubElsewhere) {
      nextCounts = reduceCountsViews(nextCounts, { event: 'signedOut', hub: profileHubId });
    }
    if (nextCounts !== this.countsViews) {
      this.countsViews = nextCounts;
      this.countsRevision++;
    }
    const belongsToHub = (scope: string): boolean => (JSON.parse(scope) as string[])[0] === id;
    this.heldReceipts = this.heldReceipts.filter((receipt: HeldActionReceipt) => !belongsToHub(receipt.scope));
    for (const scope of this.heldRevisions.keys()) if (belongsToHub(scope)) this.heldRevisions.delete(scope);
    this.forgetEpochs.set(id, (this.forgetEpochs.get(id) || 0) + 1);
    if (this.pendingNotification && Wire.text(this.pendingNotification, 'profile') === id) { this.pendingNotification = undefined; this.notificationEpoch++; }
    const remainingOtherHubs = this.profiles.filter((item: HubProfile) => item.id !== id).length;
    if (this.pendingShareHandoff && (this.pendingShareHandoff.targetProfileId === id || this.profile.id === id || (!this.pendingShareHandoff.targetProfileId && remainingOtherHubs === 0))) {
      this.pendingShareHandoff = undefined;
      this.pendingShareHandoffRevision++;
    }
    if (this.pendingShareDraft && (this.pendingShareDraft.profileScope === id || this.profile.id === id || (!this.pendingShareDraft.profileScope && remainingOtherHubs === 0))) {
      this.pendingShareDraft = undefined;
    }
    if (this.pendingShareTodo && (this.pendingShareTodo.targetProfileId === id || this.profile.id === id || (!this.pendingShareTodo.targetProfileId && remainingOtherHubs === 0))) {
      this.pendingShareTodo = undefined;
      this.pendingShareTodoLocationPrefix = '';
      this.pendingShareTodoRevision++;
    }
    if (this.profile.id === id || remainingOtherHubs === 0) {
      this.consumedShareHandoffTokens.clear();
    }
    try {
    if (this.profile.id === id) {
      this.ssh.stop();
      this.stopReconnect(); this.cancelDraftTimer(); this.clearPendingSeen(); this.closeTranscript(); this.releaseTerminal();
      this.repository?.close(); this.repository = undefined; this.generation++; this.selectionGeneration++;
      this.closePendingRoute();
      this.profile = new HubProfile(); this.connected = false; this.selected = new ResourceRow();
    this.archives = new SessionArchive();
      this.sendAttempts.clear(); this.feedbackChanged();
      this.sessionsReady = false; this.sessions = []; this.conversations = []; this.machines = []; this.managers = []; this.todos = []; this.knowledge = []; this.inbox = [];
      this.clearPendingDecisions();
      this.clearDelegatedState();
      this.messages = []; this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false; this.detail = ''; this.reply = ''; this.mainId = ''; this.mainMachineId = ''; this.sidebarConfig = ''; this.navigationSyncStatus = 'unknown'; this.navigationError = ''; this.startPageKey = ''; this.navAuthoritativeConfig = ''; this.navPendingUpload = false; this.navPagesPendingUpload = false; this.navStartPendingUpload = false; this.todayTokens = 0; this.todayTokensRefreshing = false; this.todayTokensEpoch++; this.questionReadsBook.reset(); this.questionReadsRevision++;
      this.unresolvedWrites = []; this.operationState = ''; this.notificationTarget = ''; this.pendingXiaoYiRoute = ''; this.pendingContinuation = ''; this.pendingContinuationDraft = undefined; this.pendingComposeDraft = undefined; this.draftLoading = false; this.features = []; this.rememberedHubModules = null; this.useHerdrTabName = false; this.agentsDisplaySupported = false; this.keepSeenUnread = false; this.keepSeenUnreadSupported = false; this.hideAgentIntroducedUnread = false; this.hideAgentIntroducedUnreadSupported = false; this.hideAgentIntroducedUnreadSaving = false; this.agentsDisplaySaving = false; this.agentsDisplayRevision++; this.showBotmux = true; this.showBotmuxSupported = false; this.botmuxOwnerUnionId = undefined; this.turnChangesShown = null; this.turnChangesConfigured = false; this.turnChangesCanWrite = false; this.turnChangesUnsupported = false; this.turnChangesSaving = false; this.turnChangesError = ''; this.turnChangesPendingWrite = undefined; this.turnChangesRevision++; this.conversationOrder = []; this.savedConversationOrder = []; this.conversationArrange.resetPending(); this.initialSessionsListHydrated = false; this.initialHydratedKey = ''; this.refreshStartedWithSessionsList = false; this.helloHydrationKey = ''; this.helloHydrationPromise = undefined; this.nextSuggestionsValue = null; this.nextSuggestionsLoaded = false; this.nextSuggestionsSaving = false; this.nextSuggestionsError = ''; this.nextSuggestionsRevision++;
      this.todosV2 = true; this.todosV2Supported = false; this.todosV2Prefs = defaultClientTodosV2Prefs(); this.labsSeen = null; this.todosV2Saving = false; this.todosV2Conflict = false; this.todosV2Error = ''; this.integrationsV2 = true; this.integrationsV2Supported = false; this.integrationsV2Saving = false; this.integrationsV2Conflict = false; this.integrationsV2Error = ''; this.integrationsProjectionCapable = false; this.timelineHighlights = false; this.timelineHighlightsSupported = false; this.timelineHighlightsSaving = false; this.timelineHighlightsConflict = false; this.timelineHighlightsError = ''; this.timelineHighlightsEventConversation = ''; this.timelineHighlightsRevision++; this.tasksKernel = false; this.tasksKernelSupported = false; this.tasksKernelSaving = false; this.tasksKernelConflict = false; this.tasksKernelError = ''; this.assistantSettingsRevision++; this.assistantLabsRevision++; this.error = ''; this.hubCompat = 'ok'; this.hubCompatNoticeDismissed = false; if (!this.detached) replyTranslationStore.resetAll();
      this.namingAgentKeys = [];
      this.publishedImageLimits = {};
      this.pushGradingEnabled = undefined;
    }
    this.publishDirectory();
    try { await this.saveCleanup(); } catch (_) { this.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    const forgettingSsh = this.ssh.forget(id);
    const forgettingRecordings = this.context ? KnowledgeRecording.forgetProfile(id, this.context) : Promise.resolve();
    const forgettingLook = deviceLook.forgetHub(id, profile.hubId || id);
    // Retire writes before awaiting credential removal so late callbacks cannot recreate cached content.
    const purging = this.local.purgeHub(id);
    const purgingArchive = this.archiveStore.purgeHub(id);
    const purgingDistinctHubArchive = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.archiveStore.purgeHub(profile.hubId)
      : Promise.resolve();
    const purgingLocalAi = this.localAiBridge.purgeHub(id);
    const purgingDistinctLocalAi = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.localAiBridge.purgeHub(profile.hubId)
      : Promise.resolve();
    const purgingConfidentialVault = this.confidentialVault
      ? this.confidentialVault.remove(id)
      : Promise.resolve();
    const purgingDistinctConfidentialVault = this.confidentialVault && profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.confidentialVault.remove(profile.hubId)
      : Promise.resolve();
    const purgingCounts = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.local.remove(this.countsViewsKey(profile.hubId))
      : Promise.resolve();
    this.forgottenProfile = id; this.forgottenEpoch++;
    MutationStore.forgetHub(this.local, id);
    this.offlineOutbox.forgetHub(id);
    const cleanup = await Promise.allSettled([
      forgettingSsh,
      forgettingRecordings,
      forgettingLook,
      purging,
      purgingArchive,
      purgingDistinctHubArchive,
      purgingLocalAi,
      purgingDistinctLocalAi,
      purgingConfidentialVault,
      purgingDistinctConfidentialVault,
      purgingCounts
    ]);
    let cleanupFailed = cleanup.some((result: PromiseSettledResult<void>): boolean => result.status === 'rejected');
    if (this.context) { try { await ChatAttachments.forgetHub(this.context, profile.hubId || id); } catch (_) { cleanupFailed = true; } }
    if (this.context) { try { clearImagePreviews(this.context, profile.hubId || id); } catch (_) { cleanupFailed = true; } }
    try { await nativeNotifications.clear(id); } catch (_) { cleanupFailed = true; }
    if (!this.detached) { nativeLiveView.stopNow(id).catch(() => {}); }
    if (this.context) {
      for (const hook of ClientModel.forgetHooks) {
        try { await hook(id, this.context); } catch (_) {}
      }
      if (!this.detached && (!this.profile.id || this.profile.id === id)) {
        try { await clearWidgetSnapshot(this.context); } catch (_) {}
      }
    }
    try { await this.credentialChange(id, async (): Promise<void> => { await this.vault?.remove(id, true); }); } catch (_) { cleanupFailed = true; }
    this.profiles = this.profiles.filter((item: HubProfile) => item.id !== id); this.workspaceNames.delete(id); this.publishDirectory();
    try { await this.saveProfiles(); } catch (_) { cleanupFailed = true; }
    if (cleanupFailed) { this.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    this.cleanupProfiles.delete(id);
    try { await this.saveCleanup(); }
    catch (_) { this.cleanupProfiles.set(id, profile.hubId || id); this.pendingCleanupCount = this.cleanupProfiles.size; this.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    if (this.cleanupProfiles.size === 0 && this.error === 'cleanup_incomplete') this.error = '';
    } finally { this.forgettingProfiles.delete(id); }
  }
  private applyCountsFrame(payload: string): void {
    const target = this.countsAuthority();
    const hub = target.activeHubKey();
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
      target.persistCountsViews(hub);
      target.notifyStatusHooks();
    }
  }
  private event(payload: string): void {
    try {
      const data = Wire.parse(payload), type = Wire.text(data, 'type');
      if (type === 'hello') {
        this.helloGeneration = -1;
        const hubId = Wire.text(data, 'hub_id');
        if (hubId && hubId !== this.profile.hubId) { this.repository?.close(); this.error = 'identity_changed'; return; }
        if (hubId && hubId === this.profile.hubId) {
          this.helloHub = hubId; this.helloScope = this.scope(); this.helloGeneration = this.generation;
          this.helloVersion = Wire.text(data, 'server_version'); this.helloFeatures = Wire.strings(data, 'features');
        }
      }
      this.workspace?.onEvent(data);
      if (type === 'tool_call') this.deviceEvent?.(payload);
      if ((type === 'urgent_call' || type === 'live_calls') && !this.detached) this.callEvent?.(type, data);
      for (const listener of this.eventListeners) { try { listener(payload, type); } catch (_) {} }
      if (type === 'items' || type === 'items_replace' || type === 'delta' || type === 'live_tools' || type === 'live') {
        this.sideViews.forEach((sv: ClientModel) => {
          if (!sv.retired) sv.transcript?.receive(data);
        });
      }
      if (type === 'interaction' || type === 'interactions' || type === 'interaction_resolved') {
        this.sideViews.forEach((sv: ClientModel) => {
          if (!sv.retired && sv.isChat() && sv.selected.kind === 'session') {
            sv.refreshDecisions().catch(() => {});
          }
        });
      }
      if (type === 'interaction_reanswered') {
        const parsedRe = parseInteractionReansweredEvent(data);
        if (parsedRe) {
          this.sideViews.forEach((sv: ClientModel) => {
            if (!sv.retired) sv.noteReanswered(parsedRe.id, parsedRe.answers);
          });
        }
      }
      if (type === 'hello') {
        this.publishedImageLimits = Wire.object(data, 'image_limits');
        this.features = Wire.strings(data, 'features');
        this.pushGradingEnabled = Wire.has(data, 'push_grading') ? Wire.bool(data, 'push_grading') : undefined;
        const hubKey = this.activeHubKey();
        if (hubKey && !this.features.includes(COUNTS_VIEW_FEATURE)) {
          const auth = this.countsAuthority();
          const cleared = reduceCountsViews(auth.countsViews, { event: 'unsupported', hub: hubKey });
          if (cleared !== auth.countsViews) {
            auth.countsViews = cleared;
            auth.countsRevision++;
            auth.persistCountsViews(hubKey);
          }
        } else if (hubKey) {
          this.applyCountsRosterReconcile(hubKey);
        }
        this.connected = true; this.error = '';
        this.hubCompat = evaluateHubCompat({
          protocol: Wire.has(data, 'protocol') ? Wire.number(data, 'protocol', 0) : undefined,
          min_app_build: Wire.has(data, 'min_app_build') ? Wire.number(data, 'min_app_build', 0) : undefined
        }, this.appBuildNumber());
        conversationTopicsStore.reconnect(this);
        if (this.features.length > 0 && this.profile.id) {
          const published = extractPublishedModules(this.features);
          this.rememberedHubModules = published;
          this.local.put(this.hubModulesKey(this.profile.id), serializeStoredHubModules(published)).catch(() => {});
        }
        this.repository?.transport.hello(this.helloFeaturesList());
        const generation = this.generation, scope = this.scope();
        this.reconcileWrites().then(async (): Promise<void> => {
          if (this.owns(generation, scope)) await this.hydrateSessionListAfterHello(generation, scope);
        }).then(async (): Promise<void> => { if (this.owns(generation, scope)) await this.flushNotification(); }).then((): void => { if (this.owns(generation, scope)) void this.drainAutoSendOfflineQueue(); }).catch((error: Error) => { if (this.owns(generation, scope)) this.failure(error); });
      } else if (type === 'counts') {
        this.applyCountsFrame(payload);
      } else if (type === 'push_grading') {
        this.pushGradingEnabled = Wire.bool(data, 'enabled');
      } else if (type === 'sessions_list') {
        const rev = Wire.text(data, 'revision');
        const hydrating = this.helloHydrationPromise && this.helloHydrationKey === JSON.stringify([this.generation, this.scope()]);
        if (!(hydrating && !rev) && !this.repository?.hasSessionRevision(rev)) this.queueRefresh(true);
      } else if (type === 'notify') { if (!this.detached) nativeNotifications.receive(this, data); }
      else if (type === 'fleet') { if (!this.detached) nativeLiveView.receiveFleetEvent(this, data).catch(() => {}); }
      else if (type === 'navigation') {
        if (this.navPendingUpload || this.navigationSaving) return;
        if (Wire.has(data, 'pages') || Wire.has(data, 'start') || Wire.has(data, 'overview') || Wire.has(data, 'hidden') || Wire.has(data, 'hidden_pages')) {
          this.applyNavigationConfig(data, true);
        } else if (this.repository && !this.demo) {
          this.refreshNavigation(this.repository, this.generation, this.scope()).catch(() => {});
        }
      }
      else if (type === 'items' || type === 'items_replace' || type === 'delta' || type === 'live_tools' || type === 'live') { this.transcript?.receive(data); } else if (type === 'terminal') {
        if (Wire.text(data, 'machine_id') === this.selected.machine && Wire.text(data, 'session_id') === this.selected.session)
          this.terminalText = (this.terminalText + Wire.text(data, 'data')).slice(-200000);
      } else if (type === 'assistant_starred') {
        this.starredRevision++;
      } else if (type === 'timeline_highlights') {
        this.timelineHighlightsEventConversation = Wire.text(data, 'conversation');
        this.timelineHighlightsRevision++;
      } else if (type === 'assistant_watches') {
        const eventManager = Wire.text(data, 'manager');
        if (assistantWatchesEventMatchesManager(eventManager, this.profile.manager, this.rosterDefaultId)) {
          this.assistantWatchesEventManager = eventManager;
          this.assistantWatchesRevision++;
        }
      } else if (type === 'assistant_settings') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.profile.manager) {
          if (Wire.has(data, 'settings')) this.acceptAssistantSettings(Wire.object(data, 'settings'));
          else this.acceptAssistantSettings(data);
          this.assistantSettingsRevision++;
          this.todoRead.change++;
          if (!this.demo && this.repository) {
            this.refreshAssistantSettings().catch(() => {});
            this.queueRefresh(true);
          }
        }
      } else if (type === 'assistant_labs_seen') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.profile.manager) {
          const parsedSeen = parseAssistantLabsSeen(data);
          if (parsedSeen !== null) {
            this.labsSeen = parsedSeen;
            this.assistantSettingsRevision++;
          } else if (!this.demo && this.repository) {
            this.refreshAssistantSettings().catch(() => {});
          }
        }
      } else if (type === 'conversation_topics') {
        const convId = Wire.text(data, 'conversation_id', Wire.text(data, 'conversation'));
        const ver = Wire.number(data, 'version', 0);
        if (convId) conversationTopicsStore.invalidate(this, convId, ver);
      } else if (type === 'interaction_reanswered') {
        const parsedRe = parseInteractionReansweredEvent(data);
        if (parsedRe) this.noteReanswered(parsedRe.id, parsedRe.answers);
      } else if (['interaction', 'interactions', 'interaction_resolved', 'session', 'sessions', 'sessions_delta', 'item', 'items', 'session_delta', 'todo', 'inbox', 'task_plan', 'assistant_feed', 'managers', 'machines'].includes(type)) {
        if (type === 'interaction_resolved') {
          const ixObj = Wire.object(data, 'interaction');
          const resolvedId = Wire.text(data, 'id') || Wire.text(ixObj, 'id');
          const resInfo = parseResolutionInfo(data);
          const viaWire = answeredViaToWire(parseAnsweredVia(data['answered_via']));
          if (resolvedId) {
            const matched = this.pendingDecisions.find((item: Decision) => item.id === resolvedId) ||
              (this.decision?.id === resolvedId ? this.decision : undefined) ||
              (Object.keys(ixObj).length > 0 ? decodeInteractionDecision(data) : undefined);
            if (matched && viaWire) {
              const parsedRaw = Wire.parse(matched.raw);
              parsedRaw['answered_via'] = viaWire;
              matched.raw = JSON.stringify(parsedRaw);
            }
            if (matched && resInfo.answered_by === 'assistant') {
              this.keepDelegatedAnswer(matched, resInfo.answered_by, resInfo.reason, resInfo.answers);
            }
          }
        }
        if (type === 'inbox') this.inboxRead.change++;
        if (type === 'todo') this.todoRead.change++;
        this.queueRefresh(['session','sessions','sessions_delta','session_delta','machines','managers','todo','inbox'].includes(type));
      }
    } catch (_) { this.error = 'failed'; }
  }
  private queueRefresh(background: boolean = false): void {
    const canWait = background && (this.feedTimer === -1 || this.queuedRefreshCanWait);
    this.queuedRefreshCanWait = canWait;
    if (this.feedTimer !== -1) clearTimeout(this.feedTimer);
    const generation = this.generation, scope = this.scope();
    this.feedTimer = setTimeout(() => {
      this.feedTimer = -1;
      // A push may arrive after an in-flight GET already read the previous row.
      Promise.resolve(this.refreshTask).then(async (): Promise<void> => {
        if (!this.owns(generation, scope)) return;
        if (canWait && this.transcript?.readingHistory) { this.heldRefresh = true; return; }
        this.heldRefresh = false; await this.refresh(canWait);
      }).catch((error: Error) => { if (this.owns(generation, scope)) this.failure(error); });
    }, 100);
  }
  private directoryRefreshOnly: boolean = false;
  async refresh(directoryEvent: boolean = false): Promise<void> {
    const owner = JSON.stringify([this.generation, this.scope()]);
    if (this.refreshTask && this.refreshOwner === owner) {
      if (directoryEvent || !this.directoryRefreshOnly) return this.refreshTask;
      await this.refreshTask;
      if (owner === JSON.stringify([this.generation,this.scope()])) await this.refresh();
      return;
    }
    this.directoryRefreshOnly = directoryEvent;
    const task = this.refreshCurrent(directoryEvent); this.refreshTask = task; this.refreshOwner = owner;
    try { await task; } finally { if (this.refreshTask === task) this.refreshTask = undefined; }
  }
  private async refreshCurrent(directoryEvent: boolean = false): Promise<void> {
    if (this.demo && this.demoRepository) { this.refreshDemo(); if (this.isChat() && this.chatVisible) await this.loadChat(this.selected); return; }
    if (!this.connected || !this.repository) return;
    const generation = this.generation, scope = this.scope(), repo = this.repository, owner = this.heldOwner(), heldRevision = owner.heldRevision(scope);
    this.busy = true;
    try {
      const startGeneration = this.generation, startScope = this.scope();
      const startAssistantRev = this.assistantSettingsReadRev;
      const previousSessions = this.sessions, previousChats = this.conversations;
      const paged = this.features.includes('sessions_list');
      this.refreshStartedWithSessionsList = paged;
      const sessionsPromise = repo.sessions(paged);
      const assistantPromise = repo.call('/api/v1/assistant').then((snapshot: Record<string, Object>): Record<string, Object> => {
        if (this.owns(startGeneration, startScope) && this.repository === repo && (paged || !this.sessionsReady || this.conversations.length === 0)) {
          this.landAssistantSnapshot(snapshot, true, this.assistantSettingsReadRev === startAssistantRev);
        }
        return snapshot;
      });
      const fetched = await Promise.all([sessionsPromise, assistantPromise]);
      const sessions = fetched[0], assistant = fetched[1];
      const machines = await repo.machines();
      let managers: ResourceRow[] = [];
      let managersReadOk = false;
      let rosterDefault = this.rosterDefaultId;
      if (this.managers.length || this.features.includes('sessions_manager') || this.features.includes('managers')) {
        try { managers = await repo.list('/api/v1/managers', 'managers', 'manager', false, (roster: Record<string,Object>) => { rosterDefault = Wire.text(roster,'default'); }); managersReadOk = true; }
        catch (error) { if (!(error instanceof HttpFailure) || ![404,501].includes(error.status)) throw error as Error; }
      }
      if (!this.owns(generation, scope)) return;
      if (heldRevision !== owner.heldRevision(scope)) { this.queueRefresh(); return; }
      sessions.forEach((row: ResourceRow) => row.group = this.profile.id); machines.forEach((row: ResourceRow) => row.group = this.profile.id);
      this.sessions = ResourceRow.reconcile(this.sessions, sessions);
      this.sessionsReady = true;
      this.machines = ResourceRow.reconcile(this.machines, machines);
      this.managers = ResourceRow.reconcile(this.managers, managers);
      this.rosterDefaultId = rosterDefault;
      this.syncIntegrationsProjectionCapability();
      if (managersReadOk) {
        this.applyCountsRosterReconcile(this.activeHubKey());
      }
      if (!this.detached && this.syncedGeneration !== generation) {
        this.syncedGeneration = generation;
        hilog.info(0x0000, 'PersonaNet', 'initial_sync_complete %{public}s', this.features.includes('sessions_list') ? 'paged' : 'legacy');
      }
      this.updateSendFeedbackSessions(sessions);
      this.notifyStatusHooks();
      if (owner.heldReceipts.length) owner.heldReceipts = owner.heldReceipts.filter((receipt: HeldActionReceipt) => {
        if (receipt.scope !== scope) return true;
        const row = this.sessions.find((item: ResourceRow) => this.target(item) === receipt.target);
        if (receipt.pairing !== this.pairingRevision()) return false;
        // The Hub can omit an entire computer while its manager still holds this operation.
        if (!row) return true;
        if (receipt.deleted) return this.removeHeldMessage(row, receipt.expected.id);
        // The Hub can return the same cached failure after the manager has already started checking.
        return !!this.matchingHeldInstruction(receipt.expected, row);
      });
      this.publishDirectory();
      if (!this.detached) nativeLiveView.syncFromModel(this).catch(() => {});
      const beforeSelection = this.selected, beforeRaw = beforeSelection.raw, beforeState = beforeSelection.state;
      if (this.selected.kind === 'session') {
        const archived = Wire.bool(this.selected.data(), 'archived');
        const selected = this.sessions.find((item: ResourceRow) => item.id === this.selected.id && item.machine === this.selected.machine) ||
          (archived || this.selected.session.includes('@') ? this.sessionFamily(this.selected).find(this.selected) : undefined);
        if (selected) {
          if (!this.selected.matches(selected)) this.selected = selected;
        }
        else if (archived) this.clearPendingDecisions();
        else { this.selected.raw = JSON.stringify(Wire.payload(['read_only'], [true])); this.selected.state = 'unknown'; this.clearPendingDecisions(); }
        this.reconcileMessageCopies();
      }
      this.landAssistantSnapshot(assistant, false, this.assistantSettingsReadRev === startAssistantRev);
      this.indexDirectoryArchive();
      if (this.selected.kind === 'conversation') {
        const current = this.conversations.find((row: ResourceRow) => row.id === this.selected.id && (!row.machine || !this.selected.machine || row.machine === this.selected.machine));
        if (current) this.selected = current;
      }
      const heldActions = owner.heldReceipts.filter((receipt: HeldActionReceipt) => receipt.scope === scope)
        .map((receipt: HeldActionReceipt) => this.cachedHeldAction(receipt));
      const revision = repo.sessionListRevision;
      const stamp = revision ? JSON.stringify([generation, revision, heldRevision, heldActions.length, this.sidebarConfig]) : '';
      if (!stamp || stamp !== this.savedSnapshotStamp || previousSessions !== this.sessions || previousChats !== this.conversations) {
        this.savedSnapshotStamp = '';
        const current = (): boolean => this.owns(generation, scope) && owner.heldRevision(scope) === heldRevision;
        try {
          await new ChatDraftStore(this.local).saveSessionSnapshot(scope, this.sessions, this.conversations, heldActions, current, this.sidebarConfig);
          if (current()) this.savedSnapshotStamp = stamp;
        } catch (_) { if (this.owns(generation, scope)) this.error = 'cache_unavailable'; }
      }
      const sameSession = this.selected.kind === 'session' && this.selected === beforeSelection &&
        this.selected.raw === beforeRaw && this.selected.state === beforeState;
      const subscribed = directoryEvent && sameSession && this.transcriptKey === this.target() && this.transcript?.canDeferDirectoryRead();
      if (this.isChat() && this.chatVisible && !subscribed) await this.loadChat(this.selected);
      else if (this.isChat() && (this.decisionsVisible || this.chatVisible)) await this.refreshDecisions();
      else this.readInteractionSnapshot().catch(() => {});
      this.refreshPhoneList('todo', repo, generation, scope, false).catch(() => {});
      if (this.section === 2) await this.refreshPhoneList('inbox', repo, generation, scope, true);
      else if (!this.detached) this.refreshPhoneList('inbox', repo, generation, scope, false).catch(() => {});
      this.refreshAgentsDisplay(repo, generation, scope).catch(() => {});
      this.refreshTurnChangesSettings(repo, generation, scope).catch(() => {});
      this.refreshNavigation(repo, generation, scope).catch(() => {});
      this.refreshTodayTokens(repo, generation, scope).catch(() => {});
    } catch (error) { if (this.owns(generation, scope)) this.failure(error as Error); }
    finally { if (this.owns(generation, scope)) { this.busy = false; this.publishDirectory(); this.syncSideViews(); } }
  }
  private syncViewsAgentsDisplay(profileId: string, supported: boolean, enabled: boolean, keepSeenSupported: boolean = this.keepSeenUnreadSupported, keepSeen: boolean = this.keepSeenUnread): void {
    for (const view of this.views.values()) {
      if (view.profile.id === profileId && !view.retired) {
        view.agentsDisplaySupported = supported;
        view.useHerdrTabName = enabled;
        view.keepSeenUnreadSupported = keepSeenSupported;
        view.keepSeenUnread = keepSeen;
      }
    }
  }
  private applyHideAgentIntroduced(profileId: string, supported: boolean, enabled: boolean): void {
    this.hideAgentIntroducedUnreadSupported = supported; this.hideAgentIntroducedUnread = enabled;
    for (const v of this.views.values()) if (v.profile.id === profileId && !v.retired) { v.hideAgentIntroducedUnreadSupported = supported; v.hideAgentIntroducedUnread = enabled; }
  }
  private syncViewsBotmuxDisplayMode(profileId: string, mode: BotmuxDisplayMode): void {
    for (const view of this.views.values()) {
      if (view.profile.id === profileId && !view.retired) {
        view.botmuxDisplayModeRevision++;
        view.botmuxDisplayMode = mode;
      }
    }
  }
  private syncViewsShowBotmux(profileId: string, supported: boolean, showBotmux: boolean, ownerUnionId?: string): void {
    for (const view of this.views.values()) {
      if (view.profile.id === profileId && !view.retired) {
        view.showBotmuxSupported = supported;
        view.showBotmux = showBotmux;
        view.botmuxOwnerUnionId = ownerUnionId;
      }
    }
  }
  private syncViewsTurnChanges(profileId: string): void {
    for (const view of this.views.values()) {
      if (view.profile.id === profileId && !view.retired) {
        const prev = view.turnChangesShown;
        view.turnChangesShown = this.turnChangesShown;
        view.turnChangesConfigured = this.turnChangesConfigured;
        view.turnChangesCanWrite = this.turnChangesCanWrite;
        view.turnChangesUnsupported = this.turnChangesUnsupported;
        view.turnChangesError = this.turnChangesError;
        if (prev !== view.turnChangesShown && view.renderedMessages.length > 0) {
          view.publishMessages();
        }
      }
    }
  }
  private persistAgentsDisplayCache(profileId: string): Promise<void> {
    if (this.demo) return Promise.resolve();
    const k: string[] = [], v: Object[] = [];
    if (this.agentsDisplaySupported) { k.push('use_herdr_tab_name'); v.push(this.useHerdrTabName); }
    if (this.keepSeenUnreadSupported) { k.push('keep_seen_unread'); v.push(this.keepSeenUnread); }
    if (this.hideAgentIntroducedUnreadSupported) { k.push('hide_agent_introduced_unread'); v.push(this.hideAgentIntroducedUnread); }
    if (this.showBotmuxSupported) { k.push('show_botmux'); v.push(this.showBotmux); }
    if (this.turnChangesShown !== null && !this.turnChangesUnsupported) { k.push('turn_changes_shown'); v.push(this.turnChangesShown === true); }
    return k.length ? this.local.put(this.agentsDisplayKey(profileId), JSON.stringify(Wire.payload(k, v))).catch(() => {}) : Promise.resolve();
  }
  dismissAgentIntroducedUnreadHint(): void { this.agentIntroducedUnreadHintDismissed = true; this.local.put('agents-introduced-unread-hint-dismissed', '1').catch(() => {}); }
  async refreshNavigation(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.demo) return;
    if (this.navPendingUpload) {
      const pages = this.sidebarPagesConfig();
      const sendPages = this.navPagesPendingUpload || !this.navStartPendingUpload;
      try {
        const patch: Record<string, Object> = buildNavigationPutPayload({
          pages: sendPages ? pages : undefined,
          start: this.navStartPendingUpload ? this.startPageKey : (this.startPageKey || undefined)
        });
        const pushed = await repo.call('/api/v1/navigation', 'PUT', patch);
        if (!this.owns(generation, scope)) return;
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.applyNavigationConfig(pushed, true);
        return;
      } catch (error) {
        if (!this.owns(generation, scope)) return;
        if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
          this.navPendingUpload = false;
          this.navPagesPendingUpload = false;
          this.navStartPendingUpload = false;
          this.navigationSyncStatus = 'localOnly';
          return;
        }
        if (error instanceof HttpFailure && error.status === 403) {
          this.navPendingUpload = false;
          this.navPagesPendingUpload = false;
          this.navStartPendingUpload = false;
          this.navigationSyncStatus = 'readOnly';
        }
      }
    }
    const seqAtStart = this.navEditSequence;
    try {
      const result = await repo.call('/api/v1/navigation');
      if (!this.owns(generation, scope) || this.navEditSequence !== seqAtStart || this.navPendingUpload) return;
      this.applyNavigationConfig(result, true);
    } catch (error) {
      if (!this.owns(generation, scope)) return;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.navigationSyncStatus = 'localOnly';
      } else if (error instanceof HttpFailure && error.status === 403) {
        this.navigationSyncStatus = 'readOnly';
      }
      /* Older hubs omit /api/v1/navigation; leave existing page visibility untouched. */
    }
  }
  async refreshTodayTokens(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.todayTokensRefreshing || !this.connected) return;
    const tokenEpoch = ++this.todayTokensEpoch;
    this.todayTokensRefreshing = true;
    try {
      let total = 0;
      try {
        const rawDays = await repo.call('/api/v1/usage/days?days=2');
        if (!this.owns(generation, scope) || this.repository !== repo) return;
        total = todayTokensFromUsageDays(rawDays, Date.now());
      } catch (_) {
        total = 0;
      }
      if (total <= 0) {
        try {
          const rawMetrics = await repo.call('/api/v1/metrics');
          if (!this.owns(generation, scope) || this.repository !== repo) return;
          total = todayTokensFromMetrics(rawMetrics);
        } catch (_) {}
      }
      if (!this.owns(generation, scope) || this.repository !== repo) return;
      if (total !== this.todayTokens) {
        this.todayTokens = total;
        if (this.context && !this.detached && this.ready) {
          scheduleWidgetSnapshotSync(this.context, this);
        }
      }
    } finally {
      if (tokenEpoch === this.todayTokensEpoch) {
        this.todayTokensRefreshing = false;
      }
    }
  }
  async refreshAgentsDisplay(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.agentsDisplaySaving || this.hideAgentIntroducedUnreadSaving) return;
    const rev = this.agentsDisplayRevision;
    try {
      const result = await repo.call('/api/v1/agents/display-settings');
      if (!this.owns(generation, scope) || rev !== this.agentsDisplayRevision || this.agentsDisplaySaving || this.hideAgentIntroducedUnreadSaving) return;
      const keepSupported = typeof result['keep_seen_unread'] === 'boolean';
      const keepEnabled = keepSupported ? result['keep_seen_unread'] === true : false;
      this.keepSeenUnreadSupported = keepSupported;
      this.keepSeenUnread = keepEnabled;
      if (typeof result['use_herdr_tab_name'] === 'boolean') {
        const enabled = result['use_herdr_tab_name'] === true;
        this.agentsDisplaySupported = true;
        this.useHerdrTabName = enabled;
        this.syncViewsAgentsDisplay(this.profile.id, true, enabled, keepSupported, keepEnabled);
      } else {
        this.agentsDisplaySupported = false;
        this.useHerdrTabName = false;
        this.syncViewsAgentsDisplay(this.profile.id, false, false, keepSupported, keepEnabled);
      }
      const parsedDisplay = parseAgentsDisplaySettings(result);
      this.showBotmuxSupported = parsedDisplay.showBotmuxSupported;
      this.showBotmux = parsedDisplay.showBotmux;
      this.botmuxOwnerUnionId = parsedDisplay.botmuxOwnerUnionId;
      this.syncViewsShowBotmux(this.profile.id, this.showBotmuxSupported, this.showBotmux, this.botmuxOwnerUnionId);
      const hasHide = typeof result['hide_agent_introduced_unread'] === 'boolean';
      this.applyHideAgentIntroduced(this.profile.id, hasHide, hasHide && result['hide_agent_introduced_unread'] === true);
      if (this.showBotmuxSupported) this.publishDirectory();
      this.persistAgentsDisplayCache(this.profile.id);
    } catch (error) {
      if (error instanceof HttpFailure && [404, 501].includes(error.status) && this.owns(generation, scope) && rev === this.agentsDisplayRevision) {
        this.agentsDisplaySupported = false;
        this.useHerdrTabName = false;
        this.keepSeenUnreadSupported = false;
        this.keepSeenUnread = false;
        this.showBotmuxSupported = false;
        this.showBotmux = true;
        this.botmuxOwnerUnionId = undefined;
        this.syncViewsAgentsDisplay(this.profile.id, false, false, false, false);
        this.syncViewsShowBotmux(this.profile.id, false, true, undefined);
        this.applyHideAgentIntroduced(this.profile.id, false, false);
        this.publishDirectory();
      }
    }
  }
  async setUseHerdrTabName(enabled: boolean): Promise<boolean> {
    if (this.demo || !this.connected || !this.repository || this.agentsDisplaySaving) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const previous = this.useHerdrTabName;
    const rev = ++this.agentsDisplayRevision;
    this.agentsDisplaySaving = true;
    this.useHerdrTabName = enabled;
    this.syncViewsAgentsDisplay(profileId, true, enabled, this.keepSeenUnreadSupported, this.keepSeenUnread);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['use_herdr_tab_name'], [enabled]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const acknowledged = typeof result['use_herdr_tab_name'] === 'boolean' ? result['use_herdr_tab_name'] === true : enabled;
      this.agentsDisplaySupported = true;
      this.useHerdrTabName = acknowledged;
      this.syncViewsAgentsDisplay(profileId, true, acknowledged, this.keepSeenUnreadSupported, this.keepSeenUnread);
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.useHerdrTabName = previous;
        this.syncViewsAgentsDisplay(profileId, true, previous, this.keepSeenUnreadSupported, this.keepSeenUnread);
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.agentsDisplayRevision) this.agentsDisplaySaving = false;
    }
  }
  async setKeepSeenUnread(enabled: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || !this.keepSeenUnreadSupported || this.agentsDisplaySaving) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const previous = this.keepSeenUnread;
    const rev = ++this.agentsDisplayRevision;
    this.agentsDisplaySaving = true;
    this.keepSeenUnread = enabled;
    this.syncViewsAgentsDisplay(profileId, this.agentsDisplaySupported, this.useHerdrTabName, true, enabled);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['keep_seen_unread'], [enabled]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const acknowledged = typeof result['keep_seen_unread'] === 'boolean' ? result['keep_seen_unread'] === true : enabled;
      this.keepSeenUnreadSupported = true;
      this.keepSeenUnread = acknowledged;
      this.syncViewsAgentsDisplay(profileId, this.agentsDisplaySupported, this.useHerdrTabName, true, acknowledged);
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.keepSeenUnread = previous;
        this.syncViewsAgentsDisplay(profileId, this.agentsDisplaySupported, this.useHerdrTabName, true, previous);
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.agentsDisplayRevision) this.agentsDisplaySaving = false;
    }
  }
  async setHideAgentIntroducedUnread(enabled: boolean): Promise<boolean> {
    if (this.demo || !this.connected || !this.repository || this.hideAgentIntroducedUnreadSaving) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id, rev = ++this.agentsDisplayRevision;
    this.hideAgentIntroducedUnreadSaving = true;
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['hide_agent_introduced_unread'], [enabled]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const ack = typeof result['hide_agent_introduced_unread'] === 'boolean' ? result['hide_agent_introduced_unread'] === true : enabled;
      this.applyHideAgentIntroduced(profileId, true, ack);
      this.publishDirectory();
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) this.failure(error as Error);
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.agentsDisplayRevision) this.hideAgentIntroducedUnreadSaving = false;
    }
  }
  private landAssistantSnapshot(assistant: Record<string, Object>, immediate: boolean, applySettings: boolean = true): void {
    if (applySettings) {
      this.acceptSidebarConfig(assistant);
      this.acceptAssistantSettings(assistant, false, true);
      this.acceptConversationOrder(assistant, true);
    }
    this.mainId = Wire.text(assistant, 'main');
    this.mainMachineId = Wire.text(assistant, 'main_machine_id', Wire.text(assistant, 'machine_id'));
    const conversations = Wire.rows(assistant, 'conversations').map((data: Record<string, Object>) => {
      const row = ResourceRow.from(data, 'conversation'); row.manager = this.profile.manager;
      if (!row.machine) row.machine = Wire.text(assistant, 'machine_id');
      if (!row.session) row.session = row.id;
      return row;
    });
    if (immediate && conversations.length === 0 && this.conversations.length > 0) return;
    this.conversations = ResourceRow.reconcile(this.conversations, conversations);
  }
  private async hydrateSessionListAfterHello(generation: number, scope: string): Promise<void> {
    if (!this.owns(generation, scope)) return;
    const paged = this.features.includes('sessions_list');
    if (!paged) {
      await this.refresh();
      return;
    }
    const key = JSON.stringify([generation, scope]);
    if (this.initialSessionsListHydrated && this.initialHydratedKey === key) return;
    if (this.helloHydrationPromise && this.helloHydrationKey === key) {
      return this.helloHydrationPromise;
    }
    const task = (async (): Promise<void> => {
      if (this.refreshTask && this.refreshOwner === key && !this.refreshStartedWithSessionsList) {
        await this.refreshTask.catch(() => {});
      }
      if (!this.owns(generation, scope)) return;
      await this.refresh();
      if (this.owns(generation, scope)) {
        this.initialSessionsListHydrated = true;
        this.initialHydratedKey = key;
      }
    })();
    this.helloHydrationKey = key;
    this.helloHydrationPromise = task;
    try {
      await task;
    } finally {
      if (this.helloHydrationPromise === task) this.helloHydrationPromise = undefined;
    }
  }
  private async loadBotmuxDisplayMode(): Promise<void> {
    const rev = this.botmuxDisplayModeRevision;
    try {
      const saved = await this.local.get(BOTMUX_DISPLAY_MODE_KEY);
      if (rev === this.botmuxDisplayModeRevision && saved) {
        this.botmuxDisplayMode = normalizeBotmuxDisplayMode(saved);
      }
    } catch (_) {}
  }
  async setBotmuxDisplayMode(mode: BotmuxDisplayMode): Promise<void> {
    const next = normalizeBotmuxDisplayMode(mode);
    this.botmuxDisplayModeRevision++;
    this.botmuxDisplayMode = next;
    this.syncViewsBotmuxDisplayMode(this.profile.id, next);
    await this.local.put(BOTMUX_DISPLAY_MODE_KEY, next).catch(() => {});
  }
  async setShowBotmux(enabled: boolean): Promise<boolean> {
    if (this.demo || !this.connected || !this.repository || this.agentsDisplaySaving) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const previous = this.showBotmux;
    const rev = ++this.agentsDisplayRevision;
    this.agentsDisplaySaving = true;
    this.showBotmux = enabled;
    this.syncViewsShowBotmux(profileId, this.showBotmuxSupported, enabled, this.botmuxOwnerUnionId);
    this.publishDirectory();
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['show_botmux'], [enabled]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const parsed = parseAgentsDisplaySettings(result);
      this.showBotmuxSupported = parsed.showBotmuxSupported || true;
      this.showBotmux = parsed.showBotmuxSupported ? parsed.showBotmux : enabled;
      if (parsed.botmuxOwnerUnionId !== undefined) this.botmuxOwnerUnionId = parsed.botmuxOwnerUnionId;
      this.syncViewsShowBotmux(profileId, this.showBotmuxSupported, this.showBotmux, this.botmuxOwnerUnionId);
      this.publishDirectory();
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.showBotmux = previous;
        this.syncViewsShowBotmux(profileId, this.showBotmuxSupported, previous, this.botmuxOwnerUnionId);
        this.publishDirectory();
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.agentsDisplayRevision) this.agentsDisplaySaving = false;
    }
  }
  showsTurnChanges(): boolean {
    const row = this.sessionRow();
    const data: Record<string, Object> = row.kind ? row.data() : Wire.parse('{}');
    return canShowTurnChangesCard(
      this.turnChangesShown,
      this.demo,
      this.selected.kind,
      Wire.bool(data, 'assistant'),
      Wire.text(data, 'source_kind'),
      this.selected.session || this.selected.id
    );
  }
  async refreshTurnChangesSettings(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.demo || this.turnChangesSaving || !this.owns(generation, scope)) return;
    const rev = this.turnChangesRevision;
    try {
      const result = await repo.call(TURN_CHANGES_SETTINGS_PATH);
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision || this.turnChangesSaving) return;
      const parsed = parseTurnChangesSettings(result);
      if (!parsed) return;
      const prev = this.turnChangesShown;
      this.turnChangesShown = parsed.shown;
      this.turnChangesConfigured = parsed.configured;
      this.turnChangesCanWrite = parsed.canWrite;
      this.turnChangesUnsupported = false;
      if (this.turnChangesPendingWrite === undefined) this.turnChangesError = '';
      if (prev !== this.turnChangesShown) this.publishMessages();
      this.syncViewsTurnChanges(this.profile.id);
      await this.persistAgentsDisplayCache(this.profile.id);
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision || this.turnChangesSaving) return;
      if (error instanceof HttpFailure && isTurnChangesUnsupportedStatus(error.status)) {
        const prev = this.turnChangesShown;
        this.turnChangesShown = null;
        this.turnChangesConfigured = false;
        this.turnChangesCanWrite = false;
        this.turnChangesUnsupported = true;
        this.turnChangesPendingWrite = undefined;
        this.turnChangesError = '';
        if (prev !== null) this.publishMessages();
        this.syncViewsTurnChanges(this.profile.id);
        await this.persistAgentsDisplayCache(this.profile.id);
      }
    }
  }
  async setTurnChangesShown(enabled: boolean): Promise<boolean> {
    if (this.demo || this.turnChangesSaving || this.turnChangesUnsupported || !this.turnChangesCanWrite) return false;
    if (!this.connected || !this.repository) {
      this.turnChangesPendingWrite = enabled;
      this.turnChangesError = 'offline';
      this.syncViewsTurnChanges(this.profile.id);
      return false;
    }
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const rev = ++this.turnChangesRevision;
    const previous = this.turnChangesShown;
    this.turnChangesSaving = true;
    this.turnChangesError = '';
    this.turnChangesPendingWrite = enabled;
    try {
      const result = await repo.call(TURN_CHANGES_SETTINGS_PATH, 'PUT', buildTurnChangesSettingsPayload(enabled));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision) return false;
      const parsed = parseTurnChangesSettings(result);
      const nextShown = parsed ? parsed.shown : enabled;
      this.turnChangesShown = nextShown;
      this.turnChangesConfigured = parsed ? parsed.configured : true;
      this.turnChangesCanWrite = parsed ? parsed.canWrite : true;
      this.turnChangesUnsupported = false;
      this.turnChangesPendingWrite = undefined;
      this.turnChangesError = '';
      if (previous !== nextShown) this.publishMessages();
      this.syncViewsTurnChanges(profileId);
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision) return false;
      if (error instanceof HttpFailure && isTurnChangesUnsupportedStatus(error.status)) {
        this.turnChangesShown = null;
        this.turnChangesConfigured = false;
        this.turnChangesCanWrite = false;
        this.turnChangesUnsupported = true;
        this.turnChangesPendingWrite = undefined;
        this.turnChangesError = '';
        if (previous !== null) this.publishMessages();
        this.syncViewsTurnChanges(profileId);
        await this.persistAgentsDisplayCache(profileId);
        return false;
      }
      this.turnChangesShown = previous;
      this.turnChangesError = error instanceof HttpFailure
        ? (error.status === 401 || error.status === 403 ? 'permission_denied' : (error.code || 'failed'))
        : 'failed';
      this.syncViewsTurnChanges(profileId);
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.turnChangesRevision) this.turnChangesSaving = false;
    }
  }
  async retryTurnChanges(): Promise<boolean> {
    if (this.turnChangesPendingWrite !== undefined) return this.setTurnChangesShown(this.turnChangesPendingWrite);
    if (!this.repository) return false;
    this.turnChangesError = '';
    await this.refreshTurnChangesSettings(this.repository, this.generation, this.scope());
    return !this.turnChangesError;
  }
  conversationOrderScope(): string {
    return (this.profile.id || '') + '|' + (this.profile.manager || '');
  }
  private syncDisplayedConversationOrder(): void {
    this.conversationOrder = this.conversationArrange.shown(this.conversationOrderScope(), this.savedConversationOrder);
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
    const main = this.mainId, mainMachine = this.mainMachineId, group = this.profile.id, manager = this.profile.manager;
    const open = this.conversations.filter((row: ResourceRow): boolean => {
      const id = row.session || row.id;
      const data = row.data();
      return id.length > 0 && (!row.group || row.group === group) && (!row.manager || row.manager === manager) &&
        !(id === main && (!mainMachine || row.machine === mainMachine)) && !Wire.bool(data, 'archived') &&
        Wire.text(data, 'origin').trim() !== 'aside';
    });
    const timestamp = (row: ResourceRow): number => {
      const data = row.data();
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
    return sortByConversationOrder(byActivity, this.conversationOrder, (row: ResourceRow): string => row.session || row.id)
      .map((row: ResourceRow): string => row.session || row.id);
  }
  async moveConversation(shown: readonly string[], fromIndex: number, toIndex: number): Promise<boolean> {
    const move = moveConversationIndices(shown, fromIndex, toIndex);
    if (!move) return false;
    const order = afterConversationMove(this.arrangedConversationIds(), this.conversationOrder, move.from, move.to);
    return this.saveConversationOrder(order);
  }
  async stepConversation(id: string, step: -1 | 1, shown: readonly string[]): Promise<boolean> {
    const order = afterConversationStep(this.arrangedConversationIds(), shown, this.conversationOrder, id, step);
    if (!order) return false;
    return this.saveConversationOrder(order);
  }
  async resetConversationOrder(): Promise<string[] | undefined> {
    const before = this.conversationOrder.slice();
    if (before.length === 0) return undefined;
    const ok = await this.saveConversationOrder([]);
    return ok ? before : undefined;
  }
  async saveConversationOrder(order: readonly string[]): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, orderScope = this.conversationOrderScope();
    const manager = this.profile.manager || this.rosterDefaultId || '';
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    this.assistantSettingsReadRev++;
    try {
      const saveTask = this.conversationArrange.save(
        order,
        orderScope,
        async (nextOrder: string[]): Promise<Record<string, Object> | undefined> => {
          const result = await repo.call(path, 'PUT', { 'conversation_order': nextOrder }, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
          if (!this.owns(generation, scope) || this.repository !== repo) throw new Error('stale_owner');
          return result;
        },
        (saved: string[]): void => {
          if (this.owns(generation, scope) && this.conversationOrderScope() === orderScope) {
            this.savedConversationOrder = saved;
            this.assistantSettingsReadRev++;
            this.syncDisplayedConversationOrder();
          }
        }
      );
      this.syncDisplayedConversationOrder();
      const res = await saveTask;
      if (res.outcome === 'superseded') return true;
      if (res.outcome === 'saved' && this.owns(generation, scope) && this.conversationOrderScope() === orderScope) {
        this.syncDisplayedConversationOrder();
      }
      return res.outcome === 'saved';
    } catch (error) {
      if (this.owns(generation, scope) && this.conversationOrderScope() === orderScope) {
        this.syncDisplayedConversationOrder();
        this.refreshAssistantSettings().catch(() => {});
        const msg = (error as Error).message || '';
        this.error = msg === CONVERSATION_ORDER_UNSUPPORTED ? CONVERSATION_ORDER_UNSUPPORTED : 'failed';
      }
      return false;
    }
  }
  syncIntegrationsProjectionCapability(): void {
    if (this.demo) {
      this.integrationsProjectionCapable = true;
      return;
    }
    const rows: Record<string, Object>[] = this.managers.map((m: ResourceRow) => {
      const data = m.data();
      if (!Wire.text(data, 'id')) data['id'] = m.id;
      return data;
    });
    const activeManager = this.profile.manager || this.rosterDefaultId;
    this.integrationsProjectionCapable = supportsIntegrationsProjectionFromRoster(rows, activeManager);
  }
  useIntegrationsV2(): boolean {
    return shouldUseIntegrationsV2(this.integrationsProjectionCapable, this.integrationsV2Supported, this.integrationsV2);
  }
  clearIntegrationsV2Conflict(): void { this.integrationsV2Conflict = false; }
  async setIntegrationsV2(value: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.integrationsV2Saving) return false;
    if (!this.integrationsV2Supported) return false;
    const expected = this.integrationsV2;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildIntegrationsV2TogglePayload(value, expected);
    this.integrationsV2Saving = true;
    this.integrationsV2Error = '';
    this.integrationsV2Conflict = false;
    this.integrationsV2 = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['integrations_v2'] !== value) {
        this.integrationsV2 = expected;
        this.integrationsV2Error = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.integrationsV2 = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.integrationsV2Conflict = true;
        this.integrationsV2Error = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.integrationsV2Error = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.integrationsV2Saving = false;
    }
  }
  clearTimelineHighlightsConflict(): void { this.timelineHighlightsConflict = false; }
  async setTimelineHighlights(value: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.timelineHighlightsSaving) return false;
    if (!this.timelineHighlightsSupported) return false;
    const expected = this.timelineHighlights;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildTimelineHighlightsTogglePayload(value, expected);
    this.timelineHighlightsSaving = true;
    this.timelineHighlightsError = '';
    this.timelineHighlightsConflict = false;
    this.timelineHighlights = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['timeline_highlights'] !== value) {
        this.timelineHighlights = expected;
        this.timelineHighlightsError = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.timelineHighlights = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.timelineHighlightsConflict = true;
        this.timelineHighlightsError = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.timelineHighlightsError = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.timelineHighlightsSaving = false;
    }
  }
  clearIntelligentUIV1Conflict(): void { this.intelligentUIV1Conflict = false; }
  async setIntelligentUIV1(value: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.intelligentUIV1Saving) return false;
    if (!this.intelligentUIV1Supported) return false;
    const expected = this.intelligentUIV1;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildIntelligentUIV1TogglePayload(value, expected);
    this.intelligentUIV1Saving = true;
    this.intelligentUIV1Error = '';
    this.intelligentUIV1Conflict = false;
    this.intelligentUIV1 = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['intelligent_ui_v1'] !== value) {
        this.intelligentUIV1 = expected;
        this.intelligentUIV1Error = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.intelligentUIV1 = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.intelligentUIV1Conflict = true;
        this.intelligentUIV1Error = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.intelligentUIV1Error = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.intelligentUIV1Saving = false;
    }
  }
  clearVisualAnswersDensityConflict(): void { this.visualAnswersDensityConflict = false; }
  async setVisualAnswersDensity(value: VisualAnswersDensity): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.visualAnswersDensitySaving) return false;
    if (!this.visualAnswersDensitySupported) return false;
    const expected = this.visualAnswersDensity;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildVisualAnswersDensityPayload(value, expected);
    this.visualAnswersDensitySaving = true;
    this.visualAnswersDensityError = '';
    this.visualAnswersDensityConflict = false;
    this.visualAnswersDensity = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['visual_answers_density'] !== value) {
        this.visualAnswersDensity = expected;
        this.visualAnswersDensityError = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.visualAnswersDensity = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.visualAnswersDensityConflict = true;
        this.visualAnswersDensityError = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.visualAnswersDensityError = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.visualAnswersDensitySaving = false;
    }
  }
  acceptAssistantSettings(assistant: Record<string, Object>, confirmedEdit: boolean = false, fullSnapshot: boolean = false): void {
    this.acceptConversationOrder(assistant, fullSnapshot);
    const supported = typeof assistant['todos_v2'] === 'boolean';
    const nextTodosV2 = supported ? assistant['todos_v2'] === true : true;
    const intSupported = typeof assistant['integrations_v2'] === 'boolean';
    const nextIntegrationsV2 = intSupported ? assistant['integrations_v2'] === true : true;
    const tlSupported = typeof assistant['timeline_highlights'] === 'boolean';
    const nextTimelineHighlights = tlSupported ? assistant['timeline_highlights'] === true : false;
    const kernelSupported = isTasksKernelSupported(assistant);
    const nextTasksKernel = resolveTasksKernelEnabled(assistant, false);
    const nextPrefs = resolveClientTodosV2Prefs(assistant, this.todosV2Prefs);
    const nextSeen = parseAssistantLabsSeen(assistant);
    if (fullSnapshot || Wire.has(assistant, 'todos_v2') || supported) {
      this.todosV2Supported = supported;
      this.todosV2 = nextTodosV2;
    } else if (!this.todosV2Supported) {
      this.todosV2 = true;
    }
    if (fullSnapshot || Wire.has(assistant, 'integrations_v2') || intSupported) {
      this.integrationsV2Supported = intSupported;
      this.integrationsV2 = nextIntegrationsV2;
    } else if (!this.integrationsV2Supported) {
      this.integrationsV2 = true;
    }
    if (fullSnapshot || Wire.has(assistant, 'timeline_highlights') || tlSupported) {
      this.timelineHighlightsSupported = tlSupported;
      this.timelineHighlights = nextTimelineHighlights;
    } else if (!this.timelineHighlightsSupported) {
      this.timelineHighlights = false;
    }
    if (fullSnapshot || Wire.has(assistant, 'tasks_kernel') || kernelSupported) {
      this.tasksKernelSupported = kernelSupported;
      this.tasksKernel = nextTasksKernel;
    } else if (!this.tasksKernelSupported) {
      this.tasksKernel = false;
    }
    const uiV1Supported = isIntelligentUIV1Supported(assistant);
    const nextUiV1 = resolveIntelligentUIV1Enabled(assistant, false);
    if (fullSnapshot || Wire.has(assistant, 'intelligent_ui_v1') || uiV1Supported) {
      this.intelligentUIV1Supported = uiV1Supported;
      this.intelligentUIV1 = nextUiV1;
    } else if (!this.intelligentUIV1Supported) {
      this.intelligentUIV1 = false;
    }
    const densitySupported = isVisualAnswersDensitySupported(assistant);
    const nextDensity = resolveVisualAnswersDensity(assistant, 'auto');
    if (fullSnapshot || Wire.has(assistant, 'visual_answers_density') || densitySupported) {
      this.visualAnswersDensitySupported = densitySupported;
      this.visualAnswersDensity = nextDensity;
    } else if (!this.visualAnswersDensitySupported) {
      this.visualAnswersDensity = 'auto';
    }
    this.todosV2Prefs = nextPrefs;
    if (nextSeen !== null) this.labsSeen = nextSeen;
    const parent = this.directoryParent;
    if (confirmedEdit && parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      parent.todosV2Supported = this.todosV2Supported;
      parent.todosV2 = this.todosV2;
      parent.todosV2Prefs = this.todosV2Prefs;
      parent.integrationsV2Supported = this.integrationsV2Supported;
      parent.integrationsV2 = this.integrationsV2;
      parent.timelineHighlightsSupported = this.timelineHighlightsSupported;
      parent.timelineHighlights = this.timelineHighlights;
      parent.tasksKernelSupported = this.tasksKernelSupported;
      parent.tasksKernel = this.tasksKernel;
      parent.intelligentUIV1Supported = this.intelligentUIV1Supported;
      parent.intelligentUIV1 = this.intelligentUIV1;
      parent.visualAnswersDensitySupported = this.visualAnswersDensitySupported;
      parent.visualAnswersDensity = this.visualAnswersDensity;
      if (this.labsSeen !== null) parent.labsSeen = this.labsSeen;
      parent.assistantSettingsRevision++;
    }
  }
  async refreshAssistantSettings(): Promise<Record<string, Object>> {
    if ((!this.connected && !this.demo) || !this.repository) return {};
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantSettingsReadRev;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const result = await repo.call(path, 'GET', {}, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
    if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantSettingsReadRev) return {};
    this.acceptAssistantSettings(result, false, true);
    this.assistantSettingsRevision++;
    if (!this.todosV2Conflict) this.todosV2Error = '';
    if (!this.integrationsV2Conflict) this.integrationsV2Error = '';
    if (!this.timelineHighlightsConflict) this.timelineHighlightsError = '';
    if (!this.tasksKernelConflict) this.tasksKernelError = '';
    return result;
  }
  clearTasksKernelConflict(): void { this.tasksKernelConflict = false; }
  async setTasksKernel(value: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.tasksKernelSaving) return false;
    if (!this.tasksKernelSupported) return false;
    const expected = this.tasksKernel;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildTasksKernelTogglePayload(value, expected);
    this.tasksKernelSaving = true;
    this.tasksKernelError = '';
    this.tasksKernelConflict = false;
    this.tasksKernel = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['tasks_kernel'] !== value) {
        this.tasksKernel = expected;
        this.tasksKernelError = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      this.todoRead.change++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.tasksKernel = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.tasksKernelConflict = true;
        this.tasksKernelError = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.tasksKernelError = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.tasksKernelSaving = false;
    }
  }
  clearTodosV2Conflict(): void { this.todosV2Conflict = false; }
  async setTodosV2(value: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.todosV2Saving) return false;
    if (!this.todosV2Supported) return false;
    const expected = this.todosV2;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager;
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload: Record<string, Object> = {};
    payload['todos_v2'] = value;
    payload['expected_todos_v2'] = expected;
    this.todosV2Saving = true;
    this.todosV2Error = '';
    this.todosV2Conflict = false;
    this.todosV2 = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['todos_v2'] !== value) {
        this.todosV2 = expected;
        this.todosV2Error = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      this.todoRead.change++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.todosV2 = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.todosV2Conflict = true;
        this.todosV2Error = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.todosV2Error = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.todosV2Saving = false;
    }
  }
  async saveTodosV2AttentionPrefs(patch: Record<string, Object>): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.todosV2Saving || !Object.keys(patch).length) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager;
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const previous = this.todosV2Prefs;
    this.todosV2Saving = true;
    this.todosV2Error = '';
    this.todosV2Prefs = resolveClientTodosV2Prefs(patch, previous);
    try {
      const result = await repo.call(path, 'PUT', patch, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      this.todoRead.change++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.todosV2Prefs = previous;
      this.todosV2Error = error instanceof Error ? error.message : 'failed';
      this.failure(error as Error);
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.todosV2Saving = false;
    }
  }
  async markLabsSeen(ids: readonly string[] = ['todos_v2']): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository) return false;
    const known = this.labsSeen || [];
    const missing = ids.filter((id: string) => !!id && !known.includes(id));
    if (!missing.length && this.labsSeen !== null) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager;
    const merged: string[] = known.slice();
    for (const id of ids) { if (id && !merged.includes(id)) merged.push(id); }
    this.labsSeen = merged;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload: Record<string, Object> = {};
    payload['labs_seen'] = merged;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      const confirmed = parseAssistantLabsSeen(result);
      if (confirmed !== null) this.labsSeen = confirmed;
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      return true;
    } catch (_) {
      return false;
    }
  }
  syncNextSuggestions(assistant: Record<string, Object>): void {
    const parsed = parseAssistantNextSuggestions(assistant);
    if (parsed !== null) {
      this.nextSuggestionsValue = parsed;
      this.nextSuggestionsLoaded = true;
      if (this.demo) this.refreshDemo();
    }
    const parent = this.directoryParent;
    if (parsed !== null && parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      parent.nextSuggestionsValue = parsed;
      parent.nextSuggestionsLoaded = true;
      if (parent.demo) parent.refreshDemo();
    }
  }
  async loadNextSuggestions(): Promise<void> {
    if ((!this.connected && !this.demo) || !this.repository || this.nextSuggestionsSaving) return;
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const rev = ++this.nextSuggestionsRevision;
    this.nextSuggestionsError = '';
    try {
      const result = await repo.call('/api/v1/assistant');
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.nextSuggestionsRevision) return;
      this.nextSuggestionsValue = parseAssistantNextSuggestions(result);
      this.nextSuggestionsLoaded = true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.nextSuggestionsRevision) {
        this.nextSuggestionsError = error instanceof Error ? error.message : 'failed';
      }
    }
  }
  async setNextSuggestions(enabled: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.nextSuggestionsValue === null || this.nextSuggestionsSaving) return false;
    const previous = this.nextSuggestionsValue;
    if (previous === enabled) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const rev = ++this.nextSuggestionsRevision;
    this.nextSuggestionsSaving = true;
    this.nextSuggestionsError = '';
    this.nextSuggestionsValue = enabled;
    try {
      const result = await repo.call('/api/v1/assistant', 'PUT', buildNextSuggestionsPayload(enabled));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.nextSuggestionsRevision) return false;
      const authoritative = resolveAuthoritativeNextSuggestions(result, enabled);
      this.nextSuggestionsValue = authoritative;
      this.nextSuggestionsLoaded = true;
      if (this.demo) this.refreshDemo();
      return authoritative === enabled;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.nextSuggestionsRevision) {
        this.nextSuggestionsValue = previous;
        this.nextSuggestionsError = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.nextSuggestionsRevision) this.nextSuggestionsSaving = false;
    }
  }
  private async refreshPhoneList(kind: string, repo: HubRepository, generation: number, scope: string, force: boolean): Promise<void> {
    const state = kind === 'todo' ? this.todoRead : this.inboxRead;
    const change = state.change, key = JSON.stringify([generation, scope, change]);
    if (key === state.pendingKey && state.pending) return state.pending;
    if (!force && key === state.snapshot) return;
    state.pendingKey = key;
    const read = kind === 'todo' ? repo.todos() : repo.inbox();
    state.pending = read.then((rows: ResourceRow[]) => {
      if (!this.owns(generation, scope) || state.change !== change) return;
      if (kind === 'todo') this.todos = rows;
      else this.inbox = rows;
      state.snapshot = key;
    }).finally(() => {
      if (state.pendingKey === key) { state.pending = undefined; state.pendingKey = ''; }
    });
    return state.pending;
  }
  phoneTodoBadge(): number {
    if (!this.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalTodosNeedsYouCount(auth.countsViews, hub, auth.features, auth.countsRosterEntries(), this.profile.manager);
    if (canonical !== undefined) return canonical;
    return this.todos.filter((row: ResourceRow): boolean =>
      (!row.manager || row.manager === this.profile.manager) && !row.isDone() && !Wire.bool(row.data(), 'quiet')).length;
  }
  async openMain(): Promise<ResourceRow> {
    const generation = this.generation, scope = this.scope(), repository = this.repository;
    await this.refresh();
    if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    let row = this.conversations.find((item: ResourceRow) => item.id === this.mainId && (!this.mainMachineId || item.machine === this.mainMachineId));
    if (!row) {
      row = await this.repo().newConversation(true, util.generateRandomUUID());
      if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
      await this.refresh();
    }
    if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    if (!row.title) row.title = tr('main_chat'); await this.select(row);
    if (!this.owns(generation, scope) || this.selected.key() !== row.key()) throw new Error('request_updated'); return row;
  }
  eligibleLaunchComputers(): AssistantLaunchComputer[] {
    const pool = this.machines.length > 0 ? this.machines : this.directoryMachines;
    const mapped: RawMachineRecordLike[] = pool.map((row: ResourceRow): RawMachineRecordLike => {
      const data = row.data();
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
    return eligibleAssistantLaunchComputers(mapped, this.profile.manager, this.mainMachineId);
  }
  async newConversation(machineId: string = ''): Promise<ResourceRow> {
    const generation = this.generation, scope = this.scope(), repository = this.repo();
    const row = await repository.newConversation(false, util.generateRandomUUID(), machineId);
    if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    if (!row.title) row.title = tr('new_chat'); row.group = this.profile.id; await this.refresh();
    if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    await this.select(row); if (!this.owns(generation, scope) || this.selected.key() !== row.key()) throw new Error('request_updated'); return row;
  }
  async fetchAssistantLeaders(): Promise<AssistantLeaderInfo[]> {
    if ((!this.connected && !this.demo) || !this.repository) return [];
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const raw = await repo.assistantLeaders();
    if (!this.owns(generation, scope) || this.repository !== repo) return [];
    return parseAssistantLeadersResponse(raw);
  }
  async switchConversationsBatch(options: ConversationSwitchesRequestOptions): Promise<ConversationSwitchReport | undefined> {
    if ((!this.connected && !this.demo) || !this.repository) return undefined;
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const body = buildConversationSwitchesPayload(options);
    const raw = await repo.switchConversationsBatch(body, util.generateRandomUUID());
    if (!this.owns(generation, scope) || this.repository !== repo) return undefined;
    const report = parseConversationSwitchReport(raw);
    if (!options.preview) {
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
    }
    return report;
  }
  async openNotification(target: Record<string, Object>): Promise<void> {
    const id = Wire.text(target, 'profile'), manager = Wire.text(target, 'manager'), machine = Wire.text(target, 'machine'), session = Wire.text(target, 'session');
    if ([id, manager, machine, session].some((value: string) => value.length > 256) || !id || !machine || !session) return;
    const isDemoTarget = this.demo && id === this.profile.id;
    const saved = isDemoTarget ? this.profile : this.profiles.find((item: HubProfile) => item.id === id);
    if (!saved) return;
    this.pendingNotification = Wire.payload(['profile', 'manager', 'machine', 'session'], [id, manager, machine, session]);
    this.notificationEpoch++;
    if (!this.foreground) return;
    if (!isDemoTarget && (this.profile.id !== id || this.profile.manager !== manager || !this.connected)) {
      const profile = new HubProfile(saved.id, saved.name, saved.baseUrl); profile.addresses = saved.addresses.slice(); profile.manualAddressOrder = saved.manualAddressOrder; profile.viaAddresses = (saved.viaAddresses || []).slice(); profile.hubId = saved.hubId; profile.pin = saved.pin; profile.manager = manager;
      await this.selectProfile(profile, this.profile.id === id && this.profile.manager === manager, true);
    }
    await this.flushNotification();
  }
  private makeResolvedSessionRow(entry: Record<string, Object>, fallbackArchived: boolean = false): ResourceRow {
    const data: Record<string, Object> = Wire.record(JSON.parse(JSON.stringify(entry)) as Object);
    if (fallbackArchived && !Wire.has(data, 'archived')) data['archived'] = true;
    const isAssistant = Wire.bool(data, 'assistant');
    const row = ResourceRow.from(data, isAssistant ? 'conversation' : 'session');
    row.group = this.profile.id;
    if (!row.manager) row.manager = this.profile.manager;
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
    const inMemory = this.conversations.concat(this.sessions).concat(this.archives.rows)
      .find((item: ResourceRow) => item.machine === machine && (item.session || item.id) === session);
    if (inMemory) return inMemory;
    if (!this.connected || !this.repository || this.demo) return undefined;

    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const includeArchived = this.features.includes(ARCHIVE_SEARCH_FEATURE);
    if (this.features.includes('sessions_lookup') || includeArchived) {
      try {
        const lookupPath = runtimeSessionExactLookupPath(machine, session, includeArchived);
        const page = await repo.call(lookupPath);
        if (!this.owns(generation, scope)) return undefined;
        if (Array.isArray(page['sessions']) && Array.isArray(page['remove']) &&
          (page['remove'] as Object[]).length === 0 && page['has_more'] === false &&
          typeof page['revision'] === 'string' && !!(page['revision'] as string)) {
          const rows = Wire.rows(page, 'sessions');
          if (rows.length === 1) {
            const first = rows[0];
            const firstMid = Wire.text(first, 'machine_id', Wire.text(first, 'machine'));
            const firstSid = Wire.text(first, 'session_id', Wire.text(first, 'id'));
            if (firstMid === machine && firstSid === session && typeof first['waiting'] !== 'boolean') {
              return this.makeResolvedSessionRow(first);
            }
          }
        }
      } catch (_) {}
    }

    if (!includeArchived || !this.owns(generation, scope)) return undefined;
    let infoMissing = false;
    try {
      const infoPath = '/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/info';
      const info = await repo.call(infoPath);
      if (!this.owns(generation, scope)) return undefined;
      if (Wire.bool(info, 'archived') || (Wire.text(info, 'session_id') === session && Wire.text(info, 'machine_id', machine) === machine)) {
        if (!Wire.text(info, 'machine_id')) info['machine_id'] = machine;
        if (!Wire.text(info, 'session_id')) info['session_id'] = session;
        return this.makeResolvedSessionRow(info);
      }
    } catch (error) {
      if (error instanceof HttpFailure && error.status === 404) infoMissing = true;
    }

    if (infoMissing && allowPrefix && isShortArchivedSessionPrefix(session) && this.owns(generation, scope)) {
      try {
        const res = await repo.call('/api/v1/sessions/archived?machine_id=' + segment(machine));
        if (!this.owns(generation, scope)) return undefined;
        const rows = Wire.rows(res, 'sessions').filter((entry: Record<string, Object>) =>
          !Wire.bool(entry, 'assistant') &&
          Wire.text(entry, 'machine_id') === machine &&
          Wire.text(entry, 'session_id', Wire.text(entry, 'id')).startsWith(session));
        if (rows.length === 1) {
          return this.makeResolvedSessionRow(rows[0], true);
        }
      } catch (_) {}
    }
    return undefined;
  }

  questionReadsFor(row: ResourceRow = this.selected): QuestionReadsSnapshot {
    const _rev = this.questionReadsRevision;
    const mid = row.machine;
    const sid = row.session || row.id;
    return this.questionReadsBook.snapshot(mid, sid);
  }

  async loadQuestionReads(row: ResourceRow = this.selected): Promise<void> {
    const mid = row.machine;
    const sid = row.session || row.id;
    if (!mid || !sid || !this.connected || !this.repository) return;
    const repo = this.repository, generation = this.generation, scope = this.scope();
    const transport = (path: string, method: string, body?: Record<string, Object>): Promise<Record<string, Object>> =>
      repo.call(path, method, body || {});
    await this.questionReadsBook.load(mid, sid, transport, Date.now());
    if (this.owns(generation, scope) && this.repository === repo) {
      this.questionReadsRevision++;
    }
  }

  async markQuestionAnswersRead(keys: readonly string[], row: ResourceRow = this.selected): Promise<void> {
    const mid = row.machine;
    const sid = row.session || row.id;
    if (!mid || !sid || !keys.length) return;
    const repo = this.repository, generation = this.generation, scope = this.scope();
    const transport = repo && this.connected
      ? (path: string, method: string, body?: Record<string, Object>): Promise<Record<string, Object>> =>
          repo.call(path, method, body || {})
      : undefined;
    const changed = await this.questionReadsBook.markRead(mid, sid, keys, transport, Date.now());
    if (changed && this.owns(generation, scope)) {
      this.questionReadsRevision++;
    }
  }

  private async flushNotification(): Promise<void> {
    const target = this.pendingNotification, epoch = this.notificationEpoch;
    if (!target || !this.foreground || !this.connected) return;
    const id = Wire.text(target, 'profile'), manager = Wire.text(target, 'manager'), machine = Wire.text(target, 'machine'), session = Wire.text(target, 'session');
    if (this.profile.id !== id || this.profile.manager !== manager || this.forgettingProfiles.has(id)) return;
    const generation = this.generation, scope = this.scope(); this.error = '';
    await this.refresh();
    if (epoch !== this.notificationEpoch || target !== this.pendingNotification || !this.owns(generation, scope) || !this.foreground || !this.connected || this.error) return;
    const row = await this.resolveSessionByIds(machine, session, true);
    if (epoch !== this.notificationEpoch || target !== this.pendingNotification || !this.owns(generation, scope) || !this.foreground || !this.connected) return;
    this.pendingNotification = undefined;
    if (row) this.notificationTarget = JSON.stringify(row); else this.error = 'request_updated';
  }
  private cachedRow(data: Record<string, Object>, kind: string): ResourceRow {
    const row = ResourceRow.from(data, kind); row.group = this.profile.id; row.raw = Wire.text(data, 'raw', '{}'); row.session = Wire.text(data, 'session', row.id); return row;
  }
  private cancelDraftTimer(): void { if (this.draftTimer !== -1) clearTimeout(this.draftTimer); this.draftTimer = -1; }
  sendFeedbackPhase(): string {
    if (!this.sendFeedbackRevision) return '';
    const current = this.sendAttempts.get(this.target());
    const phase = current?.visible(Date.now()) || '';
    // After its own echo, actual running work has its own status line.
    if (phase === 'processing' && current && current.echoSequence >= 0 && this.renderedMessages.some((m: ChatMessage) => m.role === 'work' && m.running)) return '';
    return phase;
  }
  isSendingMessage(id: string): boolean { return this.sendFeedbackPhase() === 'sending' && this.sendAttempts.get(this.target())?.id === id; }
  sendFeedbackWorkHeader(): boolean {
    return this.sendFeedbackPhase() === 'processing' && (this.sendAttempts.get(this.target())?.echoSequence ?? -1) >= 0;
  }
  sendFeedbackStartedAt(): number {
    if (!this.sendFeedbackRevision) return 0;
    const current = this.sendAttempts.get(this.target());
    return current ? (current.startedAt || current.acceptedAt || 0) : 0;
  }
  private feedbackChanged(): void {
    this.sendFeedbackRevision++;
    const current = this.sendAttempts.get(this.target()), now = Date.now();
    const deadline = this.isForegroundChat() && current?.visible(now) === 'processing' ? current.acceptedAt + ChatSendFeedback.acceptedWindow : 0;
    if (deadline === this.feedbackDeadline) return;
    if (this.feedbackTimer !== -1) clearTimeout(this.feedbackTimer);
    this.feedbackTimer = -1; this.feedbackDeadline = deadline;
    if (deadline) this.feedbackTimer = setTimeout(() => { this.feedbackTimer = -1; this.feedbackDeadline = 0; this.feedbackChanged(); }, Math.max(1, deadline-now));
  }
  private makeSendFeedback(row: ResourceRow, entry: ChatOutboxEntry): ChatSendFeedback {
    const current = this.sessionRow(row), data = current.data();
    return new ChatSendFeedback(entry.id, row.machine, row.session || row.id, entry.afterSequence, entry.at,
      Wire.text(data,'status',current.state), Wire.text(data,'failure_reason'), Wire.text(data,'state_since'));
  }
  private updateSendFeedbackSessions(rows: ResourceRow[]): void {
    if (!this.sendAttempts.size) return;
    const now = Date.now();
    for (const target of this.sendAttempts.keys()) {
      const attempt = this.sendAttempts.get(target); if (!attempt) continue;
      if (!attempt.visible(now) && now - Math.max(attempt.acceptedAt,attempt.startedAt) >= ChatSendFeedback.acceptedWindow) {
        this.sendAttempts.delete(target); continue;
      }
      const row = rows.find((r: ResourceRow) => r.machine === attempt.machine && (r.session || r.id) === attempt.session);
      if (row) {
        const data = row.data();
        const wasProcessing = attempt.visible(now) === 'processing';
        attempt.observeSession(Wire.text(data,'status',row.state), Wire.text(data,'failure_reason'), Wire.text(data,'state_since'));
        if (wasProcessing && !attempt.visible(now)) this.endSendFeedback(this.scope(),target,attempt);
      }
    }
    this.feedbackChanged();
  }
  private async endSendFeedback(scope: string, target: string, attempt: ChatSendFeedback): Promise<void> {
    attempt.finish(); this.feedbackChanged();
    try { await new ChatDraftStore(this.local).finishFeedback(scope,attempt.id); } catch (_) {
      if (this.scope() === scope && this.target() === target) this.error = 'cache_unavailable';
    }
  }
  private pendingSeenTimers: Map<string, number> = new Map();
  private clearPendingSeen(key?: string): void {
    if (key !== undefined) {
      const timer = this.pendingSeenTimers.get(key);
      if (timer !== undefined) { clearTimeout(timer); this.pendingSeenTimers.delete(key); }
      return;
    }
    this.pendingSeenTimers.forEach((timer: number) => clearTimeout(timer));
    this.pendingSeenTimers.clear();
  }
  private sessionNeedsSeen(row: ResourceRow): boolean {
    if (row.kind !== 'session') return false;
    if (row.state === 'unread') return true;
    const data = row.data();
    if (row.state === 'idle' && Wire.bool(Wire.object(data, 'work'), 'just_finished')) return true;
    const view = Wire.object(data, 'view');
    const reason = Wire.object(view, 'reason');
    const kind = Wire.text(reason, 'kind');
    if (kind === 'unseen' || kind === 'just_finished') return true;
    return kind === 'asks' && Wire.bool(reason, 'unseen');
  }
  private cloneSeenRow(item: ResourceRow): ResourceRow {
    const next = NavigationContext.rowFrom(JSON.stringify(item));
    const data = next.data();
    data['state'] = 'idle';
    const work = Wire.object(data, 'work');
    if (Wire.bool(work, 'just_finished')) { work['just_finished'] = false; data['work'] = work; }
    const view = Wire.object(data, 'view');
    if (Wire.text(view, 'phase') === 'done') {
      const reason = Wire.object(view, 'reason');
      const kind = Wire.text(reason, 'kind');
      if (kind === 'unseen' || kind === 'just_finished') {
        data['view'] = Wire.payload(['phase', 'reason', 'rank'], ['idle', Wire.payload(['kind'], ['seen']), 40]);
      } else if (kind === 'asks' && Wire.bool(reason, 'unseen')) {
        reason['unseen'] = false;
        view['reason'] = reason;
        data['view'] = view;
      }
    }
    next.raw = JSON.stringify(data);
    next.state = 'idle';
    return next;
  }
  private applyOptimisticSeen(row: ResourceRow): void {
    const machine = row.machine || Wire.text(row.data(), 'machine_id');
    const session = row.session || Wire.text(row.data(), 'session_id') || row.id;
    const matches = (item: ResourceRow): boolean => item.kind === 'session' &&
      (item.machine || Wire.text(item.data(), 'machine_id')) === machine &&
      (item.session || Wire.text(item.data(), 'session_id') || item.id) === session;
    let changed = false;
    this.sessions = this.sessions.map((item: ResourceRow): ResourceRow => {
      if (!matches(item)) return item;
      changed = true;
      return this.cloneSeenRow(item);
    });
    if (matches(this.selected)) { this.selected = this.cloneSeenRow(this.selected); }
    if (changed) this.publishDirectory();
  }
  /** Marks a session seen when opened: optimistic local update, WS `seen` frame first, HTTP `/seen` fallback (#12583). */
  markSessionSeenOnOpen(row: ResourceRow): void {
    if (!this.sessionNeedsSeen(row)) return;
    const data = row.data();
    const machine = row.machine || Wire.text(data, 'machine_id');
    const session = row.session || Wire.text(data, 'session_id') || row.id;
    if (!machine || !session) return;
    const generation = this.generation, scope = this.scope(), repo = this.repository, demo = this.demo, demoRepo = this.demoRepository;
    this.applyOptimisticSeen(row);
    const seenKey = scope + ':' + machine + '/' + session;
    this.clearPendingSeen(seenKey);
    const path = '/api/v1/sessions/' + encodeURIComponent(machine) + '/' + encodeURIComponent(session) + '/seen';
    const sendHttp = (): void => {
      if (!this.owns(generation, scope)) return;
      if (demo && demoRepo) {
        demoRepo.call(path, 'POST', Wire.payload([], [])).catch(() => {});
        return;
      }
      if (!this.connected || !repo) return;
      repo.call(path, 'POST', Wire.payload([], [])).catch(() => {});
    };
    let wsSent = false;
    if (!demo && this.connected && repo) {
      try {
        wsSent = repo.transport.send(JSON.stringify(
          Wire.payload(['type', 'machine_id', 'session_id'], ['seen', machine, session])
        ));
      } catch (_) { wsSent = false; }
    }
    if (!wsSent) {
      sendHttp();
      return;
    }
    const timer = setTimeout(() => {
      this.pendingSeenTimers.delete(seenKey);
      const current = this.sessions.find((item: ResourceRow) =>
        (item.machine || Wire.text(item.data(), 'machine_id')) === machine &&
        (item.session || Wire.text(item.data(), 'session_id') || item.id) === session);
      if (current && !this.sessionNeedsSeen(current) && this.connected && this.owns(generation, scope)) {
        // Optimistic update already cleared local state; confirm over HTTP once if hub hasn't pushed a seen_at yet.
        if (!Wire.text(current.data(), 'seen_at')) sendHttp();
      } else {
        sendHttp();
      }
    }, 4000) as number;
    this.pendingSeenTimers.set(seenKey, timer);
  }
  async select(row: ResourceRow, openConversation: boolean = true, admit?: () => boolean, onChatSelected?: () => void): Promise<void> {
    if (admit && !admit()) return;
    if (row.group && row.group !== this.profile.id || row.manager && row.manager !== this.profile.manager) throw new Error('request_updated');
    const generation = this.generation, scope = this.scope(), selection = ++this.selectionGeneration;
    this.cancelDraftTimer(); await this.persistDraft();
    if (!this.owns(generation, scope) || selection !== this.selectionGeneration || (admit && !admit())) return;
    this.chatVisible = false; this.chatHistoryLoading = false; this.chatVisibilityRevision++;
    this.closeTranscript(); this.releaseTerminal(); this.selected = row; this.messages = []; this.clearPendingDecisions(); this.error = '';
    this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.draftLoading = true;
    this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.operationState = '';
    this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false;
    this.feedbackChanged();
    // The old target is gone. A routed session can paint its own cached history while local delivery is restored.
    const opened = onChatSelected && openConversation && this.isChat() ? this.showConversation(row) : undefined;
    if (opened && onChatSelected) onChatSelected();
    let continuationApplied = false;
    try {
      const saved = await new ChatDraftStore(this.local).read(this.target());
      if (!this.owns(generation, scope) || selection !== this.selectionGeneration) return;
      this.draft = saved.text; this.sourceContext = saved.context; this.draftRevision = saved.revision;
      if (this.pendingContinuationDraft) {
        const pending = this.pendingContinuationDraft;
        const currentScope = this.demo ? 'demo' : this.profile.id;
        const rowSid = row.session || row.id;
        if (pending.profileScope === currentScope &&
          (!pending.machineId || pending.machineId === row.machine) &&
          (!pending.sessionId || pending.sessionId === rowSid)) {
          this.pendingContinuationDraft = undefined;
          if (!this.draft.trim() && pending.draft && utf8Bytes(pending.draft) <= 100000) {
            this.draft = pending.draft;
            this.draftRevision = util.generateRandomUUID();
            continuationApplied = true;
          }
        }
      }
      if (this.pendingComposeDraft && row.kind === 'conversation' && (!this.mainId || row.id === this.mainId)) {
        const pendingCompose = this.pendingComposeDraft;
        const currentScope = this.demo ? 'demo' : this.profile.id;
        if (pendingCompose.profileScope === currentScope) {
          this.pendingComposeDraft = undefined;
          if (pendingCompose.draft && utf8Bytes(pendingCompose.draft) <= 100000) {
            // Replace mode for explicit extension-compose handoff without overwriting from saved draft.
            this.draft = pendingCompose.draft;
            this.draftRevision = util.generateRandomUUID();
            continuationApplied = true;
          }
        }
      }
      if (this.pendingShareDraft) {
        const pendingShare = this.pendingShareDraft;
        const currentScope = this.demo ? 'demo' : this.profile.id;
        const rowSid = row.session || row.id;
        const matchesMain = !pendingShare.machineId && !pendingShare.sessionId &&
          row.kind === 'conversation' && (!this.mainId || row.id === this.mainId);
        const matchesSession = !!pendingShare.machineId && !!pendingShare.sessionId &&
          pendingShare.machineId === row.machine && pendingShare.sessionId === rowSid;
        if (pendingShare.profileScope === currentScope && (matchesMain || matchesSession)) {
          this.pendingShareDraft = undefined;
          if (pendingShare.draft && utf8Bytes(pendingShare.draft) <= 100000) {
            const existing = this.draft.trim();
            this.draft = !existing
              ? pendingShare.draft
              : existing.includes(pendingShare.draft)
                ? this.draft
                : this.draft.trimEnd() + '\n\n' + pendingShare.draft;
            this.draftRevision = util.generateRandomUUID();
            continuationApplied = true;
          }
        }
      }
      await this.restoreOutbox(generation, scope);
      await this.loadOfflineQueueForCurrentChat(generation, scope, this.target());
    } finally { if (this.owns(generation, scope) && selection === this.selectionGeneration) this.draftLoading = false; }
    if (!this.owns(generation, scope) || selection !== this.selectionGeneration) return;
    if (admit && !admit()) return;
    if (continuationApplied) {
      await this.persistDraft().catch(() => {});
    }
    if (opened) { await opened; return; }
    this.chatVisible = this.isChat() && openConversation;
    if (this.chatVisible && row.kind === 'session') this.markSessionSeenOnOpen(row);
    this.feedbackChanged();
    if (this.chatVisible) { void this.acknowledgeVisibleSession(row); await this.loadChat(row); }
    else if (this.isChat()) await this.restoreCachedTranscript(row);
    // Dedicated resource workspaces own their reads and endpoint-specific loading/error state.
  }
  updateDraft(text: string): void {
    if (this.draftLoading || text === this.draft) return;
    const maxBytes = 100000;
    // A UTF-16 code unit contributes at most three UTF-8 bytes. Only count exactly near the limit.
    if (text.length > maxBytes || (text.length * 3 > maxBytes && utf8Bytes(text) > maxBytes)) {
      this.error = 'chat_attachment_text_too_large';
      return;
    }
    this.draftRevision = util.generateRandomUUID();
    this.draft = text;
    if (this.draftTimer !== -1) clearTimeout(this.draftTimer);
    const generation = this.generation, scope = this.scope(), target = this.target();
    this.draftTimer = setTimeout(() => { this.draftTimer = -1; this.persistDraft().catch(() => { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }); }, 200);
  }
  async persistDraft(): Promise<void> {
    if (!this.profile.id || !this.selected.id || this.draftLoading) return;
    if (!this.draftRevision && (this.draft || this.sourceContext)) this.draftRevision = util.generateRandomUUID();
    const draft = new ChatDraft(); draft.text = this.draft; draft.context = this.sourceContext; draft.revision = this.draftRevision;
    await new ChatDraftStore(this.local).save(this.target(), draft);
  }
  async restoreLocalDelivery(): Promise<void> { await this.restoreOutbox(this.generation, this.scope()); }
  private async restoreOutbox(generation: number, scope: string): Promise<void> {
    const epoch = this.local.revision('outbox:' + scope), target = this.target(), repository = this.repository, entries = await new ChatDraftStore(this.local).list(scope);
    if (!this.owns(generation, scope) || target !== this.target() || !this.local.accepts('outbox:' + scope, epoch)) return;
    this.localMessages = entries;
    if (!this.sendAttempts.has(target)) {
      const now = Date.now(), last = entries.filter((entry: ChatOutboxEntry) => entry.target === target).pop();
      if (last && last.state === 'done' && last.acceptedAt > 0 && now < last.acceptedAt + ChatSendFeedback.acceptedWindow) {
        const attempt = this.makeSendFeedback(this.selected,last); attempt.accept(last.acceptedAt);
        this.sendAttempts.set(target,attempt); this.feedbackChanged();
      }
    }
    for (const entry of entries) if (this.local.accepts('outbox:' + scope, epoch) && entry.state === 'pending' && !entry.confirmedPending && !this.activeMessages.has(entry.id) && !this.unresolvedWrites.some((record: MutationRecord) => record.id === entry.id)) { entry.state = 'unknown'; await new ChatDraftStore(this.local).settle(scope, entry.id, 'unknown'); }
    for (const entry of entries) if (entry.target === target && entry.state === 'done') await this.completeLocalDelivery(entry, scope, repository);
    if (!this.owns(generation, scope) || target !== this.target() || !this.local.accepts('outbox:' + scope, epoch)) return;
    this.syncOutboxState(); this.reconcileMessageCopies();
  }
  private syncOutboxState(): void {
    const entries = this.localMessages.filter((entry: ChatOutboxEntry) => entry.target === this.target() && !this.echoedMessages.has(entry.id));
    const blocking = entries.find((entry: ChatOutboxEntry) => ['pending', 'unknown'].includes(entry.state));
    this.operationState = blocking?.state || (entries.length ? entries[entries.length - 1].state : '');
  }
  // Roster snapshots are replaced on refresh. Repeated composer reads usually resolve the
  // same session and computer, but a replacement or a moved row must be looked up again.
  private rosterSlots: WeakMap<ResourceRow[], number> = new WeakMap<ResourceRow[], number>();
  private currentRosterRow(rows: ResourceRow[], matches: (row: ResourceRow) => boolean): ResourceRow | undefined {
    const slot = this.rosterSlots.get(rows);
    if (slot !== undefined && rows[slot] && matches(rows[slot])) return rows[slot];
    const index = rows.findIndex(matches);
    if (index < 0) return undefined;
    this.rosterSlots.set(rows, index);
    return rows[index];
  }

  private sessionRow(row: ResourceRow = this.selected): ResourceRow {
    const machine = row.machine, session = row.session || row.id;
    return this.currentRosterRow(this.sessions, (item: ResourceRow): boolean =>
      item.machine === machine && (item.session || item.id) === session) || row;
  }

  private inputMachine(id: string): ResourceRow | undefined {
    return this.currentRosterRow(this.machines, (item: ResourceRow): boolean => item.id === id);
  }

  private lastMachineRaw: string | undefined;
  private lastMachineOnline: boolean = true;
  private inputMachineOnline(machine: ResourceRow): boolean {
    if (machine.raw !== this.lastMachineRaw) {
      this.lastMachineOnline = Wire.bool(machine.data(), 'online', true);
      this.lastMachineRaw = machine.raw;
    }
    return this.lastMachineOnline;
  }
  imageLimits(row: ResourceRow = this.selected): ImageLimits {
    // A conversation carries its agent under `launcher`; with only `agent` read, an assistant conversation running
    // codex fell back to claude's limits (review P1).
    const data = this.sessionRow(row).data();
    return ImageLimits.forAgent(this.publishedImageLimits, Wire.text(data, 'agent') || Wire.text(data, 'launcher'));
  }
  private heldMessages(row: ResourceRow = this.selected): HeldAgentMessage[] {
    if (row.kind !== 'session') return [];
    const data = this.sessionRow(row).data();
    if (Wire.bool(data, 'assistant')) return [];
    const seen = new Set<string>(), held: HeldAgentMessage[] = [];
    for (const raw of Wire.rows(data, 'undelivered')) {
      const message = HeldAgentMessage.from(raw);
      if (message && !seen.has(message.id)) { seen.add(message.id); held.push(message); }
    }
    return held;
  }
  private publishMessages(): void {
    const held = this.heldMessages().filter((item: HeldAgentMessage) => !this.echoedMessages.has(item.id));
    const heldIds = new Set(held.map((item: HeldAgentMessage) => item.id));
    const heldBubbles = held.map((item: HeldAgentMessage): ChatMessage => {
      const display = messageDisplay(item.text), content = parseMessageContent(display.text);
      const message = new ChatMessage('held:' + item.id, 'user', content.text);
      message.held = item; message.at = Date.parse(item.at) || 0; message.localImageCount = item.images; message.source = display.sources;
      message.ownerTarget = this.target(); message.filePaths = content.files; message.imagePaths = content.images;
      return message;
    });
    const messages = this.localMessages.filter((entry: ChatOutboxEntry) => entry.target === this.target() && !this.echoedMessages.has(entry.id) && !heldIds.has(entry.id)).map((entry: ChatOutboxEntry): ChatMessage => {
      const display = messageDisplay(entry.text), content = parseMessageContent(display.text), message = new ChatMessage('local:' + entry.id, 'user', content.text);
      message.at = entry.at; message.source = display.sources; message.imagePaths = content.images; message.filePaths = content.files;
      message.ownerTarget = entry.target; message.localImageCount = entry.imageCount; message.localOperation = entry.id; message.deliveryState = entry.state; message.failed = entry.state === 'failed'; return message;
    });
    const stream = this.transcript;
    const tailWork = this.renderedMessages[this.renderedMessages.length - 1]?.work;
    const phase = tailWork?.latestExchange && tailWork.running && !stream?.liveCompacting && !this.liveTranscriptText ? tailWork.phaseTitle || '' : '';
    const claudeCall = tailWork?.agent === 'claude' && tailWork.running && tailWork.unresolvedToolCount > 0;
    const proposed = claudeCall ? '' : stream?.liveSummary || (tailWork?.unresolvedToolCount ? '' : phase);
    const summary = /^(?:functions\.)?exec(?:_command)?$/i.test(proposed.trim()) ? '' : proposed;
    const retryCount = stream?.liveRetryCount || '';
    let pulse = retryCount ? tr('work_live_reconnecting') + ' ' + retryCount : summary;
    let hideEmptyWork = !!pulse || !!this.liveTranscriptText;
    if (!pulse && !this.liveTranscriptText && !stream?.liveTools?.length && (stream?.liveActive || stream?.liveThinking || stream?.liveCompacting)) {
      const row = this.sessionRow(), data = row.data();
      const waiting = !!this.decision || this.pendingDecisions.length > 0 || row.state === 'needs_you' || row.state === 'blocked' ||
        Wire.text(data, 'status') === 'blocked' || Wire.number(data, 'pending_interactions') > 0 || Wire.bool(data, 'background_working');
      const visibleCall = this.renderedMessages.some(message => message.work?.latestExchange === true &&
        message.work.running && message.work.unresolvedToolCount > 0);
      hideEmptyWork = true;
      if (!waiting && !visibleCall) {
        if (stream.liveCompacting) pulse = tr('work_live_compacting');
        else if (!stream.liveThinking && Wire.text(data, 'agent') !== 'codex' &&
          !(tailWork?.agent === 'claude' && tailWork.sectionTitle)) pulse = tr('work_live_active');
      }
    }
    const rawDisplay = this.renderedMessages.filter(message => !hideEmptyWork || !message.work || message.work.inspectionSteps.length > 0);
    const showTurnChanges = this.showsTurnChanges();
    const display = showTurnChanges
      ? rawDisplay
      : rawDisplay.map((item: ChatMessage): ChatMessage => item.turnChanges ? item.withoutTurnChanges() : item);
    if (this.liveTranscriptText) {
      const last = display[display.length - 1];
      const continues = last?.role === 'assistant' && !!last.text && !last.turnDuration && !last.processIds && this.liveTranscriptText.startsWith(last.text);
      const live = new ChatMessage(continues ? last.id : 'live-reply:' + this.target(), 'assistant', this.liveTranscriptText);
      live.ownerTarget = this.target(); live.narration = continues && last?.narration === true;
      if (continues) display[display.length - 1] = live; else display.push(live);
    }
    const visible = display.concat(heldBubbles, messages);
    const last = visible[visible.length - 1];
    const calls = stream?.liveTools;
    const latestCall = calls?.length ? calls[calls.length - 1].id : '';
    const phaseBetweenCalls = !latestCall && stream?.liveActive && last?.work?.running && !!summary;
    if ((summary || retryCount) && last?.work?.latestExchange && (phase || phaseBetweenCalls || (latestCall && last.work.inspectionSteps.some(step =>
      step.kind === 'tool' && !step.result && step.use.live_tool === true &&
      (step.use.tool_use_id || step.use.toolUseId) === latestCall)))) {
      // Decorate the visible copy only. The same group can stop being last when prose or a queued message arrives.
      const current = new ChatMessage(last.id, 'work');
      current.ownerTarget = last.ownerTarget; current.work = last.work; current.at = last.at;
      current.liveSummary = pulse; current.providerRetry = !!retryCount;
      visible[visible.length - 1] = current;
    } else if (pulse && (last?.role !== 'assistant' || last.text.trim() !== pulse)) {
      const activity = new ChatMessage('live-activity:' + this.target(), 'live_activity', pulse);
      activity.ownerTarget = this.target(); activity.providerRetry = !!retryCount; visible.push(activity);
    }
    this.messages = visible;
  }
  dictationLocaleForChat(): string {
    const language = this.language === 'default' ? i18n.System.getSystemLanguage() : this.language;
    return dictationLocale(dictationPreference.choice, dictationTexts(this.draft, this.revisionItems), dictationPreference.last, language);
  }
  rememberDictationLocale(locale: string): void { dictationPreference.remember(locale); }
  private publishTranscript(
    items: readonly TranscriptItem[],
    running: boolean,
    fromStart: boolean = !this.hasMoreMessages,
    stableItems: boolean = false,
    overrideHistory?: string,
    overrideTailBranches?: readonly TailBranchSummary[],
  ): void {
    const changed = !stableItems || items !== this.publishedSource, working = running || !!this.transcript?.liveActive;
    const history = overrideHistory !== undefined ? overrideHistory : (this.transcript?.historyKey || '');
    const branches = overrideTailBranches !== undefined ? overrideTailBranches : this.transcript?.tailBranches?.();
    const branchesChanged = overrideTailBranches !== undefined
      ? JSON.stringify(branches || []) !== JSON.stringify(this.tailBranches)
      : (branches !== this.publishedBranchSource && (!!branches?.length || this.tailBranches.length > 0));
    if (changed || this.revisionHistory !== history || branchesChanged) this.revisionItemsVersion++;
    this.revisionHistory = history;
    this.publishedBranchSource = branches;
    if (branchesChanged) this.tailBranches = branches ? branches.slice() : [];
    if (changed || this.planFromStart !== fromStart) this.planReplay = undefined;
    this.planFromStart = fromStart;
    if (changed) {
      this.publishedSource = stableItems ? items : undefined; this.revisionItems = items.slice();
      this.echoedMessages = new Set(items.filter((item: TranscriptItem) => item.role === 'user').map((item: TranscriptItem) => Wire.text(Wire.record(item as Object), 'client_msg_id')).filter((id: string) => !!id));
      if (items.length > 0 && this.selected.id && this.profile.id) {
        this.indexTranscriptArchive(this.selected, items);
      }
    }
    if (changed || this.publishedRunning !== working) {
      const liveSid = this.selected.session || this.selected.id;
      const historyLegs = this.selected.kind === 'session' ? Wire.rows(this.sessionRow().data(), 'engine_history') : [];
      const activeItems = historyLegs.length ? this.sliceLiveEngineStretch(items, historyLegs, liveSid) : items;
      const isMain = this.isMainActivityRow(this.selected);
      const projection = isMain ? splitBackgroundRounds(activeItems, running) : undefined;
      this.activityOwner = isMain ? this.target() : '';
      this.activityRounds = projection?.rounds || [];
      this.renderedMessages = this.projectMessages(projection?.timeline || activeItems, running);
      const feedback = this.sendAttempts.get(this.target());
      if (feedback) { feedback.observeItems(projection?.timeline || activeItems); this.feedbackChanged(); }
    }
    this.publishedRunning = working;
    this.reconcileMessageCopies();
  }
  private reconcileMessageCopies(): void {
    const heldIds = new Set(this.heldMessages().map((item: HeldAgentMessage) => item.id)), scope = this.scope(), generation = this.generation, target = this.target();
    const matched = this.localMessages.filter((entry: ChatOutboxEntry) => entry.target === target && (this.echoedMessages.has(entry.id) || heldIds.has(entry.id)));
    this.publishMessages();
    if (matched.length) {
      Promise.all(matched.map((entry: ChatOutboxEntry): Promise<void> => this.completeLocalDelivery(entry, scope))).then(async (): Promise<void> => {
        await new ChatDraftStore(this.local).discardEchoed(scope, matched.map((entry: ChatOutboxEntry) => entry.id));
        if (this.owns(generation, scope) && this.target() === target) { this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry) => !matched.some((done: ChatOutboxEntry) => done.id === entry.id)); this.syncOutboxState(); this.publishMessages(); }
      }).catch(() => { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; });
    }
  }
  canCheckLocalMessage(id: string): boolean {
    const entry = this.localMessages.find((value: ChatOutboxEntry) => value.id === id && value.target === this.target());
    return this.connected && !!entry && entry.state === 'unknown' && !this.activeMessages.has(id) && !this.unresolvedWrites.some((record: MutationRecord) => record.id === id);
  }
  canRestoreMessage(id: string): boolean {
    const entry = this.localMessages.find((value: ChatOutboxEntry) => value.id === id && value.target === this.target());
    return !!entry && entry.state === 'failed' && (this.draft !== entry.draft || this.sourceContext !== entry.context);
  }
  async restoreMessageDraft(id: string): Promise<void> {
    const entry = this.localMessages.find((value: ChatOutboxEntry) => value.id === id && value.target === this.target());
    if (!entry || entry.state !== 'failed') return;
    const generation = this.generation, scope = this.scope(), target = this.target();
    this.cancelDraftTimer(); this.draft = entry.draft; this.sourceContext = entry.context; this.draftRevision = util.generateRandomUUID();
    try { await this.persistDraft(); } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
  }
  private async completeLocalDelivery(entry: ChatOutboxEntry, scope: string, repository: HubRepository | undefined = this.repository): Promise<void> {
    const valid = (): boolean => !repository?.mutations?.scopeRetired && this.local.accepts('outbox:' + scope, entry.localEpoch);
    if (!valid()) return;
    if (entry.attachmentSnapshot) ChatAttachments.suppressStoredSnapshot(entry.attachmentSnapshot, entry.target);
    entry.state = 'done';
    if (this.target() === entry.target) {
      this.operationState = 'done';
      if (entry.revision && this.draftRevision === entry.revision) { this.cancelDraftTimer(); this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; }
      this.publishMessages();
    }
    const store = new ChatDraftStore(this.local);
    const journal = repository?.mutations?.blocked().find((record: MutationRecord) => record.id === entry.id);
    if (journal) await repository?.mutations?.finish(journal, 'done');
    await store.settle(scope, entry.id, 'done', entry.acceptedAt); await store.acknowledge(entry.target, entry.revision);
    if (entry.attachmentSnapshot) {
      if (!this.context) throw new Error('chat_attachment_storage_unavailable');
      await ChatAttachments.commitStoredSnapshot(this.context, entry.attachmentSnapshot, entry.target, valid);
      if (!valid()) return;
      await store.attachmentsCommitted(scope, entry.id); entry.attachmentSnapshot = '';
    }
  }
  private async restoreCachedTranscript(row: ResourceRow): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target(row), selection = this.selectionGeneration;
    try {
      const saved = await this.local.get('transcript:' + target);
      if (!saved || !this.owns(generation, scope) || selection !== this.selectionGeneration || target !== this.target() || this.transcript) return;
      const reducer = new TranscriptReducer(); reducer.restore(JSON.parse(saved) as TranscriptSnapshot);
      this.publishTranscript(reducer.items, false, reducer.hasMore === false); this.hasMoreMessages = false;
    } catch (_) { /* A missing or unreadable preview can be filled by the normal history read. */ }
  }
  private async cachedChat(row: ResourceRow): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target(row), visibility = this.chatVisibilityRevision;
    await this.restoreCachedTranscript(row);
    if (!this.owns(generation, scope) || visibility !== this.chatVisibilityRevision || target !== this.target()) return;
    this.clearPendingDecisions(); this.error = 'offline';
  }
  private seenPending = new Set<string>();

  private detailRefreshPending = new Set<string>();

  async refreshSessionDetail(row: ResourceRow = this.selected): Promise<boolean> {
    if (row.kind !== 'session' || !this.connected || !row.machine) return false;
    const sid = row.session || row.id;
    if (!sid || sid.includes('@')) return false;
    const target = this.target(row), repo = this.repo(), generation = this.generation, scope = this.scope();
    const key = JSON.stringify([generation, scope, target]);
    if (this.detailRefreshPending.has(key)) return false;
    this.detailRefreshPending.add(key);
    try {
      const path = '/api/v1/sessions/' + segment(row.machine) + '/' + segment(sid);
      const result = await repo.call(path, 'GET', {}, '', (): boolean => this.owns(generation, scope) && this.repository === repo);
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      const detail = Wire.object(result, 'session');
      if (!Object.keys(detail).length) return false;
      const applyDetail = (item: ResourceRow): ResourceRow => {
        if (this.target(item) !== target) return item;
        const copy = item.copy(item.group, Wire.text(detail, 'state', item.state));
        copy.title = Wire.text(detail, 'title', copy.title);
        copy.path = Wire.text(detail, 'cwd', copy.path);
        copy.raw = JSON.stringify(detail);
        return copy;
      };
      this.sessions = this.sessions.map(applyDetail);
      if (this.target() === target) this.selected = applyDetail(this.selected);
      this.publishDirectory();
      return true;
    } catch (_) {
      return false;
    } finally {
      this.detailRefreshPending.delete(key);
    }
  }

  private async acknowledgeVisibleSession(row: ResourceRow): Promise<void> {
    if (row.kind !== 'session' || (row.session || row.id).includes('@') || !this.chatVisible || !this.connected || this.target(row) !== this.target()) return;
    const session = this.sessionRow(row), raw = session.data();
    if (session.state !== 'unread' && !(session.state === 'idle' && Wire.bool(Wire.object(raw, 'work'), 'just_finished'))) return;
    const target = this.target(row), repo = this.repo(), generation = this.generation, scope = this.scope();
    const path = '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/seen';
    const key = JSON.stringify([generation, scope, target]);
    if (!row.machine || this.seenPending.has(key) || this.operationBlocked(path)) return;
    const owner = (): boolean => this.owns(generation, scope) && this.repository === repo;
    const visible = (): boolean => owner() && this.chatVisible && target === this.target();
    this.seenPending.add(key);
    try {
      // Opening the chat counts as reading even if the user goes back before the journal dispatches.
      const sameResult = (): boolean => owner() && this.sessionRow(row).raw === session.raw && this.sessionRow(row).state === session.state;
      await repo.call(path, 'POST', {}, '', sameResult);
      if (!owner()) return;
      const update = (item: ResourceRow): ResourceRow => {
        if (this.target(item) !== target || item.raw !== session.raw || item.state !== session.state) return item;
        const read = item.copy(item.group, 'idle'), data = read.data();
        data['state'] = 'idle'; data['unread'] = false;
        const work = Wire.object(data, 'work');
        if (Wire.has(work, 'just_finished')) { work['just_finished'] = false; data['work'] = work; }
        read.raw = JSON.stringify(data); return read;
      };
      this.sessions = this.sessions.map(update);
      if (this.target() === target) this.selected = update(this.selected);
      this.publishDirectory();
    } catch (error) { if (visible()) this.failure(error as Error); }
    finally { this.seenPending.delete(key); }
  }

  private sliceLiveEngineStretch(items: readonly TranscriptItem[], historyLegs: Record<string, Object>[], liveSid: string): readonly TranscriptItem[] {
    if (!historyLegs.some((leg: Record<string, Object>) => Wire.text(leg, 'session_id') === liveSid)) return items;
    const lastUntil = Wire.text(historyLegs[historyLegs.length - 1], 'until');
    const afterMs = Date.parse(lastUntil);
    const hasAfter = Number.isFinite(afterMs);
    let currentTs: number | undefined = items.map((i: TranscriptItem): number | undefined => {
      const parsed = typeof i['ts'] === 'string' ? Date.parse(i['ts'] as string) : NaN;
      return Number.isFinite(parsed) ? parsed : undefined;
    }).find((v: number | undefined) => v !== undefined);
    return items.filter((i: TranscriptItem) => {
      const parsed = typeof i['ts'] === 'string' ? Date.parse(i['ts'] as string) : NaN;
      if (Number.isFinite(parsed)) currentTs = parsed;
      return currentTs !== undefined && (!hasAfter || currentTs > afterMs);
    });
  }

  sessionFamily(row: ResourceRow): SessionRelations {
    const foldGroups = this.features.includes('sessions_side_fold') ? new Set<string>([this.profile.id, row.group].filter((v: string) => !!v)) : new Set<string>();
    return sessionRelations(Wire.bool(row.data(), 'archived') ? this.archives.rows : this.sessions, unavailableSessionSources([this]), undefined, foldGroups);
  }

  async loadChat(row: ResourceRow): Promise<void> {
    if (this.demo && this.demoRepository) {
      const meta = this.demoRepository.transcriptMeta(row);
      this.publishTranscript(
        this.demoRepository.historyItems(row) as Object as TranscriptItem[],
        this.turnWorking(),
        true,
        false,
        meta.history,
        meta.tailBranches as Object as TailBranchSummary[],
      );
      this.hasMoreMessages = false;
      this.transcriptHistoryReady = true;
      this.itemsAnchored = true;
      this.itemsPartial = false;
      this.itemsPageError = '';
      this.itemsPageErrorKind = '';
      this.itemsPageErrorDetail = '';
      this.itemsRetrying = false;
      this.itemsAutoRetryPending = false;
      void this.acknowledgeVisibleSession(row);
      void this.loadQuestionReads(row);
      await this.refreshDecisions();
      return;
    }
    const generation = this.generation, scope = this.scope(), target = this.target(row);
    if (!this.connected) { await this.cachedChat(row); return; }
    const visibility = this.chatVisibilityRevision;
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.chatVisibilityRevision === visibility;
    void this.loadQuestionReads(row);
    // A restored archive route may open before the history list has been visited.
    if (Wire.bool(row.data(), 'archived') && this.features.includes('agent_session_archives') && !this.archives.has(row.machine)) {
      void this.archives.read(path => this.repo().call(path), this.profile.id, this.profile.manager, row.machine, current)
        .catch((error: Error) => { if (current()) this.failure(error); });
    }
    if (!current()) return;
    const sequence = ++this.decisionRefreshSequence;
    const decisions = this.readInteractionSnapshot().then((interactions: Record<string,Object>[]) => {
      if (current()) this.replacePendingDecisions(interactions, row, target, generation, scope, sequence);
    }).catch((error: Error) => { if (current() && sequence === this.decisionRefreshSequence) this.failure(error); });
    if (!this.transcript || this.transcriptKey !== target) {
      this.closeTranscript(); this.transcriptKey = target;
      this.transcript = new TranscriptModel(row, this.repo(), this.local, target, (items: readonly TranscriptItem[], hasMore: boolean, historyReady: boolean) => {
        if (!this.owns(generation, scope) || this.target() !== target) return;
        this.hasMoreMessages = hasMore; this.transcriptHistoryReady = historyReady; this.publishTranscript(items, this.turnWorking(), !hasMore, true);
        if (historyReady) void this.acknowledgeVisibleSession(row);
      }, (error: Error) => {
        if (!this.owns(generation, scope) || this.target() !== target) return;
        const isAuthOrConnection = error instanceof HttpFailure && (
          error.status === 401 ||
          error.status === 403 ||
          error.code === 'cloudflare_access_required' ||
          error.code === 'cloudflare_access_rejected'
        );
        if (isAuthOrConnection || !this.itemsPageError) this.failure(error);
      },
      (text: string) => {
        if (!this.owns(generation, scope) || this.target() !== target) return;
        this.liveTranscriptText = text; this.publishMessages();
      }, () => {
        if (!this.owns(generation, scope) || this.target() !== target) return;
        this.renderedMessages = this.projectMessages(this.revisionItems, this.turnWorking());
        this.publishMessages();
      }, true, {
        onLoadState: (state: TranscriptLoadState): void => {
          if (this.owns(generation, scope) && this.target() === target) this.applyTranscriptLoadState(state);
        }
      });
      await this.transcript.open();
    } else await this.transcript.latest();
    if (current()) void this.acknowledgeVisibleSession(row);
    await decisions;
  }
  projectTranscriptItems(items: readonly TranscriptItem[], running: boolean = false, historical: boolean = false): ChatMessage[] {
    return this.projectMessages(items, running, historical);
  }
  private projectMessages(items: readonly TranscriptItem[], running: boolean, historical: boolean = false): ChatMessage[] {
    const target = this.target();
    const session = this.sessionRow().data();
    const cwd = Wire.text(session, 'cwd') || this.selected?.path || '';
    const delegated = Wire.text(session, 'source_kind') === 'subagent_transcript' || (this.selected?.session || this.selected?.id || '').includes('@');
    const agent = Wire.text(session, 'agent');
    const scope = JSON.stringify([target, this.revisionHistory, agent, cwd, delegated, this.language]);
    if (!historical && this.messageProjectionScope !== scope) {
      this.messageProjectionScope = scope;
      this.exchangeProjection = { exchanges: new Map() };
      this.projectedMessages = new WeakMap<TranscriptDisplayRow, ChatMessage>();
    }
    const mapped = historical ? undefined : this.projectedMessages;
    const messages = projectTranscriptRows(items, !historical && (running || !!this.transcript?.liveActive), historical ? undefined : this.transcript?.liveTools, agent,
      (action: string): string => tr('next_step_' + action),
      (): number => !historical && this.connected ? this.transcript?.turnStartedBefore(items[0]?.seq ?? 0) ?? 0 : 0,
      historical ? undefined : this.exchangeProjection).map((row, index, rows): ChatMessage => {
      // Image grouping mutates the anchor, and expanding clipped inputs can supply
      // attachments without a wire item change. Rebuild those rows even in old turns.
      let reusable = row.kind !== 'image';
      if (row.kind === 'input') {
        const before = rows[index - 1]?.kind, after = rows[index + 1]?.kind;
        reusable = !row.item.full_size && !row.item.question_replies_cut &&
          before !== 'image' && before !== 'input' && after !== 'image' && after !== 'input';
      }
      const cached = reusable ? mapped?.get(row) : undefined;
      if (cached) return cached;
      if (row.kind === 'work') {
        const summary = new ChatMessage(row.id, 'work');
        summary.historical = historical;
        summary.work = row.work; summary.turnChanges = turnChangesFromWork(row.work, cwd); summary.ownerTarget = target;
        summary.at = row.work.userMessages.length ? this.itemTime(row.work.userMessages[0]) : 0;
        summary.running = row.work.running; summary.toolCount = row.work.toolCount; summary.thoughtCount = row.work.thoughtCount;
        mapped?.set(row, summary);
        return summary;
      }
      const item = row.item;
      const message = new ChatMessage(row.id);
      const rawBm = item['botmux'];
      if (rawBm !== null && rawBm !== undefined && typeof rawBm === 'object' && !Array.isArray(rawBm)) {
        const bmRec = rawBm as Record<string, Object>;
        const bmKind = typeof bmRec['kind'] === 'string' ? (bmRec['kind'] as string).trim() : '';
        if (bmKind) {
          const bmMeta: BotmuxAttachmentMeta[] = [];
          const rawMeta = bmRec['attachment_meta'];
          if (Array.isArray(rawMeta)) {
            for (const entryObj of rawMeta as Object[]) {
              if (entryObj === null || entryObj === undefined || typeof entryObj !== 'object' || Array.isArray(entryObj)) continue;
              const metaRec = entryObj as Record<string, Object>;
              const mKind = typeof metaRec['kind'] === 'string' ? (metaRec['kind'] as string).trim() : '';
              if (!mKind) continue;
              const mName = typeof metaRec['name'] === 'string' ? (metaRec['name'] as string).trim() : '';
              const mMime = typeof metaRec['mime_type'] === 'string' ? (metaRec['mime_type'] as string).trim() : '';
              bmMeta.push({ kind: mKind, name: mName || undefined, mime_type: mMime || undefined });
            }
          }
          const bmMentions: string[] = Array.isArray(bmRec['mentions'])
            ? (bmRec['mentions'] as Object[]).filter((v: Object) => typeof v === 'string').map((v: Object) => (v as string).trim()).filter((v: string) => v.length > 0)
            : [];
          const bmCountRaw = typeof bmRec['attachments'] === 'number' && Number.isFinite(bmRec['attachments']) ? Math.max(0, Math.trunc(bmRec['attachments'] as number)) : 0;
          const bmSender = typeof bmRec['sender'] === 'string' ? (bmRec['sender'] as string).trim() : '';
          const bmSenderType = typeof bmRec['sender_type'] === 'string' ? (bmRec['sender_type'] as string).trim() : '';
          const bmSource = typeof bmRec['source'] === 'string' ? (bmRec['source'] as string).trim() : '';
          const decodedBm: BotmuxMessage = {
            kind: bmKind,
            text: typeof bmRec['text'] === 'string' ? bmRec['text'] as string : '',
            sender: bmSender || undefined,
            sender_type: bmSenderType || undefined,
            quoted: bmRec['quoted'] === true,
            topic_context: bmRec['topic_context'] === true,
            thread: bmRec['thread'] === true,
            attachments: bmCountRaw,
            attachment_meta: bmMeta,
            mentions: bmMentions,
            source: bmSource || undefined,
            final: bmRec['final'] === true,
            voice: bmRec['voice'] === true,
            truncated: bmRec['truncated'] === true
          };
          message.botmux = decodedBm;
        }
      }
      message.ownerTarget = target; message.itemId = item.id; message.at = this.itemTime(item);
      message.historical = historical;
      if (item.role === 'user') {
        message.branchGroup = parseBranchGroup(item['branch_group']);
        message.beforeCompact = item['before_compact'] === true;
        message.retiredSegment = item['retired_segment'] === true;
      }
      message.sourceFingerprint = typeof item['source_fingerprint'] === 'string' ? item['source_fingerprint'] as string : '';
      if (row.kind === 'next_step') {
        message.role = 'next_step'; message.nextStep = row.proposal;
      } else if (row.kind === 'image') {
        message.role = item.role === 'user' ? 'user' : 'assistant'; message.imageId = item.id;
        const itemMachine = transcriptItemSourceMachine(item);
        const itemVer = transcriptItemImageVersion(item);
        message.sourceMachine = itemMachine;
        message.imageVersion = itemVer;
        if (item.id && (itemMachine || itemVer)) {
          const meta: Record<string, string> = {};
          if (itemMachine) meta['sourceMachine'] = itemMachine;
          if (itemVer) meta['imageVersion'] = itemVer;
          message.imageMeta[item.id] = meta;
        }
      } else if (row.kind === 'event' || (row.kind === 'input' && isAgentInput(item))) {
        message.role = 'event'; message.event = item;
      } else if (row.kind === 'input') {
        message.taskBrief = delegated;
        message.userTextClipped = Number(item.full_size) > 0 || item.question_replies_cut === true;
        const display = messageDisplay(item.text || ''), content = parseMessageContent(display.text, message.userTextClipped, !delegated);
        message.role = 'user'; message.text = content.text; message.source = display.sources;
        if (display.engineSwitch) message.engineSwitch = display.engineSwitch;
        const expanded = !historical && message.userTextClipped ? this.expandedAttachments.get(item.id) : undefined;
        const same = expanded && expanded.history === (this.transcript?.historyKey || '') && expanded.seq === item.seq &&
          expanded.at === message.at && expanded.preview === item.text;
        if (same && expanded!.attachmentOnly) message.text = '';
        message.imagePaths = same ? expanded!.images : content.images;
        message.filePaths = same ? expanded!.files : content.files;
        message.queued = item.queued === true;
      } else {
        message.role = 'assistant'; message.text = item.text || ''; message.narration = row.kind === 'narration';
        message.textLang = typeof item.text_lang === 'string' ? item.text_lang.trim() : '';
        message.replyModel = typeof item['model'] === 'string' ? (item['model'] as string).trim() : '';
        message.replySeq = typeof item.seq === 'number' ? item.seq : 0;
        const milliseconds = transcriptRecord(row.duration?.turn_duration)?.duration_ms;
        message.turnDuration = recordedDuration(milliseconds);
        message.turnMilliseconds = typeof milliseconds === 'number' ? milliseconds : undefined;
        message.processIds = row.processIds;
        message.leadIds = row.leadIds;
        message.partialProcess = row.partialProcess === true;
        message.unread = item['unread'] === true;
        message.replyUsage = parseReplyTokenUsage(item['usage'] as Object);
      }
      if (reusable) mapped?.set(row, message);
      return message;
    });
    const combined: ChatMessage[] = [];
    messages.forEach((message: ChatMessage) => {
      const item = message.event;
      if (item?.kind === 'recap' && item.role === 'system' && item.id && item.text?.trim()) {
        const previous = combined[combined.length - 1];
        const recap = previous?.role === 'recap' ? previous : new ChatMessage('recap:' + item.id, 'recap');
        if (recap !== previous) { recap.historical = historical; recap.ownerTarget = target; recap.at = this.itemTime(item); recap.itemId = item.id; combined.push(recap); }
        recap.text = item.text; recap.recaps.push({id:item.id, at:this.itemTime(item), text:item.text});
      } else combined.push(message);
    });
    const last = combined[combined.length - 1];
    if (last?.role === 'recap') last.terminalRecap = true;
    return groupUserImages(combined);
  }
  private itemTime(item: TranscriptItem): number {
    const value = item['ts']; const parsed = typeof value === 'string' ? Date.parse(value) : 0;
    return Number.isFinite(parsed) ? parsed : 0;
  }
  private applyTranscriptLoadState(state: TranscriptLoadState): void {
    this.itemsAnchored = state.anchored;
    this.itemsPartial = state.partial;
    this.itemsPageError = state.pageError ? state.pageError.headlineKey : '';
    this.itemsPageErrorKind = state.pageError ? state.pageError.kind : '';
    this.itemsPageErrorDetail = state.pageError ? state.pageError.detail : '';
    this.itemsRetrying = state.retrying;
    this.itemsAutoRetryPending = state.autoRetryPending;
  }
  private resetTranscriptLoadState(): void {
    this.itemsAnchored = false;
    this.itemsPartial = false;
    this.itemsPageError = '';
    this.itemsPageErrorKind = '';
    this.itemsPageErrorDetail = '';
    this.itemsRetrying = false;
    this.itemsAutoRetryPending = false;
  }
  async retryTranscriptLoad(): Promise<void> {
    if (this.transcript && this.transcriptKey === this.target()) {
      await this.transcript.retryNow();
      return;
    }
    if (this.isChat() && this.chatVisible) {
      await this.loadChat(this.selected);
    }
  }
  pauseTranscriptAutoRetry(): void {
    this.transcript?.pauseAutoRetry();
  }
  private closeTranscript(): Promise<void> {
    this.expandedAttachments.clear();
    this.messageProjectionScope = '';
    this.exchangeProjection = undefined;
    this.projectedMessages = undefined;
    this.transcriptHistoryReady = false;
    this.resetTranscriptLoadState();
    const closing = this.transcript ? Promise.resolve(this.transcript.close()).catch(() => {}) : Promise.resolve();
    this.liveTranscriptText = '';
    this.transcript = undefined;
    this.transcriptKey = '';
    this.planReplay = undefined;
    this.publishedSource = undefined;
    this.publishedBranchSource = undefined;
    this.revisionHistory = '';
    this.tailBranches = [];
    this.revisionItems = [];
    this.revisionItemsVersion++;
    return closing;
  }
  showConversation(row: ResourceRow): Promise<void> {
    this.chatVisible = true; this.feedbackChanged(); this.chatHistoryLoading = true;
    void this.acknowledgeVisibleSession(row);
    const visibility = ++this.chatVisibilityRevision, generation = this.generation, scope = this.scope(), target = this.target(row);
    const current = (): boolean => this.chatVisibilityRevision === visibility && this.owns(generation, scope) && this.target() === target;
    return this.loadChat(row).catch((error: Error) => { if (current()) this.failure(error); })
      .finally(() => { if (current()) this.chatHistoryLoading = false; });
  }
  hideConversation(releaseTools: boolean = true): void { this.chatVisible = false; this.feedbackChanged(); this.chatHistoryLoading = false; this.chatVisibilityRevision++; this.closeTranscript(); this.clearPendingDecisions(); if (releaseTools) this.releaseTerminal(); this.persistDraft().catch(() => this.error = 'failed'); }
  decisionSourceMessage(toolUseId: string): string {
    return this.transcriptKey === this.target() ? this.transcript?.decisionSource(toolUseId) || '' : '';
  }
  holdHistoryRendering(): (() => void) | undefined {
    const stream = this.transcript;
    if (!stream) return undefined;
    const release = stream.holdHistoryRendering(), generation = this.generation, scope = this.scope();
    return (): void => {
      release();
      if (this.heldRefresh && !this.transcript?.readingHistory && this.owns(generation, scope)) {
        this.heldRefresh = false; this.queueRefresh(true);
      }
    };
  }
  get oldestTranscriptSeq(): number { return this.revisionItems[0]?.seq ?? 0; }
  prefetchOlder(): void {
    if (this.connected && this.hasMoreMessages) this.transcript?.prefetchOlder(this.oldestTranscriptSeq);
  }
  /** An earlier page that cannot be read is reported by the Load more row with its Retry, not as a page notice. */
  async loadOlder(): Promise<boolean> {
    try { if (!this.transcript) return false; await this.transcript.older(); return true; }
    catch (error) {
      if (error instanceof HttpFailure && (error.status === 401 || error.status === 403)) this.failure(error as Error);
      return false;
    }
  }
  async readFullUserText(message: ChatMessage): Promise<string> {
    const repo = this.repository, owner = this.transcript;
    const target = this.target(), row = this.selected;
    const history = owner?.historyKey || '';
    const partial = this.revisionItems.find(item => item.id === message.itemId);
    const admitted = (): boolean => !!repo && this.repository === repo && !!owner && owner === this.transcript && (owner.historyKey || '') === history &&
      message.role === 'user' && message.ownerTarget === target && this.target() === target && !!message.itemId &&
      this.revisionItems.some(item => item.id === message.itemId && item.role === 'user' && item.kind === 'text' && this.itemTime(item) === message.at && item.seq === partial?.seq && item.text === partial?.text);
    if (!repo || !admitted()) throw new Error('request_updated');
    const path = '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/items/' + segment(message.itemId) + '/full';
    const data = await repo.call(path, 'GET', {}, '', admitted);
    const item = data as Object as TranscriptItem;
    if (!admitted() || item.id !== message.itemId || item.role !== 'user' || item.kind !== 'text' || !item.text) throw new Error('request_updated');
    const content = parseMessageContent(messageDisplay(displayQuestionReply(item).text || '').text, false, !message.taskBrief);
    if (partial && (content.images.length || content.files.length)) {
      this.expandedAttachments.set(partial.id, { attachmentOnly:!content.text, history, seq:partial.seq, at:message.at, preview:displayQuestionReply(partial).text || '',
        images:content.images, files:content.files });
      this.renderedMessages = this.projectMessages(this.revisionItems, this.turnWorking());
      this.publishMessages();
    }
    return content.text;
  }
  async expandTurnProcess(reply: ChatMessage, isOpen: () => boolean): Promise<void> {
    const transcript = this.transcript, target = this.target();
    if (!transcript || reply.ownerTarget !== target) return;
    const valid = (): boolean => this.transcript === transcript && this.target() === target && this.connected && isOpen();
    let current: ChatMessage | undefined = reply;
    while (valid() && current?.partialProcess && this.hasMoreMessages) {
      const first = this.revisionItems[0]?.id;
      if (!await this.loadOlder() || !valid() || first === this.revisionItems[0]?.id) break;
      current = this.renderedMessages.find(m => m.itemId === reply.itemId && !!m.processIds);
    }
    if (!valid() || !current?.processIds) return;
    const ids = new Set(current.processIds);
    for (const m of this.renderedMessages) {
      if (!valid()) return;
      if (ids.has(m.id) && m.work?.inspectionSteps.some(step => step.kind === 'fold')) await this.expandWork(m);
    }
  }
  async expandWork(message: ChatMessage): Promise<void> {
    const transcript = this.transcript;
    if (!transcript || !message.work || message.ownerTarget !== this.target()) return;
    try {
      for (const step of message.work.inspectionSteps) {
        if (this.transcript !== transcript) return;
        if (step.kind === 'fold') await transcript.unfold(step.id);
      }
    } catch (error) { if (this.transcript === transcript) this.failure(error as Error); }
  }
  private decodeDecision(data: Record<string, Object>): Decision {
    const decision = decodeInteractionDecision(data);
    const nested = Wire.object(data, 'interaction');
    if (!decision.revision) decision.revision = Wire.text(data, 'revision', Wire.text(nested, 'revision'));
    decision.machine = Wire.text(data, 'machine_id', decision.machine);
    decision.session = Wire.text(data, 'session_id', decision.session);
    if (this.operationBlocked('/api/v1/interactions/' + segment(decision.id) + '/resolve')) decision.status = 'unknown';
    return decision;
  }
  sentForwards(message:ChatMessage):Record<string,Object>[] {
    if(message.ownerTarget!==this.target() || message.role!=='user' || !message.source)return [];
    const original=this.revisionItems.find((item:TranscriptItem)=>item.id===(message.itemId||message.id));
    return original?.text?forwardPrefix(original.text).entries.filter((r:Record<string,Object>)=>Wire.text(r,'kind')==='forward'):[];
  }
  sentOtherSourceTitle(message:ChatMessage):string {
    if (!this.sentForwards(message).length) return message.source;
    const item=this.revisionItems.find((v:TranscriptItem) => v.id===(message.itemId || message.id));
    return item?.text ? forwardPrefix(item.text).entries.filter((r:Record<string,Object>) => Wire.text(r,'kind')!=='forward')
      .map((r:Record<string,Object>) => Wire.text(r,'title')).filter((v:string)=>!!v).join(' · ') : message.source;
  }
  forwardedOrigin(ref:Record<string,Object>):ResourceRow|undefined {
    const link=forwardOrigin(ref);if(!link)return undefined;
    const dir=this.forwardDirectory();
    return dir.conversations.concat(dir.sessions).find(r=>(!r.group||r.group===this.profile.id) &&
      r.machine===link.machine && (r.session||r.id)===link.session && this.capabilities(r).canRead);
  }
  sentForwardGroups(message:ChatMessage):Record<string,Object>[][] {
    if(message.ownerTarget!==this.target() || message.role!=='user' || !message.source)return [];
    const original=this.revisionItems.find((item:TranscriptItem)=>item.id===(message.itemId||message.id));
    return original?.text?forwardGroups(forwardPrefix(original.text).entries):[];
  }
  forwardDraftGroups():Record<string,Object>[][] {return forwardGroups(this.draftContexts(this.sourceContext));}
  hasForwardContext():boolean { return this.sourceContext.includes('"forward"') && draftForwardRows(this.sourceContext).length>0; }
  forwardContexts():Record<string,Object>[] { return draftForwardRows(this.sourceContext); }
  hasSendableContext():boolean {
    if (!this.sourceContext) return false;
    try {
      return this.draftContexts(this.sourceContext).some((ref:Record<string,Object>) =>
        !!Wire.text(ref,'kind') && !!(Wire.text(ref,'text') || Wire.text(ref,'id') || Wire.text(ref,'msg') || Wire.text(ref,'item_id') || Wire.text(ref,'title')));
    } catch (_) { return false; }
  }
  prepareMessageText(text:string=this.draft,attachmentNoteKey:string=''):string {
    const hasContext=this.hasSendableContext();
    if (!text.trim() && attachmentNoteKey) text=tr(attachmentNoteKey);
    else if (!text.trim() && hasContext) {
      const forwards=this.forwardContexts().length;
      text=tr(forwards>1 ? 'chat_forward_several_note' : forwards===1 ? 'chat_forward_single_note' : 'chat_context_only_note');
    }
    return hasContext ? withSourceContext(text,this.sourceContext,this.features) : text;
  }
  /** Target lists use only the directory captured for the originating Hub. */
  forwardDirectory():ClientModel {
    const root=this.directoryParent;
    return root && root.profile.id===this.profile.id && root.profile.hubId===this.profile.hubId ? root : this;
  }
  canForwardTo(row:ResourceRow,ended:boolean=true,allowSelected:boolean=false):boolean {
    if (!this.connected || (row.group && row.group!==this.profile.id) || !['session','conversation'].includes(row.kind) ||
      !row.id || !row.machine || !this.profile.id) return false;
    const endpoints=this.forwardDirectory();
    const current=endpoints.conversations.concat(endpoints.sessions).find(r=>r.kind===row.kind && r.id===row.id &&
      r.machine===row.machine && (!r.group || r.group===this.profile.id) && (!r.manager || !row.manager || r.manager===row.manager));
    if(!current)return false;
    const d=current.data(), effective=this.capabilities(current), caps=Wire.object(d,'capabilities');
    if(Wire.bool(d,'deleted') || Wire.has(d,'capabilities') && !Wire.bool(caps,'send'))return false;
    if (!effective.canSend || Wire.bool(d,'archived') || Wire.bool(d,'health') || Wire.bool(d,'is_health') ||
        Wire.text(d,'space')==='health' || Wire.text(d,'purpose')==='health' || Wire.text(d,'kind')==='health') return false;
    if (!allowSelected && this.selected.machine===row.machine && (this.selected.session||this.selected.id)===(row.session||row.id)) return false;
    if (row.kind==='conversation' || Wire.bool(d,'assistant')) return true;
    const machine=endpoints.machines.find((m:ResourceRow)=>m.id===row.machine && (!m.group || m.group===this.profile.id));
    return !!machine && Wire.bool(machine.data(),'online') && (ended || current.state.toLowerCase()!=='offline');
  }
  async receiveForward(target:ResourceRow,refs:Record<string,Object>[],images:DraftForwardImage[],transfer:string,admit:()=>boolean,allowSelected:boolean=false):Promise<void> {
    const generation=this.connectionGeneration(),scope=this.scope();
    const key=JSON.stringify([scopeKey({groupId:this.profile.id,managerId:target.manager || this.profile.manager}),target.kind,target.machine,target.id]);
    const current=():boolean=>admit() && this.owns(generation,scope) && this.canForwardTo(target,true,allowSelected);
    if(!current()) throw new Error('request_updated');
    const root=this.directoryParent || this, viewers:ClientModel[]=[root,...Array.from(root.views.values())];
    const active=viewers.filter((v:ClientModel)=>v.selected.id && v.target()===key && !v.draftLoading && !v.retired);
    for(const v of active) if(v.draftTimer!==-1){v.cancelDraftTimer();await v.persistDraft();}
    const snapshots=new Map<ClientModel,string>();
    for(const v of active)snapshots.set(v,v.draftRevision);
    const store=new ChatDraftStore(this.local);
    let merged=await store.appendForwards(key,refs,images,transfer,current);
    if(!current())throw new Error('request_updated');
    for(const v of active) if(v.target()===key && !v.retired) {
      if(v.draftRevision!==snapshots.get(v)){
        v.cancelDraftTimer();await v.persistDraft();
        merged=await store.appendForwards(key,refs,images,transfer,current);
      }
      if(!current() || v.target()!==key || v.retired)continue;
      v.draft=merged.text;v.sourceContext=merged.context;v.draftRevision=merged.revision;
    }
  }
  async removeForward(item:string,url:string):Promise<void> {
    const before=this.sourceContext,key=this.target(),old=this.draftRevision;
    const refs=this.draftContexts(before);const index=refs.findIndex((v:Record<string,Object>)=>Wire.text(v,'kind')==='forward' && Wire.text(v,'msg')===item && Wire.text(v,'url')===url);
    if(index<0)return;refs.splice(index,1);this.sourceContext=refs.length?JSON.stringify(Wire.payload(['contexts'],[refs])):'';this.draftRevision=util.generateRandomUUID();
    const current=this.draftRevision;
    try { await this.persistDraft();await new ChatDraftStore(this.local).discardForwardMedia(key,before,this.sourceContext); }
    catch (_) { if(this.target()===key && this.draftRevision===current){this.sourceContext=before;this.draftRevision=old;this.error='cache_unavailable';} }
  }
  async send(admit?: () => boolean, choiceText?: string): Promise<boolean> {
    if (admit && !admit()) return false;
    const fromDraft = choiceText === undefined, text = choiceText ?? this.draft;
    if (utf8Bytes(text) > 100000) { this.error = 'chat_attachment_text_too_large'; return false; }
    if (this.draftLoading || this.decisionBlocksMessage() || !this.canSend() || (!text.trim() && !this.hasSendableContext()) || ['pending', 'unknown'].includes(this.operationState)) return false;
    const prepared = fromDraft ? this.prepareMessageText(text) : text;
    if (utf8Bytes(prepared) > 100000) { this.error = 'chat_attachment_request_too_large'; return false; }
    if (this.demo && this.demoRepository) {
      try {
        const cur = this.sessionRow(this.selected);
        const isAsst = this.selected.kind === 'conversation' || Wire.bool(cur.data(), 'assistant');
        const applySwitch = !isAsst && (!!Wire.text(Wire.object(cur.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(this.selected.data(), 'pending_switch'), 'launcher'));
        this.demoRepository.sendLocal(this.selected, prepared, applySwitch);
        if (fromDraft) { this.sourceContext = ''; this.updateDraft(''); }
        await this.refresh();
        await this.loadChat(this.selected); return true;
      } catch (error) { this.failure(error as Error); return false; }
    }
    return this.dispatchMessage(this.repo(), this.selected, prepared, [], this.generation, this.scope(), this.target(),
      fromDraft ? text : undefined, fromDraft ? this.sourceContext : '', '', admit);
  }
  async sendPrepared(prepared: PreparedAttachmentSend, draft: string, context: string, admit?: () => boolean): Promise<boolean> {
    if (admit && !admit() || !prepared.repository || this.draftLoading || !this.canSend() || ['pending', 'unknown'].includes(this.operationState) ||
      !this.owns(prepared.generation, prepared.scope) || this.target() !== prepared.modelTarget || this.repository !== prepared.repository ||
      this.target(prepared.row) !== prepared.modelTarget || (!prepared.text.trim() && !prepared.images.length)) return false;
    if (this.draft !== draft || this.sourceContext !== context) { this.error = 'chat_attachment_selection_changed'; return false; }
    return this.dispatchMessage(prepared.repository, prepared.row, prepared.text, prepared.images, prepared.generation, prepared.scope, prepared.modelTarget, draft, context, JSON.stringify(prepared.snapshot), admit);
  }
  private lastDispatchUnknown: boolean = false;
  private async dispatchMessage(repo: HubRepository, row: ResourceRow, text: string, images: Object[], generation: number, scope: string, target: string, draft: string | undefined, context: string, attachmentSnapshot: string = '', admit?: () => boolean, presetId: string = ''): Promise<boolean> {
    this.lastDispatchUnknown = false;
    if ((row.session || row.id).includes('@') || Wire.bool(this.sessionRow(row).data(), 'is_subagent')) {
      this.error = 'relation_transcript_notice';
      return false;
    }
    const store = new ChatDraftStore(this.local), entry = new ChatOutboxEntry();
    const hub = this.profile.id, pairing = this.pairingRevision();
    const paired = (): boolean => (ClientModel.pairingEpochs.get(hub) || 0) === pairing && this.local.accepts('outbox:' + scope, entry.localEpoch);
    entry.id = presetId || util.generateRandomUUID(); entry.target = target; entry.text = text; entry.context = context;
    entry.draft = draft ?? text; entry.imageCount = images.length; entry.attachmentSnapshot = attachmentSnapshot;
    entry.at = Date.now(); entry.localEpoch = this.local.revision('outbox:' + scope);
    if (draft !== undefined) {
      if (!this.draftRevision) this.draftRevision = util.generateRandomUUID();
      entry.revision = this.draftRevision; this.cancelDraftTimer();
    }
    const draftCurrent = (): boolean => draft === undefined || this.draftRevision === entry.revision;
    entry.afterSequence = this.revisionItems.length ? this.revisionItems[this.revisionItems.length-1].seq : 0;
    const feedback = this.makeSendFeedback(row,entry);
    this.sendAttempts.set(target,feedback); this.feedbackChanged();
    this.activeMessages.add(entry.id); this.operationState = 'pending'; this.error = ''; let dispatched = false, staged = false;
    try {
      if (draft !== undefined) {
        const captured = new ChatDraft(); captured.text = draft; captured.context = context; captured.revision = entry.revision;
        await store.save(target, captured);
      }
      if (admit && !admit() || !this.owns(generation, scope) || this.target() !== target || this.repository !== repo) { feedback.finish(); this.feedbackChanged(); this.activeMessages.delete(entry.id); if (this.owns(generation, scope) && this.target() === target) { this.operationState = 'failed'; this.error = 'request_updated'; } return false; }
      if (context.includes('"forward"') && draftForwardRows(context).length) {
        const current=():boolean=>this.owns(generation,scope) && this.target()===target && this.repository===repo && this.draftRevision===entry.revision && (!admit || admit());
        const extras=await store.forwardedImages(target,context,4-images.length,current);
        images=images.concat(extras);entry.imageCount=images.length;
        if (utf8Bytes(JSON.stringify(Wire.payload(['text','images'],[text,images])))>=4*1024*1024) throw new Error('chat_attachment_request_too_large');
      }
      await store.stage(scope, entry); staged = true;
      if (admit && !admit() || !this.owns(generation, scope) || this.target() !== target || this.repository !== repo || !draftCurrent() || this.decisionBlocksMessage() || !this.canSend()) { feedback.finish(); this.feedbackChanged(); await store.settle(scope, entry.id, 'failed'); this.activeMessages.delete(entry.id); entry.state = 'failed'; if (this.owns(generation, scope) && this.target() === target) { this.operationState = 'failed'; this.error = 'request_updated'; this.publishMessages(); } return false; }
      this.localMessages = this.localMessages.filter((old: ChatOutboxEntry) => old.id !== entry.id).concat([entry]); this.publishMessages();
      dispatched = true;
      const currentRow = this.sessionRow(row);
      const isAssistant = row.kind === 'conversation' || Wire.bool(currentRow.data(), 'assistant');
      const applySwitch = !isAssistant && (!!Wire.text(Wire.object(currentRow.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(row.data(), 'pending_switch'), 'launcher'));
      const reply = await repo.send(row, text, entry.id, '', images, (): boolean => (!admit || admit()) && this.owns(generation, scope) && this.target() === target && this.repository === repo && draftCurrent() && !this.decisionBlocksMessage() && this.canSend(), this.imageLimits(row).requestBytes, '', '', '', applySwitch);
      if (reply && Wire.text(reply,'delivered') === 'later') feedback.finish();
      else if (paired()) {
        const now = Date.now(); feedback.accept(now);
        if (feedback.visible(now) === 'processing') entry.acceptedAt = now;
      }
      this.feedbackChanged();
      if (reply && row.kind === 'session' && Wire.text(reply, 'delivered') === 'later') {
        const raw = Wire.object(reply, 'undelivered'), held = HeldAgentMessage.from(raw);
        if (held?.id === entry.id) {
          if (!paired()) { this.activeMessages.delete(entry.id); return true; }
          this.heldOwner().heldChanged(scope);
          if (entry.state !== 'done' && this.owns(generation, scope) && this.repository === repo) {
            const source = this.sessionRow(row), data = source.data(), list = Wire.rows(data, 'undelivered');
            if (!list.some((item: Record<string, Object>) => Wire.text(item, 'id') === entry.id)) {
              data['undelivered'] = list.concat([raw]); source.raw = JSON.stringify(data);
            }
            // The other device may already have canceled this operation while its initial reply was in flight.
            this.queueRefresh();
          }
          this.activeMessages.delete(entry.id);
          // The manager now owns this operation. A later cancellation must not resurrect a local "sent" bubble.
          let cached = true;
          try { await store.cacheHeldMessage(scope, target, row, entry.id, raw, paired); }
          catch (_) { cached = false; if (this.owns(generation, scope)) this.error = 'cache_unavailable'; }
          try {
            await this.completeLocalDelivery(entry, scope, repo);
            if (cached) await store.discardEchoed(scope, [entry.id]);
            if (this.owns(generation, scope) && this.target() === target) {
              this.localMessages = this.localMessages.filter((item: ChatOutboxEntry) => item.id !== entry.id);
              this.syncOutboxState(); this.publishMessages();
            }
          } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
          return true;
        }
      }
    } catch (error) {
      feedback.finish(); this.feedbackChanged();
      if (entry.state === 'done') {
        this.activeMessages.delete(entry.id);
        try { await this.completeLocalDelivery(entry, scope, repo); } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
        return true;
      }
      const preDispatchPendingAction = error instanceof HttpFailure && error.code === 'pending_action';
      const pending = !preDispatchPendingAction && error instanceof HttpFailure && error.resultPending;
      const unknown = !preDispatchPendingAction && (error instanceof HttpFailure ? error.resultUnknown : dispatched);
      this.lastDispatchUnknown = pending || unknown;
      this.activeMessages.delete(entry.id); entry.state = pending ? 'pending' : unknown ? 'unknown' : 'failed'; entry.confirmedPending = pending;
      if (staged) { try { await store.settle(scope, entry.id, entry.state); } catch (_) {} }
      if (this.owns(generation, scope) && this.target() === target) {
        this.operationState = entry.state; this.failure(error as Error); if (unknown) this.error = pending ? 'pending' : 'result_unknown'; this.publishMessages();
      }
      return false;
    }
    this.activeMessages.delete(entry.id);
    // The acknowledgement belongs to the captured draft even if its destination is no longer on screen.
    try { await this.completeLocalDelivery(entry, scope, repo); } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
    if (this.owns(generation, scope) && this.target() === target) {
      try { await this.loadChat(row); } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); }
    }
    return true;
  }
  async useMessageContext(message: ChatMessage): Promise<void> {
    if (!message.text || message.ownerTarget !== this.target() ||
      (!message.historical && !this.messages.some((item: ChatMessage) => item.id === message.id && item.text === message.text))) return;
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (utf8Bytes(message.text) > 100000) { this.error = 'chat_attachment_text_too_large'; return; }
    this.sourceContext = JSON.stringify(Wire.payload(['kind', 'title', 'item_id', 'machine_id', 'session_id', 'manager', 'text'],
      ['message', this.selected.title || tr('message'), message.itemId || message.id, this.selected.machine, this.selected.session || this.selected.id, this.profile.manager, message.text]));
    this.draftRevision = util.generateRandomUUID();
    try { await this.persistDraft(); } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
  }
  private matchesMessageSelection(source: string, plain: boolean, selection: string): boolean {
    const lifted = liftedMessageWords(source, plain);
    if (lifted.includes(selection)) return true;
    const norm = (value: string): string => value.replace(/\s+/g, ' ').trim();
    const target = norm(selection);
    if (!target) return false;
    if (norm(lifted).includes(target)) return true;
    if (!plain && norm(markdownVisibleText(parseMarkdown(source))).includes(target)) return true;
    return false;
  }
  async quoteMessageContext(message: ChatMessage, author: string, selection?: string): Promise<boolean> {
    const target=this.target(),generation=this.generation,scope=this.scope();
    if (this.draftLoading || !message.text || message.ownerTarget!==target ||
      (!message.historical && !this.messages.some((item:ChatMessage) => item.id===message.id && item.text===message.text))) return false;
    const text=selection===undefined ? message.text : selection.trim();
    if (!text || selection!==undefined && !this.matchesMessageSelection(message.text,message.role==='user',text)) return false;
    const previous=this.sourceContext,previousRevision=this.draftRevision,refs=this.draftContexts(previous);
    const id=message.itemId || message.id,part=selection===undefined ? '' : 'selection';
    if (id && refs.some((ref:Record<string,Object>) => Wire.text(ref,'kind')==='quote' && Wire.text(ref,'msg')===id &&
      Wire.text(ref,'part')===part && (!part || Wire.text(ref,'text')===text))) return true;
    const ref=Wire.payload(['kind','title','url','msg','text'],['quote',author,'',id,text]);
    if (part) ref['part']=part;
    refs.push(ref);
    const next=this.serializeDraftContexts(refs);
    if (utf8Bytes(next)>100000) { this.error='chat_attachment_text_too_large'; return false; }
    const revision=util.generateRandomUUID(); this.sourceContext=next; this.draftRevision=revision;
    const current=():boolean => this.owns(generation,scope) && this.target()===target && this.draftRevision===revision;
    try { await this.persistDraft(); return current(); }
    catch (_) {
      if (current()) { this.sourceContext=previous; this.draftRevision=previousRevision; this.error='cache_unavailable'; }
      return false;
    }
  }
  private todoCreatingKeys: Set<string> = new Set();
  healthSnapshotBacking(): HealthSnapshotBacking {
    return new LocalHealthSnapshotStorage(this.local);
  }

  insertDraftText(snippet: string): void {
    const clean = (snippet || '').trim();
    if (!clean) return;
    const next = this.draft.trim() ? (this.draft.trimEnd() + '\n' + clean) : clean;
    if (utf8Bytes(next) > 100000) return;
    this.draft = next;
    this.draftRevision = util.generateRandomUUID();
  }

  async createTodoFromText(
    rawText: string,
    sourceTitle: string = '',
    dueDate: string = '',
    dueAt: string = '',
    location: string = '',
    locationPrefix: string = ''
  ): Promise<boolean> {
    const cleaned = (rawText || '').trim();
    if (!cleaned || (!this.connected && !this.demo)) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const lines = cleaned.split(/\r?\n/).map((line: string): string => line.trim()).filter((line: string): boolean => line.length > 0);
    const firstLine = (lines[0] || cleaned).slice(0, 120).trim();
    if (!firstLine) return false;
    const dedupKey = scope + '\0' + firstLine;
    if (this.todoCreatingKeys.has(dedupKey)) return false;
    this.todoCreatingKeys.add(dedupKey);
    const noteParts: string[] = [];
    if (sourceTitle.trim()) noteParts.push(sourceTitle.trim());
    if (location.trim()) {
      const label = locationPrefix.trim() ? (locationPrefix.trim() + ' ') : '';
      noteParts.push(label + location.trim());
    }
    if (cleaned !== firstLine) noteParts.push(cleaned.slice(0, 4000));
    const body = Wire.payload(['title'], [firstLine]);
    if (noteParts.length > 0) body['notes'] = noteParts.join('\n\n');
    if (dueAt.trim()) body['due_at'] = dueAt.trim();
    else if (dueDate.trim()) body['due_date'] = dueDate.trim();
    try {
      await repo.call('/api/v1/todos', 'POST', body, '', (): boolean => this.owns(generation, scope));
      if (this.owns(generation, scope)) {
        this.todoRead.change++;
        this.refreshPhoneList('todo', repo, generation, scope, false).catch(() => {});
      }
      return true;
    } catch (_) {
      return false;
    } finally {
      this.todoCreatingKeys.delete(dedupKey);
    }
  }

  async applyWidgetTodoToggle(todoId: string, done: boolean): Promise<WidgetTodoToggleResult> {
    const cleanId = (todoId || '').trim();
    if (!cleanId) return 'drop';
    if (!this.connected && !this.demo) return 'retry';
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const path = '/api/v1/todos/' + segment(cleanId);
    if (this.operationBlocked(path)) return 'retry';
    try {
      await repo.call(path, 'PATCH', Wire.payload(['done'], [done]), '', (): boolean => this.owns(generation, scope));
      if (this.owns(generation, scope)) {
        this.todoRead.change++;
        this.refreshPhoneList('todo', repo, generation, scope, false).catch(() => {});
      }
      return 'applied';
    } catch (error) {
      if (
        error instanceof HttpFailure &&
        (error.status === 400 || error.status === 403 || error.status === 404 || error.status === 410 || error.status === 422)
      ) {
        return 'drop';
      }
      return 'retry';
    }
  }
  @Trace interruptPendingKey: string = '';
  private interruptIdentity(): string { return JSON.stringify([this.generation, this.target()]); }
  /** A turn is running. A row the hub reports as working only because of background work (background_working) has
   *  ended its turn: its closing reply, next-step box and finished plan show as for an idle session. */
  turnWorking(): boolean {
    const snapshot = this.composerSession(), row = snapshot.row, data = snapshot.data;
    if (Wire.bool(data, 'background_working')) return false;
    return row.state === 'working' || Wire.text(data, 'status') === 'working' || Wire.bool(data, 'working') ||
      this.selected.kind === 'session' && Wire.text(data, 'status', row.state) === 'blocked';
  }
  assistantReplyWorking(): boolean { return this.selected.kind === 'conversation' && this.turnWorking(); }
  agentQueuesMessages(): boolean { return this.selected.kind === 'session' && this.turnWorking(); }
  stopPending(): boolean { return this.interruptPendingKey === this.interruptIdentity(); }
  private interruptibleTurn(): boolean {
    if (!this.isChat() || !this.canInterrupt()) return false;
    const snapshot = this.composerSession(), row = snapshot.row, data = snapshot.data, status = Wire.text(data, 'status', row.state);
    if (status === 'offline' || Wire.bool(data, 'archived') || Wire.bool(data, 'deleted')) return false;
    return this.turnWorking() || status === 'blocked' ||
      (this.transcriptKey === this.target() && this.transcript?.liveActive === true);
  }
  canStop(): boolean {
    const path = '/api/v1/sessions/' + encodeURIComponent(this.selected.machine) + '/' + encodeURIComponent(this.selected.session || this.selected.id) + '/interrupt';
    return this.interruptibleTurn() && this.interruptPendingKey !== this.interruptIdentity() && !this.operationBlocked(path);
  }
  async stop(admission?: () => boolean): Promise<boolean> {
    if (!this.canStop() || admission && !admission()) return false;
    const generation = this.generation, scope = this.scope(), target = this.target(), row = this.selected, repo = this.repo();
    const feedback = this.sendAttempts.get(target);
    const pending = this.interruptIdentity(), admit = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && this.interruptibleTurn() && (!admission || admission());
    this.interruptPendingKey = pending;
    try { await repo.stop(row, admit); } catch (error) {
      if (this.owns(generation, scope) && this.target() === target && this.repository === repo) this.failure(error as Error);
      return false;
    } finally { if (this.interruptPendingKey === pending) this.interruptPendingKey = ''; }
    if (feedback && this.owns(generation,scope) && this.sendAttempts.get(target) === feedback) await this.endSendFeedback(scope,target,feedback);
    if (!this.owns(generation, scope) || this.target() !== target || this.repository !== repo) return false;
    if (this.demo && this.demoRepository === repo) this.refreshDemo(); else this.queueRefresh();
    return true;
  }
  async sendOwnerApprovalPhrase(decision: Decision, admit?: () => boolean): Promise<boolean> {
    if (admit && !admit()) return false;
    if (!this.connected || !interactionCanSubmit(decision)) return false;
    const rawData = interactionRawData(decision);
    const phrase = extractOwnerApprovalPhrase(rawData);
    if (!interactionCanUseOwnerApprovalPhrase(decision)) {
      this.error = 'request_updated';
      return false;
    }
    const machine = decision.machine || Wire.text(rawData, 'machine_id') || this.selected.machine;
    const session = decision.session || Wire.text(rawData, 'session_id') ||
      (this.selected.kind === 'session' ? (this.selected.session || this.selected.id) : '');
    if (!phrase || !machine || !session) {
      this.error = 'request_updated';
      return false;
    }
    const canApproveTarget = (): boolean => {
      if (!this.connected || this.viewerRole === 'answer_only') return false;
      const targetSession = this.sessions.find((item: ResourceRow) =>
        item.machine === machine && (item.session || item.id) === session
      );
      if (targetSession) return this.capabilities(targetSession).canApprove;
      const selectedTargetMatches = this.selected.kind === 'session' &&
        this.selected.machine === machine &&
        (this.selected.session || this.selected.id) === session;
      return selectedTargetMatches ? this.canApprove() : true;
    };
    if (!canApproveTarget()) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const raw = decision.raw;
    const dispatch = (): boolean => this.owns(generation, scope) && this.repository === repo &&
      decision.status === 'pending' && decision.raw === raw && canApproveTarget() && (!admit || admit());
    this.error = '';
    const opId = util.generateRandomUUID().toLowerCase();
    const replyBody = buildOwnerApprovalReplyBody(decision.id, Wire.text(rawData, 'created_at'), phrase, opId);
    decision.status = 'pending';
    try {
      const reply = await repo.replyOwnerApproval(machine, session, replyBody, opId, dispatch);
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      if (reply['approval_reply'] !== true || Wire.text(reply, 'interaction_id') !== decision.id) {
        throw new HttpFailure(502, 'owner_approval_unconfirmed');
      }
      decision.status = 'resolved';
      this.pendingDecisions = this.pendingDecisions.filter((item: Decision): boolean => item.id !== decision.id);
      if (this.decision?.id === decision.id) this.decision = undefined;
      this.queueRefresh();
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : 'open';
      this.failure(error as Error);
      return false;
    }
  }

  async answer(option: string, values: Record<string, Object>, expected?: Decision, admit?: () => boolean, fromCard: boolean = false): Promise<void> {
    if (admit && !admit()) return;
    if (!this.canApprove()) return;
    const row = this.selected, target = this.target();
    let decision = expected ? this.pendingDecisions.find((item: Decision): boolean => item.id === expected.id && item.raw === expected.raw) : this.decision;
    if (!decision && expected && !this.pendingDecisionTarget && this.pendingDecisions.length === 0 && this.decision === expected) decision = expected;
    if (!decision || expected && (expected.id !== decision.id || expected.raw !== decision.raw || expected.machine !== decision.machine || expected.session !== decision.session)) { this.error = 'request_updated'; return; }
    const session = row.session || row.id;
    if (this.pendingDecisionTarget && (this.pendingDecisionTarget !== target || !this.pendingDecisions.some((item: Decision): boolean => item === decision) ||
      decision.machine !== row.machine || decision.session !== session || row.manager && row.manager !== this.profile.manager)) {
      this.error = 'request_updated'; return;
    }
    if (!interactionCanSubmit(decision)) return;
    this.error = '';
    const personaQuestion = isPersonaAskUserQuestion(decision, row.kind);
    const request = new Decision();
    request.id = decision.id; request.raw = decision.raw; request.kind = decision.kind; request.revision = decision.revision;
    request.machine = decision.machine; request.session = decision.session; request.prompt = decision.prompt;
    request.options = decision.options.slice(); request.fields = decision.fields.slice(); request.status = decision.status;
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo &&
      (this.pendingDecisionTarget === target ? this.pendingDecisions.some((item: Decision): boolean => item === decision) :
        !this.pendingDecisionTarget && this.pendingDecisions.length === 0 && this.decision === decision);
    const ownedDecision = decision, previousState = this.operationState; let retiredBeforeSend = false;
    const dispatch = (): boolean => { const allowed = current() && ownedDecision.status === 'pending' && ownedDecision.raw === request.raw && this.canApprove() && (!admit || admit()); if (!allowed) retiredBeforeSend = true; return allowed; };
    if (option === 'owner_reply') {
      const rawData = interactionRawData(decision);
      const phrase = extractOwnerApprovalPhrase(rawData);
      const requestedPhrase = Wire.text(values, 'phrase');
      const targetMachine = decision.machine || Wire.text(rawData, 'machine_id') || row.machine;
      const targetSession = decision.session || Wire.text(rawData, 'session_id') || session;
      const selectedSender = typeof values['selected_sender'] === 'string' ? (values['selected_sender'] as string) : '';
      const editedText = typeof values['edited_text'] === 'string' ? (values['edited_text'] as string) : undefined;
      const denyReason = Wire.text(values, 'message') || Wire.text(values, 'feedback');
      if (!phrase || !interactionCanUseOwnerApprovalPhrase(decision, selectedSender, editedText, denyReason) ||
        (requestedPhrase && requestedPhrase !== phrase) || !targetMachine || !targetSession) {
        this.error = 'request_updated';
        return;
      }
      const opId = util.generateRandomUUID().toLowerCase();
      const createdAt = Wire.text(rawData, 'created_at');
      const replyBody = buildOwnerApprovalReplyBody(decision.id, createdAt, phrase, opId);
      decision.status = 'pending';
      this.operationState = 'pending';
      try {
        const reply = await repo.replyOwnerApproval(targetMachine, targetSession, replyBody, opId, dispatch);
        if (!current()) return;
        if (reply['approval_reply'] !== true || Wire.text(reply, 'interaction_id') !== decision.id) {
          throw new HttpFailure(502, 'owner_approval_unconfirmed');
        }
      } catch (error) {
        if (!current()) return;
        if (retiredBeforeSend) {
          if (decision.status === 'pending' && decision.raw === request.raw) {
            decision.status = 'open';
            if (this.operationState === 'pending') this.operationState = previousState;
          }
          return;
        }
        decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : 'open';
        this.operationState = ['pending', 'unknown'].includes(decision.status) ? decision.status : 'failed';
        this.failure(error as Error);
        return;
      }
      if (!current()) return;
      decision.status = 'resolved';
      this.operationState = 'done';
      if (this.demo && this.demoRepository === repo) this.refreshDemo();
      try { await this.loadChat(row); } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); }
      return;
    }
    let submittedResolution: Record<string, Object> | undefined = undefined;
    try { submittedResolution = interactionResolution(request, option, values); } catch (_) {}
    decision.status = 'pending';
    if (!personaQuestion) this.operationState = 'pending';
    let resolveResult: Record<string, Object> = {};
    try {
      resolveResult = await repo.resolve(request, option, values, util.generateRandomUUID(), dispatch, fromCard);
    } catch (error) {
      if (!current()) return;
      if (retiredBeforeSend) {
        if (decision.status === 'pending' && decision.raw === request.raw) {
          decision.status = 'open';
          if (!personaQuestion && this.operationState === 'pending') this.operationState = previousState;
        }
        return;
      }
      decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : 'open';
      if (!personaQuestion) this.operationState = ['pending', 'unknown'].includes(decision.status) ? decision.status : 'failed';
      this.failure(error as Error);
      if (error instanceof HttpFailure && (error.status === 409 || error.status === 410)) await this.loadChat(row);
      return;
    }
    if (!current()) return;
    if (resolveResult['already'] === true && decision.kind === 'question') {
      const resInfo = parseResolutionInfo(resolveResult);
      if (resInfo.answered_by === 'assistant') {
        this.keepDelegatedAnswer(decision, resInfo.answered_by, resInfo.reason, resInfo.answers);
      }
    }
    const serverResolution = Wire.object(resolveResult, 'resolution');
    const authoritativeResolution = resolveResult['already'] === true && Object.keys(serverResolution).length > 0
      ? serverResolution
      : submittedResolution;
    if (authoritativeResolution) {
      decision.resolution = authoritativeResolution;
      if (expected && expected !== decision) expected.resolution = authoritativeResolution;
    }
    const viaWire = answeredViaToWire(parseAnsweredVia(resolveResult['answered_via']));
    if (viaWire) {
      const parsedRaw = Wire.parse(decision.raw);
      parsedRaw['answered_via'] = viaWire;
      decision.raw = JSON.stringify(parsedRaw);
      if (expected && expected !== decision) expected.raw = decision.raw;
    }
    decision.status = 'resolved';
    if (expected && expected !== decision) expected.status = 'resolved';
    if (!personaQuestion) this.operationState = 'done';
    if (this.demo && this.demoRepository === repo) this.refreshDemo();
    // A refresh failure cannot turn an acknowledged approval into another sendable decision.
    try { await this.loadChat(row); } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); }
  }
  async listResources(kind: string): Promise<void> {
    this.error = ''; this.busy = true; const generation = this.generation, scope = this.scope();
    try {
      const rows = kind === 'todo' ? await this.repo().todos() : kind === 'knowledge' ? await this.repo().knowledge(this.knowledgeKind) : await this.repo().inbox();
      if (!this.owns(generation, scope)) return;
      this.resourceRows = rows;
      if (kind === 'todo') this.todos = rows; else if (kind === 'knowledge') { this.knowledge = rows; this.indexKnowledgeArchive(rows, this.knowledgeKind); } else this.inbox = rows;
    } catch (error) { if (this.owns(generation, scope)) this.failure(error as Error); }
    finally { if (this.owns(generation, scope)) this.busy = false; }
  }
  async saveResource(row: ResourceRow, title: string, content: string, done?: boolean): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return false;
    try {
      const repo = this.repo(); await repo.save(row, title, content, done);
      if (!this.owns(generation, scope)) return false;
      await this.listResources(row.kind);
      if (!this.owns(generation, scope) || this.target() !== target) return false;
      const refreshed = this.resourceRows.find((item: ResourceRow) => item.key() === row.key());
      if (refreshed && this.selected.key() === row.key()) this.selected = refreshed;
      return true;
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); return false; }
  }
  async deleteResource(row: ResourceRow): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return false;
    try {
      const repo = this.repo(); await repo.remove(row);
      if (!this.owns(generation, scope)) return false;
      await this.listResources(row.kind); return this.owns(generation, scope) && this.target() === target;
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); return false; }
  }
  private draftContexts(context: string): Record<string, Object>[] {
    const saved = Wire.parse(context), contexts = Wire.rows(saved, 'contexts').slice();
    if (!contexts.length && Wire.text(saved, 'kind')) contexts.push(saved);
    return contexts;
  }
  async addDraftContext(row: ResourceRow, expectedTarget: string, generation: number, scope: string): Promise<boolean> {
    const current = (): boolean => this.owns(generation, scope) && this.target() === expectedTarget && this.canCompose() &&
      (!row.group || row.group === this.profile.id) && row.manager === this.profile.manager;
    if (!current() || this.draftLoading || !['knowledge', 'todo', 'inbox'].includes(row.kind)) return false;
    const previous = this.sourceContext, previousRevision = this.draftRevision;
    const contexts = this.draftContexts(previous);
    if (contexts.some((item: Record<string, Object>) => Wire.text(item, 'id') === row.id && Wire.text(item, 'kind') === row.kind && Wire.text(item, 'manager') === row.manager && (row.kind !== 'knowledge' || Wire.text(item, 'entry_kind') === row.path))) return true;
    const reference = Wire.payload(['kind', 'id', 'title', 'manager'], [row.kind, row.id, row.title || row.id, row.manager]);
    if (row.kind === 'knowledge') reference['entry_kind'] = row.path;
    contexts.push(reference);
    const next = JSON.stringify(Wire.payload(['contexts'], [contexts]));
    if (next.length > 65536 || contexts.length > 16 || !current()) return false;
    const revision = util.generateRandomUUID(); this.sourceContext = next; this.draftRevision = revision;
    try { await this.persistDraft(); return current() && this.draftRevision === revision; }
    catch (_) {
      if (current() && this.draftRevision === revision) { this.sourceContext = previous; this.draftRevision = previousRevision; this.error = 'cache_unavailable'; }
      return false;
    }
  }

  async handoff(row: ResourceRow): Promise<ResourceRow> {
    const owner = row.manager, generation = this.generation, scope = this.scope();
    const view = await this.viewFor(row);
    if (!this.owns(generation, scope)) throw new Error('request_updated');
    if (view !== this) { const target = await view.handoff(row); if (!this.owns(generation, scope)) throw new Error('request_updated'); return target; }
    const target = await this.openMain();
    if (!this.owns(generation, scope) || this.selected.key() !== target.key()) throw new Error('request_updated');
    const contexts = this.draftContexts(this.sourceContext);
    const ref = Wire.payload(['kind', 'id', 'title', 'manager'], [row.kind, row.id, row.title, owner]);
    if (!contexts.some((item: Record<string, Object>) => Wire.text(item, 'id') === row.id && Wire.text(item, 'kind') === row.kind)) contexts.push(ref);
    this.sourceContext = JSON.stringify(Wire.payload(['contexts'], [contexts])); this.draftRevision = util.generateRandomUUID();
    await this.persistDraft();
    if (!this.owns(generation, scope) || this.selected.key() !== target.key()) throw new Error('request_updated'); return target;
  }
  async pair(pairing: Pairing, target: PairingTarget, admit?: () => boolean): Promise<void> {
    if (!this.vault) throw new Error('storage_unavailable');
    const epoch = this.forgetEpochs.get(target.hubId) || 0, generation = this.generation, scope = this.scope();
    const current = (): boolean => this.owns(generation, scope) && this.foreground && epoch === (this.forgetEpochs.get(target.hubId) || 0) && !this.forgettingProfiles.has(target.hubId) && (!admit || admit());
    if (!current()) throw new Error('request_updated');
    const route = pairing.sshRoute;
    try {
      const config = await pairing.redeem(target, tr('phone'), current);
      if (!current()) throw new Error('request_updated');
      const resolvedName = (config.hubName && config.hubName.trim()) ? config.hubName.trim() : target.name;
      await this.useEndpoint(config, resolvedName, current, route);
    } finally { route?.close(); }
  }
  private lastComposerSession: ComposerSessionSnapshot | undefined;
  private composerSession(row: ResourceRow = this.sessionRow()): ComposerSessionSnapshot {
    const previous = this.lastComposerSession;
    if (previous && previous.row === row && previous.raw === row.raw) return previous;
    const data = row.data(), caps = Wire.object(data, 'capabilities');
    const sid = row.session || row.id;
    const subagent = sid.includes('@') || Wire.bool(data, 'is_subagent') || Wire.text(data, 'source_kind') === 'subagent_transcript';
    const input: SessionCapabilityInput = { sourceKind: subagent ? 'subagent_transcript' : Wire.text(data, 'source_kind'),
      readOnly: Wire.bool(data, 'read_only', Wire.bool(data, 'readonly')) || subagent, readOnlyReason: Wire.text(data, 'read_only_reason'),
      capabilities: { read: Wire.bool(caps, 'read'), send: !subagent && Wire.bool(caps, 'send'), interrupt: !subagent && Wire.bool(caps, 'interrupt'),
        approve: !subagent && Wire.bool(caps, 'approve'), terminal: !subagent && Wire.bool(caps, 'terminal'), attach: !subagent && Wire.bool(caps, 'attach') } };
    const next: ComposerSessionSnapshot = { row, raw: row.raw, data, capabilities: sessionCapabilities(input) };
    this.lastComposerSession = next;
    return next;
  }

  private capabilities(row: ResourceRow = this.sessionRow()): EffectiveSessionCapabilities {
    return this.composerSession(row).capabilities;
  }
  takeoverOffered(): boolean {
    const row = this.sessionRow(), data = row.data();
    return this.connected && this.selected.kind === 'session' && !!row.machine && !this.capabilities().canSend &&
      (Wire.text(data, 'agent') === 'codex' || Wire.text(data, 'source_kind').startsWith('codex')) &&
      Object.keys(Wire.object(Wire.object(data,'capabilities'),'takeover')).length > 0;
  }

  takeoverCanResume(): boolean {
    return this.takeoverOffered() && Wire.bool(Wire.object(Wire.object(this.sessionRow().data(),'capabilities'),'takeover'),'can_resume');
  }

  claudeTakeoverCapability(): ClaudeTakeoverCapability | null {
    return extractClaudeTakeoverCapability(this.sessionRow().data());
  }

  claudeTakeoverOffered(): boolean {
    const row = this.sessionRow();
    return isClaudeTakeoverOffered(this.connected || this.demo, this.selected.kind, row.machine, this.capabilities().canSend, row.data());
  }

  claudeTakeoverCanResume(): boolean {
    const cap = this.claudeTakeoverCapability();
    return this.claudeTakeoverOffered() && !!cap && cap.can_resume;
  }

  claudeTakeoverCanForkFallback(): boolean {
    return this.claudeTakeoverOffered() && canForkFallbackForClaudeTakeover(this.sessionRow().data());
  }

  async prepareClaudeTakeover(admit: () => boolean): Promise<ClaudeTakeoverPlan | undefined> {
    if (!admit() || !this.claudeTakeoverOffered()) return undefined;
    const row = this.sessionRow(), generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const path = '/api/v1/machines/' + segment(row.machine) + '/claude/' + segment(row.session || row.id) + '/takeover';
    if (this.operationBlocked(path)) throw new Error('pending_action');
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && admit();
    const raw = await repo.prepareClaudeTakeover(row.machine, row.session || row.id, current);
    if (!current()) return undefined;
    const plan = parseClaudeTakeoverPlan(raw);
    if (!plan) throw new Error('request_updated');
    return plan;
  }

  async commitClaudeTakeover(token: string, confirmStop: boolean, admit: () => boolean): Promise<ResourceRow | undefined> {
    if (!admit() || !this.claudeTakeoverOffered()) return undefined;
    const row = this.sessionRow(), generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const path = '/api/v1/machines/' + segment(row.machine) + '/claude/' + segment(row.session || row.id) + '/takeover';
    if (this.operationBlocked(path)) throw new Error('pending_action');
    const owner = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && admit();
    const result = await repo.commitClaudeTakeover(row.machine, row.session || row.id, token, confirmStop, owner);
    if (!owner()) return undefined;
    const taken = ResourceRow.from(Wire.object(result, 'session'), 'session');
    taken.machine = taken.machine || row.machine;
    taken.manager = row.manager;
    taken.group = this.profile.id;
    if (this.demo) this.refreshDemo();
    else await this.refresh();
    return owner() ? taken : undefined;
  }

  async forkClaudeTakeoverFallback(admit: () => boolean, at: string = '', side: boolean = false): Promise<ResourceRow | undefined> {
    if (!admit() || !this.claudeTakeoverCanForkFallback()) return undefined;
    const row = this.sessionRow(), generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const owner = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && admit();
    const result = await repo.forkSession(row.machine, row.session || row.id, at, side, owner, util.generateRandomUUID());
    if (!owner()) return undefined;
    const sid = Wire.text(result, 'session_id');
    if (!sid) throw new Error('request_updated');
    if (this.demo) this.refreshDemo();
    else await this.refresh();
    if (!owner()) return undefined;
    const found = this.sessions.find((item: ResourceRow) => item.machine === row.machine && (item.session || item.id) === sid);
    if (found) return found;
    const created = ResourceRow.from(
      Wire.payload(['id', 'session_id', 'machine_id', 'manager', 'title', 'cwd', 'agent', 'can_fork'],
        [sid, sid, row.machine, row.manager, row.title, row.path, 'claude', true]),
      'session'
    );
    created.machine = row.machine;
    created.manager = row.manager;
    created.group = this.profile.id;
    created.session = sid;
    return created;
  }

  async takeOverSession(continueInstead: boolean, confirm: (continuation: boolean) => Promise<boolean>, admit: () => boolean): Promise<ResourceRow | undefined> {
    if (!admit() || !this.takeoverOffered()) return undefined;
    const row = this.sessionRow(), generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const owner = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && admit();
    const current = (): boolean => owner() && this.takeoverOffered();
    const path = '/api/v1/machines/' + segment(row.machine) + '/codex/' + segment(row.session || row.id) + '/takeover';
    if (this.operationBlocked(path)) throw new Error('pending_action');
    const plan = await repo.call(path);
    if (!current()) return undefined;
    if (!Wire.has(plan, 'can_resume') || !Wire.has(plan, 'running') || !Wire.text(plan, 'token')) throw new Error('request_updated');
    if (!continueInstead && Wire.bool(plan,'can_resume')) {
      const running = Wire.bool(plan,'running');
      if (running && !await confirm(false) || !current()) return undefined;
      try {
        const result = await repo.call(path,'POST',Wire.payload(['token','confirm_stop'],[Wire.text(plan,'token'),running]),'',current,false,
          (reply: Record<string,Object>): boolean => !!Wire.text(Wire.object(reply,'session'),'session_id') && Wire.text(Wire.object(reply,'session'),'machine_id',row.machine) === row.machine);
        if (!owner()) return undefined;
        const taken = ResourceRow.from(Wire.object(result,'session'),'session');
        taken.machine = taken.machine || row.machine; taken.manager = row.manager; taken.group = this.profile.id;
        await this.refresh();
        return owner() ? taken : undefined;
      } catch (error) {
        if ((error as HttpFailure).code !== 'codex_takeover_continue_only') throw error as Error;
        if (!current()) return undefined;
      }
    }
    const prompt = Wire.text(plan,'continuation_prompt');
    if (!prompt || !await confirm(true) || !current()) return undefined;
    const machine = this.machines.find(item => item.id === row.machine && item.manager === this.profile.manager);
    if (!machine) throw new Error('offline');
    return this.createAgent(prompt,machine,Wire.text(plan,'cwd'),'codex',Wire.text(Wire.object(row.data(),'todo'),'id'),current,'codex');
  }

  canAttach(): boolean { return this.connected && this.capabilities().canAttach; }
  async attach(admit?: () => boolean): Promise<void> {
    if (!this.canAttach()) return; const generation = this.generation, scope = this.scope(), row = this.selected;
    const current = (): boolean => this.owns(generation, scope) && this.target(row) === this.target() && this.canAttach() && (!admit || admit());
    try { await this.repo().call('/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/attach', 'POST', {}, '', current);
      await this.refresh(); if (this.owns(generation, scope) && this.target(row) === this.target()) { const updated = this.sessions.find((item: ResourceRow) => item.key() === row.key()); if (updated) await this.select(updated); }
    } catch (error) { if (this.owns(generation, scope)) this.failure(error as Error); }
  }
  private decisionsReady(): boolean {
    if (!this.isChat() || this.decisionReadyTarget === this.target()) return true;
    // Preserve compatibility with callers that still provide only the blocking decision.
    return !this.pendingDecisionTarget && this.pendingDecisions.length === 0 && this.decision !== undefined;
  }
  private coldHeldPlaceholder(row: ResourceRow, data: Record<string, Object>): boolean {
    // A freshly restarted manager knows only this held operation's machine and session, until the runtime is listed.
    return this.features.includes('agent_message_hold') && Wire.text(data, 'status', row.state) === 'offline' &&
      !Wire.text(data, 'source_kind') && !Wire.text(data, 'agent') && !Wire.text(data, 'agent_label') &&
      !row.title && !row.path && !Wire.has(data, 'capabilities') && Wire.has(data, 'undelivered');
  }
  agentInputNotice(): string {
    if (this.selected.kind !== 'session') return '';
    const snapshot = this.composerSession(), row = snapshot.row, data = snapshot.data, caps = Wire.object(data, 'capabilities');
    if (Wire.bool(data, 'assistant')) return '';
    const source = Wire.text(data, 'source_kind'), status = Wire.text(data, 'status', row.state);
    if ((!source || source === 'codex_history') && ['offline', 'interrupted'].includes(status) &&
      Wire.bool(caps, 'read') && Wire.bool(caps, 'terminal') && !Wire.bool(caps, 'send')) return 'agent_stopped';
    if (source === 'subagent_transcript' || Wire.bool(data, 'is_subagent') || (row.session || row.id).includes('@')) return 'relation_transcript_notice';
    if (Wire.bool(data, 'archived')) return 'read_only';
    if (Wire.bool(data, 'deleted') || this.coldHeldPlaceholder(row, data) || !snapshot.capabilities.canSend ||
      (Wire.has(data, 'capabilities') && !Wire.bool(caps, 'send'))) return 'read_only';
    const machine = this.inputMachine(row.machine);
    if (this.connected && machine && !this.inputMachineOnline(machine)) {
      return this.features.includes('agent_message_hold') ? 'agent_computer_holds' : 'agent_computer_offline';
    }
    return '';
  }
  // A follow-up while an Agent waits is a message to that session. It never resolves an interaction.
  // A legacy caller with only a blocking decision has no verified snapshot for this route.
  decisionBlocksMessage(): boolean {
    if (!this.decision) return false;
    return this.selected.kind !== 'session' || this.pendingDecisionTarget !== this.target() ||
      this.decisionReadyTarget !== this.pendingDecisionTarget || !this.pendingDecisions.includes(this.decision);
  }
  canSend(): boolean { return this.connected && this.canCompose() && this.decisionsReady() && !this.decisionBlocksMessage(); }
  canCompose(): boolean {
    if (!this.isChat()) return false;
    const snapshot = this.composerSession();
    const notice = this.agentInputNotice();
    return snapshot.capabilities.canSend && (!notice || notice === 'agent_computer_holds');
  }
  isAsideConversation(row: ResourceRow = this.selected): boolean {
    const data = (row.kind === 'conversation' ? this.revisionConversationRow(row) || row : this.sessionRow(row)).data();
    return (row.kind === 'conversation' || Wire.bool(data, 'assistant')) && Wire.text(data, 'origin').trim() === 'aside';
  }
  isReadOnlySideSession(row: ResourceRow = this.selected): boolean {
    if (this.isAsideConversation(row)) return true;
    const data = this.sessionRow(row).data();
    return Wire.bool(data, 'read_only', Wire.bool(data, 'readonly')) && Wire.text(data, 'folded_as') === 'side';
  }
  private asideEngineSupported(data: Record<string, Object>): boolean {
    if (Wire.text(data, 'source_kind').trim() === 'runtime') return false;
    const raw = (Wire.text(data, 'agent') || Wire.text(data, 'launcher')).trim().toLowerCase().replace(/[\s._-]+/g, '');
    return !raw || raw.startsWith('claude') || raw.startsWith('codex');
  }
  canAskOnTheSide(row: ResourceRow = this.selected): boolean {
    if (!this.connected || !row || !['session', 'conversation'].includes(row.kind)) return false;
    const role = (this.viewerRole || '').trim().toLowerCase();
    if (role === 'answer_only' || role === 'read_only') return false;
    const live = row.kind === 'conversation' ? (this.revisionConversationRow(row) || row) : this.sessionRow(row);
    const data = live.data();
    if (Wire.bool(data, 'archived') || Wire.bool(data, 'deleted') || Wire.bool(data, 'starting')) return false;
    const sid = live.session || Wire.text(data, 'session_id') || live.id;
    if (!sid) return false;
    const bgSupervisor = Wire.text(Wire.parse(this.sidebarConfig), 'background_supervisor');
    const isAssistant = live.kind === 'conversation' || Wire.bool(data, 'assistant');
    if (isAssistant) {
      if (!this.features.includes('assistant_aside')) return false;
      if (Wire.bool(data, 'guest') || !!Wire.text(data, 'space').trim() || Wire.bool(data, 'meeting')) return false;
      if (!!bgSupervisor && sid === bgSupervisor) return false;
      const origin = Wire.text(data, 'origin').trim();
      if (['inbox', 'aside', 'task', 'meeting'].includes(origin)) return false;
      return this.asideEngineSupported(data);
    }
    if (!this.features.includes('session_side')) return false;
    if (Wire.bool(data, 'is_subagent') || sid.includes('@')) return false;
    return !!(live.machine || this.mainMachineId);
  }
  async askOnTheSide(row: ResourceRow, rawPrompt: string): Promise<ResourceRow> {
    const trimmed = (rawPrompt || '').trim();
    if (!trimmed) throw new Error('side_chat_text_required');
    if (Array.from(trimmed).length > 32000) throw new Error('side_chat_text_too_long');
    const live = row.kind === 'conversation' ? (this.revisionConversationRow(row) || row) : this.sessionRow(row);
    const data = live.data();
    const isAssistant = live.kind === 'conversation' || Wire.bool(data, 'assistant');
    const sid = live.session || Wire.text(data, 'session_id') || live.id;
    const mid = live.machine || this.mainMachineId;
    const lang = this.language === 'default' ? clientLocale(i18n.System.getSystemLanguage()) : this.language;
    const op = util.generateRandomUUID();
    const path = isAssistant
      ? '/api/v1/assistant/conversations/' + segment(sid) + '/aside'
      : '/api/v1/sessions/' + segment(mid) + '/' + segment(sid) + '/fork';
    const payload = Wire.payload(['text', 'client_msg_id'], [trimmed, op]);
    if (lang) payload['lang'] = lang;
    if (isAssistant && mid) payload['machine_id'] = mid;
    if (!isAssistant) payload['side'] = true;
    try {
      const resp = await this.repo().call(path, 'POST', payload, op);
      const newSid = Wire.text(resp, 'session_id').trim();
      const sendError = Wire.text(resp, 'send_error').trim();
      if (!newSid) throw new Error('side_chat_failed');
      if (this.demo) this.refreshDemo();
      else await this.refresh();
      const created = (isAssistant ? this.conversations : this.sessions).find((item: ResourceRow) =>
        (item.session || item.id) === newSid && (!mid || !item.machine || item.machine === mid)
      );
      if (created) {
        if (sendError) this.detail = sendError;
        return created;
      }
      const fallback = ResourceRow.from(Wire.payload(
        ['id', 'session_id', 'machine_id', 'title', 'state', 'origin', 'origin_ref', 'folded_under', 'folded_as', 'assistant'],
        [newSid, newSid, mid, trimmed.slice(0, 80), sendError ? 'error' : 'working', isAssistant ? 'aside' : 'side', sid, sid, 'side', isAssistant]
      ), isAssistant ? 'conversation' : 'session');
      fallback.group = this.profile.id;
      fallback.manager = this.profile.manager;
      fallback.session = newSid;
      if (sendError) this.detail = sendError;
      return fallback;
    } catch (e) {
      const errObj = e as Object as Record<string, Object>;
      const status = Wire.number(errObj, 'status');
      const code = Wire.text(errObj, 'code').trim().toLowerCase();
      const userMessage = Wire.text(errObj, 'userMessage');
      if (code === 'aside_text_required') throw new Error('side_chat_text_required');
      if (code === 'aside_text_too_long' || code === 'side_text_too_long') throw new Error('side_chat_text_too_long');
      if (code === 'aside_unsupported') throw new Error('side_chat_aside_unsupported');
      if (code === 'side_unsupported') throw new Error('side_chat_side_unsupported');
      if (status === 409) throw new Error(isAssistant ? 'side_chat_aside_unsupported' : 'side_chat_side_unsupported');
      if (status === 403) throw new Error('permission_denied');
      if (userMessage && userMessage.trim()) throw new Error(userMessage.trim());
      throw new Error('side_chat_failed');
    }
  }
  sideParentRow(sideRow: ResourceRow = this.selected): ResourceRow | undefined {
    const data = sideRow.data();
    const parentId = Wire.text(data, 'folded_under') || Wire.text(data, 'origin_ref') || Wire.text(data, 'parent_agent_id');
    if (!parentId) return undefined;
    const isParentAssistant = sideRow.kind === 'conversation' || Wire.text(data, 'origin') === 'aside';
    const pool = isParentAssistant ? this.conversations.concat(this.sessions) : this.sessions;
    const machine = Wire.text(data, 'folded_under_machine_id') || sideRow.machine;
    return pool.find((item: ResourceRow) =>
      (item.session || item.id) === parentId && (!machine || !item.machine || item.machine === machine)
    );
  }
  async quoteSideReplyToParent(parentRow: ResourceRow, sideRow: ResourceRow, replyText: string): Promise<boolean> {
    const trimmed = (replyText || '').trim();
    if (!trimmed || !parentRow.id) return false;
    const target = this.target(parentRow);
    const prefixLabel = tr('side_send_to_main_prefix');
    const title = sideRow.title.trim() ? prefixLabel + ' · ' + sideRow.title.trim() : prefixLabel;
    const ref = Wire.payload(['kind', 'title', 'url', 'msg', 'part', 'text'], ['quote', title, '', sideRow.session || sideRow.id, 'selection', trimmed]);
    if (sideRow.machine) ref['machine_id'] = sideRow.machine;
    const jsonContext = JSON.stringify(Wire.payload(['contexts'], [[ref]]));
    const root = this.directoryParent || this;
    const viewers: ClientModel[] = [root, ...Array.from(root.views.values())];
    if (!viewers.includes(this)) viewers.push(this);
    const active: ClientModel[] = viewers.filter((viewer: ClientModel) =>
      !viewer.retired && !!viewer.selected.id && !viewer.draftLoading && viewer.target() === target
    );
    if (active.length > 0) {
      for (const viewer of active) {
        const merged = this.appendContextEntries(viewer.sourceContext, jsonContext);
        if (utf8Bytes(merged) > 100000) {
          this.error = 'chat_attachment_request_too_large';
          viewer.error = 'chat_attachment_request_too_large';
          return false;
        }
        const prevContext = viewer.sourceContext;
        const prevRevision = viewer.draftRevision;
        viewer.cancelDraftTimer();
        viewer.sourceContext = merged;
        viewer.draftRevision = util.generateRandomUUID();
        try {
          await viewer.persistDraft();
        } catch (_) {
          viewer.sourceContext = prevContext;
          viewer.draftRevision = prevRevision;
          viewer.error = 'cache_unavailable';
          this.error = 'cache_unavailable';
          return false;
        }
      }
      return true;
    }
    try {
      const store = new ChatDraftStore(this.local);
      const existing = await store.read(target);
      const merged = this.appendContextEntries(existing.context, jsonContext);
      if (utf8Bytes(merged) > 100000) {
        this.error = 'chat_attachment_request_too_large';
        return false;
      }
      const draft = new ChatDraft();
      draft.text = existing.text;
      draft.context = merged;
      draft.revision = util.generateRandomUUID();
      await store.save(target, draft);
      return true;
    } catch (_) {
      this.error = 'cache_unavailable';
      return false;
    }
  }
  private appendContextEntries(existingJson: string, additionJson: string): string {
    const prev = this.draftContexts(existingJson);
    const added = this.draftContexts(additionJson);
    const combined = prev.concat(added);
    return combined.length ? JSON.stringify(Wire.payload(['contexts'], [combined])) : '';
  }
  resolveEngineSwitchHome(row: ResourceRow): ResourceRow {
    const sid = row.session || row.id;
    if (!row.machine || !sid) return row;
    if (this.sessions.some((item: ResourceRow) => item.machine === row.machine && (item.session || item.id) === sid)) return row;
    return this.sessions.find((item: ResourceRow) =>
      item.machine === row.machine &&
      Wire.rows(item.data(), 'engine_history').some((leg: Record<string, Object>) => Wire.text(leg, 'session_id') === sid)
    ) || row;
  }
  offersHeldAction(message: ChatMessage, retry: boolean): boolean {
    const expected = message.held;
    if (!expected || message.ownerTarget !== this.target() || !this.connected || this.demo || !this.profile.id ||
      !this.features.includes('agent_message_hold') || this.echoedMessages.has(expected.id)) return false;
    const row = this.sessionRow(), data = row.data(), capabilities = this.capabilities();
    if (!row.machine || !(row.session || row.id) || (row.group && row.group !== this.profile.id) ||
      (row.manager && row.manager !== this.profile.manager)) return false;
    // The manager keeps this read-capable placeholder while a runtime is absent from its computer.
    const archivedRuntime = Wire.text(data, 'source_kind') === 'runtime' && Wire.text(data, 'status', row.state) === 'offline';
    const heldPlaceholder = (archivedRuntime || this.coldHeldPlaceholder(row, data)) && capabilities.canRead &&
      !capabilities.readOnly && !Wire.bool(data, 'deleted');
    if (!this.canCompose() && !heldPlaceholder) return false;
    const held = this.matchingHeldInstruction(expected, row);
    return !!held && held.text === expected.text && held.images === expected.images && held.computer === expected.computer &&
      held.at === expected.at && (!retry || (held.state === 'failed' && !held.deleteOnly));
  }
  // An accepted Retry follows the manager's instruction even if the displayed message changes.
  private matchingHeldInstruction(expected: HeldAgentMessage, row: ResourceRow): HeldAgentMessage | undefined {
    return this.heldMessages(row).find((item: HeldAgentMessage) => item.id === expected.id && item.state === expected.state &&
      item.line === expected.line && item.deleteOnly === expected.deleteOnly);
  }
  private removeHeldMessage(row: ResourceRow, id: string): boolean {
    const data = row.data(), previous = Wire.rows(data, 'undelivered');
    const kept = previous.filter((value: Record<string, Object>) => Wire.text(value, 'id') !== id);
    if (kept.length === previous.length) return false;
    data['undelivered'] = kept; row.raw = JSON.stringify(data); return true;
  }
  private cachedHeldAction(receipt: HeldActionReceipt): Record<string, Object> {
    const expected = receipt.expected;
    if (receipt.deleted) return Wire.payload(['target', 'id', 'deleted'], [receipt.target, expected.id, true]);
    return Wire.payload(['target', 'id', 'state', 'line', 'deleteOnly', 'queued'], [receipt.target, expected.id, expected.state, expected.line, expected.deleteOnly, expected.queued]);
  }
  canActOnHeld(message: ChatMessage, retry: boolean): boolean {
    if (!this.offersHeldAction(message, retry) || !message.held) return false;
    const path = this.heldActionPath(message.held.id);
    return !(retry && this.heldRetryPending(message)) && !this.heldActions.includes(JSON.stringify([message.ownerTarget, message.id])) &&
      !this.operationBlocked(path) && !this.operationBlocked(path + '/retry');
  }
  heldRetryPending(message: ChatMessage): boolean {
    return this.heldOwner().heldReceipts.some((receipt: HeldActionReceipt) => !receipt.deleted && receipt.target === message.ownerTarget &&
      receipt.pairing === this.pairingRevision() && receipt.expected.id === message.held?.id);
  }
  private heldActionPath(id: string): string {
    const row = this.selected;
    return '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/held/' + segment(id);
  }
  async actOnHeld(message: ChatMessage, retry: boolean, admit?: () => boolean): Promise<void> {
    if (admit && !admit() || !this.canActOnHeld(message, retry) || !message.held) return;
    const row = this.selected, expected = message.held, id = expected.id, path = this.heldActionPath(id);
    const repo = this.repo(), scope = this.scope(), generation = this.generation, hub = this.profile.id, pairing = this.pairingRevision();
    const key = JSON.stringify([message.ownerTarget, message.id]);
    const current = (): boolean => (!admit || admit()) && this.owns(generation, scope) && this.pairingRevision() === pairing &&
      this.repository === repo && this.offersHeldAction(message, retry);
    this.heldActions = this.heldActions.concat([key]);
    try {
      await repo.call(path + (retry ? '/retry' : ''), retry ? 'POST' : 'DELETE', {}, '', current, false,
        (result: Record<string, Object>): boolean => Wire.bool(result, 'ok'));
      const paired = (): boolean => (ClientModel.pairingEpochs.get(hub) || 0) === pairing;
      const inScope = this.scope() === scope && !this.retired;
      if (paired() && (!retry || !inScope || this.matchingHeldInstruction(expected, row))) {
        const owner = this.heldOwner(); owner.heldChanged(scope);
        const receipt: HeldActionReceipt = { scope: scope, pairing: pairing, target: message.ownerTarget, expected: expected, deleted: !retry };
        owner.heldReceipts = owner.heldReceipts.filter((old: HeldActionReceipt) => old.target !== receipt.target || old.expected.id !== id).concat([receipt]);
        if (inScope && !retry) { this.removeHeldMessage(this.sessionRow(row), id); this.publishMessages(); }
        try { await new ChatDraftStore(this.local).cacheHeldMessage(scope, message.ownerTarget, row, id, undefined, paired, this.cachedHeldAction(receipt)); }
        catch (_) { if (this.owns(generation, scope)) this.error = 'cache_unavailable'; }
      }
    } catch (error) {
      if (current()) this.failure(error as Error);
    } finally {
      this.heldActions = this.heldActions.filter((item: string) => item !== key);
      if (this.owns(generation, scope) && this.repository === repo) this.queueRefresh();
    }
  }
  canApprove(): boolean { return this.connected && this.capabilities().canApprove && this.decisionsReady(); }
  canApproveSession(row: ResourceRow): boolean {
    const session=this.sessions.find((item: ResourceRow) => item.machine===row.machine && (item.session || item.id)===(row.session || row.id));
    return this.connected && row.manager===this.profile.manager && (!row.group || row.group===this.profile.id) &&
      !!session && this.capabilities(session).canApprove;
  }
  canInterrupt(): boolean { return this.connected && this.capabilities().canInterrupt; }
  canInterruptSession(row: ResourceRow): boolean {
    if (!this.connected || row.kind !== 'session') return false;
    if (row.group && row.group !== this.profile.id) return false;
    if (row.manager && row.manager !== this.profile.manager) return false;
    const session = this.sessions.find((item: ResourceRow) =>
      item.machine === row.machine && (item.session || item.id) === (row.session || row.id)
    );
    return this.capabilities(session || row).canInterrupt;
  }
  private serializeDraftContexts(refs: Record<string,Object>[]): string {
    if (!refs.length) return '';
    return JSON.stringify(refs.length===1 ? refs[0] : Wire.payload(['contexts'],[refs]));
  }
  private hasSameMentionContext(contexts: readonly Record<string, Object>[], payload: MentionContextPayload): boolean {
    const normPath = (value: string): string => value.replace(/\/+$/, '');
    for (const item of contexts) {
      if (Wire.text(item, 'kind') !== payload.kind) continue;
      if (payload.kind === 'workspace') {
        if (
          Wire.text(item, 'machine') === (payload.machine || '') &&
          normPath(Wire.text(item, 'cwd')) === normPath(payload.cwd || '') &&
          Wire.text(item, 'branch') === (payload.branch || '')
        ) return true;
      } else {
        const url = Wire.text(item, 'url');
        if (payload.url && url === payload.url) return true;
        if (!payload.url && Wire.text(item, 'title') === payload.title && Wire.text(item, 'text') === payload.text) return true;
      }
    }
    return false;
  }
  async addMentionContext(payload: MentionContextPayload): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.canCompose();
    if (!current() || this.draftLoading) return false;
    const previous = this.sourceContext, previousRevision = this.draftRevision;
    const contexts = this.draftContexts(previous);
    if (this.hasSameMentionContext(contexts, payload)) return true;
    const reference = payload.kind === 'workspace'
      ? Wire.payload(['kind', 'title', 'url', 'machine', 'cwd', 'text'],
          ['workspace', payload.title, payload.url, payload.machine || '', payload.cwd || '', payload.text])
      : Wire.payload(['kind', 'title', 'url', 'text'], ['context', payload.title, payload.url, payload.text]);
    if (payload.kind === 'workspace' && payload.branch) reference['branch'] = payload.branch;
    contexts.push(reference);
    const next = this.serializeDraftContexts(contexts);
    if (contexts.length > 16 || utf8Bytes(next) > 65536 || !current()) return false;
    const revision = util.generateRandomUUID();
    this.sourceContext = next;
    this.draftRevision = revision;
    try {
      await this.persistDraft();
      return current() && this.draftRevision === revision;
    } catch (_) {
      if (current() && this.draftRevision === revision) {
        this.sourceContext = previous;
        this.draftRevision = previousRevision;
        this.error = 'cache_unavailable';
      }
      return false;
    }
  }
  draftMentionContexts(): Record<string, Object>[] {
    if (!this.sourceContext) return [];
    return this.draftContexts(this.sourceContext).filter((ref: Record<string, Object>) => ['workspace', 'context'].includes(Wire.text(ref, 'kind')));
  }
  removeMentionContext(ref: Record<string, Object>): void {
    const before = this.draftContexts(this.sourceContext), key = JSON.stringify(ref);
    const index = before.findIndex((candidate: Record<string, Object>) =>
      JSON.stringify(candidate) === key && ['workspace', 'context'].includes(Wire.text(candidate, 'kind')));
    if (index < 0) return;
    before.splice(index, 1);
    this.sourceContext = this.serializeDraftContexts(before);
    this.draftRevision = util.generateRandomUUID();
    void this.persistDraft().catch(() => { this.error = 'cache_unavailable'; });
  }
  draftMessageQuotes(): Record<string,Object>[] {
    if (!this.sourceContext) return [];
    return this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>) => ['message','quote'].includes(Wire.text(ref,'kind')));
  }
  otherContextTitle(): string {
    if (!this.sourceContext) return '';
    return this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>) => !['message','quote','forward'].includes(Wire.text(ref,'kind')))
      .map((ref:Record<string,Object>) => Wire.text(ref,'title')).filter((title:string) => !!title).join(' · ');
  }
  nonMentionOtherContextTitle(): string {
    if (!this.sourceContext) return '';
    return this.draftContexts(this.sourceContext)
      .filter((ref: Record<string, Object>) => !['message', 'quote', 'forward', 'workspace', 'context'].includes(Wire.text(ref, 'kind')))
      .map((ref: Record<string, Object>) => Wire.text(ref, 'title'))
      .filter((title: string) => !!title)
      .join(' · ');
  }
  removeNonMentionOtherContexts(): void {
    const keep = this.draftContexts(this.sourceContext)
      .filter((ref: Record<string, Object>) => ['message', 'quote', 'forward', 'workspace', 'context'].includes(Wire.text(ref, 'kind')));
    if (!keep.length) { this.removeContext(); return; }
    this.sourceContext = this.serializeDraftContexts(keep);
    this.draftRevision = util.generateRandomUUID();
    void this.persistDraft().catch(() => { this.error = 'cache_unavailable'; });
  }
  removeMessageQuote(ref: Record<string,Object>): void {
    const before=this.draftContexts(this.sourceContext),key=JSON.stringify(ref);
    const index=before.findIndex((candidate:Record<string,Object>) => JSON.stringify(candidate)===key &&
      ['message','quote'].includes(Wire.text(candidate,'kind')));
    if (index<0) return;
    before.splice(index,1); this.sourceContext=this.serializeDraftContexts(before);
    this.draftRevision=util.generateRandomUUID(); void this.persistDraft().catch(() => this.error='cache_unavailable');
  }
  removeOtherContexts(): void {
    const keep=this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>) => ['message','quote','forward'].includes(Wire.text(ref,'kind')));
    if (!keep.length) { this.removeContext(); return; }
    this.sourceContext=this.serializeDraftContexts(keep); this.draftRevision=util.generateRandomUUID();
    void this.persistDraft().catch(() => this.error='cache_unavailable');
  }
  contextTitle(): string {
    if (!this.sourceContext) return ''; const data = Wire.parse(this.sourceContext);
    return Wire.rows(data, 'contexts').map((item: Record<string, Object>) => Wire.text(item, 'title')).join(' · ') || Wire.text(data, 'title');
  }
  shortPath(path: string): string { return path.replace(/\\/g, '/').split('/').filter((part: string) => !!part).slice(-2).join('/'); }
  machineName(id: string): string { return this.inputMachine(id)?.title || id; }
  async reconcileWrites(): Promise<void> {
    const repo = this.repo(), generation = this.generation, scope = this.scope();
    if (!this.features.includes('client_ops')) return;
    const records = (repo.mutations?.blocked() || []).slice();
    for (const entry of await new ChatDraftStore(this.local).list(scope)) if (['pending', 'unknown'].includes(entry.state) && !records.some((record: MutationRecord) => record.id === entry.id) && !this.activeMessages.has(entry.id)) { const record = new MutationRecord(); record.id = entry.id; record.state = entry.state; records.push(record); }
    for (const record of records) {
      try {
        const result = await repo.call('/api/v1/ops/' + segment(record.id));
        if (!this.owns(generation, scope)) return;
        const state = Wire.text(result, 'state');
        if (['done', 'failed', 'unknown', 'pending'].includes(state)) {
          if (repo.mutations?.blocked().some((item: MutationRecord) => item.id === record.id)) await repo.mutations?.finish(record, state);
          const entry = (await new ChatDraftStore(this.local).list(scope)).find((item: ChatOutboxEntry) => item.id === record.id);
          if (entry) { if (state === 'done') await this.completeLocalDelivery(entry, scope); else await new ChatDraftStore(this.local).settle(scope, entry.id, state); }
        }
      } catch (_) { /* A missing receipt never proves that a write did not execute. */ }
    }
    if (this.owns(generation, scope)) { this.unresolvedWrites = repo.mutations?.blocked() || [];
      await this.restoreOutbox(generation, scope);
      await this.loadOfflineQueueForCurrentChat(generation, scope, this.target()); }
  }
  async acknowledgeWrite(id: string): Promise<void> {
    const repo = this.repo(), generation = this.generation, scope = this.scope();
    if (this.features.includes('client_ops')) {
      try {
        const result = await repo.call('/api/v1/ops/' + segment(id)); if (!this.owns(generation, scope)) return;
        const state = Wire.text(result, 'state'), record = repo.mutations?.blocked().find((item: MutationRecord) => item.id === id);
        if (state !== 'unknown') {
          if (record && ['done', 'failed', 'pending'].includes(state)) await repo.mutations?.finish(record, state);
          const entry = (await new ChatDraftStore(this.local).list(scope)).find((item: ChatOutboxEntry) => item.id === id);
          if (entry && state === 'done') await this.completeLocalDelivery(entry, scope, repo);
          else if (entry && ['failed', 'pending'].includes(state)) await new ChatDraftStore(this.local).settle(scope, id, state);
          if (this.owns(generation, scope)) { this.unresolvedWrites = repo.mutations?.blocked() || []; await this.restoreOutbox(generation, scope); } return;
        }
      } catch (error) {
        const localOnly = !(repo.mutations?.blocked().some((record: MutationRecord) => record.id === id));
        if (!(error instanceof HttpFailure && error.status === 404 && localOnly)) { if (this.owns(generation, scope)) this.failure(error as Error); return; }
        if (!this.owns(generation, scope) || !this.canCheckLocalMessage(id)) return;
      }
    }
    await repo.mutations?.acknowledge(id);
    if (repo.mutations?.blocked().some((record: MutationRecord) => record.id === id)) return;
    await new ChatDraftStore(this.local).settle(scope, id, 'checked');
    if (this.owns(generation, scope)) { this.unresolvedWrites = repo.mutations?.blocked() || []; await this.restoreOutbox(generation, scope); }
  }
  private sshViewKey(hub: string): string { return 'view:' + scopeKey({ groupId: hub, managerId: '' }) + ':ssh-tunnel'; }
  private viewKey(key: string): string {
    if (key === 'pickIncludeQuestions') return 'device:pickIncludeQuestions';
    if (key === 'forwardTargets') return 'view:'+scopeKey({groupId:this.profile.id,managerId:''})+':forwardTargets';
    if (key === 'agent-hub-mode') return 'device:agent-hub-mode';
    if (key === 'usage.hiddenProviders') return 'device:usage.hiddenProviders';
    if (key === 'workstation.layout') return 'device:workstation.layout';
    return key === 'ssh-tunnel' ? this.sshViewKey(this.profile.id) : 'view:' + this.scope() + ':' + key;
  }
  viewRevision(key: string): number { return this.local.revision(this.viewKey(key)); }
  /** Outcome bookkeeping stays on the admitted scope, even after navigation; Forget retires the captured epoch. */
  captureView(key: string): ClientViewLease {
    return this.captureViewPath(this.viewKey(key));
  }
  async savedRenameTargets(group:string, manager:string, machine:string, source:string, requestId:string):Promise<string[]> {
    const scope=this.scope(), generation=this.connectionGeneration();
    const root=this.viewKey('worktree-request:');
    const prefix=JSON.stringify([scope,group,manager,machine,source]).slice(0,-1)+',';
    const keys=await this.local.keys(root+prefix,requestId);
    if (!this.owns(generation,scope)) throw new Error('request_updated');
    return keys.filter((key:string)=>key.startsWith(root+prefix) && key.endsWith(',"rename"]')).map((key:string)=>key.slice(root.length));
  }
  private captureViewPath(path: string): ClientViewLease {
    const local = this.local, epoch = local.revision(path);
    const valid = (): boolean => local.accepts(path, epoch);
    return { storageKey:path, epoch: epoch, valid: valid,
      read: async (): Promise<string> => {
        if (!valid()) throw new Error('request_updated');
        const result = await local.get(path);
        if (!valid()) throw new Error('request_updated');
        return result;
      },
      write: async (value: string): Promise<void> => {
        if (!valid()) throw new Error('request_updated');
        await local.put(path, value, epoch);
        if (!valid()) throw new Error('request_updated');
      },
      clearIfUnchanged: async (expected: string): Promise<void> => {
        if (valid()) await local.remove(path, epoch, expected);
      } };
  }
  async saveView(key: string, value: string, expectedEpoch: number = this.viewRevision(key)): Promise<void> { await this.local.put(this.viewKey(key), value, expectedEpoch); }
  async loadView(key: string): Promise<string> { return this.local.get(this.viewKey(key)); }
  removeContext():void {
    const previous=this.sourceContext,target=this.target();this.sourceContext='';this.draftRevision=util.generateRandomUUID();
    this.persistDraft().then(()=>new ChatDraftStore(this.local).discardForwardMedia(target,previous,'')).catch(()=>this.error='failed');
  }
  private autoRenameKey(row: ResourceRow): string {
    const sid = row.session || row.id;
    return JSON.stringify([this.scope(), this.connectionGeneration(), row.machine, sid]);
  }
  canAutoRenameAgent(row: ResourceRow): boolean {
    if (!this.connected || row.kind !== 'session' || Wire.bool(row.data(), 'assistant')) return false;
    const data = row.data();
    const sid = row.session || row.id;
    if (sid.includes('@') || Wire.bool(data, 'is_subagent') || Wire.text(data, 'source_kind') === 'subagent_transcript') return false;
    if (!this.demo && !this.features.includes('agent_autoname')) return false;
    return !!row.machine && !!sid;
  }
  isAutoRenamingRow(row: ResourceRow): boolean {
    if (!row || row.kind !== 'session') return false;
    return this.namingAgentKeys.includes(this.autoRenameKey(row));
  }
  async autoRenameAgent(row: ResourceRow): Promise<string> {
    if (!this.canAutoRenameAgent(row)) return '';
    const key = this.autoRenameKey(row);
    if (this.namingAgentKeys.includes(key)) return '';
    const machine = row.machine, sid = row.session || row.id;
    const path = '/api/v1/sessions/' + segment(machine) + '/' + segment(sid) + '/autoname';
    if (this.operationBlocked(path)) return 'pending_action';
    const generation = this.generation, scope = this.scope();
    this.namingAgentKeys = this.namingAgentKeys.concat([key]);
    try {
      await this.repo().call(path, 'POST', {}, '', () => this.owns(generation, scope));
      if (!this.owns(generation, scope)) return '';
      if (this.demo) await this.refresh();
      return '';
    } catch (error) {
      if (!this.owns(generation, scope)) return '';
      const msg = error instanceof Error ? error.message : 'failed';
      return msg || 'failed';
    } finally {
      this.namingAgentKeys = this.namingAgentKeys.filter((entry: string) => entry !== key);
    }
  }
  async createAgent(prompt: string, machine: ResourceRow, directory: string, launcher: string, todoId: string = '', admit?: () => boolean, workspaceId: string = '', host: string = '', model: string = '', effort: string = '', tabName: string = '', agent: string = '', permissionMode: string = ''): Promise<ResourceRow> {
    if (machine.manager !== this.profile.manager) throw new Error('request_updated');
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const row = await repo.createAgent(prompt, machine, directory, launcher, util.generateRandomUUID(), todoId, (): boolean => this.owns(generation, scope) && (!admit || admit()), workspaceId, host, model, effort, tabName, agent, permissionMode);
    if (!this.owns(generation, scope)) throw new Error('request_updated');
    try { await this.refresh(); } catch (_) { if (this.owns(generation, scope)) this.error = 'failed'; }
    if (!this.owns(generation, scope)) throw new Error('request_updated'); row.group = this.profile.id; return row;
  }
  async saveKnowledge(row: ResourceRow, tags: string, importance: string): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return false;
    try {
      const repo = this.repo(); await repo.saveKnowledge(row, tags.split(',').map((value: string) => value.trim()).filter((value: string) => !!value), importance);
      if (!this.owns(generation, scope)) return false;
      await this.listResources('knowledge'); return this.owns(generation, scope) && this.target() === target;
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); return false; }
  }
  async searchKnowledge(query: string): Promise<void> {
    const generation = this.generation, scope = this.scope(), kind = this.knowledgeKind;
    try { const repo = this.repo(), rows = await repo.knowledge(kind, query); if (this.owns(generation, scope) && this.knowledgeKind === kind) { this.resourceRows = rows; this.indexKnowledgeArchive(rows, kind); } }
    catch (error) { if (this.owns(generation, scope) && this.knowledgeKind === kind) this.failure(error as Error); }
  }
  async replyTo(row: ResourceRow, text: string): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return false;
    try {
      const repo = this.repo(), next = await repo.reply(row, text, util.generateRandomUUID());
      if (!this.owns(generation, scope)) return false;
      if (this.target() === target && this.selected.key() === row.key()) this.selected = next;
      this.inbox = this.inbox.map((item: ResourceRow) => item.key() === row.key() ? next : item); return true;
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); return false; }
  }
  async processInbox(row: ResourceRow): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return;
    try {
      const repo = this.repo(), next = await repo.processInbox(row);
      if (!this.owns(generation, scope)) return;
      if (this.target() === target && this.selected.key() === row.key()) this.selected = next;
      this.inbox = this.inbox.map((item: ResourceRow) => item.key() === row.key() ? next : item);
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); }
  }
  private refreshDemo(): void {
    const demo = this.demoRepository; if (!this.demo || !demo) return;
    const roster = demo.roster(); this.features = roster.features; this.mainId = roster.mainId;
    this.sessions = roster.sessions; this.sessionsReady = true; this.machines = roster.machines; this.conversations = roster.conversations; this.mainMachineId = roster.conversations.find((row: ResourceRow) => row.id === roster.mainId)?.machine || '';
    if (roster.leaders.length > 0 || this.sidebarConfig !== '') {
      this.acceptSidebarConfig(Wire.payload(['main', 'main_machine_id', 'leaders'], [roster.mainId, this.mainMachineId, roster.leaders]));
    }
    this.todos = roster.todos; this.knowledge = roster.knowledge; this.inbox = roster.inbox;
    this.indexDirectoryArchive();
    this.indexKnowledgeArchive(this.knowledge, this.knowledgeKind);
    this.todosV2Supported = true;
    this.todosV2 = demo.todosV2Enabled();
    this.integrationsProjectionCapable = true;
    this.integrationsV2Supported = true;
    this.integrationsV2 = demo.integrationsV2Enabled();
    this.timelineHighlightsSupported = true;
    this.timelineHighlights = demo.timelineHighlightsEnabled();
    this.tasksKernelSupported = true;
    this.tasksKernel = demo.tasksKernelEnabled();
    this.intelligentUIV1Supported = true;
    this.intelligentUIV1 = demo.intelligentUIV1Enabled();
    this.visualAnswersDensitySupported = true;
    this.visualAnswersDensity = resolveVisualAnswersDensity({ visual_answers_density: demo.visualAnswersDensity() }, 'auto');
    const demoPrefs = demo.todosV2PrefsSnapshot();
    this.todosV2Prefs = {
      todos_v2_auto_seen: demoPrefs.todos_v2_auto_seen,
      todos_v2_pending_review_sla_hours: demoPrefs.todos_v2_pending_review_sla_hours,
      todos_v2_can_wait_sla_hours: demoPrefs.todos_v2_can_wait_sla_hours,
      todos_v2_fold_children: demoPrefs.todos_v2_fold_children,
      todos_v2_quiet_hours: demoPrefs.todos_v2_quiet_hours,
      todos_v2_digest_window_minutes: demoPrefs.todos_v2_digest_window_minutes
    };
    this.labsSeen = demo.labsSeenIds();
    this.managers = [ResourceRow.from(Wire.payload(['id', 'name', 'integrations_projection_v1'], ['demo', tr('local_demo'), true]), 'manager')];
    if (this.selected.kind === 'session') { const current = this.sessions.find((row: ResourceRow) => row.id === this.selected.id && row.machine === this.selected.machine); if (current) this.selected = current; }
    else if (this.selected.kind === 'conversation') { const current = this.conversations.find((row: ResourceRow) => row.id === this.selected.id && (!row.machine || !this.selected.machine || row.machine === this.selected.machine)); if (current) this.selected = current; }
    this.directoryReady = true; this.directoryLoading = false; this.directoryUnavailable = 0; this.publishDirectory(); this.syncSideViews();
    if (!this.detached) nativeLiveView.syncFromModel(this).catch(() => {});
    if (this.context && !this.detached) {
      scheduleWidgetSnapshotSync(this.context, this);
      this.notifyModelSyncHooks();
    }
    if (demo) void this.refreshTodayTokens(demo, this.generation, this.scope());
  }
  useDemo(): void {
    this.ssh.stop(); this.stopReconnect(); this.closePendingRoute(); this.cancelDraftTimer(); this.flushBackgroundCallbacks().catch(() => {}); this.closeTranscript(); this.releaseTerminal(); this.retireViews(); this.repository?.close(); this.generation++; this.selectionGeneration++;
    this.archives = new SessionArchive();
    this.publishedImageLimits = {};
    this.namingAgentKeys = [];
    this.demo = true; this.pairingRequired = false; this.connected = true; this.hubCompat = 'ok'; this.hubCompatNoticeDismissed = false; if (!this.detached) replyTranslationStore.resetAll(); this.profile = new HubProfile('demo', tr('local_demo')); this.profile.hubId = 'demo'; this.profile.manager = 'demo';
    this.features = []; this.rememberedHubModules = null; this.sidebarConfig = ''; this.navigationSyncStatus = 'localOnly'; this.navigationError = ''; this.startPageKey = ''; this.navAuthoritativeConfig = ''; this.navPendingUpload = false; this.navPagesPendingUpload = false; this.navStartPendingUpload = false; this.todayTokens = 0; this.todayTokensRefreshing = false; this.todayTokensEpoch++; this.questionReadsBook.reset(); this.questionReadsRevision++;
    this.countsViews = {}; this.countsRevision++; this.pushGradingEnabled = undefined;
    this.useHerdrTabName = false; this.agentsDisplaySupported = false; this.keepSeenUnread = false; this.keepSeenUnreadSupported = true; this.hideAgentIntroducedUnread = false; this.hideAgentIntroducedUnreadSupported = false; this.hideAgentIntroducedUnreadSaving = false; this.agentsDisplaySaving = false; this.agentsDisplayRevision++; this.showBotmux = true; this.showBotmuxSupported = false; this.botmuxOwnerUnionId = undefined; this.turnChangesShown = null; this.turnChangesConfigured = false; this.turnChangesCanWrite = false; this.turnChangesUnsupported = false; this.turnChangesSaving = false; this.turnChangesError = ''; this.turnChangesPendingWrite = undefined; this.turnChangesRevision++; this.conversationOrder = []; this.savedConversationOrder = []; this.conversationArrange.resetPending(); this.initialSessionsListHydrated = false; this.initialHydratedKey = ''; this.refreshStartedWithSessionsList = false; this.helloHydrationKey = ''; this.helloHydrationPromise = undefined;
    void this.loadBotmuxDisplayMode();
    this.nextSuggestionsValue = true; this.nextSuggestionsLoaded = true; this.nextSuggestionsSaving = false; this.nextSuggestionsError = ''; this.nextSuggestionsRevision++;
    this.todosV2 = true; this.todosV2Supported = true; this.todosV2Prefs = defaultClientTodosV2Prefs();
    this.integrationsV2 = true; this.integrationsV2Supported = true; this.integrationsProjectionCapable = true;
    this.integrationsV2Saving = false; this.integrationsV2Conflict = false; this.integrationsV2Error = '';
    this.timelineHighlights = false; this.timelineHighlightsSupported = true;
    this.timelineHighlightsSaving = false; this.timelineHighlightsConflict = false; this.timelineHighlightsError = '';
    this.timelineHighlightsEventConversation = ''; this.timelineHighlightsRevision++;
    this.tasksKernel = false; this.tasksKernelSupported = true;
    this.tasksKernelSaving = false; this.tasksKernelConflict = false; this.tasksKernelError = '';
    this.intelligentUIV1 = false; this.intelligentUIV1Supported = true;
    this.intelligentUIV1Saving = false; this.intelligentUIV1Conflict = false; this.intelligentUIV1Error = '';
    this.visualAnswersDensity = 'auto'; this.visualAnswersDensitySupported = true;
    this.visualAnswersDensitySaving = false; this.visualAnswersDensityConflict = false; this.visualAnswersDensityError = '';
    this.labsSeen = null; this.todosV2Saving = false; this.todosV2Conflict = false; this.todosV2Error = ''; this.assistantSettingsRevision++; this.assistantLabsRevision++;
    this.sendAttempts.clear(); this.feedbackChanged();
    this.demoRepository = new DemoRepository(this.local); this.repository = this.demoRepository;
    this.selected = new ResourceRow(); this.messages = []; this.publishedSource = undefined; this.revisionItems = []; this.revisionItemsVersion++; this.clearPendingDecisions(); this.clearDelegatedState(); this.pendingContinuationDraft = undefined; this.pendingComposeDraft = undefined; this.pendingShareDraft = undefined; this.pendingShareTodo = undefined; this.pendingShareTodoLocationPrefix = ''; this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.draftLoading = false;
    this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false; this.unresolvedWrites = []; this.operationState = ''; this.resourceRows = []; this.detail = ''; this.reply = '';
    this.knowledgeKind = 'projects';
    void this.clearOnDemo(true);
    this.refreshDemo(); this.error = ''; this.section = 0;
  }
  releaseTerminal(): void { this.workspace?.hide(); this.terminalControl = false; }
  async background(keepTransportAlive: boolean = false): Promise<void> {
    this.foreground = false;
    this.stopCenterRecheck();
    this.closePendingRoute();
    if (!this.detached) { nativeLiveView.setForeground(false, this.hasPushRoute(), this.demo); replyTranslationStore.pauseAll(); }
    if (!keepTransportAlive) { this.ssh.stop(); this.stopReconnect(); }
    this.cancelDraftTimer();
    const flushes = this.flushBackgroundCallbacks();
    const transcriptFlush = this.closeTranscript();
    this.clearPendingDecisions(); this.releaseTerminal();
    this.feedbackChanged();
    if (!keepTransportAlive) { const repository = this.repository; repository?.close(); }
    const children = Array.from(this.views.values()).map((view: ClientModel): Promise<void> => view.background(keepTransportAlive));
    await Promise.all([transcriptFlush, this.persistDraft(), flushes, ...children]);
  }
  /** Tears down background SSH/WS transport once a background VOIP continuous task ends or is cancelled. */
  suspendBackgroundTransport(): void {
    if (this.foreground) return;
    this.ssh.stop();
    this.stopReconnect();
    const repository = this.repository;
    repository?.close();
    for (const view of this.views.values()) view.suspendBackgroundTransport();
  }
  activateForeground(): void { this.foreground = true; this.scheduleCenterRecheck(); if (!this.detached) { nativeLiveView.setForeground(true); replyTranslationStore.resumeAll(); } this.feedbackChanged(); for (const view of this.views.values()) view.activateForeground(); }
  async foregrounded(): Promise<void> { if (this.retired) return; this.activateForeground(); await this.retryCleanup(); if (this.retired || !this.foreground) return; if (this.profile.id && !this.demo && !this.connected) await this.selectProfile(this.profile, true); await this.flushNotification(); }
  async shutdown(): Promise<void> { await this.background(); this.retireViews(); if (!this.detached) { await this.local.close(); await this.archiveStore.close(); await this.localAiBridge.release(); } }

  /** Normalizes a candidate Hub alternate URL matching `HubTransport.normalizeBaseUrl()` and `EndpointConfig` (`https://`-only). */
  private normalizeCandidateHubUrl(raw: string): string {
    try {
      const normalized = normalizeAltCandidateUrl(raw);
      return isAllowedAltAddress(normalized) ? normalized : '';
    } catch (_) {
      return '';
    }
  }

  /** Updates post-pairing candidate Hub addresses (`https://` or direct LAN `http://`, max 8) and refreshes active transport. */
  async updateHubAddresses(hubId: string, addresses: string[]): Promise<boolean> {
    const cleanId = (hubId || this.profile.id || '').trim();
    if (!cleanId) return false;
    const deduped: string[] = [];
    const seen = new Set<string>();
    const targetProfile = this.profiles.find((p: HubProfile) => p.id === cleanId) || (this.profile.id === cleanId ? this.profile : undefined);
    if (!targetProfile) return false;
    if (targetProfile.baseUrl) {
      const normalizedPrimary = this.normalizeCandidateHubUrl(targetProfile.baseUrl);
      seen.add((normalizedPrimary || targetProfile.baseUrl.trim()).toLowerCase());
    }
    for (const raw of addresses) {
      const trimmed = (raw || '').trim();
      if (!trimmed) continue;
      const normalized = this.normalizeCandidateHubUrl(trimmed);
      if (!normalized) return false;
      const key = normalized.toLowerCase();
      if (seen.has(key)) continue;
      if (deduped.length >= 8) return false;
      seen.add(key);
      deduped.push(normalized);
    }
    targetProfile.addresses = deduped;
    targetProfile.manualAddressOrder = deduped.length > 0;
    if (this.profile.id === cleanId) {
      const next = new HubProfile(this.profile.id, this.profile.name, this.profile.baseUrl);
      next.addresses = deduped.slice();
      next.manualAddressOrder = targetProfile.manualAddressOrder;
      next.viaAddresses = (this.profile.viaAddresses || []).slice();
      next.hubId = this.profile.hubId;
      next.pin = this.profile.pin;
      next.manager = this.profile.manager;
      this.profile = next;
    }
    if (!this.demo) {
      try { await this.saveProfiles(); } catch (_) { return false; }
      if (this.profile.id === cleanId) {
        this.selectProfile(this.profile, true).catch(() => undefined);
      }
    }
    return true;
  }

  /** Reports whether a Cloudflare Access service token is stored for `hubId` without ever exposing secrets. */
  async readHubAccessSummary(hubId: string): Promise<Record<string, Object>> {
    const cleanId = (hubId || this.profile.id || '').trim();
    if (!cleanId || this.demo || !this.vault) {
      return Wire.payload(['configured', 'origin'], [false, '']);
    }
    let access: HubAccess | undefined;
    try {
      await this.vault.get(cleanId, (value: HubAccess | undefined): void => { access = value; });
    } catch (_) {
      access = undefined;
    }
    return Wire.payload(['configured', 'origin'], [!!access, access ? access.origin : '']);
  }

  /** Updates or clears the stored Cloudflare Access service token in the encrypted AssetStore vault. */
  async updateHubAccess(hubId: string, nextAccess: HubAccess | undefined): Promise<boolean> {
    const cleanId = (hubId || this.profile.id || '').trim();
    if (!cleanId) return false;
    if (this.demo) return true;
    if (!this.vault) throw new Error('storage_unavailable');
    const vault = this.vault;
    await this.credentialChange(cleanId, async (): Promise<void> => {
      const token = await vault.get(cleanId);
      if (!token) throw new Error('workspace_pair_again');
      await vault.put(cleanId, token, nextAccess);
    });
    if (this.profile.id === cleanId && !this.demo) {
      this.selectProfile(this.profile, true).catch(() => undefined);
    }
    return true;
  }

  private computerStatusCache: Map<string, CachedComputerStatus> = new Map();
  private computerStatusPending: Map<string, Promise<Record<string, Object> | undefined>> = new Map();

  cachedComputerStatus(row: ResourceRow, maxAgeMs: number = 30000): Record<string, Object> | undefined {
    if (!row || !row.id) return undefined;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    const entry = this.computerStatusCache.get(key);
    if (!entry) return undefined;
    if (entry.generation !== this.generation || entry.scope !== this.scope()) return undefined;
    if (Date.now() - entry.fetchedAt > maxAgeMs) return undefined;
    return entry.data;
  }

  updateComputerStatusCache(row: ResourceRow, data: Record<string, Object>): void {
    if (!row || !row.id) return;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    this.computerStatusCache.set(key, {
      data,
      fetchedAt: Date.now(),
      generation: this.generation,
      scope: this.scope()
    });
  }

  invalidateComputerStatus(machineId: string): void {
    this.computerStatusCache.delete('computer:' + machineId);
    this.computerStatusCache.delete('desktop:' + machineId);
  }

  async prefetchComputerStatus(row: ResourceRow, force: boolean = false): Promise<Record<string, Object> | undefined> {
    if (!row || !row.id || this.demo || !this.connected) return undefined;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    if (!force) {
      const cached = this.cachedComputerStatus(row);
      if (cached) return cached;
      const inflight = this.computerStatusPending.get(key);
      if (inflight) return inflight;
    }
    const generation = this.generation;
    const scope = this.scope();
    const encId = segment((row.id || '').trim());
    const path = row.isLinuxDesktop()
      ? '/api/v1/machines/' + encId + '/desktop'
      : '/api/v1/machines/' + encId + '/computer';
    const work = this.repo().call(path).then((res: Record<string, Object>): Record<string, Object> => {
      if (this.owns(generation, scope)) {
        this.computerStatusCache.set(key, { data: res, fetchedAt: Date.now(), generation, scope });
      }
      return res;
    }).finally((): void => {
      if (this.computerStatusPending.get(key) === work) {
        this.computerStatusPending.delete(key);
      }
    });
    this.computerStatusPending.set(key, work);
    return work;
  }

  /** Tests reachability of a candidate Hub URL and returns measured latency without leaking credentials. */
  async testHubAddress(url: string): Promise<Record<string, Object>> {
    const clean = (url || '').trim();
    if (!clean) return Wire.payload(['reachable', 'latency_ms', 'error'], [false, 0, 'invalid']);
    const start = Date.now();
    if (this.demo) {
      return Wire.payload(['reachable', 'latency_ms', 'error'], [true, 18, '']);
    }
    let access: HubAccess | undefined;
    if (this.vault && this.profile.id) {
      try { await this.vault.get(this.profile.id, (value: HubAccess | undefined): void => { access = value; }); } catch (_) {}
    }
    try {
      const cleanKey = canonicalUrlKey(clean);
      const isViaTarget = (this.profile.viaAddresses || []).some((viaUrl: string) => canonicalUrlKey(viaUrl) === cleanKey);
      if (typeof Pairing.reachableRoute === 'function') {
        if (isViaTarget) {
          await Pairing.reachableRoute('', [], [clean], this.profile.hubId, '', (): boolean => !this.retired, access, true);
        } else {
          await Pairing.reachableRoute(clean, [], [], this.profile.hubId, this.profile.pin, (): boolean => !this.retired, access, true);
        }
      } else {
        await Pairing.reachable(clean, [], this.profile.hubId, this.profile.pin, (): boolean => !this.retired, access, true);
      }
      return Wire.payload(['reachable', 'latency_ms', 'error'], [true, Math.max(1, Date.now() - start), '']);
    } catch (err) {
      const code = (err as Error)?.message || 'unreachable';
      return Wire.payload(['reachable', 'latency_ms', 'error'], [false, Math.max(0, Date.now() - start), code]);
    }
  }

  archiveScope(): string {
    const hubId = this.demo ? 'demo' : this.profile.id;
    const managerId = this.demo ? 'demo' : this.profile.manager;
    return hubId ? this.archiveStore.scopeFor(hubId, managerId) : '';
  }

  async clearOnDemo(reopenForDemo: boolean = false): Promise<void> {
    await this.archiveStore.clearOnDemo().catch(() => {});
    await this.localAiBridge.purgeHub('demo').catch(() => {});
    await this.confidentialVault?.remove('demo').catch(() => {});
    this.offlineOutbox.forgetHub('demo');
    await this.local.purgeHub('demo').catch(() => {});
    if (this.demo || this.profile.id === 'demo') {
      this.offlineQueueItems = [];
      this.offlineQueueOptIn = false;
      this.offlineQueueBusy = false;
    }
    if (reopenForDemo && this.demo) {
      this.archiveStore.allowHub('demo');
      this.localAiBridge.allowHub('demo');
      this.local.allowHub('demo');
      this.offlineOutbox.allowScope(scopeKey({ groupId: 'demo', managerId: 'demo' }));
      this.indexDemoArchive();
    }
  }

  private indexDemoArchive(): void {
    this.indexDirectoryArchive();
    this.indexKnowledgeArchive(this.knowledge, this.knowledgeKind);
  }

  private rowUpdatedTimestamp(row: ResourceRow): number {
    const data = row.data();
    const raw = Wire.text(data, 'updated_at', Wire.text(data, 'last_at', Wire.text(data, 'created_at')));
    const parsed = raw ? Date.parse(raw) : NaN;
    return Number.isFinite(parsed) ? parsed : Date.now();
  }

  private indexDirectoryArchive(): void {
    if (!this.archiveStore.isOpen()) return;
    const scope = this.archiveScope();
    if (!scope || !this.archiveStore.isScopeCurrent(scope)) return;
    const items: ArchiveConversationInput[] = [];
    const combined = this.conversations.concat(this.sessions);
    for (let i = 0; i < combined.length; i++) {
      const row = combined[i];
      const sid = row.session || row.id;
      if (!sid) continue;
      const data = row.data();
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
      void this.archiveStore.indexConversations(scope, items).catch(() => {});
    }
  }

  private indexTranscriptArchive(row: ResourceRow, items: readonly TranscriptItem[]): void {
    if (!this.archiveStore.isOpen() || !row.id || items.length === 0) return;
    const scope = this.archiveScope();
    if (!scope || !this.archiveStore.isScopeCurrent(scope)) return;
    const sid = row.session || row.id;
    const chatKey = encodeArchiveChatKey(row.kind || 'conversation', row.machine || '', sid);
    const messages: ArchiveMessageInput[] = [];
    const slice = items.slice(-200);
    for (let i = 0; i < slice.length; i++) {
      const item = slice[i];
      if (!item || !item.id) continue;
      if (item.role !== 'user' && item.role !== 'assistant') continue;
      const text = (displayQuestionReply(item).text || item.text || '').trim();
      if (!text) continue;
      messages.push({
        itemId: item.id,
        role: item.role,
        seq: typeof item.seq === 'number' && Number.isFinite(item.seq) ? item.seq : i,
        body: text,
        createdAt: this.itemTime(item) || Date.now()
      });
    }
    const convInput: ArchiveConversationInput = {
      id: chatKey,
      title: row.title || sid,
      summary: messages.length > 0 ? messages[messages.length - 1].body.slice(0, 240) : (row.detail || ''),
      updatedAt: this.rowUpdatedTimestamp(row)
    };
    void this.archiveStore.indexConversations(scope, [convInput]).catch(() => {});
    if (messages.length > 0) {
      void this.archiveStore.indexMessages(scope, chatKey, messages).catch(() => {});
    }
  }

  private indexKnowledgeArchive(rows: readonly ResourceRow[], kind: string): void {
    if (!this.archiveStore.isOpen() || rows.length === 0) return;
    const scope = this.archiveScope();
    if (!scope || !this.archiveStore.isScopeCurrent(scope)) return;
    const cleanKind = (kind || '').trim() || 'projects';
    const items: ArchiveKnowledgeInput[] = [];
    for (let i = 0; i < rows.length; i++) {
      const row = rows[i];
      if (!row.id) continue;
      const data = row.data();
      const body = Wire.text(data, 'content') || Wire.text(data, 'summary') || Wire.text(data, 'body') || row.detail || '';
      items.push({
        itemId: row.id,
        title: row.title || row.id,
        body,
        updatedAt: this.rowUpdatedTimestamp(row)
      });
    }
    if (items.length > 0) {
      void this.archiveStore.indexKnowledge(scope, cleanKind, items).catch(() => {});
    }
  }

  async searchLocalArchive(query: string, scopeKind: 'chats' | 'agents' | 'all' = 'all'): Promise<ArchiveSearchHit[]> {
    const scope = this.archiveScope();
    if (!scope || !this.archiveStore.isOpen() || !this.archiveStore.isScopeCurrent(scope)) return [];
    const kinds: ArchiveSearchKind[] = scopeKind === 'agents'
      ? ['conversation', 'message']
      : ['conversation', 'message', 'knowledge'];
    const hits = await this.archiveStore.search(scope, query, { kinds, limit: 30 });
    if (scopeKind === 'all') return hits;
    return hits.filter((hit: ArchiveSearchHit): boolean => {
      if (hit.kind === 'knowledge') return scopeKind === 'chats';
      const parts = decodeArchiveChatKey(hit.chatKey);
      const rowKind = parts ? parts.kind : 'conversation';
      return scopeKind === 'agents' ? rowKind === 'session' : rowKind !== 'session';
    });
  }

  rowFromArchiveHit(hit: ArchiveSearchHit): ResourceRow | undefined {
    if (hit.kind === 'knowledge') {
      const found = this.knowledge.find((r: ResourceRow) => r.id === hit.refId);
      if (found) return found;
      const row = ResourceRow.from(
        Wire.payload(['id', 'title', 'content', 'kind'], [hit.refId, hit.title, hit.body, hit.chatKey]),
        'knowledge'
      );
      row.group = this.profile.id;
      row.manager = this.profile.manager;
      return row;
    }
    const parts = decodeArchiveChatKey(hit.chatKey);
    if (!parts) return undefined;
    const pool = parts.kind === 'session' ? this.sessions.concat(this.archives.rows) : this.conversations;
    const existing = pool.find((r: ResourceRow) =>
      (!parts.machineId || r.machine === parts.machineId) && (r.session || r.id) === parts.sessionId
    );
    if (existing) return existing;
    const data = Wire.payload(
      ['id', 'session_id', 'machine_id', 'title', 'last_text'],
      [parts.sessionId, parts.sessionId, parts.machineId, hit.title || parts.sessionId, hit.snippet || hit.body]
    );
    const row = ResourceRow.from(data, parts.kind === 'session' ? 'session' : 'conversation');
    row.group = this.profile.id;
    row.manager = this.profile.manager;
    return row;
  }

  private effectiveArchiveHubId(): string {
    return this.demo ? 'demo' : this.profile.id;
  }

  private effectiveArchiveManagerId(): string {
    return this.demo ? 'demo' : this.profile.manager;
  }

  async askLocalArchive(query: string, scopeKind: 'chats' | 'agents' | 'all' = 'all'): Promise<LocalRagAnswer> {
    const generation = this.connectionGeneration();
    const modelScope = this.scope();
    const hubId = this.effectiveArchiveHubId();
    const managerId = this.effectiveArchiveManagerId();
    const cleanQuery = (query || '').trim();
    if (!hubId || !cleanQuery) {
      return {
        query: cleanQuery,
        answer: '',
        engine: 'extractive_fallback',
        citations: [],
        promptBytes: 0,
        redactionCount: 0,
        rejectedCrossScopeCount: 0,
        truncated: false
      };
    }

    const hits = await this.searchLocalArchive(cleanQuery, scopeKind);
    if (!this.owns(generation, modelScope)) {
      return {
        query: cleanQuery,
        answer: '',
        engine: 'extractive_fallback',
        citations: [],
        promptBytes: 0,
        redactionCount: 0,
        rejectedCrossScopeCount: 0,
        truncated: false
      };
    }

    const vault = this.confidentialVault;
    const answer = await this.localAiBridge.answerFromArchive({
      query: cleanQuery,
      hits: hits.slice(0, 8),
      hubId,
      managerId,
      expectedEpoch: this.archiveStore.hubEpoch(hubId),
      redactPrompt: vault
        ? async (prompt: string): Promise<string> => (await vault.redactForLocalInference(hubId, prompt)).redactedText
        : undefined
    });

    if (!this.owns(generation, modelScope)) {
      return {
        query: cleanQuery,
        answer: '',
        engine: 'extractive_fallback',
        citations: [],
        promptBytes: 0,
        redactionCount: 0,
        rejectedCrossScopeCount: 0,
        truncated: false
      };
    }
    return answer;
  }

  async searchVisualArchive(query: string, limit: number = 30): Promise<VisualSearchHit[]> {
    const generation = this.connectionGeneration();
    const modelScope = this.scope();
    const hubId = this.effectiveArchiveHubId();
    const managerId = this.effectiveArchiveManagerId();
    if (!hubId || !(query || '').trim()) return [];
    const results = await this.localAiBridge.searchImages(hubId, managerId, query, limit);
    if (!this.owns(generation, modelScope)) return [];
    return results;
  }

  async indexVisualArchiveImage(
    imagePath: string,
    row?: ResourceRow,
    itemId: string = '',
    caption: string = ''
  ): Promise<boolean> {
    const hubId = this.effectiveArchiveHubId();
    const managerId = this.effectiveArchiveManagerId();
    const scope = this.archiveScope();
    if (!hubId || !scope || !this.archiveStore.isScopeCurrent(scope) || !imagePath) return false;
    this.localAiBridge.allowHub(hubId);
    const targetRow = row || this.selected;
    const sessionId = targetRow ? (targetRow.session || targetRow.id) : '';
    const machineId = targetRow ? targetRow.machine : '';
    const title = targetRow ? (targetRow.title || sessionId) : '';
    return await this.localAiBridge.indexImage(hubId, managerId, {
      imagePath,
      sessionId,
      machineId,
      itemId,
      title,
      caption
    });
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
    const pool = this.conversations.concat(this.sessions).concat(this.archives.rows);
    const existing = pool.find((r: ResourceRow) =>
      (!hit.machineId || r.machine === hit.machineId) && (r.session || r.id) === hit.sessionId
    );
    if (existing) return existing;
    const data = Wire.payload(
      ['id', 'session_id', 'machine_id', 'title', 'last_text'],
      [hit.sessionId, hit.sessionId, hit.machineId, hit.title || hit.sessionId, hit.snippet]
    );
    const row = ResourceRow.from(data, 'conversation');
    row.group = this.profile.id;
    row.manager = this.profile.manager;
    return row;
  }

  getLocalAiDiagnostics(): LocalAiDiagnosticsSnapshot {
    const ai = this.localAiBridge.getDiagnostics();
    const vault = this.confidentialVault
      ? this.confidentialVault.probeCapability()
      : new ConfidentialVault(this.context).probeCapability();
    return { ai, vault };
  }

  localAiDiagnosticsSummary(): string {
    const snap = this.getLocalAiDiagnostics();
    const ragLabel = snap.ai.activeRagEngine === 'rag_kit'
      ? tr('local_rag_engine_rag_kit')
      : snap.ai.activeRagEngine === 'local_chat_model'
        ? tr('local_rag_engine_local_model')
        : tr('local_rag_engine_extractive');
    const visionLabel = snap.ai.visionSearchSupported
      ? tr('local_vision_source_kit')
      : tr('local_vision_source_fallback');
    const vaultLabel = snap.vault.mode === 'confidential_enclave'
      ? tr('local_ai_vault_enclave')
      : tr('local_ai_vault_asset_fallback');
    return tr('local_ai_diagnostics_summary')
      .replace('{rag}', ragLabel)
      .replace('{vision}', visionLabel)
      .replace('{vault}', vaultLabel);
  }

  private async loadOfflineQueueForCurrentChat(generation: number, scope: string, target: string): Promise<void> {
    if (!this.profile.id || !this.selected.id || this.demo) {
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = [];
        this.offlineQueueOptIn = false;
      }
      return;
    }
    try {
      const state = await this.offlineOutbox.loadChat(scope, target);
      if (!this.owns(generation, scope) || this.target() !== target) return;
      this.offlineQueueItems = state.items;
      this.offlineQueueOptIn = state.optIn;
    } catch (_) {}
  }

  async setOfflineQueueOptIn(enabled: boolean): Promise<void> {
    if (this.demo || !this.profile.id || !this.selected.id || !this.isChat()) return;
    const generation = this.generation, scope = this.scope(), target = this.target();
    try {
      const state = await this.offlineOutbox.setOptIn(scope, target, enabled);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueOptIn = state.optIn;
        this.offlineQueueItems = state.items;
      }
    } catch (_) {
      if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable';
    }
  }

  async queueOfflineMessage(rawText: string, autoSendOnReconnect: boolean = false): Promise<boolean> {
    const text = (rawText || '').trim();
    if (!text || this.demo || !this.profile.id || !this.selected.id || !this.isChat() || !this.canCompose() || this.decisionBlocksMessage()) {
      return false;
    }
    if (utf8Bytes(text) > 100000) {
      this.error = 'chat_attachment_text_too_large';
      return false;
    }
    const generation = this.generation, scope = this.scope(), target = this.target();
    this.offlineQueueBusy = true;
    try {
      await this.offlineOutbox.stage(scope, target, util.generateRandomUUID(), text, autoSendOnReconnect);
      const state = await this.offlineOutbox.loadChat(scope, target);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = state.items;
        this.offlineQueueOptIn = state.optIn;
        if (this.draft === rawText || this.draft.trim() === text) {
          this.cancelDraftTimer();
          this.draft = '';
          this.draftRevision = util.generateRandomUUID();
          await this.persistDraft().catch(() => {});
        }
      }
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target) {
        const msg = error instanceof Error ? error.message : 'cache_unavailable';
        this.error = msg;
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueBusy = false;
      }
    }
  }

  async editOfflineQueueItem(id: string): Promise<boolean> {
    const item = this.offlineQueueItems.find((entry: OfflineOutboxItem) => entry.id === id);
    if (!item || item.status === 'sending' || item.receiptState === 'unknown' || item.dispatchedBefore) return false;
    const mergedDraft = this.draft.trim() ? (item.text + '\n' + this.draft) : item.text;
    if (utf8Bytes(mergedDraft) > 100000) {
      this.error = 'chat_attachment_text_too_large';
      return false;
    }
    const generation = this.generation, scope = this.scope(), target = this.target();
    try {
      const state = await this.offlineOutbox.remove(scope, target, id);
      if (!this.owns(generation, scope) || this.target() !== target) return false;
      this.offlineQueueItems = state.items;
      if (state.items.some((entry: OfflineOutboxItem) => entry.id === id)) return false;
      this.cancelDraftTimer();
      this.draft = mergedDraft;
      this.draftRevision = util.generateRandomUUID();
      await this.persistDraft().catch(() => {});
      return true;
    } catch (_) {
      if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable';
      return false;
    }
  }

  async removeOfflineQueueItem(id: string): Promise<void> {
    const item = this.offlineQueueItems.find((entry: OfflineOutboxItem) => entry.id === id);
    if (!item || item.status === 'sending') return;
    const generation = this.generation, scope = this.scope(), target = this.target();
    try {
      const state = await this.offlineOutbox.remove(scope, target, id);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = state.items;
      }
    } catch (_) {
      if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable';
    }
  }

  async toggleOfflineItemAutoSend(id: string, enabled: boolean): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    try {
      await this.offlineOutbox.setAutoSend(scope, target, id, enabled);
      const state = await this.offlineOutbox.loadChat(scope, target);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = state.items;
      }
    } catch (_) {}
  }

  private offlineMessagePath(row: ResourceRow): string {
    return '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/messages';
  }

  canSendOfflineQueuedNow(): boolean {
    if (!this.canSend() || this.demo || !this.selected.id) return false;
    if (['pending', 'unknown'].includes(this.operationState)) return false;
    const msgPath = this.offlineMessagePath(this.selected);
    if (this.operationBlocked(msgPath)) return false;
    if (this.repository?.mutations?.blocked().some((r: MutationRecord) => r.path === msgPath && r.method === 'POST')) return false;
    return true;
  }

  async sendOfflineQueueItemNow(id: string): Promise<boolean> {
    if (!this.connected || this.demo || !this.canSendOfflineQueuedNow()) return false;
    const item = this.offlineQueueItems.find((entry: OfflineOutboxItem) => entry.id === id);
    if (!item || !canManualSendOfflineItem(item, this.connected)) return false;
    const generation = this.generation, scope = this.scope(), target = this.target();
    this.offlineQueueBusy = true;
    try {
      return await this.dispatchOfflineQueueItem(item, this.selected, generation, scope, target);
    } finally {
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueBusy = false;
      }
    }
  }

  private resolveOfflineTargetRow(targetKey: string): ResourceRow | undefined {
    if (this.selected.id && this.target(this.selected) === targetKey) {
      return this.selected;
    }
    try {
      const parsed = JSON.parse(targetKey) as Object;
      if (!Array.isArray(parsed) || parsed.length !== 4) return undefined;
      const kind = typeof parsed[1] === 'string' ? parsed[1] : '';
      const machine = typeof parsed[2] === 'string' ? parsed[2] : '';
      const id = typeof parsed[3] === 'string' ? parsed[3] : '';
      const pool = kind === 'session' ? this.sessions : this.conversations;
      return pool.find((r: ResourceRow) => r.kind === kind && r.machine === machine && r.id === id);
    } catch (_) {
      return undefined;
    }
  }

  private async dispatchOfflineQueueItem(
    item: OfflineOutboxItem,
    row: ResourceRow,
    generation: number,
    scope: string,
    target: string
  ): Promise<boolean> {
    if (!this.connected || this.demo || !this.repository || !this.owns(generation, scope)) return false;
    if (!this.capabilities(row).canSend || Wire.bool(row.data(), 'archived') || Wire.bool(row.data(), 'deleted')) return false;
    if (target === this.target() && (this.decisionBlocksMessage() || !this.canSend() || ['pending', 'unknown'].includes(this.operationState))) return false;

    const repo = this.repository;
    const msgPath = this.offlineMessagePath(row);
    if (this.operationBlocked(msgPath)) return false;
    if (repo.mutations?.blocked().some((r: MutationRecord) => r.path === msgPath && r.method === 'POST')) return false;

    const draftStore = new ChatDraftStore(this.local);
    let draftEntries: ChatOutboxEntry[] = [];
    try {
      draftEntries = await draftStore.list(scope);
    } catch (_) {
      return false;
    }
    if (!this.owns(generation, scope) || !this.connected || this.repository !== repo) return false;
    if (draftEntries.some((entry: ChatOutboxEntry) => entry.target === target && ['pending', 'unknown'].includes(entry.state))) {
      return false;
    }

    const hasFailedAttempt =
      draftEntries.some((entry: ChatOutboxEntry) => entry.id === item.id && entry.state === 'failed') ||
      repo.mutations?.record(item.id)?.state === 'failed';
    const dispatchId = hasFailedAttempt ? util.generateRandomUUID() : item.id;
    if (hasFailedAttempt) {
      await draftStore.discardEchoed(scope, [item.id]).catch(() => {});
      if (this.owns(generation, scope) && this.target() === target) {
        this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry) => entry.id !== item.id);
      }
    }

    const marked = await this.offlineOutbox.markSending(scope, target, item.id);
    if (!marked) return false;
    if (this.owns(generation, scope) && this.target() === target) {
      const midState = await this.offlineOutbox.loadChat(scope, target);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = midState.items;
      }
    }

    let ok = false;
    let unknownOutcome = false;
    let errorCode = '';

    if (target === this.target() && this.selected.id) {
      ok = await this.dispatchMessage(
        repo,
        row,
        item.text,
        [],
        generation,
        scope,
        target,
        undefined,
        '',
        '',
        (): boolean => this.owns(generation, scope) && this.connected && this.target() === target && this.canSend(),
        dispatchId
      );
      if (!ok) {
        errorCode = this.error || (this.lastDispatchUnknown ? 'result_unknown' : 'send_failed');
        unknownOutcome = errorCode === 'pending_action' ? false : this.lastDispatchUnknown;
      }
    } else {
      let dispatched = false;
      try {
        const currentRow = this.sessionRow(row);
        const isAssistant = row.kind === 'conversation' || Wire.bool(currentRow.data(), 'assistant');
        const applySwitch = !isAssistant && (!!Wire.text(Wire.object(currentRow.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(row.data(), 'pending_switch'), 'launcher'));
        dispatched = true;
        await repo.send(
          row,
          item.text,
          dispatchId,
          '',
          [],
          (): boolean => this.owns(generation, scope) && this.connected && this.repository === repo && this.capabilities(row).canSend,
          this.imageLimits(row).requestBytes,
          '',
          '',
          '',
          applySwitch
        );
        ok = true;
      } catch (error) {
        errorCode = error instanceof HttpFailure ? error.code : (error instanceof Error && error.message === 'pending_action' ? 'pending_action' : 'send_failed');
        if (errorCode === 'pending_action') {
          unknownOutcome = false;
        } else {
          unknownOutcome = error instanceof HttpFailure ? (error.resultUnknown || error.resultPending) : dispatched;
        }
      }
    }

    const nextState = await this.offlineOutbox.settleDispatchResult(
      scope,
      target,
      item.id,
      ok ? 'sent' : (unknownOutcome ? 'failed_unknown' : 'failed_pre_dispatch'),
      errorCode
    );
    if (this.owns(generation, scope) && this.target() === target) {
      this.offlineQueueItems = nextState.items;
    }
    return ok;
  }

  async drainAutoSendOfflineQueue(): Promise<void> {
    if (!this.connected || this.demo || !this.profile.id || !this.repository || this.offlineDrainRunning) return;
    const generation = this.generation, scope = this.scope();
    this.offlineDrainRunning = true;
    try {
      const targets = await this.offlineOutbox.listScopeTargets(scope);
      for (let t = 0; t < targets.length; t++) {
        if (!this.owns(generation, scope) || !this.connected) return;
        const target = targets[t];
        const row = this.resolveOfflineTargetRow(target);
        if (!row) continue;
        const state = await this.offlineOutbox.loadChat(scope, target);
        if (!this.owns(generation, scope) || !this.connected) return;
        if (target === this.target()) {
          this.offlineQueueItems = state.items;
          this.offlineQueueOptIn = state.optIn;
        }
        for (let i = 0; i < state.items.length; i++) {
          const item = state.items[i];
          if (!canAutoSendOfflineItem(item)) continue;
          if (!this.owns(generation, scope) || !this.connected) return;
          await this.dispatchOfflineQueueItem(item, row, generation, scope, target);
        }
      }
    } finally {
      this.offlineDrainRunning = false;
    }
  }
}

export const client = new ClientModel();
