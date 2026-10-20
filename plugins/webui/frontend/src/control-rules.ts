import ts from "typescript";

// The static check for raw controls (contract UI-1 §3): outside src/ui/, no .tsx may render a <button>, <select>, <dialog>, <input>
// or <textarea>. Feature code uses the src/ui/ components. It reads the JSX syntax tree, so a comment or a string that
// mentions an element is not a finding. There are no waivers.

export const rawControls = ["button", "select", "dialog", "input", "textarea"] as const;
export interface ControlFinding { file: string; line: number; element: string }

/** The raw controls a source file renders, with their lines. */
export function findRawControls(file: string, source: string): ControlFinding[] {
  const found: ControlFinding[] = [];
  const tree = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  const visit = (node: ts.Node) => {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const name = node.tagName.getText(tree);
      if ((rawControls as readonly string[]).includes(name)) found.push({file, line: tree.getLineAndCharacterOfPosition(node.getStart(tree)).line + 1, element: name});
    }
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return found;
}

/** Whether the check applies to a file: a .tsx outside src/ui/ that is not a test. */
export function isChecked(file: string): boolean {
  const path = file.replace(/\\/g, "/");
  return path.endsWith(".tsx") && !path.endsWith(".test.tsx") && !/(^|\/)ui\//.test(path);
}

/** Where a Button asks for the retired `bare` variant: a `variant` (or `data-variant`) attribute set to "bare". */
export interface BareFinding { file: string; line: number }
export function findBareVariants(file: string, source: string): BareFinding[] {
  const found: BareFinding[] = [];
  const tree = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const isBare = (node: ts.Node | undefined): boolean => {
    if (!node) return false;
    if (ts.isStringLiteralLike(node)) return node.text === "bare";
    return ts.isJsxExpression(node) ? isBare(node.expression) : false;
  };
  const visit = (node: ts.Node) => {
    if (ts.isJsxAttribute(node) && ["variant", "data-variant"].includes(node.name.getText(tree)) && isBare(node.initializer)) found.push({file, line: tree.getLineAndCharacterOfPosition(node.getStart(tree)).line + 1});
    if (ts.isPropertyAssignment(node) && ["variant", "data-variant"].includes(node.name.getText(tree).replace(/["']/g, "")) && isBare(node.initializer)) found.push({file, line: tree.getLineAndCharacterOfPosition(node.getStart(tree)).line + 1});
    ts.forEachChild(node, visit);
  };
  visit(tree);
  return found;
}

/** Whether the `bare` check reads a file: any .ts or .tsx that is not a test or this check itself. */
export function isBareChecked(file: string): boolean {
  const path = file.replace(/\\/g, "/");
  return /\.tsx?$/.test(path) && !/\.test\.tsx?$/.test(path) && !path.endsWith("control-rules.ts");
}
