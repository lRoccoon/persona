import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const ETS_ROOT = new URL('../entry/src/main/ets/', import.meta.url);
const RES_ROOT = new URL('../entry/src/main/resources/', import.meta.url);

const readEts = (rel) => readFileSync(new URL(rel, ETS_ROOT), 'utf8');
const readJson = (rel) => JSON.parse(readFileSync(new URL(rel, RES_ROOT), 'utf8'));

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

test('R4-1: Fleet Pulse counter tiles keep Needs you / Working / Unread aligned on one auto-fit line at 1.0x and 1.3x', () => {
  const inspector = readEts('components/FoldInspectorPanel.ets');
  const pulseStart = inspector.indexOf('@Builder pulseCounterTile(');
  const pulseEnd = inspector.indexOf('@Builder workbenchSegment(', pulseStart);
  assert.ok(pulseStart > 0 && pulseEnd > pulseStart);
  const pulse = inspector.slice(pulseStart, pulseEnd);

  assert.match(pulse, /\.minFontSize\('9\.5vp'\)/);
  assert.match(pulse, /\.maxFontSize\(Tokens\.cappedFontVp\('label', this\.env\.fontScale, this\.isCompactPane\)\)/);
  assert.match(pulse, /\.textAlign\(TextAlign\.Center\)\s+\.maxLines\(1\)/);
  assert.match(pulse, /\.padding\(\{\s*left:\s*4,\s*right:\s*4,\s*top:\s*10,\s*bottom:\s*10\s*\}\)/);
});

test('R4-2: Tokens.composerNarrowActions = 244 keeps Mate X7 Book Mode (250.2vp) composer actions on one row while wrapping <244vp', () => {
  const tokensSrc = readEts('design/Tokens.ets');
  const Tokens = new Function(
    'return ' + stripTypeScriptTypes(tokensSrc.slice(tokensSrc.indexOf('export class Tokens')).replace('export class ', 'class '))
  )();
  assert.equal(Tokens.composerNarrowActions, 244);

  const dockSrc = readEts('models/ConversationDecisionDockModel.ets');
  assert.match(dockSrc, /if \(this\.composerWidth < Tokens\.composerNarrowActions\) return true;/);
  assert.match(dockSrc, /const minMiddle = !this\.orderedComposerTools\.length && this\.composerPinned\('core\/composer\.model'\)\s*\?\s*Tokens\.touch\s*:\s*Tokens\.page;/);
  assert.match(dockSrc, /return this\.expandedComposer\(\) && middle \* this\.composerWidth \/ this\.composerColumns\(\) < minMiddle;/);
  assert.equal(250.2 < Tokens.composerNarrowActions, false, 'Mate X7 Book Mode inner composerWidth (250.2vp) stays single-row when middle >= Tokens.touch');
  assert.equal(242 < Tokens.composerNarrowActions, true, 'sub-244vp narrow viewports still wrap vertically');
});

test('R4-3: Colors.secondarySymbol(dark) matches base/dark persona_secondary verbatim, passes WCAG AA >= 4.5:1, and drives all FoldInspectorPanel, OverviewPage & SessionComposerModeChip secondary SymbolGlyphs', () => {
  const colorsSrc = readEts('design/Colors.ets');
  const lightColors = Object.fromEntries(readJson('base/element/color.json').color.map((c) => [c.name, c.value]));
  const darkColors = Object.fromEntries(readJson('dark/element/color.json').color.map((c) => [c.name, c.value]));

  const m = colorsSrc.match(/secondarySymbol\(dark: boolean\): ResourceColor \{\s*return dark \? '(#[0-9A-Fa-f]{6})' : '(#[0-9A-Fa-f]{6})';\s*\}/);
  assert.ok(m, 'Colors.secondarySymbol(dark) helper must exist in design/Colors.ets');
  const [, darkHex, lightHex] = m;
  assert.equal(darkHex.toUpperCase(), darkColors['persona_secondary'].toUpperCase());
  assert.equal(lightHex.toUpperCase(), lightColors['persona_secondary'].toUpperCase());

  // WCAG AA >= 4.5:1 on both persona_control and persona_surface in Light & Dark OLED
  for (const [label, fg, bg] of [
    ['Dark glyph on control', darkHex, darkColors['persona_control']],
    ['Dark glyph on surface', darkHex, darkColors['persona_surface']],
    ['Light glyph on control', lightHex, lightColors['persona_control']],
    ['Light glyph on surface', lightHex, lightColors['persona_surface']]
  ]) {
    const ratio = contrastRatio(fg, bg);
    assert.ok(ratio >= 4.5, `${label} contrast ${ratio.toFixed(2)}:1 must be >= 4.5:1`);
  }

  const inspector = readEts('components/FoldInspectorPanel.ets');
  assert.doesNotMatch(inspector, /SymbolGlyph\([^)]+\)[\s\S]{0,120}\.fontColor\(\[[^\]]*Colors\.secondary\b(?!Symbol)/,
    'FoldInspectorPanel must not pass static Colors.secondary directly to SymbolGlyph');
  assert.ok((inspector.match(/Colors\.secondarySymbol\(this\.env\.dark\)/g) || []).length >= 5,
    'FoldInspectorPanel relay prev/next, Fleet Pulse chevron, Token Usage chevron, and close X must use Colors.secondarySymbol');

  const overview = readEts('components/OverviewPage.ets');
  assert.doesNotMatch(overview, /SymbolGlyph\([^)]+\)[\s\S]{0,120}\.fontColor\(\[[^\]]*Colors\.secondary\b(?!Symbol)/,
    'OverviewPage must not pass static Colors.secondary directly to SymbolGlyph');

  const modeChip = readEts('components/SessionComposerModeChip.ets');
  assert.doesNotMatch(modeChip, /SymbolGlyph\([^)]+\)[\s\S]{0,120}\.fontColor\(\[[^\]]*Colors\.secondary\b(?!Symbol)/,
    'SessionComposerModeChip must not pass static Colors.secondary directly to SymbolGlyph');
});

function compositeOver(fgHex, bgHex) {
  const clean = fgHex.replace('#', '');
  const a = clean.length === 8 ? parseInt(clean.slice(0, 2), 16) / 255 : 1;
  const frgb = clean.length === 8 ? clean.slice(2) : clean;
  const brgb = bgHex.replace('#', '').slice(-6);
  const out = [0, 2, 4].map((o) => {
    const f = parseInt(frgb.slice(o, o + 2), 16);
    const b = parseInt(brgb.slice(o, o + 2), 16);
    return Math.round(f * a + b * (1 - a)).toString(16).padStart(2, '0');
  });
  return '#' + out.join('');
}

test('R5-1 & R5-2: Fleet Pulse session rows lead with flexShrink(0) status using contrast-safe Colors.secondary before truncatable machine name, and Resources CPU/MEM labels align progress tracks', () => {
  const inspector = readEts('components/FoldInspectorPanel.ets');
  const fleetStart = inspector.indexOf('@Builder fleetPulseCard()');
  const fleetEnd = inspector.indexOf('@Builder xiaoYiChip()', fleetStart);
  assert.ok(fleetStart > 0 && fleetEnd > fleetStart);
  const fleet = inspector.slice(fleetStart, fleetEnd);

  assert.match(
    fleet,
    /Row\(\{\s*space:\s*Tokens\.spaceXs\s*\}\)\s*\{\s*Text\(tr\(this\.stateLabelKey\(this\.normalizedRowState\(row\)\)\)\)[\s\S]{0,520}\.fontColor\(Colors\.secondary\)[\s\S]{0,80}\.flexShrink\(0\)[\s\S]{0,200}Text\('· ' \+ \(this\.model\.machineName\(row\.machine\) \|\| row\.machine\)\)[\s\S]{0,420}\.textOverflow\(\{\s*overflow:\s*TextOverflow\.Ellipsis\s*\}\)\s*\.layoutWeight\(1\)/,
    'Fleet Pulse row subtitle must pin status first with flexShrink(0) and contrast-safe Colors.secondary before ellipsized machine name'
  );

  // Verify composited WCAG AA >= 4.5:1 across Glass, Light Clay (#F2F2F2) and Dark OLED
  const lightColors = Object.fromEntries(readJson('base/element/color.json').color.map((c) => [c.name, c.value]));
  const darkColors = Object.fromEntries(readJson('dark/element/color.json').color.map((c) => [c.name, c.value]));
  for (const [label, fg, bg] of [
    ['Light Glass control', lightColors['persona_secondary'], lightColors['persona_control']],
    ['Light Glass needsWash', lightColors['persona_secondary'], compositeOver(lightColors['persona_needs_wash'], lightColors['persona_surface'])],
    ['Light Clay needsWash', lightColors['persona_secondary'], compositeOver(lightColors['persona_needs_wash'], '#F2F2F2')],
    ['Dark OLED control', darkColors['persona_secondary'], darkColors['persona_control']],
    ['Dark OLED needsWash', darkColors['persona_secondary'], compositeOver(darkColors['persona_needs_wash'], darkColors['persona_surface'])]
  ]) {
    const ratio = contrastRatio(fg, bg);
    assert.ok(ratio >= 4.5, `${label} contrast ${ratio.toFixed(2)}:1 must be >= 4.5:1`);
  }

  const resources = readEts('components/ResourcesPage.ets');
  assert.match(resources, /Text\('CPU'\)[^\n]*\.constraintSize\(\{\s*minWidth:\s*30\s*\}\)\.flexShrink\(0\)/);
  assert.match(resources, /Text\('MEM'\)[^\n]*\.constraintSize\(\{\s*minWidth:\s*30\s*\}\)\.flexShrink\(0\)/);
});
