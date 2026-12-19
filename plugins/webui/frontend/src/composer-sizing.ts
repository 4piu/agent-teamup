import type {RefObject} from "react";

/**
 * What the message box remembers about its size while it is unmounted (another view is open): the height the person dragged it to and
 * the text it was dragged for. The page owns both, so a draft cleared while the box is hidden also clears the dragged height.
 */
export type ComposerSizing = {height: RefObject<number | undefined>; text: RefObject<string | undefined>};

/** Records the text of this render. Returns whether it changed since the last one; an emptied draft forgets the dragged height. */
export function trackComposerText(sizing: ComposerSizing, text: string): boolean {
  const before = sizing.text.current ?? text;
  if (text === "" && before !== "") sizing.height.current = undefined;
  sizing.text.current = text;
  return text !== before;
}

/**
 * Whether the hidden copy's height reported by its observer means the box must be measured. The first report is a baseline, not a
 * change, unless the text was replaced after the box last measured (a kept draft restored once the box was already shown): the box was
 * sized for the old text, so that report is the first sight of the new lines. Later reports count when the height differs.
 */
export function copyHeightNeedsMeasure(seen: number | undefined, next: number, text: string, sizedFor: string): boolean {
  return seen === undefined ? text !== sizedFor : seen !== next;
}
