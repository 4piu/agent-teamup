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
