import {flushSync} from "react-dom";

/** A body taller than this many lines is folded behind "Show more" (plan D4). */
export const foldLines = 12;

/** Whether the body's full height is more than the fold allows. Reading its height forces a layout when the page has changed since the last one. */
export function overFold(body: HTMLElement): boolean {
  const lineHeight = Number.parseFloat(getComputedStyle(body).lineHeight) || 24;
  return body.scrollHeight > lineHeight * foldLines + 2;
}

const pending = new Map<HTMLElement, (foldable: boolean) => void>();

/**
 * AT-448: decide the fold of every body mounted in one commit with one layout. Each row's effect used to read its height as the commit
 * went on, after the previous row had been placed, so a list of N rows forced N layouts. The reads are made together once the commit is
 * done and before the browser paints, and the answers are applied in one synchronous render, so a long body is folded in the frame
 * it first shows.
 */
export function measureFoldSoon(body: HTMLElement, apply: (foldable: boolean) => void): () => void {
  pending.set(body, apply);
  if (pending.size === 1) queueMicrotask(flush);
  return () => { pending.delete(body); };
}

function flush(): void {
  const batch = [...pending];
  pending.clear();
  const answers = batch.filter(([body]) => body.isConnected).map(([body, apply]) => [apply, overFold(body)] as const);
  if (answers.length) flushSync(() => { for (const [apply, foldable] of answers) apply(foldable); });
}
