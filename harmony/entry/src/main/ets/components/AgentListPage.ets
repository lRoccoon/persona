import { secondaryAction, secondaryActionKey, secondaryActions, secondaryPlacementLayout } from '../core/SecondaryPlacements';
import { ScrollPerfSession } from '../platform/ScrollPerfSession';
import type { SecondaryAction } from '../core/SecondaryPlacements';
import type { NativePlacementActions, UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { SecondaryMenuItems, SecondaryPinned } from './SecondaryPlacementActions';
import { LengthMetrics, SegmentButtonV2ItemOptions } from '@kit.ArkUI';
import { unifiedDataChannel, uniformTypeDescriptor } from '@kit.ArkData';
import { KeyCode } from '@kit.InputKit';
import { extractCrossPanePayloads, RawDropRecord } from '../core/DragDropPayload';
import type { CrossPaneDropPayload } from '../core/DragDropPayload';
import {
  clearBatchItems,
  computeBatchEligibility,
  createBatchSelectionState,
  enterBatchSelection,
  exitBatchSelection,
  reconcileBatchSelection,
  selectAllBatchItems,
  toggleBatchItem
} from '../core/BatchSelection';
import type { BatchDomainItemMeta, BatchSelectionState } from '../core/BatchSelection';
import { BatchSelectionBar } from './BatchSelectionBar';
import type { BatchActionDescriptor } from './BatchSelectionBar';
import { PhoneGroupingGlyph } from './PhoneGroupingGlyph';
import { agentBrand, agentBrandColor, agentBrandGlyph } from '../design/AgentBrand';
import { resolveAgentRowBrand, resolveDriverDisplayTitle } from '../core/DriverDescriptor';
import { IconActions } from '../design/IconActions';
import { util } from '@kit.ArkTS';
import { ClientModel } from '../models/ClientModel';
import { PhoneChatForward } from '../models/PhoneChatForward';
import { AgentDecisionCard, AgentDecisionQueue } from '../models/AgentDecisionQueue';
import { AgentSessionControls } from './SessionTools';
import { AgentWorkspace, AgentWorkspaceGroup, agentGroupingLabels, NEEDS_GROUP } from '../models/AgentWorkspace';
import type { AgentArchiveBatch, AgentEndIntent } from '../models/AgentWorkspace';
import { ProjectAgent, ProjectCatalog, ProjectWorktree } from '../models/ProjectCatalog';
import { AgentFamilyLine, FamilyDisclosureButton } from './AgentFamilyLine';
import { AgentDirectoryRowContent } from './AgentDirectoryRowContent';
import { AgentNeedsYouMark } from './AgentNeedsYouMark';
import { NeedsYouPulseDot, SessionWorkingDot } from './StatusMotionMarks';
import { PersonaEmptyState } from './PersonaEmptyState';
import { PersonaSkeleton } from './PersonaSkeleton';
import { recommendedOptionTitle, interactionToolName } from '../models/InteractionDecision';
import { agentPaneSource } from '../core/AgentListAdapter';
import { herdrTabName } from '../core/SessionNaming';
import { fastTextHash } from '../core/StreamMarkdown';
import { WorktreeChange, WorktreeActions } from '../models/WorktreeActions';
import type { AgentWorktreeCleanup, AgentWorktreeStatus } from '../core/AgentWorktree';
import {
  AGENT_WORKTREE_REMOVE_TRIES,
  AGENT_WORKTREE_REMOVE_POLL_MS,
  shouldForceWorktreeRemove,
  isWorktreeCleanupReady,
  isWorktreeForcePromptCode,
  worktreeCleanupLoss,
  worktreeCleanupOffered,
  worktreeErrorKey
} from '../core/AgentWorktree';
import { AgentRepositoryReclaimRows, AgentRepositoryRows } from './AgentRepositoryRows';
import { AgentTaskGrouping, agentTaskSectionsFor } from '../models/AgentTaskGrouping';
import { AgentTaskSection } from '../models/AgentTaskSections';
import { AgentTaskGroupRows } from './AgentTaskGroupRows';
import { agentFamilySummary, agentRowPreview, agentSortLabelKey, formatDirectoryHubErrorRow, plainPreview, runningSubagents } from '../core/AgentRowPreview';
import type { DirectoryHubErrorEntry } from '../core/AgentRowPreview';
import { ResourceRow, Wire } from '../models/Wire';
import { viewPhase, viewReason, viewStatusKey } from '../models/AgentViews';
import { unavailableSessionSources } from '../models/SessionRelations';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { Tokens } from '../design/Tokens';
import { PhoneStyle } from '../design/PhoneStyle';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { Symbols } from '../design/Symbols';
import { ToolGlyph } from '../design/ToolGlyph';
import { formatCount, formatCountWith } from '../core/LocalePluralize';
import { tr, trError } from '../design/Strings';
import { nativeEnvironment, NativeEnvironment } from '../platform/NativeEnvironment';
import { nativeSheetInset } from '../platform/NativeInsets';
import { DeviceLook, deviceLook } from '../models/DeviceLook';
import { Motion } from '../design/Motion';
import { MotionTokens } from '../core/MotionTokens';
import { Haptics } from '../platform/Haptics';
import { nativeLiveView } from '../platform/NativeLiveView';
import { toastCenter } from '../models/ToastCenter';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { computePersonalAgentEntry, parsePersonalAgentSessionsPage, parsePersonalAgentSources, shouldShowPersonalAgentsHeading } from '../core/PersonalAgents';
import { PersonalAgentsSheet } from './PersonalAgentsSheet';
import { AgentConsoleModeBar } from './PhoneAgentSettingsPage';
import { type AgentConsoleAgentsSegment } from '../core/NativeTemplates';
import { NativeTemplateStore, nativeTemplateStore } from '../platform/NativeTemplateStore';
import { SideUnreadLine } from './SideSessionsViews';
import {
  NeedsYouTimeModel,
  NeedsYouTimePart,
  NeedsYouTimeStrings,
  NeedsYouTimeTone,
  formatNeedsYouTimeLine,
  interactionNeedsYouTime,
  sessionNeedsYouTime
} from '../core/NeedsYouTime';
import {
  CloseSpaceTarget,
  SpaceCloseAgent,
  SpaceClosePreview,
  buildCloseSpacePreviewRequest
} from '../core/CloseSpace';
import type { OccupiedTerminalOffer } from '../core/OccupiedTerminalClose';
import { formatOccupiedTerminalConsequence } from '../core/OccupiedTerminalClose';
import type { JsonObject } from '../core/Domain';
import {
  START_DEFAULTS_ENDPOINT,
  StartDefaultsPolicy,
  formatStartDefaultsSummary,
  parseStartDefaultsPolicy,
  resolveStartDefaults
} from '../core/StartDefaults';
import {
  AgentInteractionTimeCache,
  AgentMachineOptionsIndex,
  AgentPinnedRowIndex,
  AgentVisibleRowsSnapshot,
  buildAgentGroupKey,
  buildAgentMachineOptionsIndex,
  buildAgentPinnedRowIndex,
  buildAgentVisibleRowsSnapshot,
  buildGroupRowKey,
  buildRailAvatarKey,
  buildSelectedIdSet,
  buildSpaceLineKey,
  buildTaskSectionKey,
  classifySessionRowTemplate,
  classifySpaceLineTemplate,
  DEFAULT_INTERACTION_TIME_CACHE_CAPACITY
} from '../core/AgentListRenderCache';

const QUICK_FILTERS: string[] = ['all', 'needsYou', 'unread', 'working', 'backgroundWaiting', 'feishu', 'terminal'];
const QUICK_LABELS: Record<string,string> = { 'all':'all', 'needsYou':'needs_you', 'unread':'agent_group_done', 'working':'working', 'backgroundWaiting':'agent_group_background', 'feishu':'agent_source_lark_group', 'terminal':'terminal' };
const STATE_TOTAL_GROUPS: string[] = ['pinned', NEEDS_GROUP];
const ROW_TIME_REFRESH_MS: number = 30000;
const STATE_LABELS: Record<string, string> = {'pinned': 'agent_group_pinned', 'needs': 'needs_you', 'state/needs': 'needs_you',
  'state/unread': 'agent_group_unread', 'state/awaiting': 'agent_group_awaiting', 'state/working': 'working',
  'state/background': 'agent_group_background', 'state/just_finished': 'agent_group_just_finished',
  'state/waiting': 'agent_group_waiting', 'state/muted': 'agent_group_muted',
  'state/idle': 'agent_group_idle', 'state/offline': 'offline', 'state/error': 'agent_group_error', 'state/done': 'agent_group_done'};

@ObservedV2
class AgentRowPresentation {
  @Trace raw: string = '';
  @Trace lastText: string = '';
  @Trace rootTitle: string = '';
  @Trace relativeKind: string = '';
  @Trace familyKind: string = 'relation_task';
  @Trace familyCount: number = 0;
  @Trace familySummary: string = '';
  @Trace indented: boolean = false;
  @Trace rawStatus: string = '';
  @Trace updatedAt: number = Number.NaN;
  @Trace worktree: string = '';
  @Trace repositoryRoot: string = '';
  @Trace cwd: string = '';
  @Trace machineId: string = '';
  @Trace sessionId: string = '';
  @Trace spaceName: string = '';
  @Trace herdrTabName: string = '';
  @Trace waitTimeModel: NeedsYouTimeModel | undefined = undefined;
  @Trace recentContent: string = '';
  @Trace provider: string = '';
  @Trace brand: string = '';
  @Trace brandGlyph: string = '';
  @Trace status: string = '';
  /** The visible avatar mark from the effective five-phase view; empty for quiet or muted rows. */
  @Trace tone: string = '';
  @Trace muted: boolean = false;
  @Trace subagents: number = 0;
  @Trace place: string = '';
  data: Record<string, Object> = {};
  @Trace metadata: string[] = [];
  @Trace selectionKey: string = '';
  @Trace activity: ProjectAgent | undefined = undefined;
  @Trace activitySource: string = '';
  private activityRaw: string = '';
  prepareActivity(row: ResourceRow, phase: string, stateLabel: string, reason: string): void {
    if (this.activity && this.activityRaw === row.raw && this.activity.row === row &&
      this.activity.stateLabel === stateLabel) return;
    const data = row.readData(), source=agentPaneSource(Wire.text(data,'pane_id'));
    const activity = new ProjectAgent(row, data);
    activity.state = phase === 'done' ? 'unread' : phase;
    activity.stateLabel = stateLabel;
    // The directory row uses these presentation slots for a quiet wait, a question or a just-finished turn.
    activity.rank = phase === 'working' ? (reason === 'background' ? 4 : 3) :
      phase === 'done' ? (reason === 'asks' ? 2 : reason === 'just_finished' ? 5 : 1) :
      phase === 'needs_you' ? 0 : 8;
    this.activity = activity;
    this.activitySource = source === 'feishu' ? 'agent_source_lark_group' : source === 'terminal' ? 'terminal' : '';
    this.activityRaw = row.raw;
  }
}

@ObservedV2
class BoundAgentRow {
  readonly identity: string;
  readonly key: string;
  @Trace bound: BoundRow<ResourceRow>;
  @Trace first: boolean = false;
  @Trace last: boolean = false;
  @Trace presentation: AgentRowPresentation;

  constructor(bound: BoundRow<ResourceRow>) {
    this.identity = bound.identity; this.key = bound.key; this.bound = bound; this.presentation = new AgentRowPresentation();
  }
}

@ObservedV2
class BoundAgentGroup {
  readonly identity: string;
  readonly key: string;
  @Trace value: AgentWorkspaceGroup;
  @Trace rows: BoundAgentRow[] = [];

  constructor(identity: string, key: string, value: AgentWorkspaceGroup) { this.identity = identity; this.key = key; this.value = value; }
}

// Stable virtual-list entries allow collapsed project headers to be created on demand too.
class SpaceListLine {
  readonly kind: string;
  readonly key: string;
  readonly group: BoundAgentGroup;
  readonly row?: BoundAgentRow;
  constructor(kind: string, key: string, group: BoundAgentGroup, row?: BoundAgentRow) {
    this.kind = kind; this.key = key; this.group = group; this.row = row;
  }
}

class BoundAgentFamily {
  readonly group: BoundAgentGroup;
  readonly parent: BoundAgentRow;
  shown: number;
  constructor(group: BoundAgentGroup, parent: BoundAgentRow, shown: number) {
    this.group = group; this.parent = parent; this.shown = shown;
  }
}

interface AgentRowBindingRef {
  readonly bound: BoundRow<ResourceRow>;
  readonly presentation: AgentRowPresentation;
  readonly row: BoundAgentRow;
}

interface AgentRowRenderParam extends AgentRowBindingRef {
  readonly groupId: string;
  readonly depth: number;
  readonly underProject: boolean;
  readonly endOfSurface: boolean;
}

interface AgentActivityRowParam extends AgentRowBindingRef {
  readonly groupId: string;
  readonly endOfSurface: boolean;
  readonly depth: number;
  readonly underProject: boolean;
}

interface AgentRowActionParam {
  readonly row: ResourceRow;
}

interface AgentRowContextParam {
  readonly place: string;
  readonly status: string;
  readonly color: ResourceColor;
}

interface AgentCountParam {
  readonly value: number;
}

interface AgentGroupHeaderParam {
  readonly value: AgentWorkspaceGroup;
}

interface AgentQuietProjectParam {
  readonly group: BoundAgentGroup;
  readonly first: boolean;
  readonly last: boolean;
}

interface AgentGroupOverflowParam {
  readonly value: AgentWorkspaceGroup;
  readonly quiet: boolean;
  readonly lastQuiet: boolean;
}

interface WorktreeCleanupConfirmParam {
  readonly label: string;
  readonly danger: boolean;
  readonly ready: boolean;
  readonly onConfirm: () => void;
}

/** The state mark on an Agent's avatar: Needs you breathes unless Reduce Motion is on. */
@ComponentV2
struct AgentStateMark {
  @Param tone: string = '';
  @Param breathing: boolean = false;
  @Local faded: boolean = false;

  @Monitor('breathing') breathingChanged(): void { this.syncBreath(); }
  private syncBreath(): void {
    if (this.breathing && !this.faded) {
      this.getUIContext().animateTo({ duration: Tokens.breath, iterations: -1, playMode: PlayMode.Alternate, curve: Curve.EaseInOut },
        () => { this.faded = true; });
    } else if (!this.breathing && this.faded) this.getUIContext().animateTo({ duration: 0 }, () => { this.faded = false; });
  }
  private fill(): ResourceColor {
    if (this.tone === 'needs_you') return Colors.needs;
    if (this.tone === 'done') return Colors.unread;
    if (this.tone === 'error') return Colors.danger;
    return Colors.working;
  }

  build() {
    if (this.tone === 'background') {
      SymbolGlyph(Symbols.waiting).fontSize(String(Tokens.stateMark) + 'vp').fontColor([Colors.working])
        .width(Tokens.stateMark).height(Tokens.stateMark).backgroundColor(Colors.canvas).borderRadius(Tokens.stateMark / 2)
    } else {
      Circle().width(Tokens.stateMark).height(Tokens.stateMark).fill(this.fill())
        .stroke(Colors.canvas).strokeWidth(Tokens.stateMarkRing)
        .opacity(this.faded ? Tokens.breathFloor : 1).onAppear(() => this.syncBreath())
    }
  }
}

@ComponentV2
export struct AgentListPage {
  @Require @Param model: ClientModel;
  @Param placementFormFactor: UIPlacementFormFactor = 'compact';
  @Event onNewAgent: () => void = () => {};
  @Param showsNewAgent: boolean = false;
  @Local private agentFiltersRevealed: boolean = false;
  @Param rail: boolean = false;
  @Param compactRoot: boolean = false;
  @Param readingDetail: boolean = false;
  @Param active: boolean = true;
  @Param retainWorkspace: boolean = false;
  private editingAdmission: (() => boolean) | undefined;
  @Param selectedRow: ResourceRow = new ResourceRow();
  @Param selectionVisible: boolean = true;
  @Local refreshing: boolean = false;
  @Local environment: NativeEnvironment = nativeEnvironment;
  @Event onOpen: (row: ResourceRow) => void = () => {};
  @Event onOpenUnreadSide: (parentRow: ResourceRow, sideKey: string) => void = () => {};
  @Event onOpenTodo: (row: ResourceRow) => void = () => {};
  @Event onRepositoryOpen: (kind:string,key:string) => void = () => {};
  @Event onRepositoryChanged: (tree:ProjectWorktree,change:WorktreeChange) => void = () => {};
  @Event onSearchMode: (editing: boolean) => void = (_editing: boolean) => {};
  @Param dismissSearchRevision: number = 0;
  @Param closeSpaceDismissRevision: number = 0;
  @Param keyboardCommand: string = '';
  @Param keyboardSeq: number = 0;
  @Event onCloseSpaceOpenChange: (open: boolean) => void = () => {};
  @Event onOpenTerminals: () => void = () => {};
  @Event onDropPayloadOnAgent: (row: ResourceRow, payload: CrossPaneDropPayload) => void = () => {};
  @Event onVisible: (row: ResourceRow, ratio: number) => void = () => {};
  @Param forwardState?: PhoneChatForward = undefined;
  @Event onForwardNewAgent: () => void = () => {};
  @Param workspace: AgentWorkspace = new AgentWorkspace();
  @Param projectCatalog: ProjectCatalog = new ProjectCatalog();
  @Param taskGrouping: AgentTaskGrouping = new AgentTaskGrouping();
  @Param externalSearchControls:boolean = false;
  @Local private dropTargetAgentKey: string = '';
  @Local private batchSelection: BatchSelectionState = createBatchSelectionState();
  @Local private batchBusy: boolean = false;
  @Local private pinnedReordering: boolean = false;
  @Local private shiftHeld: boolean = false;
  @Local private focusedRowIndex: number = -1;
  @Local private startDefaultsPolicy: StartDefaultsPolicy | undefined = undefined;
  private startDefaultsScope: string = '';
  private startDefaultsPendingScope: string = '';
  private startDefaultsLoadSeq: number = 0;
  private searchInputFocused: boolean = false;
  private renameTitleInputFocused: boolean = false;
  private renameTabInputFocused: boolean = false;
  private boundFamilies: Set<string> = new Set<string>();
  private familyGroups: Map<string, BoundAgentFamily[]> = new Map();
  @Local taskRowsByKey: Map<string,BoundAgentRow> = new Map();
  @Local look: DeviceLook = deviceLook;
  @Local private templateStore: NativeTemplateStore = nativeTemplateStore;
  @Local private consoleMode: AgentConsoleAgentsSegment = 'running';
  @Computed get displayedAgentStyle():string {
    if(this.look.agentDisplay==='list')return 'list';
    return this.model.style==='beautiful'?'beautiful':this.look.agentDisplay;
  }
  @Monitor('displayedAgentStyle') displayChanged():void {
    this.workspace.setCompactDisplay(this.displayedAgentStyle==='list');
  }
  @Monitor('templateStore.enabled') nativeTemplateConsoleChanged(): void {
    this.workspace.setRunningTerminalOnly(this.templateStore.agentsConsole && !this.externalSearchControls);
    if (!this.templateStore.agentsConsole) this.consoleMode = 'running';
  }
  @Local groupBindings: BoundAgentGroup[] = [];
  @Local railBindings: BoundAgentRow[] = [];
  @Local mixedMachines: boolean = false;
  @Local listWidth:number=0;
  @Local private quickViewportWidth: number = 0;
  @Local private quickContentWidth: number = 0;
  @Computed get isCompact(): boolean { return this.environment.isCompactSlab || Tokens.isCompactWidth(this.listWidth); }
  private narrowRow():boolean { return this.listWidth>0 && this.listWidth<252*Math.min(this.environment.fontScale,Tokens.interfaceScaleFor(15)); }
  @Param decisions: AgentDecisionQueue = new AgentDecisionQueue();
  private stopDecisionEvents: (()=>void) | undefined;
  private decisionQueued: number = -1;
  private reloadDecisions(): void {
    clearTimeout(this.decisionQueued);
    if (this.externalSearchControls || !this.active || this.rail || !this.compactRoot) return;
    const owner = this.model;
    this.decisionQueued=setTimeout(() => this.decisions.reload(owner).then(() => {
      if (this.active && this.model === owner) this.workspace.updateSupervisorCards(owner,this.decisions);
    }).catch(() => {}),50);
  }
  private retireDecisions(): void {
    clearTimeout(this.decisionQueued);
    if (this.externalSearchControls) return;
    this.decisions.clear(); this.workspace.updateSupervisorCards(this.model);
  }

  @Local searchOpen: boolean = false;
  @Local searchEditing: boolean = false;
  @Local pageOriginY: number = -1;
  @Local private pressedChoiceKey: string = '';
  private searchField: SearchController = new SearchController();
  private quickScroller: Scroller = new Scroller();
  private agentScroller: Scroller = new Scroller();
  private pullY: number = -1;
  private pullX: number = 0;
  private revealedDuringPull: boolean = false;
  private focusSearch: boolean = false;
  private focusTimer: number = -1;
  @Local mixedHubs: boolean = false;
  /** Row times read this, so they move on every 30 s while the list is on screen. */
  @Local clock: number = Date.now();
  private clockTimer: number = -1;
  private spaceLineCache: Map<string, SpaceListLine> = new Map();
  private interactionTimeCache: AgentInteractionTimeCache<NeedsYouTimeModel | undefined> =
    new AgentInteractionTimeCache<NeedsYouTimeModel | undefined>(DEFAULT_INTERACTION_TIME_CACHE_CAPACITY);
  private listMoving: boolean = false;
  private directoryPending: boolean = false;
  private bindingsPending: boolean = false;
  private rowVisibility: Map<string, number> = new Map();
  private rowBindingOwner: Object | undefined;
  private rowBindingScope: string = '';
  private groupBindingSequence: number = 0;
  @Local editorOpen: boolean = false;
  @Local private accessOpen: boolean = false;
  @Local private accessRow: ResourceRow | undefined = undefined;
  @Local editingRow: ResourceRow | undefined;
  @Local renameTitle: string = '';
  @Local renameTab: string = '';
  @Local filterSheetOpen: boolean = false;
  @Local filterInset: number = 0;
  @Local personalAgentCount: number = 0;
  @Local personalAgentsSheetOpen: boolean = false;
  @Local private needsTimeNow: number = Date.now();
  private needsTickTimer: number = -1;
  @Local private closeSpaceOpen: boolean = false;
  @Local private closeSpaceTarget: CloseSpaceTarget | null = null;
  @Local private closeSpacePreview: SpaceClosePreview | null = null;
  @Local private closeSpaceLoading: boolean = false;
  @Local private closeSpaceClosing: boolean = false;
  @Local private closeSpaceError: string = '';
  private closeSpaceEpoch: number = 0;
  @Local private wtCleanupIntent: AgentEndIntent | undefined = undefined;
  @Local private wtCleanupForce: AgentWorktreeStatus | undefined = undefined;
  @Local private wtCleanupOpen: boolean = false;
  @Local private wtCleanupStep: number = 0;
  @Local private wtCleanupRow: ResourceRow | undefined = undefined;
  @Local private wtCleanupAction: 'close' | 'delete' = 'close';
  @Local private wtCleanupStatus: AgentWorktreeStatus | undefined = undefined;
  @Local private wtCleanupRemove: boolean = false;
  @Local private wtCleanupDeleteBranch: boolean = false;
  @Local private wtCleanupConfirmedLoss: boolean = false;
  @Local private wtCleanupBusy: boolean = false;
  @Local private wtCleanupError: string = '';
  @Local private wtCleanupSessionEnded: boolean = false;
  @Local private wtCleanupOccupiedOffer: OccupiedTerminalOffer | undefined = undefined;
  private personalAgentSerial: number = 0;
  private filterReady: boolean = false;
  private filterNodeId: string = 'agents.filters.' + util.generateRandomUUID();

  @Monitor('environment.safeBottomPx') filterBoundaryChanged(): void { this.measureFilters(); }
  private measureFilters(): void {
    if (!this.filterReady) return;
    const value = nativeSheetInset(this.getUIContext(), this.filterNodeId, this.environment.safeBottomPx);
    if (Math.abs(value - this.filterInset) > 0.1) this.filterInset = value;
  }

  private readonly listScrollPerf: ScrollPerfSession = new ScrollPerfSession('agents');
  private readonly railScrollPerf: ScrollPerfSession = new ScrollPerfSession('agents_rail');

  aboutToAppear(): void {
    this.rememberSelectedMachine();
    this.workspace.setCompactDisplay(this.displayedAgentStyle==='list');
    this.workspace.setRunningTerminalOnly(this.templateStore.agentsConsole && !this.externalSearchControls);
    this.stopDecisionEvents=this.model.observeEvents((_payload:string, type:string) => {
      if (['interaction','interactions','interaction_resolved'].includes(type)) this.reloadDecisions();
      if (['todo','assistant_feed'].includes(type) && ['todo','direction'].includes(this.workspace.groupingMode)) this.refreshGroupingSupport();
    });
    this.reloadDecisions(); this.syncRowBindings(); if (this.rail) this.syncRailBindings(); if (this.active) { this.activateWorkspace(); this.startClock(); }
    this.refreshPersonalAgents().catch(() => undefined);
    this.needsTimeNow = Date.now();
    if (this.needsTickTimer === -1) {
      this.needsTickTimer = setInterval(() => { this.needsTimeNow = Date.now(); }, 60000);
    }
  }
  private setAgentInputFocus(kind: 'search' | 'rename_title' | 'rename_tab', focused: boolean): void {
    const prev = kind === 'search' ? this.searchInputFocused : kind === 'rename_title' ? this.renameTitleInputFocused : this.renameTabInputFocused;
    if (prev === focused) return;
    if (kind === 'search') this.searchInputFocused = focused;
    else if (kind === 'rename_title') this.renameTitleInputFocused = focused;
    else this.renameTabInputFocused = focused;
    if (focused) this.environment.enterTextInput();
    else this.environment.leaveTextInput();
  }

  aboutToDisappear(): void { this.listScrollPerf.dispose(); this.railScrollPerf.dispose(); this.cancelSessionEnd(); this.pinnedReordering = false; this.setAgentInputFocus('search', false); this.setAgentInputFocus('rename_title', false); this.setAgentInputFocus('rename_tab', false); this.shiftHeld = false; if (this.needsTickTimer !== -1) { clearInterval(this.needsTickTimer); this.needsTickTimer = -1; } this.listMoving = false; this.directoryPending = false; this.bindingsPending = false; this.stopClock(); this.interactionTimeCache.clear(); if (!this.externalSearchControls) this.taskGrouping.clear(); this.stopDecisionEvents?.(); this.retireDecisions(); this.resetSearchReveal(); this.editorOpen = false; this.filterSheetOpen = false; this.personalAgentsSheetOpen = false; this.accessOpen = false; this.accessRow = undefined; this.closeSpaceOpen = false; this.closeSpaceTarget = null; this.closeSpacePreview = null; this.closeSpaceEpoch++; this.startDefaultsLoadSeq++; this.startDefaultsPendingScope = ''; this.startDefaultsPolicy = undefined; this.startDefaultsScope = ''; this.editingAdmission = undefined; this.workspace.revokeRowActions(); if (!this.retainWorkspace) this.workspace.hide(); }

  private startClock(): void {
    this.clock = Date.now();
    if (this.clockTimer === -1) this.clockTimer = setInterval(() => { this.clock = Date.now(); }, ROW_TIME_REFRESH_MS);
  }
  private stopClock(): void { if (this.clockTimer !== -1) { clearInterval(this.clockTimer); this.clockTimer = -1; } }

  @Monitor('active') visibleChanged(): void { if (!this.active) { this.cancelSessionEnd(); this.pinnedReordering = false; this.listMoving=false; this.directoryPending=false; this.bindingsPending=false; } if (this.active) this.startClock(); else this.stopClock(); if (this.active) { this.reloadDecisions(); this.refreshPersonalAgents().catch(() => undefined); } else this.retireDecisions(); if (!this.active) { this.resetSearchReveal(); this.editorOpen = false; this.filterSheetOpen = false; this.personalAgentsSheetOpen = false; this.accessOpen = false; this.accessRow = undefined; this.editingRow = undefined; this.editingAdmission = undefined; this.workspace.revokeRowActions(); if (!this.retainWorkspace) this.workspace.hide(); } else this.activateWorkspace(); }
  @Monitor('model.forgottenEpoch') forgottenChanged(): void { this.cancelSessionEnd(); this.retireDecisions(); this.reloadDecisions(); this.workspace.forgetHub(this.model.forgottenProfile); if (this.editingRow?.group === this.model.forgottenProfile) { this.editorOpen = false; this.editingRow = undefined; this.editingAdmission = undefined; } }
  @Monitor('model.profile') profileChanged(): void { this.cancelSessionEnd(); this.pinnedReordering = false; this.interactionTimeCache.clear(); this.taskGrouping.clear(); this.retireDecisions(); this.reloadDecisions(); this.resetSearchReveal(); this.editorOpen = false; this.personalAgentsSheetOpen = false; this.accessOpen = false; this.accessRow = undefined; this.personalAgentCount = 0; this.editingAdmission = undefined; this.syncRowBindings(); if (!this.active) return; this.activateWorkspace(); this.refreshPersonalAgents().catch(() => undefined); }
  @Monitor('selectedRow') externalSelectionChanged(): void { this.workspace.selectExternal(this.selectedRow); }
  @Monitor('model.directorySessions', 'model.directoryReady') directoryChanged(): void { if (this.active && !this.listMoving) this.reloadDecisions(); }
  @Computed get machineRosterKey(): string {
    // Ignore metrics and last_seen updates. A reachability change also invalidates cached child activity.
    const machines = this.model.directoryReady ? this.model.directoryMachines : this.model.machines;
    return JSON.stringify([machines.map((row: ResourceRow) => [row.group, row.manager, row.id, row.title, row.state]),
      unavailableSessionSources(this.model.directoryOwners())]);
  }
  @Monitor('model.directorySessions', 'model.directoryReady', 'model.sessionsReady', 'model.sessions', 'machineRosterKey', 'model.showBotmux', 'model.showBotmuxSupported')
  catalogChanged(): void {
    this.checkSessionEnd();
    if (!this.active) return;
    if (this.listMoving) { this.directoryPending = true; return; }
    this.workspace.update(this.model, this.readingDetail);
    this.workspace.selectExternal(this.selectedRow);
  }
  @Monitor('model.selected') selectionChanged(): void {
    if (this.active && this.workspace.isBoundTo(this.model)) this.workspace.syncSelected(this.model);
  }
  @Monitor('model.features') featuresChanged(): void {
    if (!this.active) return; this.workspace.update(this.model, this.readingDetail);
    this.refreshGroupingSupport();
    this.workspace.refresh(this.model).catch(() => undefined);
  }
  @Computed get sessionEndAdmitted(): boolean {
    const signal = this.workspace.sessionEndSignal;
    const intent = this.wtCleanupIntent;
    return signal >= 0 && (!intent || this.sessionEndCurrent(intent, this.wtCleanupBusy || this.wtCleanupSessionEnded));
  }
  @Monitor('sessionEndAdmitted') sessionEndChanged(): void { this.checkSessionEnd(); }
  @Monitor('model.connected') connectionChanged(): void {
    this.cancelSessionEnd();
    this.reloadDecisions(); if (!this.active) return; this.workspace.update(this.model, this.readingDetail);
    if (this.model.connected) { this.refreshGroupingSupport(); this.workspace.refresh(this.model).catch(() => undefined); this.refreshPersonalAgents().catch(() => undefined); }
  }
  @Monitor('workspace.groups', 'workspace.groupingMode') rowsChanged(): void {
    if (!this.active) return;
    if (this.listMoving) this.bindingsPending = true;
    else this.syncRowBindings();
  }
  private finishListScroll(): void {
    this.listMoving = false;
    const directory = this.directoryPending, bindings = this.bindingsPending;
    this.directoryPending = false; this.bindingsPending = false;
    if (!this.active) return;
    if (directory) { this.reloadDecisions(); this.catalogChanged(); }
    else if (bindings) this.syncRowBindings();
  }
  @Monitor('rail', 'groupBindings', 'workspace.unpinnedRows') railBindingsChanged(): void { this.syncRailBindings(); }
  @Monitor('readingDetail') detailChanged(): void { this.workspace.setReadingDetail(this.readingDetail); }
  @Monitor('dismissSearchRevision') dismissSearchRequested(): void {
    this.focusSearch = false;
    this.searchField.stopEditing();
    this.workspace.setSearch('');
    this.searchOpen = false;
    this.setSearchEditing(false);
  }

  private syncRailBindings(): void {
    if (!this.rail) {
      if (this.railBindings.length) this.railBindings = [];
      return;
    }
    const result: BoundAgentRow[] = [];
    const seen = new Set<string>();
    const groupSet = new Set<BoundAgentRow>();
    for (const group of this.groupBindings) {
      for (const rowBinding of group.rows) {
        groupSet.add(rowBinding);
        const key = rowBinding.bound.value.key();
        if (!seen.has(key)) {
          seen.add(key);
          result.push(rowBinding);
        }
      }
    }
    const extraRows: ResourceRow[] = [];
    const unpinned = this.workspace.unpinnedRows || [];
    for (const row of unpinned) {
      if (row.kind !== 'session') continue;
      const key = row.key();
      if (!seen.has(key)) {
        seen.add(key);
        extraRows.push(row);
      }
    }
    if (extraRows.length) {
      const scope = JSON.stringify([this.model.scope(), this.model.profile.id, this.model.profile.manager]);
      const prior = this.railBindings.filter((item: BoundAgentRow) => !groupSet.has(item));
      const bound = reconcileBoundRows(prior.map((item: BoundAgentRow) => item.bound), extraRows,
        (row: ResourceRow) => row.key(), this.model, this.model, scope, scope);
      for (const item of this.bindAgentRows(prior, bound, true)) result.push(item);
    }
    this.railBindings = result;
  }

  private refreshGroupingSupport(): void {
    if (!this.active) return;
    const client=this.model, scope=client.scope(), generation=client.connectionGeneration();
    this.taskGrouping.refresh(client).then(() => {
      if (this.active && this.model === client && client.owns(generation,scope) && this.workspace.isBoundTo(client))
        this.workspace.updateGroupingSupport(this.taskGrouping.supportsTodos,this.taskGrouping.supportsDirections);
    }).catch(() => {});
    if (this.startDefaultsScope && this.startDefaultsScope !== scope) {
      this.startDefaultsPolicy = undefined;
      this.startDefaultsScope = '';
      this.startDefaultsPendingScope = '';
      this.startDefaultsLoadSeq++;
    }
    if (client.connected && !client.demo && this.startDefaultsScope !== scope && this.startDefaultsPendingScope !== scope) {
      this.startDefaultsPendingScope = scope;
      const seq = ++this.startDefaultsLoadSeq;
      client.repo().call(START_DEFAULTS_ENDPOINT).then((raw: Record<string, Object>) => {
        if (this.active && this.startDefaultsLoadSeq === seq && this.model === client && client.owns(generation, scope)) {
          this.startDefaultsPolicy = parseStartDefaultsPolicy(raw as Object as JsonObject);
          this.startDefaultsScope = scope;
        }
      }).catch(() => {
        // Keep retry available on subsequent refreshes.
      }).finally(() => {
        if (this.startDefaultsPendingScope === scope && this.startDefaultsLoadSeq === seq) {
          this.startDefaultsPendingScope = '';
        }
      });
    }
  }

  private activeStartDefaultsSummary(): string {
    if (!this.startDefaultsPolicy || !this.startDefaultsPolicy.rules.length) return '';
    const mode = this.workspace.groupingMode;
    if (mode !== 'direction' && mode !== 'repo') return '';
    const selectedData = this.selectedRow.key() ? this.selectedRow.readData() : Wire.record(null);
    let directionId = Wire.text(selectedData, 'direction_id', Wire.text(selectedData, 'direction'));
    let projectSlug = Wire.text(selectedData, 'project', Wire.text(selectedData, 'project_slug'));
    if (!directionId && mode === 'direction' && this.taskGrouping.directions.length > 0) {
      const firstDir = this.taskGrouping.directions[0];
      directionId = Wire.text(firstDir, 'id');
      if (!projectSlug) projectSlug = Wire.text(firstDir, 'project');
    }
    if (!projectSlug && mode === 'repo' && this.workspace.unpinnedRows.length > 0) {
      const firstData = this.workspace.unpinnedRows[0].readData();
      projectSlug = Wire.text(firstData, 'project', Wire.text(firstData, 'project_slug'));
    }
    if (!directionId && !projectSlug) return '';
    const resolved = resolveStartDefaults(this.startDefaultsPolicy, {
      supervisor: '',
      role: 'worker',
      readonly: false,
      direction: directionId,
      project: projectSlug
    });
    if (resolved.scope === 'none' || resolved.scope === 'global') return '';
    const detail = formatStartDefaultsSummary(resolved);
    if (!detail) return '';
    return tr('start_defaults_context_summary').replace('{value}', detail);
  }
  private activateWorkspace(): void {
    if (this.externalSearchControls) { this.syncRowBindings(); return; }
    this.refreshGroupingSupport();
    if (this.workspace.isBoundTo(this.model)) {
      this.workspace.update(this.model, this.readingDetail);
      this.workspace.selectExternal(this.selectedRow);
      this.syncRowBindings();
      return;
    }
    this.workspace.open(this.model, this.readingDetail).then(() => {
      if (!this.active || !this.workspace.isBoundTo(this.model)) return;
      this.workspace.updateGroupingSupport(this.taskGrouping.supportsTodos,this.taskGrouping.supportsDirections);
      this.workspace.selectExternal(this.selectedRow); this.syncRowBindings();
    }).catch(() => undefined);
  }

  // A disclosure changes membership inside existing groups. Directory/owner changes still use the full bind.
  @Monitor('workspace.expandedFamilies') familyDisclosureChanged(): void { if (this.active) this.syncFamilyBindings(); }
  private syncFamilyBindings(): void {
    const open = this.workspace.expandedFamilies;
    const changed: string[] = [];
    for (const key of open) if (!this.boundFamilies.has(key)) changed.push(key);
    for (const key of this.boundFamilies) if (!open.has(key)) changed.push(key);
    this.boundFamilies = open;
    let changedGroup = false;
    const scope = this.rowBindingScope;
    const newTaskRows: ResourceRow[] = [];
    for (const key of changed) {
      for (const family of this.familyGroups.get(key) || []) {
        const group = family.group, parent = family.parent, index = group.rows.indexOf(parent);
        if (index < 0) continue;
        const children = this.workspace.expandedChildren(parent.bound.value);
        const bound = reconcileBoundRows([], children, (row: ResourceRow) => row.key(), undefined, this.model, '', scope);
        const added = this.bindAgentRows([], bound, true);
        const atEnd = index + 1 + family.shown === group.rows.length;
        parent.last = atEnd && !added.length;
        added.forEach((item: BoundAgentRow, i: number) => {
          item.first = false; item.last = atEnd && i === added.length - 1;
        });
        group.rows = group.rows.slice(0,index + 1).concat(added,group.rows.slice(index + 1 + family.shown));
        family.shown = added.length;
        changedGroup = true;
      }
      const task = this.taskRowsByKey.get(key);
      if (task && open.has(key)) {
        for (const child of this.workspace.expandedChildren(task.bound.value)) {
          if (!this.taskRowsByKey.has(child.key())) newTaskRows.push(child);
        }
      }
    }
    if (newTaskRows.length) {
      const rows = reconcileBoundRows([], newTaskRows, (row: ResourceRow) => row.key(), this.model, this.model, scope, scope);
      for (const item of this.bindAgentRows([], rows, true)) this.taskRowsByKey.set(item.bound.value.key(), item);
    }
    if (changedGroup && this.rail) this.syncRailBindings();
  }

  private syncRowBindings(): void {
    const groups = this.workspace.groups;
    const displayedByGroup = groups.map((group: AgentWorkspaceGroup): ResourceRow[] => this.workspace.displayRows(group));
    let first: ResourceRow | undefined;
    let mixedMachines = false;
    let mixedHubs = false;
    for (const rows of displayedByGroup) {
      if (mixedHubs) break;
      for (const row of rows) {
        if (!first) first = row;
        if (row.group !== first.group) { mixedHubs = true; mixedMachines = true; break; }
        if (row.manager !== first.manager || row.machine !== first.machine) mixedMachines = true;
      }
    }
    this.mixedMachines = mixedMachines;
    this.mixedHubs = mixedHubs;
    const scope = JSON.stringify([this.model.scope(), this.model.profile.id, this.model.profile.manager]);
    const sameOwnerScope = this.rowBindingOwner === this.model && this.rowBindingScope === scope;
    const previous = sameOwnerScope ? this.groupBindings : [];
    const available = new Map<string, BoundAgentGroup[]>();
    previous.forEach((binding: BoundAgentGroup) => {
      const bindings = available.get(binding.identity) || [];
      bindings.push(binding);
      available.set(binding.identity, bindings);
    });
    const occurrences = new Map<string, number>(), next: BoundAgentGroup[] = [];
    groups.forEach((group: AgentWorkspaceGroup, index: number) => {
      const displayed = displayedByGroup[index];
      const occurrence = occurrences.get(group.id) || 0;
      occurrences.set(group.id, occurrence + 1);
      const identity = JSON.stringify([group.id, occurrence]);
      const matches = available.get(identity);
      const existing = matches && matches.length ? matches.shift() : undefined;
      let binding: BoundAgentGroup;
      if (existing) {
        binding = existing; binding.value = group;
        const groupRows = reconcileBoundRows(binding.rows.map((rowBinding: BoundAgentRow) => rowBinding.bound), displayed,
          (row: ResourceRow) => row.key(), this.model, this.model, scope, scope);
        binding.rows = this.bindAgentRows(binding.rows, groupRows, true);
      } else {
        this.groupBindingSequence++;
        binding = new BoundAgentGroup(identity, 'agent-group-binding.' + String(this.groupBindingSequence), group);
        const groupRows = reconcileBoundRows([], displayed, (row: ResourceRow) => row.key(), undefined, this.model, '', scope);
        binding.rows = this.bindAgentRows([], groupRows, true);
      }
      next.push(binding);
    });
    this.familyGroups = new Map();
    for (const group of next) {
      if (group.value.id === 'state/needs' && this.workspace.groupingMode !== 'state') continue;
      for (const item of group.rows) {
        if (!item.presentation.familySummary) continue;
        const key = item.bound.value.key();
        const matches = this.familyGroups.get(key);
        const family = new BoundAgentFamily(group, item, this.workspace.expandedChildren(item.bound.value).length);
        if (matches) matches.push(family);
        else this.familyGroups.set(key, [family]);
      }
    }
    this.boundFamilies = this.workspace.expandedFamilies;
    this.groupBindings = next;
    if (this.workspace.groupingMode === 'todo' || this.workspace.groupingMode === 'direction') {
      const prior = sameOwnerScope ? Array.from(this.taskRowsByKey.values()) : [];
      const sessions = this.workspace.unpinnedRows.flatMap((row: ResourceRow): ResourceRow[] => [row, ...this.workspace.expandedChildren(row)]);
      const taskRows = reconcileBoundRows(prior.map((binding:BoundAgentRow)=>binding.bound),sessions,
        (row:ResourceRow)=>row.key(),sameOwnerScope ? this.model : undefined,this.model,scope,scope);
      const mapped = new Map<string,BoundAgentRow>();
      for (const binding of this.bindAgentRows(prior,taskRows,true)) mapped.set(binding.bound.value.key(),binding);
      this.taskRowsByKey = mapped;
    } else if (this.taskRowsByKey?.size) this.taskRowsByKey = new Map();
    this.rowBindingOwner = this.model; this.rowBindingScope = scope;
    if (this.batchSelection?.active) {
      this.batchSelection = reconcileBatchSelection(this.batchSelection, this.visibleAgentIds());
    }
  }

  private bindAgentRows(current: BoundAgentRow[], rows: BoundRow<ResourceRow>[], project: boolean): BoundAgentRow[] {
    const available = new Map<string, BoundAgentRow>();
    current.forEach((binding: BoundAgentRow) => available.set(binding.identity, binding));
    const result: BoundAgentRow[] = [];
    rows.forEach((bound: BoundRow<ResourceRow>, index: number) => {
      let binding = available.get(bound.identity);
      if (binding) { available.delete(bound.identity); binding.bound = bound; }
      else binding = new BoundAgentRow(bound);
      binding.first = index === 0; binding.last = index === rows.length - 1;
      if (project) this.updateAgentRowPresentation(binding.presentation, bound.value);
      result.push(binding);
    });
    return result;
  }

  private updateAgentRowPresentation(presentation: AgentRowPresentation, row: ResourceRow): void {
    if (presentation.raw !== row.raw) {
      const data = Wire.parse(row.raw);
      presentation.raw = row.raw; presentation.data = data;
      presentation.lastText = Wire.text(data, 'last_text');
      const resolvedBrand = resolveAgentRowBrand(data);
      presentation.brand = resolvedBrand.brand;
      presentation.provider = resolvedBrand.provider;
      presentation.brandGlyph = resolvedBrand.glyph;
      presentation.rawStatus = Wire.text(data, 'status');
      presentation.updatedAt = Date.parse(Wire.text(data, 'updated_at'));
      presentation.worktree = Wire.text(data, 'worktree');
      presentation.repositoryRoot = Wire.text(data, 'repo_root');
      presentation.cwd = Wire.text(data, 'cwd');
      presentation.machineId = Wire.text(data, 'machine_id');
      presentation.sessionId = Wire.text(data, 'session_id');
      presentation.spaceName = Wire.text(data, 'space_name');
      presentation.herdrTabName = herdrTabName(data);
      presentation.waitTimeModel = sessionNeedsYouTime(data);
    }
    const root = this.workspace.relations.root(row), kids = this.workspace.foldedChildren(row);
    presentation.rootTitle = root ? ((this.model.directoryOwnerFor(root)?.useHerdrTabName ?? this.model.useHerdrTabName) ? herdrTabName(root.readData()) : '') || root.title || tr('agent_untitled') : '';
    presentation.relativeKind = root ? this.workspace.relations.kind(row) : '';
    presentation.indented = !!root && !this.workspace.isPinned(row);
    presentation.familySummary = '';
    presentation.familyCount = kids.length;
    if (kids.length) {
      const sides = kids.filter(child => this.workspace.relations.kind(child) === 'side').length;
      presentation.familyKind = !sides ? 'relation_task' : sides === kids.length ? 'relation_side' : 'relation_related';
      const needs = kids.filter(child => viewPhase(this.workspace.sessionDisplayView(child)) === 'needs_you').length;
      const running = kids.filter(child => viewPhase(this.workspace.sessionDisplayView(child)) === 'working').length;
      presentation.familySummary = agentFamilySummary(sides, kids.length - sides, needs, running, tr);
    }
    // A folded family also shows the state of its children, as the core sorts it and the Needs you section lists it.
    const view = this.workspace.familyView(row);
    const phase = viewPhase(view);
    const state = viewStatusKey(view);
    if (this.compactRoot && !this.rail || this.workspace?.groupingMode === 'app' || this.workspace?.groupingMode === 'recent') {
      presentation.prepareActivity(row, phase, state, viewReason(view));
    }
    const muted = this.workspace.isMuted(row);
    const content = agentRowPreview(presentation.data, viewReason(view) === 'asks' ? 'idle' : phase, muted, Date.now(), tr) || plainPreview(row.detail);
    const machineId = row.machine || presentation.machineId;
    const sessionId = row.session || presentation.sessionId || row.id;
    const path = row.path || presentation.worktree || presentation.repositoryRoot || presentation.cwd;
    const owner = this.model.directoryOwnerFor(row);
    const machine = machineId ? owner?.machineName(machineId) || machineId : '';
    // The Hub name, never its manager ID: primary screens show names (DESIGN_SYSTEM 5.6).
    const hub = this.model.groupName(row);
    const shortPath = path ? this.model.shortPath(path) : '';
    presentation.status = state;
    presentation.muted = muted;
    presentation.tone = phase === 'needs_you' || phase === 'error' ? phase : muted || phase === 'idle' ? '' :
      phase === 'working' && viewReason(view) === 'background' ? 'background' : phase;
    presentation.subagents = runningSubagents(presentation.data);
    presentation.recentContent = content;
    presentation.place = [this.mixedHubs ? hub : '', machine].filter((value: string) => !!value).join(' · ');
    const previous = presentation.metadata;
    if (previous[0] !== hub || previous[1] !== machine || previous[2] !== shortPath || previous[3] !== state || previous[4] !== content) {
      presentation.metadata = [hub, machine, shortPath, state, content];
    }
    presentation.selectionKey = JSON.stringify(row.group ? [row.group, row.kind, row.manager, machineId, sessionId] : [row.kind, row.manager, machineId, sessionId]);
  }

  /** All, the states that have agents now, and the chosen one while it empties so it can be left (as iOS). */


  /** Folding a group, a family or the idle rows taps, as iOS. */
  private toggleGroup(id: string): void { Haptics.tap(); this.workspace.toggleFold(id); }
  private toggleFamilyRow(row: ResourceRow): void { Haptics.tap(); this.workspace.toggleFamily(row); }
  private toggleIdle(id: string): void { Haptics.tap(); if (id === 'state/idle') this.workspace.toggleFold(id); else this.workspace.toggleIdleRows(id); }
  private foldAll(fold: boolean): void {
    if (!this.workspace.canFoldAll(fold, this.taskSections)) return;
    Haptics.tap(); this.workspace.foldAll(fold, this.taskSections); this.filterSheetOpen = false;
  }

  /** Interrupt from the row menu (iOS), no confirmation: the turn stops and the session waits for the next message. */
  private interruptRow(row: ResourceRow): void {
    this.workspace.interrupt(row).then((done: boolean) => { if (done) Haptics.tap(); }).catch(() => undefined);
  }



  @Computed get machineOptionsIndex(): AgentMachineOptionsIndex<ResourceRow> {
    const machines = this.model.directoryReady ? this.model.directoryMachines : this.model.machines;
    return buildAgentMachineOptionsIndex<ResourceRow>(
      machines,
      (group: string): boolean => this.workspace.includesHub(group),
      (row: ResourceRow): string => row.group,
      (row: ResourceRow): string => this.workspace.machineIdentity(row),
      (row: ResourceRow): string => row.id
    );
  }

  private machineOptions(): ResourceRow[] {
    return this.machineOptionsIndex.options;
  }

  @Computed get selectedMachineName(): string {
    const key = this.workspace.machineFilter;
    if (!key) return '';
    const row = this.machineOptionsIndex.findRowForKey(key);
    return row && row.title && row.title !== row.id ? row.title : '';
  }

  @Monitor('selectedMachineName','workspace.machineFilter') rememberSelectedMachine(): void {
    this.workspace.rememberMachineName(this.workspace.machineFilter,this.selectedMachineName);
  }

  private machineLabel(): string {
    if (!this.workspace.machineFilter) return tr('agent_filter_all_machines');
    return this.selectedMachineName || this.workspace.machineFilterName || tr('machine');
  }

  private machineIndex(): number {
    const index = this.machineOptionsIndex.findIndexForKey(this.workspace.machineFilter);
    return index < 0 ? 0 : index + 1;
  }

  private machineSelectOptions(): SelectOption[] {
    const options: SelectOption[] = [{ value: tr('agent_filter_all_machines') }];
    const index = this.machineOptionsIndex;
    const hubs = index.multiHub;
    index.options.forEach((row: ResourceRow) => options.push({ value: [hubs ? this.model.groupName(row) : '', row.title && row.title !== row.id ? row.title : tr('machine')].filter((value: string) => !!value).join(' · ') }));
    return options;
  }

  private selectMachine(index: number): void {
    const machine = this.machineOptionsIndex.rowAtSelectIndex(index);
    this.workspace.setMachineFilter(machine ? this.workspace.machineIdentity(machine) : '', machine && machine.title !== machine.id ? machine.title : '').catch(() => undefined);
  }

  @Computed get availableGroupings(): string[] {
    return this.workspace.groupingOptions();
  }
  @Computed get taskSections(): AgentTaskSection[] {
    return agentTaskSectionsFor(this.model,this.workspace,this.taskGrouping,this.workspace.groupingMode);
  }
  private groupingIndex(): number {
    return this.availableGroupings.indexOf(this.workspace.groupingMode);
  }

  private selectGrouping(index: number): void {
    const grouping=this.availableGroupings[index];
    if (grouping) this.workspace.setGroupingMode(grouping);
  }

  private openRow(row: ResourceRow): void {
    const resolved = this.workspace.resolveEngineHome(this.workspace.sideFoldHome(row));
    if (this.compactRoot) { this.searchField.stopEditing(); this.resetSearchReveal(); }
    this.workspace.selectRow(resolved); this.onOpen(resolved);
  }

  private openRename(row: ResourceRow): void {
    if (!this.workspace.canRename(row) || this.workspace.busy) return;
    const rowData = row.readData();
    this.editingAdmission = this.workspace.actionTicket(row); this.editingRow = row; this.renameTitle = row.title || Wire.text(rowData, 'title');
    this.renameTab = Wire.text(rowData, 'slot_name'); this.editorOpen = true;
  }

  private async saveRename(): Promise<void> {
    const row = this.editingRow;
    if (!row || this.workspace.busy) return;
    if (!this.active || !this.editingAdmission || !this.editingAdmission()) { this.editorOpen = false; this.editingRow = undefined; return; }
    const saved = await this.workspace.rename(row, this.renameTitle, this.renameTab);
    if (saved) { this.editorOpen = false; this.editingRow = undefined; }
  }

  private confirmClose(row: ResourceRow): void {
    void this.beginSessionEndWithWorktreeCheck(row, 'close');
  }

  private confirmDelete(row: ResourceRow): void {
    void this.beginSessionEndWithWorktreeCheck(row, 'delete');
  }

  private sessionEndCurrent(intent: AgentEndIntent, afterEnd: boolean = false): boolean {
    return this.wtCleanupIntent === intent && this.active && this.model === intent.root && intent.current(afterEnd);
  }

  private checkSessionEnd(): void {
    const intent = this.wtCleanupIntent;
    // A successful close can remove the session from the roster before its reply arrives.
    if (intent && !this.sessionEndCurrent(intent, this.wtCleanupBusy || this.wtCleanupSessionEnded)) this.cancelSessionEnd(intent);
  }

  private cancelSessionEnd(intent: AgentEndIntent | undefined = this.wtCleanupIntent): void {
    if (!intent || this.wtCleanupIntent !== intent) return;
    this.wtCleanupIntent = undefined;
    intent.release();
    if (this.wtCleanupOccupiedOffer && this.workspace.terminalCloseOfferFor(intent.row) === this.wtCleanupOccupiedOffer) {
      this.workspace.dropTerminalCloseOffer(intent.row);
    }
    this.wtCleanupOpen = false;
    this.wtCleanupBusy = false;
    this.wtCleanupRow = undefined;
    this.wtCleanupStatus = undefined;
    this.wtCleanupOccupiedOffer = undefined;
    this.wtCleanupForce = undefined;
    this.wtCleanupSessionEnded = false;
    this.wtCleanupRemove = false;
    this.wtCleanupDeleteBranch = false;
    this.wtCleanupConfirmedLoss = false;
    this.wtCleanupError = '';
  }

  private async beginSessionEndWithWorktreeCheck(row: ResourceRow, action: 'close' | 'delete'): Promise<void> {
    if (!this.active || this.workspace.busy || this.wtCleanupOpen || this.wtCleanupBusy) return;
    this.cancelSessionEnd();
    const intent = this.workspace.prepareSessionEnd(row, action, (): void => this.checkSessionEnd());
    if (!intent) return;
    this.wtCleanupIntent = intent;
    this.wtCleanupStep++;
    this.wtCleanupRow = intent.row;
    this.wtCleanupAction = action;
    const current = (): boolean => this.sessionEndCurrent(intent);
    if (intent.cwd && !Wire.bool(intent.row.readData(), 'assistant')) {
      try {
        const status = await WorktreeActions.queryAgentWorktreeStatus(intent.owner, intent.machine, intent.cwd, intent.engine, current);
        if (!current()) { this.cancelSessionEnd(intent); return; }
        const offered = worktreeCleanupOffered(status);
        if (offered) {
          this.wtCleanupStatus = offered;
          this.wtCleanupOpen = true;
          return;
        }
      } catch (failure) {
        // A missing worktree service permits the standard session action only.
        if (!current() || (failure as Error).message === 'request_updated') { this.cancelSessionEnd(intent); return; }
      }
    }
    if (!current()) { this.cancelSessionEnd(intent); return; }
    this.getUIContext().showAlertDialog({
      title: tr(action), message: intent.row.title || intent.row.id,
      cancel: () => this.cancelSessionEnd(intent),
      primaryButton: { value: tr('cancel'), action: () => this.cancelSessionEnd(intent) },
      secondaryButton: { value: tr(action), action: () => { void this.executeQuickClose(intent); } }
    });
  }

  private async executeQuickClose(intent: AgentEndIntent): Promise<void> {
    if (!this.sessionEndCurrent(intent) || this.wtCleanupOpen || this.wtCleanupBusy) return;
    this.wtCleanupBusy = true;
    try {
      const admit = (): boolean => this.sessionEndCurrent(intent) && !this.wtCleanupOpen;
      const done = intent.action === 'close' ? await this.workspace.close(intent.row, '', admit) :
        await this.workspace.delete(intent.row, admit);
      if (done || !admit()) { this.cancelSessionEnd(intent); return; }
      const offer = intent.action === 'close' ? this.workspace.terminalCloseOfferFor(intent.row) : undefined;
      if (offer) {
        this.wtCleanupOccupiedOffer = offer;
        this.wtCleanupStep++;
        this.wtCleanupOpen = true;
        return;
      }
      const refusalMsg = intent.action === 'close' ? this.workspace.lastCloseErrorMessage() : '';
      if (refusalMsg) toastCenter.error(trError(refusalMsg));
      else if (this.workspace.error) toastCenter.error(trError(this.workspace.error));
      this.cancelSessionEnd(intent);
    } finally {
      if (this.wtCleanupIntent === intent) this.wtCleanupBusy = false;
    }
  }

  private occupiedConsequenceText(offer: OccupiedTerminalOffer): string {
    return formatOccupiedTerminalConsequence(offer, {
      agentNote: tr('occupied_close_consequence_agent'),
      commandWithProgramTemplate: tr('occupied_close_consequence_command'),
      commandUnnamedNote: tr('occupied_close_consequence_command_unnamed'),
      shellNote: tr('occupied_close_consequence_shell')
    });
  }

  private async verifyCheckout(intent: AgentEndIntent, expected: AgentWorktreeStatus, admit: () => boolean,
    allowNewLoss: boolean = false): Promise<AgentWorktreeStatus> {
    const latest = await WorktreeActions.queryAgentWorktreeStatus(intent.owner, intent.machine, intent.cwd, intent.engine, admit);
    if (!admit() || !latest.ours || !latest.worktree || latest.path !== expected.path || latest.root !== expected.root ||
        latest.branch !== expected.branch || latest.main_branch !== expected.main_branch || latest.checkouts !== expected.checkouts ||
        (!allowNewLoss && (latest.dirty !== expected.dirty || latest.unmerged !== expected.unmerged))) throw new Error('request_updated');
    return latest;
  }

  private async submitWorktreeCleanup(offer?: OccupiedTerminalOffer, step: number = this.wtCleanupStep): Promise<void> {
    if (step !== this.wtCleanupStep) return;
    const intent = this.wtCleanupIntent, status = this.wtCleanupStatus;
    if (!intent || !this.wtCleanupOpen || this.wtCleanupBusy || this.wtCleanupForce || (!status && !offer) ||
        this.wtCleanupOccupiedOffer !== offer) return;
    if (offer && (intent.action !== 'close' || this.workspace.terminalCloseOfferFor(intent.row) !== offer)) return;
    const options: AgentWorktreeCleanup = {
      remove: this.wtCleanupRemove, deleteBranch: this.wtCleanupDeleteBranch, confirmed: this.wtCleanupConfirmedLoss
    };
    if (!offer && !isWorktreeCleanupReady(status, options)) return;
    const current = (afterEnd: boolean): boolean => this.sessionEndCurrent(intent, afterEnd) && this.wtCleanupOpen &&
      this.wtCleanupStatus === status && this.wtCleanupAction === intent.action && this.wtCleanupOccupiedOffer === offer &&
      this.wtCleanupRemove === options.remove && this.wtCleanupDeleteBranch === options.deleteBranch &&
      this.wtCleanupConfirmedLoss === options.confirmed;
    const admit = (): boolean => current(this.wtCleanupSessionEnded);
    if (!admit()) { this.cancelSessionEnd(intent); return; }
    this.wtCleanupBusy = true;
    this.wtCleanupError = '';
    try {
      if (status && !offer && !this.wtCleanupSessionEnded) await this.verifyCheckout(intent, status, admit);
      if (!admit()) { this.cancelSessionEnd(intent); return; }
      if (!this.wtCleanupSessionEnded) {
        const done = intent.action === 'close' ? await this.workspace.close(intent.row, offer?.closeToken || '', admit) :
          await this.workspace.delete(intent.row, admit);
        if (!current(done)) { this.cancelSessionEnd(intent); return; }
        if (!done) {
          const next = intent.action === 'close' ? this.workspace.terminalCloseOfferFor(intent.row) : undefined;
          this.wtCleanupStep++;
          if (next) this.wtCleanupOccupiedOffer = next;
          else {
            this.wtCleanupOccupiedOffer = undefined;
            const plainMsg = intent.action === 'close' ? this.workspace.lastCloseErrorMessage() : '';
            this.wtCleanupError = plainMsg ? trError(plainMsg) : trError(this.workspace.error || 'failed');
          }
          return;
        }
        this.wtCleanupSessionEnded = true;
      }
      if (offer || !status || !options.remove) { this.cancelSessionEnd(intent); return; }
      await this.removeConfirmedCheckout(intent, status, options, admit);
    } catch (failure) {
      this.cleanupFailed(intent, admit, failure as Error);
    } finally {
      if (this.wtCleanupIntent === intent) this.wtCleanupBusy = false;
    }
  }

  private cleanupFailed(intent: AgentEndIntent, admit: () => boolean, failure: Error): void {
    if (!admit() || failure.message === 'request_updated') {
      this.cancelSessionEnd(intent);
    } else {
      this.wtCleanupError = tr(worktreeErrorKey(failure.message || 'failed'));
    }
  }

  private forceRemoveMessage(fresh: AgentWorktreeStatus, options: AgentWorktreeCleanup, reason: string): string {
    const loss = worktreeCleanupLoss(fresh, options.deleteBranch);
    const lines: string[] = [];
    const freshReason = loss.dirty > 0 && loss.unmerged === 0 ? 'worktree_dirty'
      : loss.unmerged > 0 && loss.dirty === 0 ? 'worktree_unmerged'
      : reason;
    lines.push(tr(worktreeErrorKey(freshReason)));
    if (loss.dirty > 0) {
      lines.push(formatCount(tr, 'worktree_dirty_warning_one', 'worktree_dirty_warning', loss.dirty));
    }
    if (loss.unmerged > 0) {
      lines.push(formatCountWith(tr, 'worktree_unmerged_warning_one', 'worktree_unmerged_warning',
        loss.unmerged, ['main'], [fresh.main_branch || 'main']));
    }
    return lines.join('\n');
  }

  private async removeConfirmedCheckout(intent: AgentEndIntent, status: AgentWorktreeStatus, options: AgentWorktreeCleanup,
    admit: () => boolean, force: boolean = false): Promise<void> {
    const check = async (): Promise<boolean> => {
      await this.verifyCheckout(intent, status, admit);
      return admit();
    };
    try {
      const result = await WorktreeActions.removeAgentWorktree(intent.owner, intent.machine, status.path, intent.engine,
        options.deleteBranch, force || shouldForceWorktreeRemove(status, options), AGENT_WORKTREE_REMOVE_TRIES,
        AGENT_WORKTREE_REMOVE_POLL_MS, admit, check);
      if (!admit()) return;
      this.cancelSessionEnd(intent);
      Haptics.success();
      toastCenter.success(tr(result.branch_deleted ? 'worktree_removed_branch_toast' : 'worktree_removed_toast'));
    } catch (failure) {
      const reason = (failure as Error).message;
      if (force || !admit() || !isWorktreeForcePromptCode(reason)) throw failure as Error;
      // Capture the changed loss at the prompt. No new checkout or branch may inherit it.
      const fresh = await this.verifyCheckout(intent, status, admit, true);
      if (!admit()) throw new Error('request_updated');
      this.wtCleanupForce = fresh;
      const decline = (): void => {
        if (this.wtCleanupIntent === intent && this.wtCleanupForce === fresh) this.cancelSessionEnd(intent);
      };
      this.getUIContext().showAlertDialog({
        title: tr('worktree_force_title'), message: this.forceRemoveMessage(fresh, options, reason), cancel: decline,
        primaryButton: { value: tr('cancel'), action: decline },
        secondaryButton: { value: tr('worktree_force_remove'),
          action: () => { void this.forceRemoveWorktree(intent, fresh, options, admit); } }
      });
    }
  }

  private async forceRemoveWorktree(intent: AgentEndIntent, preview: AgentWorktreeStatus, options: AgentWorktreeCleanup,
    admit: () => boolean): Promise<void> {
    if (this.wtCleanupForce !== preview || this.wtCleanupBusy) return;
    this.wtCleanupForce = undefined;
    if (!admit() || !this.wtCleanupSessionEnded) { this.cancelSessionEnd(intent); return; }
    this.wtCleanupBusy = true;
    try {
      await this.removeConfirmedCheckout(intent, preview, options, admit, true);
    } catch (failure) {
      this.cleanupFailed(intent, admit, failure as Error);
    } finally {
      if (this.wtCleanupIntent === intent) this.wtCleanupBusy = false;
    }
  }

  @Builder worktreeCleanupSheetBuilder() {
    // A replacement confirmation owns new controls, including when one occupied
    // offer replaces another. Flipping a switch must not remount the sheet.
    ForEach([this.wtCleanupStep], (step: number) => {
      this.worktreeCleanupContent(step)
    }, (step: number) => String(step))
  }

  @Builder worktreeCleanupContent(step: number) {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: this.wtCleanupOccupiedOffer || !this.wtCleanupStatus ? tr(this.wtCleanupAction) : tr('worktree_cleanup_title'),
        subtitle: this.wtCleanupRow ? (this.wtCleanupRow.title || this.wtCleanupRow.id) : '',
        closeIdentity: 'agents.worktree_cleanup.close',
        showDivider: true,
        onClose: () => {
          if (!this.wtCleanupBusy && this.wtCleanupStep === step) this.wtCleanupOpen = false;
        }
      })
      if (this.wtCleanupOccupiedOffer || this.wtCleanupStatus || this.wtCleanupError) {
        Scroll() {
          Column({ space: Tokens.spaceM }) {
            if (this.wtCleanupOccupiedOffer) {
              Text(this.wtCleanupOccupiedOffer.message || tr('occupied_close_plain_refusal'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.danger)
                .width('100%')
                .id('agents.close.occupied.error')
              Text(this.occupiedConsequenceText(this.wtCleanupOccupiedOffer))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .width('100%')
                .id('agents.close.occupied.note')
            } else {
              if (this.wtCleanupStatus) {
                Text(tr('worktree_cleanup_message')
                  .replace('{branch}', this.wtCleanupStatus.branch || 'worktree')
                  .replace('{path}', this.wtCleanupStatus.path))
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                  .width('100%')
                Row({ space: Tokens.spaceM }) {
                  Text(tr('worktree_remove'))
                    .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(Colors.ink)
                    .layoutWeight(1)
                  Toggle({ type: ToggleType.Switch, isOn: this.wtCleanupRemove })
                    .selectedColor(Colors.positive)
                    .enabled(!this.wtCleanupBusy)
                    .onChange((v: boolean) => {
                      if (!this.wtCleanupOpen || this.wtCleanupStep !== step || this.wtCleanupBusy || this.wtCleanupRemove === v) return;
                      this.wtCleanupRemove = v;
                      this.wtCleanupDeleteBranch = false;
                      this.wtCleanupConfirmedLoss = false;
                    })
                    .id('agents.worktree_cleanup.remove')
                }.width('100%').padding(Tokens.spaceM).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusCard)

                if (this.wtCleanupRemove) {
                  Row({ space: Tokens.spaceM }) {
                    Text(tr('worktree_delete_branch').replace('{branch}', this.wtCleanupStatus.branch || 'branch'))
                      .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('bodyUi'))
                      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                      .fontColor(Colors.ink)
                      .layoutWeight(1)
                    Toggle({ type: ToggleType.Switch, isOn: this.wtCleanupDeleteBranch })
                      .selectedColor(Colors.danger)
                      .enabled(!this.wtCleanupBusy)
                      .onChange((v: boolean) => {
                        if (!this.wtCleanupRemove || this.wtCleanupStep !== step || this.wtCleanupBusy || this.wtCleanupDeleteBranch === v) return;
                        this.wtCleanupDeleteBranch = v;
                        this.wtCleanupConfirmedLoss = false;
                      })
                      .id('agents.worktree_cleanup.delete_branch')
                  }.width('100%').padding(Tokens.spaceM).backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusCard)

                  if (worktreeCleanupLoss(this.wtCleanupStatus, this.wtCleanupDeleteBranch).dirty > 0) {
                    Text(formatCount(tr, 'worktree_dirty_warning_one', 'worktree_dirty_warning', this.wtCleanupStatus.dirty))
                      .fontSize(Tokens.typeSize('caption', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.danger)
                      .width('100%')
                  }
                  if (worktreeCleanupLoss(this.wtCleanupStatus, this.wtCleanupDeleteBranch).unmerged > 0) {
                    Text(formatCountWith(tr, 'worktree_unmerged_warning_one', 'worktree_unmerged_warning',
                      this.wtCleanupStatus.unmerged, ['main'], [this.wtCleanupStatus.main_branch || 'main']))
                      .fontSize(Tokens.typeSize('caption', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.danger)
                      .width('100%')
                  }
                  if (worktreeCleanupLoss(this.wtCleanupStatus, this.wtCleanupDeleteBranch).dirty > 0 ||
                    worktreeCleanupLoss(this.wtCleanupStatus, this.wtCleanupDeleteBranch).unmerged > 0) {
                    Row({ space: Tokens.spaceM }) {
                      Text(tr('worktree_confirm_loss'))
                        .fontSize(Tokens.typeSize('secondary', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontColor(Colors.danger)
                        .layoutWeight(1)
                      Toggle({ type: ToggleType.Switch, isOn: this.wtCleanupConfirmedLoss })
                        .selectedColor(Colors.danger)
                        .enabled(!this.wtCleanupBusy)
                        .onChange((v: boolean) => {
                          if (this.wtCleanupStep === step && this.wtCleanupRemove && !this.wtCleanupBusy) this.wtCleanupConfirmedLoss = v;
                        })
                        .id('agents.worktree_cleanup.confirm_loss')
                    }.width('100%').padding(Tokens.spaceM).backgroundColor(Colors.dangerWash).borderRadius(Tokens.radiusCard)
                  }
                }
              }

              if (this.wtCleanupError) {
                Text(this.wtCleanupError)
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.danger)
                  .width('100%')
                  .id('agents.close.error')
              }
            }

            Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
              Button(tr('cancel')).attributeModifier(ButtonStyles.secondary)
                .enabled(!this.wtCleanupBusy)
                .onClick(() => {
                  if (!this.wtCleanupBusy && this.wtCleanupStep === step) this.wtCleanupOpen = false;
                })
              if (this.wtCleanupOccupiedOffer) {
                this.worktreeCleanupConfirmButton({
                  label: tr('occupied_close_anyway'),
                  danger: true,
                  ready: true,
                  onConfirm: () => { void this.submitWorktreeCleanup(this.wtCleanupOccupiedOffer, step); }
                })
              } else if (this.wtCleanupStatus) {
                this.worktreeCleanupConfirmButton({
                  label: tr(this.wtCleanupAction),
                  danger: false,
                  ready: isWorktreeCleanupReady(
                    this.wtCleanupStatus,
                    { remove: this.wtCleanupRemove, deleteBranch: this.wtCleanupDeleteBranch, confirmed: this.wtCleanupConfirmedLoss }
                  ),
                  onConfirm: () => { void this.submitWorktreeCleanup(undefined, step); }
                })
              }
            }.width('100%')
          }.width('100%').padding(Tokens.spaceL).alignItems(HorizontalAlign.Start)
        }.layoutWeight(1).width('100%')
      }
    }.width('100%').height('100%').backgroundColor(Colors.sheetBackground)
  }

  @Builder private worktreeCleanupConfirmButton(param: WorktreeCleanupConfirmParam) {
    Button(param.label).attributeModifier(ButtonStyles.primary)
      .backgroundColor(param.danger ? Colors.danger : Colors.action)
      .enabled(!this.wtCleanupBusy && !this.wtCleanupForce && param.ready)
      .onClick(() => { param.onConfirm(); })
      .id('agents.worktree_cleanup.confirm')
  }

  private needsTimeStrings(): NeedsYouTimeStrings {
    return {
      justNow: tr('agent_time_just_now'),
      minutesAgo: tr('needs_time_minutes_ago'),
      hoursAgo: tr('needs_time_hours_ago'),
      askedPrefix: tr('needs_time_asked'),
      dueAt: tr('needs_time_due'),
      leftUnderMin: tr('needs_time_left_under_min'),
      leftSpan: tr('needs_time_left_span'),
      justOverdue: tr('needs_time_just_overdue'),
      overdueSpan: tr('needs_time_overdue_span'),
      stillWaiting: tr('needs_time_still_waiting'),
      unitMinutes: tr('needs_time_unit_minutes'),
      unitHours: tr('needs_time_unit_hours'),
      unitDays: tr('needs_time_unit_days')
    };
  }

  private cardWaitLine(card: AgentDecisionCard, presentation: AgentRowPresentation): NeedsYouTimePart {
    const model = this.interactionTimeCache.getOrCompute(
      card.request.raw,
      (raw: string): NeedsYouTimeModel | undefined => interactionNeedsYouTime(Wire.parse(raw))
    ) || presentation.waitTimeModel;
    return formatNeedsYouTimeLine(model, this.needsTimeNow, this.needsTimeStrings());
  }

  private rowWaitLine(presentation: AgentRowPresentation): NeedsYouTimePart {
    if (presentation.tone !== 'needs_you') {
      const empty: NeedsYouTimePart = { text: '', tone: 'normal' };
      return empty;
    }
    return formatNeedsYouTimeLine(presentation.waitTimeModel, this.needsTimeNow, this.needsTimeStrings());
  }

  private waitTint(tone: NeedsYouTimeTone): ResourceColor {
    if (tone === 'overdue') return Colors.danger;
    if (tone === 'soon') return Colors.working;
    return Colors.secondary;
  }

  @Monitor('closeSpaceDismissRevision')
  dismissCloseSpaceRequested(): void {
    if (this.closeSpaceOpen && !this.closeSpaceClosing) {
      this.closeSpaceOpen = false;
      this.onCloseSpaceOpenChange(false);
    }
  }

  private setCloseSpaceOpen(open: boolean): void {
    this.closeSpaceOpen = open;
    this.onCloseSpaceOpenChange(open);
  }

  private openCloseSpace(row: ResourceRow): void {
    const target = this.workspace.closeSpaceTargetForRow(row);
    if (!target) return;
    this.closeSpaceTarget = target;
    this.closeSpacePreview = null;
    this.closeSpaceError = '';
    this.closeSpaceLoading = true;
    this.closeSpaceClosing = false;
    this.setCloseSpaceOpen(true);
    void this.loadCloseSpacePreview(target);
  }

  private async loadCloseSpacePreview(target: CloseSpaceTarget): Promise<void> {
    const epoch = ++this.closeSpaceEpoch;
    this.closeSpaceLoading = true;
    this.closeSpaceError = '';
    try {
      const preview = await this.workspace.previewCloseSpace(target);
      if (epoch !== this.closeSpaceEpoch || !this.closeSpaceOpen) return;
      this.closeSpacePreview = preview;
    } catch (error) {
      if (epoch !== this.closeSpaceEpoch || !this.closeSpaceOpen) return;
      this.closeSpaceError = error instanceof Error ? error.message : 'failed';
    } finally {
      if (epoch === this.closeSpaceEpoch) this.closeSpaceLoading = false;
    }
  }

  private async confirmCloseSpaceAction(): Promise<void> {
    const target = this.closeSpaceTarget;
    const preview = this.closeSpacePreview;
    if (!target || !preview || !preview.ready || !preview.token || this.closeSpaceClosing) return;
    const epoch = ++this.closeSpaceEpoch;
    this.closeSpaceClosing = true;
    try {
      const done = await this.workspace.confirmCloseSpace(target, preview.token);
      if (epoch !== this.closeSpaceEpoch) return;
      this.setCloseSpaceOpen(false);
      this.closeSpaceTarget = null;
      this.closeSpacePreview = null;
      Haptics.success();
      const message = tr('close_space_done');
      if (done.undoToken) {
        const undoTok = done.undoToken;
        toastCenter.success(message, tr('undo'), () => {
          void this.undoCloseSpaceAction(target, undoTok);
        });
      } else {
        toastCenter.success(message);
      }
    } catch (error) {
      if (epoch !== this.closeSpaceEpoch) return;
      Haptics.error();
      this.closeSpaceError = error instanceof Error ? error.message : 'failed';
    } finally {
      if (epoch === this.closeSpaceEpoch) this.closeSpaceClosing = false;
    }
  }

  private async undoCloseSpaceAction(target: CloseSpaceTarget, undoToken: string): Promise<void> {
    try {
      const undone = await this.workspace.undoCloseSpace(target, undoToken);
      if (undone.failed.length > 0) {
        toastCenter.error(tr('close_space_undone_partly'));
      } else {
        toastCenter.success(formatCount(tr, 'close_space_undone_one', 'close_space_undone', undone.restored.length));
      }
    } catch (error) {
      toastCenter.error(trError(error instanceof Error ? error.message : 'failed'));
    }
  }

  private closeSpaceAgentOutcomeLabel(agent: SpaceCloseAgent): string {
    if (agent.outcome === 'close') return tr('close_space_agent_closes');
    if (agent.outcome === 'archive') return tr('close_space_agent_archives');
    if (agent.outcome === 'gone') return tr('close_space_agent_gone');
    return agent.reason || tr('close_space_agent_stays');
  }

  private async triggerAutoRename(row: ResourceRow): Promise<void> {
    const label = row.title || tr('agent_untitled');
    const err = await this.model.autoRenameAgent(row);
    if (err && this.active) {
      Haptics.error();
      toastCenter.error(trError(err) + ' · ' + label);
    }
  }

  private extractAgentDropRecords(data: unifiedDataChannel.UnifiedData | undefined): RawDropRecord[] {
    if (!data) return [];
    let records: unifiedDataChannel.UnifiedRecord[] = [];
    try {
      records = data.getRecords() || [];
    } catch (_) {
      return [];
    }
    const extracted: RawDropRecord[] = [];
    for (const record of records) {
      const typeId = record.getType();
      if (typeId === uniformTypeDescriptor.UniformDataType.PLAIN_TEXT || typeId === uniformTypeDescriptor.UniformDataType.TEXT) {
        const plain = record as unifiedDataChannel.PlainText;
        const textVal = plain.textContent || plain.abstract || '';
        if (textVal) extracted.push({ kind: 'text', text: textVal });
        continue;
      }
      try {
        const textEntry = record.getEntry(uniformTypeDescriptor.UniformDataType.PLAIN_TEXT);
        if (typeof textEntry === 'string' && textEntry) {
          extracted.push({ kind: 'text', text: textEntry });
        }
      } catch (_) {}
    }
    return extracted;
  }

  private handleAgentRowDrop(row: ResourceRow, event: DragEvent): void {
    this.dropTargetAgentKey = '';
    let rawRecords: RawDropRecord[] = [];
    try {
      rawRecords = this.extractAgentDropRecords(event.getData());
    } catch (_) {
      rawRecords = [];
    }
    const split = extractCrossPanePayloads(rawRecords);
    if (split.structured.length === 0) {
      event.setResult(DragResult.DRAG_FAILED);
      return;
    }
    Haptics.tick();
    this.onDropPayloadOnAgent(row, split.structured[0]);
    event.setResult(DragResult.DRAG_SUCCESSFUL);
  }

  @Computed get visibleAgentSnapshot(): AgentVisibleRowsSnapshot<ResourceRow> {
    const candidates: ResourceRow[] = [];
    for (const group of this.groupBindings) {
      for (const rowBinding of this.displayRows(group)) {
        candidates.push(rowBinding.bound.value);
      }
    }
    if (this.workspace.groupingMode === 'todo' || this.workspace.groupingMode === 'direction') {
      for (const section of this.taskSections) {
        if (section.folded) continue;
        for (const line of section.lines) {
          if (line.row) candidates.push(line.row);
        }
      }
    } else if (this.workspace.groupingMode === 'repo') {
      for (const row of this.workspace.unpinnedRows) {
        candidates.push(row);
      }
    }
    return buildAgentVisibleRowsSnapshot<ResourceRow>(
      candidates,
      (row: ResourceRow): boolean => !!row && row.kind === 'session',
      (row: ResourceRow): string => row.key()
    );
  }

  @Computed get activeFocusedAgentKey(): string {
    return this.visibleAgentSnapshot.keyAt(this.focusedRowIndex);
  }

  @Computed get selectedBatchKeySet(): ReadonlySet<string> {
    return buildSelectedIdSet(this.batchSelection.selectedIds);
  }

  @Computed get pinnedRowIndex(): AgentPinnedRowIndex {
    const pinned = this.groupBindings.find((group: BoundAgentGroup): boolean => group.value.id === 'pinned');
    if (!pinned) return buildAgentPinnedRowIndex([]);
    return buildAgentPinnedRowIndex(pinned.rows.map((row: BoundAgentRow): string => row.key));
  }

  private isAgentBatchSelected(key: string): boolean {
    return this.batchSelection.active && this.selectedBatchKeySet.has(key);
  }

  private visibleAgentRows(): ResourceRow[] {
    return this.visibleAgentSnapshot.rows;
  }

  private visibleAgentIds(): string[] {
    return this.visibleAgentSnapshot.keys;
  }

  private focusedAgentKey(): string {
    return this.activeFocusedAgentKey;
  }

  private toggleAgentBatchMode(): void {
    Haptics.selection();
    if (this.batchSelection.active) {
      this.batchSelection = exitBatchSelection();
      this.shiftHeld = false;
    } else {
      this.batchSelection = enterBatchSelection();
    }
  }

  private shiftFromClick(event?: ClickEvent): boolean {
    let fromClick = false;
    try {
      fromClick = event?.getModifierKeyState ? (event.getModifierKeyState(['Shift']) === true) : false;
    } catch (_) {
      fromClick = false;
    }
    return fromClick || this.shiftHeld;
  }

  private toggleAgentSelected(row: ResourceRow, event?: ClickEvent): void {
    Haptics.selection();
    this.batchSelection = toggleBatchItem(this.batchSelection, row.key(), this.visibleAgentIds(), this.shiftFromClick(event));
  }

  private agentGroupKey(binding: BoundAgentGroup): string {
    const pinSuffix = binding.value.id === 'pinned'
      ? ':' + (this.pinnedReordering ? 'r' : 'v') + ':' + binding.rows.map((r: BoundAgentRow) => r.bound.value.key()).join(',')
      : '';
    return buildAgentGroupKey(binding.key, pinSuffix);
  }

  private taskSectionKey(section: AgentTaskSection): string {
    return buildTaskSectionKey(section.key);
  }

  private selectedAgentRows(): ResourceRow[] {
    const picked = new Set<string>(this.batchSelection.selectedIds);
    return this.visibleAgentRows().filter((row: ResourceRow) => picked.has(row.key()));
  }

  private agentBatchActions(): BatchActionDescriptor[] {
    const rows = this.visibleAgentRows();
    const meta: BatchDomainItemMeta[] = rows.map((row: ResourceRow): BatchDomainItemMeta => ({
      id: row.key(),
      unread: row.state === 'unread',
      working: row.state === 'working' || row.state === 'needs_you',
      canMarkSeen: this.workspace.canMarkSeen(row),
      canArchive: this.workspace.canArchive(row),
      canInterrupt: this.workspace.canInterrupt(row)
    }));
    const eligibility = computeBatchEligibility('agents', this.batchSelection.selectedIds, meta);
    const actions: BatchActionDescriptor[] = [
      {
        id: 'mark_seen',
        label: tr('batch_action_mark_seen'),
        symbol: Symbols.check,
        enabled: eligibility.canMarkSeen,
        primary: true
      },
      {
        id: 'archive',
        label: tr('batch_action_archive'),
        symbol: $r('sys.symbol.archivebox'),
        enabled: eligibility.canArchive
      },
      {
        id: 'interrupt',
        label: tr('batch_action_interrupt'),
        symbol: Symbols.stop,
        enabled: eligibility.canInterrupt,
        destructive: true
      }
    ];
    return this.workspace.archiveAvailable() ? actions : actions.filter((action: BatchActionDescriptor) => action.id !== 'archive');
  }

  private async runAgentBatchMarkSeen(): Promise<void> {
    const targets = this.selectedAgentRows().filter((row: ResourceRow) => this.workspace.canMarkSeen(row));
    if (!targets.length || this.batchBusy) return;
    this.batchBusy = true;
    let marked = 0;
    try {
      for (const row of targets) {
        const ok = await this.workspace.markSeen(row);
        if (ok) marked++;
      }
      if (marked > 0) {
        Haptics.success();
        toastCenter.success(formatCount(tr, 'batch_toast_agents_seen_one', 'batch_toast_agents_seen', marked));
        this.batchSelection = exitBatchSelection();
      }
    } finally {
      this.batchBusy = false;
    }
  }

  private confirmAgentBatchArchive(): void {
    if (!this.active || this.batchBusy || this.workspace.busy) return;
    const batch = this.workspace.prepareArchiveBatch(this.selectedAgentRows());
    if (!batch.count) return;
    this.getUIContext().showAlertDialog({
      title: formatCount(tr, 'batch_confirm_archive_agents_title_one', 'batch_confirm_archive_agents_title', batch.count),
      message: tr('batch_confirm_archive_agents_message'),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('batch_action_archive'),
        action: () => { void this.runAgentBatchArchive(batch); }
      }
    });
  }

  private async runAgentBatchArchive(batch: AgentArchiveBatch): Promise<void> {
    if (!this.active || this.batchBusy || this.workspace.busy) return;
    this.batchBusy = true;
    try {
      const receipt = await batch.run();
      if (!this.active) return;
      const undo = receipt.undo;
      if (receipt.count && undo) {
        Haptics.success();
        let message = formatCount(tr, 'batch_toast_agents_archived_one', 'batch_toast_agents_archived', receipt.count);
        if (receipt.error) message += ' · ' + trError(receipt.error);
        toastCenter.success(message, tr('undo'), () => { void this.undoAgentBatchArchive(undo); });
        this.batchSelection = exitBatchSelection();
      } else if (receipt.error) {
        toastCenter.error(trError(receipt.error));
      }
    } finally {
      this.batchBusy = false;
    }
  }

  private async undoAgentBatchArchive(batch: AgentArchiveBatch): Promise<void> {
    if (!this.active) return;
    const receipt = await batch.run();
    if (!this.active) return;
    if (receipt.error) toastCenter.error(trError(receipt.error));
    else if (receipt.count) toastCenter.success(tr('unarchived_toast'));
  }

  private confirmAgentBatchInterrupt(): void {
    const targets = this.selectedAgentRows().filter((row: ResourceRow) => this.workspace.canInterrupt(row));
    if (!targets.length || this.batchBusy) return;
    this.getUIContext().showAlertDialog({
      title: formatCount(tr, 'batch_confirm_interrupt_title_one', 'batch_confirm_interrupt_title', targets.length),
      message: tr('batch_confirm_interrupt_message'),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('batch_action_interrupt'),
        fontColor: Colors.danger,
        action: () => {
          void this.runAgentBatchInterrupt(targets);
        }
      }
    });
  }

  private async runAgentBatchInterrupt(targets: ResourceRow[]): Promise<void> {
    if (!targets.length || this.batchBusy) return;
    this.batchBusy = true;
    let interrupted = 0;
    try {
      for (const row of targets) {
        const ok = await this.workspace.interrupt(row);
        if (ok) interrupted++;
      }
      if (interrupted > 0) {
        Haptics.warning();
        toastCenter.success(formatCount(tr, 'batch_toast_agents_interrupted_one', 'batch_toast_agents_interrupted', interrupted));
        this.batchSelection = exitBatchSelection();
      }
    } finally {
      this.batchBusy = false;
    }
  }

  private handleAgentBatchAction(actionId: string): void {
    if (actionId === 'mark_seen') {
      void this.runAgentBatchMarkSeen();
    } else if (actionId === 'archive') {
      this.confirmAgentBatchArchive();
    } else if (actionId === 'interrupt') {
      this.confirmAgentBatchInterrupt();
    }
  }

  @Monitor('keyboardSeq')
  onAgentKeyboardCommand(): void {
    if (!this.active || this.rail || !this.keyboardCommand) return;
    const rows = this.visibleAgentRows();
    if (this.keyboardCommand === 'next' && rows.length > 0) {
      this.focusedRowIndex = (this.focusedRowIndex + 1) % rows.length;
      Haptics.tick();
    } else if (this.keyboardCommand === 'prev' && rows.length > 0) {
      this.focusedRowIndex = this.focusedRowIndex <= 0 ? rows.length - 1 : this.focusedRowIndex - 1;
      Haptics.tick();
    } else if (this.keyboardCommand === 'done' && this.focusedRowIndex >= 0 && rows[this.focusedRowIndex]) {
      const target = rows[this.focusedRowIndex];
      if (this.workspace.canMarkSeen(target)) {
        Haptics.success();
        this.workspace.markSeen(target).catch(() => undefined);
      }
    } else if (this.keyboardCommand === 'primary' && this.focusedRowIndex >= 0 && rows[this.focusedRowIndex]) {
      Haptics.selection();
      this.openRow(rows[this.focusedRowIndex]);
    } else if (this.keyboardCommand === 'select_all' && rows.length > 0) {
      Haptics.selection();
      this.batchSelection = selectAllBatchItems(this.visibleAgentIds());
    } else if (this.keyboardCommand === 'search') {
      if (this.compactRoot) {
        this.activateSearch();
      } else {
        try { this.getUIContext().getFocusController().requestFocus('agents.search'); } catch (_) {}
      }
    } else if (this.keyboardCommand === 'escape' && this.batchSelection.active) {
      this.batchSelection = exitBatchSelection();
      this.shiftHeld = false;
    }
  }

  private handleAgentListKey(event: KeyEvent): void {
    if (event.keyCode === KeyCode.KEYCODE_SHIFT_LEFT || event.keyCode === KeyCode.KEYCODE_SHIFT_RIGHT) {
      this.shiftHeld = event.type === KeyType.Down;
      return;
    }
    if (event.type !== KeyType.Down) return;
    let ctrlOrMeta = event.metaKey > 0;
    if (!ctrlOrMeta) {
      try {
        ctrlOrMeta = event.getModifierKeyState ? (event.getModifierKeyState(['Ctrl']) === true) : false;
      } catch (_) {
        ctrlOrMeta = false;
      }
    }
    if (ctrlOrMeta && event.keyCode === KeyCode.KEYCODE_A && !this.rail && !this.environment.hasActiveTextInput && !this.searchInputFocused && !this.renameTitleInputFocused && !this.renameTabInputFocused) {
      this.batchSelection = selectAllBatchItems(this.visibleAgentIds());
      Haptics.selection();
      event.stopPropagation();
    } else if (event.keyCode === KeyCode.KEYCODE_ESCAPE && this.batchSelection.active) {
      this.batchSelection = exitBatchSelection();
      this.shiftHeld = false;
      event.stopPropagation();
    }
  }

  @Computed get directoryPlacement(): NativePlacementActions {
    return secondaryPlacementLayout(this.model.publicPlacementRead, this.placementFormFactor, 'agentDirectory');
  }

  @Computed get rowPlacement(): NativePlacementActions {
    const layout = secondaryPlacementLayout(this.model.publicPlacementRead, this.placementFormFactor, 'agentRow');
    const worktree = secondaryPlacementLayout(this.model.publicPlacementRead, this.placementFormFactor, 'worktree');
    layout.visibility.set('core/agents.worktree-close-space', worktree.visibility.get('core/agents.worktree-close-space') ?? 'hidden');
    return layout;
  }

  private rowPlacementIdentity(row: ResourceRow): string {
    const owner = this.model.directoryOwnerFor(row) ?? this.model;
    return owner.scope() + ':' + String(owner.connectionGeneration()) + ':' + row.key();
  }

  private agentRowActions(row: ResourceRow, position: 'pinned' | 'more'): SecondaryAction[] {
    const identity = this.rowPlacementIdentity(row);
    const enabled = !this.workspace.busy, online = this.workspace.rowOnline(row);
    const items: SecondaryAction[] = [
      secondaryAction('core/agents.row-pin', tr(this.workspace.isPinned(row) ? 'agent_unpin' : 'agent_pin'), online && enabled, identity),
      secondaryAction('core/agents.row-mute', tr(this.workspace.isMuted(row) ? 'unmute' : 'mute'), online && enabled, identity),
    ];
    if (this.workspace.canMarkSeen(row)) items.push(secondaryAction('core/agents.row-seen', tr('agent_mark_seen'), enabled, identity));
    if (this.workspace.canRename(row)) items.push(secondaryAction('core/agents.row-rename', tr('rename'), enabled, identity));
    if (this.workspace.canClose(row)) items.push(secondaryAction('core/agents.row-close', tr('close'), enabled, identity));
    if (this.workspace.closeSpaceTargetForRow(row) !== null) items.push(
      secondaryAction('core/agents.worktree-close-space', tr('close_space_menu'), enabled, identity));
    if (this.workspace.canDelete(row)) items.push(secondaryAction('core/agents.row-delete', tr('delete'), enabled, identity));
    const actions = secondaryActions(this.rowPlacement, position, items);
    return this.rail && position === 'more' ? actions.concat(secondaryActions(this.rowPlacement, 'pinned', items)) : actions;
  }

  private runAgentRowAction(row: ResourceRow, item: SecondaryAction, position: 'pinned' | 'more'): void {
    if (!this.active || !this.agentRowActions(row, position).some((entry: SecondaryAction) =>
      entry.enabled && secondaryActionKey(entry) === secondaryActionKey(item)) || !this.workspace.actionTicket(row)()) return;
    switch (item.id) {
      case 'core/agents.row-pin': this.workspace.togglePin(row).catch(() => undefined); break;
      case 'core/agents.row-mute': this.workspace.toggleMute(row).catch(() => undefined); break;
      case 'core/agents.row-seen': this.workspace.markSeen(row).catch(() => undefined); break;
      case 'core/agents.row-rename': this.openRename(row); break;
      case 'core/agents.row-close': this.confirmClose(row); break;
      case 'core/agents.worktree-close-space': this.openCloseSpace(row); break;
      case 'core/agents.row-delete': this.confirmDelete(row); break;
    }
  }

  @Builder pinnedAgentRowActions(param: AgentRowActionParam) {
    if (!this.rail && !this.batchSelection.active) {
      SecondaryPinned({ items: this.agentRowActions(param.row, 'pinned'), run: (item: SecondaryAction) => this.runAgentRowAction(param.row, item, 'pinned') })
    }
  }

  @Builder rowMenu(binding: BoundAgentRow | AgentRowBindingRef) { this.sessionMenu(binding.bound.value,binding.presentation.spaceName) }
  @Builder sessionMenu(row:ResourceRow,spaceName:string) {
    Menu() {
      if (row.kind === 'session' && row.machine && (row.session || row.id) && this.model.directoryOwnerFor(row)) {
        MenuItem({ content: tr('wave44b_session_controls') })
          .constraintSize({ minHeight: Tokens.touch }).accessibilityText(tr('wave44b_session_controls'))
          .onClick(() => { this.accessRow = row; this.accessOpen = true; })
      }
      MenuItem({ content: tr('batch_select_row') })
        .onClick(() => {
          Haptics.selection();
          if (!this.batchSelection.active) this.batchSelection = enterBatchSelection(row.key());
          else this.toggleAgentSelected(row);
        })
        .id('agents.menu.select')
      SecondaryMenuItems(this.agentRowActions(row, 'more').slice(0, 1),
        (item: SecondaryAction) => this.runAgentRowAction(row, item, 'more'))
      if (this.rowPlacement.visibility.get('core/agents.row-pin') === 'more' && this.workspace.isPinned(row)) {
        MenuItem({ content: tr('pin_move_up') }).enabled(this.workspace.canMovePin(row, 'up'))
          .onClick(() => this.workspace.movePin(row, 'up').catch(() => undefined)).id('agents.menu.pin_up')
        MenuItem({ content: tr('pin_move_down') }).enabled(this.workspace.canMovePin(row, 'down'))
          .onClick(() => this.workspace.movePin(row, 'down').catch(() => undefined)).id('agents.menu.pin_down')
      }
      if (this.workspace.canInterrupt(row)) {
        MenuItem({ content: tr('agent_interrupt') }).enabled(!this.workspace.busy).onClick(() => this.interruptRow(row))
      }
      SecondaryMenuItems(this.agentRowActions(row, 'more').slice(1, 2),
        (item: SecondaryAction) => this.runAgentRowAction(row, item, 'more'))
      if (this.workspace.isSpacePinned(row) || spaceName) {
        MenuItem({ content: tr(this.workspace.isSpacePinned(row) ? 'agent_unpin_space' : 'agent_pin_space') })
          .enabled(this.workspace.rowOnline(row) && !this.workspace.busy)
          .onClick(() => this.workspace.togglePin(row, true).catch(() => undefined))
        MenuItem({ content: tr(this.workspace.isSpaceMuted(row) ? 'agent_unmute_space' : 'agent_mute_space') })
          .enabled(this.workspace.rowOnline(row) && !this.workspace.busy)
          .onClick(() => this.workspace.toggleMute(row, true).catch(() => undefined))
      }
      SecondaryMenuItems(this.agentRowActions(row, 'more').slice(2, 2 + Number(this.workspace.canMarkSeen(row)) + Number(this.workspace.canRename(row))),
        (item: SecondaryAction) => this.runAgentRowAction(row, item, 'more'))
      if (this.model.canAutoRenameAgent(row)) {
        MenuItem({ content: tr('agent_auto_rename') })
          .enabled(!this.workspace.busy && !this.model.isAutoRenamingRow(row))
          .onClick(() => { void this.triggerAutoRename(row); })
          .id('agents.menu.autoname')
      }
      SecondaryMenuItems(this.agentRowActions(row, 'more').slice(2 + Number(this.workspace.canMarkSeen(row)) + Number(this.workspace.canRename(row))),
        (item: SecondaryAction) => this.runAgentRowAction(row, item, 'more'))
    }
  }

  private groupTitle(group:AgentWorkspaceGroup):string {
    if (group.titleKey) return tr(group.titleKey).replace('{agent}',group.machineName);
    return tr(STATE_LABELS[group.id] || '') || group.machineName;
  }
  private appCountKeys(group:AgentWorkspaceGroup):string[] {
    return ['needs_you','error','working','unread','backgroundWaiting','idle'].filter((key:string)=>Wire.number(group.stateCounts,key)>0);
  }
  private appCountColor(key:string):ResourceColor {
    return key === 'needs_you' ? Colors.needs : key === 'error' ? Colors.danger : key === 'working' || key === 'backgroundWaiting' ? Colors.working : key === 'unread' ? Colors.unread : Colors.tertiary;
  }
  private appCountLabel(group:AgentWorkspaceGroup,key:string):string {
    const name = key === 'error' ? 'agent_group_error' : key === 'unread' ? 'agent_group_done' : key === 'backgroundWaiting' ? 'agent_group_background' : key;
    return String(Wire.number(group.stateCounts,key)) + ' ' + tr(name);
  }
  @Builder activityMark(param: AgentGroupHeaderParam) {
    if (param.value.id === 'app/desktop/claude code') Image($r('app.media.project_agent_claude')).width(18).height(18).objectFit(ImageFit.Contain)
    else if (param.value.id === 'app/desktop/codex') Image($r('app.media.project_agent_openai')).width(18).height(18).objectFit(ImageFit.Contain).fillColor(Colors.ink)
    else if (param.value.id.startsWith('app/desktop/') && param.value.presentation!=='app-project') Text(param.value.machineName.slice(0,1).toUpperCase()).fontSize('15vp').minFontScale(1).maxFontScale(1).fontWeight(FontWeight.Bold).fontColor(Colors.ink)
    else if (param.value.presentation === 'app-project') SymbolGlyph(Symbols.folder).fontSize('16vp').fontColor([Colors.secondary])
    else if (param.value.id === 'app/other') SymbolGlyph(Symbols.agents).fontSize('16vp').fontColor([Colors.secondary])
    else Text('›_').fontSize('11vp').minFontScale(1).maxFontScale(1).fontFamily('monospace').fontWeight(FontWeight.Medium).fontColor(Colors.secondary)
      .width(18).height(14).textAlign(TextAlign.Center).border({width:1,color:Colors.secondary,radius:3}).accessibilityLevel('no')
  }
  @Builder needsYouHeader(binding: BoundAgentGroup | AgentGroupHeaderParam) {
    Button({type:ButtonType.Normal}) {
      Row({space:6}) {
        Text(this.groupTitle(binding.value)).fontSize(Tokens.typeSize('sectionHeader', this.isCompact)).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader')).fontWeight(600)
          .fontColor(Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.phone_agent_section_ink') : Colors.secondary)
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        if (binding.value.totalRowCount>0) {
          Text(binding.value.totalRowCount>99?'99+':String(binding.value.totalRowCount)).fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontFeature(Tokens.tabularNumerals).fontWeight(FontWeight.Bold).textAlign(TextAlign.Center)
            .fontColor(Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.phone_agent_count_ink') : Colors.needs)
            .padding({left:6,right:6,top:2,bottom:2})
            .constraintSize({minWidth:PhoneStyle.formSize(20.33,23.67,this.environment.fontScale),minHeight:PhoneStyle.formSize(18.33,25.67,this.environment.fontScale)})
            .backgroundColor(Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.phone_agent_count_fill') : Colors.control)
            .borderRadius(Tokens.radiusCapsule)
        }
        Blank().layoutWeight(1)
        if (binding.value.folded) SymbolGlyph(Symbols.expand).fontSize(Tokens.interfaceFontVp(12,this.environment.fontScale)).fontColor([Colors.tertiary])
      }.width('100%').padding({left:20,right:20})
    }.width('100%').constraintSize({minHeight:PhoneStyle.formSize(40.33,47.67,this.environment.fontScale)}).padding(0).backgroundColor(Color.Transparent)
      .accessibilityText(this.groupTitle(binding.value)+' · '+String(binding.value.totalRowCount)+' · '+tr(binding.value.folded?'agent_expand':'agent_collapse'))
      .responseRegion([{x:0,y:-2,width:'100%',height:44},{x:0,y:0,width:'100%',height:'100%'}])
      .onClick(()=>this.toggleGroup(binding.value.id)).id('agents.group.toggle.'+binding.value.id)
  }

  @Builder groupHeader(binding: BoundAgentGroup | AgentGroupHeaderParam) {
    if (binding.value.presentation) Column() {
      if (binding.value.presentation === 'recent') Row({space:6}) {
        Text(this.groupTitle(binding.value)).fontSize(Tokens.typeSize('cardTitle', this.isCompact)).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontWeight(600).fontColor(Colors.secondary)
        this.activityTotal({ value: binding.value.totalRowCount })
      }.width('100%').constraintSize({minHeight:PhoneStyle.formSize(40.3,48,this.environment.fontScale)})
        .padding({left:20,right:20}).accessibilityGroup(true).id('agents.recent.heading')
      else Button({type:ButtonType.Normal}) {
        Row({space:6}) {
          this.activityMark({ value: binding.value })
          Text(this.groupTitle(binding.value)).fontSize(Tokens.typeSize(binding.value.presentation==='app-project' ? 'secondary' : 'sectionHeader', this.isCompact))
            .minFontScale(Tokens.typeMinScale(binding.value.presentation==='app-project' ? 'secondary' : 'sectionHeader'))
            .maxFontScale(Tokens.typeMaxScale(binding.value.presentation==='app-project' ? 'secondary' : 'sectionHeader'))
            .fontWeight(600).fontColor(Colors.secondary).flexShrink(1).maxLines(2)
          if (binding.value.subtitle) Text(binding.value.subtitle).fontSize(Tokens.typeSize('label', this.isCompact)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontColor(Colors.tertiary).maxLines(1)
          Blank().layoutWeight(1)
          ForEach(this.appCountKeys(binding.value),(key:string)=>{
            Row({space:4}) {
              Circle().width(6).height(6).fill(this.appCountColor(key))
              Text(String(Wire.number(binding.value.stateCounts,key))).fontSize(Tokens.typeSize('label', this.isCompact)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontFeature(Tokens.tabularNumerals).fontWeight(600).fontColor(Colors.secondary)
            }.accessibilityGroup(true).accessibilityText(this.appCountLabel(binding.value,key)).id('agents.app.count.'+key)
          },(key:string)=>key)
          this.activityTotal({ value: binding.value.totalRowCount })
          SymbolGlyph(Symbols.down).fontSize('12vp').fontColor([Colors.secondary])
            .rotate({angle:binding.value.folded ? -90 : 0}).animation(Motion.state(this.environment.reduceMotion))
        }.width('100%')
      }.width('100%').constraintSize({minHeight:binding.value.presentation==='app-project' ?
        PhoneStyle.formSize(56.3,64,this.environment.fontScale) : PhoneStyle.formSize(64,78,this.environment.fontScale)})
       .padding({left:20,right:20,top:binding.value.presentation==='app-project' ? 0 : 18})
       .backgroundColor(binding.value.presentation==='app-project' ? Colors.surface : Color.Transparent)
       .borderRadius({topLeft:binding.value.firstProject ? 26:0,topRight:binding.value.firstProject ? 26:0,
         bottomLeft:binding.value.lastProject && binding.value.folded ? 26:0,bottomRight:binding.value.lastProject && binding.value.folded ? 26:0})
       .accessibilityText([this.groupTitle(binding.value),binding.value.subtitle,tr(binding.value.folded ? 'agent_expand' : 'agent_collapse'),
         ...this.appCountKeys(binding.value).map((key:string)=>this.appCountLabel(binding.value,key)),String(binding.value.totalRowCount)]
         .filter((part:string)=>!!part).join(' · '))
       .onClick(()=>this.toggleGroup(binding.value.id)).id('agents.group.toggle.'+binding.value.id)
    }.width('100%').padding({left:4,right:4})
    else if (this.compactRoot && !this.rail && binding.value.id==='state/needs') Column() {
      this.needsYouHeader(binding)
    }.width('100%').padding({left:this.floatingStatusCards?16:4,right:this.floatingStatusCards?16:4,top:20})
    else Column({ space: 4 }) {
      Row({ space: 6 }) {
        Button({ type: ButtonType.Normal }) {
          Row({ space: 6 }) {
            Text(this.groupTitle(binding.value))
              .fontSize(Tokens.typeSize('secondary', this.isCompact)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontWeight(FontWeight.Medium).fontColor(Colors.ink).flexShrink(1).maxLines(this.narrowRow() ? 4 : 2)
            Text(String(this.groupHeaderCount(binding.value))).fontSize(Tokens.typeSize('caption', this.isCompact)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
            Blank().layoutWeight(1)
            SymbolGlyph(Symbols.down).fontSize('12vp').fontColor([Colors.secondary])
              .rotate({ angle: binding.value.folded ? -90 : 0 }).animation(Motion.state(this.environment.reduceMotion))
          }.width('100%').constraintSize({ minHeight: 44 })
        }.layoutWeight(1).padding({ left: 4, right: 5 }).backgroundColor(Color.Transparent)
          .accessibilityText(this.groupTitle(binding.value) + ' · ' +
            String(this.groupHeaderCount(binding.value)) + ' · ' + tr(binding.value.folded ? 'agent_expand' : 'agent_collapse'))
          .onClick(() => this.toggleGroup(binding.value.id)).id('agents.group.toggle.' + binding.value.id)
        if (binding.value.id === 'pinned' && binding.value.totalRowCount > 1 && !this.rail && !binding.value.folded) {
          Button(tr(this.pinnedReordering ? 'pin_reorder_done' : 'pin_reorder_toggle'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: 30 })
            .padding({ left: 10, right: 10, top: 4, bottom: 4 })
            .responseRegion(ButtonStyles.barTouchRegion(30))
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.pinnedReordering ? Colors.onAction : Colors.link)
            .backgroundColor(this.pinnedReordering ? Colors.action : Colors.control)
            .onClick(() => {
              Haptics.selection();
              this.pinnedReordering = !this.pinnedReordering;
            })
            .id('agents.pinned.reorder')
        }
      }.width('100%').alignItems(VerticalAlign.Center)
    }.width('100%').padding({ top: 6 }).alignItems(HorizontalAlign.Start)
  }
  private groupHeaderCount(group: AgentWorkspaceGroup): number {
    const held = group.id === 'state/done' || group.id === 'state/unread' || group.id === 'state/just_finished'
      ? group.heldSeenIds.length : 0;
    return Math.max(0, group.totalRowCount - held);
  }
  @Builder activityTotal(param: AgentCountParam) {
    Text(String(param.value)).fontSize(Tokens.typeSize('caption', this.isCompact)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontFeature(Tokens.tabularNumerals).fontWeight(600).fontColor(Colors.secondary)
      .padding({left:6,right:6,top:1,bottom:1}).backgroundColor(Colors.control).borderRadius(Tokens.radiusBadge)
  }

  /** By Status sections, Pinned and Needs you say how many rows they hold, as iOS's section headers. */
  private groupTotal(group: AgentWorkspaceGroup): string {
    return (STATE_TOTAL_GROUPS.includes(group.id) || group.id.startsWith('state/')) && group.totalRowCount ? String(group.totalRowCount) : '';
  }

  /** What waits for the user in a computer or space, on its header even while it is folded (DESIGN_SYSTEM 3.4). */
  private groupNeeds(group: AgentWorkspaceGroup): string {
    const count = Wire.number(group.stateCounts, 'needs_you');
    return count ? String(count) + ' ' + tr('needs_you') : '';
  }

  private groupCounts(group: AgentWorkspaceGroup): string {
    const values: string[] = [];
    const labels: Record<string, string> = {'error': 'agent_group_error', 'working': 'working', 'unread': 'agent_group_done',
      'idle': 'agent_group_idle', 'unknown': 'unknown'};
    ['error', 'working', 'unread', 'idle', 'unknown'].forEach((key) => {
      const count = Wire.number(group.stateCounts, key);
      if (count) values.push(String(count) + ' ' + tr(labels[key]));
    });
    if (!group.folded && group.totalRowCount > group.rows.length) values.push(String(group.totalRowCount - group.rows.length) + ' ' + tr('agent_group_more_idle'));
    return values.join(' · ');
  }

  private rowStatus(presentation: AgentRowPresentation): string {
    if (presentation.tone === 'background') return tr('agent_group_background');
    return presentation.status ? tr(presentation.status) : '';
  }
  private needsStatusLabel(groupId: string): boolean {
    return groupId !== 'pinned' && !groupId.startsWith('state/');
  }

  private rowStatusColor(presentation: AgentRowPresentation): ResourceColor {
    const state = presentation.tone;
    if (presentation.tone === 'background') return Colors.working;
    if (state === 'needs_you') return Colors.needs;
    if (state === 'error') return Colors.danger;
    if (state === 'working') return Colors.working;
    if (state === 'done') return Colors.unread;
    return Colors.secondary;
  }

  private rowTime(presentation: AgentRowPresentation): string {
    if (!Number.isFinite(presentation.updatedAt)) return '';
    const elapsed = Math.floor(((this.clock || Date.now()) - presentation.updatedAt) / 1000);
    // A row newer than the last tick reads as just now; only a clock far behind the hub hides the time.
    if (elapsed < -60) return '';
    if (elapsed < 60) return tr('agent_time_just_now');
    if (elapsed < 3600) return String(Math.floor(elapsed / 60)) + tr('agent_time_minute_suffix');
    if (elapsed < 86400) return String(Math.floor(elapsed / 3600)) + tr('agent_time_hour_suffix');
    return String(Math.floor(elapsed / 86400)) + tr('agent_time_day_suffix');
  }

  /** Collapse all / Expand all: side by side, or full width one above the other with large text. */
  @Builder foldAllButton(fold: boolean, stacked: boolean) {
    Button(tr(fold ? 'agent_collapse_all' : 'agent_expand_all')).attributeModifier(ButtonStyles.secondary)
      .width(stacked ? '100%' : 'auto').layoutWeight(stacked ? 0 : 1)
      .enabled(this.workspace.canFoldAll(fold, this.taskSections)).onClick(() => this.foldAll(fold)).id(fold ? 'agents.collapse_all' : 'agents.expand_all')
  }

  @Builder filterSheet() {
    Column() {
      if (this.model.profiles.length > 1 || this.workspace.currentHubOnly) {
        Row({ space: Tokens.page }) {
          Text(tr('phone_agents_current_hub')).fontSize(Tokens.typeSize('bodyUi', this.isCompact)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1)
          Toggle({ type: ToggleType.Switch, isOn: this.workspace.currentHubOnly })
            .accessibilityText(tr('phone_agents_current_hub')).id('agents.current_hub')
            .onChange((value: boolean) => this.workspace.setCurrentHubOnly(value))
        }.width('100%').constraintSize({ minHeight: Tokens.header }).alignItems(VerticalAlign.Center)
        Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
      }
      Row({ space: Tokens.page }) {
        Text(tr('agent_filter_machine')).fontSize(Tokens.typeSize('bodyUi', this.isCompact)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1)
        Select(this.machineSelectOptions()).selected(this.machineIndex()).value(this.machineLabel())
          .attributeModifier(SelectStyles.inline).constraintSize({ minHeight: Tokens.touch, maxWidth: '68%' })
          .onSelect((index: number) => this.selectMachine(index)).id('agents.machine_filter')
      }.width('100%').constraintSize({ minHeight: Tokens.header }).alignItems(VerticalAlign.Center)
      Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
      if (this.workspace.historySupported()) {
        Row({ space: Tokens.page }) {
          Text(tr('agent_history')).fontSize(Tokens.typeSize('bodyUi', this.isCompact)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1)
          Toggle({ type: ToggleType.Switch, isOn: this.workspace.history })
            .onChange((value: boolean) => this.workspace.setHistory(value))
            .accessibilityText(tr('agent_history')).id('agents.history')
        }.width('100%').alignItems(VerticalAlign.Center).constraintSize({ minHeight: Tokens.header })
        Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
      }
      if (this.directoryPlacement.visibility.get('core/agents.directory-grouping') !== 'hidden') Row({ space: Tokens.page }) {
        Text(tr('grouping')).fontSize(Tokens.typeSize('bodyUi', this.isCompact)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink).layoutWeight(1)
        Select(this.availableGroupings.map((key:string) => ({ value: tr(agentGroupingLabels[key]) } as SelectOption)))
          .selected(this.groupingIndex()).value(tr(agentGroupingLabels[this.workspace.groupingMode]))
          .attributeModifier(SelectStyles.inline).constraintSize({ minHeight: Tokens.touch, maxWidth: '68%' })
          .onSelect((index: number) => this.selectGrouping(index)).id('agents.grouping')
      }.width('100%').constraintSize({ minHeight: Tokens.header }).alignItems(VerticalAlign.Center)
      Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
      if (this.environment.fontScale >= 1.5) {
        Column({ space: Tokens.gap }) { this.foldAllButton(true, true); this.foldAllButton(false, true) }.width('100%').padding({ top: Tokens.gap, bottom: Tokens.gap })
      } else {
        Row({ space: Tokens.gap }) { this.foldAllButton(true, false); this.foldAllButton(false, false) }.width('100%').padding({ top: Tokens.gap, bottom: Tokens.gap })
      }
    }.alignItems(HorizontalAlign.Start).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.gap, bottom: Tokens.page + this.filterInset }).width('100%')
      .id(this.filterNodeId).onAreaChange(() => this.measureFilters())
  }

  private isRowSelected(binding: BoundAgentRow | AgentRowBindingRef): boolean {
    return this.selectionVisible && this.workspace.selectedKey === binding.presentation.selectionKey;
  }
  private cardTitle(card:AgentDecisionCard,binding: BoundAgentRow | AgentRowBindingRef):string {
    if (card.request.kind==='plan') return tr('phone_agent_plan_approval');
    if (card.request.kind==='permission') return tr('phone_agent_needs_approval');
    if (card.request.kind==='question') return tr('phone_agent_asks').replace('{agent}',card.questionAgent(binding.bound.value) || tr('agent'));
    return tr('needs_you');
  }

  private decisionPreview(card:AgentDecisionCard):string {
    if (card.request.kind==='permission') {
      const tool=interactionToolName(card.request);
      if (tool && card.preview.startsWith(tool+': ')) {
        return tr('phone_agent_permission_preview').replace('{tool}',() => tool).replace('{target}',() => plainPreview(card.preview.slice(tool.length+2)));
      }
    }
    return plainPreview(card.preview);
  }

  @Computed get decisionButtonHeight():number { return PhoneStyle.formSize(28,35.33,this.environment.fontScale); }

  private choiceLabel(card:AgentDecisionCard, choice:string):string {
    if (card.request.kind==='permission') return tr(choice==='deny' ? 'phone_agent_deny_choice' : card.namedPermissionAgent ? 'approve' : 'allow');
    return recommendedOptionTitle(choice) ?? choice;
  }
  private choiceRecommended(card:AgentDecisionCard, choice:string):boolean {
    return card.request.kind==='question' && recommendedOptionTitle(choice)!==undefined;
  }
  private choiceHeight(card:AgentDecisionCard,choice:string):number {
    return this.choiceRecommended(card,choice) ? PhoneStyle.formSize(29.33,36.67,this.environment.fontScale) : this.decisionButtonHeight;
  }
  private choiceMaterial(prominent:boolean):LinearGradientOptions | undefined {
    if (!Colors.systemControls || Colors.styleID!=='glass') return undefined;
    const fill=prominent ? $r('app.color.phone_agent_allow_fill') : $r('app.color.phone_agent_quick_fill');
    const light=prominent ? $r('app.color.phone_agent_allow_highlight') : $r('app.color.phone_agent_quick_highlight');
    const edge=2/this.decisionButtonHeight;
    return {direction:GradientDirection.Bottom,colors:[[light,0],[fill,edge],[fill,1-edge],[light,1]]};
  }

  @Builder decisionChoices(card:AgentDecisionCard,binding: BoundAgentRow | AgentRowBindingRef) {
    Scroll() {
      Row({space:8}) {
        ForEach(card.quickOptions(),(choice:string) => {
          Button({type:ButtonType.Capsule}) {
            Row({space:6}) {
              Text(this.choiceLabel(card,choice)).fontSize(String(PhoneStyle.formSize(15,20.33,this.environment.fontScale))+'vp')
                .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .maxLines(1).fontWeight(FontWeight.Medium).fontColor(card.request.kind==='permission' && choice==='allow' ? Colors.onAction :
                  Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.phone_agent_quick_ink') : Colors.link)
              if (this.choiceRecommended(card,choice)) {
                Text(tr('phone_agent_recommended')).fontSize(Tokens.typeSize('label', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
                  .lineHeight(PhoneStyle.settingsExampleLineHeight(14.33,21.67,this.environment.fontScale)).maxLines(1)
                  .fontWeight(FontWeight.Medium).fontColor($r('app.color.phone_agent_recommended_ink'))
                  .padding({left:8,right:8,top:2.5,bottom:2.5}).backgroundColor($r('app.color.phone_agent_recommended_fill')).borderRadius(Tokens.capsule)
              }
            }
          }.constraintSize({minHeight:this.choiceHeight(card,choice)}).padding({left:card.request.kind==='permission'?10:10.5,right:card.request.kind==='permission'?10:10.5}).flexShrink(0)
            .backgroundColor(card.request.kind==='permission' && choice==='allow' ? Colors.action :
              Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.phone_agent_quick_fill') : Colors.surface)
            .linearGradient(this.choiceMaterial(card.request.kind==='permission' && choice==='allow'))
            .outline({width:Colors.systemControls && Colors.styleID==='glass' && !(card.request.kind==='permission' && choice==='allow') ? 0.5 : 0,
              color:$r('app.color.phone_agent_quick_edge'),radius:Tokens.capsule})
            .responseRegion({x:0,y:(this.choiceHeight(card,choice)-44)/2,width:'100%',height:44})
            .accessibilityText(this.choiceRecommended(card,choice) ?
              tr('phone_agent_recommended_accessible').replace('{value}',() => this.choiceLabel(card,choice)) : this.choiceLabel(card,choice))
            .scale({x:this.pressedChoiceKey === card.request.id+':'+choice ? MotionTokens.pressScale : 1,
              y:this.pressedChoiceKey === card.request.id+':'+choice ? MotionTokens.pressScale : 1})
            .animation(Motion.release(this.environment.reduceMotion))
            .onTouch((event:TouchEvent) => {
              const tag = card.request.id+':'+choice;
              if (event.type === TouchType.Down) this.pressedChoiceKey = tag;
              else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
                if (this.pressedChoiceKey === tag) this.pressedChoiceKey = '';
              }
            })
            .enabled(this.active && this.decisions.enabled(this.model,binding.bound.value,card))
            .onClick(() => {
              Haptics.tap();
              this.decisions.answer(this.model,binding.bound.value,card,choice,util.generateRandomUUID(),this.workspace.actionTicket(binding.bound.value))
                .then(() => { if (!this.decisions.error) Haptics.success(); else Haptics.error(); })
                .catch(() => { Haptics.error(); });
            })
            .id('agents.answer.'+card.request.id+'.'+choice)
        },(choice:string)=>choice)
      }
    }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).align(Alignment.Start).width('100%')
  }

  @Builder needsYouCards(binding: AgentRowBindingRef) {
    ListItem() {
      Column() {
        AgentFamilyLine({workspace:this.workspace,row:binding.bound.value,preferTab:this.model.directoryOwnerFor(binding.bound.value)?.useHerdrTabName ?? this.model.useHerdrTabName,inset:20,expandable:this.workspace.groupingMode==='state',
          open:() => this.openRow(binding.bound.value),content:() => { this.decisionContent(binding) }})
        this.pinnedAgentRowActions({ row: binding.bound.value })
        if (!this.detachedDecisionRows && !this.endsSurface(binding.row,'state/needs')) {
          Divider().strokeWidth(1).color(Colors.systemControls && Colors.styleID==='glass' ?
            $r('app.color.phone_agent_session_separator') : Colors.divider).margin({left:20,right:20})
        }
      }.width('100%').alignItems(HorizontalAlign.Start).backgroundColor(Colors.surface)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: this.detachedDecisionRows || this.startsSurface(binding.row,'state/needs') ? 26 : 0 })
        .shadow(this.detachedDecisionRows || this.startsSurface(binding.row,'state/needs') ? PhoneStyle.cardElevation(this.environment.dark) : { radius: 0, color: Color.Transparent })
        .borderRadius({topLeft:this.detachedDecisionRows || this.startsSurface(binding.row,'state/needs') ? 26:0,
          topRight:this.detachedDecisionRows || this.startsSurface(binding.row,'state/needs') ? 26:0,
          bottomLeft:this.detachedDecisionRows || this.endsSurface(binding.row,'state/needs') ? 26:0,
          bottomRight:this.detachedDecisionRows || this.endsSurface(binding.row,'state/needs') ? 26:0})
    }.margin({left:this.floatingStatusCards?16:4,right:this.floatingStatusCards?16:4,
      top:this.detachedDecisionRows?4:0,bottom:this.detachedDecisionRows?4:0})
      .onVisibleAreaChange([0,1],(visible:boolean,ratio:number) => this.onVisible(binding.bound.value,visible ? ratio : 0))
      .onDisAppear(() => this.onVisible(binding.bound.value,0)).bindContextMenu(this.rowMenu(binding),ResponseType.LongPress)
      .id('agent.'+binding.bound.value.group+'.'+binding.bound.value.manager+'.'+binding.bound.value.machine+'.'+binding.bound.value.id)
  }

  @Builder decisionContent(binding: AgentRowBindingRef) {
    Column() {
      ForEach(this.decisions.forSession(this.model,binding.bound.value),(card:AgentDecisionCard,index:number) => {
        Column({space:12}) {
          Button({type:ButtonType.Normal}) {
            Row({space:8}) {
              AgentNeedsYouMark({kind:card.request.kind,fontScale:this.environment.fontScale,surface:Colors.surface})
              Column({space:3}) {
                Text(this.cardTitle(card,binding)).fontSize(Tokens.typeSize('cardTitle', this.isCompact)).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontWeight(600)
                  .lineHeight(PhoneStyle.settingsExampleLineHeight(20.33,27.67,this.environment.fontScale)).maxLines(2).fontColor(Colors.ink)
                if (!index) Text([this.rowTitle(binding),this.model.machineName(card.machine)].filter((v:string)=>!!v).join(' · '))
                  .fontSize(Tokens.typeSize('label', this.isCompact)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).lineHeight(Tokens.typeLineHeightVp('label', this.environment.fontScale, this.isCompact))
                  .fontColor(Colors.secondary).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
                if (this.cardWaitLine(card, binding.presentation).text) {
                  Text(this.cardWaitLine(card, binding.presentation).text)
                    .fontSize(Tokens.typeSize('label', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(this.waitTint(this.cardWaitLine(card, binding.presentation).tone))
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                    .id('agents.needs.time.' + card.request.id)
                }
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              SymbolGlyph(Symbols.expand).fontSize(Tokens.interfaceFontVp(12,this.environment.fontScale)).fontWeight(600).fontColor([Colors.tertiary])
            }.width('100%')
          }.width('100%').constraintSize({minHeight:0}).padding(0).backgroundColor(Color.Transparent)
            .responseRegion([{x:0,y:-12,width:'100%',height:44},{x:0,y:0,width:'100%',height:'100%'}])
            .onClick(() => this.openRow(binding.bound.value)).id('agents.request.'+card.request.id)
          if (card.preview) Text(this.decisionPreview(card))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.isCompact))
            .fontColor(Colors.ink).maxLines(3).textAlign(TextAlign.Start)
            .width('100%').onClick(() => this.openRow(binding.bound.value)).id('agents.preview.'+card.request.id)
          if (card.quickOptions().length) this.decisionChoices(card,binding)
        }.width('100%').alignItems(HorizontalAlign.Start).padding({left:20,right:20,top:index===0?19:20})
      },(card:AgentDecisionCard) => card.key + ':' + card.request.revision + ':' + card.request.status + ':' + fastTextHash(card.request.raw))
    }.width('100%').padding({bottom:19})
  }

  private familySortRow(binding: BoundAgentRow): ResourceRow {
    const row = binding.bound.value;
    return binding.presentation.indented ? this.workspace.relations.root(row) || row : row;
  }

  @Computed get orderedNeedsRows():BoundAgentRow[] {
    const group=this.groupBindings.find((item:BoundAgentGroup):boolean=>item.value.id==='state/needs');
    if (!group) return [];
    return group.rows.slice().sort((a:BoundAgentRow,b:BoundAgentRow) =>
      this.decisions.waitingSince(this.model,this.familySortRow(a))-this.decisions.waitingSince(this.model,this.familySortRow(b)));
  }
  @Computed get detachedDecisionRows():boolean { return this.floatingStatusCards || this.displayedAgentStyle==='beautiful'; }
  private displayRows(group:BoundAgentGroup):BoundAgentRow[] {
    return this.compactRoot && !this.rail && group.value.id==='state/needs' ? this.orderedNeedsRows : group.rows;
  }
  private startsSurface(row:BoundAgentRow,id:string):boolean {
    return this.compactRoot && !this.rail && id==='state/needs' ? this.orderedNeedsRows[0]===row : row.first;
  }
  private endsSurface(row:BoundAgentRow,id:string):boolean {
    return this.compactRoot && !this.rail && id==='state/needs' ? this.orderedNeedsRows[this.orderedNeedsRows.length-1]===row : row.last;
  }
  private groupRowTemplateId(row: BoundAgentRow, groupId: string): string {
    const hasDecisions = this.compactRoot && !this.rail && groupId === 'state/needs' &&
      this.decisions.forSession(this.model, row.bound.value).length > 0;
    return classifySessionRowTemplate(
      this.compactRoot,
      this.rail,
      groupId,
      hasDecisions,
      !!row.presentation.activity
    );
  }

  @Builder groupRow(binding:BoundAgentRow,groupId:string,endOfSurface:boolean=true,underProject:boolean=false) {
    if (this.compactRoot && !this.rail && groupId==='state/needs' && this.decisions.forSession(this.model,binding.bound.value).length)
      this.needsYouCards({ bound: binding.bound, presentation: binding.presentation, row: binding })
    else if (this.compactRoot && !this.rail && binding.presentation.activity)
      this.activityRow({ bound: binding.bound, presentation: binding.presentation, row: binding, groupId: groupId, endOfSurface: endOfSurface, depth: 0, underProject: underProject })
    else this.agentRow({ bound: binding.bound, presentation: binding.presentation, row: binding, groupId: groupId, depth: 0, underProject: underProject, endOfSurface: !underProject || endOfSurface })
  }
  @Computed get floatingStatusCards():boolean {
    return this.compactRoot && !this.rail && this.displayedAgentStyle==='cards';
  }
  private activityPlace(binding:BoundAgentRow,groupId:string):string {
    const value=binding.presentation, agent=value.activity;
    if (!agent) return '';
    if ((this.workspace.groupingMode==='space' && agent.spaceId && groupId.endsWith('/'+agent.spaceId)) ||
      (groupId.includes('/project/') && !groupId.endsWith('/other#'))) return agent.tab;
    const place=[value.spaceName,agent.tab !== value.spaceName ? agent.tab : ''].filter((part:string)=>!!part).join(' › ');
    return [place,this.mixedMachines ? value.metadata[1] : ''].filter((part:string)=>!!part).join(' · ');
  }
  private unreadSideSpoken(row: ResourceRow): string {
    const summary = this.workspace.sideUnreadSummary(row);
    if (!summary || !summary.latestTitle) return '';
    const countPart = summary.count === 1
      ? tr('side_unread_count_one')
      : tr('side_unread_count_other').replace('{count}', String(summary.count));
    return countPart + ' · ' + tr('side_unread_reply').replace('{title}', summary.latestTitle);
  }
  @Builder pinReorderControls(param: AgentRowActionParam) {
    Row({ space: Tokens.spaceXs }) {
      Button({ type: ButtonType.Circle }) {
        SymbolGlyph($r('sys.symbol.chevron_up'))
          .fontSize('13vp')
          .fontColor([this.workspace.canMovePin(param.row, 'up') ? Colors.ink : Colors.tertiary])
      }
      .width(30)
      .height(30)
      .padding(0)
      .responseRegion(ButtonStyles.touchRegion(30))
      .backgroundColor(Colors.control)
      .enabled(this.workspace.canMovePin(param.row, 'up'))
      .accessibilityText(tr('pin_move_up'))
      .onClick(() => {
        Haptics.selection();
        this.workspace.movePin(param.row, 'up').catch(() => undefined);
      })
      .id('agents.pin.up.' + param.row.id)

      Button({ type: ButtonType.Circle }) {
        SymbolGlyph($r('sys.symbol.chevron_down'))
          .fontSize('13vp')
          .fontColor([this.workspace.canMovePin(param.row, 'down') ? Colors.ink : Colors.tertiary])
      }
      .width(30)
      .height(30)
      .padding(0)
      .responseRegion(ButtonStyles.touchRegion(30))
      .backgroundColor(Colors.control)
      .enabled(this.workspace.canMovePin(param.row, 'down'))
      .accessibilityText(tr('pin_move_down'))
      .onClick(() => {
        Haptics.selection();
        this.workspace.movePin(param.row, 'down').catch(() => undefined);
      })
      .id('agents.pin.down.' + param.row.id)
    }
    .padding({ right: Tokens.spaceS })
    .flexShrink(0)
  }

  @Builder activitySession(binding: AgentActivityRowParam, hasDisclosure: boolean) {
    Row({ space: Tokens.spaceS }) {
      if (this.batchSelection.active) {
        Stack() {
          Circle()
            .width(22)
            .height(22)
            .fill(this.isAgentBatchSelected(binding.bound.value.key()) ? Colors.action : Color.Transparent)
            .stroke(this.isAgentBatchSelected(binding.bound.value.key()) ? Colors.action : Colors.secondary)
            .strokeWidth(1.5)
          if (this.isAgentBatchSelected(binding.bound.value.key())) {
            SymbolGlyph(Symbols.check).fontSize('12vp').fontColor([Colors.onAction])
          }
        }
        .width(24)
        .height(24)
        .margin({ left: Tokens.spaceM })
        .flexShrink(0)
        .id('agents.row.check.' + binding.bound.value.id)
      }
      Column() {
        AgentDirectoryRowContent({agent:binding.presentation.activity!,display:this.displayedAgentStyle,hasFamilyControl:hasDisclosure,muted:binding.presentation.muted,
          hideState:binding.groupId.startsWith('state/') && binding.groupId!=='state/muted',age:this.rowTime(binding.presentation),place:this.activityPlace(binding.row,binding.groupId),
          showsSource:!!binding.presentation.activitySource,sourceTitle:binding.presentation.activitySource ? tr(binding.presentation.activitySource) : '',
          narrow:this.listWidth>0 && this.listWidth<296,leftInset:(binding.groupId.includes('/project/') ? 36 : 20)+16*Math.max(binding.depth,binding.presentation.indented ? 1 : 0),
          controlScale:Math.max(1,Math.min(this.environment.fontScale,67/51)),fontScale:this.environment.fontScale,
          tint:this.rowStatusColor(binding.presentation),activityList:true,active:this.active,nestedSession:binding.presentation.indented,renaming:!!(this.model.namingAgentKeys && this.model.namingAgentKeys.length > 0 && this.model.isAutoRenamingRow(binding.bound.value)),useHerdrTabName:this.model.directoryOwnerFor(binding.bound.value)?.useHerdrTabName ?? this.model.useHerdrTabName,
          sideUnread:this.workspace.sideUnreadSummary(binding.bound.value),
          onOpenUnreadSide:(sideKey: string) => this.onOpenUnreadSide(binding.bound.value, sideKey)})
      }.layoutWeight(1)
      if (binding.groupId === 'pinned' && !this.rail && this.pinnedReordering) {
        this.pinReorderControls({ row: binding.bound.value })
      }
    }.width('100%').alignItems(VerticalAlign.Center).accessibilityGroup(!(binding.groupId === 'pinned' && !this.rail && this.pinnedReordering))
      .accessibilityText([binding.presentation.provider,this.rowStatus(binding.presentation),this.rowTitle(binding),binding.presentation.rootTitle,
        this.rowTime(binding.presentation),this.unreadSideSpoken(binding.bound.value),binding.presentation.recentContent,binding.presentation.activitySource ? tr(binding.presentation.activitySource) : '',
        this.activityPlace(binding.row,binding.groupId),binding.presentation.activity?.model || '',binding.presentation.activity?.todoTitle || ''].filter((part:string)=>!!part).join(' · '))
      .onClick((event: ClickEvent) => {
        if (this.batchSelection.active) {
          this.toggleAgentSelected(binding.bound.value, event);
          return;
        }
        this.openRow(binding.bound.value);
      }).bindContextMenu(this.rowMenu(binding),ResponseType.LongPress)
      .id('agent.'+binding.bound.value.group+'.'+binding.bound.value.manager+'.'+binding.bound.value.machine+'.'+binding.bound.value.id)
  }

  @Builder activityRow(binding: AgentActivityRowParam) {
    ListItem() {
      Column() {
        if (binding.presentation.familySummary || binding.presentation.rootTitle || binding.presentation.subagents > 0) {
          AgentFamilyLine({ workspace:this.workspace, row:binding.bound.value,
            preferTab:this.model.directoryOwnerFor(binding.bound.value)?.useHerdrTabName ?? this.model.useHerdrTabName,
            inset:(binding.groupId.includes('/project/') ? 36 : 20) + 16*Math.max(binding.depth,binding.presentation.indented ? 1 : 0),
            expandable:binding.groupId!=='state/needs' || this.workspace.groupingMode==='state',open:() => this.openRow(binding.bound.value),
            accessoryTime:this.displayedAgentStyle==='avatar' ? this.rowTime(binding.presentation) : '',
            content:(shown:boolean) => { this.activitySession(binding, shown) } })
        } else {
          this.activitySession(binding, false)
        }
        this.pinnedAgentRowActions({ row: binding.bound.value })
      }.width('100%').backgroundColor(
        this.dropTargetAgentKey === binding.bound.value.key() || this.isAgentBatchSelected(binding.bound.value.key()) || this.isRowSelected(binding)
          ? Colors.selection
          : this.activeFocusedAgentKey === binding.bound.value.key()
            ? Colors.needsWash
            : this.displayedAgentStyle==='cards'?Colors.grouped:Colors.surface
      )
       .border(
         this.dropTargetAgentKey === binding.bound.value.key()
           ? { width: 2, color: Colors.link, radius: PhoneStyle.cardRadius }
           : this.isAgentBatchSelected(binding.bound.value.key()) || this.activeFocusedAgentKey === binding.bound.value.key()
             ? { width: 1.5, color: Colors.link, radius: PhoneStyle.cardRadius }
             : { width: 0, color: Color.Transparent }
       )
       .borderRadius({topLeft:!binding.underProject && this.startsSurface(binding.row,binding.groupId) && !binding.groupId.includes('/project/') ? 26:0,topRight:!binding.underProject && this.startsSurface(binding.row,binding.groupId) && !binding.groupId.includes('/project/') ? 26:0,
         bottomLeft:this.endsSurface(binding.row,binding.groupId) && binding.endOfSurface ? 26:0,bottomRight:this.endsSurface(binding.row,binding.groupId) && binding.endOfSurface ? 26:0})
    }.margin({left:this.floatingStatusCards && !binding.underProject ? 0 : 4,right:this.floatingStatusCards && !binding.underProject ? 0 : 4}).selectable(true).selected(this.isRowSelected(binding))
      .allowDrop([uniformTypeDescriptor.UniformDataType.PLAIN_TEXT, uniformTypeDescriptor.UniformDataType.TEXT])
      .onDragEnter(() => { this.dropTargetAgentKey = binding.bound.value.key(); Haptics.tick(); })
      .onDragLeave(() => { if (this.dropTargetAgentKey === binding.bound.value.key()) this.dropTargetAgentKey = ''; })
      .onDrop((event: DragEvent) => { this.handleAgentRowDrop(binding.bound.value, event); })
      .onVisibleAreaChange([0,1],(visible:boolean,ratio:number)=>this.onVisible(binding.bound.value,visible ? ratio : 0))
      .onDisAppear(()=>this.onVisible(binding.bound.value,0))
  }

  private liveTaskBinding(fallback: BoundAgentRow): BoundAgentRow {
    return this.taskRowsByKey.get(fallback.bound.value.key()) ?? fallback;
  }

  @Builder private boundTaskRow(binding: BoundAgentRow, depth: number) {
    if (this.compactRoot && !this.rail && this.liveTaskBinding(binding).presentation.activity) {
      this.activityRow({
        bound: this.liveTaskBinding(binding).bound,
        presentation: this.liveTaskBinding(binding).presentation,
        row: this.liveTaskBinding(binding),
        groupId: this.workspace.groupingMode,
        endOfSurface: true,
        depth: depth,
        underProject: false
      })
    } else {
      this.agentRow({
        bound: this.liveTaskBinding(binding).bound,
        presentation: this.liveTaskBinding(binding).presentation,
        row: this.liveTaskBinding(binding),
        groupId: this.workspace.groupingMode,
        depth: depth,
        underProject: false,
        endOfSurface: true
      })
    }
  }

  @Builder taskRow(row: ResourceRow, depth: number) {
    if (this.taskRowsByKey.has(row.key())) {
      this.boundTaskRow(this.taskRowsByKey.get(row.key())!, depth)
    }
  }
  @Builder agentSwipeStart(binding: AgentRowBindingRef) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph(this.workspace.canMarkSeen(binding.bound.value) ? Symbols.check : Symbols.expand)
          .fontSize('18vp').fontColor([this.workspace.canMarkSeen(binding.bound.value) ? Color.White : Colors.onAction])
        Text(tr(this.workspace.canMarkSeen(binding.bound.value) ? 'agent_mark_seen' : 'open'))
          .fontSize(Tokens.typeSize('caption', this.isCompact)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontWeight(FontWeight.Medium).fontColor(this.workspace.canMarkSeen(binding.bound.value) ? Color.White : Colors.onAction)
      }.padding({ left: Tokens.spaceL, right: Tokens.spaceL }).height('100%').alignItems(VerticalAlign.Center)
    }
    .backgroundColor(this.workspace.canMarkSeen(binding.bound.value) ? Colors.swipePositiveBg : Colors.action)
    .height('100%')
    .constraintSize({ minWidth: 80 })
    .onClick(() => {
      if (this.workspace.canMarkSeen(binding.bound.value)) {
        Haptics.success();
        this.workspace.markSeen(binding.bound.value).catch(() => undefined);
      } else {
        Haptics.tap();
        this.openRow(binding.bound.value);
      }
    })
  }

  @Builder agentSwipeEnd(binding: AgentRowBindingRef) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph($r(this.workspace.isMuted(binding.bound.value) ? 'sys.symbol.bell' : 'sys.symbol.bell_slash'))
          .fontSize('18vp').fontColor([Color.White])
        Text(tr(this.workspace.isMuted(binding.bound.value) ? 'unmute' : 'mute'))
          .fontSize(Tokens.typeSize('caption', this.isCompact)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontWeight(FontWeight.Medium).fontColor(Color.White)
      }.padding({ left: Tokens.spaceL, right: Tokens.spaceL }).height('100%').alignItems(VerticalAlign.Center)
    }
    .backgroundColor(Colors.swipeWarningBg)
    .height('100%')
    .constraintSize({ minWidth: 80 })
    .enabled(this.workspace.rowOnline(binding.bound.value) && !this.workspace.busy)
    .onClick(() => {
      Haptics.tap();
      this.workspace.toggleMute(binding.bound.value).catch(() => undefined);
    })
  }

  /** A row can show twice (its group and Needs you); the list reports the larger of the two. */
  private reportVisible(row: ResourceRow, copy: string, ratio: number): void {
    const key = row.key();
    this.rowVisibility.set(copy + '\n' + key, ratio);
    this.onVisible(row, Math.max(this.rowVisibility.get('list\n' + key) || 0, this.rowVisibility.get(NEEDS_GROUP + '\n' + key) || 0));
  }

  private rowSpoken(binding: BoundAgentRow | AgentRowBindingRef): string {
    const presentation = binding.presentation;
    const relation = presentation.rootTitle ? tr(presentation.relativeKind === 'side' ? 'relation_side' : 'relation_task') + ' · ' +
      tr('relation_root') + ' · ' + presentation.rootTitle : '';
    return [this.rowTitle(binding), relation, presentation.recentContent, presentation.metadata.slice(0, 2).filter((value: string) => !!value).join(' · '),
      this.rowStatus(presentation), presentation.muted ? tr('agent_group_muted') : '', presentation.familySummary || this.subagentLine(presentation)]
      .filter((value: string) => !!value).join(' · ');
  }

  private subagentLine(presentation: AgentRowPresentation): string {
    return presentation.subagents > 0 && !presentation.familySummary ? tr('agent_subagents_running').replace('{count}', String(presentation.subagents)) : '';
  }

  @Builder agentRow(binding: AgentRowRenderParam) {
    ListItem() {
      Column() {
        Row({ space: 12 }) {
          if (this.batchSelection.active && !this.rail) {
            Stack() {
              Circle()
                .width(22)
                .height(22)
                .fill(this.isAgentBatchSelected(binding.bound.value.key()) ? Colors.action : Color.Transparent)
                .stroke(this.isAgentBatchSelected(binding.bound.value.key()) ? Colors.action : Colors.secondary)
                .strokeWidth(1.5)
              if (this.isAgentBatchSelected(binding.bound.value.key())) {
                SymbolGlyph(Symbols.check).fontSize('12vp').fontColor([Colors.onAction])
              }
            }
            .width(24)
            .height(24)
            .flexShrink(0)
            .id('agents.row.check.' + binding.bound.value.id)
          }
          Stack({ alignContent: Alignment.BottomEnd }) {
            Stack() {
              if (binding.presentation.brand === 'codex') {
                Image($r('app.media.project_agent_openai')).width(18).height(18).objectFit(ImageFit.Contain).fillColor(Colors.ink)
              } else if (binding.presentation.brand === 'claude') {
                Image($r('app.media.project_agent_claude')).width(18).height(18).objectFit(ImageFit.Contain)
              } else if (agentBrand(binding.presentation.brand)) {
                Image(agentBrand(binding.presentation.brand)).width(18).height(18).objectFit(ImageFit.Contain).fillColor(agentBrandColor(binding.presentation.brand))
              } else if (binding.presentation.provider) {
                Text(binding.presentation.brandGlyph || agentBrandGlyph(binding.presentation.provider)).fontSize('16vp').minFontScale(1).maxFontScale(1).fontWeight(binding.presentation.status === 'agent_group_unread' && !binding.presentation.muted ? FontWeight.Bold : FontWeight.Medium).fontColor(Colors.ink)
              } else SymbolGlyph(Symbols.agent).fontSize('17vp').fontColor([this.rowStatusColor(binding.presentation)])
            }.width(36).height(36).backgroundColor(Colors.subtle).borderRadius(Tokens.radiusCapsule).opacity(binding.presentation.muted ? Tokens.mutedOpacity : 1)
            if (binding.presentation.tone === 'needs_you' && this.active && !this.environment.reduceMotion) {
              NeedsYouPulseDot({ dotSize: 10, tint: Colors.needs, surface: Colors.surface, bordered: true }).offset({ x: 3, y: 3 })
            } else if (binding.presentation.tone === 'working') {
              SessionWorkingDot({ diameter: 14, tint: Colors.working, surface: Colors.surface, active: this.active }).offset({ x: 4, y: 4 })
            } else if (binding.presentation.tone) {
              AgentStateMark({ tone: binding.presentation.tone })
            }
          }.width(36).height(36)
          Column({ space: 3 }) {
            Row({ space: 6 }) {
              Text(this.rowTitle(binding)).fontSize(Tokens.typeSize('cardTitle', this.isCompact)).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontWeight(binding.presentation.status === 'agent_group_unread' && !binding.presentation.muted ? FontWeight.Bold : FontWeight.Medium)
                .fontColor(Colors.ink).layoutWeight(1).maxLines(this.narrowRow() ? 4 : 1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
              if (binding.presentation.muted) { SymbolGlyph(Symbols.muted).fontSize('12vp').fontColor([Colors.secondary]) }
              if (!this.narrowRow() && this.rowTime(binding.presentation)) Text(this.rowTime(binding.presentation)).fontSize(Tokens.typeSize('label', this.isCompact)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
            }.width('100%').alignItems(VerticalAlign.Center)
            if (this.workspace.sideUnreadSummary(binding.bound.value)) {
              SideUnreadLine({
                summary: this.workspace.sideUnreadSummary(binding.bound.value)!,
                fontScale: this.environment.fontScale,
                onOpenSide: (sideKey: string) => this.onOpenUnreadSide(binding.bound.value, sideKey)
              })
            }
            if (binding.presentation.recentContent && !(this.workspace.sideUnreadSummary(binding.bound.value)?.replacesPreview)) {
              Row({ space: 6 }) {
                Text(binding.presentation.recentContent).fontSize(Tokens.typeSize('secondary', this.isCompact)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary).layoutWeight(1)
                  .maxLines(this.narrowRow() ? 4 : this.look.density === 'compact' ? 1 : 2).textOverflow({ overflow: TextOverflow.Ellipsis })
                if (!this.narrowRow() && binding.presentation.tone === 'needs_you') {
                  Text(tr('needs_you')).fontSize(Tokens.typeSize('badge', this.isCompact)).minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge')).fontWeight(FontWeight.Medium).fontColor(Colors.needs)
                    .padding({ left: 6, right: 6, top: 2, bottom: 2 }).backgroundColor(Colors.selection).borderRadius(Tokens.radiusBadge).maxLines(1)
                }
              }.width('100%').alignItems(VerticalAlign.Top)
            } else if (!this.narrowRow() && binding.presentation.tone === 'needs_you') {
              Text(tr('needs_you')).fontSize(Tokens.typeSize('badge', this.isCompact)).minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge')).fontWeight(FontWeight.Medium).fontColor(Colors.needs)
                .padding({ left: 6, right: 6, top: 2, bottom: 2 }).backgroundColor(Colors.selection).borderRadius(Tokens.radiusBadge).maxLines(1)
            }
          if (binding.presentation.rootTitle) {
            Row({space:Tokens.fine}) {
              if (binding.presentation.relativeKind === 'subtask') ToolGlyph({name:'agent', glyphSize:Tokens.meta, ink:Colors.teal})
              Text(tr('agent_family_owner').replace('{kind}',tr(binding.presentation.relativeKind === 'side' ? 'relation_side' : 'relation_task'))
                .replace('{parent}',binding.presentation.rootTitle))
                .fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary).layoutWeight(1).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
            }.width('100%')
          }
            this.rowContext({
              place: binding.presentation.place || this.rowPlace(binding.presentation),
              status: this.needsStatusLabel(binding.groupId) ? this.rowStatus(binding.presentation) : '',
              color: this.rowStatusColor(binding.presentation)
            })
            if (this.rowWaitLine(binding.presentation).text) {
              Text(this.rowWaitLine(binding.presentation).text)
                .fontSize(Tokens.typeSize('label', this.isCompact))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(this.waitTint(this.rowWaitLine(binding.presentation).tone))
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            if (this.narrowRow() && this.rowTime(binding.presentation)) {
              Text(this.rowTime(binding.presentation)).fontSize(Tokens.typeSize('caption', this.isCompact)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
            }
          }.alignItems(HorizontalAlign.Start).layoutWeight(1)
          if (!this.rail && binding.groupId === 'pinned' && this.pinnedReordering) {
            this.pinReorderControls({ row: binding.bound.value })
          } else if (!this.rail && this.dropTargetAgentKey === binding.bound.value.key()) {
            PersonaStatusPill({ tone: 'needs', label: tr('dnd_drop_hint_agent') })
          } else if (!this.rail) SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.tertiary])
        }.width('100%').alignItems(VerticalAlign.Center).justifyContent(this.rail ? FlexAlign.Center : FlexAlign.Start)
          .padding({ left: this.rail ? 5 : binding.presentation.indented ? 13 + Tokens.section : 13, right: this.rail ? 5 : 11,
            top: this.look.density === 'compact' ? 7 : 10, bottom: !this.rail && binding.presentation.familySummary ? 2 : (this.look.density === 'compact' ? 7 : 10) })

        if (!this.rail && binding.presentation.familySummary) {
          Row() {
            FamilyDisclosureButton({ label:tr(binding.presentation.familyKind), count:binding.presentation.familyCount, summary:binding.presentation.familySummary, expanded:this.workspace.familyExpanded(binding.bound.value),
              identity:binding.bound.value.key(), owner:this.rowTitle(binding), toggle:() => this.toggleFamilyRow(binding.bound.value) })
          }.width('100%').padding({ left: (binding.presentation.indented ? 57 + Tokens.section : 57) + (this.batchSelection.active ? 36 : 0), right: 11, bottom: 4 }).alignItems(VerticalAlign.Center)
            .visibility(binding.groupId === 'pinned' && this.pinnedReordering ? Visibility.None : Visibility.Visible)
        }

        this.pinnedAgentRowActions({ row: binding.bound.value })
        if (!this.endsSurface(binding.row,binding.groupId) && !this.rail) Divider().strokeWidth(0.5).color(Colors.divider).margin({ left: 57 })
      }.width('100%')
    }.accessibilityGroup(!(binding.groupId === 'pinned' && !this.rail && this.pinnedReordering)).accessibilityText(this.rowSpoken(binding))
      .selectable(true).selected(this.isRowSelected(binding)).padding({left:18*Math.min(3,Math.max(0,binding.depth))})
      .backgroundColor(
        this.dropTargetAgentKey === binding.bound.value.key() || this.isAgentBatchSelected(binding.bound.value.key()) || this.isRowSelected(binding)
          ? Colors.selection
          : this.activeFocusedAgentKey === binding.bound.value.key()
            ? Colors.needsWash
            : Colors.surface
      )
      .border(
        this.dropTargetAgentKey === binding.bound.value.key()
          ? { width: 2, color: Colors.link, radius: PhoneStyle.cardRadius }
          : this.isAgentBatchSelected(binding.bound.value.key()) || this.activeFocusedAgentKey === binding.bound.value.key()
            ? { width: 1.5, color: Colors.link, radius: PhoneStyle.cardRadius }
            : {
                width: {
                  top: !binding.underProject && this.startsSurface(binding.row, binding.groupId) ? PhoneStyle.surfaceEdgeWidth(0.5) : 0,
                  bottom: binding.endOfSurface && this.endsSurface(binding.row, binding.groupId) ? PhoneStyle.surfaceEdgeWidth(0.5) : 0,
                  left: PhoneStyle.surfaceEdgeWidth(0.5),
                  right: PhoneStyle.surfaceEdgeWidth(0.5)
                },
                color: PhoneStyle.cardBorder(this.environment.dark),
                radius: {
                  topLeft: !binding.underProject && this.startsSurface(binding.row, binding.groupId) ? PhoneStyle.cardRadius : 0,
                  topRight: !binding.underProject && this.startsSurface(binding.row, binding.groupId) ? PhoneStyle.cardRadius : 0,
                  bottomLeft: binding.endOfSurface && this.endsSurface(binding.row, binding.groupId) ? PhoneStyle.cardRadius : 0,
                  bottomRight: binding.endOfSurface && this.endsSurface(binding.row, binding.groupId) ? PhoneStyle.cardRadius : 0
                }
              }
      )
      .borderRadius({ topLeft: !binding.underProject && this.startsSurface(binding.row,binding.groupId) ? PhoneStyle.cardRadius : 0, topRight: !binding.underProject && this.startsSurface(binding.row,binding.groupId) ? PhoneStyle.cardRadius : 0,
        bottomLeft: binding.endOfSurface && this.endsSurface(binding.row,binding.groupId) ? PhoneStyle.cardRadius : 0, bottomRight: binding.endOfSurface && this.endsSurface(binding.row,binding.groupId) ? PhoneStyle.cardRadius : 0 })
      .shadow(binding.endOfSurface && this.endsSurface(binding.row, binding.groupId) ? PhoneStyle.cardElevation(this.environment.dark) : { radius: 0, color: Color.Transparent })
      .allowDrop([uniformTypeDescriptor.UniformDataType.PLAIN_TEXT, uniformTypeDescriptor.UniformDataType.TEXT])
      .onDragEnter(() => { this.dropTargetAgentKey = binding.bound.value.key(); Haptics.tick(); })
      .onDragLeave(() => { if (this.dropTargetAgentKey === binding.bound.value.key()) this.dropTargetAgentKey = ''; })
      .onDrop((event: DragEvent) => { this.handleAgentRowDrop(binding.bound.value, event); })
      .swipeAction(!this.batchSelection.active ? {
        start: {
          builder: () => { this.agentSwipeStart(binding); },
          actionAreaDistance: 56,
          onEnterActionArea: () => Haptics.selection(),
          onAction: () => {
            const row = binding.bound.value;
            if (this.workspace.canMarkSeen(row)) {
              Haptics.success();
              this.workspace.markSeen(row).catch(() => undefined);
            } else {
              Haptics.tap();
              this.openRow(row);
            }
          }
        },
        end: this.workspace.rowOnline(binding.bound.value) && !this.workspace.busy ? {
          builder: () => { this.agentSwipeEnd(binding); },
          actionAreaDistance: 56,
          onEnterActionArea: () => Haptics.selection(),
          onAction: () => {
            Haptics.tap();
            this.workspace.toggleMute(binding.bound.value).catch(() => undefined);
          }
        } : undefined,
        edgeEffect: SwipeEdgeEffect.Spring
      } : undefined)
      .onClick((event: ClickEvent) => {
        if (this.batchSelection.active) {
          this.toggleAgentSelected(binding.bound.value, event);
          return;
        }
        this.openRow(binding.bound.value);
      })
      .onVisibleAreaChange([0, 1], (visible: boolean, ratio: number) => this.reportVisible(binding.bound.value, binding.groupId === NEEDS_GROUP ? NEEDS_GROUP : 'list', visible ? ratio : 0))
      .onDisAppear(() => this.reportVisible(binding.bound.value, binding.groupId === NEEDS_GROUP ? NEEDS_GROUP : 'list', 0))
      .bindContextMenu(this.rowMenu(binding), ResponseType.LongPress)
      .id('agent.' + (binding.groupId === NEEDS_GROUP ? 'needs.' : '') + binding.bound.value.group + '.' + binding.bound.value.manager + '.' + binding.bound.value.machine + '.' + binding.bound.value.id)
  }

  @Builder rowContext(param: AgentRowContextParam) {
    if ((param.place || param.status) && this.narrowRow()) {
      Column({ space: 3 }) {
        if (param.status) Text(param.status).fontSize(Tokens.typeSize('label', this.isCompact)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontWeight(FontWeight.Medium).fontColor(param.color)
        if (param.place) Text(param.place).fontSize(Tokens.typeSize('label', this.isCompact)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontColor(Colors.secondary).maxLines(3).textOverflow({overflow:TextOverflow.Ellipsis})
      }.width('100%').alignItems(HorizontalAlign.Start)
    } else if (param.place || param.status) {
      Row({ space: 5 }) {
        if (param.status) Text(param.status).fontSize(Tokens.typeSize('label', this.isCompact)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontWeight(FontWeight.Medium).fontColor(param.color).maxLines(1)
        if (param.place) Text(param.place).fontSize(Tokens.typeSize('label', this.isCompact)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontColor(Colors.secondary).layoutWeight(1).maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }.width('100%')
    }
  }

  private rowTitle(binding: BoundAgentRow | AgentRowBindingRef): string {
    if (this.model.namingAgentKeys && this.model.namingAgentKeys.length > 0 && this.model.isAutoRenamingRow(binding.bound.value)) {
      return tr('agent_renaming');
    }
    const preferTab = this.model.directoryOwnerFor(binding.bound.value)?.useHerdrTabName ?? this.model.useHerdrTabName;
    if (preferTab && binding.presentation.herdrTabName) {
      return binding.presentation.herdrTabName;
    }
    return binding.bound.value.title || tr('agent_untitled');
  }

  private rowPlace(presentation: AgentRowPresentation): string {
    const parts: string[] = [];
    if (presentation.provider) {
      parts.push(resolveDriverDisplayTitle({
        agent: presentation.brand || presentation.provider,
        agentLabel: presentation.provider
      }, 'compact'));
    }
    if (this.mixedMachines && this.workspace.groupingMode !== 'machine' && presentation.metadata[1]) parts.push(presentation.metadata[1]);
    const folder = presentation.spaceName || (presentation.worktree || presentation.cwd || presentation.repositoryRoot).split(/[\\/]/).filter((part: string) => !!part).pop();
    if (folder && !parts.includes(folder)) parts.push(folder);
    return parts.join(' · ');
  }

  private searchVisible(): boolean {
    const position = this.directoryPlacement.visibility.get('core/agents.directory-search');
    return position === 'pinned' || position === 'more' && (this.searchOpen || !!this.workspace.search);
  }
  @Monitor('directoryPlacement')
  directoryPlacementChanged(): void {
    if (this.externalSearchControls || (!this.searchOpen && !this.workspace.search) ||
      this.directoryPlacement.visibility.get('core/agents.directory-search') !== 'hidden') return;
    this.searchField.stopEditing();
    this.resetSearchReveal();
    if (this.workspace.search) this.workspace.setSearch('');
  }
  private resetSearchReveal(): void {
    clearTimeout(this.focusTimer); this.searchOpen = false; this.setSearchEditing(false); this.focusSearch = false; this.pullY = -1; this.revealedDuringPull = false;
  }
  private trackPull(event: TouchEvent): void {
    if (event.type === TouchType.Down) this.revealedDuringPull = false;
    if (this.externalSearchControls || !this.compactRoot || !this.active || this.searchEditing || this.workspace.search ||
      this.directoryPlacement.visibility.get('core/agents.directory-search') !== 'more') return;
    if (event.type === TouchType.Down) {
      let top = false;
      try { top = this.agentScroller.currentOffset().yOffset <= 1; } catch (_) { }
      if ((top || this.searchOpen) && event.touches.length === 1) {
        this.pullX = event.touches[0].windowX; this.pullY = event.touches[0].windowY;
      } else this.pullY = -1;
    } else if (event.type === TouchType.Move && event.touches.length === 1 && this.pullY >= 0) {
      const dy = event.touches[0].windowY - this.pullY, dx = Math.abs(event.touches[0].windowX - this.pullX);
      if (Math.abs(dy) >= 48 && Math.abs(dy) > 1.5 * dx) {
        if (dy > 0 && !this.searchOpen) {
          this.revealedDuringPull = true;
          Motion.run(this.getUIContext?.(), Motion.layout(this.environment?.reduceMotion ?? false), () => { this.searchOpen = true; });
        } else if (dy < 0 && this.searchOpen) {
          Motion.run(this.getUIContext?.(), Motion.layout(this.environment?.reduceMotion ?? false), () => { this.searchOpen = false; });
        }
        this.pullY = -1;
      }
    } else this.pullY = -1;
  }
  private refreshAgents(): void {
    if (this.revealedDuringPull) { this.revealedDuringPull = false; this.refreshing = false; return; }
    this.workspace.clearFilterKept?.();
    this.reloadDecisions(); this.workspace.setReadingDetail(false);
    const refreshes:Promise<void>[] = [this.workspace.refresh(this.model), this.refreshPersonalAgents()];
    if (this.workspace.groupingMode === 'repo') refreshes.push(this.projectCatalog.refresh(this.model));
    this.refreshGroupingSupport();
    Promise.all(refreshes).catch(() => {}).finally(() => {
      if (this.active && this.workspace.isBoundTo(this.model)) this.workspace.setReadingDetail(this.readingDetail);
      this.refreshing = false;
    });
  }

  private async refreshPersonalAgents(): Promise<void> {
    if (this.rail || this.externalSearchControls) return;
    const owner = this.model;
    const scope = owner.scope();
    const generation = owner.connectionGeneration();
    const serial = ++this.personalAgentSerial;
    if (!owner.profile.id || (!owner.connected && !owner.demo)) {
      this.personalAgentCount = 0;
      return;
    }
    try {
      const repo = owner.repo();
      const rawSources = await repo.call('/api/v1/agents');
      if (serial !== this.personalAgentSerial || !owner.owns(generation, scope)) return;
      const sources = parsePersonalAgentSources(rawSources);
      const hasConfigured = sources.some((s) =>
        s.enabled && !['missing', 'disabled', 'no_accounts'].includes(s.setup) && s.accounts.length > 0
      );
      if (!hasConfigured) {
        this.personalAgentCount = 0;
        return;
      }
      const rawSessions = await repo.call('/api/v1/agents/sessions');
      if (serial !== this.personalAgentSerial || !owner.owns(generation, scope)) return;
      const summary = computePersonalAgentEntry(sources, parsePersonalAgentSessionsPage(rawSessions));
      this.personalAgentCount = summary.available ? summary.count : 0;
    } catch (_) {
      if (serial === this.personalAgentSerial) {
        this.personalAgentCount = 0;
      }
    }
  }

  @Builder personalAgentsHeadingRow() {
    ListItem() {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.spaceM }) {
          Stack({ alignContent: Alignment.Center }) {
            SymbolGlyph(Symbols.agents)
              .fontSize(Tokens.interfaceFontVp(18, this.environment.fontScale))
              .fontColor([Colors.ai])
          }
          .width(32)
          .height(32)
          .borderRadius(Tokens.radiusControl)
          .backgroundColor(Colors.aiWash)
          .flexShrink(0)

          Text(tr('personal_agents'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)

          PersonaStatusPill({ tone: 'neutral', label: String(this.personalAgentCount) })

          SymbolGlyph(Symbols.expand)
            .fontSize(Tokens.interfaceFontVp(12, this.environment.fontScale))
            .fontColor([Colors.tertiary])
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .alignItems(VerticalAlign.Center)
      }
      .width('100%')
      .padding(0)
      .backgroundColor(Colors.surface)
      .borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.radiusCard })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .accessibilityText(tr('personal_agents') + ' · ' + String(this.personalAgentCount))
      .onClick(() => {
        Haptics.tap();
        this.personalAgentsSheetOpen = true;
      })
      .id('agents.personal')
    }
    .margin({ left: this.floatingStatusCards ? 16 : 4, right: this.floatingStatusCards ? 16 : 4, top: Tokens.spaceS, bottom: Tokens.spaceXs })
  }

  @Builder sessionAccessSheet() {
    if (this.accessOpen && this.accessRow && this.model.directoryOwnerFor(this.accessRow)) {
      AgentSessionControls({ model: this.model.directoryOwnerFor(this.accessRow)!, row: this.accessRow })
    }
  }

  @Builder personalAgentsSheetBuilder() {
    PersonalAgentsSheet({
      model: this.model,
      forwardState: this.forwardState,
      onForwardNewAgent: () => {
        this.personalAgentsSheetOpen = false;
        this.onForwardNewAgent();
      },
      onClose: () => { this.personalAgentsSheetOpen = false; },
      onChanged: () => { this.refreshPersonalAgents().catch(() => undefined); }
    })
  }
  @Computed get shownQuickFilters(): string[] {
    const counts = this.workspace.filterCounts;
    const known = this.workspace.quickCountsKnown();
    // A core can return only the two pane-source counts. A missing status still has a usable filter.
    return QUICK_FILTERS.filter((key: string) => !known || key === 'all' || key === this.workspace.quickFilter ||
      (key === 'unread' && this.workspace.agentIntroducedUnreadCount > 0) ||
      typeof counts[key] !== 'number' || Wire.number(counts,key) > 0);
  }
  private quickHeight(): number { return PhoneStyle.formSize(44,57.7,this.environment.fontScale); }
  private setSearchEditing(editing:boolean): void {
    if (editing === this.searchEditing) return;
    this.searchEditing = editing; this.onSearchMode(editing);
  }
  private activateSearch(): void {
    if (this.directoryPlacement.visibility.get('core/agents.directory-search') === 'hidden') return;
    this.focusSearch = true;
    Motion.run(this.getUIContext(), Motion.layout(this.environment.reduceMotion), () => {
      this.searchOpen = true;
    });
    this.focusMountedSearch();
  }
  private focusMountedSearch(attempt:number=0): void {
    clearTimeout(this.focusTimer);
    if (!this.active || !this.searchOpen || !this.focusSearch) return;
    // ArkUI's native menu can still own focus while the new search field enters the page.
    this.focusTimer = setTimeout(() => {
      if (!this.active || !this.searchOpen || !this.focusSearch) return;
      const ui=this.getUIContext(), field=ui.getFrameNodeById('agents.search');
      if (field && field.getMeasuredSize().width > 0) {
        try { ui.getFocusController().requestFocus('agents.search'); } catch (_) { /* The outgoing menu may cover this frame. */ }
      }
      if (this.focusSearch && attempt < 8) this.focusMountedSearch(attempt + 1);
      else this.focusSearch = false;
    },45);
  }
  private headerTopInset(): number {
    if (!this.compactRoot || this.pageOriginY < 0 || !this.environment.isFullScreen) return 6;
    const ui=this.getUIContext();
    const height=ui.px2vp(this.environment.windowHeightPx), width=ui.px2vp(this.environment.windowWidthPx);
    if (height < 600 || width >= height) return 6;
    const top=Math.max(Tokens.compactStatusInset,ui.px2vp(this.environment.safeTopPx));
    // The phone shell leaves 34 points of room under its 44-point navigation bar.
    // A folded search band is 54 points shorter than its revealed field and filters.
    const firstRow=this.searchEditing ? top : top+44+34+(this.searchVisible() ? 10 : 20);
    return Math.max(0,firstRow-this.pageOriginY);
  }

  @Builder searchControl() {
    Search({value:this.workspace.search,placeholder:tr('agents_search_prompt'),controller:this.searchField})
      .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).constraintSize({ minHeight: 44 }).margin(0)
      .cancelButton({style:this.workspace.search ? CancelButtonStyle.INPUT : CancelButtonStyle.INVISIBLE})
      .textFont({size:Tokens.interfaceFontVp(17,this.environment.fontScale)}).placeholderFont({size:Tokens.interfaceFontVp(17,this.environment.fontScale)}).caretStyle({color:Colors.action})
      .onFocus(() => { this.setAgentInputFocus('search', true); if (this.compactRoot) { this.focusSearch = false; this.searchOpen = true; this.setSearchEditing(true); } })
      .onBlur(() => { this.setAgentInputFocus('search', false); if (!this.workspace.search) this.setSearchEditing(false); })
      .onChange((value: string) => { if (this.compactRoot) this.searchOpen = true; this.workspace.setSearch(value); })
      .onAppear(() => this.focusMountedSearch()).id('agents.search')
  }
  @Builder displayChoices() {
    Menu(){
      ForEach(['avatar','compact','cards','list'],(style:string)=>{
        MenuItem({content:tr('phone_agent_display_'+style)}).selected(this.look.agentDisplay===style).selectIcon(true)
          .onClick(()=>{this.look.setAgentDisplay(style);}).id('agents.display.'+style)
      },(style:string)=>style + ':' + String(this.look.agentDisplay === style) + ':' + tr('phone_agent_display_'+style))
    }
  }
  private directoryExtras(groupingInMenu: boolean): SecondaryAction[] {
    const items: SecondaryAction[] = [
      secondaryAction('core/agents.directory-search', tr('search_sessions')),
      secondaryAction('core/agents.directory-filters', tr('agent_filters_title')),
      secondaryAction('core/agents.directory-style', tr('phone_agent_display_title')),
    ];
    if (groupingInMenu && (this.compactRoot || this.directoryPlacement.visibility.get('core/agents.directory-filters') === 'hidden')) {
      items.push(secondaryAction('core/agents.directory-grouping', tr('grouping')));
    }
    if (this.showsNewAgent) items.push(secondaryAction('core/agents.directory-new-agent', tr('new_agent')));
    return secondaryActions(this.directoryPlacement, 'more', items);
  }

  @Builder groupingChoices() {
    Menu() {
      ForEach(this.availableGroupings,(key:string) => {
        MenuItem({content:tr(agentGroupingLabels[key])}).selected(key===this.workspace.groupingMode).selectIcon(true)
          .onClick(() => this.selectGrouping(this.availableGroupings.indexOf(key))).id('agents.grouping.'+key)
      },(key:string)=>key + ':' + String(key === this.workspace.groupingMode) + ':' + tr(agentGroupingLabels[key]))
    }
  }

  @Builder groupingMenu() {
    Menu() {
      if (this.directoryPlacement.visibility.get('core/agents.directory-grouping') === 'pinned') {
        ForEach(this.availableGroupings,(key:string) => {
          MenuItem({content:tr(agentGroupingLabels[key])}).selected(key===this.workspace.groupingMode).selectIcon(true)
            .onClick(() => this.selectGrouping(this.availableGroupings.indexOf(key))).id('agents.grouping.'+key)
        },(key:string)=>key + ':' + String(key === this.workspace.groupingMode) + ':' + tr(agentGroupingLabels[key]))
      }
      ForEach(this.directoryExtras(true).filter((item: SecondaryAction) => item.id !== 'core/agents.directory-filters'),(item:SecondaryAction) => {
        if (item.id === 'core/agents.directory-style') {
          MenuItem({content:item.label,builder:()=>{this.displayChoices();}}).id('agents.display')
        } else if (item.id === 'core/agents.directory-grouping') {
          MenuItem({content:item.label,builder:()=>{this.groupingChoices();}})
        } else if (item.id === 'core/agents.directory-search') {
          MenuItem({content:item.label}).onClick(()=>this.activateSearch()).id('agents.search_reveal')
        } else {
          MenuItem({content:item.label}).onClick(()=>{
            if (this.active && this.directoryPlacement.visibility.get(item.id) === 'more') this.onNewAgent();
          })
        }
      },(item:SecondaryAction)=>secondaryActionKey(item))
      if (this.compactRoot && this.model.features.includes('terminal_panes')) {
        MenuItem({content:tr('terminals_title')}).onClick(()=>{ Haptics.tap(); this.onOpenTerminals(); }).id('agents.grouping.terminals')
      }
      if (this.compactRoot ? this.directoryPlacement.visibility.get('core/agents.directory-filters') !== 'hidden' :
        this.directoryPlacement.visibility.get('core/agents.directory-filters') === 'more') {
        MenuItem({content:tr('agent_filters_title')}).onClick(()=>{
          this.agentFiltersRevealed = true;
          this.filterSheetOpen = true;
        }).id('agents.grouping.filters')
      }
    }
  }

  @Builder filterControl() {
    Row({ space: this.compactRoot ? 0 : Tokens.spaceXs }) {
      if (!this.compactRoot && this.model.features.includes('terminal_panes')) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph($r('sys.symbol.code')).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }.attributeModifier(ButtonStyles.chrome).accessibilityText(tr('terminals_title')).bindTips(tr('terminals_title'))
          .onClick(() => { Haptics.tap(); this.onOpenTerminals(); }).id('agents.terminals')
      }
      if (!this.compactRoot && this.directoryPlacement.visibility.get('core/agents.directory-filters') === 'pinned') {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(Symbols.filter).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }.attributeModifier(ButtonStyles.chrome).accessibilityText(tr('agent_filter_button'))
          .onClick(() => this.filterSheetOpen = true).id('agents.filter')
      }
      if (this.directoryPlacement.visibility.get('core/agents.directory-grouping') === 'pinned') {
        Button({type:ButtonType.Circle}) { PhoneGroupingGlyph({controlHeight:this.quickHeight()}) }
          .width(this.quickHeight()).height(this.quickHeight()).padding(0).backgroundColor(Color.Transparent)
          .accessibilityText(tr('agent_grouping_current').replace('{group}',tr(agentGroupingLabels[this.workspace.groupingMode])) + ' · ' + tr(agentSortLabelKey('priority')))
          .accessibilityCustomActions(this.directoryPlacement.visibility.get('core/agents.directory-search') === 'hidden' ?
            [] : [{name:tr('search_sessions'),onAction:()=>this.activateSearch()}])
          .bindMenu(this.groupingMenu).id('agents.grouping.quick')
      } else if (this.directoryExtras(true).length > 0 || this.compactRoot &&
        (this.model.features.includes('terminal_panes') || this.directoryPlacement.visibility.get('core/agents.directory-filters') !== 'hidden')) {
        Button({ type: ButtonType.Circle }) {
          Image(Symbols.more).width(Tokens.symbol).height(Tokens.symbol).fillColor(Colors.link)
        }.attributeModifier(ButtonStyles.chrome).accessibilityText(tr('more')).bindMenu(this.groupingMenu)
      }
      if (this.directoryPlacement.visibility.get('core/agents.directory-style') === 'pinned') {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(Symbols.appearance).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }
          .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('phone_agent_display_title')).bindMenu(this.displayChoices)
      }
    }
  }

  private revealQuickFilter(key: string): void {
    const index = this.shownQuickFilters.indexOf(key);
    if (index < 0) return;
    const chip = this.quickScroller.getItemRect(index);
    if (chip.width > 0 && chip.x >= 0 && chip.x + chip.width <= this.quickViewportWidth) return;
    this.quickScroller.scrollToIndex(index, !this.environment.reduceMotion, ScrollAlign.AUTO);
  }

  private confirmMarkAllSeen(): void {
    const targets = this.workspace.unreadToMark();
    const count = targets.length;
    if (!count || this.workspace.busy) return;
    const admissions = targets.map((row: ResourceRow) => this.workspace.actionTicket(row));
    Haptics.tap();
    this.getUIContext().showAlertDialog({
      title: tr('agent_mark_all_seen'),
      message: formatCount(tr, 'agent_mark_all_seen_confirm_one', 'agent_mark_all_seen_confirm', count),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('agent_mark_all_seen'),
        action: () => {
          this.workspace.markAllSeen(targets.filter((_row: ResourceRow, index: number) => admissions[index]())).then((marked: number) => {
            if (marked > 0) {
              Haptics.success();
              toastCenter.success(tr('agents_marked_seen_toast').replace('{count}', String(marked)));
              nativeLiveView.syncFromModel(this.model).catch(() => {});
            }
          }).catch(() => { Haptics.error(); toastCenter.error(tr('failed')); });
        }
      }
    });
  }

  private foldedUnreadLabel(): string {
    const reveal = this.workspace.revealAgentIntroducedUnread;
    const count = this.workspace.agentIntroducedUnreadCount;
    if (this.model.isSelectiveOnlyUnread()) {
      return reveal
        ? formatCount(tr, 'agents_background_unread_shown_one', 'agents_background_unread_shown', count)
        : formatCount(tr, 'agents_background_unread_hidden_one', 'agents_background_unread_hidden', count);
    }
    return tr(reveal ? 'agents_agent_introduced_unread_shown' : 'agents_agent_introduced_unread_hidden')
      .replace('{count}', String(count));
  }
  @Builder agentIntroducedUnreadRow() {
    if (this.model.hideAgentIntroducedUnread || (this.model.hideAgentIntroducedUnreadSupported && !this.model.agentIntroducedUnreadHintDismissed && !this.model.demo)) {
      ListItem() {
        Column() {
          if (this.model.hideAgentIntroducedUnread) {
            Button({ type: ButtonType.Normal }) {
              Row({ space: 10 }) {
                SymbolGlyph(Symbols.filter).fontSize(Tokens.interfaceFontVp(15, this.environment.fontScale)).fontColor([Colors.secondary])
                Text(this.foldedUnreadLabel()).fontSize(Tokens.typeSize('secondary', this.isCompact)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).layoutWeight(1)
                Text(tr(this.workspace.revealAgentIntroducedUnread ? 'agents_agent_introduced_unread_hide' : 'agents_agent_introduced_unread_show')).fontSize(Tokens.typeSize('secondary', this.isCompact)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontWeight(FontWeight.Medium).fontColor(Colors.link).maxLines(1)
              }.width('100%').padding({ left: 16, right: 16 }).constraintSize({ minHeight: 44 })
            }.width('100%').padding(0).backgroundColor(Color.Transparent).onClick(() => { Haptics.tap(); this.workspace.toggleRevealAgentIntroducedUnread(); }).id('agents.unread.agent_introduced_filter')
          } else {
            Column({ space: 6 }) {
              Row({ space: 8 }) {
                Text(tr(this.workspace.agentIntroducedUnreadCount === 1 ? 'agents_agent_introduced_unread_hint_one' : 'agents_agent_introduced_unread_hint').replace('{count}', String(this.workspace.agentIntroducedUnreadCount))).fontSize(Tokens.typeSize('caption', this.isCompact)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary).layoutWeight(1)
                Button({ type: ButtonType.Circle }) { SymbolGlyph($r('sys.symbol.xmark')).fontSize('12vp').fontColor([Colors.tertiary]) }.width(28).height(28).responseRegion(ButtonStyles.touchRegion(28)).backgroundColor(Color.Transparent).accessibilityText(tr('agents_agent_introduced_unread_dismiss')).onClick(() => { Haptics.tap(); this.model.dismissAgentIntroducedUnreadHint(); }).id('agents.unread.agent_introduced_dismiss')
              }.width('100%').alignItems(VerticalAlign.Top)
              Button({ type: ButtonType.Normal }) { Text(tr('agents_agent_introduced_unread_enable')).fontSize(Tokens.typeSize('caption', this.isCompact)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontWeight(FontWeight.Medium).fontColor(Colors.link) }.constraintSize({ minHeight: 36 }).padding({ left: 10, right: 10, top: 4, bottom: 4 }).backgroundColor(Colors.control).borderRadius(Tokens.radiusControl).enabled(!this.model.hideAgentIntroducedUnreadSaving).onClick(() => { Haptics.tap(); this.model.setHideAgentIntroducedUnread(true).then(() => this.workspace.rebuild()); }).id('agents.unread.agent_introduced_enable')
            }.width('100%').alignItems(HorizontalAlign.Start).padding({ left: 14, right: 14, top: 10, bottom: 10 }).id('agents.unread.agent_introduced_hint')
          }
        }.width('100%').backgroundColor(Colors.surface).border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: this.compactRoot && !this.rail ? Tokens.radiusPanel : Tokens.radiusCard }).shadow(PhoneStyle.cardElevation(this.environment.dark)).borderRadius(this.compactRoot && !this.rail ? Tokens.radiusPanel : Tokens.radiusCard)
      }.margin({ left: this.floatingStatusCards ? 16 : 4, right: this.floatingStatusCards ? 16 : 4, top: 8, bottom: 4 })
    }
  }

  @Builder markAllSeenRow() {
    ListItem() {
      Button({ type: ButtonType.Normal }) {
        Row({ space: 10 }) {
          SymbolGlyph(Symbols.check)
            .fontSize(Tokens.interfaceFontVp(16, this.environment.fontScale))
            .fontColor([Colors.link])
          Text(tr('agent_mark_all_seen'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          Text(String(this.workspace.unreadToMark().length))
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .maxLines(1)
        }.width('100%').padding({ left: 16, right: 16 }).constraintSize({ minHeight: 44 })
      }
      .width('100%')
      .padding(0)
      .backgroundColor(Colors.surface)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: this.compactRoot && !this.rail ? Tokens.radiusPanel : Tokens.radiusCard })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .borderRadius(this.compactRoot && !this.rail ? Tokens.radiusPanel : Tokens.radiusCard)
      .enabled(!this.workspace.busy)
      .accessibilityText(tr('agent_mark_all_seen') + ' · ' + String(this.workspace.unreadToMark().length))
      .onClick(() => this.confirmMarkAllSeen())
      .id('agents.unread.mark_all_seen')
    }.margin({ left: this.floatingStatusCards ? 16 : 4, right: this.floatingStatusCards ? 16 : 4, top: 8, bottom: 4 })
      .transition(Motion.fadeScale(this.environment.reduceMotion, 0.96))
  }

  @Builder clearSeenRow() {
    ListItem() {
      Button({ type: ButtonType.Normal }) {
        Row({ space: 10 }) {
          SymbolGlyph($r('sys.symbol.xmark'))
            .fontSize(Tokens.interfaceFontVp(15, this.environment.fontScale))
            .fontColor([Colors.secondary])
          Text(tr('agents_clear_seen').replace('{count}', String(this.workspace.clearSeenCount())))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .layoutWeight(1)
        }.width('100%').padding({ left: 16, right: 16 }).constraintSize({ minHeight: Tokens.controlBar })
      }
      .width('100%')
      .padding(0)
      .backgroundColor(Colors.surface)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: this.compactRoot && !this.rail ? Tokens.radiusPanel : Tokens.radiusCard })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .borderRadius(this.compactRoot && !this.rail ? Tokens.radiusPanel : Tokens.radiusCard)
      .onClick(() => {
        Haptics.tap();
        this.workspace.clearFilterKept();
      })
      .id('agents.unread.clear_seen')
    }.margin({ left: this.floatingStatusCards ? 16 : 4, right: this.floatingStatusCards ? 16 : 4, top: 4, bottom: 4 })
  }

  @Builder closeSpaceSheetBuilder() {
    Column({ space: Tokens.spaceM }) {
      PersonaSheetHeader({
        title: tr('close_space_title').replace('{name}', this.closeSpaceTarget?.name || ''),
        closeIdentity: 'closeSpace.close',
        onClose: () => { if (!this.closeSpaceClosing) this.setCloseSpaceOpen(false); }
      })
      if (this.closeSpaceLoading) {
        Row() {
          LoadingProgress().width(Tokens.controlCompact).height(Tokens.controlCompact).color(Colors.link)
        }.width('100%').justifyContent(FlexAlign.Center).padding(Tokens.spaceXl)
      } else if (this.closeSpaceError) {
        Column({ space: Tokens.spaceM }) {
          Text(trError(this.closeSpaceError))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.danger)
            .width('100%')
          Button(tr('retry'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.secondary)
            .onClick(() => { if (this.closeSpaceTarget) void this.loadCloseSpacePreview(this.closeSpaceTarget); })
        }.width('100%').padding(Tokens.spaceL)
      } else if (this.closeSpacePreview) {
        Scroll() {
          Column({ space: Tokens.spaceM }) {
            if (this.closeSpacePreview.agents.length > 0) {
              PersonaSectionLabel({ text: tr('agents') })
              Column() {
                ForEach(this.closeSpacePreview.agents, (agent: SpaceCloseAgent, index: number) => {
                  if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                  Column({ space: Tokens.spaceXxs }) {
                    Text(agent.title || tr('agent_untitled'))
                      .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('bodyUi'))
                      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                      .fontColor(Colors.ink)
                      .maxLines(2)
                    Text(this.closeSpaceAgentOutcomeLabel(agent))
                      .fontSize(Tokens.typeSize('caption', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(agent.outcome === 'blocked' ? Colors.working : Colors.secondary)
                  }
                  .width('100%')
                  .alignItems(HorizontalAlign.Start)
                  .padding(Tokens.spaceM)
                  .id('closeSpace.agent')
                }, (agent: SpaceCloseAgent) => agent.sessionId + ':' + agent.outcome)
              }
              .width('100%')
              .backgroundColor(Colors.sheetCard)
              .borderRadius(Tokens.radiusCard)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusCard })
              .clip(true)
            }
            if (this.closeSpacePreview.workspace) {
              PersonaSectionLabel({ text: tr('close_space_workspace') })
              Column({ space: Tokens.spaceXs }) {
                Text(
                  this.closeSpacePreview.workspace.action === 'close'
                    ? tr('close_space_workspace_closes')
                    : (this.closeSpacePreview.workspace.reason || tr('close_space_workspace_stays'))
                )
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                  .width('100%')
                if (this.closeSpacePreview.workspace.action === 'close' && this.closeSpacePreview.workspace.dirty > 0) {
                  Text(formatCount(tr, 'close_space_dirty_one', 'close_space_dirty', this.closeSpacePreview.workspace.dirty))
                    .fontSize(Tokens.typeSize('secondary', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(Colors.working)
                    .width('100%')
                    .id('closeSpace.dirty')
                }
              }
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.sheetCard)
              .borderRadius(Tokens.radiusCard)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusCard })
            }
            Text(tr(this.closeSpacePreview.ready ? 'close_space_footer' : 'close_space_blocked'))
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
            Button(tr('close_space_confirm'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlTouch })
              .width('100%')
              .fontSize(Tokens.typeSize('buttonPrimary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .fontColor(this.closeSpacePreview.ready ? Color.White : Colors.secondary)
              .backgroundColor(this.closeSpacePreview.ready ? Colors.danger : Colors.control)
              .enabled(this.closeSpacePreview.ready && !this.closeSpaceClosing)
              .onClick(() => { void this.confirmCloseSpaceAction(); })
              .id('closeSpace.confirm')
          }
          .width('100%')
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL, bottom: Tokens.spaceXl })
        }
        .width('100%')
        .layoutWeight(1)
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }

  private showsEmptyCatalogUnavailable(): boolean {
    return this.workspace.groupingMode === 'repo' &&
      this.projectCatalog.partial &&
      !this.projectCatalog.loading &&
      !this.projectCatalog.projects.length &&
      !this.workspace.loading &&
      !this.workspace.awaitingSource() &&
      !this.workspace.currentHubOnly &&
      !this.workspace.hasRows() &&
      !this.workspace.unpinnedRows.length &&
      !this.workspace.search.trim() &&
      this.workspace.quickFilter === 'all' &&
      this.shownQuickFilters.every((key: string) => key === 'all') &&
      !this.workspace.machineFilter &&
      !this.batchSelection.active &&
      !this.searchVisible();
  }

  @Builder filters() {
    if (!this.rail) Column({ space: this.compactRoot && this.searchVisible() ? 20 : 6 }) {
      if (this.searchVisible()) {
        if (this.compactRoot) Row({space: 11}) {
          Column() { this.searchControl() }.layoutWeight(1)
          if (this.searchEditing) {
            Button({type:ButtonType.Circle}) { SymbolGlyph($r('sys.symbol.xmark')).fontSize('16vp').fontColor([Colors.ink]) }
              .width(44).height(44).padding(0).backgroundColor(Colors.control).accessibilityText(tr('cancel'))
              .onClick(() => {
                Haptics.tap();
                this.searchField.stopEditing();
                this.workspace.setSearch('');
                Motion.run(this.getUIContext(), Motion.layout(this.environment.reduceMotion), () => {
                  this.resetSearchReveal();
                });
              }).id('agents.search_cancel')
          }
        }.width('100%').transition(Motion.slideFade(this.environment.reduceMotion, -8))
        else this.searchControl()
      }
      Row({ space: this.compactRoot ? 0 : 6 }) {
        if (this.directoryPlacement.visibility.get('core/agents.directory-filters') === 'pinned' ||
          this.directoryPlacement.visibility.get('core/agents.directory-filters') === 'more' && this.agentFiltersRevealed) Stack({ alignContent: Alignment.End }) {
          List({ scroller: this.quickScroller, space: this.isCompact ? 2 : Tokens.spaceXs }) {
          ForEach(this.shownQuickFilters, (key: string) => {
            ListItem() {
              Button({ type: ButtonType.Capsule, stateEffect: false }) {
                Row({ space: this.isCompact ? 3 : Tokens.spaceXs }) {
                  if (key !== 'all' && key !== 'feishu' && key !== 'terminal') Circle().width(this.isCompact ? 4 : 5).height(this.isCompact ? 4 : 5)
                    .fill(key === 'needsYou' ? Colors.needs : key === 'unread' ? Colors.unread : key === 'working' ? Colors.working : Colors.secondary)
                  Text(tr(QUICK_LABELS[key])).fontSize(Tokens.interfaceFontVp(this.isCompact ? 13 : this.compactRoot ? 14 : 15, this.environment.fontScale))
                    .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontWeight(this.workspace.quickFilter === key ? 600 : FontWeight.Medium)
                    .fontColor(this.workspace.quickFilter === key ? Colors.link : Colors.ink).maxLines(1)
                  if (key !== 'all' && typeof this.workspace.filterCounts[key] === 'number') Text(String(Wire.number(this.workspace.filterCounts,key)))
                    .fontSize(Tokens.interfaceFontVp(this.isCompact ? 13 : this.compactRoot ? 14 : 15, this.environment.fontScale))
                    .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontFeature(Tokens.tabularNumerals).fontWeight(this.workspace.quickFilter === key ? 600 : FontWeight.Medium)
                    .fontColor(this.workspace.quickFilter === key ? Colors.link : Colors.secondary)
                }
                .backgroundColor(this.workspace.quickFilter === key ? Colors.selection : this.compactRoot ? Colors.surface : Colors.control)
                .geometryTransition(this.workspace.quickFilter === key ? Motion.geometryId('agents.quick', 'active', this.environment.reduceMotion) : '')
                .animation(this.workspace.quickFilter === key ? Motion.press(this.environment.reduceMotion) : undefined)
                .borderRadius(Tokens.capsule)
                .padding({ left: this.isCompact ? 6 : Tokens.spaceS, right: this.isCompact ? 6 : Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
                .constraintSize({ minWidth: this.compactRoot ? 0 : this.quickHeight(), minHeight: this.compactRoot ? 0 : this.quickHeight() })
              }
              .height(this.quickHeight()).constraintSize({minWidth:this.isCompact && key === 'all' ? 32 : this.compactRoot ? 36 : this.quickHeight()}).padding(0).backgroundColor(Color.Transparent)
              .accessibilityText(tr(QUICK_LABELS[key]))
              .accessibilityDescription(key !== 'all' && typeof this.workspace.filterCounts[key] === 'number' ? String(Wire.number(this.workspace.filterCounts,key)) : '')
              .accessibilitySelected(this.workspace.quickFilter === key)
              .responseRegion({x:0,y:0,width:'100%',height:this.quickHeight()})
              .onClick(() => {
                Haptics.tap();
                Motion.run(this.getUIContext(), Motion.state(this.environment.reduceMotion), () => {
                  this.workspace.setQuickFilter(key);
                });
                this.revealQuickFilter(key);
              }).id('agents.quick.' + key)
            }
          }, (key: string) => key)
        }
        .listDirection(Axis.Horizontal).alignListItem(ListItemAlign.Center).scrollBar(BarState.Off)
        .contentStartOffset(Tokens.spaceXs).contentEndOffset(28)
        .fadingEdge(true, { fadingEdgeLength: LengthMetrics.vp(Tokens.spaceL) }).edgeEffect(EdgeEffect.None)
        .width('100%').height(this.quickHeight())
        .onSizeChange((_:SizeOptions,size:SizeOptions) => { this.quickViewportWidth = Number(size.width); })
        .id('agents.quick')
          Row()
            .width(28)
            .height(this.quickHeight())
            .linearGradient({
              direction: GradientDirection.Right,
              colors: [
                [this.compactRoot ? Colors.surfaceTransparent : Colors.groupedTransparent, 0],
                [this.compactRoot ? Colors.surface : Colors.grouped, 0.8],
                [this.compactRoot ? Colors.surface : Colors.grouped, 1]
              ]
            })
            .hitTestBehavior(HitTestMode.None)
            .accessibilityLevel('no')
        }.layoutWeight(this.showsEmptyCatalogUnavailable() ? 0 : 1)
          .height(this.showsEmptyCatalogUnavailable() ? 0 : this.quickHeight())
          .visibility(this.showsEmptyCatalogUnavailable() ? Visibility.None : Visibility.Visible)
        if (this.compactRoot && (this.directoryPlacement.visibility.get('core/agents.directory-filters') === 'pinned' ||
          this.directoryPlacement.visibility.get('core/agents.directory-filters') === 'more' && this.agentFiltersRevealed)) {
          Divider().vertical(true).strokeWidth(0.75).height(24*this.quickHeight()/44).color(Colors.divider)
            .visibility(this.showsEmptyCatalogUnavailable() ? Visibility.None : Visibility.Visible)
        }
        if (!this.rail) {
          Button({ type: ButtonType.Capsule }) {
            Text(tr(this.batchSelection.active ? 'done' : 'batch_select_toggle'))
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(this.batchSelection.active ? Colors.onAction : Colors.link)
              .maxLines(1)
          }
          .constraintSize({ minHeight: this.showsEmptyCatalogUnavailable() ? 0 : Tokens.controlBar })
          .padding(this.showsEmptyCatalogUnavailable() ? 0 : { left: Tokens.spaceS, right: Tokens.spaceS })
          .margin({ left: this.showsEmptyCatalogUnavailable() ? 0 : 2 })
          .backgroundColor(this.batchSelection.active ? Colors.action : Color.Transparent)
          .accessibilityText(tr('batch_select_toggle'))
          .visibility(this.showsEmptyCatalogUnavailable() ? Visibility.None : Visibility.Visible)
          .onClick(() => this.toggleAgentBatchMode())
          .id('agents.toolbar.select')
        }
        this.filterControl()
      }.width(this.showsEmptyCatalogUnavailable() ? 'auto' : '100%')
        .alignSelf(this.showsEmptyCatalogUnavailable() ? ItemAlign.End : ItemAlign.Auto)
        .height(this.quickHeight()).borderRadius(this.compactRoot ? Tokens.radiusCapsule : 0).clip(this.compactRoot)
        .backgroundColor(this.compactRoot ? Colors.surface : Color.Transparent)
        .shadow(this.compactRoot ? PhoneStyle.cardElevation(this.environment.dark) : { radius: 0, color: Color.Transparent })
        .outlineWidth(this.compactRoot ? 0.5 : 0).outlineColor(Colors.divider).outlineRadius(Tokens.radiusCapsule)
      if (this.workspace.machineFilter) {
        Button({ type: ButtonType.Capsule }) {
          Row({ space: 5 }) {
            SymbolGlyph($r('sys.symbol.xmark')).fontSize('11vp').fontColor([Colors.link])
            Text(this.machineLabel()).fontSize(Tokens.typeSize('caption', this.isCompact)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.link).flexShrink(1).maxLines(2)
          }
        }.constraintSize({minHeight:44,maxWidth:'100%'}).padding({ left: 10, right: 10, top:3, bottom:3 }).backgroundColor(Colors.surface)
          .accessibilityText(this.machineLabel() + ' · ' + tr('clear')).onClick(() => this.selectMachine(0)).id('agents.machine.clear')
      }
    }.alignItems(HorizontalAlign.Start).padding({ left: Tokens.page, right: Tokens.page, top: this.headerTopInset(), bottom: 4 }).width('100%')
  }

  @Builder renameForm() {
    Column({ space: Tokens.gap }) {
      TextInput({ text: this.renameTitle, placeholder: tr('agent_title') }).onChange((value: string) => this.renameTitle = value)
        .onFocus(() => this.setAgentInputFocus('rename_title', true))
        .onBlur(() => this.setAgentInputFocus('rename_title', false))
        .fontSize(Tokens.typeSize('bodyUi', this.isCompact)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .constraintSize({ minHeight: Tokens.controlBar })
        .id('agents.rename_title')
      TextInput({ text: this.renameTab, placeholder: tr('agent_tab_name') }).onChange((value: string) => this.renameTab = value)
        .onFocus(() => this.setAgentInputFocus('rename_tab', true))
        .onBlur(() => this.setAgentInputFocus('rename_tab', false))
        .fontSize(Tokens.typeSize('bodyUi', this.isCompact)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .constraintSize({ minHeight: Tokens.controlBar })
        .id('agents.rename_tab')
      Row({ space: Tokens.gap }) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('save')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('save', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('save')).bindTips(tr('save')).enabled(!this.workspace.busy)
          .onClick(() => this.saveRename()).id('agents.rename_save')
      }.width('100%').justifyContent(FlexAlign.End)
      if (this.workspace.error) Text(tr(this.workspace.error)).fontSize(Tokens.typeSize('secondary', this.isCompact)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).width('100%')
    }.padding(Tokens.page).width('100%')
  }

  @Builder railAvatar(binding: AgentRowBindingRef) {
    ListItem() {
      Button({ type: ButtonType.Circle }) {
        Stack({ alignContent: Alignment.BottomEnd }) {
          Stack() {
            if (binding.presentation.brand === 'claude') {
              Image($r('app.media.project_agent_claude')).width(20).height(20).objectFit(ImageFit.Contain)
            } else if (binding.presentation.brand === 'codex') {
              Image($r('app.media.project_agent_openai')).width(20).height(20).objectFit(ImageFit.Contain).fillColor(Colors.ink)
            } else if (agentBrand(binding.presentation.brand)) {
              Image(agentBrand(binding.presentation.brand)).width(20).height(20).objectFit(ImageFit.Contain).fillColor(agentBrandColor(binding.presentation.brand))
            } else if (this.rowTitle(binding) || binding.presentation.provider) {
              Text(binding.presentation.brandGlyph || agentBrandGlyph(this.rowTitle(binding) || binding.presentation.provider))
                .fontSize('15vp').minFontScale(1).maxFontScale(1).fontWeight(FontWeight.Bold).fontColor(Colors.ink).maxLines(1)
            } else {
              SymbolGlyph(Symbols.agent).fontSize('18vp').fontColor([Colors.secondary])
            }
          }
          .width(40)
          .height(40)
          .backgroundColor(this.dropTargetAgentKey === binding.bound.value.key() || this.isRowSelected(binding) ? Colors.selection : Colors.surface)
          .borderRadius(Tokens.radiusCapsule)
          .border({
            width: this.dropTargetAgentKey === binding.bound.value.key() || this.isRowSelected(binding) ? 2 : PhoneStyle.surfaceEdgeWidth(0.5),
            color: this.dropTargetAgentKey === binding.bound.value.key() || this.isRowSelected(binding) ? Colors.link : Colors.divider,
            radius: Tokens.radiusCapsule
          })
          .shadow(PhoneStyle.cardElevation(this.environment.dark))
          if (binding.presentation.tone === 'needs_you') {
            NeedsYouPulseDot({ dotSize: 9, tint: Colors.needs, surface: Colors.grouped, bordered: true }).offset({ x: 3, y: 3 })
          } else if (binding.presentation.tone === 'working') {
            SessionWorkingDot({ diameter: 13, tint: Colors.working, surface: Colors.grouped, active: this.active }).offset({ x: 3, y: 3 })
          } else if (binding.presentation.tone === 'done') {
            Circle().width(10).height(10).fill(Colors.unread)
              .stroke(Colors.grouped).strokeWidth(1.8)
          }
        }.width(40).height(40)
      }
      .width(48)
      .height(48)
      .padding(0)
      .backgroundColor(Color.Transparent)
      .accessibilityText([this.rowTitle(binding), this.rowStatus(binding.presentation)].filter((s: string) => !!s).join(' · '))
      .accessibilitySelected(this.isRowSelected(binding))
      .bindTips(this.rowTitle(binding))
      .onClick(() => {
        Haptics.selection();
        this.openRow(binding.bound.value);
      })
      .allowDrop([uniformTypeDescriptor.UniformDataType.PLAIN_TEXT, uniformTypeDescriptor.UniformDataType.TEXT])
      .onDragEnter(() => { this.dropTargetAgentKey = binding.bound.value.key(); Haptics.tick(); })
      .onDragLeave(() => { if (this.dropTargetAgentKey === binding.bound.value.key()) this.dropTargetAgentKey = ''; })
      .onDrop((event: DragEvent) => { this.handleAgentRowDrop(binding.bound.value, event); })
      .bindContextMenu(this.rowMenu(binding), ResponseType.LongPress)
      .id('agent.rail.' + binding.bound.value.id)
    }
    .width('100%')
    .padding({ top: 3, bottom: 3 })
    .onVisibleAreaChange([0, 1], (visible: boolean, ratio: number) => this.onVisible(binding.bound.value, visible ? ratio : 0))
    .onDisAppear(() => this.onVisible(binding.bound.value, 0))
  }

  private hasGroupOverflow(group: BoundAgentGroup): boolean {
    return group.value.presentation !== 'app-parent' && !group.value.folded &&
      (group.value.capped || group.value.totalRowCount > group.value.rows.length);
  }

  @Computed get quietSpaceGroups(): BoundAgentGroup[] {
    return this.groupBindings.filter((group: BoundAgentGroup) => group.value.parent === 'quiet');
  }

  @Computed get spaceListLines(): SpaceListLine[] {
    const lines: SpaceListLine[] = [], next = new Map<string, SpaceListLine>();
    const append = (kind: string, group: BoundAgentGroup, row?: BoundAgentRow): void => {
      const key = row ? row.key : kind + '/' + group.key;
      const old = this.spaceLineCache.get(key);
      const line = old && old.group === group && old.row === row ? old : new SpaceListLine(kind,key,group,row);
      next.set(key,line); lines.push(line);
    };
    const quiet = this.quietSpaceGroups;
    const groups = this.groupBindings.filter((group: BoundAgentGroup) => group.value.parent !== 'quiet').concat(quiet);
    for (const group of groups) {
      if (group === quiet[0]) append('quiet',group);
      append('header',group);
      for (const row of this.displayRows(group)) append('session',group,row);
      if (this.hasGroupOverflow(group)) append('more',group);
    }
    this.spaceLineCache = next;
    return lines;
  }

  @Builder quietProject(param: AgentQuietProjectParam) {
    ListItem() {
      Column() {
        if (!param.first) Divider().strokeWidth(0.5).color(Colors.divider).margin({left:48,right:Tokens.page})
        Button({type:ButtonType.Normal}) {
          Row({space:Tokens.inset}) {
            SymbolGlyph(Symbols.folder).fontSize('16vp').fontColor([Colors.secondary])
            Text(this.groupTitle(param.group.value)).fontSize(Tokens.userBody).minFontScale(Tokens.typeMinScaleFor(Tokens.userBody)).maxFontScale(Tokens.interfaceScaleFor(Tokens.userBody)).maxFontScale(Tokens.interfaceScaleFor(16))
              .fontColor(Colors.ink).fontWeight(FontWeight.Medium).maxLines(2)
              .textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1).textAlign(TextAlign.Start)
            Text(String(param.group.value.totalRowCount)).fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel))
              .maxFontScale(Tokens.interfaceScaleFor(13)).fontColor(Colors.secondary)
            SymbolGlyph(param.group.value.folded ? Symbols.expand : Symbols.down).fontSize('11vp').fontColor([Colors.tertiary])
          }.width('100%').constraintSize({minHeight:Tokens.touch}).padding({left:Tokens.page,right:Tokens.page,top:4,bottom:4})
        }.width('100%').padding(0).backgroundColor(Color.Transparent)
          .accessibilityText(this.groupTitle(param.group.value) + ' · ' + param.group.value.totalRowCount + ' · ' + tr(param.group.value.folded ? 'agent_expand' : 'agent_collapse'))
          .onClick(() => this.toggleGroup(param.group.value.id)).id('agents.group.toggle.' + param.group.value.id)
      }.width('100%').backgroundColor(Colors.surface)
        .borderRadius({topLeft:param.first ? PhoneStyle.cardRadius : 0,topRight:param.first ? PhoneStyle.cardRadius : 0,
          bottomLeft:param.last && !param.group.rows.length && !this.hasGroupOverflow(param.group) ? PhoneStyle.cardRadius : 0,
          bottomRight:param.last && !param.group.rows.length && !this.hasGroupOverflow(param.group) ? PhoneStyle.cardRadius : 0})
    }.margin({left:4,right:4}).id('agents.group.' + param.group.value.id)
  }

  @Builder groupOverflow(binding: AgentGroupOverflowParam) {
    ListItem() {
      Button() {
        Row({ space: Tokens.gap }) {
          Text(binding.value.capped ? (binding.value.rows.length === binding.value.totalRowCount ? tr('agent_collapse') :
            tr('agent_show_all_count').replace('{count}',String(binding.value.totalRowCount))) :
            String(binding.value.totalRowCount-binding.value.rows.length)+' '+tr('agent_group_more_idle'))
            .fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.link).layoutWeight(1)
          SymbolGlyph(Symbols.down).fontSize(Tokens.symbolFont).fontColor([Colors.link])
        }.width('100%').padding(Tokens.page).constraintSize({ minHeight: Tokens.touch })
      }.type(ButtonType.Normal).buttonStyle(ButtonStyleMode.TEXTUAL)
          .backgroundColor(binding.quiet ? Colors.surface : Color.Transparent).width('100%')
          .borderRadius({bottomLeft:binding.lastQuiet ? PhoneStyle.cardRadius : 0,bottomRight:binding.lastQuiet ? PhoneStyle.cardRadius : 0})
        .onClick(() => this.toggleIdle(binding.value.id)).id('agents.idle.expand.' + binding.value.id)
    }.margin({left:binding.quiet ? 4 : 0,right:binding.quiet ? 4 : 0})
  }

  private isFirstQuietSpaceGroup(group: BoundAgentGroup): boolean {
    const quiet = this.quietSpaceGroups;
    return quiet.length > 0 && group === quiet[0];
  }

  private isLastQuietSpaceGroup(group: BoundAgentGroup): boolean {
    const quiet = this.quietSpaceGroups;
    return quiet.length > 0 && group === quiet[quiet.length - 1];
  }

  private spaceSessionEndOfSurface(line: SpaceListLine): boolean {
    return line.group.value.parent !== 'quiet' ||
      (this.isLastQuietSpaceGroup(line.group) && !this.hasGroupOverflow(line.group));
  }

  private spaceLineTemplateId(line: SpaceListLine): string {
    const row = line.row;
    const hasDecisions = !!row && this.compactRoot && !this.rail && line.group.value.id === 'state/needs' &&
      this.decisions.forSession(this.model, row.bound.value).length > 0;
    return classifySpaceLineTemplate(
      line.kind,
      line.group.value.parent === 'quiet',
      this.compactRoot,
      this.rail,
      line.group.value.id,
      hasDecisions,
      !!row?.presentation.activity
    );
  }

  @Builder private quietSpaceHeadingItem() {
    ListItem() {
      Text(tr('agent_group_quiet_spaces')).fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(13))
        .fontWeight(FontWeight.Medium).fontColor(Colors.secondary)
        .padding({left:Tokens.page,right:Tokens.page,top:Tokens.section,bottom:Tokens.gap})
        .width('100%').textAlign(TextAlign.Start).id('agents.quiet.heading')
    }
  }

  @Builder spaceListItem(line: SpaceListLine) {
    if (line.kind === 'quiet') {
      this.quietSpaceHeadingItem()
    } else if (line.kind === 'header') {
      if (line.group.value.parent === 'quiet') {
        this.quietProject({
          group: line.group,
          first: this.isFirstQuietSpaceGroup(line.group),
          last: this.isLastQuietSpaceGroup(line.group)
        })
      } else {
        ListItem() { this.groupHeader({ value: line.group.value }) }.id('agents.group.' + line.group.value.id)
      }
    } else if (line.kind === 'session') {
      this.groupRow(line.row!, line.group.value.id, this.spaceSessionEndOfSurface(line), line.group.value.parent === 'quiet')
    } else {
      this.groupOverflow({
        value: line.group.value,
        quiet: line.group.value.parent === 'quiet',
        lastQuiet: this.isLastQuietSpaceGroup(line.group)
      })
    }
  }

  @Builder resultList() {
    if (this.rail) {
      List({ scroller: this.agentScroller }) {
        if (this.workspace.loading && !this.railBindings.length) {
          ListItem() {
            PersonaSkeleton({ variant: 'rail_avatar', rows: 4, compact: true, identity: 'agents.rail.skeleton' })
          }
        }
        Repeat(this.railBindings)
          .each((entry: RepeatItem<BoundAgentRow>): void => {
            this.railAvatar({ bound: entry.item.bound, presentation: entry.item.presentation, row: entry.item })
          })
          .template('rail_avatar', (entry: RepeatItem<BoundAgentRow>): void => {
            this.railAvatar({ bound: entry.item.bound, presentation: entry.item.presentation, row: entry.item })
          }, { cachedCount: 8 })
          .templateId((): string => 'rail_avatar')
          .key((rowBinding: BoundAgentRow): string => buildRailAvatarKey(rowBinding.key))
          .virtualScroll({
            totalCount: this.railBindings.length,
            reusable: true,
            memoryOptimizationStrategy: RepeatMemOptStrategy.ENABLE_AUTO_CACHE_OPTIMIZATION
          })
      }.cachedCount(this.model.listCachedCount('agents', this.environment.activePaneCount))
      .width('100%')
      .height('100%')
      .alignListItem(ListItemAlign.Center)
      .scrollBar(BarState.Off)
      .padding({ top: 6, bottom: 12 })
      .backgroundColor(Colors.grouped)
      .onScrollStart(() => { this.railScrollPerf.onScrollStart(); })
      .onScrollIndex(() => { this.railScrollPerf.onScrollActivity(); })
      .onScrollStop(() => { this.railScrollPerf.onScrollStop(); })
      .id('agents.rail.list')
    } else {
      List({scroller:this.agentScroller}) {
        if (!this.workspace.hasRows() && !this.workspace.loading && this.workspace.sourceProblem()) {
          ListItem() { Text(tr(this.workspace.sourceProblem())).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.secondary).padding(Tokens.page) }.id('agents.unavailable')
        } else if ((this.workspace.loading || this.workspace.awaitingSource()) && !this.workspace.hasRows()) ListItem() {
          PersonaSkeleton({ variant: 'list_row', rows: 4, identity: 'agents.skeleton' })
        }
        if (!this.externalSearchControls && shouldShowPersonalAgentsHeading(this.workspace.quickFilter, this.workspace.search, this.personalAgentCount)) this.personalAgentsHeadingRow()
        if (this.workspace.quickFilter === 'unread' && this.workspace.agentIntroducedUnreadCount > 0) this.agentIntroducedUnreadRow()
        if (this.workspace.quickFilter === 'unread' && this.workspace.unreadToMark().length > 0) this.markAllSeenRow()
        if (this.workspace.clearSeenCount() > 0 && (this.workspace.heldSeenCount > 0 || (this.workspace.quickFilter === 'unread' && this.workspace.keepSeenUnread))) this.clearSeenRow()
        if (this.workspace.groupingMode === 'space') {
          Repeat<SpaceListLine>(this.spaceListLines).each((entry: RepeatItem<SpaceListLine>) => {
            this.spaceListItem(entry.item)
          })
          .template('quiet', (): void => {
            this.quietSpaceHeadingItem()
          }, { cachedCount: 2 })
          .template('header_quiet', (entry: RepeatItem<SpaceListLine>): void => {
            this.quietProject({
              group: entry.item.group,
              first: this.isFirstQuietSpaceGroup(entry.item.group),
              last: this.isLastQuietSpaceGroup(entry.item.group)
            })
          }, { cachedCount: 6 })
          .template('header', (entry: RepeatItem<SpaceListLine>): void => {
            ListItem() { this.groupHeader({ value: entry.item.group.value }) }.id('agents.group.' + entry.item.group.value.id)
          }, { cachedCount: 6 })
          .template('session_needs', (entry: RepeatItem<SpaceListLine>): void => {
            this.needsYouCards({
              bound: entry.item.row!.bound,
              presentation: entry.item.row!.presentation,
              row: entry.item.row!
            })
          }, { cachedCount: 4 })
          .template('session_activity', (entry: RepeatItem<SpaceListLine>): void => {
            this.activityRow({
              bound: entry.item.row!.bound,
              presentation: entry.item.row!.presentation,
              row: entry.item.row!,
              groupId: entry.item.group.value.id,
              endOfSurface: this.spaceSessionEndOfSurface(entry.item),
              depth: 0,
              underProject: entry.item.group.value.parent === 'quiet'
            })
          }, { cachedCount: 8 })
          .template('session_row', (entry: RepeatItem<SpaceListLine>): void => {
            this.agentRow({
              bound: entry.item.row!.bound,
              presentation: entry.item.row!.presentation,
              row: entry.item.row!,
              groupId: entry.item.group.value.id,
              depth: 0,
              underProject: entry.item.group.value.parent === 'quiet',
              endOfSurface: entry.item.group.value.parent !== 'quiet' || this.spaceSessionEndOfSurface(entry.item)
            })
          }, { cachedCount: 8 })
          .template('more', (entry: RepeatItem<SpaceListLine>): void => {
            this.groupOverflow({
              value: entry.item.group.value,
              quiet: entry.item.group.value.parent === 'quiet',
              lastQuiet: this.isLastQuietSpaceGroup(entry.item.group)
            })
          }, { cachedCount: 2 })
          .templateId((line: SpaceListLine): string => this.spaceLineTemplateId(line))
          .key((line: SpaceListLine): string =>
            buildSpaceLineKey(
              line.key,
              line.group.value.id === 'pinned',
              this.pinnedReordering,
              line.group.value.id === 'pinned' ? this.pinnedRowIndex.indexOf(line.key) : -1,
              line.group.value.id === 'pinned' && line.row
                ? (this.workspace.canMovePin(line.row.bound.value, 'up') ? 'u' : '0') +
                  (this.workspace.canMovePin(line.row.bound.value, 'down') ? 'd' : '0')
                : ''
            )
          ).virtualScroll({
            totalCount: this.spaceListLines.length,
            reusable: true,
            memoryOptimizationStrategy: RepeatMemOptStrategy.ENABLE_AUTO_CACHE_OPTIMIZATION
          })
        } else ForEach(this.groupBindings, (binding: BoundAgentGroup) => {
            ListItemGroup({ header: () => this.groupHeader(binding) }) {
              Repeat<BoundAgentRow>(this.displayRows(binding)).each((entry: RepeatItem<BoundAgentRow>) => {
                this.groupRow(entry.item, binding.value.id, binding.value.presentation !== 'app-project' || binding.value.lastProject)
              })
              .template('session_needs', (entry: RepeatItem<BoundAgentRow>): void => {
                this.needsYouCards({
                  bound: entry.item.bound,
                  presentation: entry.item.presentation,
                  row: entry.item
                })
              }, { cachedCount: 4 })
              .template('session_activity', (entry: RepeatItem<BoundAgentRow>): void => {
                this.activityRow({
                  bound: entry.item.bound,
                  presentation: entry.item.presentation,
                  row: entry.item,
                  groupId: binding.value.id,
                  endOfSurface: binding.value.presentation !== 'app-project' || binding.value.lastProject,
                  depth: 0,
                  underProject: false
                })
              }, { cachedCount: 8 })
              .template('session_row', (entry: RepeatItem<BoundAgentRow>): void => {
                this.agentRow({
                  bound: entry.item.bound,
                  presentation: entry.item.presentation,
                  row: entry.item,
                  groupId: binding.value.id,
                  depth: 0,
                  underProject: false,
                  endOfSurface: binding.value.presentation !== 'app-project' || binding.value.lastProject
                })
              }, { cachedCount: 8 })
              .templateId((row: BoundAgentRow): string => this.groupRowTemplateId(row, binding.value.id))
              .key((row: BoundAgentRow): string =>
                buildGroupRowKey(
                  row.key,
                  binding.value.id === 'pinned',
                  this.pinnedReordering,
                  binding.value.id === 'pinned' ? this.pinnedRowIndex.indexOf(row.key) : -1,
                  binding.value.id === 'pinned'
                    ? (this.workspace.canMovePin(row.bound.value, 'up') ? 'u' : '0') +
                      (this.workspace.canMovePin(row.bound.value, 'down') ? 'd' : '0')
                    : ''
                )
              ).virtualScroll({
                totalCount: this.displayRows(binding).length,
                reusable: true,
                memoryOptimizationStrategy: RepeatMemOptStrategy.ENABLE_AUTO_CACHE_OPTIMIZATION
              })
            }.id('agents.group.' + binding.value.id)
            if (this.hasGroupOverflow(binding)) this.groupOverflow({ value: binding.value, quiet: false, lastQuiet: false })
          }, (binding: BoundAgentGroup) => this.agentGroupKey(binding))
        if (this.workspace.groupingMode === 'repo') {
          if (this.activeStartDefaultsSummary()) {
            ListItem() {
              Text(this.activeStartDefaultsSummary())
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .padding({ left: 16, right: 16, top: 8, bottom: 8 })
                .width('100%')
                .backgroundColor(Colors.selection)
                .borderRadius(PhoneStyle.cardRadius)
                .id('agents.start_defaults.repo_summary')
            }
          }
          AgentRepositoryRows({model:this.model,placementFormFactor:this.placementFormFactor,workspace:this.workspace,catalog:this.projectCatalog,rows:this.workspace.unpinnedRows,
            pinnedRowActions:(row:ResourceRow)=>{this.pinnedAgentRowActions({ row: row });}, rowActions:(row:ResourceRow,spaceName:string)=>{this.sessionMenu(row,spaceName);},
            onOpen:(row:ResourceRow)=>this.openRow(row),onRoute:(kind:string,key:string)=>this.onRepositoryOpen(kind,key),
            onChanged:(tree:ProjectWorktree,change:WorktreeChange)=>this.onRepositoryChanged(tree,change)})
          AgentRepositoryReclaimRows({model:this.model,workspace:this.workspace,catalog:this.projectCatalog})
        } else if (this.workspace.groupingMode === 'todo' || this.workspace.groupingMode === 'direction') {
          if (this.activeStartDefaultsSummary()) {
            ListItem() {
              Text(this.activeStartDefaultsSummary())
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .padding({ left: 16, right: 16, top: 8, bottom: 8 })
                .width('100%')
                .backgroundColor(Colors.selection)
                .borderRadius(PhoneStyle.cardRadius)
                .id('agents.start_defaults.summary')
            }
          }
          Repeat<AgentTaskSection>(this.taskSections).each((entry:RepeatItem<AgentTaskSection>) => {
            AgentTaskGroupRows({section:entry.item,workspace:this.workspace,phone:this.compactRoot && !this.rail,onOpen:(row:ResourceRow)=>this.openRow(row),
              onOpenTodo:(row:ResourceRow)=>this.onOpenTodo(row),
              hasSessionRow:(key:string):boolean=>this.taskRowsByKey.has(key),
              rowContent:(row:ResourceRow,depth:number):void=>this.taskRow(row,depth)})
          }).key((section:AgentTaskSection)=>this.taskSectionKey(section))
        } else if (!this.workspace.hasRows() && !this.workspace.loading && !this.workspace.awaitingSource()) ListItem() {
          PersonaEmptyState({
            symbol: this.workspace.search ? Symbols.search : Symbols.agents,
            title: this.workspace.search ? tr('craft_empty_search_title') : tr('craft_empty_agents_title'),
            message: this.workspace.search ? tr('craft_empty_search_hint') : tr('craft_empty_agents_hint'),
            actionLabel: this.workspace.search ? tr('craft_empty_clear_search') : tr('refresh'),
            identity: 'agents.empty.state',
            onAction: () => {
              if (this.workspace.search) {
                this.workspace.setSearch('');
              } else {
                void this.workspace.refresh(this.model);
              }
            }
          })
        }.id('agents.empty')
      }.cachedCount(this.model.listCachedCount('agents', this.environment.activePaneCount)).scrollBar(BarState.Off).width('100%').height('100%').onSizeChange((_:SizeOptions,size:SizeOptions)=>{this.listWidth=Number(size.width);}).padding({ left: this.floatingStatusCards ? 0 : 12, right: this.floatingStatusCards ? 0 : 12, bottom: this.batchSelection.active ? 132 : Tokens.listTail }).backgroundColor(Colors.grouped)
        .onScrollStart(() => { this.listMoving = true; this.listScrollPerf.onScrollStart(); })
        .onScrollIndex(() => { this.listScrollPerf.onScrollActivity(); })
        .onScrollStop(() => { this.listScrollPerf.onScrollStop(); this.finishListScroll(); })
        .onTouch((event: TouchEvent) => this.trackPull(event)).id('agents.list.'+this.workspace.groupingMode)
    }
  }

  build() {
    Stack({ alignContent: Alignment.Bottom }) {
    Column() {
      if (this.templateStore.agentsConsole && !this.externalSearchControls && !this.rail) {
        AgentConsoleModeBar({
          mode: this.consoleMode,
          onChangeMode: (next: AgentConsoleAgentsSegment) => { this.consoleMode = next; }
        })
      }
      if (this.templateStore.agentsConsole && !this.externalSearchControls && !this.rail && this.consoleMode === 'external') {
        PersonalAgentsSheet({
          model: this.model,
          forwardState: this.forwardState,
          onForwardNewAgent: () => { this.onForwardNewAgent(); },
          onClose: () => { this.consoleMode = 'running'; },
          onChanged: () => { this.refreshPersonalAgents().catch(() => undefined); }
        }).layoutWeight(1)
      } else {
      if (!this.externalSearchControls) this.filters()
      if (!this.rail && this.model.directoryUnavailableHubs.length > 0) {
        ForEach(this.model.directoryUnavailableHubs, (hubErr: ResourceRow) => {
          Text(formatDirectoryHubErrorRow({ profileId: hubErr.id, hubName: hubErr.title, reasonKey: hubErr.detail }, this.model.profiles.length, tr))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
            .padding(Tokens.inset)
            .width('100%')
            .id('agents.hub_error.' + hubErr.id)
        }, (hubErr: ResourceRow) => 'dir-err:' + hubErr.id)
      } else if (!this.rail && this.model.directoryUnavailable > 0) {
        Text(tr('directory_partly_unavailable')).fontSize(Tokens.typeSize('secondary', this.isCompact)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor($r('sys.color.font_secondary')).padding(Tokens.inset).width('100%')
      }
      if (!this.rail && this.decisions.error) Text(tr(this.decisions.error)).fontSize(Tokens.typeSize('secondary', this.isCompact)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.danger).padding(Tokens.inset).width('100%')
      if (!this.rail && this.workspace.error && !this.editorOpen) Text(tr(this.workspace.error)).fontSize(Tokens.typeSize('secondary', this.isCompact)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).padding(Tokens.inset).width('100%')
      if (this.externalSearchControls || this.rail) {
        Column() {
          this.resultList()
        }.width('100%').layoutWeight(1)
      } else Refresh({ refreshing: $$this.refreshing }) {
        this.resultList()
      }.width('100%').layoutWeight(1).onRefreshing(() => this.refreshAgents())
      .bindSheet($$this.filterSheetOpen, this.filterSheet(), {
        title: { title: tr('agent_filters_title') }, height: SheetSize.FIT_CONTENT, showClose: true,
        onAppear: () => { this.filterReady = true; this.measureFilters(); }, onDisappear: () => this.filterReady = false
      })
      }
      Column() {}
        .width(0).height(0)
        .bindSheet($$this.accessOpen, this.sessionAccessSheet(), {
          title: { title: tr('wave44b_session_controls') }, height: SheetSize.LARGE, showClose: true,
          onDisappear: () => { this.accessRow = undefined; }
        })
      Column() {}
        .width(0).height(0)
        .bindSheet($$this.editorOpen, this.renameForm(), { title: { title: tr('rename') }, height: SheetSize.MEDIUM, showClose: true })
      Column() {}
        .width(0).height(0)
        .bindSheet($$this.personalAgentsSheetOpen, this.personalAgentsSheetBuilder(), { height: SheetSize.LARGE, showClose: false, dragBar: true, backgroundColor: Colors.sheetBackground })
      Column() {}
        .width(0).height(0)
        .bindSheet($$this.closeSpaceOpen, this.closeSpaceSheetBuilder(), { height: SheetSize.MEDIUM, detents: [SheetSize.MEDIUM, SheetSize.LARGE], showClose: false, dragBar: true, backgroundColor: Colors.sheetBackground,
          onWillDismiss: (action: DismissSheetAction) => { if (!this.closeSpaceClosing) action.dismiss(); },
          onDisappear: () => { this.setCloseSpaceOpen(false); this.closeSpaceTarget = null; this.closeSpacePreview = null; this.closeSpaceEpoch++; } })
      Column() {}
        .width(0).height(0)
        .bindSheet($$this.wtCleanupOpen, this.worktreeCleanupSheetBuilder(), {
          height: SheetSize.MEDIUM,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onWillDismiss: (action: DismissSheetAction) => { if (!this.wtCleanupBusy) action.dismiss(); },
          onDisappear: () => {
            if (!this.wtCleanupOpen && (this.wtCleanupStatus || this.wtCleanupOccupiedOffer || this.wtCleanupError)) this.cancelSessionEnd();
          }
        })
    }.width('100%').height('100%').backgroundColor(Colors.grouped)
      .onAreaChange((_previous:Area,area:Area) => {
        const y=Number(area.globalPosition.y);
        if (this.compactRoot && Math.abs(y-this.pageOriginY)>0.2) this.pageOriginY=y;
      })
      .onBlur(() => { this.shiftHeld = false; })
      .onKeyEvent((event: KeyEvent) => this.handleAgentListKey(event))

    if (this.batchSelection.active && !this.rail) {
      Column() {
        BatchSelectionBar({
          selectedCount: this.batchSelection.selectedIds.length,
          totalCount: this.visibleAgentIds().length,
          busy: this.batchBusy || this.workspace.busy,
          actions: this.agentBatchActions(),
          barIdentity: 'agents.batch.bar',
          onSelectAll: () => { this.batchSelection = selectAllBatchItems(this.visibleAgentIds()); },
          onClearAll: () => { this.batchSelection = clearBatchItems(this.batchSelection); },
          onCancel: () => { this.batchSelection = exitBatchSelection(); this.shiftHeld = false; },
          onAction: (actionId: string) => { this.handleAgentBatchAction(actionId); }
        })
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.spaceM })
      .alignItems(HorizontalAlign.Center)
    }
    }.width('100%').height('100%')
  }
}
