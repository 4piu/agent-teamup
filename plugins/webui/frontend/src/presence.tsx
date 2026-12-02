import {memo, cloneElement, createContext, useCallback, useContext, useEffect, useReducer, useRef, type ReactElement} from "react";
import {useClosingMotion} from "./motion";

/** How long a closing part is kept: the longest motion duration plus a margin, read from the page's tokens (they follow the Animations choice). */
export function closeHold() {
  const read = (name: string) => { const value = getComputedStyle(document.documentElement).getPropertyValue(name).trim(); return value.endsWith("ms") ? parseFloat(value) : parseFloat(value) * 1000; };
  const longest = Math.max(read("--duration-normal"), read("--duration-fast"));
  return (Number.isFinite(longest) ? longest : 180) + 80;
}

const Closing = createContext<{closing: boolean; release: () => void}>({closing: false, release: () => undefined});
/** True inside a part that is closing under a <Presence>: the kit's dialogs, sheets and popovers take `open` as false there. */
export function useClosing() { return useContext(Closing).closing; }
/** Called by a kit part when its own close motion has ended: the part is taken away then, not when the fallback timer runs out. */
export function useReleaseClosed() { return useContext(Closing).release; }

/**
 * A part its owner mounts only while it is wanted (`{wanted && <Dialog/>}`) would vanish in one frame. Wrap it instead:
 * `<Presence>{wanted && <Dialog/>}</Presence>`. When it is no longer wanted the same element keeps rendering, told to close
 * (the kit's dialog, sheet and popover read `useClosing`; a plain element takes the `closing` props), so its own close motion runs on the live element; it is dropped when that motion has run.
 * A part wanted again meanwhile is the same element with `reuse` (a popover: its motion reverses from where it is, MO-2); otherwise it is a
 * new one, so a form never comes back with the last opening's state.
 */
export const Presence = memo(function Presence({children, closing, reuse = false}: {children: ReactElement | null | false | undefined; closing?: Record<string, unknown>; reuse?: boolean}) {
  const last = useRef<ReactElement | null>(null);
  const [, render] = useReducer((count: number) => count + 1, 0);
  const wanted = children || null;
  const animateClose = useClosingMotion(!wanted && last.current !== null);
  const epoch = useRef(0), wasWanted = useRef(false);
  if (wanted && !wasWanted.current && last.current && !reuse) epoch.current++;
  wasWanted.current = wanted !== null;
  if (wanted) last.current = wanted;
  const release = useCallback(() => { if (!wasWanted.current) { last.current = null; render(); } }, []);
  useEffect(() => {
    if (wanted || !last.current) return;
    if (!animateClose) { last.current = null; return; }
    // The fallback bound for a part whose own motion never reports an end; cleared when the part is wanted again or the owner unmounts.
    const timer = window.setTimeout(() => { last.current = null; render(); }, closeHold());
    return () => window.clearTimeout(timer);
  }, [wanted !== null, animateClose]);
  // One wrapper in every state, so the element is never remounted by the change from wanted to closing.
  if (!wanted && (!last.current || !animateClose)) return null;
  const element = last.current!;
  return <Closing.Provider key={epoch.current} value={{closing: !wanted, release}}>{!wanted && closing ? cloneElement(element, closing) : element}</Closing.Provider>;
});
