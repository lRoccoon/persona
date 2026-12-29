import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/core/') && specifier.startsWith('./') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const { resolveCompactPeerSegmentPadding } = await import('../entry/src/main/ets/core/FoldChromeLayout.ts');
const { compareIsoNano } = await import('../entry/src/main/ets/core/BackgroundActivity.ts');

const ETS_ROOT = new URL('../entry/src/main/ets/', import.meta.url);
const RES_ROOT = new URL('../entry/src/main/resources/', import.meta.url);

function readEts(rel) {
  return readFileSync(new URL(rel, ETS_ROOT), 'utf8');
}

function readJson(rel) {
  return JSON.parse(readFileSync(new URL(rel, RES_ROOT), 'utf8'));
}

const INTERFACE_FONT_MAX_SCALE = 23 / 17;

function phoneFormSize(regular, largest, scale) {
  const progress = Math.max(0, Math.min(1, (scale - 1) / (INTERFACE_FONT_MAX_SCALE - 1)));
  return regular + (largest - regular) * progress;
}

function extractMethods(src, methodNames, bindings = {}) {
  const bodies = [];
  for (const name of methodNames) {
    const start = src.search(new RegExp(`(?:private\\s+)?${name}\\s*\\(`));
    assert.ok(start >= 0, `method ${name} not found`);
    let brace = src.indexOf('{', start);
    let depth = 0;
    let end = -1;
    for (let i = brace; i < src.length; i++) {
      if (src[i] === '{') depth++;
      else if (src[i] === '}') {
        depth--;
        if (depth === 0) {
          end = i + 1;
          break;
        }
      }
    }
    assert.ok(end > brace, `unbalanced braces in ${name}`);
    bodies.push(src.slice(start, end));
  }
  const cls = stripTypeScriptTypes(`class Extracted {\n${bodies.join('\n')}\n}`);
  return new Function(...Object.keys(bindings), `return ${cls}`)(...Object.values(bindings));
}

test('P1-1: Inbox splits filter choiceBar onto full-width row on compact phones, guards empty toolbar, refines folder bar & bottom scrim', () => {
  const src = readEts('components/InboxWorkspacePage.ets');
  assert.match(src, /private splitFilterToolbar\(\): boolean \{\s*return this\.phoneList \|\| this\.listCompact\(\);/);
  assert.match(src, /private hasInboxToolbarChrome\(\): boolean \{\s*return !this\.splitFilterToolbar\(\) \|\| this\.inboxListControlShown\('core\/inbox\.filters'\) \|\| this\.hasInboxToolbarActions\(\);/);
  assert.match(src, /wrap:\s*this\.splitFilterToolbar\(\)\s*\?\s*FlexWrap\.Wrap\s*:\s*FlexWrap\.NoWrap[\s\S]*?if \(this\.splitFilterToolbar\(\)\) \{[\s\S]*?this\.choiceBar\(\)[\s\S]*?\.id\('inbox\.toolbar\.select'\)/);
  assert.equal((src.match(/\.id\('inbox\.toolbar\.select'\)/g) || []).length, 1, 'unique inbox.toolbar.select id');

  const folderStart = src.indexOf('@Builder folderTreeBar()');
  const folderEnd = src.indexOf('@Builder moveFolderSheetBuilder()');
  assert.ok(folderStart > 0 && folderEnd > folderStart);
  const folderBlock = src.slice(folderStart, folderEnd);
  assert.match(folderBlock, /EdgeFadeScroller\(\{\s*fadeColor:\s*Colors\.grouped,\s*fadeEdgeVp:\s*24,\s*identity:\s*'inbox\.folder\.tree_bar'\s*\}\)/);
  assert.match(folderBlock, /folderChipPaddingH\(\)/);
  assert.match(folderBlock, /right:\s*this\.inboxSidePadding\(\)\s*\+\s*16/);

  const scrimStart = src.indexOf('@Builder inboxBottomScrim()');
  const scrimBlock = src.slice(scrimStart, scrimStart + 300);
  assert.match(scrimBlock, /scrimHeight:\s*24/);
  assert.match(scrimBlock, /solidFraction:\s*0\.2\b/);
  assert.doesNotMatch(src, /\.overlay\(/);
});

test('P1-2: ShellPhoneNavigation budgets exact ConversationHeaderShortcuts dimensions with zero overlap across 346/360vp x 1.0/1.3/1.45x x pinned 0..2 x topics', () => {
  const phoneSrc = readEts('models/ShellPhoneNavigation.ets');
  assert.doesNotMatch(phoneSrc, /\+\s*paletteReserve\s*\+\s*topicsReserve\s*\+\s*8\s*-\s*\(paletteReserve\s*\+\s*topicsReserve\)/);
  const Tokens = { controlBar: 44, spaceS: 8, touch: 48 };
  const Nav = extractMethods(
    phoneSrc,
    ['peerActionSize', 'compactChromeGap', 'compactBarHorizontalPadding', 'peerTrailingChromeWidth', 'peerSegmentFitsCentered', 'peerSegmentWidth'],
    { PhoneStyle: { formSize: phoneFormSize }, Tokens }
  );

  for (const phoneWidth of [346, 360]) {
    for (const fontScale of [1.0, 1.3, 1.45]) {
      for (const pinnedCount of [0, 1, 2]) {
        for (const topics of [false, true]) {
          const nav = Object.assign(new Nav(), {
            phoneWidth,
            compactPeerIndex: () => 0,
            hasCompactTopicsBadge: () => topics,
            host: {
              environment: { isCompactSlab: true, fontScale },
              phonePeer: () => true,
              phoneTop: () => 'conversation',
              pinnedCount: () => pinnedCount
            }
          });
          const action = nav.peerActionSize();
          const gap = nav.compactChromeGap();
          const shortcutSize = Math.max(action, Tokens.touch);
          const shortcutGap = Math.max(gap, Tokens.spaceS);
          const topicsDiam = 38;
          const inner = phoneWidth - nav.compactBarHorizontalPadding() * 2;
          const fitsCentered = nav.peerSegmentFitsCentered();
          const pad = resolveCompactPeerSegmentPadding(fitsCentered, action, gap, nav.peerTrailingChromeWidth());
          const segW = nav.peerSegmentWidth();
          const pillW = segW * 2 + 8;

          // Compute exact rendered trailing controls width:
          // slot 1 is compactPersonaMainMore() (peerActionSize + gap), extra slots are ConversationHeaderShortcuts (48vp / 8vp).
          const extraShortcuts = Math.max(0, pinnedCount - 1);
          let shortcutsWidth = 0;
          if (extraShortcuts > 0) {
            shortcutsWidth = extraShortcuts * shortcutSize + (extraShortcuts - 1) * shortcutGap;
            if (topics) shortcutsWidth += topicsDiam + shortcutGap;
          } else if (topics) {
            shortcutsWidth = topicsDiam;
          }
          const moreWidth = pinnedCount > 0 ? action + gap : 0;
          const renderedTrailing = (shortcutsWidth > 0 ? shortcutsWidth + gap : 0) + action + moreWidth;
          const trailingLeftEdge = inner - renderedTrailing;

          // Pill placement inside Row().padding(pad).justifyContent(FlexAlign.Center).
          const slotLeft = pad.left;
          const slotWidth = inner - pad.left - pad.right;
          const pillLeftEdge = slotLeft + (slotWidth - pillW) / 2;
          const pillRightEdge = pillLeftEdge + pillW;

          assert.ok(
            pillLeftEdge >= action + gap - 0.01,
            `left overlap at w=${phoneWidth} scale=${fontScale} pinned=${pinnedCount} topics=${topics}: pillLeft=${pillLeftEdge} < ${action + gap}`
          );
          assert.ok(
            pillRightEdge <= trailingLeftEdge - gap + 0.01,
            `right overlap at w=${phoneWidth} scale=${fontScale} pinned=${pinnedCount} topics=${topics}: pillRight=${pillRightEdge} > ${trailingLeftEdge - gap}`
          );

          if (phoneWidth === 360 && fontScale === 1.0 && pinnedCount <= 1 && !topics) {
            assert.equal(fitsCentered, true, '360vp 1.0x standard centers cleanly');
            // placeButton uses 4vp horizontal padding on compact slabs (78 - 8 = 70vp inner text room,
            // plenty for "Assistant" ~62.6vp & "Agents" ~44vp at 14.5fp with minFontSize 11.5 fallback)
            // while keeping 0.0px centered cross-tab parity across Assistant <-> Agents on 360vp covers.
            assert.ok(segW >= 78, `360vp 1.0x pinned=${pinnedCount} topics=false segment width ${segW} must fit Assistant/Agents`);
          }
        }
      }
    }
  }

  const indexSrc = readEts('pages/Index.ets');
  const placeStart = indexSrc.indexOf('@Builder placeButton(');
  const placeBlock = indexSrc.slice(placeStart, placeStart + 1800);
  assert.match(placeBlock, /this\.environment\.isCompactSlab \? 4 : 6/);
});

test('P1-3: Mate X7 unfolded sidebar Main conversation reclaims chevron slack and uses exact 44x48 responseRegion', () => {
  const indexSrc = readEts('pages/Index.ets');
  const mainLabel = indexSrc.slice(indexSrc.indexOf('@Builder private wideSidebarMainLabel()'), indexSrc.indexOf('@Builder mainEntry()'));
  assert.match(mainLabel, /\.wordBreak\(WordBreak\.BREAK_ALL\)/);
  assert.match(mainLabel, /\.layoutWeight\(1\)/);
  assert.match(mainLabel, /right:\s*this\.sidebarDirectionTree\.sidebarConversationTreesEnabled\(\)\s*\?\s*4\s*:\s*12/);

  const entrySrc = readEts('components/SidebarDirectionEntry.ets');
  assert.match(entrySrc, /\.padding\(\{\s*right:\s*this\.showsBranch\s*\?\s*2\s*:\s*0\s*\}\)/);

  const branchSrc = readEts('components/DirectionBranch.ets');
  const ctrl = branchSrc.slice(branchSrc.indexOf('export struct DirectionBranchControl'), branchSrc.indexOf('export struct DirectionBranchStatus'));
  assert.match(ctrl, /\.width\(32\)/);
  assert.match(ctrl, /\.responseRegion\(\{\s*x:\s*-6,\s*y:\s*0,\s*width:\s*44,\s*height:\s*Tokens\.controlTouch\s*\}\)/);
});

test('P1-4: ComposerHoldHint uses full-opacity Colors.secondary for WCAG >=4.5:1 Light & Dark OLED contrast', () => {
  const src = readEts('components/ComposerTalkCapsule.ets');
  const hint = src.slice(src.indexOf('export struct ComposerHoldHint'), src.indexOf('export struct ComposerTalkModeButton'));
  assert.match(hint, /\.fontColor\(Colors\.secondary\)/);
  assert.doesNotMatch(hint, /Colors\.tertiary/);
});

test('P1-5: Overview Computers suppresses sparse/single-point/zero cpuTrend dash and Calendar allows 2 lines', () => {
  const src = readEts('components/OverviewPage.ets');
  const Helper = extractMethods(src, ['hasMeaningfulCpuTrend']);
  const check = (cpuTrend) => Object.assign(new Helper(), { overview: { computers: { cpuTrend } } }).hasMeaningfulCpuTrend();

  assert.equal(check([]), false);
  assert.equal(check([null, null, 0.05]), false, 'single trailing sample must not draw stray amber dash');
  assert.equal(check([0.9]), false, '1-sample trend suppressed');
  assert.equal(check([0, 0, 0]), false, 'all-zero trend suppressed');
  assert.equal(check([0.2, null, 0.6]), true, '>=2 meaningful samples renders sparkline');

  const calStart = src.indexOf('@Builder calendarTile()');
  const calBlock = src.slice(calStart, calStart + 1400);
  assert.match(calBlock, /this\.overview\.calendar\.nextEvent\?\.title[\s\S]*?\.maxLines\(2\)/);
});

test('P1-6: HealthRoutePage disabled & history Scroll containers align to Alignment.TopStart', () => {
  const src = readEts('components/health/HealthRoutePage.ets');
  const readOnly = src.slice(src.indexOf('@Builder readOnlyArchiveView()'), src.indexOf('  build() {'));
  assert.match(readOnly, /\.align\(Alignment\.TopStart\)\s*\.scrollable\(ScrollDirection\.Vertical\)/);
  const buildBody = src.slice(src.indexOf('  build() {'));
  assert.match(buildBody, /\.align\(Alignment\.TopStart\)\s*\.scrollable\(ScrollDirection\.Vertical\)/);
});

test('P1-7: ProjectsPage shows inline Retry card without duplicate Refresh banner and separates workspace cleanup', () => {
  const proj = readEts('components/ProjectsPage.ets');
  assert.match(proj, /private showsCatalogUnavailableEmptyCard\(\): boolean/);
  assert.match(proj, /if \(this\.catalog\.partial && !this\.showsCatalogUnavailableEmptyCard\(\)\)/);
  assert.match(proj, /@Builder private catalogUnavailableCard\(retryId: string\)/);
  assert.match(proj, /tr\('project_catalog_unavailable'\)/);
  assert.match(proj, /Button\(tr\('retry'\)/);
  assert.match(proj, /this\.catalogUnavailableCard\('agents\.repositories\.retry'\)/);
  assert.match(proj, /this\.catalogUnavailableCard\('projects\.empty\.retry'\)/);

  const Helper = extractMethods(proj, ['showsCatalogUnavailableEmptyCard']);
  const showsEmptyCard = (state) => Object.assign(new Helper(), state).showsCatalogUnavailableEmptyCard();
  assert.equal(showsEmptyCard({
    page: 'projects', lines: [], showGroupedResults: false, project: () => undefined,
    catalog: { partial: true, loading: false, browser: { query: '', machine: '' } }
  }), true, 'suppresses top banner when empty catalog unavailable card is shown');
  assert.equal(showsEmptyCard({
    page: 'projects', lines: [], showGroupedResults: true, project: () => undefined,
    catalog: { partial: true, loading: false, browser: { query: '', machine: '' } }
  }), false, 'keeps top partial banner visible when compact grouped search hides repositoryList');
  assert.equal(showsEmptyCard({
    page: 'projects', lines: [{ key: 'p1' }], showGroupedResults: false, project: () => undefined,
    catalog: { partial: true, loading: false, browser: { query: '', machine: '' } }
  }), false, 'keeps partial banner when some projects loaded');
  assert.equal(showsEmptyCard({
    page: 'projects', lines: [], showGroupedResults: false, project: () => undefined,
    catalog: { partial: true, loading: false, browser: { query: 'foo', machine: '' } }
  }), false, 'keeps partial banner when query filters out rows');

  const repoRows = readEts('components/AgentRepositoryRows.ets');
  const reclaim = repoRows.slice(repoRows.indexOf('export struct AgentRepositoryReclaimRows'));
  assert.match(reclaim, /if \(this\.reclaimMachines\.length > 0\)[\s\S]*?Divider\(\)/);
});

test('P1-8: MarkdownText code block header stays single-row at 1.0x cover, wraps at >=1.25x compact slab, and uses 100% responseRegion on Copy', () => {
  const src = readEts('components/MarkdownText.ets');
  const Helper = extractMethods(src, ['compactWrappedCodeHeader']);
  const wrapped = (isCompactSlab, fontScale) => Object.assign(new Helper(), { environment: { isCompactSlab, fontScale } }).compactWrappedCodeHeader();
  assert.equal(wrapped(true, 1.0), false, '360vp 1.0x cover stays strictly single-row');
  assert.equal(wrapped(false, 1.45), false, 'regular width stays single-row');
  assert.equal(wrapped(true, 1.3), true, 'compact slab at 1.3x wraps cleanly for long ja_JP labels');
  assert.equal(wrapped(true, 1.45), true, 'compact slab at 1.45x wraps cleanly for long ja_JP labels');

  const cardStart = src.indexOf('@Builder codeBlockCardWithMetrics(');
  const actionsEnd = src.indexOf('private copyInlineCode(', cardStart);
  assert.ok(cardStart > 0 && actionsEnd > cardStart);
  const block = src.slice(cardStart, actionsEnd);
  assert.match(block, /if \(this\.compactWrappedCodeHeader\(\)\) \{[\s\S]*?Flex\(\{\s*wrap:\s*FlexWrap\.Wrap/);
  assert.match(block, /\} else \{[\s\S]*?Row\(\{\s*space:\s*Tokens\.spaceXs\s*\}\)[\s\S]*?\.layoutWeight\(1\)/);
  assert.equal((block.match(/\.id\('markdown\.code\.wrap'\)/g) || []).length, 1);
  assert.equal((block.match(/\.id\('markdown\.code\.copy'\)/g) || []).length, 1);
  const [beforeWrap, afterWrap] = block.split(".id('markdown.code.wrap')");
  assert.match(beforeWrap, /\.responseRegion\(\{\s*x:\s*0,\s*y:\s*-9,\s*width:\s*'100%',\s*height:\s*Tokens\.controlBar\s*\}\)/);
  assert.match(afterWrap, /\.responseRegion\(\{\s*x:\s*0,\s*y:\s*-9,\s*width:\s*'100%',\s*height:\s*Tokens\.controlBar\s*\}\)/);
});

test('P1-9: FoldInspectorPanel centers splitter on hairline seam and uses authoritative unread state matching Fleet Pulse without hiding manual unread', () => {
  const src = readEts('components/FoldInspectorPanel.ets');
  const splitterStart = src.indexOf('@Builder splitterHandle()');
  const splitterEnd = src.indexOf('usageUseBadge(', splitterStart);
  assert.ok(splitterStart > 0 && splitterEnd > splitterStart);
  const splitter = src.slice(splitterStart, splitterEnd);
  assert.match(splitter, /\.backgroundColor\(this\.splitterDragging \? Colors\.selection : Color\.Transparent\)/);
  assert.match(splitter, /\.backgroundColor\(this\.splitterDragging \? Colors\.selection : Colors\.grouped\)/);
  assert.match(splitter, /Divider\(\)\s*\.vertical\(true\)\s*\.width\(this\.splitterDragging \? 2 : Tokens\.divider\)/);

  const Wire = {
    text: (obj, k) => (typeof obj?.[k] === 'string' ? obj[k] : ''),
    bool: (obj, k) => obj?.[k] === true,
    has: (obj, k) => !!obj && Object.prototype.hasOwnProperty.call(obj, k),
    object: (obj, k) => (obj?.[k] && typeof obj[k] === 'object' && !Array.isArray(obj[k]) ? obj[k] : {})
  };
  const StateHelper = extractMethods(src, ['rowAuthoritativeView', 'normalizedRowState', 'sessionState', 'stateLabelKey', 'stateTone'], { Wire, compareIsoNano });
  const helper = new StateHelper();
  const evalState = (row) => Object.assign(new StateHelper(), { selectedSession: () => row }).sessionState();

  // Direct spec/fixtures/agent-view/cases.json alignment: finished_seen_and_offline, errors, held card.
  const agentViewCases = JSON.parse(readFileSync(new URL('../../spec/fixtures/agent-view/cases.json', import.meta.url), 'utf8')).cases;
  const caseByName = (name) => {
    const found = agentViewCases.find((c) => c.name === name);
    assert.ok(found, `missing spec fixture case ${name}`);
    return found;
  };
  const viewById = (fixture, id) => {
    const entry = fixture.expected.views.find((v) => v.id === id);
    assert.ok(entry, `missing expected view ${id} in ${fixture.name}`);
    return entry.view;
  };

  // 1) finished_seen_and_offline: s1 unseen -> unread; s2 just_finished (seen) -> idle; s3 seen -> idle; s4 not_running -> idle
  const finishedFixture = caseByName('finished_seen_and_offline');
  const finishedRow = (id, state) => ({
    kind: 'session',
    state,
    badgeFields: () => ({ view: viewById(finishedFixture, id) }),
    readData: () => ({ status: 'done', state })
  });
  assert.equal(evalState(finishedRow('studio/s1', 'unread')), 'unread', 'finished_seen_and_offline s1 (unseen) -> unread');
  assert.equal(evalState(finishedRow('studio/s2', 'idle')), 'idle', 'finished_seen_and_offline s2 (just_finished/seen) -> idle');
  assert.equal(evalState(finishedRow('studio/s3', 'idle')), 'idle', 'finished_seen_and_offline s3 (seen) -> idle');
  assert.equal(evalState(finishedRow('studio/s4', 'offline')), 'idle', 'finished_seen_and_offline s4 (not_running) -> idle');

  // 2) errors: error phase must NOT collapse to idle
  const errorsFixture = caseByName('errors');
  assert.equal(
    evalState({ kind: 'session', state: 'unread', badgeFields: () => ({ view: viewById(errorsFixture, 'studio/s1') }), readData: () => ({}) }),
    'error',
    'errors fixture s1 (phase error) -> error'
  );
  assert.equal(helper.stateLabelKey('error'), 'phone_session_error');
  assert.equal(helper.stateTone('error'), 'danger');
  assert.equal(evalState({ kind: 'session', state: 'failed', readData: () => ({}) }), 'error');

  // 3) held card (a_held_card_is_listed_but_counts_nowhere): non-counted held card -> idle (not blocking needs_you)
  const heldFixture = caseByName('a_held_card_is_listed_but_counts_nowhere');
  assert.equal(
    evalState({ kind: 'session', state: 'needs_you', badgeFields: () => ({ view: viewById(heldFixture, 'studio/d') }), readData: () => ({}) }),
    'idle',
    'held non-counted card must not classify as blocking needs_you'
  );
  // Handed card beside held card counts -> needs_you
  const handedFixture = caseByName('a_handed_card_beside_a_held_one_counts');
  assert.equal(
    evalState({ kind: 'session', state: 'needs_you', badgeFields: () => ({ view: viewById(handedFixture, 'studio/m') }), readData: () => ({}) }),
    'needs_you',
    'handed card beside held card counts as needs_you'
  );

  // 4) manual_unread / conversation / legacy cases
  assert.equal(evalState({ kind: 'conversation', state: 'done', readData: () => ({ status: 'done' }) }), 'idle');
  assert.equal(evalState({ kind: 'session', state: 'done', badgeFields: () => ({ view: { phase: 'done', reason: { kind: 'asks', unseen: false }, rank: 30 } }), readData: () => ({}) }), 'idle');
  assert.equal(evalState({ kind: 'session', state: 'done', badgeFields: () => ({ view: { phase: 'done', reason: { kind: 'asks', unseen: true }, rank: 30 } }), readData: () => ({}) }), 'unread');
  assert.equal(evalState({ kind: 'session', state: 'unread', badgeFields: () => ({ view: { phase: 'done', reason: { kind: 'unseen' }, rank: 20 } }), readData: () => ({ unread: true }) }), 'unread');
  assert.equal(evalState({ kind: 'session', state: 'unread', readData: () => ({ unread: true }) }), 'unread');
  assert.equal(evalState({ kind: 'session', state: 'done', readData: () => ({ unread: false }) }), 'idle');
  assert.equal(evalState({ kind: 'session', state: 'done', readData: () => ({ updated_at: '2026-12-29T01:00:00Z', seen_at: '2026-12-29T01:00:05Z' }) }), 'idle');
  assert.equal(evalState({ kind: 'session', state: 'done', readData: () => ({ updated_at: '2026-12-29T01:00:05Z', seen_at: '2026-12-29T01:00:00Z' }) }), 'unread');
  assert.equal(evalState({ kind: 'session', state: 'working', readData: () => ({}) }), 'working');
  assert.equal(evalState({ kind: 'session', state: 'needs_you', readData: () => ({}) }), 'needs_you');
});

test('P1-10: mail_detail_unavailable exists in all 4 repository locales', () => {
  const expected = {
    base: 'Email details are unavailable.',
    en_US: 'Email details are unavailable.',
    zh_CN: '无法加载邮件详情。',
    ja_JP: 'メールの詳細を読み込めませんでした。'
  };
  for (const [locale, value] of Object.entries(expected)) {
    const entries = readJson(`${locale}/element/string.json`).string;
    const hit = entries.find((entry) => entry.name === 'mail_detail_unavailable');
    assert.ok(hit, `missing mail_detail_unavailable in ${locale}`);
    assert.equal(hit.value, value, `unexpected value in ${locale}`);
  }
});
