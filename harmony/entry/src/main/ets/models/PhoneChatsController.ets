import {
  decodePhoneChatSessionKey,
  encodePhoneChatSessionKey,
  isPhoneChatsLayoutActive,
  makePhoneChatScope,
  parseSavedBarOrder,
  PhoneBarEditorModel,
  phoneChatBarKey,
  phoneChatChoiceKey,
  phoneChatReadingKey,
  PhoneChatResumeState,
  phoneChatStarterDraftKey,
  PHONE_CHATS_FIXED_LEADING_ID,
  PHONE_CHATS_FIXED_TRAILING_ID,
  PHONE_CHATS_STORAGE_KEY,
  PHONE_CHATS_TAB_HEIGHT_VP,
  samePhoneChatScope,
  samePhoneChatSessionKey
} from '../core/PhoneChats';
import type {
  PhoneBarCard,
  PhoneBarCatalogInput,
  PhoneBarDisplayProjection,
  PhoneChatChoice,
  PhoneChatResumeContext,
  PhoneChatResumeStore,
  PhoneChatResumeTarget,
  PhoneChatRowMeta,
  PhoneChatScope,
  PhoneChatSessionKey
} from '../core/PhoneChats';
import type { ReadingAnchor } from '../core/ConversationReading';
import { isDeletedConversation } from '../core/RemovalRules';
import type { ClientModel } from './ClientModel';
import type { DeviceLook } from './DeviceLook';
import { ResourceRow, Wire } from './Wire';

class MemoryBackedDeviceStore implements PhoneChatResumeStore {
  private readonly cache: Map<string, string> = new Map();
  private readonly persistWrite: (key: string, value: string) => void;

  constructor(persistWrite: (key: string, value: string) => void) {
    this.persistWrite = persistWrite;
  }

  hydrate(key: string, value: string): void {
    if (value) this.cache.set(key, value);
    else this.cache.delete(key);
  }

  get(key: string): string | null {
    return this.cache.has(key) ? (this.cache.get(key) as string) : null;
  }

  set(key: string, value: string): void {
    this.cache.set(key, value);
    this.persistWrite(key, value);
  }

  remove(key: string): void {
    this.cache.delete(key);
    this.persistWrite(key, '');
  }
}

/**
 * ArkTS controller bridging pure TypeScript `PhoneChatResumeState` and `PhoneBarEditorModel`
 * with `DeviceLook` persistence and live `ClientModel` conversations.
 *
 * Scoped per pairing + assistant; never writes to Hub navigation or shared pins.
 */
@ObservedV2
export class PhoneChatsController {
  @Trace revision: number = 0;
  @Trace editingBar: boolean = false;
  @Trace moreQuery: string = '';
  @Trace adjustingCardId: string = '';
  @Trace liftCardId: string = '';
  @Trace liftFromBar: boolean = false;
  @Trace dropSlot: number | null = null;
  @Trace displayTabs: PhoneBarCard[] = [];
  @Trace displayMain: PhoneBarCard[] = [];
  @Trace displayAway: PhoneBarCard[] = [];
  @Trace displayFull: boolean = false;
  @Trace displayWaiting: boolean = false;
  @Trace displayHasAgents: boolean = false;
  @Trace historyOpen: boolean = false;
  @Trace historyFraction: number = 0;
  @Trace historySearch: string = '';
  @Trace activeMoreShown: boolean = false;
  @Trace optimisticUnpinIds: string[] = [];

  private readonly look: DeviceLook;
  private readonly store: MemoryBackedDeviceStore;
  private readonly resumeMachine: PhoneChatResumeState;
  private readonly barEditor: PhoneBarEditorModel = new PhoneBarEditorModel();
  private hydratedScope: string = '';
  private hydrateEpoch: number = 0;
  private regularSectionBeforeTrial: number = 0;
  private regularConversationBeforeTrial: string = '';

  constructor(look: DeviceLook) {
    this.look = look;
    this.store = new MemoryBackedDeviceStore((key: string, value: string): void => {
      if (key === PHONE_CHATS_STORAGE_KEY) return;
      void this.look.writeDevicePreference(key, value);
    });
    this.resumeMachine = new PhoneChatResumeState(this.store, true);
    if (look.phoneChatsEnabled) {
      this.resumeMachine.setEnabled(true);
    }
  }

  get enabled(): boolean {
    return this.look.phoneChatsEnabled;
  }

  get currentScope(): PhoneChatScope | null {
    return this.resumeMachine.scope;
  }

  get barOrder(): string[] | null {
    return this.resumeMachine.bar;
  }

  get currentChoice(): PhoneChatChoice {
    return this.resumeMachine.choice;
  }

  get currentProjection(): PhoneBarDisplayProjection {
    return this.barEditor.display;
  }

  scopeFor(model: ClientModel): PhoneChatScope | null {
    if (!model.profile.id) return null;
    const account = model.demo
      ? 'demo'
      : `${model.profile.id}-${model.profile.hubId || model.profile.baseUrl || 'paired'}-${String(model.pairingRevision())}`;
    const assistant = (model.profile.manager || model.rosterDefaultId || 'assistant').trim() || 'assistant';
    return makePhoneChatScope(model.profile.id, account, assistant);
  }

  private buildResumeContext(model: ClientModel): PhoneChatResumeContext {
    const scope = this.scopeFor(model);
    const mainKey: PhoneChatSessionKey | null = model.mainId
      ? { group: model.profile.id, machine: model.mainMachineId || '', session: model.mainId }
      : null;
    const activeManager = (model.profile.manager || model.rosterDefaultId || 'assistant').trim();
    const rowByKey = (key: PhoneChatSessionKey): ResourceRow | undefined => {
      return model.conversations.find((r: ResourceRow): boolean =>
        (r.session || r.id) === key.session &&
        (!key.machine || !r.machine || r.machine === key.machine) &&
        (!r.group || !key.group || r.group === key.group)
      );
    };
    return {
      scope,
      mainKey,
      assistantShowsManager: (mgr: string): boolean => !mgr || !activeManager || mgr === activeManager,
      isDeleted: (key: PhoneChatSessionKey): boolean => {
        const row = rowByKey(key);
        return !!row && isDeletedConversation(row.readData());
      },
      lookupRow: (key: PhoneChatSessionKey): PhoneChatRowMeta | null => {
        const row = rowByKey(key);
        if (!row) return null;
        const data = row.readData();
        return {
          key,
          assistant: row.kind === 'conversation' || Wire.bool(data, 'assistant'),
          archived: Wire.bool(data, 'archived'),
          deleted: isDeletedConversation(data),
          unlisted: Wire.bool(data, 'unlisted'),
          inSpace: !!Wire.text(data, 'space'),
          isAside: Wire.text(data, 'origin').trim() === 'aside',
          manager: row.manager || activeManager
        };
      },
      otherAssistantOf: (key: PhoneChatSessionKey): string | null => {
        const row = rowByKey(key);
        if (!row || !row.manager || !activeManager) return null;
        return row.manager === activeManager ? null : row.manager;
      }
    };
  }

  /**
   * Synchronizes the device switch into the resume state machine, hydrating persisted scope
   * keys before computing the resume target.
   */
  async syncScope(model: ClientModel, isWide: boolean): Promise<PhoneChatResumeTarget | null> {
    if (!this.look.phoneChatsEnabled || isWide || !model.profile.id) {
      if (this.resumeMachine.enabled && !this.look.phoneChatsEnabled) {
        this.resumeMachine.setEnabled(false);
      }
      return null;
    }
    if (!this.resumeMachine.enabled) {
      this.resumeMachine.setEnabled(true);
    }
    const scope = this.scopeFor(model);
    if (!scope) return null;
    const scopeTag = phoneChatChoiceKey(scope);
    if (this.hydratedScope !== scopeTag) {
      const epoch = ++this.hydrateEpoch;
      const choiceKey = phoneChatChoiceKey(scope);
      const barKey = phoneChatBarKey(scope);
      const starterKey = phoneChatStarterDraftKey(scope);
      const savedChoice = await this.look.readDevicePreference(choiceKey);
      const savedBar = await this.look.readDevicePreference(barKey);
      const savedStarter = await this.look.readDevicePreference(starterKey);
      if (epoch !== this.hydrateEpoch) return null;
      this.store.hydrate(choiceKey, savedChoice);
      this.store.hydrate(barKey, savedBar);
      this.store.hydrate(starterKey, savedStarter);
      this.hydratedScope = scopeTag;
    }
    const target = this.resumeMachine.resume(scope, this.buildResumeContext(model));
    this.revision++;
    return target;
  }

  noteEnteringTrial(regularSection: number, regularConversation: ResourceRow | undefined): void {
    this.regularSectionBeforeTrial = regularSection;
    if (regularConversation && regularConversation.kind === 'conversation' && (regularConversation.session || regularConversation.id)) {
      this.regularConversationBeforeTrial = encodePhoneChatSessionKey({
        group: regularConversation.group || '',
        machine: regularConversation.machine || '',
        session: regularConversation.session || regularConversation.id
      });
    } else {
      this.regularConversationBeforeTrial = '';
    }
    this.resumeMachine.setEnabled(true);
    this.revision++;
  }

  leaveTrial(model: ClientModel): { readonly section: number; readonly choice: PhoneChatChoice } {
    this.cancelBarEdit();
    this.historyOpen = false;
    this.historyFraction = 0;
    this.activeMoreShown = false;
    const choice = this.resumeMachine.leave(
      this.regularConversationBeforeTrial || null,
      model.profile.id,
      this.buildResumeContext(model)
    );
    this.hydratedScope = '';
    this.revision++;
    return { section: this.regularSectionBeforeTrial, choice };
  }

  noteConversationSelected(model: ClientModel, row: ResourceRow | null): void {
    if (!this.look.phoneChatsEnabled || !model.profile.id) return;
    if (!this.resumeMachine.enabled) this.resumeMachine.setEnabled(true);
    const key: PhoneChatSessionKey | null = row && (row.session || row.id)
      ? { group: row.group || model.profile.id, machine: row.machine || '', session: row.session || row.id }
      : null;
    this.resumeMachine.selected(key, this.buildResumeContext(model));
    this.revision++;
  }

  reconcileAfterDirectoryUpdate(model: ClientModel): 'none' | 'persisted' | 'fallback_main' {
    if (!this.look.phoneChatsEnabled || !this.resumeMachine.enabled) return 'none';
    const outcome = this.resumeMachine.reconcile(this.buildResumeContext(model));
    if (outcome !== 'none') this.revision++;
    return outcome;
  }

  recordReadingPosition(model: ClientModel, row: ResourceRow, anchor: ReadingAnchor): void {
    if (!this.look.phoneChatsEnabled || !row || !(row.session || row.id)) return;
    const scope = this.scopeFor(model);
    if (!scope) return;
    const key: PhoneChatSessionKey = {
      group: row.group || model.profile.id,
      machine: row.machine || '',
      session: row.session || row.id
    };
    this.resumeMachine.setReadingPosition(scope, key, anchor);
  }

  savedReadingPosition(model: ClientModel, row: ResourceRow): ReadingAnchor | undefined {
    const scope = this.scopeFor(model);
    if (!scope || !row || !(row.session || row.id)) return undefined;
    const key: PhoneChatSessionKey = {
      group: row.group || model.profile.id,
      machine: row.machine || '',
      session: row.session || row.id
    };
    return this.resumeMachine.getReadingPosition(scope, key);
  }

  recordDraft(model: ClientModel, row: ResourceRow | null, text: string): void {
    const scope = this.scopeFor(model);
    if (!scope || !this.look.phoneChatsEnabled) return;
    if (!row || !(row.session || row.id)) {
      this.resumeMachine.saveStarterDraft(scope, text);
      return;
    }
    this.resumeMachine.setScopedDraft(scope, {
      group: row.group || model.profile.id,
      machine: row.machine || '',
      session: row.session || row.id
    }, text);
  }

  markOptimisticUnpin(conversationId: string, active: boolean): void {
    const clean = (conversationId || '').trim();
    if (!clean) return;
    const has = this.optimisticUnpinIds.includes(clean);
    if (active && !has) {
      this.optimisticUnpinIds = this.optimisticUnpinIds.concat([clean]);
    } else if (!active && has) {
      this.optimisticUnpinIds = this.optimisticUnpinIds.filter((id: string) => id !== clean);
    }
  }

  isOptimisticUnpinActive(conversationId: string): boolean {
    return this.optimisticUnpinIds.includes((conversationId || '').trim());
  }

  // ── Bottom shortcut bar & transactional More editor bridge ──

  updateBarCatalog(input: PhoneBarCatalogInput): void {
    this.barEditor.updateCatalog(input);
    this.publishBarState();
  }

  setMoreQuery(query: string): void {
    this.barEditor.setQuery(query);
    this.publishBarState();
  }

  beginBarEdit(): void {
    this.barEditor.beginEdit();
    this.publishBarState();
  }

  cancelBarEdit(): void {
    this.barEditor.cancel();
    this.publishBarState();
  }

  chooseBarCard(cardId: string): 'none' | 'adjusting' | 'added' {
    const result = this.barEditor.choose(cardId);
    this.publishBarState();
    return result;
  }

  dismissAdjusting(): void {
    this.barEditor.dismissAdjusting();
    this.publishBarState();
  }

  canMoveCard(cardId: string): boolean {
    return this.barEditor.canMove(cardId);
  }

  canStepCard(cardId: string, delta: -1 | 1): boolean {
    return this.barEditor.canStep(cardId, delta);
  }

  stepCard(cardId: string, delta: -1 | 1): boolean {
    const ok = this.barEditor.step(cardId, delta);
    this.publishBarState();
    return ok;
  }

  placeCard(cardId: string, index: number | null): boolean {
    const ok = this.barEditor.place(cardId, index);
    this.publishBarState();
    return ok;
  }

  beginCardDrag(cardId: string, fromBar: boolean): boolean {
    const ok = this.barEditor.beginDrag(cardId, fromBar);
    this.publishBarState();
    return ok;
  }

  updateCardDragSlot(slot: number | null): void {
    this.barEditor.updateDragSlot(slot);
    this.publishBarState();
  }

  endCardDrag(cancelled: boolean, returnToMore: boolean = false): boolean {
    const ok = this.barEditor.endDrag(cancelled, returnToMore);
    this.publishBarState();
    return ok;
  }

  confirmBarEdit(model: ClientModel, fallbackOrder: readonly string[]): boolean {
    const scope = this.scopeFor(model);
    const liveSaved = this.resumeMachine.bar ?? fallbackOrder;
    const ok = this.barEditor.confirm(scope, liveSaved, (nextOrder: string[], targetScope: PhoneChatScope): boolean => {
      return this.resumeMachine.saveBar(nextOrder, targetScope);
    });
    this.publishBarState();
    return ok;
  }

  unpinOutsideEdit(cardId: string, model: ClientModel, fallbackOrder: readonly string[]): boolean {
    const scope = this.scopeFor(model);
    const liveSaved = this.resumeMachine.bar ?? fallbackOrder;
    const ok = this.barEditor.unpinOutsideEdit(cardId, scope, liveSaved, (nextOrder: string[], targetScope: PhoneChatScope): boolean => {
      return this.resumeMachine.saveBar(nextOrder, targetScope);
    });
    this.publishBarState();
    return ok;
  }

  private publishBarState(): void {
    const display = this.barEditor.display;
    this.editingBar = this.barEditor.editing;
    this.moreQuery = this.barEditor.query;
    this.adjustingCardId = this.barEditor.adjusting?.id || '';
    this.liftCardId = this.barEditor.liftCardId;
    this.liftFromBar = this.barEditor.liftFromBar;
    this.dropSlot = this.barEditor.dropSlot;
    this.displayTabs = display.tabs;
    this.displayMain = display.main;
    this.displayAway = display.away;
    this.displayFull = display.full;
    this.displayWaiting = display.waiting;
    this.displayHasAgents = display.hasAgents;
    this.revision++;
  }

  /** Resolves a persisted conversation choice back to a matching `ResourceRow` when loaded. */
  findConversationRow(model: ClientModel, key: PhoneChatSessionKey | null): ResourceRow | undefined {
    if (!key || !key.session) return undefined;
    return model.conversations.find((r: ResourceRow): boolean =>
      (r.session || r.id) === key.session &&
      (!key.machine || !r.machine || r.machine === key.machine) &&
      (!r.group || !key.group || r.group === key.group)
    );
  }

  static decodeKey(raw: string): PhoneChatSessionKey | null {
    return decodePhoneChatSessionKey(raw);
  }

  static sameKey(a: PhoneChatSessionKey | null, b: PhoneChatSessionKey | null): boolean {
    return samePhoneChatSessionKey(a, b);
  }

  static sameScope(a: PhoneChatScope | null, b: PhoneChatScope | null): boolean {
    return samePhoneChatScope(a, b);
  }

  static fixedEnds(): readonly string[] {
    return [PHONE_CHATS_FIXED_LEADING_ID, PHONE_CHATS_FIXED_TRAILING_ID];
  }

  static parseBar(raw: string): string[] | null {
    return parseSavedBarOrder(raw);
  }

  static readingStorageKey(scope: PhoneChatScope, path: string): string {
    return phoneChatReadingKey(scope, path);
  }

  isActiveLayout(isWide: boolean, hasProfile: boolean): boolean {
    return isPhoneChatsLayoutActive(this.look.phoneChatsEnabled, isWide, hasProfile);
  }

  isBarVisible(isWide: boolean, hasProfile: boolean, keyboardPx: number, spacesShown: boolean, settingsShown: boolean, atRoot: boolean): boolean {
    if (!this.isActiveLayout(isWide, hasProfile) || keyboardPx > 0 || spacesShown || settingsShown) return false;
    return this.activeMoreShown || atRoot;
  }

  tabBarHeightVp(): number {
    return PHONE_CHATS_TAB_HEIGHT_VP;
  }

  activeTabId(section: number): string {
    if (this.activeMoreShown) return PHONE_CHATS_FIXED_TRAILING_ID;
    if (section === 0) return PHONE_CHATS_FIXED_LEADING_ID;
    if (section === 1) return this.displayHasAgents ? 'agents' : PHONE_CHATS_FIXED_TRAILING_ID;
    const map: Record<number, string> = {
      2: 'inbox', 4: 'projects', 5: 'todos', 6: 'kb', 7: 'health', 8: 'machines',
      9: 'routines', 10: 'recordings', 11: 'applications', 12: 'home', 13: 'machines'
    };
    const key = map[section] || '';
    if (key && this.displayTabs.some((c: PhoneBarCard) => c.id === key)) return key;
    return PHONE_CHATS_FIXED_TRAILING_ID;
  }

  private spaceToCardId(kind: string): string {
    if (kind === 'overview') return 'home';
    if (kind === 'todo') return 'todos';
    if (kind === 'knowledge') return 'kb';
    if (kind === 'schedules') return 'routines';
    if (kind === 'resources' || kind === 'devices') return 'machines';
    if (kind === 'review_center') return 'review-center';
    return kind;
  }

  refreshBarCatalog(
    model: ClientModel,
    applicationsVisible: boolean,
    titleFor: (kind: string) => string,
    countFor: (kind: string) => number,
    chatsTitle: string,
    moreTitle: string,
    chatsBadge: number
  ): void {
    const rawSpaces = ['overview', 'recordings', 'inbox', 'todo', 'schedules', 'knowledge', 'health', 'resources', 'applications'];
    const gated: string[] = [];
    for (const k of rawSpaces) {
      if (k === 'inbox' && !model.inboxPageVisible()) continue;
      if (k === 'todo' && !model.todosPageVisible()) continue;
      if (k === 'knowledge' && !model.knowledgePageVisible()) continue;
      if (k === 'applications' && !applicationsVisible) continue;
      gated.push(k);
    }
    const drawerSpaces = model.arrangedSidebarSpaces(gated);
    const main: PhoneBarCard[] = [];
    const seen = new Set<string>();
    const pushSpace = (kind: string): void => {
      const id = this.spaceToCardId(kind);
      if (!id || seen.has(id) || id === 'persona' || id === 'settings') return;
      seen.add(id);
      const count = countFor(kind);
      const needs = kind === 'agents' || kind === 'inbox' || kind === 'todo';
      main.push({ id, spaceKind: kind, title: titleFor(kind), count, needs, movable: true });
    };
    pushSpace('agents');
    for (const kind of drawerSpaces) pushSpace(kind);
    this.updateBarCatalog({
      scope: this.scopeFor(model),
      main,
      away: [],
      savedOrder: this.barOrder ?? [],
      messages: false,
      assistantCard: {
        id: PHONE_CHATS_FIXED_LEADING_ID,
        spaceKind: 'persona',
        title: chatsTitle,
        count: chatsBadge,
        needs: true,
        movable: false
      },
      moreCard: {
        id: PHONE_CHATS_FIXED_TRAILING_ID,
        spaceKind: 'more',
        title: moreTitle,
        count: 0,
        needs: false,
        movable: false
      }
    });
  }

  async toggleTrial(
    next: boolean,
    model: ClientModel,
    isWide: boolean,
    detailSelected: ResourceRow,
    applyResume: (target: PhoneChatResumeTarget) => void,
    applyLeave: (section: number, choice: PhoneChatChoice) => void,
    clearOverlays: () => void,
    refreshCatalog: () => void
  ): Promise<boolean> {
    if (next) {
      this.noteEnteringTrial(model.section, detailSelected);
      const ok = await this.look.setPhoneChatsEnabled(true);
      if (!ok) return false;
      clearOverlays();
      refreshCatalog();
      const target = await this.syncScope(model, isWide);
      if (target) applyResume(target);
      return true;
    }
    const left = this.leaveTrial(model);
    const ok = await this.look.setPhoneChatsEnabled(false);
    if (!ok) return false;
    clearOverlays();
    applyLeave(left.section, left.choice);
    return true;
  }
}
