import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { isHubPageHidden, parseHiddenHubPages } from '../entry/src/main/ets/core/HubModules.ts';
import {
  DEFAULT_HARMONY_SIDEBAR_KEYS,
  SIDEBAR_VISIBILITY_V2_FEATURE,
  arrangeHarmonyNavigationPages,
  arrangeSidebarCatalog,
  buildNavigationPutPayload,
  harmonySpaceForPageKey,
  isCanonicalPageHidden,
  isSidebarPageVisible,
  mergeNavigationRecord,
  moveSidebarPage,
  readSidebarEnabled,
  readSidebarOmitted,
  removeHiddenSidebarPage,
  sidebarCatalogKeys,
  sidebarLayoutRows,
  readSidebarPages
} from '../entry/src/main/ets/core/SidebarNavigation.ts';

const fixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/navigation/sidebar-page-aliases.json', import.meta.url), 'utf8'));
const defaultHiddenFixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/navigation/sidebar-default-hidden.json', import.meta.url), 'utf8'));
const behaviorFixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/ui-placements/behavior.json', import.meta.url), 'utf8'));
const spaces = ['overview', 'knowledge', 'schedules', 'settings'];
const allSpaceKeys = ['home', 'kb', 'routines', 'settings'];

test('the sidebar editor lists opted-in entries, exposes hidden entries including settings, and moves around hidden and foreign slots', () => {
  const pages = { order: ['home', 'p:notes/list', 'agents', 'projects'], shown: ['agents'], hidden: ['health'] };
  const enabled = ['home', 'projects', 'agents', 'kb', 'health'];
  const rows = sidebarLayoutRows(pages, ['agents', 'settings', 'knowledge', 'p:notes/edit', 'future-page'], enabled);
  assert.deepEqual(rows.pages, ['home', 'projects']);
  assert.ok(rows.omitted.includes('settings'));
  assert.ok(rows.omitted.includes('agents'));
  assert.ok(rows.omitted.includes('kb'));
  assert.ok(rows.omitted.includes('health'));
  assert.ok(rows.omitted.includes('p:notes/edit'));
  assert.ok(rows.omitted.includes('future-page'));
  assert.equal(moveSidebarPage(pages, rows, 'home', -1), undefined);
  assert.equal(moveSidebarPage(pages, rows, 'agents', 1), undefined);
  const moved = moveSidebarPage(pages, rows, 'home', 1);
  assert.deepEqual(moved.order.slice(0, 4), ['projects', 'p:notes/list', 'agents', 'home']);
  assert.deepEqual(moved.hidden, ['health']);
  assert.deepEqual(moved.shown, ['agents']);
  assert.deepEqual(moveSidebarPage(moved, sidebarLayoutRows(moved, ['agents', 'settings', 'knowledge', 'p:notes/edit', 'future-page'], enabled), 'home', -1).order.slice(0, 4), pages.order);

  // Fresh account (no sidebar_enabled): all built-in sidebar entries default to hidden (including settings).
  const freshRows = sidebarLayoutRows({ order: [], shown: [], hidden: [] }, [], []);
  assert.deepEqual(freshRows.pages, []);
  assert.deepEqual(freshRows.omitted, [...DEFAULT_HARMONY_SIDEBAR_KEYS]);

  // Legacy hub (v2OptIn = false): built-in pages stay shown unless omitted or hidden, and review-center catalog includes review-center.
  const legacyRows = sidebarLayoutRows({ order: [], shown: [], hidden: ['health'] }, ['inbox'], [], false);
  assert.ok(legacyRows.pages.includes('home'));
  assert.ok(!legacyRows.pages.includes('inbox'));
  assert.ok(!legacyRows.pages.includes('health'));
  assert.deepEqual(legacyRows.omitted, ['inbox']);
  assert.ok(sidebarCatalogKeys(true).includes('review-center'));
  assert.ok(!sidebarCatalogKeys(false).includes('review-center'));
  assert.deepEqual(removeHiddenSidebarPage({ order: [], shown: [], hidden: ['knowledge', 'health'] }, 'kb')?.hidden, ['health']);
  assert.equal(removeHiddenSidebarPage({ order: [], shown: [], hidden: ['health'] }, 'inbox'), undefined);
});

test('Web hides Knowledge and Schedules in the Harmony drawer using shared page IDs when opted in', () => {
  const pages = { order: [], shown: [], hidden: ['kb', 'routines'] };
  assert.deepEqual(arrangeHarmonyNavigationPages(spaces, pages, new Set(), [], allSpaceKeys).shownSpaces, ['overview', 'settings']);
  assert.deepEqual(arrangeHarmonyNavigationPages(spaces, pages, new Set(), [], allSpaceKeys).hiddenSpaces, ['knowledge', 'schedules']);
  // Without sidebar_enabled, all built-in pages (including settings) stay hidden even on upgraded accounts.
  assert.deepEqual(arrangeHarmonyNavigationPages(spaces, pages, new Set()).shownSpaces, []);
  assert.equal(isCanonicalPageHidden('knowledge', pages, new Set()), true);
  assert.equal(isCanonicalPageHidden('schedules', undefined, new Set(['routines'])), true);
});

test('Web and legacy Harmony records project the same way and save shared IDs with untouched fields', () => {
  for (const record of [fixture.web, { ...fixture.web, ...fixture.harmonyAliases }]) {
    const merged = mergeNavigationRecord({ main: 'example-chat' }, { start: 'knowledge', pages: record });
    const pages = readSidebarPages(merged.pages);

    assert.equal(harmonySpaceForPageKey(merged.start), 'knowledge');
    assert.equal(harmonySpaceForPageKey('routines'), 'schedules');
    assert.deepEqual(arrangeHarmonyNavigationPages(spaces, pages, new Set(), [], allSpaceKeys), {
      shownSpaces: ['schedules', 'overview', 'settings'],
      hiddenSpaces: ['knowledge'],
      orderedCanonicalKeys: ['routines', 'kb', 'home', 'settings']
    });
    assert.deepEqual(buildNavigationPutPayload({ start: 'knowledge', pages }), {
      start: 'kb', pages: fixture.web
    });
    assert.equal(merged.main, 'example-chat');
  }
});

test('Saving mixed aliases deduplicates pages and keeps the assignment under the shared page ID', () => {
  const web = fixture.web;
  const merged = mergeNavigationRecord({}, {
    pages: { ...web, order: [...web.order, 'schedules', 'knowledge'], assign: { ...web.assign, knowledge: '' } }
  });
  assert.deepEqual(buildNavigationPutPayload({ pages: readSidebarPages(merged.pages) }).pages, web);
});

test('Omission removes main, grouped, More and settings entries without changing their saved placements', () => {
  const pages = readSidebarPages(fixture.web);
  const available = ['p:notes/index', ...spaces];
  const allKeysWithExt = ['p:notes/index', ...allSpaceKeys];
  const project = (omitted, enabled = allKeysWithExt, v2OptIn = true) =>
    arrangeHarmonyNavigationPages(available, pages, new Set(), omitted, enabled, v2OptIn);
  const original = project([]);
  assert.deepEqual(project(['schedules', 'p:notes/index', 'kb', 'settings']), {
    shownSpaces: ['overview'], hiddenSpaces: [], orderedCanonicalKeys: ['home']
  });
  // Under v2, empty sidebar_enabled hides all built-in and extension pages.
  assert.deepEqual(project([], []), {
    shownSpaces: [], hiddenSpaces: [], orderedCanonicalKeys: []
  });
  // Explicit opt-in enables extension pages, and sidebar_omitted still wins over sidebar_enabled.
  assert.deepEqual(project([], ['p:notes/index']), {
    shownSpaces: ['p:notes/index'], hiddenSpaces: [], orderedCanonicalKeys: ['p:notes/index']
  });
  assert.deepEqual(project(['p:notes/index'], ['p:notes/index']), {
    shownSpaces: [], hiddenSpaces: [], orderedCanonicalKeys: []
  });
  // On pre-v2 hubs (v2OptIn = false), built-in and extension pages stay visible unless omitted.
  assert.deepEqual(project(['schedules'], [], false), {
    shownSpaces: ['p:notes/index', 'overview', 'settings'],
    hiddenSpaces: ['knowledge'],
    orderedCanonicalKeys: ['p:notes/index', 'kb', 'home', 'settings']
  });
  assert.deepEqual(project([]), original);
  assert.deepEqual(buildNavigationPutPayload({ pages }).pages, fixture.web);
});

test('Navigation writes retain sidebar_omitted, sidebar_enabled, and unknown fields, not unrelated preferences or assistant data', () => {
  const future = { version: 2, hints: ['a', 'b'] };
  const merged = mergeNavigationRecord({ main: 'chat', leaders: ['chat'] }, {
    start: 'knowledge', pages: fixture.web, overview: [], tabs: ['inbox'], future,
    sidebar_omitted: ['knowledge', 'kb', 'schedules', 'settings', 'p:notes/index', 'future-page'],
    sidebar_enabled: ['knowledge', 'token_usage', 'schedules', 'settings']
  });
  const expectedOmitted = ['kb', 'routines', 'settings', 'p:notes/index', 'future-page'];
  const expectedEnabled = ['kb', 'machines', 'routines', 'settings'];
  assert.deepEqual(merged.sidebar_omitted, expectedOmitted);
  assert.deepEqual(merged.sidebar_enabled, expectedEnabled);
  const partial = mergeNavigationRecord(merged, { type: 'navigation', start: 'inbox', conversations: [{ id: 'chat' }] });
  assert.equal(Object.hasOwn(partial, 'conversations'), false);
  assert.deepEqual(buildNavigationPutPayload({ pages: readSidebarPages(partial.pages) }, partial), {
    pages: fixture.web, sidebar_omitted: expectedOmitted, sidebar_enabled: expectedEnabled, future
  });
  // On v1/v2 hubs (`separateVisibility = true`), a `pages`-only PUT omits visibility masks so server preserves them.
  assert.deepEqual(buildNavigationPutPayload({ pages: readSidebarPages(partial.pages) }, partial, true), {
    pages: fixture.web, future
  });
  assert.deepEqual(mergeNavigationRecord(partial, { sidebar_omitted: null, sidebar_enabled: null }).sidebar_omitted, expectedOmitted);
  assert.deepEqual(mergeNavigationRecord(partial, { sidebar_omitted: null, sidebar_enabled: null }).sidebar_enabled, expectedEnabled);
  const cleared = mergeNavigationRecord(partial, { sidebar_omitted: [], sidebar_enabled: [] });
  assert.deepEqual(buildNavigationPutPayload({ start: '' }, cleared), {
    start: '', sidebar_omitted: [], sidebar_enabled: [], future
  });
  assert.deepEqual(buildNavigationPutPayload({ sidebar_enabled: [], sidebar_omitted: [] }, partial, true), {
    sidebar_enabled: [], sidebar_omitted: [], future
  });
  assert.deepEqual(buildNavigationPutPayload({ start: '' }, {}), { start: '' });
});

test('Replays shared spec/fixtures/navigation/sidebar-default-hidden.json contract', () => {
  assert.equal(defaultHiddenFixture.capability, SIDEBAR_VISIBILITY_V2_FEATURE);
  assert.equal(defaultHiddenFixture.cases.length, 5);
  for (const tc of defaultHiddenFixture.cases) {
    const catalog = tc.input?.catalog ?? tc.catalog;
    const record = tc.input?.record ?? tc.record;
    const arranged = arrangeSidebarCatalog(catalog, record);
    assert.deepEqual(arranged.shown, tc.expected.shown, `${tc.name}: shown`);
    assert.deepEqual(arranged.more, tc.expected.more, `${tc.name}: more`);
    assert.deepEqual(arranged.visibleKeys, tc.expected.visible_keys, `${tc.name}: visible_keys`);
    for (const entry of catalog) {
      assert.equal(
        isSidebarPageVisible(entry.k, record.sidebar_enabled || [], record.sidebar_omitted || []),
        tc.expected.visible_keys.includes(entry.k),
        `${tc.name}: isSidebarPageVisible(${entry.k})`
      );
    }
  }
  // Pre-v2 hubs (v2OptIn = false) keep both built-in and extension pages visible unless omitted.
  const preV2Catalog = [
    { k: 'home' },
    { k: 'settings' },
    { k: 'p:markets/watchlist' },
    { k: 'p:weekly-review/reviews' }
  ];
  const preV2Arranged = arrangeSidebarCatalog(preV2Catalog, { sidebar_omitted: ['p:weekly-review/reviews'] }, false);
  assert.deepEqual(preV2Arranged.visibleKeys, ['home', 'settings', 'p:markets/watchlist']);
  assert.equal(isSidebarPageVisible('home', [], ['p:weekly-review/reviews'], false), true);
  assert.equal(isSidebarPageVisible('p:markets/watchlist', [], ['p:weekly-review/reviews'], false), true);
  assert.equal(isSidebarPageVisible('p:weekly-review/reviews', [], ['p:weekly-review/reviews'], false), false);
});

test('Replays shared spec/fixtures/ui-placements/behavior.json sidebar contract including omittable settings', () => {
  const { initial, legacy, expected, settings_omittable: settingsOmittable, shown, more } = behaviorFixture.sidebar;
  assert.equal(settingsOmittable, true);
  // Merging a legacy pages-only write never drops sidebar_omitted or sidebar_enabled.
  const merged = mergeNavigationRecord(initial, legacy);
  assert.deepEqual(merged.sidebar_omitted, expected.sidebar_omitted);
  assert.deepEqual(merged.sidebar_enabled, expected.sidebar_enabled);
  const catalog = expected.pages.order.map(k => ({ k }));
  const arranged = arrangeSidebarCatalog(catalog, expected);
  assert.deepEqual(arranged.shown, shown);
  assert.deepEqual(arranged.more, more);

  // Settings can be omitted and disabled without any hardcoded lock.
  const omittedWithSettings = readSidebarOmitted([...expected.sidebar_omitted, 'settings']);
  assert.equal(omittedWithSettings.includes('settings'), true);
  assert.equal(readSidebarEnabled(expected.sidebar_enabled).includes('settings'), true);
  const withoutSettings = arrangeSidebarCatalog(catalog, {
    ...expected,
    sidebar_omitted: omittedWithSettings
  });
  assert.equal(withoutSettings.more.includes('settings'), false);
  assert.equal(withoutSettings.visibleKeys.includes('settings'), false);
});

test('Sidebar omission never enters legacy access checks, including startup and extension links', () => {
  const record = { pages: { hidden: ['health'] }, sidebar_omitted: ['inbox', 'todos', 'kb', 'p:notes/index'] };
  const config = JSON.stringify(record);
  const hidden = parseHiddenHubPages(config);
  assert.deepEqual([...hidden], ['health']);
  for (const key of ['inbox', 'todo', 'knowledge', 'p:notes/index']) {
    assert.equal(isHubPageHidden(key, config), false);
    assert.equal(isCanonicalPageHidden(key, readSidebarPages(record.pages), hidden), false);
  }
  assert.equal(isHubPageHidden('health', config), true);
});

test('Navigation writes exclude pinned_conversations and conversation_pins_supported, and /navigation merges never clear pins', () => {
  const pins = [{ conversation_id: 'chat-pin', machine_id: 'studio' }];
  const existing = {
    main: 'chat-main',
    leaders: ['dir-1'],
    pinned_conversations: pins,
    conversation_pins_supported: true,
    conversation_pins_orthogonal: true,
    start: 'home',
    pages: fixture.web
  };
  const putPayload = buildNavigationPutPayload({ start: 'inbox', pages: readSidebarPages(fixture.web) }, existing);
  assert.equal(Object.hasOwn(putPayload, 'pinned_conversations'), false);
  assert.equal(Object.hasOwn(putPayload, 'conversation_pins_supported'), false);
  assert.equal(Object.hasOwn(putPayload, 'conversation_pins_orthogonal'), false);
  assert.equal(Object.hasOwn(putPayload, 'leaders'), false);

  const merged = mergeNavigationRecord(existing, {
    type: 'navigation',
    start: 'todos',
    pages: fixture.web,
    pinned_conversations: [],
    conversation_pins_supported: false,
    conversation_pins_orthogonal: false
  });
  assert.deepEqual(merged.pinned_conversations, pins);
  assert.equal(merged.conversation_pins_supported, true);
  assert.equal(merged.conversation_pins_orthogonal, true);
  assert.deepEqual(merged.leaders, ['dir-1']);
  assert.equal(merged.start, 'todos');
});

test('Harmony projects p:health/home sidebar_enabled and sidebar_omitted onto native health', () => {
  const spaces = ['overview', 'inbox', 'health', 'settings'];
  const enabledViaExt = arrangeHarmonyNavigationPages(spaces, undefined, new Set(), [], ['p:health/home'], true);
  assert.deepEqual(enabledViaExt.shownSpaces, ['health']);
  const omittedViaExt = arrangeHarmonyNavigationPages(spaces, undefined, new Set(), ['p:health/home'], ['p:health/home'], true);
  assert.deepEqual(omittedViaExt.shownSpaces, []);

  const rowsEnabled = sidebarLayoutRows({ order: [], shown: [], hidden: [] }, [], ['p:health/home'], true, ['home', 'inbox', 'health', 'settings']);
  assert.deepEqual(rowsEnabled.pages, ['health']);
  assert.equal(rowsEnabled.omitted.includes('health'), false);

  const rowsOmitted = sidebarLayoutRows({ order: [], shown: [], hidden: [] }, ['p:health/home'], ['p:health/home'], true, ['home', 'inbox', 'health', 'settings']);
  assert.deepEqual(rowsOmitted.pages, []);
  assert.equal(rowsOmitted.omitted.includes('health'), true);
  assert.equal(rowsOmitted.omitted.includes('p:health/home'), false);
});
