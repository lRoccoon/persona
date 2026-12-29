/**
 * Pure TypeScript sidebar navigation ordering, visibility, start-page sync, and
 * `GET`/`PUT /api/v1/navigation` validation aligned with `server/internal/assistant/navigation.go`
 * and `web/src/lib/sidebar-pages.ts`.
 */

export const SIDEBAR_PAGES_MAX: number = 256;
export const SIDEBAR_GROUPS_MAX: number = 32;
export const SIDEBAR_GROUP_TITLE_MAX: number = 40;

const START_PAGE_RE = /^(?:[a-z][a-z0-9-]{0,63}|p:[^/\x00-\x20\x7f]{1,128}\/[^/\x00-\x20\x7f]{1,128})$/;
const SIDEBAR_GROUP_ID_RE = /^(?:u:[a-z0-9]{1,16}|[a-z][a-z0-9-]{0,31})$/;

export type NavigationSyncStatus = 'unknown' | 'synced' | 'localOnly' | 'readOnly' | 'error';

export interface SidebarPageGroup {
  readonly id: string;
  readonly title?: string;
  readonly otherFields?: Record<string, Object>;
}

export interface SidebarPagesConfig {
  readonly order: string[];
  readonly shown: string[];
  readonly hidden: string[];
  readonly more?: boolean;
  readonly groups?: SidebarPageGroup[];
  readonly assign?: Record<string, string>;
  readonly removed?: string[];
  readonly otherFields?: Record<string, Object>;
}

export interface HubNavigationRecord {
  readonly start?: string;
  readonly pages?: SidebarPagesConfig;
  readonly sidebar_omitted?: string[];
  readonly sidebar_enabled?: string[];
  readonly overview?: Object[];
}

export const SIDEBAR_VISIBILITY_V1_FEATURE: string = 'navigation_sidebar_visibility_v1';
export const SIDEBAR_VISIBILITY_V2_FEATURE: string = 'navigation_sidebar_visibility_v2';

export const DEFAULT_HARMONY_SIDEBAR_KEYS: readonly string[] = [
  'home',
  'agents',
  'projects',
  'recordings',
  'inbox',
  'todos',
  'routines',
  'kb',
  'health',
  'machines',
  'applications',
  'settings'
];

/** Pages that stay in the sidebar list by default once enabled. Empty since #44362: all sidebar pages (built-in and extension) default to hidden until explicitly opted in via `sidebar_enabled`. */
export const TOP_SIDEBAR_KEYS: ReadonlySet<string> = new Set<string>([]);

export function isExtensionSidebarPage(key: string): boolean {
  return key.startsWith('p:');
}

export function isBuiltInSidebarPage(key: string): boolean {
  return !!key && !isExtensionSidebarPage(key);
}

/** Use the shared page IDs on the wire while accepting Harmony's older saved keys. */
export function sharedSidebarPageKey(key: string): string {
  if (key === 'knowledge') return 'kb';
  if (key === 'schedules') return 'routines';
  if (key === 'review_center') return 'review-center';
  return key;
}

export function canonicalSidebarPageKey(spaceOrKey: string): string {
  const k = spaceOrKey.trim();
  if (k === 'overview') return 'home';
  if (k === 'persona') return 'persona';
  if (k === 'todo') return 'todos';
  if (k === 'machines' || k === 'resources' || k === 'devices' || k === 'token_usage') return 'machines';
  if (k === 'review_center') return 'review-center';
  return sharedSidebarPageKey(k);
}

export function harmonySpaceForPageKey(pageKey: string): string {
  const k = pageKey.trim();
  if (k === '' || k === 'persona') return 'persona';
  if (k === 'home' || k === 'overview') return 'overview';
  if (k === 'todos' || k === 'todo') return 'todo';
  if (k === 'machines' || k === 'resources' || k === 'devices' || k === 'token_usage') return 'resources';
  if (k === 'kb') return 'knowledge';
  if (k === 'routines') return 'schedules';
  if (k === 'review-center') return 'review_center';
  return k;
}

export function normalizeStartPageKeyForSync(key: string): string {
  const canonical = canonicalSidebarPageKey(key);
  if (!canonical || canonical === 'persona' || !isValidNavigationPageKey(canonical)) return '';
  return canonical;
}

export function sidebarPageAliases(pageKey: string): string[] {
  const canon = canonicalSidebarPageKey(pageKey);
  if (canon === 'home') return ['home', 'overview'];
  if (canon === 'persona') return ['persona'];
  if (canon === 'todos') return ['todos', 'todo'];
  if (canon === 'machines') return ['machines', 'resources', 'devices', 'token_usage'];
  if (canon === 'kb') return ['kb', 'knowledge'];
  if (canon === 'routines') return ['routines', 'schedules'];
  return canon ? [canon] : [];
}

export function normalizeNavigationOrderList(order: readonly string[]): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (const raw of order) {
    const canon = canonicalSidebarPageKey(raw);
    if (!canon || seen.has(canon)) continue;
    seen.add(canon);
    out.push(canon);
  }
  return out;
}

export function isValidNavigationPageKey(key: string): boolean {
  if (key === '') return true;
  return START_PAGE_RE.test(key);
}

export function isValidSidebarGroupId(id: string): boolean {
  if (id === '') return true;
  return SIDEBAR_GROUP_ID_RE.test(id);
}

function asObj(value: Object | undefined | null): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function copyOtherFields(record: Record<string, Object>, knownKeys: readonly string[]): Record<string, Object> | undefined {
  const fields: Record<string, Object> = { ...record };
  for (const key of knownKeys) delete fields[key];
  return Object.keys(fields).length ? fields : undefined;
}

function cleanKeyList(raw: Object | undefined): string[] {
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  for (const item of raw as Object[]) {
    if (typeof item !== 'string' || item.length === 0) continue;
    // Upgrade legacy Harmony underscore key `'token_usage'` to canonical wire key `'machines'`.
    const normalized = item === 'token_usage' ? 'machines' : sharedSidebarPageKey(item);
    if (isValidNavigationPageKey(normalized) && !out.includes(normalized)) {
      out.push(normalized);
      if (out.length >= SIDEBAR_PAGES_MAX) break;
    }
  }
  return out;
}

export function readSidebarOmitted(raw: Object | undefined): string[] {
  return cleanKeyList(raw);
}

export function readSidebarEnabled(raw: Object | undefined): string[] {
  return cleanKeyList(raw);
}

export function isSidebarPageVisible(
  key: string,
  sidebarEnabled: readonly string[] = [],
  sidebarOmitted: readonly string[] = [],
  v2OptIn: boolean = true
): boolean {
  const canon = canonicalSidebarPageKey(key);
  if (!canon) return false;
  const omitted = new Set<string>(readSidebarOmitted(sidebarOmitted as Object).map(canonicalSidebarPageKey));
  if (omitted.has(canon)) return false;
  if (!v2OptIn) return true;
  const enabled = new Set<string>(readSidebarEnabled(sidebarEnabled as Object).map(canonicalSidebarPageKey));
  return enabled.has(canon);
}

export interface SidebarLayoutRows {
  pages: string[];
  omitted: string[];
}

export function sidebarLayoutRows(
  config: SidebarPagesConfig,
  mask: string[],
  enabled: readonly string[] = [],
  v2OptIn: boolean = true,
  catalogKeys: readonly string[] = DEFAULT_HARMONY_SIDEBAR_KEYS
): SidebarLayoutRows {
  const omitted = readSidebarOmitted(mask);
  const enabledKeys = readSidebarEnabled(enabled as Object);
  const enabledSet = projectHealthVisibilitySet(
    catalogKeys,
    new Set(normalizeNavigationOrderList(v2OptIn ? enabledKeys : catalogKeys))
  );
  const omittedSet = projectHealthVisibilitySet(
    catalogKeys,
    new Set(normalizeNavigationOrderList(omitted))
  );
  const hiddenSet = new Set(normalizeNavigationOrderList(config.hidden));
  const orderedBuiltIns = orderNavigationKeys(catalogKeys, normalizeNavigationOrderList(config.order));
  const pages = orderedBuiltIns.filter((key: string) =>
    enabledSet.has(key) && !omittedSet.has(key) && !hiddenSet.has(key)
  );
  const visibleSet = new Set(pages);
  const hasNativeHealthOnly = catalogKeys.includes('health') && !catalogKeys.includes(HEALTH_EXTENSION_PAGE_KEY);
  const hiddenRows: string[] = [];
  if (v2OptIn) {
    for (const key of orderedBuiltIns) {
      if (!visibleSet.has(key) && !hiddenRows.includes(key)) hiddenRows.push(key);
    }
    for (const key of omitted) {
      const canon = canonicalSidebarPageKey(key);
      if (hasNativeHealthOnly && canon === HEALTH_EXTENSION_PAGE_KEY) continue;
      if (canon && !visibleSet.has(canon) && !hiddenRows.includes(key)) hiddenRows.push(key);
    }
  } else {
    for (const key of omitted) {
      const canon = canonicalSidebarPageKey(key);
      if (canon && !visibleSet.has(canon) && !hiddenRows.includes(key)) hiddenRows.push(key);
    }
  }
  return { pages, omitted: hiddenRows };
}

export function moveSidebarPage(config: SidebarPagesConfig, rows: SidebarLayoutRows, key: string,
  delta: -1 | 1, catalogKeys: readonly string[] = DEFAULT_HARMONY_SIDEBAR_KEYS): SidebarPagesConfig | undefined {
  const index = rows.pages.indexOf(key);
  const neighbor = rows.pages[index + delta];
  if (index < 0 || !neighbor) return undefined;
  const existing = normalizeNavigationOrderList(config.order);
  const order = preserveReorderedNavigationKeys(existing, orderNavigationKeys(catalogKeys, existing));
  return { ...config, order: order.map((page: string) => page === key ? neighbor : page === neighbor ? key : page) };
}

export function sidebarCatalogKeys(includeReviewCenter: boolean = false): string[] {
  if (!includeReviewCenter) return DEFAULT_HARMONY_SIDEBAR_KEYS.slice();
  const keys = DEFAULT_HARMONY_SIDEBAR_KEYS.slice();
  const settingsIndex = keys.indexOf('settings');
  if (settingsIndex >= 0) keys.splice(settingsIndex, 0, 'review-center');
  else keys.push('review-center');
  return keys;
}

export function removeHiddenSidebarPage(config: SidebarPagesConfig, key: string): SidebarPagesConfig | undefined {
  const canon = canonicalSidebarPageKey(key);
  if (!canon) return undefined;
  const nextHidden = config.hidden.filter((item: string) => canonicalSidebarPageKey(item) !== canon);
  if (nextHidden.length === config.hidden.length) return undefined;
  return { ...config, hidden: nextHidden };
}

function cleanPageAssignments(raw: Object | undefined): Record<string, string> | undefined {
  const assign = asObj(raw);
  if (!assign) return undefined;
  const out: Record<string, string> = {};
  const seen = new Set<string>();
  for (const key of Object.keys(assign)) {
    const value = assign[key];
    if (typeof value !== 'string' || !key || !isValidNavigationPageKey(key) || !isValidSidebarGroupId(value)) continue;
    const canonical = sharedSidebarPageKey(key);
    // When both spellings are saved, use the assignment under the shared key.
    if (key === canonical || !seen.has(canonical)) out[canonical] = value;
    seen.add(canonical);
    if (seen.size >= SIDEBAR_PAGES_MAX) break;
  }
  return seen.size ? out : undefined;
}

export function emptySidebarPagesConfig(): SidebarPagesConfig {
  return { order: [], shown: [], hidden: [] };
}

export function hasSidebarPagesChoices(pages: SidebarPagesConfig | undefined): boolean {
  if (!pages) return false;
  return pages.order.length > 0 ||
    pages.shown.length > 0 ||
    pages.hidden.length > 0 ||
    pages.more !== undefined ||
    (pages.groups !== undefined && pages.groups.length > 0) ||
    (pages.removed !== undefined && pages.removed.length > 0) ||
    (pages.assign !== undefined && Object.keys(pages.assign).length > 0) ||
    pages.otherFields !== undefined;
}

export function readSidebarPages(raw: Object | undefined | null): SidebarPagesConfig | undefined {
  const obj = asObj(raw);
  if (!obj) return undefined;
  const order = cleanKeyList(obj['order']);
  const shown = cleanKeyList(obj['shown']);
  const hidden = cleanKeyList(obj['hidden']);
  const more = typeof obj['more'] === 'boolean' ? (obj['more'] as boolean) : undefined;

  let groups: SidebarPageGroup[] | undefined = undefined;
  if (Array.isArray(obj['groups'])) {
    const collected: SidebarPageGroup[] = [];
    const seen = new Set<string>();
    for (const g of obj['groups'] as Object[]) {
      const rec = asObj(g);
      if (!rec || typeof rec['id'] !== 'string') continue;
      const id = rec['id'] as string;
      if (!isValidSidebarGroupId(id) || seen.has(id)) continue;
      const titleRaw = typeof rec['title'] === 'string' ? (rec['title'] as string).trim() : '';
      const titleRunes = Array.from(titleRaw).length;
      if (titleRunes > SIDEBAR_GROUP_TITLE_MAX || (id.startsWith('u:') && titleRunes === 0)) continue;
      seen.add(id);
      const group: SidebarPageGroup = titleRaw ? { id, title: titleRaw } : { id };
      const otherFields = copyOtherFields(rec, ['id', 'title']);
      collected.push(otherFields ? { ...group, otherFields } : group);
      if (collected.length >= SIDEBAR_GROUPS_MAX) break;
    }
    if (collected.length > 0) groups = collected;
  }

  let removed: string[] | undefined = undefined;
  if (Array.isArray(obj['removed'])) {
    const outRemoved: string[] = [];
    for (const item of obj['removed'] as Object[]) {
      if (typeof item === 'string' && item.length > 0 && !item.startsWith('u:') && isValidSidebarGroupId(item) && !outRemoved.includes(item)) {
        outRemoved.push(item);
        if (outRemoved.length >= SIDEBAR_GROUPS_MAX) break;
      }
    }
    if (outRemoved.length > 0) removed = outRemoved;
  }

  return {
    order,
    shown,
    hidden,
    more,
    groups,
    assign: cleanPageAssignments(obj['assign']),
    removed,
    otherFields: copyOtherFields(obj, ['order', 'shown', 'hidden', 'more', 'groups', 'assign', 'removed'])
  };
}

export function validateSidebarPages(pages: SidebarPagesConfig): string {
  const lists: string[][] = [pages.order, pages.shown, pages.hidden];
  for (const list of lists) {
    if (list.length > SIDEBAR_PAGES_MAX) return 'navigation_too_many_pages';
    for (const k of list) {
      if (!k || !isValidNavigationPageKey(k)) return 'navigation_invalid_page_key';
    }
  }
  if (pages.groups && pages.groups.length > SIDEBAR_GROUPS_MAX) return 'navigation_too_many_groups';
  if (pages.removed && pages.removed.length > SIDEBAR_GROUPS_MAX) return 'navigation_too_many_groups';
  if (pages.groups) {
    const seen = new Set<string>();
    for (const g of pages.groups) {
      const len = Array.from((g.title || '').trim()).length;
      if (!isValidSidebarGroupId(g.id) || seen.has(g.id) || len > SIDEBAR_GROUP_TITLE_MAX || (g.id.startsWith('u:') && len === 0)) {
        return 'navigation_invalid_group';
      }
      seen.add(g.id);
    }
  }
  if (pages.removed) {
    for (const id of pages.removed) {
      if (!id || id.startsWith('u:') || !isValidSidebarGroupId(id)) return 'navigation_invalid_group';
    }
  }
  if (pages.assign) {
    const keys = Object.keys(pages.assign);
    if (keys.length > SIDEBAR_PAGES_MAX) return 'navigation_too_many_pages';
    for (const k of keys) {
      if (!k || !isValidNavigationPageKey(k) || !isValidSidebarGroupId(pages.assign[k])) {
        return 'navigation_invalid_page_key';
      }
    }
  }
  return '';
}

export function serializeSidebarPagesForWire(pages: SidebarPagesConfig): Record<string, Object> {
  const obj: Record<string, Object> = { ...pages.otherFields };
  obj['order'] = cleanKeyList(pages.order);
  obj['shown'] = cleanKeyList(pages.shown);
  obj['hidden'] = cleanKeyList(pages.hidden);
  if (pages.more !== undefined) obj['more'] = pages.more;
  if (pages.groups && pages.groups.length > 0) {
    obj['groups'] = pages.groups.slice(0, SIDEBAR_GROUPS_MAX).map((g: SidebarPageGroup): Record<string, Object> => {
      const entry: Record<string, Object> = { ...g.otherFields, id: g.id };
      if (g.title && g.title.trim()) entry['title'] = g.title.trim();
      return entry;
    });
  }
  const assign = cleanPageAssignments(pages.assign);
  if (assign) obj['assign'] = assign;
  if (pages.removed && pages.removed.length > 0) {
    obj['removed'] = pages.removed.slice(0, SIDEBAR_GROUPS_MAX);
  }
  return obj;
}

export interface NavigationPatchOptions {
  readonly start?: string;
  readonly pages?: SidebarPagesConfig;
  readonly resetPages?: boolean;
  readonly sidebar_omitted?: readonly string[];
  readonly sidebar_enabled?: readonly string[];
}

function navigationPassthrough(record: Record<string, Object>): Record<string, Object> {
  const fields: Record<string, Object> = copyOtherFields(record, [
    'type', 'manager', 'machine_id', 'main', 'main_machine_id', 'leaders', 'conversations', 'background_supervisor', 'recent_task_chats',
    'pinned_conversations', 'conversation_pins_supported', 'conversation_pins_orthogonal', 'conversation_groups',
    'start', 'pages', 'overview', 'tabs', 'hidden', 'hidden_pages', 'sidebar_omitted', 'sidebar_enabled'
  ]) || {};
  if (Array.isArray(record['sidebar_omitted'])) fields['sidebar_omitted'] = readSidebarOmitted(record['sidebar_omitted']);
  if (Array.isArray(record['sidebar_enabled'])) fields['sidebar_enabled'] = readSidebarEnabled(record['sidebar_enabled']);
  return fields;
}

export function buildNavigationPutPayload(
  options: NavigationPatchOptions,
  current: Record<string, Object> = {},
  separateVisibility: boolean = false
): Record<string, Object> {
  const payload: Record<string, Object> = {};
  if (options.start !== undefined) {
    if (!isValidNavigationPageKey(options.start)) {
      throw new Error('navigation_invalid_page_key');
    }
    payload['start'] = sharedSidebarPageKey(options.start);
  }
  if (options.pages !== undefined) {
    const err = validateSidebarPages(options.pages);
    if (err) throw new Error(err);
    payload['pages'] = serializeSidebarPagesForWire(options.pages);
  }
  if (options.sidebar_omitted !== undefined) {
    if (options.sidebar_omitted.length > SIDEBAR_PAGES_MAX) throw new Error('navigation_too_many_pages');
    for (const key of options.sidebar_omitted) {
      if (!key || !isValidNavigationPageKey(key)) throw new Error('navigation_invalid_page_key');
    }
    payload['sidebar_omitted'] = readSidebarOmitted(options.sidebar_omitted as Object);
  }
  if (options.sidebar_enabled !== undefined) {
    if (options.sidebar_enabled.length > SIDEBAR_PAGES_MAX) throw new Error('navigation_too_many_pages');
    for (const key of options.sidebar_enabled) {
      if (!key || !isValidNavigationPageKey(key)) throw new Error('navigation_invalid_page_key');
    }
    payload['sidebar_enabled'] = readSidebarEnabled(options.sidebar_enabled as Object);
  }
  if (Object.keys(payload).length === 0) {
    throw new Error('navigation_empty_patch');
  }
  const fields = navigationPassthrough(current);
  if (separateVisibility) {
    delete fields['sidebar_omitted'];
    delete fields['sidebar_enabled'];
  }
  return { ...fields, ...payload };
}

/**
 * Merge partial Hub `/api/v1/navigation` GET / WS `navigation` frames into `existing`
 * (`sidebarConfig`), preserving assistant config (`main`, `leaders`, etc.) and any
 * unmodified navigation fields (`overview`, `start`, `pages`, legacy `hidden`/`hidden_pages`).
 */
export function mergeNavigationRecord(
  existing: Record<string, Object>,
  incoming: Record<string, Object>,
  preserveLocalEdits: boolean = false,
  preserveLocalVisibility: boolean = false
): Record<string, Object> {
  const passthrough = navigationPassthrough(incoming);
  if (preserveLocalVisibility) {
    delete passthrough['sidebar_omitted'];
    delete passthrough['sidebar_enabled'];
  }
  const out: Record<string, Object> = { ...existing, ...passthrough };
  if (preserveLocalEdits) return out;
  if (Object.keys(incoming).includes('start') && typeof incoming['start'] === 'string') {
    const startVal = incoming['start'] as string;
    if (isValidNavigationPageKey(startVal)) {
      out['start'] = sharedSidebarPageKey(startVal);
    }
  }
  if (Object.keys(incoming).includes('pages')) {
    const pages = readSidebarPages(incoming['pages']);
    if (pages) {
      out['pages'] = serializeSidebarPagesForWire(pages);
      // Canonical `pages.hidden` replaces stale top-level hidden overrides from legacy pushes.
      delete out['hidden'];
      delete out['hidden_pages'];
    } else if (Array.isArray(incoming['pages'])) {
      out['pages'] = incoming['pages'];
    }
  }
  if (Object.keys(incoming).includes('overview') && Array.isArray(incoming['overview'])) {
    out['overview'] = incoming['overview'];
  }
  if (Array.isArray(incoming['tabs'])) out['tabs'] = incoming['tabs'];
  if (Object.keys(incoming).includes('hidden')) {
    out['hidden'] = incoming['hidden'];
  }
  if (Object.keys(incoming).includes('hidden_pages')) {
    out['hidden_pages'] = incoming['hidden_pages'];
  }
  return out;
}

/**
 * Matches `web/src/lib/sidebar-pages.ts:ordered`: preserves user ordering for known keys and inserts
 * newly discovered keys immediately before the key that followed them by default.
 */
export function orderNavigationKeys(defaultKeys: readonly string[], order: readonly string[]): string[] {
  const present = new Set<string>(defaultKeys);
  const out: string[] = [];
  const seen = new Set<string>();
  for (const k of order) {
    if (present.has(k) && !seen.has(k)) {
      seen.add(k);
      out.push(k);
    }
  }
  for (let i = 0; i < defaultKeys.length; i++) {
    const key = defaultKeys[i];
    if (seen.has(key)) continue;
    let insertAt = out.length;
    for (let j = i + 1; j < defaultKeys.length; j++) {
      const nextIdx = out.indexOf(defaultKeys[j]);
      if (nextIdx >= 0) {
        insertAt = nextIdx;
        break;
      }
    }
    out.splice(insertAt, 0, key);
    seen.add(key);
  }
  return out;
}

/**
 * Reorder `reorderedSubset` keys while preserving every unmapped/web-only key (such as `p:<ext>/<page>`)
 * from `existingOrder` in its relative slot.
 */
export function preserveReorderedNavigationKeys(
  existingOrder: readonly string[],
  reorderedSubset: readonly string[]
): string[] {
  const available = Array.from(new Set(reorderedSubset)).slice(0, SIDEBAR_PAGES_MAX);
  const subset = new Set(available);
  const order: string[] = [];
  let next = 0;
  // Reserve room for all available pages when a full saved list also contains disabled pages.
  let unavailableSlots = SIDEBAR_PAGES_MAX - available.length;
  for (const key of new Set(existingOrder)) {
    if (subset.has(key)) order.push(available[next++]);
    else if (unavailableSlots > 0) {
      order.push(key);
      unavailableSlots--;
    }
  }
  return order.concat(available.slice(next));
}

export interface ArrangedHarmonyPages {
  readonly shownSpaces: string[];
  readonly hiddenSpaces: string[];
  readonly orderedCanonicalKeys: string[];
}

function resolveAvailableHarmonySpace(canonKey: string, availableSpaces: readonly string[]): string {
  if (availableSpaces.includes(canonKey)) return canonKey;
  const mapped = harmonySpaceForPageKey(canonKey);
  if (availableSpaces.includes(mapped)) return mapped;
  if (canonKey === 'home') {
    for (const alt of ['overview', 'home']) {
      if (availableSpaces.includes(alt)) return alt;
    }
  }
  if (canonKey === 'machines') {
    for (const legacy of ['resources', 'devices', 'machines', 'token_usage']) {
      if (availableSpaces.includes(legacy)) return legacy;
    }
  }
  return '';
}

export function isCanonicalPageHidden(
  pageKey: string,
  pages: SidebarPagesConfig | undefined,
  hiddenHubPages: ReadonlySet<string>,
  isDemo: boolean = false
): boolean {
  if (isDemo) return false;
  const canonKey = canonicalSidebarPageKey(pageKey);
  if (!canonKey || canonKey === 'settings') return false;
  const shownExplicit = new Set<string>((pages?.shown || []).map((k: string) => canonicalSidebarPageKey(k)));
  const hiddenExplicit = new Set<string>((pages?.hidden || []).map((k: string) => canonicalSidebarPageKey(k)));
  if (hiddenExplicit.has(canonKey)) return true;
  if (shownExplicit.has(canonKey)) return false;
  for (const alias of sidebarPageAliases(canonKey)) {
    if (hiddenHubPages.has(alias)) return true;
  }
  return false;
}

/**
 * Apply synced `SidebarPagesConfig`, `sidebar_omitted`, and `sidebar_enabled` to Harmony's
 * available space list under `navigation_sidebar_visibility_v2`:
 * - All sidebar pages (built-in including `settings`, and extension `p:` pages) are visible only
 *   when explicitly listed in `sidebarEnabled` and not listed in `sidebarOmitted` (never inferred
 *   from legacy `pages.shown`).
 * - On pre-v2 hubs (`v2OptIn = false`), built-in and extension pages stay visible unless omitted.
 */
export const HEALTH_EXTENSION_PAGE_KEY = 'p:health/home';

function projectHealthVisibilitySet(availableKeys: readonly string[], keys: Set<string>): Set<string> {
  const hasNativeHealth = availableKeys.includes('health');
  const hasExtensionHealth = availableKeys.includes(HEALTH_EXTENSION_PAGE_KEY);
  if (hasNativeHealth && !hasExtensionHealth && keys.has(HEALTH_EXTENSION_PAGE_KEY)) {
    const next = new Set<string>(keys);
    next.add('health');
    return next;
  }
  if (hasExtensionHealth && !hasNativeHealth && keys.has('health')) {
    const next = new Set<string>(keys);
    next.add(HEALTH_EXTENSION_PAGE_KEY);
    return next;
  }
  return keys;
}

export function arrangeHarmonyNavigationPages(
  availableSpaces: readonly string[],
  pages: SidebarPagesConfig | undefined,
  hiddenHubPages: ReadonlySet<string>,
  sidebarOmitted: readonly string[] = [],
  sidebarEnabled: readonly string[] = [],
  v2OptIn: boolean = true
): ArrangedHarmonyPages {
  const defaultCanon: string[] = [];
  const seenDefault = new Set<string>();
  for (const space of availableSpaces) {
    const canon = canonicalSidebarPageKey(space);
    if (canon && !seenDefault.has(canon)) {
      seenDefault.add(canon);
      defaultCanon.push(canon);
    }
  }
  const canonicalOrder = (pages?.order || []).map((k: string) => canonicalSidebarPageKey(k));
  const omitted = projectHealthVisibilitySet(
    defaultCanon,
    new Set<string>(readSidebarOmitted(sidebarOmitted as Object).map(canonicalSidebarPageKey))
  );
  const enabled = projectHealthVisibilitySet(
    defaultCanon,
    new Set<string>(
      v2OptIn
        ? readSidebarEnabled(sidebarEnabled as Object).map(canonicalSidebarPageKey)
        : defaultCanon
    )
  );
  const orderedCanon = orderNavigationKeys(defaultCanon, canonicalOrder)
    .filter((key: string) => !omitted.has(key) && enabled.has(key));
  const shownExplicit = new Set<string>((pages?.shown || []).map((k: string) => canonicalSidebarPageKey(k)));
  const hiddenExplicit = new Set<string>((pages?.hidden || []).map((k: string) => canonicalSidebarPageKey(k)));
  const hiddenHubCanon = new Set<string>();
  hiddenHubPages.forEach((h: string) => {
    const c = canonicalSidebarPageKey(h);
    if (c) hiddenHubCanon.add(c);
  });

  const shownSpaces: string[] = [];
  const hiddenSpaces: string[] = [];
  const emittedSpaces = new Set<string>();

  for (const canonKey of orderedCanon) {
    const space = resolveAvailableHarmonySpace(canonKey, availableSpaces);
    if (!space || emittedSpaces.has(space)) continue;
    emittedSpaces.add(space);
    const explicitlyHidden = hiddenExplicit.has(canonKey) || (!shownExplicit.has(canonKey) && hiddenHubCanon.has(canonKey));
    if (explicitlyHidden) {
      hiddenSpaces.push(space);
    } else {
      shownSpaces.push(space);
    }
  }
  return { shownSpaces, hiddenSpaces, orderedCanonicalKeys: orderedCanon };
}

export interface SidebarCatalogPage {
  readonly k: string;
  readonly group?: { readonly id: string; readonly title: string };
}

export interface ArrangedSidebarCatalog {
  readonly shown: string[];
  readonly more: string[];
  readonly visibleKeys: string[];
}

/**
 * Shared cross-client sidebar visibility projection matching `spec/fixtures/navigation/sidebar-default-hidden.json`
 * and `spec/fixtures/ui-placements/behavior.json` (`navigation_sidebar_visibility_v2`).
 */
export function arrangeSidebarCatalog(
  catalog: readonly SidebarCatalogPage[],
  record: {
    readonly pages?: SidebarPagesConfig;
    readonly sidebar_omitted?: readonly string[];
    readonly sidebar_enabled?: readonly string[];
  },
  v2OptIn: boolean = true
): ArrangedSidebarCatalog {
  const pages = record.pages ? readSidebarPages(record.pages as Object) : undefined;
  const defaultKeys: string[] = [];
  const byKey = new Map<string, SidebarCatalogPage>();
  for (const entry of catalog) {
    const key = canonicalSidebarPageKey(entry.k);
    if (!key || byKey.has(key)) continue;
    byKey.set(key, entry);
    defaultKeys.push(key);
  }
  const omitted = projectHealthVisibilitySet(
    defaultKeys,
    new Set<string>(readSidebarOmitted(record.sidebar_omitted as Object).map(canonicalSidebarPageKey))
  );
  const enabled = projectHealthVisibilitySet(
    defaultKeys,
    new Set<string>(
      v2OptIn
        ? readSidebarEnabled(record.sidebar_enabled as Object).map(canonicalSidebarPageKey)
        : defaultKeys
    )
  );
  const orderedKeys = orderNavigationKeys(defaultKeys, normalizeNavigationOrderList(pages?.order || []));
  const shownExplicit = new Set<string>(normalizeNavigationOrderList(pages?.shown || []));
  const hiddenExplicit = new Set<string>(normalizeNavigationOrderList(pages?.hidden || []));
  const removedGroups = new Set<string>(pages?.removed || []);
  const activeGroupIds = new Set<string>(['']);
  for (const g of pages?.groups || []) {
    if (g.id === '' || g.id.startsWith('u:')) activeGroupIds.add(g.id);
  }
  for (const entry of catalog) {
    if (entry.group && !removedGroups.has(entry.group.id)) activeGroupIds.add(entry.group.id);
  }
  const placed = (key: string): boolean => {
    const moved = pages?.assign?.[key];
    return moved !== undefined && activeGroupIds.has(moved);
  };
  let extensionListedCount = orderedKeys.filter((key: string) =>
    isExtensionSidebarPage(key) && !hiddenExplicit.has(key) && (shownExplicit.has(key) || placed(key))
  ).length;
  const listed = new Set<string>();
  for (const key of orderedKeys) {
    if (hiddenExplicit.has(key)) continue;
    const entry = byKey.get(key);
    if (shownExplicit.has(key) || placed(key) || TOP_SIDEBAR_KEYS.has(key)) {
      listed.add(key);
    } else if (isExtensionSidebarPage(key) && entry?.group && activeGroupIds.has(entry.group.id) && extensionListedCount < 3) {
      listed.add(key);
      extensionListedCount++;
    }
  }
  const visibleKeys = orderedKeys.filter((key: string) => !omitted.has(key) && enabled.has(key));
  return {
    shown: visibleKeys.filter((key: string) => listed.has(key)),
    more: visibleKeys.filter((key: string) => !listed.has(key)),
    visibleKeys
  };
}

export const DERIVED_SIDEBAR_TABS: readonly string[] = ['assistant', 'projects', 'sessions'];

export interface SidebarDerivedItem {
  readonly id: string;
  readonly kind?: string;
  readonly derived?: boolean;
  readonly origin?: string;
}

/**
 * Resolves whether 3-tab derived sidebar navigation & inline derived work links are active (`#25967`).
 * Strictly gated behind `LAB_ID_SIDEBAR_DERIVED_NAV` (`false` by default).
 */
export function resolveSidebarDerivedNavActive(labsFlag: boolean | undefined | null): boolean {
  return labsFlag === true;
}

/** Filters sidebar entries so derived-work / origin items appear only when `derivedNavEnabled` is true (`#25967`). */
export function filterSidebarDerivedEntries<T extends SidebarDerivedItem>(
  entries: readonly T[],
  derivedNavEnabled: boolean
): T[] {
  if (derivedNavEnabled === true) {
    return entries.slice();
  }
  return entries.filter((entry: T) => entry.derived !== true && entry.kind !== 'derived');
}

/** Gates derived todo lineage & origin-conversation navigation links behind the Labs switch (`#25967`). */
export function shouldShowDerivedTodoLineage(derivedNavEnabled: boolean, hasOriginOrLineage: boolean): boolean {
  return derivedNavEnabled === true && hasOriginOrLineage === true;
}

/** Filters arbitrary conversation rows through `filterSidebarDerivedEntries` using the Labs toggle (`#25967`). */
export function filterSidebarConversationRows<T>(
  rows: readonly T[],
  labsFlag: boolean | undefined | null,
  readDerived: (row: T) => boolean,
  readKind: (row: T) => string,
  readId?: (row: T) => string
): T[] {
  interface WrappedDerivedEntry extends SidebarDerivedItem {
    readonly row: T;
  }
  const wrapped: WrappedDerivedEntry[] = rows.map((row: T, idx: number): WrappedDerivedEntry => ({
    id: readId ? readId(row) : String(idx),
    derived: readDerived(row),
    kind: readKind(row),
    row
  }));
  const active = resolveSidebarDerivedNavActive(labsFlag);
  return filterSidebarDerivedEntries(wrapped, active).map((entry: WrappedDerivedEntry): T => entry.row);
}
