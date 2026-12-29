/**
 * Pure TypeScript core state machines for HarmonyOS opt-in "Chats first" phone trial
 * (follow iOS #42803 / #43491):
 * - Device-local opt-in preference (off by default, compact phone only)
 * - Scoped chat resumption (per pairing + assistant): restores last conversation or explicit
 *   new-chat starter, unsent draft, and reading position without rewriting regular navigation
 * - Bottom shortcut bar & transactional More editor (fixed Chats / More ends + up to 4 shortcuts)
 * - History layer partitioning (Main Chat separate from Pinned, custom conversation groups, Chats)
 *   and pinned-row swipe anti-archive guard (pinned rows offer Unpin only, never Archive; blocks
 *   archive during optimistic unpin)
 *
 * Zero ArkUI / @kit dependencies so Node host unit tests import and exercise every rule directly.
 */

import { sortByConversationOrder } from './ConversationOrder.ts';
import type { ConversationGroup } from './ConversationGroups.ts';
import { conversationGroupOf } from './ConversationGroups.ts';
import { effectiveConversationPins, matchesConversationPin } from './ConversationPins.ts';
import type { ReadingAnchor } from './ConversationReading.ts';

export const PHONE_CHATS_LAB_ID: string = 'phone_chats_first';
export const PHONE_CHATS_STORAGE_KEY: string = 'labs.phoneChats';
export const PHONE_CHATS_CHOICE_PREFIX: string = 'phoneChats.choice.';
export const PHONE_CHATS_BAR_PREFIX: string = 'phoneChats.bar.';
export const PHONE_CHATS_STARTER_DRAFT_PREFIX: string = 'phoneChats.starterDraft.';
export const PHONE_CHATS_READING_PREFIX: string = 'phoneChats.reading.';
export const PHONE_CHATS_BAR_CAPACITY: number = 4;
export const PHONE_CHATS_FIXED_LEADING_ID: string = 'assistant';
export const PHONE_CHATS_FIXED_TRAILING_ID: string = 'more';
export const PHONE_CHATS_RESTING_INPUT_HEIGHT_VP: number = 52;
export const PHONE_CHATS_TAB_HEIGHT_VP: number = 52;
export const PHONE_CHATS_MIN_TOUCH_TARGET_VP: number = 48;
export const PHONE_CHATS_HISTORY_EDGE_VP: number = 28;
export const PHONE_CHATS_HISTORY_TRAVEL_RATIO: number = 0.68;
export const PHONE_CHATS_SNAP_DISTANCE_VP: number = 48;
export const PHONE_CHATS_SNAP_SLOP_VP: number = 6;

// ── Device-local switch storage helpers ──

export function parsePhoneChatsEnabled(raw: string | undefined | null): boolean {
  const clean = (raw || '').trim().toLowerCase();
  return clean === '1' || clean === 'true';
}

export function serializePhoneChatsEnabled(enabled: boolean): string {
  return enabled ? '1' : '0';
}

/**
 * Chats first applies strictly to compact phone layouts on this device; wide/unfolded foldables
 * and split-mode windows always retain their standard navigation.
 */
export function isPhoneChatsLayoutActive(enabled: boolean, isWide: boolean, hasProfile: boolean): boolean {
  return enabled === true && !isWide && hasProfile;
}

// ── Scoped identity & key builders ──

export interface PhoneChatScope {
  readonly group: string;
  readonly account: string;
  readonly assistant: string;
}

export function makePhoneChatScope(group: string, account: string, assistant: string): PhoneChatScope | null {
  const cleanGroup = (group || '').trim();
  const cleanAccount = (account || '').trim();
  const cleanAssistant = (assistant || '').trim() || 'assistant';
  if (!cleanAccount) return null;
  return { group: cleanGroup, account: cleanAccount, assistant: cleanAssistant };
}

export function samePhoneChatScope(a: PhoneChatScope | null | undefined, b: PhoneChatScope | null | undefined): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return a.group === b.group && a.account === b.account && a.assistant === b.assistant;
}

function utf8Length(value: string): number {
  let bytes = 0;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff && i + 1 < value.length) {
      bytes += 4;
      i++;
    } else bytes += 3;
  }
  return bytes;
}

export function phoneChatScopeSuffix(scope: PhoneChatScope): string {
  return `${scope.account}.${utf8Length(scope.group)}.${scope.group}.${scope.assistant}`;
}

export function phoneChatChoiceKey(scope: PhoneChatScope): string {
  return PHONE_CHATS_CHOICE_PREFIX + phoneChatScopeSuffix(scope);
}

export function phoneChatBarKey(scope: PhoneChatScope): string {
  return PHONE_CHATS_BAR_PREFIX + phoneChatScopeSuffix(scope);
}

export function phoneChatStarterDraftKey(scope: PhoneChatScope): string {
  return PHONE_CHATS_STARTER_DRAFT_PREFIX + phoneChatScopeSuffix(scope);
}

export function phoneChatReadingKey(scope: PhoneChatScope, conversationPath: string): string {
  return PHONE_CHATS_READING_PREFIX + phoneChatScopeSuffix(scope) + '.' + (conversationPath || '').trim();
}

// ── Choice & conversation key parsing ──

export interface PhoneChatSessionKey {
  readonly group: string;
  readonly machine: string;
  readonly session: string;
}

export function encodePhoneChatSessionKey(key: PhoneChatSessionKey): string {
  const group = (key.group || '').trim();
  const machine = (key.machine || '').trim();
  const session = (key.session || '').trim();
  if (!session) return '';
  return JSON.stringify([group, machine, session]);
}

export function decodePhoneChatSessionKey(raw: string | undefined | null): PhoneChatSessionKey | null {
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (Array.isArray(parsed) && parsed.length === 3 &&
      typeof parsed[0] === 'string' && typeof parsed[1] === 'string' && typeof parsed[2] === 'string') {
      const session = (parsed[2] as string).trim();
      if (!session) return null;
      return { group: (parsed[0] as string).trim(), machine: (parsed[1] as string).trim(), session };
    }
  } catch (_) {
    // Non-JSON saved values may still use the legacy `machine/session` path below.
    void raw;
  }
  // Also accept legacy `machine/session` path with empty group.
  const slash = raw.indexOf('/');
  if (slash > 0 && slash < raw.length - 1) {
    const machine = raw.slice(0, slash).trim();
    const session = raw.slice(slash + 1).trim();
    if (machine && session) return { group: '', machine, session };
  }
  return null;
}

export function samePhoneChatSessionKey(
  a: PhoneChatSessionKey | null | undefined,
  b: PhoneChatSessionKey | null | undefined
): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return a.group === b.group && a.machine === b.machine && a.session === b.session;
}

export type PhoneChatChoice =
  | { readonly kind: 'main' }
  | { readonly kind: 'starter' }
  | { readonly kind: 'conversation'; readonly key: PhoneChatSessionKey };

export function parsePhoneChatChoice(saved: string | null | undefined, group: string): PhoneChatChoice {
  if (saved === '') return { kind: 'starter' };
  if (typeof saved === 'string' && saved.length > 0) {
    const decoded = decodePhoneChatSessionKey(saved);
    if (decoded && decoded.group === (group || '').trim()) {
      return { kind: 'conversation', key: decoded };
    }
  }
  return { kind: 'main' };
}

export function serializePhoneChatChoice(choice: PhoneChatChoice): string | null {
  if (choice.kind === 'main') return null;
  if (choice.kind === 'starter') return '';
  return encodePhoneChatSessionKey(choice.key);
}

export function samePhoneChatChoice(a: PhoneChatChoice, b: PhoneChatChoice): boolean {
  if (a.kind !== b.kind) return false;
  if (a.kind === 'conversation' && b.kind === 'conversation') {
    return samePhoneChatSessionKey(a.key, b.key);
  }
  return true;
}

// ── Starter draft generation guard (late async read cannot clobber typing, erasure, or send) ──

export class PhoneStarterDraft {
  private currentText: string = '';
  private gen: number = 0;

  get text(): string { return this.currentText; }
  get generation(): number { return this.gen; }

  restore(saved: string, forGeneration: number): boolean {
    if (forGeneration !== this.gen) return false;
    this.currentText = saved;
    return true;
  }

  edit(nextText: string): void {
    this.gen++;
    this.currentText = nextText;
  }

  markSent(): void {
    this.gen++;
    this.currentText = '';
  }
}

// ── Scoped resume state machine ──

export interface PhoneChatResumeStore {
  get(key: string): string | null | undefined;
  set(key: string, value: string): void;
  remove(key: string): void;
}

export interface PhoneChatRowMeta {
  readonly key: PhoneChatSessionKey;
  readonly assistant: boolean;
  readonly archived: boolean;
  readonly deleted: boolean;
  readonly unlisted: boolean;
  readonly inSpace: boolean;
  readonly isAside: boolean;
  readonly manager: string;
}

export interface PhoneChatResumeTarget {
  readonly kind: 'main' | 'starter' | 'conversation';
  readonly key: PhoneChatSessionKey | null;
  readonly draft?: string;
  readonly reading?: ReadingAnchor;
}

export interface PhoneChatResumeContext {
  readonly scope: PhoneChatScope | null;
  readonly mainKey: PhoneChatSessionKey | null;
  readonly assistantShowsManager: (manager: string) => boolean;
  readonly isDeleted: (key: PhoneChatSessionKey) => boolean;
  readonly lookupRow: (key: PhoneChatSessionKey) => PhoneChatRowMeta | null;
  readonly otherAssistantOf: (key: PhoneChatSessionKey) => string | null;
}

export function isAcceptableResumeRow(row: PhoneChatRowMeta, ctx: PhoneChatResumeContext): boolean {
  return row.assistant &&
    !row.archived &&
    !row.deleted &&
    !row.unlisted &&
    !row.inSpace &&
    !row.isAside &&
    ctx.assistantShowsManager(row.manager);
}

export function parseSavedBarOrder(raw: string | null | undefined): string[] | null {
  if (typeof raw !== 'string') return null;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return null;
    const out: string[] = [];
    for (const item of parsed as Object[]) {
      if (typeof item === 'string' && item.trim()) out.push(item.trim());
    }
    return out;
  } catch (_) {
    return null;
  }
}

/**
 * Pure state machine mirroring iOS `PhoneChatResume.swift`:
 * - Without a saved choice, resumes into Main Chat.
 * - Restores last conversation or explicit starter, scoped per pairing + assistant.
 * - Preserves unsent drafts and reading positions per scope + conversation.
 * - Explicit opens supersede any in-flight restoration (including reopening the same key).
 * - A partial/offline list is never treated as proof that a saved conversation disappeared;
 *   only authoritative deletion, archival, unlisted/history-only, or space/manager mismatch
 *   triggers fallback to Main Chat.
 */
export class PhoneChatResumeState {
  private readonly store: PhoneChatResumeStore;
  private isEnabled: boolean = false;
  private activeScope: PhoneChatScope | null = null;
  private savedBarOrder: string[] | null = null;
  private activeChoice: PhoneChatChoice = { kind: 'main' };
  private restoringKey: PhoneChatSessionKey | null = null;
  private awaitingRowKey: PhoneChatSessionKey | null = null;
  private currentKey: PhoneChatSessionKey | null = null;
  private applying: boolean = false;
  private readonly scopedDrafts: Map<string, Map<string, string>> = new Map();
  private readonly scopedReading: Map<string, Map<string, ReadingAnchor>> = new Map();
  private readonly starters: Map<string, PhoneStarterDraft> = new Map();

  constructor(store: PhoneChatResumeStore, compactPhone: boolean = true) {
    this.store = store;
    this.isEnabled = compactPhone && parsePhoneChatsEnabled(store.get(PHONE_CHATS_STORAGE_KEY));
  }

  get enabled(): boolean { return this.isEnabled; }
  get scope(): PhoneChatScope | null { return this.activeScope; }
  get bar(): string[] | null { return this.savedBarOrder ? this.savedBarOrder.slice() : null; }
  get choice(): PhoneChatChoice { return this.activeChoice; }
  get restoring(): PhoneChatSessionKey | null { return this.restoringKey; }
  get awaitingRow(): PhoneChatSessionKey | null { return this.awaitingRowKey; }
  get current(): PhoneChatSessionKey | null { return this.currentKey; }

  setEnabled(value: boolean): void {
    const next = value === true;
    if (this.isEnabled === next) return;
    this.store.set(PHONE_CHATS_STORAGE_KEY, serializePhoneChatsEnabled(next));
    this.isEnabled = next;
    this.activeScope = null;
    this.savedBarOrder = null;
    this.restoringKey = null;
    this.awaitingRowKey = null;
    this.activeChoice = { kind: 'main' };
  }

  /**
   * Re-opens the regular layout's saved place before turning off the trial without rewriting it.
   * Returns the regular choice so the host shell can restore its original conversation/tab cleanly.
   */
  leave(regularSavedConversation: string | null | undefined, group: string, ctx?: PhoneChatResumeContext): PhoneChatChoice {
    const original = parsePhoneChatChoice(regularSavedConversation, group);
    let resolved: PhoneChatChoice = original;
    if (original.kind === 'conversation' && ctx) {
      const row = ctx.lookupRow(original.key);
      if (ctx.isDeleted(original.key) || (row && !isAcceptableResumeRow(row, ctx))) {
        resolved = { kind: 'main' };
      }
    }
    this.applying = true;
    try {
      this.currentKey = resolved.kind === 'conversation'
        ? resolved.key
        : resolved.kind === 'main'
          ? (ctx?.mainKey || null)
          : null;
    } finally {
      this.applying = false;
      this.setEnabled(false);
    }
    return resolved;
  }

  saveBar(order: readonly string[], expected: PhoneChatScope): boolean {
    if (!this.isEnabled || !samePhoneChatScope(this.activeScope, expected)) return false;
    const clean = order.filter((id: string) => !!id && id !== PHONE_CHATS_FIXED_LEADING_ID && id !== PHONE_CHATS_FIXED_TRAILING_ID);
    if (this.savedBarOrder && this.savedBarOrder.length === clean.length &&
      this.savedBarOrder.every((v: string, i: number) => v === clean[i])) {
      return false;
    }
    this.store.set(phoneChatBarKey(expected), JSON.stringify(clean));
    this.savedBarOrder = clean.slice();
    return true;
  }

  starterDraft(scope: PhoneChatScope): PhoneStarterDraft {
    const suffix = phoneChatScopeSuffix(scope);
    let draft = this.starters.get(suffix);
    if (!draft) {
      draft = new PhoneStarterDraft();
      const saved = this.store.get(phoneChatStarterDraftKey(scope));
      if (typeof saved === 'string' && saved.length > 0) {
        draft.restore(saved, draft.generation);
      }
      this.starters.set(suffix, draft);
    }
    return draft;
  }

  saveStarterDraft(scope: PhoneChatScope, text: string): void {
    const draft = this.starterDraft(scope);
    draft.edit(text);
    const key = phoneChatStarterDraftKey(scope);
    if (text.length > 0) this.store.set(key, text);
    else this.store.remove(key);
  }

  setScopedDraft(scope: PhoneChatScope, conversation: PhoneChatSessionKey, text: string): void {
    const suffix = phoneChatScopeSuffix(scope);
    const path = encodePhoneChatSessionKey(conversation);
    if (!path) return;
    let map = this.scopedDrafts.get(suffix);
    if (!map) {
      map = new Map<string, string>();
      this.scopedDrafts.set(suffix, map);
    }
    if (text.length > 0) map.set(path, text);
    else map.delete(path);
  }

  getScopedDraft(scope: PhoneChatScope, conversation: PhoneChatSessionKey): string {
    const map = this.scopedDrafts.get(phoneChatScopeSuffix(scope));
    if (!map) return '';
    return map.get(encodePhoneChatSessionKey(conversation)) || '';
  }

  setReadingPosition(scope: PhoneChatScope, conversation: PhoneChatSessionKey, anchor: ReadingAnchor): void {
    const suffix = phoneChatScopeSuffix(scope);
    const path = encodePhoneChatSessionKey(conversation);
    if (!path) return;
    let map = this.scopedReading.get(suffix);
    if (!map) {
      map = new Map<string, ReadingAnchor>();
      this.scopedReading.set(suffix, map);
    }
    const copy: ReadingAnchor = {
      id: anchor.atEnd ? '' : anchor.id,
      offset: anchor.atEnd ? 0 : anchor.offset,
      atEnd: anchor.atEnd
    };
    if (anchor.clearFloorSeq !== undefined) copy.clearFloorSeq = anchor.clearFloorSeq;
    if (anchor.history) copy.history = anchor.history;
    map.set(path, copy);
    this.store.set(phoneChatReadingKey(scope, path), JSON.stringify(copy));
  }

  getReadingPosition(scope: PhoneChatScope, conversation: PhoneChatSessionKey): ReadingAnchor | undefined {
    const suffix = phoneChatScopeSuffix(scope);
    const path = encodePhoneChatSessionKey(conversation);
    if (!path) return undefined;
    const cached = this.scopedReading.get(suffix)?.get(path);
    if (cached) return { ...cached };
    const raw = this.store.get(phoneChatReadingKey(scope, path));
    if (typeof raw !== 'string' || !raw) return undefined;
    try {
      const parsed = JSON.parse(raw) as Record<string, Object>;
      if (parsed && typeof parsed['id'] === 'string' && typeof parsed['offset'] === 'number' && typeof parsed['atEnd'] === 'boolean') {
        const anchor: ReadingAnchor = {
          id: parsed['id'] as string,
          offset: parsed['offset'] as number,
          atEnd: parsed['atEnd'] as boolean
        };
        if (typeof parsed['clearFloorSeq'] === 'number') anchor.clearFloorSeq = parsed['clearFloorSeq'] as number;
        if (typeof parsed['history'] === 'string' && parsed['history']) anchor.history = parsed['history'] as string;
        return anchor;
      }
    } catch (_) {
      return undefined;
    }
    return undefined;
  }

  private bind(next: PhoneChatScope): void {
    this.activeScope = next;
    this.savedBarOrder = parseSavedBarOrder(this.store.get(phoneChatBarKey(next)));
    this.activeChoice = parsePhoneChatChoice(this.store.get(phoneChatChoiceKey(next)), next.group);
    this.restoringKey = null;
    this.awaitingRowKey = null;
  }

  resume(scope: PhoneChatScope | null, ctx: PhoneChatResumeContext): PhoneChatResumeTarget | null {
    if (!this.isEnabled || !scope || samePhoneChatScope(scope, this.activeScope)) return null;
    this.bind(scope);
    this.applying = true;
    try {
      if (this.activeChoice.kind === 'main') {
        this.currentKey = ctx.mainKey;
        return {
          kind: 'main',
          key: ctx.mainKey,
          draft: ctx.mainKey ? this.getScopedDraft(scope, ctx.mainKey) : '',
          reading: ctx.mainKey ? this.getReadingPosition(scope, ctx.mainKey) : undefined
        };
      }
      if (this.activeChoice.kind === 'starter') {
        this.currentKey = null;
        return {
          kind: 'starter',
          key: null,
          draft: this.starterDraft(scope).text
        };
      }
      const key = this.activeChoice.key;
      this.restoringKey = key;
      const row = ctx.lookupRow(key);
      if (ctx.isDeleted(key) || (row !== null && !isAcceptableResumeRow(row, ctx))) {
        this.returnToMain(ctx.mainKey, ctx);
        return {
          kind: 'main',
          key: ctx.mainKey,
          draft: ctx.mainKey ? this.getScopedDraft(scope, ctx.mainKey) : '',
          reading: ctx.mainKey ? this.getReadingPosition(scope, ctx.mainKey) : undefined
        };
      }
      // Partial, paged, filtered or offline list is not proof that the chat disappeared.
      this.currentKey = key;
      return {
        kind: 'conversation',
        key,
        draft: this.getScopedDraft(scope, key),
        reading: this.getReadingPosition(scope, key)
      };
    } finally {
      this.applying = false;
    }
  }

  /**
   * Explicit user or deep-link open supersedes any in-flight restoration (including reopening
   * the same conversation key). Never persists another assistant's transient deep link under
   * the currently active assistant.
   */
  selected(key: PhoneChatSessionKey | null, ctx: PhoneChatResumeContext): void {
    if (!this.isEnabled || this.applying || !ctx.scope) return;
    if (!samePhoneChatScope(ctx.scope, this.activeScope)) this.bind(ctx.scope);
    this.restoringKey = null;
    this.awaitingRowKey = null;
    this.currentKey = key;
    if (!key) {
      this.record({ kind: 'starter' }, ctx.scope);
      return;
    }
    if (key.group !== ctx.scope.group || ctx.otherAssistantOf(key) !== null) return;
    if (samePhoneChatSessionKey(key, ctx.mainKey)) {
      this.record({ kind: 'main' }, ctx.scope);
      return;
    }
    const row = ctx.lookupRow(key);
    if (row) {
      if (isAcceptableResumeRow(row, ctx)) {
        this.record({ kind: 'conversation', key }, ctx.scope);
      }
    } else {
      // Wait for its authoritative row before persisting; never mark as eligible for auto-fallback.
      this.awaitingRowKey = key;
    }
  }

  /**
   * Reconciles a pending restoration or awaited explicit open once authoritative row data arrives.
   * Returns `'fallback_main'` when an in-flight restoration fell back to Main Chat.
   */
  reconcile(ctx: PhoneChatResumeContext): 'none' | 'persisted' | 'fallback_main' {
    if (!this.isEnabled) return 'none';
    const key = this.restoringKey || this.awaitingRowKey;
    if (!key || !samePhoneChatSessionKey(this.currentKey, key)) return 'none';
    const row = ctx.lookupRow(key);
    if (!row) {
      if (this.restoringKey && ctx.isDeleted(key)) {
        return this.fallBack(key, ctx) ? 'fallback_main' : 'none';
      }
      return 'none';
    }
    if (this.awaitingRowKey && samePhoneChatSessionKey(this.awaitingRowKey, key)) {
      this.selected(key, ctx);
      return 'persisted';
    }
    if (!isAcceptableResumeRow(row, ctx)) {
      return this.fallBack(key, ctx) ? 'fallback_main' : 'none';
    }
    return 'none';
  }

  fallBack(key: PhoneChatSessionKey, ctx: PhoneChatResumeContext): boolean {
    if (!this.isEnabled || !samePhoneChatSessionKey(this.restoringKey, key) || !samePhoneChatSessionKey(this.currentKey, key)) {
      return false;
    }
    this.returnToMain(ctx.mainKey, ctx);
    return true;
  }

  returnToMain(main: PhoneChatSessionKey | null, ctx: PhoneChatResumeContext): void {
    if (!this.activeScope || !samePhoneChatScope(this.activeScope, ctx.scope)) return;
    this.restoringKey = null;
    this.awaitingRowKey = null;
    this.record({ kind: 'main' }, this.activeScope);
    this.applying = true;
    try {
      this.currentKey = main;
    } finally {
      this.applying = false;
    }
  }

  private record(next: PhoneChatChoice, scope: PhoneChatScope): void {
    if (samePhoneChatChoice(this.activeChoice, next)) return;
    this.activeChoice = next;
    const saved = serializePhoneChatChoice(next);
    if (saved !== null) this.store.set(phoneChatChoiceKey(scope), saved);
    else this.store.remove(phoneChatChoiceKey(scope));
  }
}

// ── Bottom shortcut bar ordering & transactional More editor ──

/**
 * Projection of the shortcut bar between fixed `assistant` (Chats) and `more` (More) ends.
 * Up to 4 visible shortcuts fit between them. Unavailable or unshown entries stay preserved in
 * their relative positions across edits so switching devices/extensions never drops user state.
 */
export class PhoneBarOrder {
  static readonly capacity: number = PHONE_CHATS_BAR_CAPACITY;
  readonly available: ReadonlySet<string>;
  readonly messages: boolean;
  private orderedAll: string[];

  constructor(ordered: readonly string[], available: ReadonlySet<string> | readonly string[], messages: boolean = false) {
    this.available = available instanceof Set ? new Set(available) : new Set(available);
    this.messages = messages === true;
    const seen = new Set<string>();
    const filtered: string[] = [];
    for (const raw of ordered) {
      const id = (raw || '').trim();
      if (!id || id === PHONE_CHATS_FIXED_LEADING_ID || id === PHONE_CHATS_FIXED_TRAILING_ID || seen.has(id)) continue;
      seen.add(id);
      filtered.push(id);
    }
    this.orderedAll = filtered;
    if (this.messages && !this.visible.includes('messages')) {
      this.orderedAll = ['messages'].concat(this.orderedAll.filter((id: string) => id !== 'messages'));
    }
  }

  get all(): string[] { return this.orderedAll.slice(); }

  get visible(): string[] {
    const out: string[] = [];
    for (const id of this.orderedAll) {
      if (this.available.has(id)) {
        out.push(id);
        if (out.length >= PhoneBarOrder.capacity) break;
      }
    }
    return out;
  }

  get isFull(): boolean {
    return this.visible.length >= PhoneBarOrder.capacity;
  }

  clone(): PhoneBarOrder {
    return new PhoneBarOrder(this.orderedAll, this.available, this.messages);
  }

  equals(other: PhoneBarOrder | null | undefined): boolean {
    if (!other) return false;
    if (this.messages !== other.messages || this.orderedAll.length !== other.orderedAll.length) return false;
    for (let i = 0; i < this.orderedAll.length; i++) {
      if (this.orderedAll[i] !== other.orderedAll[i]) return false;
    }
    return true;
  }

  canMove(id: string): boolean {
    return id !== PHONE_CHATS_FIXED_LEADING_ID &&
      id !== PHONE_CHATS_FIXED_TRAILING_ID &&
      id !== 'messages' &&
      this.available.has(id);
  }

  /**
   * Moves `id` to visible slot `index`, or removes it from the visible bar when `index === null`.
   * Leaves unavailable ids and the unshown tail in their original relative positions.
   */
  place(id: string, index: number | null): boolean {
    if (!this.canMove(id)) return false;
    const before = this.visible;
    const next = before.filter((item: string) => item !== id);
    if (index !== null) {
      if (next.length >= PhoneBarOrder.capacity) return false;
      const clamped = Math.min(next.length, Math.max(0, Math.floor(index)));
      next.splice(clamped, 0, id);
    }
    if (before.length === next.length && before.every((item: string, idx: number) => item === next[idx])) {
      return false;
    }
    const beforeSet = new Set<string>(before);
    const result: string[] = [];
    let cursor = 0;
    for (const key of this.orderedAll) {
      if (beforeSet.has(key)) {
        if (cursor < next.length) result.push(next[cursor++]);
      } else if (key !== id) {
        result.push(key);
      }
    }
    while (cursor < next.length) result.push(next[cursor++]);
    this.orderedAll = result;
    return true;
  }

  static tabWidth(slotCount: number): number {
    const base = 86;
    return slotCount === 4 ? base - 2 : base;
  }

  static cellWidth(stripWidthVp: number, count: number): number {
    if (count <= 0) return PHONE_CHATS_MIN_TOUCH_TARGET_VP;
    const share = (stripWidthVp - 16) / count;
    return Math.min(PhoneBarOrder.tabWidth(count), Math.max(PHONE_CHATS_MIN_TOUCH_TARGET_VP, share));
  }

  static slotAtPoint(
    pointX: number,
    pointY: number,
    strip: { readonly minX: number; readonly minY: number; readonly width: number; readonly height: number },
    others: number,
    rtl: boolean = false
  ): number | null {
    if (strip.width <= 0) return null;
    const maxY = strip.minY + strip.height;
    if (pointY < strip.minY - PHONE_CHATS_SNAP_DISTANCE_VP || pointY > maxY + PHONE_CHATS_SNAP_DISTANCE_VP) {
      return null;
    }
    const width = PhoneBarOrder.cellWidth(strip.width, others + 3);
    const midX = strip.minX + strip.width / 2;
    const distance = (pointX - midX) * (rtl ? -1 : 1);
    const center = others / 2;
    const raw = Math.round(distance / width + center);
    return Math.min(others, Math.max(0, raw));
  }
}

export interface PhoneBarCard {
  readonly id: string;
  readonly spaceKind: string;
  readonly title: string;
  readonly count: number;
  readonly needs: boolean;
  readonly hiddenInSidebar?: boolean;
  readonly movable?: boolean;
}

export interface PhoneBarDisplayProjection {
  readonly main: PhoneBarCard[];
  readonly away: PhoneBarCard[];
  readonly tabs: PhoneBarCard[];
  readonly pins: PhoneBarCard[];
  readonly full: boolean;
  /** True when any destination still inside More waits on the user (for accessibility speech, never a second dot). */
  readonly waiting: boolean;
  readonly hasAgents: boolean;
}

export interface PhoneBarCatalogInput {
  readonly scope: PhoneChatScope | null;
  readonly main: readonly PhoneBarCard[];
  readonly away: readonly PhoneBarCard[];
  readonly savedOrder: readonly string[];
  readonly messages: boolean;
  readonly assistantCard: PhoneBarCard;
  readonly moreCard: PhoneBarCard;
}

export function matchPhoneBarCards(cards: readonly PhoneBarCard[], query: string): PhoneBarCard[] {
  const words = (query || '').trim().toLowerCase().split(/\s+/).filter((w: string) => w.length > 0);
  if (words.length === 0) return cards.slice();
  return cards.filter((card: PhoneBarCard) => {
    const title = (card.title || '').toLowerCase();
    return words.every((word: string) => title.includes(word));
  });
}

/**
 * Pure transactional state machine for the bottom shortcut bar & More page editor:
 * - Supports both drag-drop preview (`liftCardId` + `dropSlot`) and tap controls (`choose`, `step`, `place`).
 * - Entering edit mode clears any active search query so the full grid can receive returned cards.
 * - Only `confirm()` commits to the active scope; `cancel()`, interruption, or scope change discards drafts.
 * - `unpinOutsideEdit()` shares freshness/owner checks and commits immediately outside edit mode.
 */
export class PhoneBarEditorModel {
  private scopeRef: PhoneChatScope | null = null;
  private mainCards: PhoneBarCard[] = [];
  private awayCards: PhoneBarCard[] = [];
  private byId: Map<string, PhoneBarCard> = new Map();
  private assistantCard: PhoneBarCard = { id: PHONE_CHATS_FIXED_LEADING_ID, spaceKind: 'persona', title: 'Chats', count: 0, needs: true, movable: false };
  private moreCard: PhoneBarCard = { id: PHONE_CHATS_FIXED_TRAILING_ID, spaceKind: 'more', title: 'More', count: 0, needs: false, movable: false };
  private initialOrder: PhoneBarOrder = new PhoneBarOrder([], [], false);
  private draftOrder: PhoneBarOrder | null = null;
  private isEditing: boolean = false;
  private searchQuery: string = '';
  private adjustingCardId: string = '';
  private liftedCardId: string = '';
  private liftedFromBar: boolean = false;
  private dropSlotIndex: number | null = null;
  private seq: number = 0;
  private projection: PhoneBarDisplayProjection = {
    main: [], away: [], tabs: [], pins: [], full: false, waiting: false, hasAgents: false
  };

  get scope(): PhoneChatScope | null { return this.scopeRef; }
  get editing(): boolean { return this.isEditing; }
  get query(): string { return this.searchQuery; }
  get adjusting(): PhoneBarCard | null { return this.adjustingCardId ? (this.byId.get(this.adjustingCardId) || null) : null; }
  get liftCardId(): string { return this.liftedCardId; }
  get liftFromBar(): boolean { return this.liftedFromBar; }
  get dropSlot(): number | null { return this.dropSlotIndex; }
  get generation(): number { return this.seq; }
  get display(): PhoneBarDisplayProjection { return this.projection; }
  get draft(): PhoneBarOrder | null { return this.draftOrder; }
  get initial(): PhoneBarOrder { return this.initialOrder; }

  updateCatalog(input: PhoneBarCatalogInput): void {
    const available = new Set<string>();
    const allCards = input.main.concat(input.away);
    for (const card of allCards) {
      if (card.movable !== false) available.add(card.id);
    }
    if (!input.messages) available.delete('messages');
    const nextInitial = new PhoneBarOrder(input.savedOrder, available, input.messages);
    const scopeSwitched = !samePhoneChatScope(this.scopeRef, input.scope);
    if (scopeSwitched || !this.initialOrder.equals(nextInitial)) {
      this.resetDraft();
    }
    this.scopeRef = input.scope;
    this.mainCards = input.main.slice();
    this.awayCards = input.away.slice();
    this.byId = new Map<string, PhoneBarCard>();
    for (const card of allCards) {
      if (!this.byId.has(card.id)) this.byId.set(card.id, card);
    }
    this.assistantCard = input.assistantCard;
    this.moreCard = input.moreCard;
    this.initialOrder = nextInitial;
    if (scopeSwitched) this.searchQuery = '';
    this.reproject();
  }

  setQuery(next: string): void {
    if (this.searchQuery === next) return;
    this.searchQuery = next;
    this.reproject();
  }

  canMove(id: string): boolean {
    return this.initialOrder.canMove(id);
  }

  beginEdit(): void {
    if (this.isEditing) return;
    this.draftOrder = this.initialOrder.clone();
    this.isEditing = true;
    this.searchQuery = '';
    this.reproject();
  }

  cancel(): void {
    this.resetDraft();
    this.reproject();
  }

  stop(): void {
    this.cancel();
  }

  private resetDraft(): void {
    this.seq++;
    this.isEditing = false;
    this.draftOrder = null;
    this.adjustingCardId = '';
    this.liftedCardId = '';
    this.liftedFromBar = false;
    this.dropSlotIndex = null;
  }

  choose(cardId: string): 'none' | 'adjusting' | 'added' {
    if (!this.draftOrder || !this.canMove(cardId) || this.liftedCardId) return 'none';
    if (this.draftOrder.visible.includes(cardId)) {
      this.adjustingCardId = cardId;
      return 'adjusting';
    }
    if (this.place(cardId, this.draftOrder.visible.length)) {
      return 'added';
    }
    return 'none';
  }

  dismissAdjusting(): void {
    this.adjustingCardId = '';
  }

  canStep(cardId: string, delta: -1 | 1): boolean {
    if (!this.draftOrder || this.liftedCardId) return false;
    const order = this.draftOrder.visible;
    const idx = order.indexOf(cardId);
    if (idx < 0) return false;
    const next = idx + delta;
    return next >= 0 && next < order.length;
  }

  step(cardId: string, delta: -1 | 1): boolean {
    if (!this.canStep(cardId, delta) || !this.draftOrder) return false;
    const idx = this.draftOrder.visible.indexOf(cardId);
    return this.place(cardId, idx + delta);
  }

  place(cardId: string, index: number | null): boolean {
    if (!this.draftOrder) return false;
    const moved = this.draftOrder.place(cardId, index);
    if (!moved) return false;
    if (index === null && this.adjustingCardId === cardId) this.adjustingCardId = '';
    this.reproject();
    return true;
  }

  beginDrag(cardId: string, fromBar: boolean): boolean {
    if (!this.canMove(cardId)) return false;
    if (!fromBar && this.isEditing && this.projection.full) return false;
    if (!this.isEditing) this.beginEdit();
    this.liftedCardId = cardId;
    this.liftedFromBar = fromBar;
    const currentIdx = this.draftOrder ? this.draftOrder.visible.indexOf(cardId) : -1;
    this.dropSlotIndex = currentIdx >= 0 ? currentIdx : null;
    this.reproject();
    return true;
  }

  updateDragSlot(slot: number | null): void {
    if (!this.liftedCardId) return;
    if (!this.liftedFromBar && this.projection.full) return;
    if (this.dropSlotIndex === slot) return;
    this.dropSlotIndex = slot;
    this.reproject();
  }

  endDrag(cancelled: boolean, returnToMore: boolean = false): boolean {
    if (!this.liftedCardId) return false;
    const cardId = this.liftedCardId;
    const fromBar = this.liftedFromBar;
    const slot = this.dropSlotIndex;
    this.liftedCardId = '';
    this.liftedFromBar = false;
    this.dropSlotIndex = null;
    let changed = false;
    if (!cancelled && this.draftOrder) {
      if (slot !== null) {
        changed = this.draftOrder.place(cardId, slot);
      } else if (fromBar && returnToMore) {
        changed = this.draftOrder.place(cardId, null);
      }
    }
    this.reproject();
    return changed;
  }

  confirm(
    liveScope: PhoneChatScope | null,
    liveSavedOrder: readonly string[],
    save: (nextOrder: string[], scope: PhoneChatScope) => boolean
  ): boolean {
    if (!this.draftOrder || this.liftedCardId || !this.scopeRef || !samePhoneChatScope(this.scopeRef, liveScope)) {
      this.cancel();
      return false;
    }
    const liveInitial = new PhoneBarOrder(liveSavedOrder, this.initialOrder.available, this.initialOrder.messages);
    if (!liveInitial.equals(this.initialOrder)) {
      this.cancel();
      return false;
    }
    const committed = this.draftOrder.all;
    const changed = !this.draftOrder.equals(this.initialOrder);
    if (changed) {
      save(committed, this.scopeRef);
    }
    this.initialOrder = this.draftOrder.clone();
    this.resetDraft();
    this.reproject();
    return true;
  }

  unpinOutsideEdit(
    cardId: string,
    liveScope: PhoneChatScope | null,
    liveSavedOrder: readonly string[],
    save: (nextOrder: string[], scope: PhoneChatScope) => boolean
  ): boolean {
    if (this.isEditing || this.liftedCardId || !this.canMove(cardId) || !this.scopeRef ||
      !samePhoneChatScope(this.scopeRef, liveScope)) {
      return false;
    }
    const liveInitial = new PhoneBarOrder(liveSavedOrder, this.initialOrder.available, this.initialOrder.messages);
    if (!liveInitial.equals(this.initialOrder) || !liveInitial.visible.includes(cardId)) {
      return false;
    }
    const next = liveInitial.clone();
    if (!next.place(cardId, null)) return false;
    save(next.all, this.scopeRef);
    this.initialOrder = next;
    this.reproject();
    return true;
  }

  private reproject(): void {
    const order = this.draftOrder || this.initialOrder;
    const visible = order.visible.slice();
    const full = visible.length >= PhoneBarOrder.capacity;
    if (this.liftedCardId) {
      const idx = visible.indexOf(this.liftedCardId);
      if (idx >= 0) visible.splice(idx, 1);
      if (this.dropSlotIndex !== null) {
        visible.splice(Math.min(Math.max(0, this.dropSlotIndex), visible.length), 0, this.liftedCardId);
      }
    }
    const visibleSet = new Set<string>(visible);
    const middle: PhoneBarCard[] = [];
    for (const id of visible) {
      const card = this.byId.get(id);
      if (card) middle.push(card);
    }
    const tabs: PhoneBarCard[] = [this.assistantCard].concat(middle, [this.moreCard]);
    const pins: PhoneBarCard[] = [];
    for (const id of this.initialOrder.visible) {
      const card = this.byId.get(id);
      if (card && id !== 'agents' && id !== 'messages') pins.push(card);
    }
    const first = this.mainCards.filter((card: PhoneBarCard) => !visibleSet.has(card.id));
    const last = this.awayCards.filter((card: PhoneBarCard) => !visibleSet.has(card.id));
    const waiting = first.concat(last).some((card: PhoneBarCard) => card.needs && card.count > 0);
    this.projection = {
      main: matchPhoneBarCards(first, this.searchQuery),
      away: matchPhoneBarCards(last, this.searchQuery),
      tabs,
      pins,
      full,
      waiting,
      hasAgents: visibleSet.has('agents')
    };
  }
}

/**
 * Formats accessible announcement for a bottom bar tab or More card.
 * `More` never renders a second alert dot, but screen readers announce waiting work.
 */
export function formatPhoneBarAccessibilityLabel(
  card: PhoneBarCard,
  waitingInMore: boolean,
  editing: boolean,
  canMove: boolean,
  labels: {
    readonly waitingForYou: string;
    readonly needsYouCount: (count: number) => string;
    readonly edit: string;
    readonly separator: string;
  }
): string {
  const parts: string[] = [card.title];
  if (card.id === PHONE_CHATS_FIXED_TRAILING_ID && waitingInMore) {
    parts.push(labels.waitingForYou);
  } else if (card.count > 0) {
    parts.push(card.needs ? labels.needsYouCount(card.count) : String(card.count));
  }
  if (editing && canMove) {
    parts.push(labels.edit);
  }
  return parts.join(labels.separator);
}

// ── History layer partitioning & pinned swipe anti-archive guard ──

export interface PhoneHistoryRowInput {
  readonly id: string;
  readonly machine: string;
  readonly group: string;
  readonly manager: string;
  readonly title: string;
  readonly lastText: string;
  readonly updatedAt: string;
  readonly archived: boolean;
  readonly deleted: boolean;
  readonly unlisted: boolean;
  readonly isAside: boolean;
  readonly isTaskChat: boolean;
  readonly listedInAgents: boolean;
  readonly needsYou: boolean;
  readonly tags: readonly string[];
}

export interface PhoneHistoryGroupSection<Row extends PhoneHistoryRowInput> {
  readonly group: ConversationGroup;
  readonly rows: Row[];
}

export interface PhoneHistoryPartition<Row extends PhoneHistoryRowInput> {
  readonly main: Row | null;
  readonly pinned: Row[];
  readonly groups: PhoneHistoryGroupSection<Row>[];
  readonly chats: Row[];
}

function historyUpdatedStamp(updatedAt: string): number {
  const stamp = Date.parse(updatedAt || '');
  return Number.isFinite(stamp) ? stamp : Number.NEGATIVE_INFINITY;
}

function sortHistoryRowsNewest<Row extends PhoneHistoryRowInput>(rows: Row[]): Row[] {
  return rows.slice().sort((a: Row, b: Row) => {
    const diff = historyUpdatedStamp(b.updatedAt) - historyUpdatedStamp(a.updatedAt);
    if (diff !== 0) return diff;
    return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
  });
}

/**
 * Partitions assistant conversations for the full-screen phone history layer:
 * - Main Chat is always separated from Pinned, custom conversation groups, and Chats.
 * - Background supervisor, archived, deleted, unlisted, and aside chats are excluded.
 * - Scheduled task chats follow `includeTasks` except unanswered `needsYou` chats always remain reachable.
 * - Pinned rows preserve Hub pin order and never repeat in custom groups or Chats.
 * - Custom conversation groups preserve group order and colors.
 */
export function partitionPhoneChatHistory<Row extends PhoneHistoryRowInput>(
  rows: readonly Row[],
  options: {
    readonly mainId: string;
    readonly mainMachineId: string;
    readonly sidebarConfig: Record<string, Object>;
    readonly groups: readonly ConversationGroup[];
    readonly order: readonly string[];
    readonly includeTasks: boolean;
    readonly scopeGroup?: string;
    readonly scopeManager?: string;
  }
): PhoneHistoryPartition<Row> {
  const bg = typeof options.sidebarConfig['background_supervisor'] === 'string'
    ? (options.sidebarConfig['background_supervisor'] as string).trim()
    : '';
  const scopeGroup = (options.scopeGroup || '').trim();
  const scopeManager = (options.scopeManager || '').trim();

  let main: Row | null = null;
  const eligible: Row[] = [];
  for (const row of rows) {
    if (!row.id) continue;
    if (scopeGroup && row.group && row.group !== scopeGroup) continue;
    if (scopeManager && row.manager && row.manager !== scopeManager) continue;
    if (row.id === options.mainId && (!options.mainMachineId || !row.machine || row.machine === options.mainMachineId)) {
      if (!main) main = row;
      continue;
    }
    if (row.id === bg || row.archived || row.deleted || row.unlisted || row.isAside) continue;
    if (row.listedInAgents && !row.needsYou) continue;
    eligible.push(row);
  }

  const groupedIds = new Set<string>();
  for (const row of eligible) {
    if (conversationGroupOf(row.tags, options.groups)) {
      groupedIds.add(row.id);
    }
  }
  const effectivePins = effectiveConversationPins(options.sidebarConfig, groupedIds);
  const pinnedById = new Map<string, Row>();
  for (const row of eligible) {
    if (matchesConversationPin(effectivePins, row.id, row.machine)) {
      const existing = pinnedById.get(row.id);
      if (!existing) pinnedById.set(row.id, row);
    }
  }
  const pinned: Row[] = [];
  const pinnedKeys = new Set<string>();
  for (const pin of effectivePins) {
    const row = pinnedById.get(pin.conversation_id);
    if (row) {
      pinned.push(row);
      pinnedKeys.add(row.machine + '\u0000' + row.id);
    }
  }

  const groupBuckets = new Map<string, Row[]>();
  for (const grp of options.groups) groupBuckets.set(grp.tag, []);
  const ungrouped: Row[] = [];
  for (const row of eligible) {
    const rowKey = row.machine + '\u0000' + row.id;
    if (pinnedKeys.has(rowKey)) continue;
    if (!options.includeTasks && row.isTaskChat && !row.needsYou) continue;
    const tag = conversationGroupOf(row.tags, options.groups);
    if (tag && groupBuckets.has(tag)) {
      groupBuckets.get(tag)!.push(row);
    } else {
      ungrouped.push(row);
    }
  }

  const groups: PhoneHistoryGroupSection<Row>[] = [];
  for (const grp of options.groups) {
    const bucket = groupBuckets.get(grp.tag) || [];
    if (bucket.length > 0) {
      groups.push({
        group: grp,
        rows: sortByConversationOrder(sortHistoryRowsNewest(bucket), options.order, (r: Row) => r.id)
      });
    }
  }

  const chats = sortByConversationOrder(sortHistoryRowsNewest(ungrouped), options.order, (r: Row) => r.id);
  return { main, pinned, groups, chats };
}

export function filterPhoneHistoryRows<Row extends PhoneHistoryRowInput>(rows: readonly Row[], query: string): Row[] {
  const words = (query || '').trim().toLowerCase().split(/\s+/).filter((w: string) => w.length > 0);
  if (words.length === 0) return rows.slice();
  return rows.filter((row: Row) => {
    const haystack = ((row.title || '') + ' ' + (row.lastText || '')).toLowerCase();
    return words.every((w: string) => haystack.includes(w));
  });
}

export type PhoneHistorySectionKind = 'pinned' | 'group' | 'chats';
export type PhoneHistorySwipeAction = 'none' | 'unpin' | 'archive';

export interface PhoneHistorySwipeGuardInput {
  readonly section: PhoneHistorySectionKind;
  readonly isMain: boolean;
  readonly isBackgroundSupervisor: boolean;
  readonly canWrite: boolean;
  readonly pinsSupported: boolean;
  readonly currentlyPinned: boolean;
  readonly pinWritePending: boolean;
  readonly groupWritePending: boolean;
  readonly optimisticUnpinActive: boolean;
}

/**
 * Enforces the iOS #43491 pinned-row swipe safety invariant:
 * - A pinned row in the Pinned section offers `unpin` only, never `archive` (returns `none` when
 *   pins are unsupported or a pin/group write is pending).
 * - During an optimistic unpin (or while any pin/group write is pending), a row in Chats/group
 *   cannot be archived from its temporary location either.
 * - Main Chat and background supervisor never offer swipe actions.
 */
export function resolvePhoneHistorySwipeAction(input: PhoneHistorySwipeGuardInput): PhoneHistorySwipeAction {
  if (!input.canWrite || input.isMain || input.isBackgroundSupervisor) return 'none';
  if (input.pinWritePending || input.groupWritePending || input.optimisticUnpinActive) return 'none';
  if (input.section === 'pinned') {
    return input.pinsSupported && input.currentlyPinned ? 'unpin' : 'none';
  }
  if (input.currentlyPinned) return 'none';
  return 'archive';
}
