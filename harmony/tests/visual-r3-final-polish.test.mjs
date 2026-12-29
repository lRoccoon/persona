import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const failureURL = 'data:text/javascript,export class HttpFailure extends Error { constructor(status) { super(); this.status = status; } }';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('?r3swarm')) {
      if (specifier === '../platform/HubTransport') return { shortCircuit: true, url: failureURL };
      if (specifier.startsWith('.')) {
        const ext = specifier.includes('core/') || specifier === './SwarmBoard' ? '.ts' : '.ets';
        return { shortCircuit: true, url: new URL(specifier + ext + '?r3swarm', context.parentURL).href };
      }
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('?r3swarm')) return next(url, context);
    const raw = readFileSync(new URL(url), 'utf8').replace(/@(?:ObservedV2|Trace)\s*/g, '');
    return { shortCircuit: true, format: 'module', source: stripTypeScriptTypes(raw) };
  }
});

const { resolveCompactPeerSegmentPadding } = await import('../entry/src/main/ets/core/FoldChromeLayout.ts');
const { isMarkdownMessageReplacement } = await import('../entry/src/main/ets/core/StreamMarkdown.ts');
const placementsMod = await import('../entry/src/main/ets/core/ConversationPlacements.ts');
const { SwarmCompact } = await import('../entry/src/main/ets/models/SwarmCompact.ets?r3swarm');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets?r3swarm');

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
    const start = src.search(new RegExp(`^\\s+(?:@Monitor\\([^)]*\\)\\s+)?(?:private\\s+)?${name}\\s*\\(`, 'm'));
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
    bodies.push(src.slice(start, end).replace(/@Monitor\([^)]*\)\s*/, ''));
  }
  const cls = stripTypeScriptTypes(`class Extracted {\n${bodies.join('\n')}\n}`);
  return new Function(...Object.keys(bindings), `return ${cls}`)(...Object.values(bindings));
}

function relativeLuminance(hex) {
  const clean = hex.replace('#', '');
  const rgb = clean.length === 8 ? clean.slice(2) : clean;
  const channels = [0, 2, 4].map((offset) => {
    const c = parseInt(rgb.slice(offset, offset + 2), 16) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * channels[0] + 0.7152 * channels[1] + 0.0722 * channels[2];
}

function contrastRatio(fgHex, bgHex) {
  const l1 = relativeLuminance(fgHex);
  const l2 = relativeLuminance(bgHex);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}

test('R3-1: Real Mate 90 Pro (365.7vp) and Mate X7 cover (360vp) center Assistant|Agents with 0.0px cross-tab drift and exact More budget', () => {
  const phoneSrc = readEts('models/ShellPhoneNavigation.ets');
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

  // Mate 90 Pro (1280px @ 3.5x = 365.7vp, isCompactSlab=true) & Mate X7 cover (360vp, isCompactSlab=true)
  // at 1.0x default (pinnedCount=1 for More, topics=false): BOTH tabs center dead-on with 0.0px drift.
  for (const [label, phoneWidth, minSegW] of [
    ['Mate 90 Pro', 365.7, 80],
    ['Mate X7 cover', 360, 78]
  ]) {
    const detail = { selected: { kind: 'conversation', id: 'main', session: 'main' }, profile: { id: 'p1' }, demo: false };
    const assistant = Object.assign(new Nav(), {
      phoneWidth,
      compactPeerIndex: () => 0,
      host: {
        environment: { isCompactSlab: true, fontScale: 1.0 },
        detail: () => detail,
        phonePeer: () => true,
        phoneTop: () => 'conversation',
        pinnedCount: () => 1,
        peerPinnedBaseline: () => 1,
        topicsPinned: () => false,
        hasCompactMore: () => true
      }
    });
    const agents = Object.assign(new Nav(), {
      phoneWidth,
      compactPeerIndex: () => 1,
      host: {
        environment: { isCompactSlab: true, fontScale: 1.0 },
        detail: () => detail,
        phonePeer: () => true,
        phoneTop: () => '',
        pinnedCount: () => 0,
        peerPinnedBaseline: () => 1,
        topicsPinned: () => false,
        hasCompactMore: () => false
      }
    });

    assert.equal(assistant.peerTrailingChromeWidth(), 84, `${label} exact trailing width: 38+4 + 38+4 = 84vp`);
    assert.equal(agents.peerTrailingChromeWidth(), 84, `${label} Agents shares identical 84vp trailing budget`);
    assert.equal(assistant.peerSegmentFitsCentered(), true, `${label} Assistant must center`);
    assert.equal(agents.peerSegmentFitsCentered(), true, `${label} Agents must center`);
    assert.deepEqual(
      resolveCompactPeerSegmentPadding(assistant.peerSegmentFitsCentered(), assistant.peerActionSize(), assistant.compactChromeGap(), assistant.peerTrailingChromeWidth()),
      { left: 0, right: 0 }
    );
    assert.deepEqual(
      resolveCompactPeerSegmentPadding(agents.peerSegmentFitsCentered(), agents.peerActionSize(), agents.compactChromeGap(), agents.peerTrailingChromeWidth()),
      { left: 0, right: 0 }
    );
    assert.equal(assistant.peerSegmentWidth(), agents.peerSegmentWidth(), `${label} segment width must not jump across tabs`);
    assert.ok(assistant.peerSegmentWidth() >= minSegW, `${label} segment width ${assistant.peerSegmentWidth()} >= ${minSegW}`);

    // Verify clean clearance to shell.spaces (left) and shell.new + chat.title.more (right)
    const inner = phoneWidth - assistant.compactBarHorizontalPadding() * 2;
    const pillW = assistant.peerSegmentWidth() * 2 + 8;
    const pillLeft = (inner - pillW) / 2;
    const pillRight = pillLeft + pillW;
    const leftChrome = assistant.peerActionSize() + assistant.compactChromeGap(); // 42vp
    const rightChrome = assistant.peerActionSize() * 2 + assistant.compactChromeGap(); // 80vp
    assert.ok(pillLeft >= leftChrome + assistant.compactChromeGap() - 0.01, `${label} clears shell.spaces`);
    assert.ok(pillRight <= inner - rightChrome - assistant.compactChromeGap() + 0.01, `${label} clears shell.new + more`);
  }

  // Pinned Topics single-budget verification: ConversationPlacements must NOT double-count TOPICS_PLACEMENT.
  assert.equal(placementsMod.compactPinnedExtraCount({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT] }), 0);
  assert.equal(placementsMod.compactPinnedExtraCount({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, placementsMod.TOPICS_PLACEMENT] }), 0);
  assert.equal(placementsMod.hasPinnedTopicsAction({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, placementsMod.TOPICS_PLACEMENT] }), true);
  assert.equal(placementsMod.hasPinnedTopicsAction({ limit: 0, pinned: [placementsMod.NEW_CHAT_PLACEMENT, placementsMod.TOPICS_PLACEMENT] }), false);
  assert.equal(placementsMod.hasPinnedTopicsAction({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, 'core/conversation.share', placementsMod.TOPICS_PLACEMENT] }), false,
    'TOPICS_PLACEMENT beyond header.limit must not be reported as pinned');
  assert.equal(placementsMod.compactPinnedExtraCount({ limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, 'core/conversation.share', placementsMod.TOPICS_PLACEMENT] }), 1);
  assert.equal(placementsMod.compactPinnedExtraCount({ limit: 2, pinned: [placementsMod.NEW_CHAT_PLACEMENT, placementsMod.TOPICS_PLACEMENT, 'core/conversation.share'] }), 1);

  // 360 / 365.7 / 390vp @ 1.45x with pinned Topics + badge visible: Topics budgeted ONCE (no collapse to 20.6vp!).
  topicsBadgeShown = true;
  for (const [phoneWidth, isCompactSlab, minUsableSeg] of [
    [360, true, 64],
    [365.7, true, 67],
    [390, false, 47]
  ]) {
    const detail = { selected: { kind: 'conversation', id: 'main', session: 'main' }, profile: { id: 'p1' }, demo: false };
    const layout = { limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, placementsMod.TOPICS_PLACEMENT] };
    const baseline = 1 + placementsMod.compactPinnedExtraCount(layout); // 1 (More only; Topics in topicsReserve)
    const assistant = Object.assign(new Nav(), {
      phoneWidth,
      compactPeerIndex: () => 0,
      host: {
        environment: { isCompactSlab, fontScale: 1.45 },
        detail: () => detail,
        phonePeer: () => true,
        phoneTop: () => 'conversation',
        // Real Index.ets pinnedCount includes pinnedChatActions([topics]).length (1) + More (1) = 2
        pinnedCount: () => 2,
        peerPinnedBaseline: () => baseline,
        topicsPinned: () => placementsMod.hasPinnedTopicsAction(layout),
        hasCompactMore: () => true
      }
    });
    const agents = Object.assign(new Nav(), {
      phoneWidth,
      compactPeerIndex: () => 1,
      host: {
        environment: { isCompactSlab, fontScale: 1.45 },
        detail: () => detail,
        phonePeer: () => true,
        phoneTop: () => '',
        pinnedCount: () => 0,
        peerPinnedBaseline: () => baseline,
        topicsPinned: () => placementsMod.hasPinnedTopicsAction(layout),
        hasCompactMore: () => false
      }
    });
    assert.equal(assistant.peerTrailingChromeWidth(), agents.peerTrailingChromeWidth(), `w=${phoneWidth} @ 1.45x pinned Topics trailing parity`);
    assert.equal(assistant.peerSegmentWidth(), agents.peerSegmentWidth(), `w=${phoneWidth} @ 1.45x pinned Topics segment parity`);
    assert.ok(assistant.peerSegmentWidth() >= minUsableSeg,
      `w=${phoneWidth} @ 1.45x pinned Topics segment width ${assistant.peerSegmentWidth().toFixed(2)}vp >= ${minUsableSeg}vp`);
    assert.equal(assistant.peerSegmentFitsCentered(), agents.peerSegmentFitsCentered());
  }
  topicsBadgeShown = false;

  // Ultra-narrow cover (<360vp) when hasCompactMore() is false and pinnedCount=1 (a 48vp shortcut, no More):
  // must reserve full shortcutSize+shortcutGap so zero overlap occurs.
  for (const phoneWidth of [346, 355]) {
    for (const fontScale of [1.0, 1.3, 1.45]) {
      const detail = { selected: { kind: 'conversation', id: 'main', session: 'main' }, profile: { id: 'p1' }, demo: false };
      const nav = Object.assign(new Nav(), {
        phoneWidth,
        compactPeerIndex: () => 0,
        host: {
          environment: { isCompactSlab: true, fontScale },
          detail: () => detail,
          phonePeer: () => true,
          phoneTop: () => 'conversation',
          pinnedCount: () => 1,
          topicsPinned: () => false,
          hasCompactMore: () => false
        }
      });
      const action = nav.peerActionSize();
      const gap = nav.compactChromeGap();
      const shortcutSize = Math.max(action, Tokens.touch);
      const shortcutGap = Math.max(gap, Tokens.spaceS);
      assert.equal(nav.peerTrailingChromeWidth(), action + gap + shortcutSize + shortcutGap,
        `w=${phoneWidth} s=${fontScale} hasCompactMore=false must reserve 48vp shortcut, not 38vp More`);
      const inner = phoneWidth - nav.compactBarHorizontalPadding() * 2;
      const pad = resolveCompactPeerSegmentPadding(nav.peerSegmentFitsCentered(), action, gap, nav.peerTrailingChromeWidth());
      const pillW = nav.peerSegmentWidth() * 2 + 8;
      const pillRight = pad.left + (inner - pad.left - pad.right + pillW) / 2;
      const renderedTrailing = shortcutSize + gap + action;
      assert.ok(pillRight <= inner - renderedTrailing - gap + 0.01,
        `w=${phoneWidth} s=${fontScale} hasCompactMore=false must not overlap right shortcut`);
    }
  }

  // Full 346..430vp x 1.0/1.3/1.45x x pinned (default/pinned-topics/pinned-share) x topics sweep:
  // verifies zero overlap, 0.00vp cross-tab drift on >=360vp, AND minimum usable segment width everywhere.
  for (const [phoneWidth, isCompactSlab] of [
    [346, true], [360, true], [365.7, true], [380, true], [390, false], [412, false], [426.67, false], [430, false]
  ]) {
    for (const fontScale of [1.0, 1.3, 1.45]) {
      for (const mode of ['default', 'pinnedTopics', 'pinnedShare']) {
        for (const badgeShown of [false, true]) {
          topicsBadgeShown = badgeShown;
          const detail = { selected: { kind: 'conversation', id: 'main', session: 'main' }, profile: { id: 'p1' }, demo: false };
          const layout = mode === 'pinnedTopics'
            ? { limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, placementsMod.TOPICS_PLACEMENT] }
            : mode === 'pinnedShare'
              ? { limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, 'core/conversation.share'] }
              : { limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT] };
          const baseline = 1 + placementsMod.compactPinnedExtraCount(layout);
          const assistantRawPinned = mode === 'default' ? 1 : 2; // pinnedChatActions.length + More
          const assistant = Object.assign(new Nav(), {
            phoneWidth,
            compactPeerIndex: () => 0,
            host: {
              environment: { isCompactSlab, fontScale },
              detail: () => detail,
              phonePeer: () => true,
              phoneTop: () => 'conversation',
              pinnedCount: () => assistantRawPinned,
              peerPinnedBaseline: () => baseline,
              topicsPinned: () => placementsMod.hasPinnedTopicsAction(layout),
              hasCompactMore: () => true
            }
          });
          const agents = Object.assign(new Nav(), {
            phoneWidth,
            compactPeerIndex: () => 1,
            host: {
              environment: { isCompactSlab, fontScale },
              detail: () => detail,
              phonePeer: () => true,
              phoneTop: () => '',
              pinnedCount: () => 0,
              peerPinnedBaseline: () => baseline,
              topicsPinned: () => placementsMod.hasPinnedTopicsAction(layout),
              hasCompactMore: () => false
            }
          });

          const segW = assistant.peerSegmentWidth();
          // Default & pinnedTopics (with or without Topics badge) never double-count Topics -> always >= 47vp.
          // pinnedShare + badgeShown simultaneously renders 5 physical buttons (Spaces + Topics + Share + New + More) -> physically >= 20vp on 390vp @ 1.45x with zero overlap.
          const minUsable = mode === 'pinnedShare' ? (badgeShown ? 20 : 40) : 47;
          assert.ok(segW >= minUsable,
            `w=${phoneWidth} s=${fontScale} mode=${mode} badge=${badgeShown} segW=${segW.toFixed(2)} >= ${minUsable}`);

          // Zero-overlap verification against actual rendered trailing controls on Assistant
          const action = assistant.peerActionSize();
          const gap = assistant.compactChromeGap();
          const shortcutSize = Math.max(action, Tokens.touch);
          const shortcutGap = Math.max(gap, Tokens.spaceS);
          const topicsDiam = isCompactSlab ? 38 : Tokens.controlBar;
          const topicsRendered = badgeShown || mode === 'pinnedTopics';
          const extraShortcuts = mode === 'pinnedShare' ? 1 : 0;
          let shortcutsW = 0;
          if (extraShortcuts > 0) {
            shortcutsW = extraShortcuts * shortcutSize + (extraShortcuts - 1) * shortcutGap;
            if (topicsRendered) shortcutsW += topicsDiam + shortcutGap;
          } else if (topicsRendered) {
            shortcutsW = topicsDiam;
          }
          const renderedTrailing = (shortcutsW > 0 ? shortcutsW + gap : 0) + action + (action + gap);
          const inner = phoneWidth - assistant.compactBarHorizontalPadding() * 2;
          const aPad = resolveCompactPeerSegmentPadding(assistant.peerSegmentFitsCentered(), action, gap, assistant.peerTrailingChromeWidth());
          const pillW = segW * 2 + 8;
          const pillLeft = aPad.left + (inner - aPad.left - aPad.right - pillW) / 2;
          const pillRight = pillLeft + pillW;
          assert.ok(pillLeft >= action + gap - 0.01, `left overlap w=${phoneWidth} s=${fontScale} mode=${mode} badge=${badgeShown}`);
          assert.ok(pillRight <= inner - renderedTrailing - gap + 0.01, `right overlap w=${phoneWidth} s=${fontScale} mode=${mode} badge=${badgeShown}`);

          if (phoneWidth >= 360) {
            const gFits = agents.peerSegmentFitsCentered();
            assert.equal(assistant.peerSegmentFitsCentered(), gFits, `w=${phoneWidth} s=${fontScale} mode=${mode} badge=${badgeShown} fitsCentered parity`);
            const gPad = resolveCompactPeerSegmentPadding(gFits, agents.peerActionSize(), agents.compactChromeGap(), agents.peerTrailingChromeWidth());
            assert.deepEqual(aPad, gPad, `w=${phoneWidth} s=${fontScale} mode=${mode} badge=${badgeShown} padding parity`);
            assert.equal(segW, agents.peerSegmentWidth(), `w=${phoneWidth} s=${fontScale} mode=${mode} badge=${badgeShown} width parity`);
            const aCenter = aPad.left + (inner - aPad.left - aPad.right) / 2;
            const gCenter = gPad.left + (inner - gPad.left - gPad.right) / 2;
            assert.equal(Math.abs(aCenter - gCenter), 0, `w=${phoneWidth} s=${fontScale} mode=${mode} badge=${badgeShown} 0.00vp drift`);
          }
        }
      }
    }
  }
  topicsBadgeShown = false;
});

test('R3-1b: Active Swarm on Assistant retains peer header baseline on Agents (0.00vp drift) and clears on disconnect/reconnect/scope change', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const swarm = new SwarmCompact();
  t.after(() => swarm.dispose());

  const requests = [];
  const detailModel = {
    connected: true,
    demo: false,
    working: false,
    gen: 1,
    selected: ResourceRow.from({ id: 'main', session: 'main', machine_id: 'desk' }, 'conversation'),
    sessions: [],
    profile: { id: 'group', manager: 'manager' },
    repo: () => ({
      call: (path, method, _body, _manager, current) => {
        const result = Promise.withResolvers();
        requests.push({ ...result, path, method, current });
        return result.promise;
      }
    }),
    owns(gen, scope) { return this.gen === gen && scope === this.scope(); },
    connectionGeneration() { return this.gen; },
    scope() { return JSON.stringify(this.profile); },
    target() { return this.scope() + this.selected.key(); },
    turnWorking() { return this.working; },
    revisionConversationRow() { return this.selected; },
    revisionSessionRow() { return this.selected; }
  };

  // Assistant tab binds SwarmCompact and receives an active Swarm board
  swarm.bind(detailModel);
  assert.equal(requests.length, 1);
  requests[0].resolve({
    present: true,
    active: true,
    latest_seq: 1,
    has_more: false,
    truncated: false,
    messages: [],
    machine_id: 'desk',
    session_id: 'main',
    swarm: { swarm_id: 's1' },
    members: [
      { name: 'Lead', role: 'coordinator', session_id: 'main' },
      { name: 'Worker', role: 'worker', state: 'working', machine_id: 'desk', session_id: 'w1' }
    ]
  });
  await new Promise((r) => setImmediate(r));
  assert.ok(swarm.counts(detailModel), 'Assistant has live compactSwarmStatus');
  assert.equal(swarm.hasPeerSwarm(detailModel), true);

  // Extract real compactPeerSwarmReserved + compactPeerPinnedBaseline from Index.ets
  const indexSrc = readEts('pages/Index.ets');
  const IndexPeer = extractMethods(
    indexSrc,
    ['compactPeerSwarmReserved', 'compactPeerPinnedBaseline'],
    { compactPinnedExtraCount: placementsMod.compactPinnedExtraCount }
  );
  const phoneSrc = readEts('models/ShellPhoneNavigation.ets');
  const Tokens = { controlBar: 44, spaceS: 8, touch: 48 };
  const conversationTopicsStore = { cell: () => ({ badge: { shown: false } }) };
  const Nav = extractMethods(
    phoneSrc,
    ['peerActionSize', 'compactChromeGap', 'compactBarHorizontalPadding', 'hasCompactTopicsBadge', 'peerTrailingChromeWidth', 'peerSegmentFitsCentered', 'peerSegmentWidth'],
    { PhoneStyle: { formSize: phoneFormSize }, Tokens, conversationTopicsStore }
  );

  const chatHeaderLayout = { limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT] };
  const assistantIndex = Object.assign(new IndexPeer(), {
    compactSwarmStatus: swarm.counts(detailModel),
    compactSwarm: swarm,
    detailModel,
    chatHeaderLayout,
    phonePeer: () => true,
    phone: { peerHasRoomForSwarm: () => true }
  });
  const assistantBaseline = assistantIndex.compactPeerPinnedBaseline();
  assert.equal(assistantBaseline, 2, 'Assistant baseline includes More (1) + active Swarm (1)');

  // User switches to Agents tab: Index.ets calls swarm.bind(undefined) -> dispose(), compactSwarmStatus becomes undefined
  swarm.bind(undefined);
  assert.equal(swarm.counts(detailModel), undefined, 'Agents stops polling swarm');
  assert.equal(swarm.hasPeerSwarm(detailModel), true, 'SwarmCompact remembers active peer swarm for same conversation');

  const agentsIndex = Object.assign(new IndexPeer(), {
    compactSwarmStatus: undefined,
    compactSwarm: swarm,
    detailModel,
    chatHeaderLayout,
    phonePeer: () => true,
    phone: { peerHasRoomForSwarm: () => true }
  });
  const agentsBaseline = agentsIndex.compactPeerPinnedBaseline();
  assert.equal(agentsBaseline, assistantBaseline, 'Agents baseline matches Assistant baseline (2) when Swarm active');

  // Constrained-width overflow policy: 390vp @ 1.45x with pinned Share + visible Topics + active Swarm
  // must yield Swarm cleanly via peerHasRoomForSwarm() so neither Assistant nor Agents collapses to 0vp!
  let topicsShown = true;
  const NavSwarm = extractMethods(
    readEts('models/ShellPhoneNavigation.ets'),
    ['peerActionSize', 'compactChromeGap', 'compactBarHorizontalPadding', 'hasCompactTopicsBadge', 'peerTrailingChromeWidth', 'peerHasRoomForSwarm', 'peerSegmentFitsCentered', 'peerSegmentWidth'],
    { PhoneStyle: { formSize: phoneFormSize }, Tokens, conversationTopicsStore: { cell: () => ({ badge: { shown: topicsShown } }) } }
  );
  const crowdedLayout = { limit: 1, pinned: [placementsMod.NEW_CHAT_PLACEMENT, 'core/conversation.share'] };
  const crowdedExtra = placementsMod.compactPinnedExtraCount(crowdedLayout);
  const crowdedNav = Object.assign(new NavSwarm(), {
    phoneWidth: 390,
    compactPeerIndex: () => 0,
    host: {
      environment: { isCompactSlab: false, fontScale: 1.45 },
      detail: () => detailModel,
      phonePeer: () => true,
      phoneTop: () => 'conversation',
      pinnedCount: () => 2,
      peerPinnedBaseline: () => 1 + crowdedExtra,
      topicsPinned: () => false,
      hasCompactMore: () => true
    }
  });
  assert.equal(crowdedNav.peerHasRoomForSwarm(crowdedExtra), false, '390vp @ 1.45x + Share + Topics yields Swarm');
  assert.equal(crowdedNav.peerHasRoomForSwarm(0), false, '390vp @ 1.45x + Topics yields Swarm so segW stays >=47vp');
  const crowdedIndex = Object.assign(new IndexPeer(), {
    compactSwarmStatus: undefined,
    compactSwarm: swarm,
    detailModel,
    chatHeaderLayout: crowdedLayout,
    phonePeer: () => true,
    phone: crowdedNav
  });
  assert.equal(crowdedIndex.compactPeerSwarmReserved(), false, 'crowded peer bar does not reserve Swarm on Agents');
  assert.equal(crowdedIndex.compactPeerPinnedBaseline(), 2, 'baseline stays More + Share (2), never 3');
  assert.ok(crowdedNav.peerSegmentWidth() >= 20, 'crowded Assistant never collapses to 0vp');
  const crowdedAgentsNav = Object.assign(new NavSwarm(), {
    phoneWidth: 390,
    compactPeerIndex: () => 1,
    host: {
      environment: { isCompactSlab: false, fontScale: 1.45 },
      detail: () => detailModel,
      phonePeer: () => true,
      phoneTop: () => '',
      pinnedCount: () => 0,
      peerPinnedBaseline: () => crowdedIndex.compactPeerPinnedBaseline(),
      topicsPinned: () => false,
      hasCompactMore: () => false
    }
  });
  assert.equal(crowdedAgentsNav.peerSegmentWidth(), crowdedNav.peerSegmentWidth(), 'crowded Agents keeps parity and never collapses to 0vp');
  topicsShown = false;
  // Normal 360vp / 365.7vp @ 1.0x HAS room for Swarm -> retained across tabs with 0.00vp drift
  for (const w of [360, 365.7]) {
    const okNav = Object.assign(new NavSwarm(), {
      phoneWidth: w,
      compactPeerIndex: () => 0,
      host: {
        environment: { isCompactSlab: true, fontScale: 1.0 },
        detail: () => detailModel,
        phonePeer: () => true,
        phoneTop: () => 'conversation',
        pinnedCount: () => 2,
        peerPinnedBaseline: () => 2,
        topicsPinned: () => false,
        hasCompactMore: () => true
      }
    });
    assert.equal(okNav.peerHasRoomForSwarm(0), true, `w=${w} @ 1.0x has room for Swarm`);
    assert.ok(okNav.peerSegmentWidth() >= 70, `w=${w} @ 1.0x with Swarm keeps usable segment width`);
  }

  // Verify 0.00vp drift on Mate 90 Pro (365.7vp) and regular phone (412vp)
  for (const [phoneWidth, isCompactSlab] of [[365.7, true], [412, false]]) {
    const assistantNav = Object.assign(new Nav(), {
      phoneWidth,
      compactPeerIndex: () => 0,
      host: {
        environment: { isCompactSlab, fontScale: 1.0 },
        detail: () => detailModel,
        phonePeer: () => true,
        phoneTop: () => 'conversation',
        pinnedCount: () => 2, // More (1) + Swarm (1)
        peerPinnedBaseline: () => assistantBaseline,
        topicsPinned: () => false,
        hasCompactMore: () => true
      }
    });
    const agentsNav = Object.assign(new Nav(), {
      phoneWidth,
      compactPeerIndex: () => 1,
      host: {
        environment: { isCompactSlab, fontScale: 1.0 },
        detail: () => detailModel,
        phonePeer: () => true,
        phoneTop: () => '',
        pinnedCount: () => 0,
        peerPinnedBaseline: () => agentsBaseline,
        topicsPinned: () => false,
        hasCompactMore: () => false
      }
    });
    assert.equal(assistantNav.peerTrailingChromeWidth(), agentsNav.peerTrailingChromeWidth(), `w=${phoneWidth} swarm trailing parity`);
    assert.equal(assistantNav.peerSegmentFitsCentered(), agentsNav.peerSegmentFitsCentered(), `w=${phoneWidth} swarm centered-fit parity`);
    assert.equal(assistantNav.peerSegmentWidth(), agentsNav.peerSegmentWidth(), `w=${phoneWidth} swarm segment width parity`);
    const aPad = resolveCompactPeerSegmentPadding(assistantNav.peerSegmentFitsCentered(), assistantNav.peerActionSize(), assistantNav.compactChromeGap(), assistantNav.peerTrailingChromeWidth());
    const gPad = resolveCompactPeerSegmentPadding(agentsNav.peerSegmentFitsCentered(), agentsNav.peerActionSize(), agentsNav.compactChromeGap(), agentsNav.peerTrailingChromeWidth());
    assert.deepEqual(aPad, gPad, `w=${phoneWidth} swarm padding parity (0.00vp drift)`);
  }

  // Disconnect, reconnect (generation bump), or profile switch must immediately invalidate hasPeerSwarm()
  detailModel.connected = false;
  assert.equal(swarm.hasPeerSwarm(detailModel), false, 'disconnect clears remembered peer swarm');
  detailModel.connected = true;
  detailModel.gen = 2;
  assert.equal(swarm.hasPeerSwarm(detailModel), false, 'connectionGeneration bump clears remembered peer swarm');
  detailModel.gen = 1;
  detailModel.profile = { id: 'other-group', manager: 'manager' };
  assert.equal(swarm.hasPeerSwarm(detailModel), false, 'profile scope change clears remembered peer swarm');
});

test('R3-2: Inbox always splits filter toolbar on compact phones (1.0x/1.3x/1.45x) and restores 24vp smooth bottom scrim', () => {
  const src = readEts('components/InboxWorkspacePage.ets');
  const Helper = extractMethods(
    src,
    ['listCompact', 'splitFilterToolbar'],
    { Tokens: { isCompactWidth: (w) => w > 0 && w <= 380 } }
  );

  for (const fontScale of [1.0, 1.3, 1.45]) {
    const phone = Object.assign(new Helper(), { phoneList: true, paneWidth: 365.7, environment: { isCompactSlab: true, fontScale } });
    assert.equal(phone.splitFilterToolbar(), true, `compact phone must split toolbar at ${fontScale}x so Done never clips`);

    const regularPhone = Object.assign(new Helper(), { phoneList: true, paneWidth: 412, environment: { isCompactSlab: false, fontScale } });
    assert.equal(regularPhone.splitFilterToolbar(), true, `regular phone must split toolbar at ${fontScale}x`);

    const narrowPane = Object.assign(new Helper(), { phoneList: false, paneWidth: 360, environment: { isCompactSlab: false, fontScale } });
    assert.equal(narrowPane.splitFilterToolbar(), true, `narrow unfolded pane (<=380vp) splits toolbar at ${fontScale}x`);

    const widePane = Object.assign(new Helper(), { phoneList: false, paneWidth: 520, environment: { isCompactSlab: false, fontScale } });
    assert.equal(widePane.splitFilterToolbar(), false, `wide unfolded pane (>380vp) keeps single-row toolbar at ${fontScale}x`);
  }

  assert.equal((src.match(/\.id\('inbox\.toolbar\.select'\)/g) || []).length, 1);
  const scrimStart = src.indexOf('@Builder inboxBottomScrim()');
  const scrimBlock = src.slice(scrimStart, scrimStart + 280);
  assert.match(scrimBlock, /scrimHeight:\s*24/);
  assert.match(scrimBlock, /solidFraction:\s*0\.2\b/);
  assert.match(src, /\.contentEndOffset\(this\.workspace\.selecting \? 132 : 28\)/);
});

test('R3-3: MarkdownText uses O(1) root containerWidth (<275vp) for Book Mode code header wrapping without per-card maps, quadratic scans, or stale Mermaid widths', () => {
  const src = readEts('components/MarkdownText.ets');
  const Helper = extractMethods(src, ['compactWrappedCodeHeader']);

  const makeState = (isCompactSlab, fontScale, containerWidth = 0) =>
    Object.assign(new Helper(), {
      environment: { isCompactSlab, fontScale },
      containerWidth
    });

  // Real device measurements:
  // Mate X7 Book Mode 304vp middle pane -> ~226vp containerWidth: wraps cleanly to 2 rows at 1.0x
  assert.equal(makeState(false, 1.0, 226).compactWrappedCodeHeader(), true, 'Mate X7 Book Mode (226vp) wraps onto 2 rows');
  assert.equal(makeState(false, 1.0, 274).compactWrappedCodeHeader(), true, '<275vp wraps');
  // Mate X7 cover (~295vp), Mate 90 Pro (~302vp), Mate X7 3-pane (~311vp): stay single-row at 1.0x
  assert.equal(makeState(false, 1.0, 275).compactWrappedCodeHeader(), false, '>=275vp stays single-row');
  assert.equal(makeState(true, 1.0, 295).compactWrappedCodeHeader(), false, 'Mate X7 cover 1.0x (295vp) stays single-row');
  assert.equal(makeState(true, 1.0, 302).compactWrappedCodeHeader(), false, 'Mate 90 Pro 1.0x (302vp) stays single-row');
  assert.equal(makeState(false, 1.0, 311).compactWrappedCodeHeader(), false, 'Mate X7 unfolded 3-pane 1.0x (311vp) stays single-row');
  assert.equal(makeState(true, 1.3, 302).compactWrappedCodeHeader(), true, 'compact slab 1.3x wraps');

  // O(1) widening recovery (226vp -> 410vp) and Mermaid-to-diagram transition have zero stale width cache
  const dynamic = makeState(false, 1.0, 226);
  assert.equal(dynamic.compactWrappedCodeHeader(), true);
  dynamic.containerWidth = 410;
  assert.equal(dynamic.compactWrappedCodeHeader(), false, 'O(1) containerWidth update unwraps immediately on unfold');

  // Verify O(1) implementation: no per-card width Map or O(N^2) scan, and single-row metadata row clips cleanly
  assert.doesNotMatch(src, /codeBlockWidths/, 'must not maintain per-card width Map (prevents O(N^2) scans and stale Mermaid widths)');
  const cardStart = src.indexOf('@Builder codeBlockCardWithMetrics(');
  const actionsEnd = src.indexOf('private copyInlineCode(', cardStart);
  const block = src.slice(cardStart, actionsEnd);
  assert.match(block, /if \(this\.compactWrappedCodeHeader\(\)\) \{[\s\S]*?Row\(\) \{\s*this\.codeHeaderMeta\(block, metrics\)\s*\}\s*\.width\('100%'\)[\s\S]*?Row\(\) \{\s*Blank\(\)\.layoutWeight\(1\)\s*this\.codeHeaderActions\(block, blockKey, metrics\)\s*\}\s*\.width\('100%'\)/);
  assert.match(block, /\} else \{[\s\S]*?\.layoutWeight\(1\)\s*\.clip\(true\)/);
});

test('R3-4 & R3-5: Fleet Pulse tiles pin top row uniformly; disabled relay buttons skip focus, clear pressed scale on Up/Cancel, pass WCAG AA >=4.5:1; chevrons boosted', () => {
  const inspector = readEts('components/FoldInspectorPanel.ets');
  const overview = readEts('components/OverviewPage.ets');

  // R3-4: Flex Stretch + Alignment.Top + explicit 10vp top padding
  const pulseStart = inspector.indexOf('@Builder pulseCounterTile(');
  const pulseEnd = inspector.indexOf('@Builder workbenchSegment(', pulseStart);
  const pulse = inspector.slice(pulseStart, pulseEnd);
  assert.match(pulse, /\.align\(Alignment\.Top\)/);
  assert.match(pulse, /\.justifyContent\(FlexAlign\.Start\)/);
  assert.match(pulse, /\.padding\(\{\s*left:\s*6,\s*right:\s*6,\s*top:\s*10,\s*bottom:\s*10\s*\}\)/);
  assert.doesNotMatch(pulse, /\.alignSelf\(ItemAlign\.Stretch\)/, 'Flex parent owns ItemAlign.Stretch directly');

  const fleetStart = inspector.indexOf('@Builder fleetPulseCard()');
  const fleetEnd = inspector.indexOf('@Builder xiaoYiChip()', fleetStart);
  const fleet = inspector.slice(fleetStart, fleetEnd);
  assert.match(fleet, /Flex\(\{\s*direction:\s*FlexDirection\.Row,\s*alignItems:\s*ItemAlign\.Stretch,\s*space:\s*\{\s*main:\s*LengthMetrics\.vp\(Tokens\.spaceSm\)\s*\}\s*\}\)/);

  // R3-5: relayBar avoids .enabled(false) native 0.4x double-dimming, sets .focusable(this.relayHasPending),
  // unconditionally clears pressedActionId on Up/Cancel before !relayHasPending guard, and meets WCAG AA >= 4.5:1
  const relayStart = inspector.indexOf('@Builder relayBar()');
  const relayEnd = inspector.indexOf('@Builder fleetPulseCard()', relayStart);
  const relay = inspector.slice(relayStart, relayEnd);
  assert.doesNotMatch(relay, /\.enabled\(/, 'must not set .enabled(false) on relay buttons (triggers ArkUI 0.4x hardware dimming)');
  assert.equal((relay.match(/\.focusable\(this\.relayHasPending\)/g) || []).length, 2, 'both prev and next relay buttons skip focus when disabled');
  assert.equal((relay.match(/\.stateEffect\(this\.relayHasPending\)/g) || []).length, 2);
  assert.equal((relay.match(/if \(!this\.relayHasPending\) return;/g) || []).length, 4);
  assert.equal((relay.match(/\.border\(\{\s*width:\s*0\.75,\s*color:\s*Colors\.divider,\s*radius:\s*Tokens\.radiusCapsule\s*\}\)/g) || []).length, 2);
  assert.match(relay, /this\.relayHasPending \? Colors\.selection : Colors\.control/);
  assert.match(relay, /this\.relayHasPending \? FontWeight\.Bold : FontWeight\.Medium/);
  assert.doesNotMatch(relay, /\.opacity\(/, 'disabled relay glyphs/labels keep full 1.0 opacity for >=4.5:1 contrast');

  for (const id of ['fold.relay.prev', 'fold.relay.next']) {
    const pattern = new RegExp(
      `\\.onTouch\\(\\(event: TouchEvent\\) => \\{\\s*if \\(event\\.type === TouchType\\.Up \\|\\| event\\.type === TouchType\\.Cancel\\) \\{\\s*if \\(this\\.pressedActionId === '${id.replace(/\./g, '\\.')}'\\) this\\.pressedActionId = '';\\s*return;\\s*\\}\\s*if \\(!this\\.relayHasPending\\) return;`
    );
    assert.match(relay, pattern, `${id} must unconditionally clear pressedActionId on Up/Cancel before !relayHasPending return`);
  }

  // Verify real Light & Dark OLED WCAG AA contrast (>= 4.5:1) of Colors.secondary on Colors.control
  const lightColors = Object.fromEntries(readJson('base/element/color.json').color.map((c) => [c.name, c.value]));
  const darkColors = Object.fromEntries(readJson('dark/element/color.json').color.map((c) => [c.name, c.value]));
  const lightRatio = contrastRatio(lightColors['persona_secondary'], lightColors['persona_control']);
  const darkRatio = contrastRatio(darkColors['persona_secondary'], darkColors['persona_control']);
  assert.ok(lightRatio >= 4.5, `Light disabled relay contrast ${lightRatio.toFixed(2)}:1 must be >= 4.5:1`);
  assert.ok(darkRatio >= 4.5, `Dark OLED disabled relay contrast ${darkRatio.toFixed(2)}:1 must be >= 4.5:1`);

  // Disclosure chevrons boosted from Colors.tertiary to Colors.secondary in FoldInspectorPanel & OverviewPage
  assert.doesNotMatch(fleet, /SymbolGlyph\(Symbols\.expand\)[\s\S]{0,90}Colors\.tertiary/);
  assert.match(fleet, /SymbolGlyph\(Symbols\.expand\)\.fontSize\('11vp'\)\.fontColor\(\[Colors\.secondary\]\)/);
  assert.doesNotMatch(overview, /SymbolGlyph\(Symbols\.expand\)[\s\S]{0,90}Colors\.tertiary/);
  assert.ok((overview.match(/SymbolGlyph\(Symbols\.expand\)[\s\S]{0,90}Colors\.secondary/g) || []).length >= 2);
});

test('R3-6: Agents tab collapses empty All|Select controls above catalogUnavailableCard while keeping filterControl reachable and guarding loading/awaitingSource/currentHubOnly', () => {
  const agentsSrc = readEts('components/AgentListPage.ets');
  const Helper = extractMethods(agentsSrc, ['showsEmptyCatalogUnavailable']);
  const checkEmpty = (overrides = {}) => Object.assign(new Helper(), {
    workspace: {
      groupingMode: 'repo',
      loading: false,
      awaitingSource: () => false,
      currentHubOnly: false,
      hasRows: () => false,
      unpinnedRows: [],
      search: '',
      quickFilter: 'all',
      machineFilter: '',
      ...(overrides.workspace || {})
    },
    projectCatalog: {
      partial: true,
      loading: false,
      projects: [],
      ...(overrides.projectCatalog || {})
    },
    batchSelection: { active: false, ...(overrides.batchSelection || {}) },
    shownQuickFilters: overrides.shownQuickFilters ?? ['all'],
    searchVisible: () => overrides.searchVisible ?? false
  }).showsEmptyCatalogUnavailable();

  assert.equal(checkEmpty(), true, 'collapses empty All|Select controls when catalog unavailable and 0 agents/projects');
  assert.equal(checkEmpty({ shownQuickFilters: ['all', 'needs_you', 'working'] }), false, 'keeps quick filter strip when legacy projection exposes filters beyond all');
  assert.equal(checkEmpty({ projectCatalog: { partial: false } }), false, 'keeps full bar when catalog not partial');
  assert.equal(checkEmpty({ projectCatalog: { loading: true } }), false, 'keeps full bar while catalog loading');
  assert.equal(checkEmpty({ projectCatalog: { projects: [{ key: 'p1' }] } }), false, 'keeps full bar when projects exist');
  assert.equal(checkEmpty({ workspace: { loading: true } }), false, 'keeps full bar while workspace loading');
  assert.equal(checkEmpty({ workspace: { awaitingSource: () => true } }), false, 'keeps full bar while awaitingSource');
  assert.equal(checkEmpty({ workspace: { currentHubOnly: true } }), false, 'keeps full bar when currentHubOnly filter active');
  assert.equal(checkEmpty({ workspace: { hasRows: () => true } }), false, 'keeps full bar when grouped rows exist');
  assert.equal(checkEmpty({ workspace: { unpinnedRows: [{ id: 's1' }] } }), false, 'keeps full bar when unpinned rows exist');
  assert.equal(checkEmpty({ workspace: { groupingMode: 'state' } }), false, 'keeps full bar outside repo grouping mode');
  assert.equal(checkEmpty({ workspace: { search: 'foo' } }), false, 'keeps full bar when search query active');
  assert.equal(checkEmpty({ workspace: { quickFilter: 'working' } }), false, 'keeps full bar when quick filter active');
  assert.equal(checkEmpty({ workspace: { machineFilter: 'm1' } }), false, 'keeps full bar when machine filter active');
  assert.equal(checkEmpty({ batchSelection: { active: true } }), false, 'keeps full bar when batch selection active');
  assert.equal(checkEmpty({ searchVisible: true }), false, 'keeps full bar when pull-to-search is open');

  const filtersStart = agentsSrc.indexOf('@Builder filters()');
  const filtersEnd = agentsSrc.indexOf('@Builder renameForm()', filtersStart);
  const filters = agentsSrc.slice(filtersStart, filtersEnd);
  // Collapses ONLY the empty All|Select controls (agents.quick Stack, Divider, agents.toolbar.select) while keeping filterControl() visible & reachable!
  assert.match(filters, /\.layoutWeight\(this\.showsEmptyCatalogUnavailable\(\) \? 0 : 1\)\s*\.height\(this\.showsEmptyCatalogUnavailable\(\) \? 0 : this\.quickHeight\(\)\)\s*\.visibility\(this\.showsEmptyCatalogUnavailable\(\) \? Visibility\.None : Visibility\.Visible\)/);
  assert.match(filters, /\.visibility\(this\.showsEmptyCatalogUnavailable\(\) \? Visibility\.None : Visibility\.Visible\)\s*\.onClick\(\(\) => this\.toggleAgentBatchMode\(\)\)\s*\.id\('agents\.toolbar\.select'\)/);
  assert.match(filters, /this\.filterControl\(\)\s*\}\.width\(this\.showsEmptyCatalogUnavailable\(\) \? 'auto' : '100%'\)\s*\.alignSelf\(this\.showsEmptyCatalogUnavailable\(\) \? ItemAlign\.End : ItemAlign\.Auto\)/,
    'filterControl remains visible and reachable in a compact right-aligned pill');
  assert.doesNotMatch(filters, /this\.filterControl\(\)[\s\S]*?Visibility\.None/, 'outer container wrapping filterControl must never be hidden');
  assert.match(filters, /top: this\.headerTopInset\(\)/, 'preserves safe top clearance below Assistant|Agents header');

  const projSrc = readEts('components/ProjectsPage.ets');
  const repoStart = projSrc.indexOf('@Builder repositoryList()');
  const repoEnd = projSrc.indexOf('private pathLabel(', repoStart);
  const repoBlock = projSrc.slice(repoStart, repoEnd);
  assert.match(repoBlock, /!this\.compact && !this\.showsCatalogUnavailableEmptyCard\(\) \|\| this\.searchMode/);
  assert.match(repoBlock, /!this\.searchMode && !this\.showsCatalogUnavailableEmptyCard\(\)\) ListItem\(\) \{ this\.searchEntry\(\) \}/);
});
