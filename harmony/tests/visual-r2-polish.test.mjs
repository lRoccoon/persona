import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const {
  BOOK_HALF_OPEN_DETAIL_MIN_VP,
  resolveBookModeInspectorWidthVp,
  resolveCompactPeerSegmentPadding
} = await import('../entry/src/main/ets/core/FoldChromeLayout.ts');
const {
  FOLD_DISPLAY_MODE_FULL,
  FOLD_STATUS_EXPANDED,
  FOLD_STATUS_HALF_FOLDED,
  resolveFoldLayout
} = await import('../entry/src/main/ets/core/FoldPosture.ts');
const { solveThreePaneBudget } = await import('../entry/src/main/ets/core/WorkstationLayout.ts');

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
    const brace = src.indexOf('{', start);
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

test('R2-1: Phones (>=360vp) lock Assistant|Agents pill center across tabs while ultra-narrow covers (<360vp) keep wider threshold & zero overlap', async () => {
  const phoneSrc = readEts('models/ShellPhoneNavigation.ets');
  const segWidthStart = phoneSrc.indexOf('peerSegmentWidth(): number');
  const segWidthEnd = phoneSrc.indexOf('compactFormHeight():', segWidthStart);
  const segWidthSrc = phoneSrc.slice(segWidthStart, segWidthEnd);
  assert.match(segWidthSrc, /this\.peerTrailingChromeWidth\(\)/, 'peerSegmentWidth must delegate trailing width');
  assert.match(segWidthSrc, /this\.peerSegmentFitsCentered\(\)/, 'peerSegmentWidth must delegate centered-fit check');
  assert.doesNotMatch(segWidthSrc, /minCentered/, 'peerSegmentWidth must not duplicate minCentered');

  const Tokens = { controlBar: 44, spaceS: 8, touch: 48 };
  let topicsBadgeShown = false;
  const conversationTopicsStore = {
    cell: () => ({ badge: { shown: topicsBadgeShown } })
  };
  const Nav = extractMethods(
    phoneSrc,
    ['peerActionSize', 'compactChromeGap', 'compactBarHorizontalPadding', 'hasCompactTopicsBadge', 'peerTrailingChromeWidth', 'peerSegmentFitsCentered', 'peerSegmentWidth'],
    { PhoneStyle: { formSize: phoneFormSize }, Tokens, conversationTopicsStore }
  );

  // Regular phones (>380vp): zero cross-tab horizontal drift AND zero pill-width jump between
  // Assistant (pinnedCount=1 default or 2 with pinned Topics) and Agents (pinnedCount=0) across
  // all widths, font scales, AND both Topics badge hidden/visible states.
  const indexSrc = readEts('pages/Index.ets');
  assert.match(indexSrc, /peerPinnedBaseline:\s*\(\):\s*number\s*=>\s*this\.compactPeerPinnedBaseline\(\)/,
    'Index.ets must wire peerPinnedBaseline to compactPeerPinnedBaseline()');
  assert.match(indexSrc, /compactPeerPinnedBaseline\(\):\s*number[\s\S]*?compactPinnedExtraCount\(this\.chatHeaderLayout\)/,
    'compactPeerPinnedBaseline must account for configured non-new-chat pinned header shortcuts via compactPinnedExtraCount');
  const placementsMod = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
  assert.equal(placementsMod.compactPinnedExtraCount({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT] }), 0);
  assert.equal(placementsMod.compactPinnedExtraCount({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, placementsMod.TOPICS_PLACEMENT] }), 0,
    'pinned Topics renders via Topics badge, never as a second 48vp title button');
  assert.equal(placementsMod.hasPinnedTopicsAction({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, placementsMod.TOPICS_PLACEMENT] }), true);
  assert.equal(placementsMod.compactPinnedExtraCount({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, 'core/conversation.share'] }), 1);

  for (const assistantPinned of [1, 2]) {
    for (const topics of [false, true]) {
      topicsBadgeShown = topics;
      for (const phoneWidth of [390, 400, 412, 426.67, 430]) {
        for (const fontScale of [1.0, 1.3, 1.45]) {
          const sharedDetail = { selected: { kind: 'conversation', id: 'main', session: 'main' }, profile: { id: 'p1' }, demo: false };
          const assistantNav = Object.assign(new Nav(), {
            phoneWidth,
            compactPeerIndex: () => 0,
            host: {
              environment: { isCompactSlab: false, fontScale },
              detail: () => sharedDetail,
              phonePeer: () => true,
              phoneTop: () => 'conversation',
              pinnedCount: () => assistantPinned,
              peerPinnedBaseline: () => assistantPinned
            }
          });
          const agentsNav = Object.assign(new Nav(), {
            phoneWidth,
            compactPeerIndex: () => 1,
            host: {
              environment: { isCompactSlab: false, fontScale },
              detail: () => sharedDetail,
              phonePeer: () => true,
              phoneTop: () => '',
              pinnedCount: () => 0,
              peerPinnedBaseline: () => assistantPinned
            }
          });

          const aFits = assistantNav.peerSegmentFitsCentered();
          const gFits = agentsNav.peerSegmentFitsCentered();
          assert.equal(aFits, gFits, `p=${assistantPinned} w=${phoneWidth} s=${fontScale} topics=${topics} centered-fit must match across tabs`);

          const aPad = resolveCompactPeerSegmentPadding(
            aFits,
            assistantNav.peerActionSize(),
            assistantNav.compactChromeGap(),
            assistantNav.peerTrailingChromeWidth()
          );
          const gPad = resolveCompactPeerSegmentPadding(
            gFits,
            agentsNav.peerActionSize(),
            agentsNav.compactChromeGap(),
            agentsNav.peerTrailingChromeWidth()
          );
          assert.deepEqual(aPad, gPad, `p=${assistantPinned} w=${phoneWidth} s=${fontScale} topics=${topics} padding must match across tabs`);
          assert.equal(assistantNav.peerSegmentWidth(), agentsNav.peerSegmentWidth(), `p=${assistantPinned} w=${phoneWidth} s=${fontScale} topics=${topics} segment width must match`);

          const inner = phoneWidth - assistantNav.compactBarHorizontalPadding() * 2;
          const aCenter = aPad.left + (inner - aPad.left - aPad.right) / 2;
          const gCenter = gPad.left + (inner - gPad.left - gPad.right) / 2;
          assert.equal(Math.abs(aCenter - gCenter), 0, `p=${assistantPinned} w=${phoneWidth} s=${fontScale} topics=${topics} cross-tab horizontal drift must be 0`);

          if (assistantPinned === 1 && !topics && fontScale === 1.0 && phoneWidth >= 412) {
            assert.equal(aFits, true, `w=${phoneWidth} Assistant 1.0x must center`);
            assert.equal(gFits, true, `w=${phoneWidth} Agents 1.0x must center`);
            assert.deepEqual(aPad, { left: 0, right: 0 });
            assert.deepEqual(gPad, { left: 0, right: 0 });
          }
          if (assistantPinned === 1 && !topics && fontScale === 1.0 && phoneWidth >= 426) {
            assert.ok(assistantNav.peerSegmentWidth() >= 81, `Mate 90 Pro segment width ${assistantNav.peerSegmentWidth()} avoids truncation`);
          }
        }
      }
    }
  }
  topicsBadgeShown = false;

  // Ultra-narrow cover (<360vp) keeps Topics Assistant-only so Agents preserves cover room.
  topicsBadgeShown = true;
  const coverDetail = { selected: { kind: 'conversation', id: 'main', session: 'main' }, profile: { id: 'p1' }, demo: false };
  const coverAgents = Object.assign(new Nav(), {
    phoneWidth: 346,
    compactPeerIndex: () => 1,
    host: {
      environment: { isCompactSlab: true, fontScale: 1.0 },
      detail: () => coverDetail,
      phonePeer: () => true,
      phoneTop: () => '',
      pinnedCount: () => 0
    }
  });
  assert.equal(coverAgents.hasCompactTopicsBadge(), false, 'ultra-narrow cover (<360vp) Agents tab must not reserve Assistant Topics badge');
  topicsBadgeShown = false;

  // Zero-overlap geometry sweep across narrow covers, Mate 90 Pro (365.7vp), AND regular phones x 3 font scales x pinned 0..2 x topics.
  for (const [phoneWidth, isCompactSlab] of [[346, true], [360, true], [365.7, true], [380, true], [390, false], [400, false], [412, false], [426.67, false], [430, false]]) {
    for (const fontScale of [1.0, 1.3, 1.45]) {
      for (const pinnedCount of [0, 1, 2]) {
        for (const topics of [false, true]) {
          const nav = Object.assign(new Nav(), {
            phoneWidth,
            compactPeerIndex: () => 0,
            hasCompactTopicsBadge: () => topics,
            host: {
              environment: { isCompactSlab, fontScale },
              phonePeer: () => true,
              phoneTop: () => 'conversation',
              pinnedCount: () => pinnedCount
            }
          });
          const action = nav.peerActionSize();
          const gap = nav.compactChromeGap();
          const shortcutSize = Math.max(action, Tokens.touch);
          const shortcutGap = Math.max(gap, Tokens.spaceS);
          const topicsDiam = isCompactSlab ? 38 : Tokens.controlBar;
          const inner = phoneWidth - nav.compactBarHorizontalPadding() * 2;
          const fitsCentered = nav.peerSegmentFitsCentered();
          const pad = resolveCompactPeerSegmentPadding(fitsCentered, action, gap, nav.peerTrailingChromeWidth());
          const pillW = nav.peerSegmentWidth() * 2 + 8;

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
          const slotLeft = pad.left;
          const slotWidth = inner - pad.left - pad.right;
          const pillLeftEdge = slotLeft + (slotWidth - pillW) / 2;
          const pillRightEdge = pillLeftEdge + pillW;

          assert.ok(
            pillLeftEdge >= action + gap - 0.01,
            `left overlap w=${phoneWidth} scale=${fontScale} pinned=${pinnedCount} topics=${topics}`
          );
          assert.ok(
            pillRightEdge <= trailingLeftEdge - gap + 0.01,
            `right overlap w=${phoneWidth} scale=${fontScale} pinned=${pinnedCount} topics=${topics}`
          );
        }
      }
    }
  }
});

test('R2-2: Agents workspace cleanup uses localized maintenance section header & structured surface card instead of raw blue capsule', () => {
  const expected = {
    base: 'Workspace maintenance',
    en_US: 'Workspace maintenance',
    zh_CN: '工作区维护',
    ja_JP: 'ワークスペース管理'
  };
  for (const [locale, value] of Object.entries(expected)) {
    const entries = readJson(`${locale}/element/wave44c_reclaim_review_memory.json`).string;
    const matches = entries.filter((entry) => entry.name === 'agent_workspace_maintenance');
    assert.equal(matches.length, 1, `${locale} must have exactly one agent_workspace_maintenance key`);
    assert.equal(matches[0].value, value, `unexpected agent_workspace_maintenance value in ${locale}`);
  }

  const src = readEts('components/AgentRepositoryRows.ets');
  const reclaim = src.slice(src.indexOf('export struct AgentRepositoryReclaimRows'));
  assert.match(reclaim, /\.id\('agents\.reclaim\.machines'\)/);
  assert.match(reclaim, /if \(this\.reclaimMachines\.length > 0\)[\s\S]*?Divider\(\)[\s\S]*?Text\(tr\('agent_workspace_maintenance'\)\)/);
  assert.match(reclaim, /@Builder action\(label: string, run: \(\) => void, style: 'card' \| 'secondary' \| 'destructive' = 'secondary'\)/);
  assert.match(reclaim, /\.width\(style === 'card' \? '100%' : 'auto'\)/);
  assert.doesNotMatch(reclaim, /\.width\([^)]*undefined/);
  assert.match(reclaim, /\.backgroundColor\(style === 'card' \? Colors\.surface : style === 'destructive' \? Colors\.danger : Colors\.control\)/);
  assert.match(reclaim, /\.borderRadius\(style === 'card' \? PhoneStyle\.cardRadius : Tokens\.capsule\)/);
  assert.match(reclaim, /\.fontColor\(style === 'destructive' \? Colors\.onAction : Colors\.link\)/);
  assert.match(reclaim, /SymbolGlyph\(Symbols\.folder\)/);
  assert.match(reclaim, /SymbolGlyph\(this\.expanded \? Symbols\.down : Symbols\.expand\)/);
  assert.match(reclaim, /this\.action\(tr\('w44c_workspace_cleanup'\)[\s\S]*?, 'card'\)/);
  assert.match(reclaim, /this\.action\(tr\('w44c_reclaim'\)[\s\S]*?, 'destructive'\)/);
  assert.doesNotMatch(reclaim, /\.overlay\(/);
});

test('R2-3: Inbox choiceBar keeps disjoint 44vp touch targets while tightening inner content so 1.45x All fits unclipped and 1.0x Done peeks cleanly', () => {
  const src = readEts('components/InboxWorkspacePage.ets');
  const start = src.indexOf('@Builder choiceBar()');
  const end = src.indexOf('private chipTouchRegion()', start);
  assert.ok(start > 0 && end > start);
  const block = src.slice(start, end);

  assert.match(block, /Row\(\{space:2\}\)/);
  assert.match(block, /Row\(\{space:this\.environment\.fontScale >= 1\.3 \? 3 : 4\}\)/);
  assert.match(block, /\.padding\(this\.environment\.fontScale >= 1\.3 \? \{left:5,right:5\} : \{left:6,right:6\}\)/);
  assert.match(block, /\.padding\(\{left:6,right:6\}\)\.constraintSize\(/);
  assert.match(block, /\.constraintSize\(\{minWidth:44\}\)/);
  assert.doesNotMatch(block, /\.responseRegion\(/, 'choice chips must not use overlapping negative-x responseRegion');
  assert.equal((src.match(/\.id\('inbox\.toolbar\.select'\)/g) || []).length, 1);
  assert.doesNotMatch(block, /\.overlay\(/);

  // Disjoint touch-target geometry + width budget verification across 380..426.67vp at 1.0x and 1.45x.
  const rowGap = 2;
  const rowPadX = 4;
  const minTouchW = 44;
  const estimateChipWidth = (label, count, fontScale, compact) => {
    const cappedScale = Math.min(INTERFACE_FONT_MAX_SCALE, fontScale);
    const labelSize = (compact ? 14 : 15) * cappedScale;
    const textW = label.length * labelSize * 0.56;
    const innerGap = fontScale >= 1.3 ? 3 : 4;
    let badgeW = 0;
    if (count > 0) {
      const badgeSize = (compact ? 11.5 : 12) * cappedScale;
      const badgeMin = fontScale >= 1.3 ? phoneFormSize(18, 20, fontScale) : phoneFormSize(20.3, 23, fontScale);
      const badgePad = fontScale >= 1.3 ? 10 : 12;
      badgeW = innerGap + Math.max(badgeMin, String(count).length * badgeSize * 0.62 + badgePad);
    }
    return Math.max(minTouchW, textW + badgeW + 12); // inner pill padding left:6 + right:6
  };

  for (const [phoneWidth, compact] of [[380, true], [412, false], [426.67, false]]) {
    for (const fontScale of [1.0, 1.45]) {
      const chips = [
        { key: 'action', label: 'Needs you', count: 11 },
        { key: 'working', label: 'Working', count: 2 },
        { key: 'fyi', label: 'FYI', count: 5 },
        { key: 'done', label: 'Done', count: 0 },
        { key: 'all', label: 'All', count: 0 }
      ];
      let cursor = rowPadX;
      const boxes = chips.map((chip) => {
        const width = estimateChipWidth(chip.label, chip.count, fontScale, compact);
        const box = { key: chip.key, left: cursor, right: cursor + width, width };
        cursor += width + rowGap;
        return box;
      });
      for (let i = 0; i < boxes.length; i++) {
        assert.ok(boxes[i].width >= minTouchW, `${boxes[i].key} hit target >= 44vp`);
        if (i > 0) {
          assert.ok(
            boxes[i].left - boxes[i - 1].right >= rowGap - 1e-6,
            `zero touch overlap between ${boxes[i - 1].key} and ${boxes[i].key} at w=${phoneWidth} s=${fontScale}`
          );
        }
      }

      // 4-tab layout (Action 11, FYI 5, Done, All): at 1.45x splitFilterToolbar gives full toolbar width.
      const fourTabs = [chips[0], chips[2], chips[3], chips[4]];
      const fourTotal = rowPadX * 2 + fourTabs.reduce((sum, c) => sum + estimateChipWidth(c.label, c.count, fontScale, compact), 0) + (fourTabs.length - 1) * rowGap;
      const toolbarViewport145 = phoneWidth - (compact ? 24 : 32) - 4;
      if (fontScale === 1.45 && phoneWidth >= 412) {
        assert.ok(fourTotal <= toolbarViewport145, `1.45x All fits unclipped on ${phoneWidth}vp (${fourTotal.toFixed(1)} <= ${toolbarViewport145.toFixed(1)})`);
      }
      // At 1.0x single-row toolbar (~132vp trailing select/group/more chrome), Done starts inside viewport while total overflows to trigger scroll fade.
      if (fontScale === 1.0 && phoneWidth >= 412) {
        const viewport100 = phoneWidth - 32 - 4 - 132;
        const doneStart = rowPadX + estimateChipWidth(chips[0].label, chips[0].count, 1.0, false) + rowGap + estimateChipWidth(chips[2].label, chips[2].count, 1.0, false) + rowGap;
        assert.ok(doneStart < viewport100 - 20, `1.0x Done visibly peeks into viewport on ${phoneWidth}vp (start=${doneStart.toFixed(1)} < ${viewport100.toFixed(1)})`);
        assert.ok(fourTotal > viewport100 + 4, `1.0x choiceBar overflows to enable HorizontalEdgeFadeOverlay scroll cue`);
      }
    }
  }
});

test('R2-4: Conversation reserves 32vp top clearance above non-empty transcripts without shifting List.contentStartOffset or chat.line.* IDs', () => {
  const readingSrc = readEts('models/ConversationTranscriptReading.ets');
  const convSrc = readEts('components/Conversation.ets');
  const listSrc = readEts('components/ConversationTranscriptList.ets');

  const Helper = extractMethods(readingSrc, ['transcriptStartInset']);
  assert.equal(Object.assign(new Helper(), { lines: [] }).transcriptStartInset(), 0, 'empty transcript keeps welcome screen at top');
  assert.equal(Object.assign(new Helper(), { lines: [{ id: '1' }, { id: '2' }] }).transcriptStartInset(), 32, 'non-empty transcript clears 28vp top scrim + 20vp top fog');

  const slotStart = convSrc.indexOf('@LocalBuilder transcriptNoticeSlot()');
  const slotEnd = convSrc.indexOf('@LocalBuilder transcriptWelcomeSlot()', slotStart);
  assert.ok(slotStart > 0 && slotEnd > slotStart);
  const slot = convSrc.slice(slotStart, slotEnd);
  assert.match(slot, /Column\(\) \{[\s\S]*?\.width\('100%'\)\.padding\(\{ top: this\.reading\.transcriptStartInset\(\) \}\)/);
  assert.match(listSrc, /ListItem\(\) \{ this\.notice\(\) \}/);
  assert.doesNotMatch(listSrc, /\.contentStartOffset\(/, 'must not alter List contentStartOffset / ScrollAlign.START anchor geometry');
  assert.match(listSrc, /\.contentEndOffset\(this\.reading\.transcriptEndInset\(\)\)/);
  assert.match(listSrc, /\.id\('chat\.line\.' \+ entry\.item\.id\)/);
  assert.doesNotMatch(listSrc, /\)\s*\.overlay\(/);
});

test('R2-5: Mate X7 Book mode (book_half_open) snaps chat/inspector split to ~50% physical hinge crease and clamps safely across widths & scales', () => {
  assert.equal(BOOK_HALF_OPEN_DETAIL_MIN_VP, 280);

  // Mate X7 physical width 2210px / 3 = 736vp -> exact 50% hinge at 368vp.
  const book736 = resolveFoldLayout({
    widthClass: 'md',
    windowWidthVp: 736,
    windowHeightVp: 805,
    isFoldable: true,
    foldStatus: FOLD_STATUS_HALF_FOLDED,
    foldDisplayMode: FOLD_DISPLAY_MODE_FULL,
    nativeHoverAvailable: false
  });
  assert.equal(book736.posture, 'book_half_open');
  assert.equal(book736.detailMin, 280);
  assert.equal(book736.inspectorWidth, 368);
  const budget736 = solveThreePaneBudget({
    posture: book736.posture,
    windowWidthVp: 736,
    railWidthVp: 64,
    fontScale: 1.0,
    preferredMasterWidthVp: book736.masterWidth,
    masterMinVp: book736.masterMin,
    masterMaxVp: book736.masterMax,
    detailMinVp: book736.detailMin,
    preferredInspectorWidthVp: book736.inspectorWidth,
    wantsInspector: true,
    supportsInspector: true,
    userCollapsed: false
  });
  assert.deepEqual(budget736, {
    masterWidth: 64,
    detailWidth: 304,
    inspectorWidth: 368,
    collapsedRail: true,
    showInspector: true
  });
  assert.equal(budget736.masterWidth + budget736.detailWidth, 368, '736vp book seam sits at exact 50.0% hinge crease');

  // Mate X7 at 707vp -> exact 50% hinge at 353/354vp.
  const book707 = resolveFoldLayout({
    widthClass: 'md',
    windowWidthVp: 707,
    windowHeightVp: 773,
    isFoldable: true,
    foldStatus: FOLD_STATUS_HALF_FOLDED,
    foldDisplayMode: FOLD_DISPLAY_MODE_FULL,
    nativeHoverAvailable: false
  });
  assert.equal(book707.inspectorWidth, 353);
  const budget707 = solveThreePaneBudget({
    posture: book707.posture,
    windowWidthVp: 707,
    railWidthVp: 64,
    fontScale: 1.0,
    preferredMasterWidthVp: book707.masterWidth,
    masterMinVp: book707.masterMin,
    masterMaxVp: book707.masterMax,
    detailMinVp: book707.detailMin,
    preferredInspectorWidthVp: book707.inspectorWidth,
    wantsInspector: true,
    supportsInspector: true,
    userCollapsed: false
  });
  assert.deepEqual(budget707, {
    masterWidth: 64,
    detailWidth: 290,
    inspectorWidth: 353,
    collapsedRail: true,
    showInspector: true
  });
  assert.ok(Math.abs((budget707.masterWidth + budget707.detailWidth) / 707 - 0.5) < 0.01);

  // Narrower book widths & high fontScale clamp safely without breaking either pane.
  assert.equal(resolveBookModeInspectorWidthVp(600), 256);
  const narrow560 = solveThreePaneBudget({
    posture: 'book_half_open',
    windowWidthVp: 560,
    railWidthVp: 64,
    fontScale: 1.0,
    preferredMasterWidthVp: 268,
    masterMinVp: 244,
    masterMaxVp: 268,
    detailMinVp: 280,
    preferredInspectorWidthVp: resolveBookModeInspectorWidthVp(560),
    wantsInspector: true,
    supportsInspector: true,
    userCollapsed: false
  });
  assert.equal(narrow560.showInspector, false, '560vp safely hides inspector instead of collapsing panes');

  const large736 = solveThreePaneBudget({
    posture: 'book_half_open',
    windowWidthVp: 736,
    railWidthVp: 64,
    fontScale: 1.3,
    preferredMasterWidthVp: book736.masterWidth,
    masterMinVp: book736.masterMin,
    masterMaxVp: book736.masterMax,
    detailMinVp: book736.detailMin,
    preferredInspectorWidthVp: book736.inspectorWidth,
    wantsInspector: true,
    supportsInspector: true,
    userCollapsed: false
  });
  assert.equal(large736.showInspector, true);
  assert.ok(large736.detailWidth >= 316 && large736.inspectorWidth >= 264);

  // Explicit caller detailMinVp > 320 in book_half_open is honored (never clamped down to 320).
  const strictCaller736 = solveThreePaneBudget({
    posture: 'book_half_open',
    windowWidthVp: 736,
    railWidthVp: 64,
    fontScale: 1.0,
    preferredMasterWidthVp: 268,
    masterMinVp: 244,
    masterMaxVp: 268,
    detailMinVp: 360,
    preferredInspectorWidthVp: 368,
    wantsInspector: true,
    supportsInspector: true,
    userCollapsed: false
  });
  assert.equal(strictCaller736.showInspector, true);
  assert.ok(strictCaller736.detailWidth >= 360, `explicit detailMinVp=360 honored, got ${strictCaller736.detailWidth}`);
  assert.equal(strictCaller736.inspectorWidth, 312, 'inspector yields to explicit detailMinVp=360 (736 - 64 - 360)');

  // Flat dual_unfolded preserves existing 268vp inspector split untouched.
  const dual707 = resolveFoldLayout({
    widthClass: 'md',
    windowWidthVp: 707,
    windowHeightVp: 773,
    isFoldable: true,
    foldStatus: FOLD_STATUS_EXPANDED,
    foldDisplayMode: FOLD_DISPLAY_MODE_FULL,
    nativeHoverAvailable: false
  });
  assert.equal(dual707.detailMin, 320);
  assert.equal(dual707.inspectorWidth, 268);
});

test('R2-6: Live Inspector Dark OLED disabled relay contrast, @Computed fleetCounts memoization, Fleet Pulse 1.3x baseline alignment & Settings detail back-button gap', () => {
  const inspector = readEts('components/FoldInspectorPanel.ets');
  assert.match(inspector, /@Computed private get cachedFleetCounts\(\): FleetPulseCounts \{\s*return this\.fleetCounts\(\);/);
  assert.match(inspector, /@Computed private get relayActionableCount\(\): number \{/);
  assert.match(inspector, /@Computed private get relayHasPending\(\): boolean \{/);

  const relayStart = inspector.indexOf('@Builder relayBar()');
  const relayEnd = inspector.indexOf('@Builder fleetPulseCard()', relayStart);
  assert.ok(relayStart > 0 && relayEnd > relayStart);
  const relay = inspector.slice(relayStart, relayEnd);

  assert.doesNotMatch(relay, /this\.fleetCounts\(\)/, 'relayBar must use @Computed cachedFleetCounts/relayHasPending instead of rescanning sessions');
  assert.doesNotMatch(relay, /\.enabled\(this\.relayHasPending\)/, 'relay buttons must avoid ArkUI native 0.4x disabled double-dimming');
  assert.equal((relay.match(/\.stateEffect\(this\.relayHasPending\)/g) || []).length, 2);
  assert.equal((relay.match(/\.border\(\{\s*width:\s*0\.75,\s*color:\s*Colors\.divider,\s*radius:\s*Tokens\.radiusCapsule\s*\}\)/g) || []).length, 2);
  assert.equal((relay.match(/if \(!this\.relayHasPending\) return;/g) || []).length, 4, 'both onTouch and onClick guard disabled taps');

  const pulseStart = inspector.indexOf('@Builder pulseCounterTile(');
  const pulseEnd = inspector.indexOf('@Builder workbenchSegment(', pulseStart);
  const pulseTile = inspector.slice(pulseStart, pulseEnd);
  assert.match(pulseTile, /\.align\(Alignment\.Top\)/);
  assert.match(pulseTile, /\.constraintSize\(this\.env\.fontScale >= 1\.25 \? \{ minHeight: 74 \} : \{ minHeight: 58 \}\)/);
  assert.match(pulseTile, /\.justifyContent\(FlexAlign\.Start\)/);
  assert.match(pulseTile, /\.padding\(\{\s*left:\s*6,\s*right:\s*6,\s*top:\s*10,\s*bottom:\s*10\s*\}\)/);

  const fleetStart = inspector.indexOf('@Builder fleetPulseCard()');
  const fleetEnd = inspector.indexOf('@Builder xiaoYiChip()', fleetStart);
  const fleet = inspector.slice(fleetStart, fleetEnd);
  assert.doesNotMatch(fleet, /this\.fleetCounts\(\)/, 'fleetPulseCard must use @Computed cachedFleetCounts/relayHasPending instead of rescanning sessions');
  assert.match(fleet, /Flex\(\{\s*direction:\s*FlexDirection\.Row,\s*alignItems:\s*ItemAlign\.Stretch[\s\S]*?this\.pulseCounterTile\(/);

  const routesSrc = readEts('models/ShellRoutes.ets');
  const GapHelper = extractMethods(routesSrc, ['deviceTitleGap'], { Tokens: { inset: 12, spaceS: 8 } });
  const visibleBack = Object.assign(new GapHelper(), { destinationBackHidden: () => false });
  const hiddenBack = Object.assign(new GapHelper(), { destinationBackHidden: () => true });

  assert.equal(visibleBack.deviceTitleGap('settings', 'phone_look_appearance'), 12, 'Light & Dark settings detail keeps 12vp gap from back button');
  assert.equal(visibleBack.deviceTitleGap('settings', 'appearance'), 12);
  assert.equal(visibleBack.deviceTitleGap('settings', 'devices'), 12);
  assert.equal(visibleBack.deviceTitleGap('settings', 'machines'), 12);
  assert.equal(visibleBack.deviceTitleGap('resources', 'inbox'), 8, 'non-settings pushed detail keeps 8vp gap from back button');
  assert.equal(hiddenBack.deviceTitleGap('settings', 'phone_look_appearance'), 0, 'hidden back button uses padding left only');
});
