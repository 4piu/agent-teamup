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
