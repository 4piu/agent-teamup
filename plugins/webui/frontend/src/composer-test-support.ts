import {$getRoot, $getSelection, $isRangeSelection, type LexicalEditor} from "lexical";

// jsdom has no layout: give ranges empty rectangles so the editor's scroll-into-view has something to read.
const rangeProto = typeof Range === "undefined" ? undefined : Range.prototype as Partial<Range>;
if (rangeProto && !rangeProto.getBoundingClientRect) rangeProto.getBoundingClientRect = () => new DOMRect();
if (rangeProto && !rangeProto.getClientRects) rangeProto.getClientRects = () => [] as unknown as DOMRectList;

/** The message box in a rendered page: the editable region, found by its role and name. */
export const composerBox = (scope: ParentNode): HTMLElement | null => scope.querySelector<HTMLElement>('[role="textbox"][aria-label="Message"]');

/** The editor behind a message box (Lexical keeps it on the element it edits). */
export const composerEditor = (box: HTMLElement): LexicalEditor => (box as unknown as {__lexicalEditor: LexicalEditor}).__lexicalEditor;

/** Replaces everything in the message box with `value` as typed text: the editor's own update, as a person's edit makes. */
export function fillComposer(box: HTMLElement, value: string): void {
  composerEditor(box).update(() => {
    $getRoot().selectEnd();
    const selection = $getSelection();
    if (!$isRangeSelection(selection)) return;
    selection.anchor.set($getRoot().getKey(), 0, "element");
    selection.insertRawText(value);
  }, {discrete: true});
}

/** The text of the message box as the page reads it (chips as their labels, lines joined by a line break). */
export const composerText = (box: HTMLElement): string => composerEditor(box).read(() => $getRoot().getChildren().map(block => block.getTextContent()).join("\n"));
