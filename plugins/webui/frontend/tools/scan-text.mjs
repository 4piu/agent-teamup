// Finds user-visible English literals in the page source (AT-460 A-3). Used by the unit check and by `node frontend/tools/scan-text.mjs`.
import {readdirSync, readFileSync} from "node:fs";
import {join, relative} from "node:path";
import ts from "typescript";

/** JSX props whose string value is shown to a person (or read by assistive technology). */
export const textProps = new Set(["label", "title", "aria-label", "aria-description", "aria-roledescription", "placeholder", "tooltip", "data-tooltip", "alt", "text", "summary", "heading", "description", "help", "warning", "hint", "empty", "note", "message", "caption", "legend", "subtitle", "emptyText", "ariaLabel"]);
/** Props that never carry text, so a literal in them is a name, a class or a token. */
const quietProps = new Set(["className", "id", "role", "type", "name", "href", "htmlFor", "key", "style", "variant", "size", "tone", "icon", "autoComplete", "inputMode", "tabIndex", "target", "rel", "aria-live", "aria-haspopup", "aria-controls", "aria-describedby", "aria-labelledby", "aria-current", "aria-sort", "aria-orientation", "aria-autocomplete", "aria-relevant", "aria-atomic", "dir", "lang", "src", "srcSet", "value", "defaultValue", "side", "align", "mode", "kind", "state", "slot", "as", "wrap", "pattern", "accept", "capture", "loading", "decoding", "crossOrigin", "referrerPolicy", "sizes", "media", "method", "action", "encType", "enterKeyHint", "spellCheck", "autoCapitalize", "autoCorrect", "color", "form", "list", "scope", "shape", "trigger", "position", "placement", "orientation", "density", "layout", "priority", "status", "level", "scale", "format", "locale", "timeZone", "component", "render", "ref", "buttonRef", "inputRef", "panelRef", "tag", "d", "points", "fill", "stroke", "viewBox", "transform", "xmlns", "cx", "cy", "r", "x", "y", "width", "height", "rx", "ry", "preserveAspectRatio", "strokeLinecap", "strokeLinejoin", "strokeWidth", "classNames", "containerClassName", "iconClassName", "contentClassName", "rowClassName"]);
/** Object keys whose string value is a text a person reads. */
const objectTextProps = new Set(["label", "title", "text", "description", "summary", "heading", "message", "tooltip", "placeholder", "help", "hint", "caption", "legend", "subtitle"]);
const classLike = (text) => /^[\w:/\[\]().%#,!-]+( [\w:/\[\]().%#,!-]+)*$/.test(text) && (/[-_:/\[\]]/.test(text) || /^[a-z]+( [a-z]+)*$/.test(text) && text.split(" ").length > 1);

const hasLetter = (text) => /\p{L}/u.test(text);
const looksLikeText = (text) => hasLetter(text) && (/\s/.test(text.trim()) || /[….!?:]$/.test(text.trim()) || /^\p{Lu}\p{Ll}/u.test(text.trim()));

function comparisonOperand(node) {
  const parent = node.parent;
  if (!parent) return false;
  if (ts.isConditionalExpression(parent) && parent.condition !== node) return comparisonOperand(parent);
  if (ts.isBinaryExpression(parent)) return [ts.SyntaxKind.EqualsEqualsToken, ts.SyntaxKind.EqualsEqualsEqualsToken, ts.SyntaxKind.ExclamationEqualsToken, ts.SyntaxKind.ExclamationEqualsEqualsToken, ts.SyntaxKind.InKeyword].includes(parent.operatorToken.kind);
  if (ts.isCaseClause(parent) || ts.isElementAccessExpression(parent) && parent.argumentExpression === node) return true;
  if (ts.isPropertyAssignment(parent) && parent.name === node || ts.isImportDeclaration(parent) || ts.isExportDeclaration(parent) || ts.isLiteralTypeNode(parent) || ts.isImportTypeNode?.(parent)) return true;
  if (ts.isCallExpression(parent) && parent.expression.kind === ts.SyntaxKind.Identifier && ["require", "String", "Symbol"].includes(parent.expression.text)) return true;
  // The key of a translation call is not text; a literal after it (a fallback) is.
  if (ts.isCallExpression(parent) && parent.expression.kind === ts.SyntaxKind.Identifier && ["t", "withSlot", "valueText", "words"].includes(parent.expression.text) && parent.arguments[0] === node) return true;
  if (ts.isCallExpression(parent) && ts.isPropertyAccessExpression(parent.expression) && parent.expression.name.text === "t" && parent.arguments[0] === node) return true;
  return false;
}

/** Every string and template literal under `node`, with its text (the static head of a template), skipping comparisons and keys. */
function literalsUnder(node, out = []) {
  const visit = (n) => {
    // A nested element's attributes are scanned on their own, with the rules for their name.
    if (n !== node && ts.isJsxAttribute(n)) return;
    if ((ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n)) && !comparisonOperand(n)) out.push({node: n, text: n.text});
    else if (ts.isTemplateExpression(n)) {
      const parts = [n.head.text, ...n.templateSpans.map(span => span.literal.text)].join("{}");
      if (!comparisonOperand(n)) out.push({node: n, text: parts});
    }
    ts.forEachChild(n, visit);
  };
  visit(node);
  return out;
}

// Follow the values that can supply a text prop, including local const aliases.
function* textValues(node, resolve, visited) {
  if (visited.has(node)) return;
  visited.add(node);
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
    yield {node, text: node.text};
  } else if (ts.isTemplateExpression(node)) {
    yield {node, text: [node.head.text, ...node.templateSpans.map(span => span.literal.text)].join("{}")};
  } else if (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) || ts.isNonNullExpression(node) || ts.isSatisfiesExpression(node)) {
    yield* textValues(node.expression, resolve, visited);
  } else if (ts.isConditionalExpression(node)) {
    yield* textValues(node.whenTrue, resolve, visited);
    yield* textValues(node.whenFalse, resolve, visited);
  } else if (ts.isBinaryExpression(node)) {
    const operator = node.operatorToken.kind;
    if ([ts.SyntaxKind.PlusToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken].includes(operator)) {
      yield* textValues(node.left, resolve, visited);
      yield* textValues(node.right, resolve, visited);
    } else if (operator === ts.SyntaxKind.AmpersandAmpersandToken) {
      yield* textValues(node.right, resolve, visited);
    }
  } else if (ts.isIdentifier(node)) {
    const initializer = resolve(node);
    if (initializer) yield* textValues(initializer, resolve, visited);
  }
}

/** Whether the literal is itself the child's text: `{"retry"}`, or a branch of `{ok ? "a" : "b"}`, `{x && "a"}`; one word is then text too, as in JSX text. */
function renderedDirectly(literal, expression) {
  for (let n = literal; n && n !== expression; n = n.parent) {
    if (n === literal) continue;
    const through = ts.isParenthesizedExpression(n) || ts.isConditionalExpression(n) && n.condition !== literal || ts.isBinaryExpression(n) && [ts.SyntaxKind.AmpersandAmpersandToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken].includes(n.operatorToken.kind);
    if (!through) return false;
  }
  return true;
}

export function scanSource(path, source, {textModule = false} = {}) {
  const file = ts.createSourceFile(path, source, ts.ScriptTarget.Latest, true, path.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  let checker;
  const resolveConst = (identifier) => {
    if (!checker) {
      const options = {noLib: true, noResolve: true};
      const host = ts.createCompilerHost(options);
      host.getSourceFile = (name) => name === path ? file : undefined;
      checker = ts.createProgram([path], options, host).getTypeChecker();
    }
    const declaration = checker.getSymbolAtLocation(identifier)?.valueDeclaration;
    if (declaration && ts.isVariableDeclaration(declaration) && (declaration.parent.flags & ts.NodeFlags.Const)) {
      return declaration.initializer;
    }
  };
  const found = [];
  const seen = new Set();
  const add = (node, text, kind) => {
    if (seen.has(node.pos)) return;
    seen.add(node.pos);
    const {line} = file.getLineAndCharacterOfPosition(node.getStart(file));
    found.push({file: path, line: line + 1, kind, text: text.replace(/\s+/g, " ").trim()});
  };
  const jsxContext = (node) => { for (let n = node.parent; n; n = n.parent) if (ts.isJsxElement(n) || ts.isJsxSelfClosingElement(n) || ts.isJsxFragment(n)) return true; return false; };
  const objectText = (property) => {
    for (const literal of literalsUnder(property.initializer)) if (hasLetter(literal.text)) add(literal.node, literal.text, `object ${property.name.text}`);
  };
  // Objects written inside JSX (`<Radio {...{label: "Teal"}} />`, `<Picker choice={{label: "Teal"}} />`): the attribute rules skip them, so their own keys are read here.
  const objectsUnder = (node) => {
    const walk = (c) => {
      if (ts.isPropertyAssignment(c) && c.name && (ts.isIdentifier(c.name) || ts.isStringLiteral(c.name)) && objectTextProps.has(c.name.text)) objectText(c);
      ts.forEachChild(c, walk);
    };
    walk(node);
  };
  const visit = (n) => {
    if (ts.isJsxSpreadAttribute(n)) { objectsUnder(n.expression); return; }
    if (ts.isJsxText(n)) { const text = n.getText(file); if (hasLetter(text) && text.trim() && !/^\s*[{}]/.test(text)) add(n, text, "jsx-text"); }
    else if (ts.isJsxAttribute(n) && n.initializer) {
      const name = n.name.getText(file);
      objectsUnder(n.initializer);
      if (!quietProps.has(name) && !name.startsWith("data-") || name === "data-tooltip") {
        for (const literal of literalsUnder(n.initializer)) {
          if (textProps.has(name) ? hasLetter(literal.text) : looksLikeText(literal.text) && /\s/.test(literal.text.trim())) add(literal.node, literal.text, `prop ${name}`);
        }
      }
      if (textProps.has(name) && ts.isJsxExpression(n.initializer) && n.initializer.expression) {
        for (const literal of textValues(n.initializer.expression, resolveConst, new Set())) {
          if (hasLetter(literal.text)) add(literal.node, literal.text, `prop ${name}`);
        }
      }
      return;
    } else if (ts.isJsxExpression(n) && n.expression && (ts.isJsxElement(n.parent) || ts.isJsxFragment(n.parent))) {
      for (const literal of literalsUnder(n.expression)) if (hasLetter(literal.text) && (renderedDirectly(literal.node, n) || !/^[\w-]+$/.test(literal.text) || /^\p{Lu}\p{Ll}+$/u.test(literal.text))) add(literal.node, literal.text, "jsx-expression");
      // A nested element inside the expression is visited on its own, so only the literals outside it count: handled by literalsUnder above visiting all, accepted as a superset.
    } else if (ts.isPropertyAssignment(n) && n.name && (ts.isIdentifier(n.name) || ts.isStringLiteral(n.name)) && objectTextProps.has(n.name.text) && !jsxContext(n)) {
      // A text kept in a table or an object (`{label: "Teal"}`) is shown by whoever renders it, so it is text wherever it sits.
      objectText(n);
    } else if (textModule && (ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n) || ts.isTemplateExpression(n)) && !jsxContext(n)) {
      const text = ts.isTemplateExpression(n) ? [n.head.text, ...n.templateSpans.map(span => span.literal.text)].join("{}") : n.text;
      if (!comparisonOperand(n) && looksLikeText(text) && !ts.isTemplateSpan(n.parent) && !ts.isImportDeclaration(n.parent)) add(n, text, "text-module");
    }
    ts.forEachChild(n, visit);
  };
  visit(file);
  return found;
}

/** Source files that are not JSX but build text a person reads (messages, errors, labels, notification texts). Their literals are scanned too. */
export const textModules = new Set(["composition.ts", "state.ts", "failure.ts", "member-row-state.ts", "notifications.ts", "runtime.ts", "config-settings.ts", "pairing-input.ts", "reply-deadline.ts", "usage-summary.ts", "more-menu.ts", "composer-keys.ts", "room-instructions.ts", "trusted-clients.ts", "admin.ts", "sidebar-order.ts", "config-units.ts", "member-card-state.ts", "pairing-countdown.ts", "reaction-tooltip.ts", "transport.ts", "bytes.ts", "human-status.ts", "personal-window.ts", "project.ts", "question-batch.ts", "retained-members.ts", "attachment-pager.ts", "model-picker.ts", "usage-window-label.ts", "worker-commands.ts", "time-format.ts", "browser-entry.ts", "browser-session.ts", "browser-storage.ts", "browser-tab-slot.ts", "history-autoload.ts", "read-on-scroll.ts", "input-mode.ts", "copy-text.ts", "markdown.ts", "motion.ts", "theme-repaint.ts"]);

export function sourceFiles(root) {
  const out = [];
  const walk = (dir) => { for (const entry of readdirSync(dir, {withFileTypes: true})) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) { if (entry.name !== "locales") walk(path); }
    else if (/\.(ts|tsx)$/.test(entry.name) && !/\.(test|spec)\.|\.d\.ts$|\.proof\./.test(entry.name)) out.push(path);
  } };
  walk(root);
  return out.sort();
}

if (import.meta.url === `file://${process.argv[1]}`) {
  const root = join(process.argv[2] ?? ".", "frontend/src");
  const only = new Set((process.argv[3] ?? "").split(",").filter(Boolean));
  const counts = new Map();
  for (const path of sourceFiles(root)) {
    const rel = relative(root, path);
    if (only.size && !only.has(rel)) continue;
    for (const item of scanSource(rel, readFileSync(path, "utf8"), {textModule: textModules.has(rel)})) { counts.set(rel, (counts.get(rel) ?? 0) + 1); if (process.env.SHOW) console.log(`${rel}:${item.line} [${item.kind}] ${item.text.slice(0, 110)}`); }
  }
  if (!process.env.SHOW) { let total = 0; for (const [f, c] of [...counts].sort((a, b) => b[1] - a[1])) { console.log(String(c).padStart(4), f); total += c; } console.log("total", total); }
}
