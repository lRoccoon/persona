import assert from 'node:assert/strict';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const ETS_DIR = resolve(ROOT, 'entry/src/main/ets');

function collectSourceFiles(dir) {
  const out = [];
  for (const name of readdirSync(dir)) {
    const full = join(dir, name);
    const st = statSync(full);
    if (st.isDirectory()) {
      out.push(...collectSourceFiles(full));
    } else if (name.endsWith('.ets') || name.endsWith('.ts')) {
      out.push(full);
    }
  }
  return out.sort();
}

const REGEX_PREFIX_KEYWORDS = new Set([
  'return', 'case', 'throw', 'in', 'of', 'typeof', 'void', 'delete',
  'yield', 'await', 'new', 'else', 'do', 'instanceof'
]);

function canStartRegex(tokens) {
  if (tokens.length === 0) return true;
  const prev = tokens[tokens.length - 1].value;
  if (prev === ')' || prev === ']' || prev === '<str>' || prev === '<tpl>' || prev === '<regex>' || prev === '++' || prev === '--') {
    return false;
  }
  if (/^[A-Za-z0-9_$]+$/.test(prev)) {
    return REGEX_PREFIX_KEYWORDS.has(prev);
  }
  return true;
}

/**
 * Tokenizes ArkTS/TS source while stripping comments, strings, regex literals,
 * and template literal text (while continuing to tokenize embedded `${...}`
 * expressions) so ArkUI `.overlay(` modifier chains (preceded by `)` or `}`)
 * are separated cleanly from ordinary state-machine methods like
 * `this.readingHeader.overlay(...)` or `this.state.overlay(...)`.
 */
function tokenizeWithoutTrivia(source) {
  const tokens = [];
  const templateBraceDepths = [];
  let i = 0;
  let line = 1;
  const n = source.length;

  function scanTemplateBody(startLine) {
    while (i < n) {
      const c = source[i];
      if (c === '\\') {
        if (source[i + 1] === '\n') line += 1;
        i += 2;
        continue;
      }
      if (c === '`') {
        i += 1;
        tokens.push({ value: '<tpl>', line: startLine });
        return;
      }
      if (c === '$' && source[i + 1] === '{') {
        i += 2;
        tokens.push({ value: '<tpl_head>', line: startLine });
        templateBraceDepths.push(0);
        return;
      }
      if (c === '\n') line += 1;
      i += 1;
    }
    tokens.push({ value: '<tpl>', line: startLine });
  }

  while (i < n) {
    const ch = source[i];
    if (ch === '\n') {
      line += 1;
      i += 1;
      continue;
    }
    if (ch === ' ' || ch === '\t' || ch === '\r') {
      i += 1;
      continue;
    }
    if (ch === '/' && source[i + 1] === '/') {
      i += 2;
      while (i < n && source[i] !== '\n') i += 1;
      continue;
    }
    if (ch === '/' && source[i + 1] === '*') {
      i += 2;
      while (i < n && !(source[i] === '*' && source[i + 1] === '/')) {
        if (source[i] === '\n') line += 1;
        i += 1;
      }
      i += 2;
      continue;
    }
    if (ch === '/' && canStartRegex(tokens)) {
      const startLine = line;
      i += 1;
      let inClass = false;
      while (i < n && source[i] !== '\n') {
        const c = source[i];
        if (c === '\\') {
          i += 2;
          continue;
        }
        if (c === '[') {
          inClass = true;
          i += 1;
          continue;
        }
        if (c === ']') {
          inClass = false;
          i += 1;
          continue;
        }
        if (c === '/' && !inClass) {
          i += 1;
          while (i < n && /[a-z]/i.test(source[i])) i += 1;
          break;
        }
        i += 1;
      }
      tokens.push({ value: '<regex>', line: startLine });
      continue;
    }
    if (ch === '\'' || ch === '"') {
      const quote = ch;
      const startLine = line;
      i += 1;
      while (i < n && source[i] !== quote) {
        if (source[i] === '\\') {
          if (source[i + 1] === '\n') line += 1;
          i += 2;
          continue;
        }
        if (source[i] === '\n') line += 1;
        i += 1;
      }
      i += 1;
      tokens.push({ value: '<str>', line: startLine });
      continue;
    }
    if (ch === '`') {
      const startLine = line;
      i += 1;
      scanTemplateBody(startLine);
      continue;
    }
    if (ch === '{' && templateBraceDepths.length > 0) {
      templateBraceDepths[templateBraceDepths.length - 1] += 1;
      tokens.push({ value: '{', line });
      i += 1;
      continue;
    }
    if (ch === '}' && templateBraceDepths.length > 0) {
      const top = templateBraceDepths[templateBraceDepths.length - 1];
      if (top === 0) {
        templateBraceDepths.pop();
        i += 1;
        scanTemplateBody(line);
        continue;
      }
      templateBraceDepths[templateBraceDepths.length - 1] = top - 1;
      tokens.push({ value: '}', line });
      i += 1;
      continue;
    }
    if (ch === '?' && source[i + 1] === '.') {
      tokens.push({ value: '?.', line });
      i += 2;
      continue;
    }
    if ((ch === '+' && source[i + 1] === '+') || (ch === '-' && source[i + 1] === '-')) {
      tokens.push({ value: source.slice(i, i + 2), line });
      i += 2;
      continue;
    }
    if (/[A-Za-z0-9_$]/.test(ch)) {
      const start = i;
      while (i < n && /[A-Za-z0-9_$]/.test(source[i])) i += 1;
      tokens.push({ value: source.slice(start, i), line });
      continue;
    }
    tokens.push({ value: ch, line });
    i += 1;
  }
  return tokens;
}

const ALLOWED_METHOD_RECEIVERS = new Set(['readingHeader', 'agentReadingHeader', 'state']);

function findOverlayUsages(source, rel) {
  const modifierViolations = [];
  const unexpectedMethodCalls = [];
  const tokens = tokenizeWithoutTrivia(source);
  for (let i = 1; i + 2 < tokens.length; i += 1) {
    const dot = tokens[i];
    if (dot.value !== '.' && dot.value !== '?.') continue;
    if (tokens[i + 1].value !== 'overlay' || tokens[i + 2].value !== '(') continue;
    const prev = tokens[i - 1];
    if (prev.value === ')' || prev.value === '}') {
      modifierViolations.push(`${rel}:${dot.line}`);
    } else if (!ALLOWED_METHOD_RECEIVERS.has(prev.value)) {
      unexpectedMethodCalls.push(`${rel}:${dot.line} (${prev.value}${dot.value}overlay)`);
    }
  }
  return { modifierViolations, unexpectedMethodCalls };
}

test('Zero ArkUI .overlay() modifier calls remain anywhere under harmony/entry/src/main/ets/', () => {
  const files = collectSourceFiles(ETS_DIR);
  assert.ok(files.length > 50, `expected > 50 source files under ${ETS_DIR}, got ${files.length}`);

  const modifierViolations = [];
  const unexpectedMethodCalls = [];

  for (const file of files) {
    const rel = relative(ETS_DIR, file).replace(/\\/g, '/');
    const src = readFileSync(file, 'utf8');
    const result = findOverlayUsages(src, rel);
    modifierViolations.push(...result.modifierViolations);
    unexpectedMethodCalls.push(...result.unexpectedMethodCalls);
  }

  assert.deepEqual(
    modifierViolations,
    [],
    `ArkUI .overlay() swallows touches on HarmonyOS 7 API 26 — replace with Stack + HitTestMode.None: ${modifierViolations.join(', ')}`
  );
  assert.deepEqual(
    unexpectedMethodCalls,
    [],
    `Unexpected non-allowlisted .overlay() calls found: ${unexpectedMethodCalls.join(', ')}`
  );
});

test('tokenizer handles regex literals with quotes and template ${...} expressions without false negatives', () => {
  const sample = [
    'const re = /[\'"]\\.overlay\\(/g;',
    'const ignored = `Row().overlay(fake) ${this.readingHeader?.overlay("a", "b", false)}`;',
    'const caughtInTemplate = `${Row() {}.overlay(this.rim())}`;',
    'Button() {}.overlay(this.bad())'
  ].join('\n');
  const { modifierViolations, unexpectedMethodCalls } = findOverlayUsages(sample, 'Synthetic.ets');
  assert.deepEqual(modifierViolations, ['Synthetic.ets:3', 'Synthetic.ets:4']);
  assert.deepEqual(unexpectedMethodCalls, []);
});

test('EdgeFadeScroller and HorizontalEdgeFadeOverlay use safe Stack + explicit numeric overlayHeight + HitTestMode.None', () => {
  const src = readFileSync(resolve(ETS_DIR, 'components/EdgeFade.ets'), 'utf8');

  assert.match(src, /Stack\(\{\s*alignContent:\s*Alignment\.Center\s*\}\)\s*\{\s*Scroll\(this\.scroller\)/);
  assert.match(src, /if \(this\.edgeMetrics\.active && this\.viewportHeight > 0\)\s*\{\s*HorizontalEdgeFadeOverlay\(/);
  assert.match(src, /overlayHeight:\s*this\.viewportHeight/);
  assert.doesNotMatch(src, /\.height\([^)]*['"]100%['"]\)/, 'HorizontalEdgeFadeOverlay must never use .height("100%") inside an auto-height Stack');

  // Root Row, leading/trailing fade caps, and Blank spacer all carry HitTestMode.None + accessibilityLevel("no")
  const hitTestMatches = src.match(/\.hitTestBehavior\(HitTestMode\.None\)/g) || [];
  assert.ok(hitTestMatches.length >= 5, `expected >= 5 HitTestMode.None modifiers in EdgeFade.ets, found ${hitTestMatches.length}`);
  const a11yMatches = src.match(/\.accessibilityLevel\('no'\)/g) || [];
  assert.ok(a11yMatches.length >= 5, `expected >= 5 accessibilityLevel('no') modifiers in EdgeFade.ets, found ${a11yMatches.length}`);
});

test('InboxWorkspacePage uses Stack + HitTestMode.None overlays for status choice bar and inbox bottom scrim', () => {
  const src = readFileSync(resolve(ETS_DIR, 'components/InboxWorkspacePage.ets'), 'utf8');

  const choiceBarStart = src.indexOf('@Builder choiceBar()');
  const choiceBarEnd = src.indexOf('private chipTouchRegion()');
  assert.ok(choiceBarStart > 0 && choiceBarEnd > choiceBarStart, 'choiceBar block not found');
  const choiceBar = src.slice(choiceBarStart, choiceBarEnd);
  assert.match(choiceBar, /Stack\(\{\s*alignContent:\s*Alignment\.Center\s*\}\)\s*\{\s*Scroll\(this\.choiceScroller\)/);
  assert.match(choiceBar, /this\.choiceEdgeOverlay\(\)/);
  assert.match(choiceBar, /\.layoutWeight\(1\)\.height\(Math\.max\(44,\s*PhoneStyle\.sidebarMetric\(44,\s*this\.environment\.fontScale\)\)\)/);
  assert.doesNotMatch(choiceBar, /\.overlay\(/);

  // Inbox list Refresh + inboxBottomScrim wrapped in Stack({ alignContent: Alignment.Bottom })
  assert.match(src, /Stack\(\{\s*alignContent:\s*Alignment\.Bottom\s*\}\)\s*\{\s*Refresh\(\{\s*refreshing:\s*\$\$this\.refreshing\s*\}\)/);
  assert.match(src, /this\.inboxBottomScrim\(\)\s*\}\.layoutWeight\(1\)\.width\('100%'\)\.margin\(\{top:4\}\)/);

  const scrimStart = src.indexOf('@Builder inboxBottomScrim()');
  assert.ok(scrimStart > 0, 'inboxBottomScrim builder not found');
  const scrimBlock = src.slice(scrimStart, scrimStart + 320);
  assert.match(scrimBlock, /SmoothstepScrim\(/);
  assert.match(scrimBlock, /scrimHeight:\s*24/);
  assert.match(scrimBlock, /solidFraction:\s*0\.2\b/);
});

test('ProjectsPage keeps GridCol direct under GridRow with shrink-safe stretch-pinned spaceFooter, and CraftSpecularTopRim has explicit 1vp height', () => {
  const projects = readFileSync(resolve(ETS_DIR, 'components/ProjectsPage.ets'), 'utf8');

  // Shrink-safe stretch tracking + bounded map cleanup
  assert.match(projects, /@Local private spaceCardStretchRevision:\s*number\s*=\s*0;/);
  assert.match(projects, /@Monitor\('detailSessions'\)\s*private pruneSpaceCardHeights\(\):\s*void/);
  assert.match(projects, /private recordSpaceCardHeight\(key:\s*string,\s*isGridCol:\s*boolean,\s*height:\s*number,\s*borderWidth:\s*number\s*=\s*0\):\s*void/);
  assert.match(projects, /Math\.max\(0,\s*gridH\s*-\s*insetH\s*-\s*colH\)/);
  assert.match(projects, /private spaceCardFooterOffset\(key:\s*string\):\s*number\s*\{\s*void this\.spaceCardStretchRevision;/);
  assert.match(projects, /aboutToDisappear\(\):\s*void\s*\{[\s\S]*?this\.clearSpaceCardHeights\(\);/);

  const cardStart = projects.indexOf('@Builder spaceFooter(');
  const cardEnd = projects.indexOf('@Builder sessions()');
  assert.ok(cardStart > 0 && cardEnd > cardStart, 'spaceCard block not found');
  const cardBlock = projects.slice(cardStart, cardEnd);
  assert.match(cardBlock, /GridCol\(\{span:1\}\)\s*\{\s*Stack\(\{alignContent:Alignment\.BottomStart\}\)\s*\{\s*Column\(/);
  assert.match(cardBlock, /\.translate\(\{\s*y:\s*this\.spaceCardFooterOffset\(agent\.row\.key\(\)\)\s*\}\)/);
  assert.match(cardBlock, /this\.spaceFooter\(agent\)\s*\}\.width\('100%'\)\.clip\(false\)/);
  assert.match(cardBlock, /\.align\(Alignment\.TopStart\)/);
  assert.match(cardBlock, /\.onAreaChange\(\(_old:\s*Area,\s*area:\s*Area\)\s*=>\s*this\.recordSpaceCardHeight\(agent\.row\.key\(\),\s*false,\s*Number\(area\.height\)\)\)/);
  assert.match(cardBlock, /\.onAreaChange\(\(_old:\s*Area,\s*area:\s*Area\)\s*=>\s*this\.recordSpaceCardHeight\(agent\.row\.key\(\),\s*true,\s*Number\(area\.height\),\s*this\.spaceCardBorderWidth\(agent\)\)\)/);
  assert.match(cardBlock, /\.hitTestBehavior\(HitTestMode\.None\)[\s\S]{0,60}\.accessibilityLevel\('no'\)/);
  assert.match(cardBlock, /\.onClick\(\(\) => this\.openSpaceCard\(treeKey,agent\.row\.key\(\)\)\)\.id\('projects\.session'\)/);

  const phoneStyle = readFileSync(resolve(ETS_DIR, 'design/PhoneStyle.ets'), 'utf8');
  const rimStart = phoneStyle.indexOf('export struct CraftSpecularTopRim');
  const rimEnd = phoneStyle.indexOf('export struct PhoneSectionTitle', rimStart);
  assert.ok(rimStart > 0 && rimEnd > rimStart, 'CraftSpecularTopRim not found');
  const rimBlock = phoneStyle.slice(rimStart, rimEnd);
  assert.match(rimBlock, /\.width\('100%'\)\s*\.height\(1\)\s*\.padding\(/);
  assert.match(rimBlock, /\.hitTestBehavior\(HitTestMode\.None\)\s*\.accessibilityLevel\('no'\)/);
});
