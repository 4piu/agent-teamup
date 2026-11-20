import ts from "typescript";

// DS-8: the token rule covers class names. The page's colours, sizes, shadows, motion and layers come from tokens.css, so in a .tsx file
// Tailwind's arbitrary values (`h-[3px]`, `bg-[#fff]`) and Tailwind's own z-index, shadow, duration, font-size and colour classes are
// refused. Our scales are named like Tailwind's, so `text-sm`, `shadow-md`, `z-modal` and `duration-fast` are ours. Arbitrary *variants*
// (`data-[open]:`, `[&_svg]:`) select an element and are fine. A class that has to stay is in `classAllowList`, each with its reason.
// It reads the syntax tree: a class in a `className` attribute, in a call of `cn`/`cva`/`clsx`, or any string in a shadcn part file.

export interface ClassFinding { file: string; line: number; token: string; rule: string }

/** A class that is allowed although a rule refuses it: `token` is the class as written, `reason` says why it stays. */
export interface Allowed { token: string; reason: string }
export const classAllowList: Allowed[] = [];

const palette = "(?:red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose|slate|gray|zinc|neutral|stone|mauve|olive|mist|taupe|black|white)";
const colourUtility = "(?:bg|text|border|border-[xytrblse]|ring|ring-offset|outline|fill|stroke|from|via|to|shadow|accent|caret|decoration|divide|placeholder)";
const rules: {name: string; test: RegExp}[] = [
  {name: "z-index", test: /^-?z-(?:\d+|auto)$/},
  {name: "shadow", test: /^(?:inset-)?shadow-(?:xl|2xl|inner|2xs)$/},
  {name: "shadow family", test: /^(?:inset-shadow|drop-shadow|text-shadow)(?:-|$)/},
  {name: "duration", test: /^(?:duration|delay)-\d+$/},
  {name: "font-size", test: /^text-(?:[3-9]xl)$/},
  {name: "colour", test: new RegExp(`^${colourUtility}-${palette}(?:-\\d{2,3})?(?:/\\d+)?$`)}
];

/** The utility of a class: what follows its last variant (a `:` outside brackets). */
export function utilityOf(token: string): string {
  let depth = 0, cut = 0;
  for (let i = 0; i < token.length; i++) {
    const c = token[i];
    if (c === "[" || c === "(") depth++;
    else if (c === "]" || c === ")") depth--;
    else if (c === ":" && depth === 0) cut = i + 1;
  }
  return token.slice(cut).replace(/^!/, "").replace(/!$/, "");
}

/** The rule a class breaks, or undefined. */
export function classViolation(token: string): string | undefined {
  if (classAllowList.some((entry) => entry.token === token)) return undefined;
  const utility = utilityOf(token);
  if (/\[[^\]]*\]/.test(utility) || utility.startsWith("[")) return "arbitrary value";
  return rules.find((rule) => rule.test.test(utility))?.name;
}

const classCalls = new Set(["cn", "cva", "clsx", "twMerge"]);

/** The classes a source file writes, with their lines. `allStrings` reads every string in the file (a shadcn part). */
export function findClasses(file: string, source: string, allStrings: boolean): {line: number; token: string}[] {
  const tree = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  const found: {line: number; token: string}[] = [];
  const add = (node: ts.Node, text: string) => {
    const line = tree.getLineAndCharacterOfPosition(node.getStart(tree)).line + 1;
    for (const token of text.split(/\s+/).filter(Boolean)) found.push({line, token});
  };
  const strings = (root: ts.Node) => {
    const visit = (node: ts.Node) => {
      if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) add(node, node.text);
      else if (ts.isTemplateHead(node) || ts.isTemplateMiddle(node) || ts.isTemplateTail(node)) add(node, node.text);
      ts.forEachChild(node, visit);
    };
    visit(root);
  };
  if (allStrings) { strings(tree); return found; }
  const visit = (node: ts.Node) => {
    if (ts.isJsxAttribute(node) && node.name.getText(tree) === "className" && node.initializer) strings(node.initializer);
    else if (ts.isCallExpression(node) && classCalls.has(node.expression.getText(tree))) node.arguments.forEach(strings);
    else ts.forEachChild(node, visit);
  };
  visit(tree);
  return found;
}

/** Every refused class in a source file. */
export function classFindings(file: string, source: string, allStrings = false): ClassFinding[] {
  return findClasses(file, source, allStrings).flatMap(({line, token}) => { const rule = classViolation(token); return rule ? [{file, line, token, rule}] : []; });
}
