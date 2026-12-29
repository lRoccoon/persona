import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (
      context.parentURL &&
      !context.parentURL.startsWith('data:') &&
      specifier.startsWith('.') &&
      !/\.(ets|ts|js|mjs)$/.test(specifier)
    ) {
      const candidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(candidate)) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return nextResolve(specifier, context);
  }
});

const foldChrome = await import('../entry/src/main/ets/core/FoldChromeLayout.ts');
const foldPosture = await import('../entry/src/main/ets/core/FoldPosture.ts');
const agentLaunchLayout = await import('../entry/src/main/ets/core/AgentLaunchLayout.ts');
const composerSize = await import('../entry/src/main/ets/core/ComposerSize.ts');

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');
const readJson = (rel) => JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${rel}`, import.meta.url), 'utf8'));

const Tokens = new Function(
  'return (' + stripTypeScriptTypes(readEts('design/Tokens.ets').replace('export class', 'class')) + ')'
)();

function extractMethods(source, names, deps = {}) {
  const bodies = names.map((name) => {
    const singleLine = source.match(new RegExp(`^  (?:private |async )?${name}\\([^\\n]*\\}\\s*$`, 'm'));
    if (singleLine) return singleLine[0];
    const match = source.match(new RegExp(`^  (?:private |async )?${name}\\([^]*?^  }`, 'm'));
    assert.ok(match, `missing method ${name}`);
    return match[0];
  });
  const code = stripTypeScriptTypes(`class Subject {\n${bodies.join('\n')}\n}`);
  return new Function(...Object.keys(deps), `${code}\nreturn Subject;`)(...Object.values(deps));
}

function phoneFormSize(regular, largest, scale) {
  const progress = Math.max(0, Math.min(1, (scale - 1) / (Tokens.interfaceFontMaxScale - 1)));
  return regular + (largest - regular) * progress;
}

test('FoldChromeLayout + NativeEnvironment + ConversationDecisionDockModel align sidebar, rail, spaces, and composer baselines across postures & non-zero rect.top (#45404)', () => {
  // 1. Dead #45600 lift exports must stay removed and every FoldChromeLayout export must have a real production caller.
  assert.equal('unfoldedHeaderLiftVp' in foldChrome, false);
  assert.equal('resolveUnfoldedHeaderChrome' in foldChrome, false);
  assert.equal('unfoldedFloatingUnderFooterVp' in foldChrome, false);
  assert.equal('bottomSafeInsetVp' in foldChrome, false);

  const prodSources = [
    readEts('pages/Index.ets'),
    readEts('platform/NativeEnvironment.ets'),
    readEts('components/ComposerModelLabel.ets'),
    readEts('components/ShellNavigationHost.ets'),
    readEts('models/ConversationDecisionDockModel.ets'),
    readEts('core/FoldChromeLayout.ts')
  ].join('\n');
  for (const sym of Object.keys(foldChrome)) {
    const count = prodSources.split(sym).length - 1;
    assert.ok(count >= 2, `FoldChromeLayout export ${sym} must have a real production caller`);
  }

  // 2. Real FoldPosture + FoldChromeLayout posture matrix.
  const unfoldedPostures = ['dual_unfolded', 'bi_unfolded', 'trifold_unfolded', 'trifold_angled', 'book_half_open'];
  const nonUnfoldedPostures = ['straight', 'cover', 'hover_tabletop', 'tablet'];

  for (const posture of unfoldedPostures) {
    assert.equal(foldChrome.isUnfoldedFoldablePosture(posture, true), true, posture);
    assert.equal(foldChrome.isUnfoldedFoldablePosture(posture, false), false, `tablet-like ${posture}`);

    // Home indicator inset: 0 -> 16, 1..20 -> 20, >20 -> safeBottomVp (never drops below actual inset).
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, true, false, 0), 16, `${posture} inset=0`);
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, true, false, 14), 20, `${posture} inset=14`);
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, true, false, 20), 20, `${posture} inset=20`);
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, true, false, 28), 28, `${posture} inset=28`);
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, true, false, Number.NaN), 16, `${posture} NaN`);

    // Keyboard up, non-split stack, or non-foldable tablet hardware keeps fallback unchanged.
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, true, true, 20), undefined, `${posture} kbd up`);
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, false, false, 20), undefined, `${posture} non-split`);
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, true, false, 20, false), undefined, `${posture} !isFoldable`);
  }

  for (const posture of nonUnfoldedPostures) {
    assert.equal(foldChrome.isUnfoldedFoldablePosture(posture, true), false, posture);
    assert.equal(foldChrome.unfoldedBottomClearanceVp(posture, true, false, 20), undefined, `${posture} wide`);
    assert.equal(foldChrome.unfoldedSidebarFooterBottomVp(posture, true, false, 20, 12), 12, `${posture} fallback`);
    assert.equal(foldChrome.unfoldedSidebarFooterCapsuleVp(posture, true, false, 20, 40), 40, `${posture} capsule`);
  }

  // 3. Exact vertical midline alignment across persistent sidebar, collapsed rail (44 vp), spacesContent (4 vp inner row),
  // and real resting single-line composer height (`ComposerSize.restingComposerSize(fontScale, false).target + composerPadding vertical inset 4 vp`) across 1.0x, 1.3x, and 1.45x font scales.
  const dockSrc = readEts('models/ConversationDecisionDockModel.ets');
  const DockSub = extractMethods(dockSrc, ['composerPadding', 'controlsPadding'], { Tokens });
  for (const fontScale of [1.0, 1.3, 1.45]) {
    const density = 3;
    const dockProbe = Object.assign(new DockSub(), {
      environment: { fontScale, keyboardHeightPx: 0 },
      restingComposer: () => true,
      expandedComposer: () => false,
      restingStrokePx: () => Math.max(1, Math.round(0.7 * density)),
      getUIContext: () => ({ vp2px: (v) => v * density, px2vp: (px) => px / density })
    });
    const pad = dockProbe.composerPadding();
    const verticalInsetVp = (parseInt(pad.top, 10) + parseInt(pad.bottom, 10) + 2 * dockProbe.restingStrokePx()) / density;
    assert.ok(Math.abs(verticalInsetVp - 4) <= 0.1, `vertical composer inset @ ${fontScale}x`);
    const realComposerHeightVp = composerSize.restingComposerSize(fontScale, false).target + verticalInsetVp;

    for (const [safeBottomVp, spacesInset, expectedComposer] of [
      [0, 0, 16],
      [14, 0, 20],
      [20, 0, 20],
      [28, 28, 28],
      [20, 48, 20]
    ]) {
      const composerBottom = foldChrome.unfoldedComposerBottomPaddingVp('dual_unfolded', true, false, safeBottomVp, 8, true);
      const railBottom = foldChrome.unfoldedSidebarFooterBottomVp('dual_unfolded', true, false, safeBottomVp, 14, true, 0, 0, fontScale);
      const sidebarListBottom = foldChrome.unfoldedSidebarFooterBottomVp('dual_unfolded', true, false, safeBottomVp, Tokens.listTail, true, 0, 0, fontScale);
      const spacesOuterBottom = foldChrome.unfoldedSidebarFooterBottomVp('dual_unfolded', true, false, safeBottomVp, spacesInset + 12, true, 4, spacesInset, fontScale);
      const spacesTotalBottom = spacesOuterBottom + 4;
      const capsuleDia = foldChrome.unfoldedSidebarFooterCapsuleVp('dual_unfolded', true, false, safeBottomVp, 40, true);

      assert.equal(composerBottom, expectedComposer, `composer @ scale=${fontScale}, safe=${safeBottomVp}`);
      assert.equal(capsuleDia, 44);
      assert.ok(spacesTotalBottom >= spacesInset, 'spacesContent must never drop below measured spacesInset');

      const composerMidline = composerBottom + realComposerHeightVp / 2;
      const railMidline = railBottom + capsuleDia / 2;
      assert.ok(
        Math.abs(railMidline - composerMidline) <= 0.1,
        `rail midline ${railMidline} vs real composer midline ${composerMidline} @ scale=${fontScale}, safe=${safeBottomVp}`
      );
      assert.equal(sidebarListBottom, railBottom);
      if (spacesInset <= railBottom) {
        assert.equal(spacesTotalBottom, railBottom);
        assert.ok(Math.abs((spacesTotalBottom + capsuleDia / 2) - composerMidline) <= 0.1);
      } else {
        assert.equal(spacesTotalBottom, spacesInset);
      }
    }
  }

  // 4. Execute real NativeEnvironment.refreshWindow + safeBottomInsetVp + unfoldedComposerBottomVp with non-zero rect.top (P2).
  const envSrc = readEts('platform/NativeEnvironment.ets');
  const EnvSub = extractMethods(
    envSrc,
    ['refreshWindow', 'safeBottomInsetVp', 'unfoldedComposerBottomVp'],
    {
      window: {
        AvoidAreaType: { TYPE_NAVIGATION_INDICATOR: 4, TYPE_KEYBOARD: 3, TYPE_SYSTEM: 0 },
        WindowStatusType: { FULL_SCREEN: 1 }
      },
      NARROW_STACK_MAX_WIDTH_VP: foldPosture.NARROW_STACK_MAX_WIDTH_VP,
      isUnfoldedFoldablePosture: foldChrome.isUnfoldedFoldablePosture,
      safePxToVp: foldChrome.safePxToVp,
      unfoldedComposerBottomPaddingVp: foldChrome.unfoldedComposerBottomPaddingVp
    }
  );
  const env = Object.assign(new EnvSub(), {
    isFoldable: true,
    foldPosture: 'dual_unfolded',
    keyboardHeightPx: 0,
    safeBottomPx: 0,
    safeBottomInsetPx: 0,
    windowWidthPx: 0,
    windowHeightPx: 0,
    windowWidthVp: 707.2,
    displayDensity: () => 3,
    syncPosture() {},
    windowRef: {
      getWindowProperties: () => ({ windowRect: { left: 0, top: 180, width: 2121, height: 1900 } }),
      getWindowAvoidArea: (type) => {
        if (type === 4) return { bottomRect: { height: 60 } }; // 20 vp indicator despite rect.top = 180
        if (type === 3) return { bottomRect: { height: 0 } };
        return { topRect: { height: 90 } };
      },
      getWindowStatus: () => 1
    }
  });
  env.refreshWindow();
  assert.equal(env.safeBottomInsetPx, 60, 'safeBottomInsetPx reads bottomRect.height directly, unaffected by rect.top=180');
  assert.equal(env.safeBottomInsetVp((px) => px / 3), 20);
  assert.equal(env.unfoldedComposerBottomVp(8, (px) => px / 3), 20);

  // 5. Execute real ConversationDecisionDockModel.controlsPadding() with real NativeEnvironment helper.
  const dock = Object.assign(new DockSub(), {
    environment: env,
    assistantDockVisible: false,
    compactDraftSpace: undefined,
    restingComposer: () => true,
    expandedComposer: () => false,
    stackedAgentDraft: () => false,
    restingStrokePx: () => 2,
    getUIContext: () => ({ px2vp: (px) => px / 3 })
  });
  assert.equal(dock.controlsPadding().bottom, 20, 'unfolded Mate X7 split aligns composer bottom to 20 vp');
  env.keyboardHeightPx = 600;
  assert.equal(dock.controlsPadding().bottom, 8, 'keyboard up preserves Tokens.gap (8 vp)');
  env.keyboardHeightPx = 0;
  env.isFoldable = false;
  assert.equal(dock.controlsPadding().bottom, 8, 'non-foldable tablet preserves Tokens.gap (8 vp)');
  env.isFoldable = true;
  env.foldPosture = 'cover';
  env.windowWidthVp = 346;
  assert.equal(dock.controlsPadding().bottom, 8, 'folded cover preserves Tokens.gap (8 vp)');

  // 6. ShellNavigationHost wires sidebarBottomVp to personaList() without adding any new import.
  const navSrc = readEts('components/ShellNavigationHost.ets');
  assert.match(navSrc, /@Param sidebarBottomVp: number = Tokens\.listTail;/);
  assert.match(navSrc, /\.padding\(\{ left: 8, right: 8, bottom: this\.sidebarBottomVp \}\)/);
});

test('Wide Persona main chat moves pinned + ••• out of narrow master shellMenu into right detail destinationMenus with 0 overflow at 640/680/707/1060 vp (#45424)', () => {
  const indexSrc = readEts('pages/Index.ets');
  const lineCount = indexSrc.trimEnd().split('\n').length;
  assert.ok(lineCount < 4000, `Index.ets must stay strictly < 4,000 lines, got ${lineCount}`);
  assert.doesNotMatch(indexSrc, /unfoldedHeaderChrome|unfoldedHeaderLiftVp/, 'dead #45600 header lift path must be removed');

  // Left master shellMenu() stays lean (no sessionMoreButton, no placedChatTitleActions) -> 256 vp fits 640/680/707/1060 vp!
  const shellMenu = indexSrc.slice(indexSrc.indexOf('  @Builder shellMenu()'), indexSrc.indexOf('  @Builder navigationMenus('));
  assert.doesNotMatch(shellMenu, /sessionMoreButton\(|placedChatTitleActions\(/);

  // Real FoldPosture master + detail pane width budgets on 640 / 680 / 707.2 / 1060 vp unfolded foldables
  // plus non-foldable 640 vp split (supportsInspector=false).
  // With inspector: 8 (left) + 84 (ShellPeer) + 4*36 + 3*4 + 8 (right) = 256 vp.
  // Without inspector: 16 (left) + 84 (ShellPeer) + 2*8 (Row gaps around Blank) + 3*36 + 2*8 + 16 (right) = 256 vp.
  const shellPeerTitleWithInspectorVp = 8 + 84 + 4 * 36 + 3 * 4 + 8;
  const shellPeerTitleNoInspectorVp = 16 + 84 + 2 * 8 + 3 * 36 + 2 * 8 + 16;
  assert.equal(shellPeerTitleWithInspectorVp, 256);
  assert.equal(shellPeerTitleNoInspectorVp, 256);
  for (const [windowWidthVp, widthClass, isFoldable, foldStatus, foldDisplayMode] of [
    [640, 'md', false, 0, 0],
    [640, 'md', true, 1, 1],
    [680, 'md', true, 1, 1],
    [707.2, 'md', true, 1, 1],
    [1060, 'lg', true, 11, 5]
  ]) {
    const layout = foldPosture.resolveFoldLayout({
      widthClass,
      windowWidthVp,
      windowHeightVp: 780,
      isFoldable,
      foldStatus,
      foldDisplayMode,
      nativeHoverAvailable: false
    });
    assert.equal(layout.navigationMode, 'split', `w=${windowWidthVp}`);
    if (!isFoldable) assert.equal(layout.supportsInspector, false, '640vp non-foldable split omits inspector');
    assert.ok(layout.masterWidth >= 256, `master ${layout.masterWidth} must fit ShellPeerTitle (256) at ${windowWidthVp} vp`);
    const effectiveMin = foldChrome.resolveSplitMasterMinWidthVp(
      layout.masterMin,
      layout.masterMax,
      layout.detailMin,
      windowWidthVp
    );
    assert.ok(effectiveMin >= 256, `dragged min master ${effectiveMin} must fit ShellPeerTitle (256) at ${windowWidthVp} vp`);
    assert.ok(effectiveMin <= layout.masterMax, `dragged min master ${effectiveMin} <= masterMax ${layout.masterMax}`);
    assert.ok(windowWidthVp - effectiveMin >= layout.detailMin, `window ${windowWidthVp} - min ${effectiveMin} >= detailMin ${layout.detailMin}`);
    const detailWidth = windowWidthVp - layout.masterWidth;
    // Right detail bar: 16 left + title + [1 pinned (48) + 8 + more (40) + 16 right] = 128 vp trailing chrome.
    assert.ok(detailWidth - 128 >= 250, `detail pane ${detailWidth} at ${windowWidthVp} vp gives ample title room beside destinationMenus`);
  }
  // Extreme narrow split where masterMax < 256 preserves baseMin without exceeding masterMax.
  assert.equal(foldChrome.resolveSplitMasterMinWidthVp(240, 240, 320, 560), 240);
  assert.match(indexSrc, /\.navBarWidthRange\(this\.cockpitBudget\.collapsedRail \? \[Tokens\.collapsed, Tokens\.collapsed\] : \[this\.splitMasterMinWidth\(\), this\.activeFoldLayout\.masterMax\]\)/);

  // Right detail NavDestination title bar remains visible for wide mainDestination and destinationMenus/destinationMenuItems expose •••.
  assert.match(indexSrc, /\.hideTitleBar\(!this\.wide\(\) \|\| this\.immersiveComputer\(name, param\) \|\| \(this\.hideChatTitle\(name, param\) && !this\.mainDestination\(name, param\)\)\)/);
  assert.match(indexSrc, /@Builder destinationMenus\(name: string, param: Object\) \{\s*if \(!this\.mainDestination\(name, param\) \|\| this\.wide\(\)\) Row\(\{ space: Tokens\.spaceS \}\) \{/);
  assert.match(indexSrc, /if \(this\.mainDestination\(name, param\) && !this\.wide\(\)\) return \[\];/);
  assert.match(indexSrc, /sidebarBottomVp: this\.sidebarListBottom\(\)/);
  assert.match(indexSrc, /\.width\(this\.railExpandDiameter\(\)\)\s*\.height\(this\.railExpandDiameter\(\)\)/);

  // Execute real Index.ets routing & menu methods across compact peer, compact merged, agents root, and wide expanded/rail Persona main.
  const Subject = extractMethods(
    indexSrc,
    ['compactPersonaMainMore', 'compactChatMenu', 'destinationMenuItems', 'hasChatActionTitle', 'showChatActions'],
    {
      guardConversationLayoutActions: (actions) => actions,
      tr: (k) => k,
      $r: (k) => k,
      SymbolGlyphModifier: class {}
    }
  );

  const makeShell = ({ wide, rail, main, paletteOnRight, top = 'conversation', param = 'main-p' }) => {
    const shell = Object.assign(new Subject(), {
      wide: () => wide,
      rail: () => rail,
      compactPaletteOnRight: () => paletteOnRight,
      mainDestination: (n, p) => main && n === 'conversation' && p === param,
      hideChatTitle: () => wide && !rail && main,
      routeRow: () => ({ path: '' }),
      routes: { isAdminPage: () => false, applicationAllowed: () => false },
      settingsKind: () => '',
      phoneTop: top,
      phoneParam: param,
      activeChild: `${top}:${param}`,
      childKey: (n, p) => `${n}:${p}`,
      targetReady: () => true,
      chatMenuRevision: 0,
      chatMenuActions: [],
      placedChatMenuActions: [],
      chatTitleMenuVisible: false,
      chatBodyMenuVisible: false,
      collectChatActions: () => [{ title: 'Share', identity: 'chat.actions.share', action: () => {} }],
      dismissChatActions: () => { shell.chatTitleMenuVisible = false; shell.chatBodyMenuVisible = false; }
    });
    return shell;
  };

  // Compact peer Persona main chat: compactPersonaMainMore = true, destinationMenuItems = [], tapping ••• opens title menu.
  const compactMain = makeShell({ wide: false, rail: false, main: true, paletteOnRight: true });
  assert.equal(compactMain.compactPersonaMainMore(), true);
  assert.deepEqual(compactMain.destinationMenuItems('conversation', 'main-p'), []);
  compactMain.showChatActions('conversation', 'main-p');
  assert.equal(compactMain.chatTitleMenuVisible, true);
  assert.equal(compactMain.chatBodyMenuVisible, false);
  compactMain.showChatActions('conversation', 'main-p', true);
  assert.equal(compactMain.chatTitleMenuVisible, false);
  assert.equal(compactMain.chatBodyMenuVisible, true);

  // Compact non-main secondary conversation (compactPaletteOnRight = false): compactPersonaMainMore = false (mutually exclusive!).
  const compactSecondary = makeShell({ wide: false, rail: false, main: false, paletteOnRight: false });
  assert.equal(compactSecondary.compactPersonaMainMore(), false);

  // Wide Persona main chat (expanded AND collapsed rail): detail destinationMenuItems returns 1 More item, tapping opens title menu.
  for (const rail of [false, true]) {
    const wideMain = makeShell({ wide: true, rail, main: true, paletteOnRight: false });
    assert.equal(wideMain.compactPersonaMainMore(), false);
    assert.equal(wideMain.compactChatMenu('conversation'), false);
    const items = wideMain.destinationMenuItems('conversation', 'main-p');
    assert.equal(items.length, 1, `wide main (rail=${rail}) exposes More in detail destinationMenus`);
    assert.equal(items[0].value, 'more');
    items[0].action();
    assert.equal(wideMain.chatTitleMenuVisible, true);
    assert.equal(wideMain.chatBodyMenuVisible, false);
  }
});

test('Merged & peer compact Persona headers reserve ALL rendered trailing controls across 1.0x / 1.3x / 1.45x font scales with zero clipping (#45424)', () => {
  const indexSrc = readEts('pages/Index.ets');
  assert.match(indexSrc, /extraTrailingAction: paletteOnRight && this\.startActionInTitle\(\)/);
  assert.match(indexSrc, /const topicsReserve = this\.compactTopicsReserve\(\);[\s\S]*?compactSessionTitlePadding\([\s\S]*?\btopicsReserve\b/);
  assert.match(indexSrc, /pinnedCount: \(\): number => this\.pinnedChatActions\(this\.phoneTop, this\.phoneParam\)\.length \+ \(this\.compactSwarmStatus \? 1 : 0\) \+ \(this\.compactPersonaMainMore\(\) \? 1 : 0\)/);

  // Merged compact Persona main chat across 1.0x, 1.3x, 1.45x font scales (no screen computer, New Chat + ••• rendered).
  for (const [phoneWidth, isCompactSlab] of [[346, true], [366, true], [412, false]]) {
    const gap = isCompactSlab ? 4 : 6;
    const horizontalPadding = isCompactSlab ? 10 : 16;
    for (const fontScale of [1.0, 1.3, 1.45]) {
      const action = phoneFormSize(44, 57.7, fontScale);
      const newBtn = 44; // PhoneStyle.bar
      const shortcutSize = Math.max(action, Tokens.touch);
      const shortcutGap = Math.max(gap, Tokens.spaceS);
      for (const pinnedCount of [0, 1]) {
        for (const topicsReserve of [0, isCompactSlab ? 38 : 44]) {
          const pad = agentLaunchLayout.compactSessionTitlePadding({
            action,
            gap,
            minTouch: Tokens.touch,
            minSpace: Tokens.spaceS,
            width: phoneWidth,
            horizontalPadding,
            pinnedCount,
            hasScreenAction: false,
            swarm: false,
            extraTrailingAction: newBtn,
            topicsReserve
          });
          const actualRenderedRight =
            (pinnedCount > 0 ? pinnedCount * shortcutSize + (pinnedCount - 1) * Tokens.spaceS + gap : 0) +
            (topicsReserve > 0 ? topicsReserve + gap : 0) +
            newBtn + gap + action;
          assert.ok(
            pad.right >= actualRenderedRight + gap,
            `merged title right pad ${pad.right} must clear rendered controls ${actualRenderedRight}+${gap} at w=${phoneWidth}, scale=${fontScale}, pinned=${pinnedCount}, topics=${topicsReserve}`
          );
          assert.ok(pad.left >= action + gap);
        }
      }
    }
  }

  // Peer-segment Persona main chat: ShellPhoneNavigation pinnedCount reserves ••• alongside New Chat at 1.0x / 1.3x / 1.45x.
  const phoneNavSrc = readEts('models/ShellPhoneNavigation.ets');
  const PhoneNavSub = extractMethods(
    phoneNavSrc,
    ['peerActionSize', 'compactChromeGap', 'compactBarHorizontalPadding', 'peerTrailingChromeWidth', 'peerSegmentFitsCentered', 'peerSegmentWidth'],
    { PhoneStyle: { formSize: phoneFormSize }, Tokens }
  );
  for (const [phoneWidth, isCompactSlab] of [[346, true], [366, true], [412, false]]) {
    for (const fontScale of [1.0, 1.3, 1.45]) {
      const nav = Object.assign(new PhoneNavSub(), {
        phoneWidth,
        compactPeerIndex: () => 0,
        hasCompactTopicsBadge: () => false,
        host: {
          environment: { isCompactSlab, fontScale },
          phonePeer: () => true,
          phoneTop: () => 'conversation',
          pinnedCount: () => 1 // +1 for compactPersonaMainMore()
        }
      });
      const action = nav.peerActionSize();
      const gap = nav.compactChromeGap();
      const pad = foldChrome.resolveCompactPeerSegmentPadding(
        nav.peerSegmentFitsCentered(),
        action,
        gap,
        nav.peerTrailingChromeWidth()
      );
      const renderedTrailing = action + gap + action; // [New Chat] + gap + [•••]
      const segTotalWidth = nav.peerSegmentWidth() * 2 + 8;
      const innerWidth = phoneWidth - nav.compactBarHorizontalPadding() * 2;
      assert.ok(nav.peerTrailingChromeWidth() >= renderedTrailing + gap, `w=${phoneWidth} scale=${fontScale}`);
      assert.ok(pad.left + segTotalWidth + Math.max(pad.right, renderedTrailing) <= innerWidth + 1, `no overlap at w=${phoneWidth} scale=${fontScale}`);
    }
  }

  // PhoneSessionHeading has no dropdown chevron or outer menu; TabBarCount tokens stay opaque; chat.title.more literal ID unique.
  const headingSrc = readEts('components/PhoneSessionHeading.ets');
  assert.doesNotMatch(headingSrc.slice(headingSrc.indexOf('  build()')), /Symbols\.down|bindMenu\(/);
  for (const locale of ['base', 'dark']) {
    const colors = Object.fromEntries(readJson(`${locale}/element/color.json`).color.map((c) => [c.name, c.value]));
    assert.equal(colors['persona_tab_bar_badge'], '#D93025', locale);
    assert.equal(colors['persona_tab_bar_badge_ink'], '#FFFFFF', locale);
  }
  const dupReport = JSON.parse(execFileSync('python3', ['-IB', '-c', `
import json, sys
sys.path.insert(0, '.')
from shell_boundaries import ROOT, ETS, native, runtime_inventory
src = native.Source((ROOT / ETS / 'pages/Index.ets').read_text(encoding='utf-8'), 'ets')
ids, _ = runtime_inventory(src)
print(json.dumps({k: v for k, v in sorted(ids.items()) if v > 1}))
`], { cwd: new URL('../scripts/', import.meta.url), encoding: 'utf8' }));
  assert.equal(dupReport['chat.title.more'], undefined, `duplicate chat.title.more literal IDs: ${JSON.stringify(dupReport)}`);
});

test('ComposerModelLabel & SessionComposerModeChip reactively refresh Dark↔Light ink and wrap menus in SystemThemeScope (#45404)', () => {
  const labelSrc = readEts('components/ComposerModelLabel.ets');
  const chipSrc = readEts('components/SessionComposerModeChip.ets');

  assert.match(labelSrc, /@Param dark\?: boolean = undefined;/);
  assert.match(labelSrc, /@Local private env: NativeEnvironment = nativeEnvironment;/);
  assert.match(labelSrc, /@Computed get resolvedDark\(\): boolean \{\s*return resolveComposerModelAppearance\(this\.dark, this\.env\.dark\);/);
  assert.match(labelSrc, /ForEach\(\[this\.resolvedDark\],[\s\S]*?\(isDark: boolean\) => isDark \? 'dark' : 'light'\)/);
  assert.match(labelSrc, /\.fontColor\(Colors\.ink\)/);
  assert.match(labelSrc, /\.fontColor\(Colors\.secondary\)/);
  assert.doesNotMatch(labelSrc, /#[0-9A-Fa-f]{6,8}\b/, 'ComposerModelLabel must use semantic tokens, not hardcoded hex');

  const lightColors = Object.fromEntries(readJson('base/element/color.json').color.map((c) => [c.name, c.value]));
  const darkColors = Object.fromEntries(readJson('dark/element/color.json').color.map((c) => [c.name, c.value]));
  assert.equal(lightColors['persona_ink'], '#19191D');
  assert.equal(lightColors['persona_secondary'], '#62636C');
  assert.equal(darkColors['persona_ink'], '#F5F5F7');
  assert.equal(darkColors['persona_secondary'], '#ACACB3');

  assert.match(chipSrc, /import \{ SystemThemeScope \} from '\.\.\/design\/ThemeScope';/);
  assert.match(chipSrc, /@Local private env: NativeEnvironment = nativeEnvironment;/);
  assert.match(chipSrc, /ComposerModelLabel\(\{ compact: this\.compact, name: this\.modelLabel\(\), effort: this\.level\(this\.modes\.currentEffort\(this\.model\)\), dark: this\.env\.dark \}\)/);
  assert.match(chipSrc, /@Builder menu\(\) \{\s*SystemThemeScope\(\) \{\s*Menu\(\) \{/);
  assert.match(chipSrc, /@Builder permissions\(\) \{\s*SystemThemeScope\(\) \{\s*Menu\(\) \{/);
  assert.doesNotMatch(chipSrc, /#[0-9A-Fa-f]{6,8}\b/, 'SessionComposerModeChip must have zero hardcoded hex literals');

  let lastKey = null;
  let remounts = 0;
  const render = (explicitDark, envDark) => {
    const resolvedDark = foldChrome.resolveComposerModelAppearance(explicitDark, envDark);
    const key = resolvedDark ? 'dark' : 'light';
    if (key !== lastKey) {
      remounts++;
      lastKey = key;
    }
    return {
      key,
      ink: resolvedDark ? darkColors['persona_ink'] : lightColors['persona_ink'],
      secondary: resolvedDark ? darkColors['persona_secondary'] : lightColors['persona_secondary']
    };
  };

  assert.equal(render(true, true).ink, '#F5F5F7');
  assert.equal(remounts, 1);
  // Hub push without appearance change must not remount or close open menu.
  assert.equal(render(true, true).ink, '#F5F5F7');
  assert.equal(remounts, 1);
  // Live Dark -> Light transition refreshes ink to light tokens.
  const light = render(false, false);
  assert.equal(remounts, 2);
  assert.equal(light.ink, '#19191D');
  assert.equal(light.secondary, '#62636C');
});
