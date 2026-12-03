// @vitest-environment node
import {readdirSync, readFileSync, statSync} from "node:fs";
import {join} from "node:path";
import {fileURLToPath} from "node:url";
import ts from "typescript";
import {expect, it} from "vitest";

const sourceRoot = fileURLToPath(new URL(".", import.meta.url));
const physicalDrawing: Readonly<Record<string, string>> = {
  "shadcn.css: border-width: 0 0 2px 2px": "The check mark keeps its physical stroke.",
  "shadcn.css: transform: rotate(-45deg) translate(1px, -1px)": "The check mark keeps its physical stroke.",
  'ui/ui.css: border-width: 1px 0 0 1px': "The rotated top edge of the bottom popover arrow points up.",
  'ui/ui.css: border-width: 0 1px 1px 0': "The rotated bottom edge of the top popover arrow points down.",
};

function cssFindings(source: string): string[] {
  const findings: string[] = [];
  const css = source.replace(/\/\*[\s\S]*?\*\//g, "");
  for (const [, property, raw] of css.matchAll(/(?:^|(?<=[;{]))\s*([a-z-]+):\s*([^;}]+)/g)) {
    const value = raw.trim().replace(/\s*!important$/, "");
    const tokens = value.replace(/\((?:[^()]|\([^()]*\))*\)/g, "()").split(/\s+/);
    const boxShorthand = /^(?:border-(?:width|color|style)|inset|margin|padding|scroll-(?:margin|padding))$/.test(property);
    const asymmetricRadius = property === "border-radius" && value.split(/\s*\/\s*/).some(radius => {
      const [first, second, third, fourth] = radius.replace(/\([^()]*\)/g, "()").split(/\s+/);
      return second !== undefined && (first !== second || (third ?? first) !== (fourth ?? second));
    });
    const hasPhysicalOffset = /translateX\((?!calc\(var\(--inline-sign\)|0(?:px)?\))|translate(?:3d)?\((?!calc\(var\(--inline-sign\)|0(?:px)?\s*,)/.test(value)
      || (property === "translate" && !/^(?:none|0(?:px)?(?:\s|$)|calc\(var\(--inline-sign\))/.test(value));
    if (/(?:^|-)(?:left|right)(?:-|$)/.test(property)
      || (/^(?:text-align|float)$/.test(property) && /^(?:left|right)$/.test(value))
      || (boxShorthand && tokens.length === 4 && tokens[1] !== tokens[3])
      || asymmetricRadius || hasPhysicalOffset
      || /(?:gradient\(\s*(?:to\s+(?:left|right)|(?:90|270)deg)|\b(?:left|right)\b)/.test(value) && /^(?:background(?:-position)?|mask-image|transform-origin|object-position)$/.test(property)) {
      findings.push(`${property}: ${value}`);
    }
  }
  return findings;
}

const physicalUtility = /^(?:-?(?:ml|mr|pl|pr|left|right|translate-x|scroll-m[lr]|scroll-p[lr])-.+|text-(?:left|right)|(?:rounded|border)-(?:[lr]|[tb][lr])(?:-.+)?|\[[a-z-]*(?:left|right):.+\])$/;
function classFindings(source: string, file: string): string[] {
  const found: string[] = [];
  const tree = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, false, file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const visit = (node: ts.Node) => {
    if (ts.isStringLiteralLike(node) || ts.isTemplateLiteralToken(node)) {
      const classes = node.text.split(/\s+/).filter(Boolean);
      for (const name of classes) {
        const utility = name.split(/:(?![^[]*\])/).at(-1)!.replace(/^!|!$/g, "");
        if (physicalUtility.test(utility) || (/^-?space-x-/.test(utility) && !name.includes("rtl:") && !classes.some(other => other.includes("rtl:") && /space-x-/.test(other)))) {
          found.push(name);
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return found;
}

function* sourceFiles(folder = ""): Generator<string> {
  for (const name of readdirSync(join(sourceRoot, folder))) {
    const file = join(folder, name);
    if (statSync(join(sourceRoot, file)).isDirectory()) yield* sourceFiles(file);
    else yield file;
  }
}

it("AR-3 allows physical direction only in explicitly listed artwork", () => {
  const unlisted: string[] = [];
  const listed = new Set<string>();
  for (const file of sourceFiles()) {
    if (!/\.(?:css|tsx?)$/.test(file) || /\.test\.|\.d\.ts$/.test(file) || file === "emoji-data.ts") continue;
    const path = join(sourceRoot, file);
    const source = readFileSync(path, "utf8");
    const findings = path.endsWith(".css") ? cssFindings(source) : classFindings(source, file);
    for (const finding of findings) {
      const key = `${file}: ${finding}`;
      if (Object.hasOwn(physicalDrawing, key)) listed.add(key);
      else unlisted.push(key);
    }
  }
  expect(unlisted).toEqual([]);
  expect([...listed].sort()).toEqual(Object.keys(physicalDrawing).sort());
});
