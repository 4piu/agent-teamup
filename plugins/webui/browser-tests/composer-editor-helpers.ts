import {expect, type Locator} from "./csp-test";

export function composerText(box: Locator): Promise<string> {
  return box.evaluate(element => {
    if (element instanceof HTMLTextAreaElement) return element.value;
    // A contenteditable's rendered text supplies line breaks between blocks.
    // One trailing BR may be the empty line's caret placeholder.
    const text = element.innerText;
    return element.lastElementChild?.lastChild instanceof HTMLBRElement && text.endsWith("\n")
      ? text.slice(0, -1)
      : text;
  });
}

export async function expectComposerText(box: Locator, expected: string | RegExp, message?: string) {
  const assertion = expect.poll(() => composerText(box), {message});
  if (typeof expected === "string") await assertion.toBe(expected);
  else await assertion.toMatch(expected);
}

export function composerSelection(box: Locator): Promise<number[]> {
  return box.evaluate(element => {
    if (element instanceof HTMLTextAreaElement) return [element.selectionStart, element.selectionEnd];
    const selection = getSelection();
    if (!selection?.rangeCount || !element.contains(selection.anchorNode) ||
      !element.contains(selection.focusNode)) return [];
    const selected = selection.getRangeAt(0);
    function offset(node: Node, end: number) {
      const prefix = document.createRange();
      prefix.selectNodeContents(element);
      prefix.setEnd(node, end);
      // Read the rendered prefix so lengths include breaks between blocks.
      const copy = element.cloneNode(false) as HTMLElement;
      copy.append(prefix.cloneContents());
      copy.removeAttribute("id");
      copy.style.cssText = "position:fixed;visibility:hidden;pointer-events:none";
      element.after(copy);
      const length = copy.innerText.length;
      copy.remove();
      return length;
    }
    return [offset(selected.startContainer, selected.startOffset), offset(selected.endContainer, selected.endOffset)];
  });
}
