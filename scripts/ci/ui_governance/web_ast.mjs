import { createHash } from "node:crypto";
import { createInterface } from "node:readline";
import { createRequire } from "node:module";
import { posix } from "node:path";

const [, , compiler, version] = process.argv;
const ts = createRequire(import.meta.url)(compiler);

// This parser is a pure function of the snapshot `files` map sent on each request. It must never read the working
// tree: CI runs a copy of this script from a temporary directory against Git blobs of two different trees, so a
// disk read would both miss seam modules and mix base/merged contents. All repo paths are posix-style.

const functionNode = node => ts.isFunctionDeclaration(node) || ts.isFunctionExpression(node) || ts.isArrowFunction(node);
const valueFunctionLike = node =>
  functionNode(node) || ts.isMethodDeclaration(node) ||
  ts.isGetAccessorDeclaration(node) || ts.isSetAccessorDeclaration(node) ||
  ts.isConstructorDeclaration(node);
const jsx = node => ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node);
const opening = node => node.openingElement ?? node;
const independent = name => /(?:Dialog|Modal|Form)$|^(form|dialog)$/.test(name);
const controls = new Set(["Button", "IconButton", "button", "MenuItem", "DropdownMenu.Item", "DropdownMenuItem"]);
const composerProjections = new Set([
  "resolveComposerLayout", "shellPlacements", "orderPlacementGroup", "fixedChatKeys",
  "projectPinnedComposerSavedPrompts", "projectComposerDraftTools", "projectUIPlacements",
  "useStatusControls", "wants",
  "projectConversationChrome", "panelActions", "composerPlacements.trailingActions.has", "toolbar.map",
]);
const branch = node => ts.isBinaryExpression(node) &&
  [ts.SyntaxKind.AmpersandAmpersandToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken].includes(node.operatorToken.kind);

function unwrap(node) {
  while (node && (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) ||
         ts.isSatisfiesExpression(node) || ts.isNonNullExpression(node) || ts.isJsxExpression(node))) node = node.expression;
  return node;
}

function bindsName(binding, name) {
  if (!binding) return false;
  if (ts.isIdentifier(binding)) return binding.text === name;
  if (ts.isObjectBindingPattern(binding) || ts.isArrayBindingPattern(binding)) {
    return binding.elements.some(element => !ts.isOmittedExpression(element) && bindsName(element.name, name));
  }
  return false;
}

function statementsBindName(statements, name) {
  for (const statement of statements) {
    if (ts.isVariableStatement(statement)) {
      if (statement.declarationList.declarations.some(decl => bindsName(decl.name, name))) return true;
    } else if ((ts.isFunctionDeclaration(statement) || ts.isClassDeclaration(statement) ||
                ts.isEnumDeclaration(statement)) && statement.name?.text === name) {
      return true;
    } else if (ts.isModuleDeclaration(statement) && ts.isIdentifier(statement.name) && statement.name.text === name) {
      return true;
    }
  }
  return false;
}

function hoistedVarBindsName(root, name) {
  let found = false;
  function scan(node) {
    if (found) return;
    if (node !== root && (valueFunctionLike(node) || ts.isClassLike(node))) return;
    if (ts.isVariableDeclarationList(node) && !(node.flags & ts.NodeFlags.BlockScoped)) {
      if (node.declarations.some(decl => bindsName(decl.name, name))) {
        found = true;
        return;
      }
    }
    ts.forEachChild(node, scan);
  }
  scan(root);
  return found;
}

// True when `local` is bound by a lexical or hoisted value declaration in an enclosing scope
// between `node` and the `SourceFile`, shadowing any file-level import of the same name.
function isShadowed(node, local) {
  const name = local.split(".")[0];
  if (!name) return false;
  for (let child = node, parent = node.parent; parent; child = parent, parent = parent.parent) {
    if (ts.isBlock(parent) || ts.isModuleBlock(parent) || ts.isSourceFile(parent)) {
      if (statementsBindName(parent.statements, name)) return true;
      if (ts.isSourceFile(parent) && hoistedVarBindsName(parent, name)) return true;
    } else if (ts.isCaseBlock(parent)) {
      if (parent.clauses.some(clause => statementsBindName(clause.statements, name))) return true;
    } else if (ts.isCatchClause(parent)) {
      if (parent.variableDeclaration && bindsName(parent.variableDeclaration.name, name)) return true;
    } else if ((ts.isForStatement(parent) || ts.isForInStatement(parent) || ts.isForOfStatement(parent)) &&
               parent.initializer && ts.isVariableDeclarationList(parent.initializer)) {
      if (parent.initializer.declarations.some(decl => bindsName(decl.name, name))) return true;
    } else if (valueFunctionLike(parent)) {
      if ((ts.isFunctionDeclaration(parent) || ts.isFunctionExpression(parent)) &&
          child !== parent.name && parent.name?.text === name) {
        return true;
      }
      if (parent.parameters?.some(param => bindsName(param.name, name))) return true;
      if (parent.body && ts.isBlock(parent.body) && hoistedVarBindsName(parent.body, name)) return true;
    } else if (ts.isClassLike(parent)) {
      if (child !== parent.name && parent.name?.text === name) return true;
    } else if (ts.isClassStaticBlockDeclaration(parent)) {
      if (hoistedVarBindsName(parent.body, name)) return true;
    } else if (ts.isModuleDeclaration(parent)) {
      if (child !== parent.name && ts.isIdentifier(parent.name) && parent.name.text === name) return true;
    }
  }
  return false;
}

function ref(node) {
  node = unwrap(node);
  if (!node) return "";
  if (ts.isIdentifier(node) || ts.isStringLiteralLike(node) || ts.isNumericLiteral(node)) return node.text;
  if ([ts.SyntaxKind.TrueKeyword, ts.SyntaxKind.FalseKeyword, ts.SyntaxKind.NullKeyword].includes(node.kind))
    return node.getText();
  if (ts.isPropertyAccessExpression(node)) return `${ref(node.expression)}.${node.name.text}`;
  return "";
}

function props(node) {
  const fields = ts.isObjectLiteralExpression(node) ? node.properties : opening(node).attributes.properties;
  return Object.fromEntries(fields.filter(field => field.name).map(field =>
    [field.name.text, unwrap(ts.isMethodDeclaration(field) ? field : field.initializer ?? field.name)]));
}

function key(fields, names) {
  for (const name of names) {
    const value = ref(fields[name]);
    if (value) return `${name}=${value}`;
  }
  return "";
}

function lazyImport(node, imports) {
  if (!ts.isCallExpression(node)) return;
  const callee = ref(node.expression);
  if (!/^(React\.)?lazy$/.test(callee) && imports[callee]?.[1] !== "lazy") return;
  let load = unwrap(node.arguments[0]?.body);
  let name = "default";
  if (load && ts.isCallExpression(load) && load.expression.name?.text === "then") {
    const result = unwrap(load.arguments[0]?.body);
    if (result && ts.isObjectLiteralExpression(result)) {
      name = props(result).default?.name?.text ?? name;
    } else if (result && ts.isPropertyAccessExpression(result) && ts.isIdentifier(result.expression)) {
      // `lazy(() => import("./Bar").then(m => m.Bar))`: the direct named-module return.
      name = result.name.text;
    }
    load = load.expression.expression;
  }
  if (load && ts.isCallExpression(load) && load.expression.kind === ts.SyntaxKind.ImportKeyword &&
      load.arguments[0] && ts.isStringLiteralLike(load.arguments[0])) return [load.arguments[0].text, name];
}

function bindings(source) {
  const imports = Object.create(null), exports = Object.create(null), stars = [], functions = new Map();
  function declare(name, value) {
    value = unwrap(value);
    if (!value) return;
    const lazy = lazyImport(value, imports);
    if (lazy) imports[name] = lazy;
    if (ts.isCallExpression(value) && /^(React\.)?(memo|forwardRef)$/.test(ref(value.expression))) {
      value = value.arguments[0];
      if (value && ts.isIdentifier(value)) exports[name] = [null, value.text];
    }
    if (value && functionNode(value) && value.body) functions.set(name, value);
  }
  for (const statement of source.statements) {
    const path = statement.moduleSpecifier?.text;
    if (ts.isImportDeclaration(statement)) {
      const clause = statement.importClause;
      if (clause?.name) imports[clause.name.text] = [path, "default"];
      for (const item of clause?.namedBindings?.elements ?? []) imports[item.name.text] = [path, (item.propertyName ?? item.name).text];
    } else if (ts.isExportDeclaration(statement)) {
      if (!statement.exportClause) stars.push(path);
      for (const item of statement.exportClause?.elements ?? []) exports[item.name.text] = [path, (item.propertyName ?? item.name).text];
    } else if (ts.isVariableStatement(statement)) {
      for (const item of statement.declarationList.declarations) declare(item.name.text, item.initializer);
    } else if (ts.isFunctionDeclaration(statement)) {
      const name = statement.name?.text ?? "default";
      declare(name, statement);
      if (statement.modifiers?.some(token => token.kind === ts.SyntaxKind.DefaultKeyword)) exports.default = [null, name];
    } else if (ts.isExportAssignment(statement)) {
      if (ts.isIdentifier(statement.expression)) exports.default = [null, statement.expression.text];
      else declare("default", statement.expression);
    }
  }
  return { imports, exports, stars, functions };
}

// Module-level `const VIEWS = { claude: ClaudeView, codex: CodexView } as const`: a const object literal whose every
// value is a component identifier. Only these tables are followed when a component is picked from one by key and
// rendered through a variable (see tableChoice in analyze); any other object literal stays plain data.
function componentTables(source) {
  const tables = new Map();
  for (const statement of source.statements) {
    if (!ts.isVariableStatement(statement) || !(statement.declarationList.flags & ts.NodeFlags.Const)) continue;
    for (const item of statement.declarationList.declarations) {
      const value = unwrap(item.initializer);
      if (!ts.isIdentifier(item.name) || !value || !ts.isObjectLiteralExpression(value) || !value.properties.length) continue;
      const members = value.properties.map(field => ts.isShorthandPropertyAssignment(field) ? field.name :
        ts.isPropertyAssignment(field) ? unwrap(field.initializer) : null);
      if (members.every(member => member && ts.isIdentifier(member) && /^[A-Z]/.test(member.text)))
        tables.set(item.name.text, [...new Set(members.map(member => member.text))]);
    }
  }
  return tables;
}

// --- Seam / contract alias resolution -------------------------------------------------------------
// Business views consume shell components through typed seams such as `const { ChatView } = useChatSurface()`
// (views/chat/chat-surface.tsx) or a registry accessor. The host guard must keep tracing the real host component so
// its control reachability stays sound. These helpers follow the static import/export chain from the seam to the
// defining module using ONLY the snapshot `files` map supplied for the current request; they never read disk or
// execute parsed code. A fresh binding cache is created per request so two snapshots analysed in one long-lived
// process (base then merged) can never share module contents.
function candidatePaths(fromRepoPath, spec) {
  const base = posix.normalize(posix.join(posix.dirname(fromRepoPath), spec));
  return [
    base,
    ...[".tsx", ".ts", ".jsx", ".js", ".mjs", ".cjs"].map((ext) => base + ext),
    ...[".tsx", ".ts", ".js", ".mjs"].map((ext) => posix.join(base, "index" + ext)),
  ];
}

function resolveModuleFile(files, fromRepoPath, spec, missing) {
  if (!spec || !spec.startsWith(".")) return null;
  const candidates = candidatePaths(fromRepoPath, spec);
  for (const candidate of candidates) {
    if (Object.prototype.hasOwnProperty.call(files, candidate)) return candidate;
  }
  // Report every probe so the caller can load the one module this snapshot actually contains.
  if (missing) for (const candidate of candidates) missing.add(candidate);
  return null;
}

// Follow an authoritative old->new move table (supplied via config) to a path's canonical
// destination. This is pure path metadata: it never reads disk and never chooses a tree, so a
// snapshot stays isolated even when the one Node process serves base and merged requests.
function canonicalPathWithRenames(repoPath, renames) {
  if (!repoPath) return repoPath;
  let current = posix.normalize(repoPath);
  if (!renames) return current;
  const seen = new Set();
  while (Object.prototype.hasOwnProperty.call(renames, current) && !seen.has(current)) {
    seen.add(current);
    current = posix.normalize(renames[current]);
  }
  return current;
}

// A seam alias resolved inside one snapshot and the catalog's container.path may spell the same
// managed module on opposite sides of a move (old path in the base tree, new path in the merge).
// Compare their canonical destinations so the supplied mounts are not dropped on either side.
function sameConfiguredHost(aliasPath, containerPath, renames) {
  if (!aliasPath || !containerPath) return false;
  const alias = posix.normalize(aliasPath);
  const container = posix.normalize(containerPath);
  if (alias === container) return true;
  if (!renames) return false;
  return canonicalPathWithRenames(alias, renames) === canonicalPathWithRenames(container, renames);
}

function moduleBindings(files, cache, repoPath) {
  if (cache.has(repoPath)) return cache.get(repoPath);
  let parsed = null;
  const text = files[repoPath];
  if (typeof text === "string") {
    const sf = ts.createSourceFile(repoPath, text, ts.ScriptTarget.Latest, true);
    parsed = bindings(sf);
  }
  cache.set(repoPath, parsed);
  return parsed;
}

function followBinding(files, cache, repoPath, name, depth = 0, missing = new Set()) {
  if (depth > 4 || !repoPath || !name) return null;
  const info = moduleBindings(files, cache, repoPath);
  if (!info) return repoPath;
  const imported = info.imports[name];
  if (imported) {
    const target = resolveModuleFile(files, repoPath, imported[0], missing);
    if (!target) return null;
    return followBinding(files, cache, target, imported[1] || name, depth + 1, missing) || target;
  }
  const exported = info.exports[name];
  if (exported && exported[0]) {
    const target = resolveModuleFile(files, repoPath, exported[0], missing);
    if (!target) return null;
    return followBinding(files, cache, target, exported[1] || name, depth + 1, missing) || target;
  }
  // The name is declared in this module (e.g. an exported function component): this file is the defining module.
  return repoPath;
}

/** Collect `const { ChatView: Renamed } = useChatSurface()` descriptors without touching the module graph.
 *  Returns local binding name -> { specifier of the hook module, exported member name }. */
function hookDescriptors(source, imports) {
  const descriptors = Object.create(null);
  const visit = (node) => {
    if (ts.isVariableDeclaration(node) && ts.isObjectBindingPattern(node.name) &&
        node.initializer && ts.isCallExpression(node.initializer)) {
      const callee = node.initializer.expression;
      const calleeName = ts.isIdentifier(callee) ? callee.text : null;
      const bound = calleeName ? imports[calleeName] : null;
      if (bound) {
        for (const element of node.name.elements) {
          if (!ts.isBindingElement(element)) continue;
          const local = element.name.getText(source);
          const exportedName = element.propertyName ? element.propertyName.getText(source) : local;
          descriptors[local] = { spec: bound[0], exportedName };
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return descriptors;
}

function scope(body, offers) {
  const values = new Map(), writes = new Map(), returns = [];
  let projected = false;
  function visit(node, guarded) {
    if (ts.isFunctionDeclaration(node) && node.name && node.body) values.set(node.name.text, node);
    if (functionNode(node) || jsx(node)) return;
    if (ts.isVariableDeclaration(node) && node.initializer) values.set(node.name.text, node.initializer);
    if (ts.isReturnStatement(node)) { returns.push([node.expression, guarded]); return; }
    if (ts.isIfStatement(node)) {
      visit(node.thenStatement, true);
      if (node.elseStatement) visit(node.elseStatement, true);
      return;
    }
    if (ts.isBlock(node)) {
      for (const statement of node.statements) {
        visit(statement, guarded);
        if (ts.isIfStatement(statement)) {
          const arm = statement.thenStatement;
          if (ts.isReturnStatement(arm) || (ts.isBlock(arm) && arm.statements.some(ts.isReturnStatement))) guarded = true;
        }
      }
      return;
    }
    if (branch(node)) { visit(node.right, true); return; }
    if (ts.isCallExpression(node) && ref(node.expression) === "resolveConversationHeaderPlacements" &&
        ref(node.arguments[1]) === offers) projected = true;
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
        ts.isIdentifier(node.left)) values.set(node.left.text, node.right);
    if (ts.isCallExpression(node) && ["push", "unshift"].includes(node.expression.name?.text)) {
      const name = ref(node.expression.expression);
      if (!writes.has(name)) writes.set(name, []);
      for (const arg of node.arguments) writes.get(name).push([arg, guarded]);
    }
    ts.forEachChild(node, child => visit(child, guarded));
  }
  if (ts.isBlock(body)) visit(body, false);
  else returns.push([body, false]);
  return { values, writes, returns, projected };
}

// Top-level string constants, e.g. `export const X = "core/x"`. Used to resolve
// a `data-ui-placement={X}` reference to its stable wire ID without executing code.
function stringConstants(source) {
  const constants = Object.create(null);
  for (const statement of source.statements) {
    if (!ts.isVariableStatement(statement)) continue;
    for (const item of statement.declarationList.declarations) {
      const value = unwrap(item.initializer);
      if (value && ts.isStringLiteralLike(value)) constants[item.name.text] = value.text;
    }
  }
  return constants;
}

// Generic typed placement binding: `const XPlacementBinding = { region, entries: { [ID]: { defaultVisibility } } }`.
// Returns the region/entry/default triples a trusted checker can correlate with the Go catalog.
function placementBindings(source, constants) {
  const out = [];
  for (const statement of source.statements) {
    if (!ts.isVariableStatement(statement)) continue;
    for (const item of statement.declarationList.declarations) {
      if (!/PlacementBinding$/.test(item.name.text)) continue;
      const value = unwrap(item.initializer);
      if (!value || !ts.isObjectLiteralExpression(value)) continue;
      const fields = props(value);
      const regionRef = fields.region;
      const region = regionRef ? (ts.isStringLiteralLike(regionRef) ? regionRef.text : constants[ref(regionRef)] || "") : "";
      const entriesField = fields.entries;
      if (!entriesField || !ts.isObjectLiteralExpression(entriesField)) continue;
      const entries = [];
      for (const member of entriesField.properties) {
        if (!ts.isPropertyAssignment(member)) continue;
        const keyNode = member.name;
        let entryId = "";
        let entryConst = "";
        if (ts.isStringLiteralLike(keyNode)) entryId = keyNode.text;
        else if (ts.isIdentifier(keyNode) || ts.isComputedPropertyName(keyNode)) {
          const name = ts.isComputedPropertyName(keyNode) ? ref(keyNode.expression) : keyNode.text;
          entryConst = name;
          entryId = constants[name] || "";
        }
        const body = unwrap(member.initializer);
        let defaultVisibility = "";
        if (body && ts.isObjectLiteralExpression(body)) {
          const dv = props(body).defaultVisibility;
          if (dv) defaultVisibility = ts.isStringLiteralLike(dv) ? dv.text : ref(dv);
        }
        if (entryId) entries.push({ entry: entryId, const: entryConst, defaultVisibility });
      }
      if (region && entries.length) out.push({ name: item.name.text, region, entries });
    }
  }
  return out;
}

// Map each returned projection field to the entry constant whose visibility drives it.
// Matches the conservative shape `{ field: vis.get(ENTRY_CONST) !== "hidden" }` and
// direct boolean returns; anything less specific yields no claim (fail closed).
// Also returns the set of project* builder names found in the module.
function projectionGates(source) {
  const gates = Object.create(null);
  const builders = new Set();
  function scan(fn, name) {
    if (!fn || !fn.body) return;
    if (name) builders.add(name);
    for (const ret of fn.body.statements) {
      if (!ts.isReturnStatement(ret) || !ret.expression || !ts.isObjectLiteralExpression(ret.expression)) continue;
      for (const member of ret.expression.properties) {
        if (!ts.isPropertyAssignment(member) || !member.name.text) continue;
        const entryConst = visibilityEntryConst(unwrap(member.initializer));
        if (entryConst) gates[member.name.text] = entryConst;
      }
    }
  }
  for (const statement of source.statements) {
    if (ts.isFunctionDeclaration(statement) && /^project/.test(statement.name?.text || "")) {
      scan(statement, statement.name.text);
    } else if (ts.isVariableStatement(statement)) {
      for (const item of statement.declarationList.declarations) {
        if (!/^project/.test(item.name.text)) continue;
        const init = unwrap(item.initializer);
        if (init && functionNode(init)) scan(init, item.name.text);
      }
    }
  }
  return { gates, builders: [...builders] };
}

// `const p = projectXxx(...)` or `const p = useMemo(() => projectXxx(...), deps)` maps a
// projection result variable to its builder function. The binding usually lives inside a
// component body, so walk the whole tree. Only the direct, static shapes are accepted.
function projectionVariables(source) {
  const vars = Object.create(null);
  function builderName(init) {
    init = unwrap(init);
    if (!init) return "";
    if (ts.isCallExpression(init) && /^project/.test(ref(init.expression))) return ref(init.expression);
    if (ts.isCallExpression(init) && /^(React\.)?useMemo$/.test(ref(init.expression))) {
      const factory = unwrap(init.arguments[0]);
      if (factory && functionNode(factory) && factory.body && ts.isBlock(factory.body)) {
        const ret = factory.body.statements.find(s => ts.isReturnStatement(s));
        if (ret && ret.expression) return builderName(ret.expression);
      } else if (factory && functionNode(factory)) {
        return builderName(factory.body);
      }
    }
    return "";
  }
  function visit(node) {
    if (ts.isVariableDeclaration(node) && node.initializer) {
      const name = builderName(node.initializer);
      if (name) vars[node.name.text] = name;
    }
    ts.forEachChild(node, visit);
  }
  visit(source);
  return vars;
}

// Extract the projection gate from a JSX visibility condition. A credited control
// must contain a POSITIVE `projectionVar.field` clause; other business clauses
// (e.g. `taskId && …`) are allowed because they are necessary data preconditions.
// A negated projection clause would show a hidden-by-default entry and is rejected;
// a condition with no projection clause yields null (fail closed).
function conditionProjectionField(condition, vars) {
  const pieces = condition.split("&&").map(p => p.trim()).filter(Boolean);
  let found = null;
  for (const piece of pieces) {
    // A bare literal boolean clause is a constant widening/narrowing (e.g.
    // `true && projected.x`): the gate is no longer a faithful projection condition.
    if (piece === "true" || piece === "false") return null;
    const match = piece.match(/^(!?)\s*([A-Za-z_$][\w$]*)\.([A-Za-z_$][\w$]*)\b$/);
    if (!match || !vars[match[2]]) continue;
    const claim = { var: match[2], field: match[3], project: vars[match[2]], negated: match[1] === "!" };
    if (claim.negated) return { ...claim, negated: true };
    found = claim;
  }
  return found;
}

function visibilityEntryConst(node) {
  node = unwrap(node);
  if (!node) return "";
  // vis.get(ENTRY) !== "hidden" / === "pinned" etc.
  if (ts.isBinaryExpression(node)) {
    const left = unwrap(node.left);
    if (ts.isCallExpression(left) && ts.isPropertyAccessExpression(left.expression) &&
        left.expression.name.text === "get" && left.arguments.length === 1) {
      const arg = left.arguments[0];
      return ts.isIdentifier(arg) ? arg.text : "";
    }
    return visibilityEntryConst(node.left) || visibilityEntryConst(node.right);
  }
  if (ts.isCallExpression(node)) {
    const callee = node.expression;
    if (ts.isPropertyAccessExpression(callee) && callee.name.text === "get" && node.arguments.length === 1) {
      const arg = node.arguments[0];
      return ts.isIdentifier(arg) ? arg.text : "";
    }
  }
  return "";
}

function placementBinding(source, binding, regionId) {
  const constants = new Map();
  for (const statement of source.statements) {
    if (!ts.isVariableStatement(statement)) continue;
    for (const item of statement.declarationList.declarations) {
      const value = unwrap(item.initializer);
      if (value && ts.isStringLiteralLike(value)) constants.set(item.name.text, value.text);
      if (item.name.text !== binding || !value || !ts.isObjectLiteralExpression(value)) continue;
      const { region, entries } = props(value);
      if (constants.get(ref(region)) !== regionId || !entries || !ts.isObjectLiteralExpression(entries)) continue;
      const keys = entries.properties.map(field => ref(field.name?.expression));
      return Object.fromEntries(keys.filter(name => constants.has(name)).map(name => [name, constants.get(name)]));
    }
  }
  return {};
}

// Only the actual projection may connect a false cold-start default to a bound banner.
function bannerSwitches(source, functions) {
  const ids = placementBinding(source, "conversationChromePlacementBinding", "core/conversation.chrome");
  const defaults = source.statements.filter(ts.isVariableStatement).flatMap(s => [...s.declarationList.declarations])
    .find(d => ref(d.name) === "DEFAULT_CONVERSATION_CHROME")?.initializer;
  const projection = functions.get("projectConversationChrome");
  if (!defaults || !ts.isObjectLiteralExpression(defaults) || !projection) return {};
  const cold = props(defaults), switches = {};
  for (const [result] of scope(projection.body).returns) {
    if (!result || !ts.isObjectLiteralExpression(result)) continue;
    for (const [name, value] of Object.entries(props(result))) {
      if (cold[name]?.kind !== ts.SyntaxKind.FalseKeyword || !ts.isCallExpression(value) || ref(value.expression) !== "shown") continue;
      const symbol = ref(value.arguments[0]);
      if (ids[symbol]) switches[name] = { symbol, id: ids[symbol] };
    }
  }
  return switches;
}

// The operation and its dispatch argument survive copy, icon, and test selector edits.
function target(node) {
  node = unwrap(node);
  if (!node) return "";
  if (functionNode(node) || ts.isMethodDeclaration(node)) return target(node.body);
  if (ts.isBlock(node)) return node.statements.map(target).filter(Boolean).join("+");
  if (ts.isExpressionStatement(node) || ts.isReturnStatement(node) || ts.isVoidExpression(node) ||
      ts.isAwaitExpression(node)) return target(node.expression);
  if (ts.isCallExpression(node)) {
    const name = ref(node.expression);
    if (/^(console\.)?(log|debug|trace)$/.test(name)) return "";
    if (/(?:^|\.)(?:copy|copyText|copyToClipboard|writeText)$/.test(name)) return name;
    const arg = unwrap(node.arguments[0]);
    return arg && ts.isStringLiteralLike(arg) ? name + "(" + arg.text + ")" : name;
  }
  return ref(node);
}

function operation(fields) {
  return target(fields.onClick ?? fields.onSelect ?? fields.onPress ?? fields.click ?? fields.run ??
                fields.action ?? fields.onToggle ?? fields.onChange ?? fields.href ?? fields.to);
}

const compact = node => node.getText().replace(/\s+/g, "");

const popupPreferences = new Map([
  ["toggleSelectionBtn", "showSelectionButton"], ["toggleAnnotateBtn", "annotateEnabled"],
  ["toggleInPageHotkeys", "inPageHotkeys"], ["toggleContextMenus", "contextMenusEnabled"],
]);

// Only the matching storage write and local presentation updates are preference changes.
function preferenceSave(toggle, handler) {
  const key = popupPreferences.get(toggle);
  if (!key || !handler || !functionNode(handler)) return false;
  const save = "save" + key[0].toUpperCase() + key.slice(1) + "(" + toggle + ".checked)";
  const body = handler.body;
  if (!ts.isBlock(body)) return compact(body) === save;
  const [first, ...rest] = body.statements;
  if (!first || !ts.isExpressionStatement(first)) return false;
  const call = first.expression;
  if (compact(ts.isAwaitExpression(call) ? call.expression : call) !== save) return false;
  const updates = new Set(["renderPageTools()", "hidePickerStatus()", "setPickerCtaEnabled(toggleAnnotateBtn.checked)",
                           "if(toggleAnnotateBtn.checked)hidePickerStatus()"]);
  return rest.every(statement => updates.has(compact(statement).replace(/;$/, "")));
}

// Only positive conjunctions can be tightened one term at a time. Keep alternatives and negations intact.
function* conjuncts(expr) {
  expr = unwrap(expr);
  if (ts.isBinaryExpression(expr) && expr.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) {
    yield* conjuncts(expr.left);
    yield* conjuncts(expr.right);
  } else yield expr;
}

// #40706: stopped resumable Agents render the standard Composer and resume on send, so the
// stopped-line/takeover predicates leave the conversation shell together with StoppedAgentLine.
// Their conjuncts are removed from condition strings (applied to both snapshots) and the
// takeover-controller rename is normalized, so a gate retired with the surface is not reported
// as a newly added conditional control. Any unrelated conjunct still changes the token.
const CHAT_VIEW_HOST_SUFFIX = "views/shell/chat/ChatView.tsx";
const RETIRED_CONDITION_TERMS = new Set(["!stoppedline", "!stoppedtakeover"]);
function canonicalCondition(fileName, text) {
  if (!text || !fileName.replace(/\\/g, "/").endsWith(CHAT_VIEW_HOST_SUFFIX)) return text;
  // Split only at top-level && operators; keep parenthesized alternatives intact.
  const terms = [];
  let depth = 0, start = 0;
  for (let i = 0; i < text.length - 1; i++) {
    const ch = text[i];
    if (ch === "(" || ch === "[") depth++;
    else if (ch === ")" || ch === "]") depth = Math.max(0, depth - 1);
    else if (depth === 0 && ch === "&" && text[i + 1] === "&") {
      const term = text.slice(start, i).trim();
      if (term) terms.push(term);
      i++;
      start = i + 1;
    }
  }
  const tail = text.slice(start).trim();
  if (tail) terms.push(tail);
  const kept = terms.filter((term) => {
    const key = term.replace(/\s+/g, "").toLowerCase();
    return !RETIRED_CONDITION_TERMS.has(key);
  }).map((term) => term.replace(/\bfooterTakeover\b/g, "takeoverController")
    .replace(/\bhasTakeoverController\b/g, "takeoverController"));
  // Normalize the exact " && " separator the Python condition-subset matcher splits on; the
  // scanner also strips the trailing "&&" suffix visibility() appends to left conjuncts.
  return kept.join(" && ");
}

function visibility(node, bannerGates, split = false) {
  const conditions = [];
  function positive(expr, suffix = "") {
    for (const term of split ? conjuncts(expr) : [expr]) {
      conditions.push(compact(term) + suffix);
      if (bannerGates && ts.isPropertyAccessExpression(term) && ref(term.expression) === "chromePlacements")
        bannerGates.push(term.name.text);
    }
  }
  for (let parent = node.parent; parent && !functionNode(parent); node = parent, parent = parent.parent) {
    if (branch(parent) && node === parent.right) {
      if (parent.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) positive(parent.left, "&&");
      else conditions.push(compact(parent.left) + parent.operatorToken.getText());
    }
    if (ts.isConditionalExpression(parent) && node !== parent.condition) {
      if (node === parent.whenFalse) conditions.push("!" + compact(parent.condition));
      else positive(parent.condition);
    }
    if (ts.isIfStatement(parent)) {
      if (node === parent.elseStatement) conditions.push("!" + compact(parent.expression));
      else positive(parent.expression);
    }
    if (ts.isBlock(parent)) {
      for (const statement of parent.statements) {
        if (statement === node) break;
        if (ts.isIfStatement(statement) && ts.isReturnStatement(statement.thenStatement))
          conditions.push("!" + compact(statement.expression));
      }
    }
  }
  return canonicalCondition(node.getSourceFile().fileName, conditions.join(" && "));
}

// A row owns its display components, including marks wrapped in plain spans.
// The popover also owns search and filter controls. Only its options are rows.
function rowMark(node, rows, condition, claimedPlacements) {
  // A layout wrapper does not add a second mark around its child.
  const tagName = ref(opening(node).tagName);
  if (node.children?.length && tagName !== "span" && tagName !== "svg" && !tagName.endsWith("Badge")) return;
  let placement, option = false, decorative = false;
  for (let p = node; p; p = p.parent) {
    if (functionNode(p) || ts.isVariableDeclaration(p)) {
      const owner = ref(p.name);
      if (!Object.hasOwn(rows, owner)) continue;
      if (rows[owner] === "containers" && !option) return;
      if (decorative && !condition && !placement) return;
      if (placement) claimedPlacements.add(placement);
      return { owner, placement: ref(placement) || (placement ? compact(placement) : ""),
        literal: !!placement && ts.isStringLiteralLike(placement) };
    }
    if (!jsx(p)) continue;
    const fields = props(p), tag = ref(opening(p).tagName);
    if (controls.has(tag) || fields.onPress || fields.onSelect ||
        fields.onClick && tag !== "a" && !fields["data-row-key"]) return;
    if (p !== node && tag.endsWith("Badge")) return;
    option ||= ref(fields.role) === "option";
    decorative ||= ["true", "aria-hidden"].includes(ref(fields["aria-hidden"])) ||
      ["true", "decorative"].includes(ref(fields.decorative));
    placement ??= fields["data-ui-placement"] ?? fields.placementId;
  }
}

// A row's own title in another state is not a new entry on the row (#36345): `cond ? <Editor title={x} … /> :
// <span …>{x}</span>`, the editor taking the place of a plain text span that shows `x` and editing that same `x`. The
// editor must be a component of this file that draws one text <input /> and nothing else, and carry no spread,
// placement, role or link of its own; the span may carry only styling and a ref. Anything else stays a row mark.
const TITLE_SPAN_PROPS = new Set(["className", "ref", "style"]);
const TITLE_EDITOR_REFUSED = new Set(["data-ui-placement", "placementId", "role", "href", "to", "id", "key"]);
function inPlaceTitleEditor(node, functions) {
  if (!ts.isJsxSelfClosingElement(node) || !/^[A-Z]/.test(ref(node.tagName))) return false;
  let child = node, parent = node.parent;
  while (parent && ts.isParenthesizedExpression(parent)) [child, parent] = [parent, parent.parent];
  if (!parent || !ts.isConditionalExpression(parent) || parent.condition === child) return false;
  const span = unwrap(parent.whenTrue === child ? parent.whenFalse : parent.whenTrue);
  if (!span || !ts.isJsxElement(span) || ref(span.openingElement.tagName) !== "span") return false;
  if (!span.openingElement.attributes.properties.every(field => ts.isJsxAttribute(field) && TITLE_SPAN_PROPS.has(field.name.getText()))) return false;
  const text = span.children.filter(item => !(ts.isJsxText(item) && !item.text.trim()));
  const shown = text.length === 1 && ts.isJsxExpression(text[0]) ? unwrap(text[0].expression) : undefined;
  if (!shown || !ts.isIdentifier(shown)) return false;
  const fields = node.attributes.properties;
  if (fields.some(field => !ts.isJsxAttribute(field) || TITLE_EDITOR_REFUSED.has(field.name.getText()))) return false;
  const title = fields.find(field => field.name.getText() === "title");
  if (!title?.initializer || ref(title.initializer) !== shown.text) return false;
  const editor = functions.get(ref(node.tagName));
  if (!editor?.body) return false;
  const drawn = [];
  (function walk(n) {
    if (jsx(n) || ts.isJsxFragment(n)) drawn.push(n);
    ts.forEachChild(n, walk);
  })(editor.body);
  if (drawn.length !== 1 || !ts.isJsxSelfClosingElement(drawn[0]) || ref(drawn[0].tagName) !== "input") return false;
  const type = props(drawn[0]).type;
  return !type || (ts.isStringLiteralLike(type) && type.text === "text");
}

// Drawing a registered conversation row again is not a new entry (#39098). The parser reports only the shape of
// the mount and of the row's file; reused_row() in web_host_guard.py decides, by what the trusted base registers.
//
// A call that adds nothing to the component it mounts: self-closing, every prop written out, no handler, menu, action,
// slot or placement of its own, and no element or inline function handed in.
const REUSE_REFUSED = /^on[A-Z]|actions?$|menu|^(?:children|leading|trailing|role|href|id|slot|placementId|data-ui-placement)$/i;
function plainMount(node) {
  return ts.isJsxSelfClosingElement(node) && node.attributes.properties.every(field =>
    ts.isJsxAttribute(field) && !REUSE_REFUSED.test(field.name.getText()) && !holds(field, n =>
      jsx(n) || ts.isJsxFragment(n) || valueFunctionLike(n)));
}
function holds(node, test) {
  return test(node) || Boolean(ts.forEachChild(node, child => holds(child, test) || undefined));
}
// The whole content of one list option, repeated over data: `list.map((x) => <div key={x.id} role="option">…</div>)`.
// The option may follow the pointer to move the selection; any other handler makes it a control of its own.
function onlyInOption(node, mapInstance) {
  const option = node.parent;
  if (!ts.isJsxElement(option) || !/^(?:div|li)$/.test(ref(option.openingElement.tagName))) return false;
  if (option.children.some(child => child !== node && !(ts.isJsxText(child) && !child.text.trim()))) return false;
  const attributes = option.openingElement.attributes.properties, fields = props(option);
  return attributes.every(field => ts.isJsxAttribute(field) &&
      !/^(?:on(?!MouseMove$)[A-Z]\w*|data-ui-placement|placementId)$/.test(field.name.getText())) &&
    ref(fields.role) === "option" && Boolean(fields.key) && ts.isPropertyAccessExpression(fields.key) &&
    Boolean(mapInstance(option, fields)?.stable);
}
// A component that is only words: one returned tree of plain <span>s holding text, with no hook, call, handler, role,
// link or placement. Calls are fine in an attribute (`className={cx(…)}`), not as content, where they could draw anything.
function textOnly(component) {
  const body = component.body, only = ts.isBlock(body) ? body.statements : undefined;
  if (only && !(only.length === 1 && ts.isReturnStatement(only[0]) && only[0].expression)) return false;
  const drawn = unwrap(only ? only[0].expression : body);
  if (!drawn || !jsx(drawn)) return false;
  return !component.parameters.some(parameter => holds(parameter, n => jsx(n) || ts.isJsxFragment(n) || valueFunctionLike(n))) &&
    !holds(drawn, n => {
      if (jsx(n)) return ref(opening(n).tagName) !== "span" || !opening(n).attributes.properties.every(field =>
        ts.isJsxAttribute(field) && /^(?:className|style|title|lang|dir|aria-[\w-]+|data-(?!ui-placement$|badge$)[\w-]+)$/.test(field.name.getText()));
      if (ts.isJsxFragment(n) || valueFunctionLike(n)) return true;
      return (ts.isCallExpression(n) || ts.isNewExpression(n) || ts.isTaggedTemplateExpression(n)) &&
        !ts.findAncestor(n, ts.isJsxAttribute);
    });
}
// For each component of a row's file: the file's own components it mounts, and whether it is only words.
function rowComponents(functions) {
  return Object.fromEntries([...functions].filter(([name]) => /^[A-Z]/.test(name)).map(([name, component]) => {
    const mounts = new Set();
    holds(component.body, n => {
      if (jsx(n) && functions.has(ref(opening(n).tagName))) mounts.add(ref(opening(n).tagName));
      return false;
    });
    return [name, { mounts: [...mounts], text: textOnly(component) }];
  }));
}

// The page owns the strips above the chat pane, including children supplied to the frame.
// Do not treat the message stream or the dock as banners.
function bannerOwner(node, banners) {
  for (let p = node; p; p = p.parent) {
    if (jsx(p) && props(p)["data-chat-pane"]) return;
    if ((ts.isVariableDeclaration(p) || functionNode(p)) && Object.hasOwn(banners, ref(p.name))) return ref(p.name);
  }
}

function discover(source, imports, line, offers, config, facts = {}) {
  const root = config.rootHosts?.[source.fileName];
  const app = config.rootHosts?.["web/src/App.tsx"];
  const checkRoots = app && source.fileName.startsWith("web/src/");
  const page = config.pageBodies?.includes(source.fileName) || source.fileName.startsWith("web/src/pages/");
  const overlays = [];
  // Keep passive mounts separate from ordinary controls. A page exemption only covers the latter.
  function overlay(node, name, target = "", owner = "") {
    overlays.push({ name, owner, source: target, condition: visibility(node), line: line(node) });
  }
  function rootEntry(node) {
    if (jsx(node)) {
      const local = ref(opening(node).tagName);
      const name = imports[local]?.[1] ?? local.split(".").at(-1);
      if (!root) {
        if (app?.bindings?.includes(name) || app?.builders?.includes(name) ||
            /^(GlobalOverlay|RootOverlay|SidePanel|AssistantTrayContents|UsagePopover)$/.test(name)) overlay(node, name);
        return;
      }
      const fields = props(node);
      if (name === "ShellLive") filters.push("live strip " + ref(fields.place) + " " + visibility(node));
      const mount = /^[A-Z]/.test(local) && !/^(React\.)?(Suspense|Fragment)$/.test(local);
      const dialog = local === "dialog" || /^(alertdialog|dialog)$/.test(ref(fields.role)) || fields["aria-modal"];
      if (!mount && !dialog) return;
      const owner = ts.findAncestor(node, p => (functionNode(p) || ts.isVariableDeclaration(p)) &&
        root.containers?.includes(ref(p.name)));
      if (owner) overlay(node, local, imports[local]?.join("#"), ref(owner.name));
    }
    if (ts.isObjectLiteralExpression(node) && (root || page)) {
      const fields = props(node);
      if (ref(fields.role) === "root-overlay") overlay(node, "root-overlay", ref(fields.region));
    }
    if (root && ts.isTypeAliasDeclaration(node) && root.builders?.includes(ref(node.name)) && ts.isTypeLiteralNode(node.type))
      for (const member of node.type.members) filters.push(ref(node.name) + ":root view " + compact(member));
    if (root && ts.isVariableDeclaration(node) && node.initializer && ts.isCallExpression(node.initializer)) {
      const load = node.initializer, name = ref(node.name);
      if (root.builders?.includes(name)) {
        filters.push(name + ":root loader " + ref(load.expression) + ":" + load.arguments.map(compact).join(","));
        const type = node.type ?? load.typeArguments?.[0];
        if (type && compact(type).startsWith("RootOverlay")) filters.push(name + ":" + compact(type));
      } else if (/^(lazyDialog|lazyOverlay)$/.test(ref(load.expression))) overlay(node, name);
    }
    if (ts.isCallExpression(node)) {
      const local = ref(node.expression);
      const name = imports[local]?.[1] ?? local.split(".").at(-1);
      if (/^(register(ContextCommands|SidePanelPreloader|(?:Global|Root|Shell)(?:Overlay|Entry))|useSidePanelHost|createRoot|hydrateRoot)$/.test(name) ||
          name === "createPortal" && (root || (page || feature) && ref(node.arguments[1]).startsWith("document.")) ||
          root && (name === "createElement" || local === "root.render"))
        overlay(node, name, ref(node.arguments[0]), local === "root.render" ? "root" : "");
    }
    // Type-only edges, re-exports and lazy imports are all reverse dependencies.
    if (!root && ts.isStringLiteralLike(node) && node.text.includes("root-overlays")) {
      const p = node.parent;
      if (p.moduleSpecifier !== node && !ts.isExternalModuleReference(p) &&
          !(ts.isLiteralTypeNode(p) && ts.isImportTypeNode(p.parent)) &&
          !(ts.isCallExpression(p) && (p.expression.kind === ts.SyntaxKind.ImportKeyword || ref(p.expression) === "require"))) return;
      const spec = node.text.split(/[?#]/)[0];
      const path = posix.normalize(spec.startsWith("/src/") ? "web" + spec : posix.join(posix.dirname(source.fileName), spec));
      if (path.replace(/\.[cm]?[jt]sx?$/, "") === "web/src/views/shell/root-overlays") overlay(node, "root overlay registry");
    }
  }
  const moduleHost = config.moduleHosts?.[source.fileName];
  const feature = /^web\/src\/modules\/[^/]+\//.test(source.fileName);
  const contributions = [];
  function contribution(node, name, source = "") {
    const owner = ts.findAncestor(node, ts.isFunctionDeclaration);
    contributions.push({ name, owner: ref(owner?.name), source, condition: visibility(node), line: line(node) });
  }
  function moduleEntry(node) {
    if (feature && (ts.isPropertyAssignment(node) || ts.isShorthandPropertyAssignment(node))) {
      const field = ref(ts.isComputedPropertyName(node.name) ? node.name.expression : node.name);
      if (!/^(chatSlots|shellSlots|newAgentSlots|tasksSlots|settingsRows)$/.test(field)) return;
      let value = unwrap(node.initializer ?? node.name);
      // A shorthand field can name the same literal list declared at module scope.
      if (ts.isIdentifier(value)) {
        const list = source.statements.filter(ts.isVariableStatement).map(s => s.declarationList)
          .filter(d => d.flags & ts.NodeFlags.Const).flatMap(d => d.declarations).find(d => ref(d.name) === value.text);
        value = unwrap(list?.initializer) ?? value;
      }
      // ModuleCode.settingsRows is the implementation map, not the descriptor's list of places.
      if (field === "settingsRows" && ts.isObjectLiteralExpression(value)) return;
      for (const slot of ts.isArrayLiteralExpression(value) ? value.elements : [value])
        contribution(slot, field + ":" + (ts.isStringLiteralLike(slot) ? slot.text : "<computed>"));
    }
    if (moduleHost?.containers && jsx(node)) {
      const local = ref(opening(node).tagName);
      if (/^[A-Z]/.test(local) && !/^(React\.)?(Suspense|Fragment)$/.test(local))
        contribution(node, imports[local]?.join("#") ?? local);
    }
    if (ts.isCallExpression(node)) {
      const local = ref(node.expression);
      const name = imports[local]?.[1] ?? local.split(".").at(-1);
      if (/^((chat|shell|newAgent|tasks)SlotFillers|settingsRowFillers)$/.test(name) ||
          feature && /^(registerModule|useModuleSlot)$/.test(name)) contribution(node, name);
      if (moduleHost && name === "shellSlotFillers")
        filters.push("live controls " + ref(node.arguments[0]) + " " + visibility(node));
      if (moduleHost?.containers && name === "createElement") contribution(node, ref(node.arguments[0]?.expression) || ref(node.arguments[0]));
      if (moduleHost && /^(useModuleSlot|shellProjection|useLoadedParts|useChatSlot|useNewAgentSlot|useTasksSlot)$/.test(name))
        filters.push("module placement " + (name === "useChatSlot" ? name + ":" + ref(node.arguments[0]) : compact(node)));
    }
    if (!moduleHost) return;
    if (ts.isFunctionDeclaration(node) && node.body &&
        (moduleHost.containers?.includes(ref(node.name)) || moduleHost.builders?.includes(ref(node.name))))
      filters.push(ref(node.name) + ":module host");
    if (ts.isVariableDeclaration(node) && node.initializer &&
        (moduleHost.bindings?.includes(ref(node.name)) || moduleHost.builders?.includes("useModuleSlot") && /^(entry|visible)$/.test(ref(node.name))))
      filters.push(ref(node.name) + ":module binding " + compact(node.initializer));
    if (ts.isReturnStatement(node) && node.expression) {
      const owner = ts.findAncestor(node, ts.isFunctionDeclaration);
      if (/^(shellSlotFillers|useModuleSlot)$/.test(ref(owner?.name)))
        filters.push(ref(owner.name) + ":" + compact(node.expression));
    }
  }
  const rows = config.rowHosts?.[source.fileName], banners = config.bannerHosts?.[source.fileName];
  let localFunctions;
  const messages = config.messageHosts?.[source.fileName];
  const actions = config.actionHosts?.[source.fileName];
  const displays = config.displayHosts?.[source.fileName];
  const composer = config.composerHosts?.[source.fileName];
  const essential = config.essentialControls?.[source.fileName];
  const entries = [], filters = [];
  const claimedPlacements = new Set();
  const helperCache = new Map();
  const projectionVars = facts.projectionVars || {};
  const lists = /(?:actions?|tools?|buttons?|filters?|options?|tabs?|shortcuts?|menus?|menuItems|commands?|categories|badges?|features?|toolbar|overflow)$/i;
  const component = /(?:Button|Toggle|Switch|Shortcut|MenuItem|Action|Link|Badge|FilterChip|Launcher)$/;
  const uiObjectRole = /Menu|quit|close|reload|toggleDevTools|^(?:button|switch|link|menuitem|option|dialog|alertdialog|status|alert|banner|root-overlay)$/i;
  // Enclosing top-level function helper descriptor (`{ name, digest, ui }`) used to keep
  // pure cross-file moves of unchanged non-UI helpers neutral without weakening UI checks.
  function helperInfo(node) {
    let top = node;
    while (top.parent && top.parent !== source) top = top.parent;
    let decl = null, name = "", declKind = "";
    if (ts.isFunctionDeclaration(top) && top.body && top.name) {
      decl = top;
      name = top.name.text;
      declKind = "function";
    } else if (ts.isVariableStatement(top)) {
      let current = node;
      while (current && current !== top) {
        if (ts.isVariableDeclaration(current) && current.parent?.parent === top) {
          if (ts.isIdentifier(current.name) && current.initializer && functionNode(unwrap(current.initializer))) {
            decl = current;
            name = current.name.text;
            const flags = current.parent.flags & (ts.NodeFlags.Const | ts.NodeFlags.Let | (ts.NodeFlags.Using ?? 0));
            declKind = "var:" + String(flags);
          }
          break;
        }
        current = current.parent;
      }
    }
    if (!decl || !name) return null;
    if (helperCache.has(decl)) return helperCache.get(decl);
    const skip = new Set((decl.modifiers ?? []).filter(
      m => m.kind === ts.SyntaxKind.ExportKeyword || m.kind === ts.SyntaxKind.DefaultKeyword));
    const hash = createHash("sha256");
    hash.update(declKind);
    hash.update("\0");
    let hasUI = false;
    function scan(n) {
      if (skip.has(n) || ts.isJSDoc(n)) return;
      if (!hasUI) {
        if (jsx(n) || ts.isJsxFragment(n)) {
          hasUI = true;
        } else if (ts.isCallExpression(n)) {
          const callee = ref(n.expression);
          if (callee.endsWith(".createElement") || callee.endsWith(".addEventListener") ||
              callee.endsWith(".contextMenus.create") ||
              /^(?:React\.)?(?:createElement|createPortal|createRoot|hydrateRoot)$/.test(callee) ||
              /^(?:register(?:ContextCommands|SidePanelPreloader|(?:Global|Root|Shell)(?:Overlay|Entry))|useSidePanelHost|registerModule|useModuleSlot)$/.test(callee)) {
            hasUI = true;
          }
        } else if (ts.isObjectLiteralExpression(n)) {
          const obj = Object.create(null);
          for (const field of n.properties) {
            if (!field.name) continue;
            let keyName = "";
            if (ts.isComputedPropertyName(field.name)) {
              const expr = unwrap(field.name.expression);
              if (expr && ts.isStringLiteralLike(expr)) keyName = expr.text;
            } else {
              keyName = field.name.text;
            }
            if (keyName) obj[keyName] = unwrap(ts.isMethodDeclaration(field) ? field : field.initializer ?? field.name);
          }
          if (obj.click || obj.onClick || obj.onSelect || obj.onPress || obj.onToggle || obj.onChange || obj.onAction ||
              obj.action || obj.run || obj.command || obj.execute || obj.handler ||
              obj.href || obj.to || obj.url || obj.submenu ||
              obj["data-ui-placement"] || obj.placementId ||
              obj.chatSlots || obj.shellSlots || obj.newAgentSlots || obj.tasksSlots || obj.settingsRows ||
              obj.role && uiObjectRole.test(ref(obj.role)) ||
              (obj.label || obj.title) && (obj.path || obj.route || obj.icon || obj.shortcut || obj.role || obj.items) ||
              (obj.id || obj.key || obj.value) && obj.items ||
              obj.id && (obj.clients || obj.hosts || obj.surfaces || obj.positions || obj.platforms || obj.formFactors) ||
              lists.test(collection(n)) && (obj.key || obj.id || obj.value || obj.label || obj.title)) {
            hasUI = true;
          }
        }
      }
      const children = n.getChildren(source);
      if (!children.length) {
        hash.update(String(n.kind));
        hash.update("\0");
        hash.update(n.getText(source));
        hash.update("\0");
        return;
      }
      for (const child of children) scan(child);
    }
    scan(decl);
    const info = { name, digest: hash.digest("hex"), ui: hasUI };
    helperCache.set(decl, info);
    return info;
  }
  function add(node, kind, fields = {}, value = "", local = "", supplier = "", banner) {
    const id = key(fields, ["data-ui-placement", "placementId", "id", "key", "value", "command", "role"]);
    const owner = ts.findAncestor(node, p => ts.isFunctionDeclaration(p) || ts.isVariableDeclaration(p));
    const slot = ts.findAncestor(node, p => jsx(p) && /^(?:Menu|Toolbar|header|footer|nav)$/.test(ref(opening(p).tagName)));
    const position = key(fields, ["slot", "placement", "region", "position", "surface"]) ||
      (slot ? ref(opening(slot).tagName) : "");
    const guard = ["visible", "hidden", "when", "show"].find(name => fields[name]);
    const bannerGates = banner ? [] : undefined;
    const gates = visibility(node, bannerGates, Boolean(banner) || kind === "message action");
    const condition = [gates, guard && guard + "=" + compact(fields[guard])].filter(Boolean).join(" && ");
    const mark = rows && jsx(node) && (kind === "mount" || kind.endsWith("Badge"))
      ? rowMark(node, rows, condition, claimedPlacements) : undefined;
    const entry = { kind, id: id || value, owner: supplier || ref(owner?.name), position, condition, mark, banner, bannerGates,
      target: operation(fields), local, line: line(node) };
    if (mark && inPlaceTitleEditor(node, localFunctions ??= bindings(source).functions)) entry.inPlaceTitle = true;
    const helper = helperInfo(node);
    if (helper) entry.helper = helper;
    // Cross-file projection correspondence is closed in Python from the parsed
    // binding module. Here we only record the raw references the checker can prove.
    const attr = fields["data-ui-placement"] ?? fields.placementId;
    if (attr) {
      const claim = {};
      if (ts.isIdentifier(attr)) claim.placementConst = attr.text;
      else if (ts.isStringLiteralLike(attr)) claim.placementLiteral = attr.text;
      const gate = conditionProjectionField(condition, projectionVars);
      if (gate) claim.gate = gate;
      if (Object.keys(claim).length) entry.projectionRef = claim;
    }
    // Data-driven repetition: a JSX mount returned inside a .map() callback with a
    // stable member/string key is an instance of one component definition, not a new
    // control. A bare index key or a static duplicate is not credited by the checker.
    const instance = mapInstance(node, fields);
    if (instance) entry.dataInstance = instance;
    if (kind === "mount" && imports[local] && plainMount(node))
      entry.reuse = onlyInOption(node, mapInstance) ? "option" : "plain";
    // An <option> without its own operation inside a placement-credentialed <select>
    // is enumeration datum of that one selector control.
    if (local === "option" && !operation(fields)) entry.enumerationOf = selectContainerPlacement(node);
    entries.push(entry);
    if (kind === "button" && fields["data-ui-placement"]) entries.at(-1).preview = previewChoice(node, fields);
    if (jsx(node)) {
      const sample = previewZoneSample(node, kind, local, fields);
      if (sample) entries.at(-1).previewSample = sample;
    }
  }
  // Find the nearest <select data-ui-placement=…> container of an <option>. Options
  // carry no independent operation here; they are enumeration data of the selector.
  // Returns the placement reference shape (const/literal) or null when unverifiable.
  function selectContainerPlacement(node) {
    for (let p = node.parent; p; p = p.parent) {
      if (jsx(p)) {
        const tag = ref(opening(p).tagName);
        if (tag === "select") {
          const sf = props(p);
          const attr = sf["data-ui-placement"] ?? sf.placementId;
          if (!attr) return null;
          const claim = {};
          if (ts.isIdentifier(attr)) claim.placementConst = attr.text;
          else if (ts.isStringLiteralLike(attr)) claim.placementLiteral = attr.text;
          else return null;
          const gate = conditionProjectionField(visibility(p), projectionVars);
          if (gate) claim.gate = gate;
          return claim;
        }
      }
      // A .map() callback is data repetition inside the same selector, so cross it.
      // Any other function/component boundary ends the search.
      if (functionNode(p)) {
        const call = p.parent;
        if (call && ts.isCallExpression(call) && /\.map$/.test(ref(call.expression))) continue;
        return null;
      }
    }
    return null;
  }
  // Classify a JSX node as a data-driven instance inside a `.map((item) => …)`
  // callback. Only a stable key (member access or string literal on the mapped item)
  // is accepted; index keys and unknown keys return null so duplicates stay countable.
  function mapInstance(node, fields) {
    const key = fields.key;
    if (!key) return null;
    let p = node;
    let callback = null;
    for (let depth = 0; p && depth < 8; depth += 1, p = p.parent) {
      if (ts.isArrowFunction(p) || ts.isFunctionExpression(p)) { callback = p; break; }
    }
    if (!callback) return null;
    let call = callback.parent;
    while (call && !(ts.isCallExpression(call) && /\.map$/.test(ref(call.expression)))) call = call.parent;
    if (!call || !ts.isCallExpression(call) || /\.map$/.test(ref(call.expression)) === false) return null;
    const keyText = ref(key);
    // key={task.id} / key={x.todoId} / key="stable" accepted; key={i} / key={index} rejected.
    if (ts.isPropertyAccessExpression(key) && ts.isIdentifier(key.expression)) {
      const paramName = callback.parameters[0]?.name?.text;
      if (paramName && key.expression.text === paramName) {
        return { key: keyText, stable: true };
      }
    }
    if (ts.isStringLiteralLike(key)) return { key: key.text, stable: true };
    return null;
  }
  // Resolve a string literal directly or through local/module const bindings.
  function moduleConstValues() {
    const map = new Map();
    for (const stmt of source.statements) {
      if (!ts.isVariableStatement(stmt)) continue;
      for (const decl of stmt.declarationList.declarations) {
        if (ts.isIdentifier(decl.name) && decl.initializer) map.set(decl.name.text, decl.initializer);
      }
    }
    return map;
  }
  let topValues;
  function resolveString(expr, values, depth = 0) {
    if (!expr || depth > 4) return null;
    const node = unwrap(expr);
    if (ts.isStringLiteralLike(node)) return node.text;
    if (ts.isIdentifier(node)) {
      const bound = values?.get(node.text) ?? (topValues ??= moduleConstValues()).get(node.text);
      if (bound) return resolveString(bound, values, depth + 1);
    }
    return null;
  }
  function hasDisallowedProps(node, allowedHandlers) {
    return opening(node).attributes.properties.some(
      p => !p.name?.text || (p.name.text.startsWith("on") && !allowedHandlers.has(p.name.text)),
    );
  }
  function isNoopFunction(expr) {
    const node = unwrap(expr);
    if (!node || (!ts.isArrowFunction(node) && !ts.isFunctionExpression(node))) return false;
    return ts.isBlock(node.body) && node.body.statements.length === 0;
  }
  function tracePreviewRegion(expr, values, depth = 0) {
    if (!expr || depth > 10) return null;
    const node = unwrap(expr);
    if (ts.isCallExpression(node)) {
      const callee = ref(node.expression);
      if (callee === "regionsById.get" && node.arguments.length >= 1) return resolveString(node.arguments[0], values);
      if (callee === "visibleForBar" && node.arguments.length >= 1) return tracePreviewRegion(node.arguments[0], values, depth + 1);
      if (ts.isPropertyAccessExpression(node.expression) &&
          /^(filter|slice)$/.test(node.expression.name.text)) {
        return tracePreviewRegion(node.expression.expression, values, depth + 1);
      }
      return null;
    }
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken) {
      return tracePreviewRegion(node.left, values, depth + 1);
    }
    if (ts.isPropertyAccessExpression(node) && /^(exposed|overflow|items)$/.test(node.name.text)) {
      return tracePreviewRegion(node.expression, values, depth + 1);
    }
    if (ts.isIdentifier(node)) {
      const bound = values?.get(node.text);
      if (bound) return tracePreviewRegion(bound, values, depth + 1);
    }
    return null;
  }
  function previewZoneRegion(zoneNode, values) {
    if (!jsx(zoneNode) || ref(opening(zoneNode).tagName) !== "PreviewZone") return null;
    if (imports.PreviewZone?.[0] !== "../previewShared" || imports.PreviewZone[1] !== "PreviewZone") return null;
    const zf = props(zoneNode);
    if (hasDisallowedProps(zoneNode, new Set(["onSelectZone"])) || ref(zf.onSelectZone) !== "onSelectZone") return null;
    return resolveString(zf.regionId, values);
  }
  function previewZoneItemRegion(itemNode, values) {
    if (!jsx(itemNode)) return null;
    const tag = ref(opening(itemNode).tagName);
    if (tag !== "div" && tag !== "button") return null;
    const itemFields = props(itemNode);
    const idAttr = itemFields["data-ui-placement"], click = itemFields.onClick;
    if (!idAttr || !click || !ts.isCallExpression(click) || ref(click.expression) !== "pickItem" ||
        click.arguments.length !== 2 || hasDisallowedProps(itemNode, new Set(["onClick"]))) return null;
    if (tag === "button" && ref(itemFields.type) !== "button") return null;
    if (imports.createPickItem?.[0] !== "../previewShared" || imports.createPickItem[1] !== "createPickItem") return null;
    const picker = values.get("pickItem");
    if (!picker || compact(picker) !== "createPickItem(onSelectItem)") return null;
    const zoneNode = ts.findAncestor(itemNode.parent, p => jsx(p) && ref(opening(p).tagName) === "PreviewZone");
    const zoneRegion = zoneNode ? previewZoneRegion(zoneNode, values) : null;
    if (!zoneRegion || resolveString(click.arguments[0], values) !== zoneRegion) return null;
    if (compact(click.arguments[1]) !== compact(idAttr)) return null;
    // Verify the mapped item variable comes from regionsById.get(zoneRegion).
    let cb = itemNode.parent;
    while (cb && !ts.isArrowFunction(cb) && !ts.isFunctionExpression(cb)) cb = cb.parent;
    if (!cb || !ts.isCallExpression(cb.parent) || !ts.isPropertyAccessExpression(cb.parent.expression) ||
        cb.parent.expression.name.text !== "map") return null;
    const paramName = cb.parameters[0]?.name?.text;
    if (!paramName || compact(idAttr) !== `${paramName}.item.id`) return null;
    return tracePreviewRegion(cb.parent.expression.expression, values) === zoneRegion ? zoneRegion : null;
  }
  function previewZoneSample(node, kind, local, fields) {
    const scene = ts.findAncestor(node, p => functionNode(p) && p.name && /Scene$/.test(ref(p.name)));
    if (!scene) return null;
    const { values } = scope(scene.body);
    if (kind === "mount" && local === "PreviewZone") {
      const region = previewZoneRegion(node, values);
      return region ? { role: "zone", region } : null;
    }
    if ((kind === "div" || kind === "button") && fields["data-ui-placement"]) {
      const region = previewZoneItemRegion(node, values);
      return region ? { role: "item", region } : null;
    }
    if (kind === "IconButton" && !hasDisallowedProps(node, new Set(["onClick"])) && isNoopFunction(fields.onClick)) {
      const wrapper = ts.findAncestor(node.parent, p => jsx(p) && /^(?:div|button)$/.test(ref(opening(p).tagName)));
      const region = wrapper ? previewZoneItemRegion(wrapper, values) : null;
      return region ? { role: "icon", region } : null;
    }
    return null;
  }
  function workbenchRegionDescriptor(fields, list) {
    if (list !== "WORKBENCH_REGIONS" || !ts.isStringLiteralLike(fields.id) ||
        !fields.clients || !ts.isArrayLiteralExpression(fields.clients) ||
        !fields.items || !ts.isArrayLiteralExpression(fields.items)) return null;
    if (fields.click || fields.onSelect || fields.onClick || fields.onPress ||
        fields.action || fields.run || fields.href || fields.role) return null;
    const clients = [];
    for (const el of fields.clients.elements) {
      if (!ts.isStringLiteralLike(el)) return null;
      clients.push(el.text);
    }
    const items = [];
    for (const el of fields.items.elements) {
      if (!ts.isObjectLiteralExpression(el)) return null;
      const f = props(el);
      if (!ts.isStringLiteralLike(f.id) || f.click || f.onSelect || f.onClick || f.onPress ||
          f.action || f.run || f.href || f.role || f.hostProtected) return null;
      items.push(f.id.text);
    }
    return { region: fields.id.text, clients, items };
  }
  // The workbench renders a selectable sample of the registered entry.
  // Keep the button in the comparison and distinguish direct selection from execution.
  function previewChoice(node, fields) {
    const click = fields.onClick, id = fields["data-ui-placement"];
    if (!ts.isStringLiteralLike(id) || !click || !ts.isCallExpression(click) ||
        ref(click.expression) !== "pickItem" || click.arguments.length !== 2 ||
        !click.arguments.every(ts.isStringLiteralLike) || click.arguments[1].text !== id.text ||
        ref(fields.type) !== "button" ||
        opening(node).attributes.properties.some(p => !p.name?.text || (p.name.text.startsWith("on") && p.name.text !== "onClick"))) return;
    const scene = ts.findAncestor(node, functionNode);
    if (!scene?.name || !/Scene$/.test(ref(scene.name)) || imports.createPickItem?.[0] !== "../previewShared" ||
        imports.createPickItem[1] !== "createPickItem") return;
    const gate = ts.findAncestor(node, branch);
    if (gate?.operatorToken.kind !== ts.SyntaxKind.AmpersandAmpersandToken ||
        !ts.isCallExpression(gate.left) || ref(gate.left.expression) !== "shown") return;
    const { values } = scope(scene.body);
    const picker = values.get("pickItem"), entry = values.get(ref(gate.left.arguments[0]));
    if (!picker || compact(picker) !== "createPickItem(onSelectItem)" || !entry ||
        !ts.isCallExpression(entry) || ref(entry.expression) !== "entryOf" || ref(entry.arguments[1]) !== id.text) return;
    const region = unwrap(values.get(ref(entry.arguments[0])));
    if (region && ts.isCallExpression(region) && ref(region.expression) === "regionsById.get" &&
        resolveString(region.arguments[0], values) === click.arguments[0].text) return [click.arguments[0].text, id.text];
  }
  // True when an array literal is the dependency-array argument of a React hook
  // call (useMemo/useEffect/useCallback/…), as opposed to a list the hook returns.
  function isHookDependencyArray(node) {
    const parent = node.parent;
    if (!parent || !ts.isCallExpression(parent)) return false;
    const args = parent.arguments;
    if (args[args.length - 1] !== node) return false;
    const callee = ref(parent.expression);
    return /^(React\.)?(useMemo|useEffect|useCallback|useLayoutEffect|useImperativeHandle|useTransition|useDeferredValue)$/.test(callee)
      || /^(useMemo|useEffect|useCallback|useLayoutEffect)$/.test(callee);
  }
  function collection(node) {
    for (let p = node.parent; p; p = p.parent) {
      if (ts.isVariableDeclaration(p) || ts.isPropertyAssignment(p) || ts.isJsxAttribute(p)) return ref(p.name);
      if (ts.isCallExpression(p) && /^(push|unshift|concat)$/.test(p.expression.name?.text))
        return ref(p.expression.expression);
      if (functionNode(p)) return ref(p.name);
    }
    return "";
  }
  // A derived builder such as `const PERSONA_TABS = AGENT_TABS.flatMap(id => cond ? ["tasks","chat"] : [id])`
  // has no literal array at the declaration; attribute the static items inside the map/flatMap callback to the
  // outer variable so the catalog-declared builder keeps its live-action coverage.
  function derivedCollection(node) {
    for (let p = node.parent; p; p = p.parent) {
      if (ts.isCallExpression(p)) {
        const callee = p.expression;
        const method = ts.isPropertyAccessExpression(callee) ? callee.name.text : ref(callee);
        if (/^(map|flatMap)$/.test(method)) {
          let q = p.parent;
          if (ts.isParenthesizedExpression(q)) q = q.expression;
          if (ts.isVariableDeclaration(q)) return ref(q.name);
        }
      }
    }
    return "";
  }
  // A projected list can be bypassed without adding a button. Keep its source and
  // compare launches separately so a second call in an existing handler counts too.
  function messageAction(node) {
    const owner = ts.findAncestor(node, p => functionNode(p) && actions.includes(ref(p.name)));
    if (!owner) return;
    const host = ref(owner.name);
    if (ts.isCallExpression(node)) {
      const name = ref(node.expression);
      if (/(^|\.)(openExport|openExportDialog|openShareImage|openShareMessage|openShareSelection|mountShareImage|startPick)$/.test(name))
        add(node, "message action", {}, name, "", host);
      if (host === "useMessageActions" && name === "project" ||
          /^(useMessageFooter|useMessageActions|useCanPickMessages|messageMoreVisibility|pickActionVisible|selectionMenuEntries)$/.test(name))
        filters.push(host + ":" + compact(node));
      if (/^(visible\w*|rows|\w+\.(pinned|more|visible))\.(map|flatMap)$/.test(name))
        filters.push(host + ":" + name);
    } else if (ts.isPropertyAccessExpression(node)) {
      add(node, "message action", {}, ref(node), "", host);
    } else if (ts.isBinaryExpression(node) || ts.isElementAccessExpression(node)) {
      filters.push(host + ":" + compact(node));
    } else if (jsx(node)) {
      if (!/^(MessageMenu|ReplyBar|TouchReplyBar|SelectionMenu)$/.test(ref(opening(node).tagName))) return;
      const fields = props(node);
      for (const prop of ["placements", "rows", "primary"]) {
        if (fields[prop]) add(node, "feed " + prop, {}, compact(fields[prop]), "", host);
      }
    }
  }
  // A mode can bypass its placement without mounting a control. Compare only display inputs,
  // leaving transcript data, the body, styles and labels out of the signature.
  //
  // The fold projection converged onto one derived `foldBackground` model
  // (`assistant.main_background_folded`, #35466); the legacy leader-timeline and routine-relay
  // option vocabulary is being retired. The guard therefore keeps the *semantic* contract rather
  // than the old exact statement/option spelling: a retired option may be removed (a base-only
  // identity), but its value may not be hard-coded and it may not be introduced into a host that
  // never owned it. The core fold decision stays derived and can never become a literal.
  //
  // `background`, `main` and `pushGrading` are the retained fold inputs: dropping one from a
  // chatLines options object silently disables folding, so each surviving call also emits a
  // presence filter whose loss fails the ratchet. Only the two retired legacy options are
  // removal-tolerant.
  const retainedChatOptions = new Set(["background", "main", "pushGrading"]);
  // A fold value is a hard-coded constant when its boolean outcome is fixed without runtime
  // input: a literal keyword/primitive, the global `undefined`/`NaN`/`Infinity`, `void …`,
  // a unary composition of constants (`!true`, `-1`), or a binary composition whose result is
  // forced by a constant side (`true || isMain`, `isMain && false`, `0 ?? isMain`). A reference
  // such as `isMain` stays derived, including `!isMain` and `isMain || other`.
  function foldTruthiness(node) {
    // Tri-state: true/false when syntax fixes a node's truthiness, undefined when it depends on
    // a runtime reference or on a composition this guard does not fold.
    const value = unwrap(node);
    if (!value) return undefined;
    if (value.kind === ts.SyntaxKind.TrueKeyword) return true;
    if (value.kind === ts.SyntaxKind.FalseKeyword || value.kind === ts.SyntaxKind.NullKeyword) return false;
    if (value.kind === ts.SyntaxKind.NumericLiteral) return Number(value.text) !== 0;
    if (value.kind === ts.SyntaxKind.StringLiteral || value.kind === ts.SyntaxKind.NoSubstitutionTemplateLiteral)
      return value.text.length > 0;
    if (value.kind === ts.SyntaxKind.Identifier) {
      if (value.text === "undefined" || value.text === "NaN") return false;
      if (value.text === "Infinity") return true;
      return undefined;
    }
    if (value.kind === ts.SyntaxKind.VoidExpression) return false;
    if (value.kind === ts.SyntaxKind.PrefixUnaryExpression) {
      if (value.operator === ts.SyntaxKind.ExclamationToken) {
        const inner = foldTruthiness(value.operand);
        return inner === undefined ? undefined : !inner;
      }
      if (value.operator === ts.SyntaxKind.MinusToken || value.operator === ts.SyntaxKind.PlusToken) {
        const operand = unwrap(value.operand);
        if (operand && operand.kind === ts.SyntaxKind.NumericLiteral) return Number(operand.text) !== 0;
      }
    }
    return undefined;
  }
  function foldNullish(node) {
    // Tri-state for a `??` left operand: true for null/undefined/void, false for a constant
    // defined value (0, false, "", ...), undefined for a runtime reference.
    const value = unwrap(node);
    if (!value) return undefined;
    if (value.kind === ts.SyntaxKind.NullKeyword || value.kind === ts.SyntaxKind.VoidExpression) return true;
    if (value.kind === ts.SyntaxKind.Identifier && value.text === "undefined") return true;
    if ([ts.SyntaxKind.TrueKeyword, ts.SyntaxKind.FalseKeyword, ts.SyntaxKind.NumericLiteral,
         ts.SyntaxKind.StringLiteral, ts.SyntaxKind.NoSubstitutionTemplateLiteral].includes(value.kind))
      return false;
    // A unary `!` result is always a defined boolean, hence never nullish.
    if (value.kind === ts.SyntaxKind.PrefixUnaryExpression &&
        value.operator === ts.SyntaxKind.ExclamationToken) return false;
    return undefined;
  }
  function foldShortCircuitConstant(value) {
    const op = value.operatorToken.kind;
    if (op === ts.SyntaxKind.BarBarToken) {
      // `a || b` is forced truthy by a truthy constant on either side; a falsy constant left
      // drops out and leaves the right side to decide.
      const left = foldTruthiness(value.left);
      const right = foldTruthiness(value.right);
      if (left === true || right === true) return true;
      if (left === false) return foldIsConstant(value.right);
      return false;
    }
    if (op === ts.SyntaxKind.AmpersandAmpersandToken) {
      // `a && b` is forced falsy by a falsy constant on either side; a truthy constant left
      // drops out and leaves the right side to decide.
      const left = foldTruthiness(value.left);
      const right = foldTruthiness(value.right);
      if (left === false || right === false) return true;
      if (left === true) return foldIsConstant(value.right);
      return false;
    }
    // `a ?? b`: a defined constant left wins; a nullish constant left leaves the right to decide.
    const leftNullish = foldNullish(value.left);
    if (leftNullish === false) return true;
    if (leftNullish === true) return foldIsConstant(value.right);
    return false;
  }
  function foldIsConstant(node) {
    const value = unwrap(node);
    if (!value) return false;
    if ([ts.SyntaxKind.TrueKeyword, ts.SyntaxKind.FalseKeyword, ts.SyntaxKind.NullKeyword,
         ts.SyntaxKind.NumericLiteral, ts.SyntaxKind.StringLiteral, ts.SyntaxKind.NoSubstitutionTemplateLiteral]
        .includes(value.kind)) return true;
    if (value.kind === ts.SyntaxKind.Identifier && ["undefined", "NaN", "Infinity"].includes(value.text))
      return true;
    if (value.kind === ts.SyntaxKind.VoidExpression) return true;
    if (value.kind === ts.SyntaxKind.PrefixUnaryExpression) return foldIsConstant(value.operand);
    if (ts.isBinaryExpression(value)) {
      const op = value.operatorToken.kind;
      if (op === ts.SyntaxKind.AmpersandAmpersandToken ||
          op === ts.SyntaxKind.BarBarToken || op === ts.SyntaxKind.QuestionQuestionToken)
        return foldShortCircuitConstant(value);
      return foldIsConstant(value.left) && foldIsConstant(value.right);
    }
    return false;
  }
  function foldClass(node) {
    const value = unwrap(node);
    if (!value) return "absent";
    return foldIsConstant(value) ? "literal" : "derived";
  }
  // Value of an object-literal property; a shorthand `{ key }` resolves to the same-name reference.
  function objectPropertyValue(expression, name) {
    const object = unwrap(expression);
    if (!object || !ts.isObjectLiteralExpression(object)) return undefined;
    const property = object.properties.find(p =>
      (ts.isPropertyAssignment(p) || ts.isShorthandPropertyAssignment(p)) && ref(p.name) === name);
    if (!property) return undefined;
    return property.initializer ?? property.name;
  }
  function displayMode(node) {
    const name = ts.isCallExpression(node) ? ref(node.expression) : "";
    const owner = ts.findAncestor(node, p => functionNode(p) && Object.hasOwn(displays, ref(p.name)));
    if (!owner) return;
    const host = ref(owner.name);
    if (name === "chatLines" || name === "projectChatLines") {
      const options = unwrap(node.arguments[1]);
      if (options && ts.isObjectLiteralExpression(options)) {
        // One identity per option. Changing a value or adding an option to another host adds a head
        // identity (fails). Removing a retired option drops only that base-only identity (allowed);
        // removing a retained fold input additionally loses its presence filter below (fails).
        const props = options.properties.filter(p => ts.isSpreadAssignment(p) ||
          /^(background|main|leaderTimelineMode|foldRoutineRelayReplies|pushGrading)$/.test(ref(p.name)));
        if (props.length) {
          for (const prop of props) add(node, "display mode", {}, compact(prop), "", host);
        } else {
          add(node, "display mode", {}, "legacy", "", host);
        }
        for (const prop of props) {
          if (ts.isSpreadAssignment(prop)) continue;
          const option = ref(prop.name);
          if (retainedChatOptions.has(option)) filters.push(host + ":chat-option:" + option);
        }
      } else if (options) {
        add(node, "display mode", {}, compact(options), "", host);
      } else {
        add(node, "display mode", {}, "legacy", "", host);
      }
    } else if (/^(projectMessageProcessBlocks|useMessageProcessBlocks|showsTurnUsage)$/.test(name)) {
      // Stable placement gates keep their exact call text, including an added override wrapper.
      filters.push(host + ":" + compact(ts.isBinaryExpression(node.parent) ? node.parent : node));
    } else if (/^(projectMessageDisplayMode|useMessageDisplayMode)$/.test(name)) {
      // The projection chain's arguments evolve with the fold convergence, so pin presence and call
      // shape only. Argument simplification keeps these tokens; deleting the call or wrapping it in
      // `override || projection(...)` loses the direct token and fails.
      filters.push(host + ":projection-call:" + name);
      filters.push(host + ":projection-" + (branch(node.parent) ? "override" : "direct") + ":" + name);
    } else if ((ts.isVariableDeclaration(node) || ts.isReturnStatement(node))) {
      if (host === "showsTurnUsage") {
        // The turn-usage gate is stable: pin its exact declaration and return.
        filters.push(host + ":" + compact(node));
      } else if (host === "projectMessageDisplayMode") {
        if (ts.isVariableDeclaration(node) && ref(node.name) === "foldBackground") {
          filters.push(host + ":foldBackground=" + foldClass(node.initializer));
        } else if (ts.isReturnStatement(node) &&
                   objectPropertyValue(node.expression, "foldBackground") !== undefined) {
          filters.push(host + ":returns-foldBackground");
        }
      } else if (host === "projectTurnDisplay" && ts.isReturnStatement(node)) {
        // `fullFold` is the projected fold decision. It must stay derived; replacing its value with
        // a literal loses the derived token. Read from the return so inline and hoisted forms match.
        const fullFold = objectPropertyValue(node.expression, "fullFold");
        if (fullFold !== undefined) filters.push(host + ":fullFold=" + foldClass(fullFold));
      }
    }
  }
  // Optional entries can acquire stricter gates. Required controls must keep their reachability
  // and handlers, including atomic actions that don't count as additions in the ordinary comparison.
  // #40706 retires the stopped-line surface: these symbols leave the composer-essential vocabulary
  // (the deleted file is also skipped as a verified retirement path by changed_ratchets.py).
  const retiredEssential = {
    "web/src/views/shell/chat/ChatView.tsx": new Set(["stoppedLine", "StoppedAgentLine"]),
    "web/src/views/shell/chat/ReadOnlyAgentLine.tsx": new Set(["canResume", "resumeAgent"]),
  };
  const retiredNames = retiredEssential[source.fileName.replace(/\\/g, "/")];
  function protect(node, name, fields) {
    if (essential[name] !== "bindings") return;
    if (retiredNames?.has(name)) return;
    const inputs = ["onClick", "onStop", "onSend", "onRetry", "disabled", "busy", "canApprove", "canReview"];
    const guards = inputs.filter(key => fields[key]).map(key => key + "=" + compact(fields[key]));
    for (let p = node; p && !functionNode(p); p = p.parent) {
      if (jsx(p) && props(p).hidden) guards.push("hidden=" + compact(props(p).hidden));
    }
    let visible = visibility(node);
    // The command-waiting gate now keys off the direct-send capability instead of the old canCompose alias.
    if (source.fileName.endsWith("views/shell/chat/ChatView.tsx") && name === "CommandWaitingNotice")
      visible = visible.replace(/\bcanCompose\b/g, "canDirectSend");
    // #41029: PromptCacheNotice used to shadow ContextRestartNotice as the true branch of a ternary;
    // retiring PromptCacheNotice drops that negated branch while ContextRestartNotice keeps its own gate.
    if (source.fileName.endsWith("views/shell/chat/ChatView.tsx") && name === "ContextRestartNotice")
      visible = visible.replace(
        " && !session && promptCache && promptCacheCold && !archivedHere && !session.archived && !session.is_subagent && !session.read_only_reason && !compacting",
        "",
      );
    // startNew keeps its onClick handler; the disabled/busy gate belonged to the removed resume flow.
    const keptGuards = source.fileName.endsWith("views/shell/chat/ReadOnlyAgentLine.tsx") && name === "startNew"
      ? guards.filter(guard => !/^(disabled|busy)=/.test(guard))
      : guards;
    filters.push(name + ":essential " + visible + " " + keptGuards.join(","));
  }
  function isObjectEntry(fields, list) {
    return Boolean(
      fields.click || fields.onSelect || fields.onClick || fields.onPress ||
      fields.role && /Menu|quit|close|reload|toggleDevTools/.test(ref(fields.role)) ||
      (fields.label || fields.title) && (fields.action || fields.run || fields.href || fields.role) ||
      lists.test(list) && (fields.key || fields.id || fields.value || fields.action || fields.run) ||
      fields.id && (fields.clients || fields.hosts || fields.surfaces || fields.positions)
    );
  }
  function visit(node) {
    const firstFilter = filters.length;
    if (checkRoots) rootEntry(node);
    if (config.moduleHosts && (moduleHost || feature || ts.isCallExpression(node))) moduleEntry(node);
    if (composer && ts.isVariableDeclaration(node) && ref(node.name) === "toolbar" && ref(node.initializer) === "composerPlacements.inComposer")
      filters.push("toolbar:composerPlacements.inComposer");
    if (essential && ts.isVariableDeclaration(node) && node.initializer &&
        essential[ref(node.name)] === "builders" && !retiredNames?.has(ref(node.name))) {
      let initializer = compact(node.initializer);
      // #40706: sendability is the derived canCompose (= direct send or resume-on-send); normalize the
      // pre-refactor sessionCan("send") spelling so the stable gate token survives the rename.
      if (source.fileName.endsWith("views/shell/chat/ChatView.tsx") && ref(node.name) === "composerDisabled")
        initializer = initializer.replace('sessionCan(session,"send")', "canCompose");
      // The stopped-line/resume predicate moved from (!stoppedLine || terminalAvailable === false) to
      // !resumeOnSend; both express the same "not resumable on send" gate.
      if (source.fileName.endsWith("views/shell/chat/ChatView.tsx") && ref(node.name) === "readOnlyContinue")
        initializer = initializer.replace("(!stoppedLine||terminalAvailable===false)", "!resumeOnSend");
      filters.push(ref(node.name) + ":essential " + initializer);
    }
    if (essential && ts.isIdentifier(node) && (ts.isJsxExpression(node.parent) || branch(node.parent)))
      protect(node, node.text, {});
    if (displays && (ts.isCallExpression(node) || ts.isVariableDeclaration(node) || ts.isReturnStatement(node))) displayMode(node);
    if (actions && (ts.isCallExpression(node) || jsx(node) ||
        ts.isPropertyAccessExpression(node) && ref(node) === "batch.select" ||
        ts.isElementAccessExpression(node) && ref(node.expression) === "bindings" ||
        ts.isBinaryExpression(node) && ts.isStringLiteralLike(node.right) && node.right.text === "hidden")) messageAction(node);
    if (jsx(node)) {
      const local = ref(opening(node).tagName), fields = props(node);
      const shadowed = Boolean(imports[local]) && isShadowed(node, local);
      const imported = imports[local]?.[1];
      const name = imported && imported !== "default" ? imported : local;
      if (essential) {
        protect(node, name, fields);
        protect(node, ref(fields.onClick), fields);
      }
      const composerTool = composer && (/Tool$/.test(name) || fields["data-ui-placement"] || fields.placementId);
      const input = name === "input" && /^(checkbox|radio|button|submit)$/.test(ref(fields.type));
      // A bare status or a claimed placement in message content is a feature even without a click handler.
      const messageMark = messages && (fields["data-badge"] || fields["data-ui-placement"] || fields.placementId ||
        ref(fields.role) === "status");
      const control = composerTool || messageMark || controls.has(name) || component.test(name) || input || name === "a" || name === "option" ||
        fields.onClick || fields.onPress || fields.onSelect || /^(button|switch|link|menuitem)$/.test(ref(fields.role));
      const banner = banners && !control && !/^(React\.)?(Suspense|Fragment)$/.test(name) &&
        (/^[A-Z]/.test(local) || /^(aside|output)$/.test(name) || /^(alert|status|banner)$/.test(ref(fields.role)) ||
          node.children?.some(child => ts.isJsxText(child) && child.text.trim() ||
            ts.isJsxExpression(child) && child.expression && ref(child.expression) !== "children" &&
              !branch(child.expression) && !jsx(child.expression))) &&
        bannerOwner(node, banners);
      if (control || banner || /^[A-Z]/.test(local) || rows && (name === "img" || name === "svg")) {
        add(node, control ? name : "mount", fields, "", local, "", banner);
        if (shadowed) entries.at(-1).shadowed = true;
      }
      const placement = fields["data-ui-placement"];
      if (banner && placement && ts.isIdentifier(placement)) entries.at(-1).bannerImport = imports[placement.text];
      for (const prop of ["items", "actions", "more", "toolbar", "overflow"]) {
        const feed = fields[prop];
        if (feed && ref(feed)) {
          add(node, "feed " + prop, {}, ref(feed));
          if (!shadowed) entries.at(-1).feedHost = local;
        }
      }
    } else if (ts.isObjectLiteralExpression(node) && !offers.has(node)) {
      const fields = props(node), list = collection(node);
      // An explicit opt-in is a registered, hidden default. Retain any other expression for comparison.
      if (source.fileName === "browser-extension/lib/storage.js" && ts.isReturnStatement(node.parent)) {
        for (const key of popupPreferences.values()) {
          if (!fields[key]) continue;
          const value = compact(fields[key]);
          if (value === `raw[STORAGE_KEYS.${key}]===true` || value === "false")
            add(node, "opt-in preference", {}, key);
          else add(node, "entry preference", { visible: fields[key] }, key);
        }
      }
      if (isObjectEntry(fields, list)) {
        const wbRegion = workbenchRegionDescriptor(fields, list);
        add(node, "item " + list, fields);
        if (wbRegion) entries.at(-1).workbenchRegion = wbRegion;
        for (const prop of ["clients", "hosts", "surfaces", "positions", "platforms", "formFactors"]) {
          const values = fields[prop];
          if (values && ts.isArrayLiteralExpression(values))
            for (const item of values.elements) {
              add(item, prop + " " + key(fields, ["id", "key"]), {}, ref(item));
              if (wbRegion && prop === "clients") entries.at(-1).workbenchRegion = wbRegion;
            }
        }
      }
    } else if (ts.isArrayLiteralExpression(node) || ts.isCallExpression(node) &&
               /^(push|unshift|concat)$/.test(node.expression.name?.text)) {
      const list = ts.isCallExpression(node) ? ref(node.expression.expression) : (collection(node) || derivedCollection(node));
      if (lists.test(list) || list === "items" || list === "out") {
        for (const item of node.elements ?? node.arguments) {
          // Row collections such as the sidebar hover-card progress list are built by
          // pushing stable row descriptors (`{key,title}`); credit descriptors that the
          // object-literal branch will not already record so a catalog-declared `items`
          // builder keeps its live coverage without double-counting action items.
          const rowDescriptor = list === "items" && ts.isObjectLiteralExpression(item) && !offers.has(item);
          const rowFields = rowDescriptor ? props(item) : {};
          const isRow = rowDescriptor &&
            !isObjectEntry(rowFields, collection(item)) &&
            (rowFields.key || rowFields.id) &&
            (rowFields.title || rowFields.label || rowFields.name);
          if (ts.isStringLiteralLike(item) || ts.isIdentifier(item) || ts.isPropertyAccessExpression(item) ||
              ts.isCallExpression(item) || ts.isSpreadElement(item) || isRow)
            add(item, "item " + list, isRow ? rowFields : {},
                target(ts.isSpreadElement(item) ? item.expression : item), "", isRow ? list : "");
        }
      }
    }
    if (ts.isSpreadElement(node) && ts.isArrayLiteralExpression(node.parent) &&
        node.parent.elements.length > 1 && /ordered|sorted|\.sort\(/i.test(compact(node.expression))) {
      for (const item of node.parent.elements)
        if (item !== node) add(item, "after ordering", {}, target(ts.isSpreadElement(item) ? item.expression : item));
    }
    if (ts.isIfStatement(node) && /\.visibility\s*[!=]==?\s*["'](?:hidden|pinned|more)["']/.test(node.expression.getText()))
      filters.push(compact(node.expression));
    if (ts.isCallExpression(node)) {
      const name = ref(node.expression), arg = ref(node.arguments[0]);
      if (/\.contextMenus\.create$/.test(name) && node.arguments[0] && ts.isObjectLiteralExpression(node.arguments[0]))
        add(node, "context menu", props(node.arguments[0]));
      if (essential?.[name] === "bindings") {
        const control = ts.findAncestor(node, jsx);
        if (control) protect(control, name, props(control));
      }
      if (composer && composerProjections.has(name)) {
        const owner = ts.findAncestor(node, p => functionNode(p) && composer.includes(ref(p.name)));
        if (owner) filters.push(ref(owner.name) + ":" + (name === "toolbar.map" ? name : compact(node)));
      }
      const popup = source.fileName === "browser-extension/popup.js";
      if (name.endsWith(".addEventListener") && (arg === "click" || popup && arg === "change")) {
        const owner = popup ? ref(node.expression.expression) : "";
        if (arg === "change" && preferenceSave(owner, node.arguments[1]))
          add(node, "opt-in preference", {}, name, "", owner);
        else add(node, arg, { click: node.arguments[1] }, name, "", owner);
      }
      if (source.fileName === "desktop/src/main.ts" && (name === "appMenuTemplate" || name === "installTray")) {
        const handlers = node.arguments.at(-1);
        if (handlers && ts.isObjectLiteralExpression(handlers)) {
          for (const [key, click] of Object.entries(props(handlers))) add(node, "menu binding", { click }, key, "", name);
        } else add(node, "menu binding", { click: handlers }, name, "", name);
      }
      if (name.endsWith(".createElement") && /^(button|a|option)$/.test(arg)) add(node, arg);
      if (/\.(?:filter|sort|toSorted)$/.test(name) && /action|menu|toolbar|placement|visible|hidden|pinned/i.test(compact(node)))
        filters.push(name + ":" + node.arguments.map(compact).join(","));
      const projectionOwner = ts.findAncestor(node, p => functionNode(p));
      if (/^project/.test(ref(projectionOwner?.name)) && /\.get$/.test(name) && node.arguments.length === 1)
        filters.push(ref(projectionOwner.name) + ":placement-gate:" + compact(node.parent));
      if (name === "resolveConversationHeaderPlacements") filters.push(name + ":" + ref(node.arguments[1]));
      if (name.endsWith(".concat") && /ordered|sorted|\.sort\(|placement/i.test(compact(node.expression)))
        for (const item of node.arguments) add(item, "after ordering", {}, target(item));
    }
    if (facts.filter) {
      for (let i = firstFilter; i < filters.length; i++) facts.filter(node, filters[i]);
    }
    ts.forEachChild(node, visit);
    // Count a placed text span only if no nested mark claimed its placement.
    if (rows && jsx(node) && ref(opening(node).tagName) === "span") {
      const fields = props(node);
      const placement = fields["data-ui-placement"] ?? fields.placementId;
      if (placement && !claimedPlacements.has(placement)) add(node, "mount", fields, "", "span");
    }
  }
  visit(source);
  return { entries, filters, overlays, contributions };
}

const containsNode = (parent, node) => parent && parent.pos <= node.pos && node.end <= parent.end;

// Follow only literal fields and slots whose destination is known. A default expression
// belongs to its own binding even when the value being destructured is opaque.
function destructuredOwner(pattern, initExpr, node) {
  const nested = pattern.elements.find(item => containsNode(item, node));
  if (nested && ts.isBindingElement(nested)) {
    if (!ts.isIdentifier(nested.name)) return destructuredOwner(nested.name, nested.initializer, node);
    return containsNode(nested.initializer, node) ? nested : undefined;
  }
  const init = unwrap(initExpr);
  if (!init) return;
  if (ts.isObjectBindingPattern(pattern) && ts.isObjectLiteralExpression(init)) {
    const field = init.properties.find(item => containsNode(item, node));
    if (!field || !(ts.isPropertyAssignment(field) || ts.isMethodDeclaration(field))) return;
    const staticKey = key => ts.isIdentifier(key) || ts.isStringLiteralLike(key) || ts.isNumericLiteral(key);
    if (!staticKey(field.name) || init.properties.some(other => other !== field &&
        (ts.isSpreadAssignment(other) || !staticKey(other.name) || other.name.text === field.name.text))) return;
    const elem = pattern.elements.find(item => !item.dotDotDotToken && staticKey(item.propertyName ?? item.name) &&
      (item.propertyName ?? item.name).text === field.name.text);
    if (!elem) return;
    if (ts.isIdentifier(elem.name)) return elem;
    if (ts.isPropertyAssignment(field)) return destructuredOwner(elem.name, field.initializer, node);
  }
  if (ts.isArrayBindingPattern(pattern) && ts.isArrayLiteralExpression(init)) {
    const idx = init.elements.findIndex(item => containsNode(item, node));
    const elem = pattern.elements[idx];
    if (!elem || ts.isOmittedExpression(elem) || init.elements.slice(0, idx + 1).some(ts.isSpreadElement) ||
        pattern.elements.slice(0, idx + 1).some(item => item.dotDotDotToken)) return;
    return ts.isIdentifier(elem.name) ? elem : destructuredOwner(elem.name, init.elements[idx], node);
  }
}

function valueOwner(owner, node) {
  return ts.isVariableDeclaration(owner) && !ts.isIdentifier(owner.name)
    ? destructuredOwner(owner.name, owner.initializer, node) : owner;
}

// Split proofs are requested only for a lost filter and a possible new file. Bind one snapshot
// blob at a time. The checker supplies lexical identity (including shadowing and shorthand
// properties), while Python resolves module edges against that snapshot's Git objects.
function splitFacts(source, config, withCode) {
  const path = source.fileName;
  const program = ts.createProgram([path], { noResolve: true, noLib: true, allowJs: true, types: [] }, {
    getSourceFile: name => name === path ? source : undefined,
    getDefaultLibFileName: () => "", getCurrentDirectory: () => "", getDirectories: () => [],
    fileExists: name => name === path, readFile: name => name === path ? source.text : undefined,
    getCanonicalFileName: name => name, useCaseSensitiveFileNames: () => true, getNewLine: () => "\n",
  });
  const checker = program.getTypeChecker();
  const uses = [], stars = [], forwards = Object.create(null);
  const imports = new Map(), definitions = new Map(), exposed = new Map(), parents = new Map();
  // Dynamic imports and namespace aliases contribute to reachability, but their
  // declarations are local bindings when comparing statements.
  const aliases = new Map(), code = new Map(), refs = new Map();
  const symbol = id => checker.getSymbolAtLocation(id);
  const has = (node, kind) => node.modifiers?.some(m => m.kind === kind);

  function bind(name, register) {
    if (ts.isIdentifier(name)) register(name, name.text);
    else for (const item of name.elements) {
      if (!ts.isOmittedExpression(item) && !item.dotDotDotToken && ts.isIdentifier(item.name))
        register(item.name, (item.propertyName ?? item.name).text);
    }
  }
  function namespace(name, spec) {
    bind(name, (id, key) => aliases.set(symbol(id), [spec, ts.isIdentifier(name) ? null : key]));
  }
  function member(node) {
    const p = node.parent;
    if (ts.isPropertyAccessExpression(p) && p.expression === node) return p.name.text;
    if (ts.isElementAccessExpression(p) && p.expression === node && ts.isStringLiteralLike(p.argumentExpression))
      return p.argumentExpression.text;
  }
  function dynamic(call, stmt) {
    const spec = call.arguments[0];
    if (!spec || !ts.isStringLiteralLike(spec)) return;
    refs.get(stmt)?.set("import:" + spec.text, ["dynamic", spec.text, spec.text, null]);
    let value = call;
    while (ts.isParenthesizedExpression(value.parent)) value = value.parent;
    if (ts.isAwaitExpression(value.parent)) {
      value = value.parent;
      while (ts.isParenthesizedExpression(value.parent)) value = value.parent;
      if (ts.isVariableDeclaration(value.parent) && value.parent.initializer === value) namespace(value.parent.name, spec.text);
      else uses.push([spec.text, member(value) ?? null]);
    } else if (member(value) === "then" && ts.isCallExpression(value.parent.parent)) {
      const callback = value.parent.parent.arguments[0];
      if (callback && functionNode(callback) && callback.parameters.length)
        namespace(callback.parameters[0].name, spec.text);
    } else uses.push([spec.text, null]);
  }
  function expose(name, local) {
    const edge = imports.get(local) ?? aliases.get(local);
    if (edge) {
      if (edge[1] !== null) forwards[name] = edge;
    } else if (definitions.has(local)) exposed.set(name, local);
  }
  for (const stmt of source.statements) {
    const spec = stmt.moduleSpecifier?.text;
    if (withCode && !ts.isImportDeclaration(stmt) && !(ts.isExportDeclaration(stmt) && !stmt.moduleSpecifier) &&
        !(ts.isExportAssignment(stmt) && ts.isIdentifier(stmt.expression))) {
      code.set(stmt, statementDigest(stmt, source));
      refs.set(stmt, new Map());
    }
    if (ts.isImportDeclaration(stmt)) {
      const clause = stmt.importClause;
      if (!clause) uses.push([spec, null]);
      if (!clause || clause.isTypeOnly) continue;
      if (clause.name) imports.set(symbol(clause.name), [spec, "default"]);
      const named = clause.namedBindings;
      if (named && ts.isNamespaceImport(named)) imports.set(symbol(named.name), [spec, null]);
      for (const item of named?.elements ?? []) {
        if (!item.isTypeOnly) imports.set(symbol(item.name), [spec, (item.propertyName ?? item.name).text]);
      }
    } else if (!has(stmt, ts.SyntaxKind.DeclareKeyword)) {
      function define(id, owner, key = "0") {
        const local = id ? symbol(id) : owner;
        definitions.set(local, { owner, stmt, key });
        if (has(stmt, ts.SyntaxKind.ExportKeyword))
          exposed.set(has(stmt, ts.SyntaxKind.DefaultKeyword) ? "default" : id.text, local);
      }
      if (ts.isVariableStatement(stmt)) {
        function defineBinding(name, key) {
          if (ts.isIdentifier(name)) define(name, name.parent, key);
          else name.elements.forEach((elem, i) => {
            if (ts.isBindingElement(elem)) defineBinding(elem.name, key + "." + i);
          });
        }
        stmt.declarationList.declarations.forEach((decl, i) => defineBinding(decl.name, String(i)));
      } else if ((ts.isFunctionDeclaration(stmt) && stmt.body) || ts.isClassDeclaration(stmt) || ts.isEnumDeclaration(stmt)) {
        define(stmt.name, stmt);
      } else if (ts.isExportAssignment(stmt) && !stmt.isExportEquals && !ts.isIdentifier(stmt.expression)) {
        exposed.set("default", stmt);
        definitions.set(stmt, { owner: stmt, stmt, key: "0" });
      }
    }
  }

  // The digest covers declarations inside the statement. Record everything it reads
  // outside that scope, including lexical globals that could be shadowed after a move.
  function reference(stmt, name, local) {
    const edge = imports.get(local);
    if (edge) return ["import", name, ...edge];
    if (!local) return ["global", name, null, null];
    const def = definitions.get(local);
    if (def) {
      if (def.stmt === stmt) return;
      if (code.has(def.stmt)) return ["local", name, code.get(def.stmt), def.key];
    } else if (local.declarations?.every(decl => containsNode(stmt, decl))) return;
    return ["ambient", name, null, null];
  }
  function visit(node, owner, stmt = owner) {
    if (ts.isPartOfTypeNode(node) || ts.isInterfaceDeclaration(node) || ts.isTypeAliasDeclaration(node) ||
        has(node, ts.SyntaxKind.DeclareKeyword)) return;
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) dynamic(node, stmt);
    if (ts.isIdentifier(node)) {
      const shorthand = ts.isShorthandPropertyAssignment(node.parent) && node.parent.name === node;
      const tag = ts.isJsxOpeningLikeElement(node.parent) && node.parent.tagName === node;
      if (!shorthand && !tag && (ts.isDeclarationName(node) || ts.isIdentifierName(node))) return;
      const local = shorthand ? checker.getShorthandAssignmentValueSymbol(node.parent) : symbol(node);
      if (withCode) {
        const ref = reference(stmt, node.text, local);
        if (ref) refs.get(stmt).set(node.text, ref);
      }
      if (!local) return;
      const edge = imports.get(local) ?? aliases.get(local);
      if (edge) {
        const name = edge[1] ?? member(node);
        if (name !== undefined) uses.push([edge[0], name]);
        else if (ts.isVariableDeclaration(node.parent) && node.parent.initializer === node)
          namespace(node.parent.name, edge[0]);
      }
      const dependency = definitions.get(local)?.owner;
      const parent = withCode && dependency && valueOwner(owner, node);
      if (parent && dependency !== parent) {
        if (!parents.has(dependency)) parents.set(dependency, new Set());
        parents.get(dependency).add(parent);
      }
    }
    ts.forEachChild(node, child => visit(child, owner, stmt));
  }
  for (const stmt of source.statements) {
    if (ts.isImportDeclaration(stmt)) continue;
    if (ts.isExportDeclaration(stmt)) {
      if (stmt.isTypeOnly) continue;
      const spec = stmt.moduleSpecifier?.text;
      if (stmt.moduleSpecifier) refs.get(stmt)?.set("export:" + spec, ["dynamic", spec, spec, null]);
      if (!stmt.exportClause) stars.push(spec);
      for (const item of stmt.exportClause?.elements ?? []) {
        if (item.isTypeOnly) continue;
        if (spec) forwards[item.name.text] = [spec, (item.propertyName ?? item.name).text];
        else expose(item.name.text, checker.getExportSpecifierLocalTargetSymbol(item));
      }
    } else if (ts.isExportAssignment(stmt) && ts.isIdentifier(stmt.expression)) {
      expose("default", symbol(stmt.expression));
    } else if (ts.isVariableStatement(stmt)) {
      if (!has(stmt, ts.SyntaxKind.DeclareKeyword))
        for (const decl of stmt.declarationList.declarations) visit(decl, decl, stmt);
    } else visit(stmt, stmt);
  }
  const result = { uses, forwards, stars, locals: [...exposed.keys()] };
  if (!withCode) return result;

  // A private helper can supply a public binding, as in toolChip's lookup table. Never
  // attribute its filter to an unrelated sibling export. A bare statement runs on load.
  function reachable(owner) {
    if (ts.isExpressionStatement(owner)) return null;
    const seen = new Set([owner]);
    for (const node of seen) for (const parent of parents.get(node) ?? []) seen.add(parent);
    return [...exposed].filter(([, local]) => seen.has(definitions.get(local).owner)).map(([name]) => name);
  }
  const filters = [], occurrences = new Map(), exported = Object.create(null);
  for (const [name, local] of exposed) {
    const def = definitions.get(local);
    if (code.has(def.stmt)) exported[name] = [code.get(def.stmt), def.key];
  }
  function filter(node, value) {
    let owner = node;
    while (owner.parent !== source && !(ts.isVariableDeclaration(owner) && owner.parent.parent.parent === source))
      owner = owner.parent;
    const stmt = owner.parent === source ? owner : owner.parent.parent;
    if (!code.has(stmt)) return;
    const binding = ts.isVariableStatement(stmt) ? stmt.declarationList.declarations.indexOf(owner) : 0;
    // Identical statement tokens preserve traversal order within each declaration.
    const occurrence = occurrences.get(owner) ?? 0;
    occurrences.set(owner, occurrence + 1);
    owner = valueOwner(owner, node);
    if (!owner) return;
    filters.push({ value, statement: code.get(stmt), binding, occurrence, names: reachable(owner) });
  }
  discover(source, bindings(source).imports, () => 0, new Set(), config, { filter });
  const references = [...refs.values()].map(items => [...items.keys()].sort().map(key => items.get(key)));
  return { ...result, code: [...code.values()], refs: references, exported, filters };
}

// Compare whole statements with ordered tokens. Keep literal contents and line boundaries
// (including ASI), skipping trivia and the export modifiers that can change on a split.
function statementDigest(stmt, source) {
  const hash = createHash("sha256");
  let lastLine;
  function scan(node) {
    if (ts.isJSDoc(node) || (node.parent === stmt &&
        (node.kind === ts.SyntaxKind.ExportKeyword || node.kind === ts.SyntaxKind.DefaultKeyword))) return;
    const children = node.getChildren(source);
    if (children.length) return children.forEach(scan);
    const line = source.getLineAndCharacterOfPosition(node.getStart(source)).line;
    hash.update(JSON.stringify([node.kind, line !== lastLine, node.getText(source)]));
    lastLine = source.getLineAndCharacterOfPosition(node.end).line;
  }
  scan(stmt);
  return hash.digest("hex");
}

function analyze(path, text, config, optional, files = { [path]: text }, cache = new Map(), split) {
  const offers = new Set();
  const { container = { shellHeaders: {} }, builders = { menu: [], arrays: {} }, bindings: display = {} } = config;
  const host = path === container.path;
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
  const error = source.parseDiagnostics[0];
  const line = node => source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  if (error) throw new Error(`${path}:${source.getLineAndCharacterOfPosition(error.start).line + 1}: ${error.messageText}`);
  if (split) return splitFacts(source, config, split === "code");
  const { imports, exports, stars, functions } = bindings(source);
  const tables = componentTables(source);
  // Resolve a seam alias only when a JSX binding actually queries it, memoised per analysis, so the snapshot
  // loader fetches just the hook chains the trace uses rather than every hook in a host file.
  const hookDescs = hookDescriptors(source, imports);
  const aliasCache = new Map();
  const seamMissing = new Set();
  function aliasFor(local) {
    if (aliasCache.has(local)) return aliasCache.get(local);
    const descriptor = hookDescs[local];
    let resolved = null;
    if (descriptor) {
      const hookModule = resolveModuleFile(files, path, descriptor.spec, seamMissing);
      if (hookModule) resolved = followBinding(files, cache, hookModule, descriptor.exportedName, 0, seamMissing);
    }
    aliasCache.set(local, resolved);
    return resolved;
  }
  const components = Object.create(null), supplied = [];
  function tag(node) {
    const local = ref(opening(node).tagName);
    const imported = imports[local]?.[1];
    return imported && imported !== "default" ? imported : local;
  }
  const transparent = name => /^(React\.)?(Suspense|Fragment)$/.test(name);

  function collect(body, slots, array) {
    const outer = scope(body, builders.offers);
    const { returns, projected } = outer;
    const nested = new Map();
    // Follow lexical parents so a helper captures its own bindings, even when called from a map callback.
    function bindingsAt(node, name) {
      for (let parent = node.parent; parent && parent !== body; parent = parent.parent) {
        const local = nested.get(parent);
        if (local && (local.values.has(name) || local.writes.has(name) ||
            parent.parameters.some(param => bindsName(param.name, name)))) return local;
      }
      return outer;
    }
    function renderer(call) {
      const callee = unwrap(call.expression);
      if (functionNode(callee)) return callee;
      if (!ts.isIdentifier(callee)) return;
      const local = bindingsAt(call, callee.text);
      if (local === outer) return;
      const value = unwrap(local.values.get(callee.text));
      if (value && functionNode(value)) return value;
    }
    // `const View = VIEWS[kind]; return <View {...props} />` mounts whichever component the key picks, so a tag bound
    // to a lookup in a module-level component table mounts each of the table's components. Imports and local
    // components named like the tag keep their usual meaning.
    function tableChoice(node, local) {
      const { values } = bindingsAt(node, local);
      if (!/^[A-Z]/.test(local) || imports[local] || functions.has(local) || !values.has(local)) return [];
      const members = new Set();
      (function pick(node) {
        node = unwrap(node);
        if (!node) return;
        if (ts.isConditionalExpression(node)) {
          pick(node.whenTrue);
          pick(node.whenFalse);
        } else if (branch(node)) {
          if (node.operatorToken.kind !== ts.SyntaxKind.AmpersandAmpersandToken) pick(node.left);
          pick(node.right);
        } else if (ts.isElementAccessExpression(node) && ts.isIdentifier(unwrap(node.expression))) {
          for (const member of tables.get(unwrap(node.expression).text) ?? []) members.add(member);
        }
      })(values.get(local));
      return [...members];
    }
    const entries = [], resolving = new Set();
    const roots = new Set([...builders.menu, builders.offers]);
    function walk(node, guarded = false, surface = "") {
      node = unwrap(node);
      if (!node) return;
      const next = (child, conditional = guarded) => walk(child, conditional, surface);
      const invoked = ts.isCallExpression(node) && renderer(node);
      if (invoked) {
        follow(invoked);
      } else if (ts.isConditionalExpression(node)) {
        next(node.whenTrue, true);
        next(node.whenFalse, true);
      } else if (branch(node)) {
        next(node.right, true);
      } else if (ts.isIdentifier(node)) {
        if (slots && surface && node.text === builders.offers) {
          entries.push({ surface, name: "action", id: "unfiltered offers", guarded, line: line(node) });
        } else if (!slots || !surface || !roots.has(node.text)) variable(node.text, guarded, surface, bindingsAt(node, node.text));
      } else if (ts.isArrayLiteralExpression(node)) {
        node.elements.forEach(item => next(item));
      } else if (ts.isSpreadElement(node)) {
        next(node.expression);
      } else if (surface && ts.isCallExpression(node) && node.expression.name?.text === "concat") {
        next(node.expression.expression);
        node.arguments.forEach(item => next(item));
      } else if (surface === "overflow" && ts.isCallExpression(node) &&
                 ref(node.expression) === "wrapHeaderMenu") {
        // Usage attribution wraps the existing menu list without adding or removing entries.
        node.arguments.forEach(item => next(item));
      } else if (ts.isCallExpression(node) && ["map", "flatMap"].includes(node.expression.name?.text)) {
        const callback = node.arguments[0];
        if (callback && functionNode(callback)) follow(callback);
      } else if (surface === "overflow" && ts.isCallExpression(node) && ts.isIdentifier(node.expression) &&
                 (ts.isArrayLiteralExpression(node.parent) || ts.isCallExpression(node.parent))) {
        entries.push({ surface, name: "action", id: `factory=${ref(node.expression)}`, guarded, line: line(node) });
      } else if (surface && ts.isObjectLiteralExpression(node)) {
        const fields = props(node);
        if (surface === "panel") {
          walk(fields.openPage, guarded, "panel launcher");
          for (const field of ["lead", "beside", "eyebrow"]) walk(fields[field], guarded, "toolbar");
          walk(fields.items, guarded, "overflow");
          return;
        }
        const id = key(fields, ["id", "key", "placementId"]);
        const offer = projected && surface === "offers" && fields.id && ts.isIdentifier(fields.id) ? imports[fields.id.text] : null;
        if (offer) offers.add(node);
        if (id || fields.onSelect || fields.onClick) entries.push({ surface, name: "action", id, offer, guarded,
          target: operation(fields), condition: visibility(node), line: line(node) });
      } else if (ts.isJsxFragment(node)) {
        node.children.forEach(child => next(child));
      } else if (jsx(node)) {
        const name = tag(node), fields = props(node);
        const local = ref(opening(node).tagName);
        const knownHost = name === "ChatView" || name === container.component;
        // A component reached through a typed seam (`const { ChatView } = useChatSurface()`) resolves to the host
        // module via the snapshot map; treat that binding like the literal host import for supplied-prop tracing.
        // The alias can spell the host's pre-move path while config carries the post-move path (or vice versa);
        // the injected move table equates them without weakening recognition of any other module.
        const seamHost = sameConfiguredHost(aliasFor(local), container.path, config.pathRenames);
        const suppliedProps = fields.headerActions || fields.actions || fields.panel;
        const embedded = fields.embedded;
        const hidden = (name === "ChatView" || fields.headerActions) && embedded &&
          (ts.isJsxAttribute(embedded.parent) || embedded.kind === ts.SyntaxKind.TrueKeyword);
        if (!slots && !hidden && (knownHost ? imports[local] || host || seamHost : imports[local] && suppliedProps)) {
          const start = entries.length;
          if (!fields.panel || !ts.isObjectLiteralExpression(fields.panel)) {
            walk(fields.headerActions ?? fields.actions);
          }
          walk(fields.panel, false, "panel");
          if (entries.length > start) supplied.push({ local, mounts: entries.splice(start) });
        }
        // The host guard resolves supplied props by import path. Keep unrelated components as mounts.
        if (!slots && knownHost && (imports[local] || host || seamHost)) return;
        if (independent(name) && surface !== "panel launcher") return;
        const interactive = controls.has(name) || /^(a|input|select|textarea)$/.test(name) || !!fields.onClick;
        const children = node.children ?? [];
        const mounts = [];
        if (!transparent(name) && (interactive || /^[A-Z]/.test(name))) {
          const id = key(fields, ["data-ui-placement", "placementId", "id", "key"]);
          const primitive = controls.has(name) || [display.menu, display.toolbar, display.shell].includes(name);
          const chosen = tableChoice(node, local);
          for (const member of chosen.length ? chosen : [local]) {
            const imported = imports[member]?.[1];
            const mount = { name: !chosen.length ? name : imported && imported !== "default" ? imported : member,
              local: member, id, target: operation(fields), condition: visibility(node), hint: key(fields, ["testId", "data-testid"]),
              interactive, primitive, guarded: guarded || chosen.length > 0, bucket: surface || "toolbar", line: line(node) };
            mounts.push(mount);
            entries.push(mount);
          }
        }
        if (name === display.shell) next(fields.end);
        if (name === display.toolbar) {
          walk(fields.actions ?? fields.action, guarded, "toolbar actions");
          return;
        }
        if (independent(name)) return;
        if (name === display.menu) walk(fields.items, guarded, "overflow");
        if (transparent(name)) next(fields.fallback, true);
        const start = entries.length;
        if (name === display.menu) children.forEach(child => walk(child, guarded, "overflow"));
        else if (!controls.has(name)) children.forEach(child => next(child));
        for (const mount of mounts) mount.wrapper = entries.length > start;
      }

      // Only returned expressions contribute mounts. Leave handlers and unused declarations alone.
      function follow(fn) {
        if (resolving.has(fn) || fn.asteriskToken) return;
        resolving.add(fn);
        const local = scope(fn.body);
        nested.set(fn, local);
        for (const [result, condition] of local.returns) next(result, guarded || condition);
        nested.delete(fn);
        resolving.delete(fn);
      }
    }
    function variable(name, guarded, surface, { values, writes } = outer) {
      const binding = values.get(name) ?? writes.get(name);
      if (!binding || resolving.has(binding)) return;
      resolving.add(binding);
      walk(values.get(name), guarded, surface);
      for (const [arg, conditional] of writes.get(name) ?? []) walk(arg, guarded || conditional, surface);
      resolving.delete(binding);
    }
    if (array) {
      variable(array, false, "actions");
    } else if (slots) {
      for (const root of slots) {
        let guarded = returns.some(([result, condition]) => condition && result &&
          result.pos <= root.pos && root.end <= result.end);
        for (let parent = root.parent; parent && parent !== body; parent = parent.parent) {
          if (branch(parent) || ts.isConditionalExpression(parent)) guarded = true;
        }
        walk(root, guarded);
      }
      if (host) {
        for (const name of roots) variable(name, false, name === builders.offers ? "offers" : "overflow");
      }
    } else {
      for (const [result, guarded] of returns) walk(result, guarded);
    }
    return entries;
  }

  let slot;
  const headerOwner = host ? container.component : container.shellHeaders[path];
  if (headerOwner) {
    const owner = functions.get(headerOwner);
    const headers = new Set();
    let bound = false;
    function find(node) {
      if (jsx(node) && independent(tag(node))) return;
      if (jsx(node) && tag(node) === container.element) headers.add(node);
      if (jsx(node) && (host ? tag(node) === display.toolbar && props(node).actions : tag(node) === display.shell)) {
        bound = !!ts.findAncestor(node, parent => headers.has(parent)) || bound;
      }
      ts.forEachChild(node, find);
    }
    if (owner) find(owner.body);
    if (!bound && !optional) throw new Error(`${path}: header action slot not found in ${headerOwner}`);
    slot = owner ? collect(owner.body, headers) : [];
  }
  for (const [name, component] of functions) {
    if ((name === "default" || /^[A-Z]/.test(name)) && component.body) components[name] = collect(component.body);
  }
  for (const [name, array] of Object.entries(builders.arrays[path] ?? {})) {
    const builder = functions.get(name);
    if (!builder && optional) continue;
    if (!builder) throw new Error(`${path}: missing action builder ${name}`);
    components[name] = collect(builder.body, null, array);
  }
  let registered;
  if (path === display.placements)
    registered = placementBinding(source, "conversationHeaderPlacementBinding", "core/conversation.header");
  if (path === config.sidebarPlacements)
    registered = placementBinding(source, "sidebarConversationsPlacementBinding", "core/navigation.sidebar-conversations");
  if (path === config.chromePlacements) registered = bannerSwitches(source, functions);
  const constants = stringConstants(source);
  const projectionBindings = placementBindings(source, constants);
  const gateInfo = projectionGates(source);
  const projectionVars = projectionVariables(source);
  const hookAliases = Object.fromEntries([...aliasCache].filter(([, target]) => target));
  const missingSeams = [...seamMissing];
  return { imports, exports, stars, components, slot, supplied, registered, constants, hookAliases, missingSeams,
    projectionBindings, projectionGates: gateInfo.gates, projectionBuilders: gateInfo.builders,
    projectionVars, rowComponents: config.rowHosts?.[path] ? rowComponents(functions) : undefined,
    ...discover(source, imports, line, offers, config, { projectionVars }) };
}

for await (const line of createInterface({ input: process.stdin })) {
  try {
    if (version && ts.version !== version) throw new Error(`Expected TypeScript ${version}, found ${ts.version}; reinstall in the trusted web directory`);
    const request = JSON.parse(line);
    const { config, files = {}, optional } = request;
    // `files` is the current snapshot: the primary file plus any seam dependencies loaded from the same tree.
    // Only the primary is analysed as a root; the rest are resolution sources.
    const target = request.path || Object.keys(files)[0];
    const summary = analyze(target, files[target], config, optional, files, new Map(), request.split);
    console.log(JSON.stringify({ files: { [target]: summary } }));
  } catch (error) {
    console.log(JSON.stringify({ error: error.message }));
  }
}
