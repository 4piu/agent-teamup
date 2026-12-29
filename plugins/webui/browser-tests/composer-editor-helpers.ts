import {expect, type Locator} from "./csp-test";

export function composerText(box: Locator): Promise<string> {
  return box.evaluate(element => {
    if (element instanceof HTMLTextAreaElement) return element.value;
    if (!(element instanceof HTMLElement)) throw new Error("The message box must be HTML");
    const lines = [...element.childNodes];
    if (!lines.every(line => line instanceof HTMLParagraphElement || line instanceof HTMLDivElement)) {
      return element.innerText;
    }
    return lines.map(line => [...line.childNodes].map((node, index, children) => {
      if (node instanceof HTMLBRElement) return index === children.length - 1 ? "" : "\n";
      return node.textContent ?? "";
    }).join("")).join("\n");
  });
}

export async function expectComposerText(box: Locator, expected: string | RegExp, message?: string) {
  const assertion = expect.poll(() => composerText(box), {message});
  if (typeof expected === "string") await assertion.toBe(expected);
  else await assertion.toMatch(expected);
}

export async function waitForSettledComposerHeight(box: Locator) {
  await expect.poll(() => box.evaluate(async element => {
    const heightOnFrame = () => new Promise<number>(resolve => {
      requestAnimationFrame(() => resolve(element.getBoundingClientRect().height));
    });
    const first = await heightOnFrame();
    const second = await heightOnFrame();
    return first === second;
  }), {message: "composer height agrees across successive frames"}).toBe(true);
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
      const lines = [...prefix.cloneContents().childNodes];
      if (!lines.every(line => line instanceof HTMLParagraphElement || line instanceof HTMLDivElement)) {
        return lines.reduce((length, line) => length + (line.textContent?.length ?? 0), 0);
      }
      // The editor represents newlines as paragraph boundaries. A final BR
      // in a paragraph is a placeholder and contributes no text.
      return lines.reduce((length, line, index) => length + Number(index > 0) +
        [...line.childNodes].reduce((lineLength, child, childIndex, children) => lineLength +
          (child instanceof HTMLBRElement ? Number(childIndex < children.length - 1) : child.textContent?.length ?? 0), 0), 0);
    }
    return [offset(selected.startContainer, selected.startOffset), offset(selected.endContainer, selected.endOffset)];
  });
}

export function composerCaretLine(box: Locator) {
  return box.evaluate(element => {
    const selection = getSelection();
    if (!selection?.rangeCount || !element.contains(selection.focusNode)) {
      throw new Error("The caret must be in the message box");
    }
    const point = selection.getRangeAt(0).cloneRange();
    point.collapse(false);
    let rect = point.getBoundingClientRect();
    if (!rect.height && point.endContainer instanceof HTMLElement) {
      const next = point.endContainer.childNodes[point.endOffset];
      const adjacent = next ?? point.endContainer.childNodes[point.endOffset - 1];
      if (adjacent) {
        const atBoundary = document.createRange();
        atBoundary.selectNodeContents(adjacent);
        atBoundary.collapse(Boolean(next));
        rect = atBoundary.getBoundingClientRect();
        if (!rect.height && adjacent instanceof HTMLBRElement) rect = adjacent.getBoundingClientRect();
      }
    }
    if (!rect.height) throw new Error("The caret must have a rendered line");

    const style = getComputedStyle(element);
    const frame = element.getBoundingClientRect();
    const lineHeight = parseFloat(style.lineHeight) || rect.height;
    const top = rect.top - frame.top - element.clientTop - (lineHeight - rect.height) / 2;
    return {
      top, bottom: top + lineHeight, padTop: parseFloat(style.paddingTop) || 0,
      padBottom: parseFloat(style.paddingBottom) || 0, client: element.clientHeight,
      scrollable: element.scrollHeight > element.clientHeight + 1,
      atLimit: Math.abs(frame.height - parseFloat(style.maxHeight)) <= 1,
    };
  });
}
