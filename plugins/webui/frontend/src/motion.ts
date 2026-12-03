import {useEffect, useSyncExternalStore} from "react";
import {usePreference} from "./browser-storage";
import {t} from "./i18n";

/**
 * The Animations choice (AT-364, MO-6): remembered in this browser like the theme. `system` follows the system's
 * reduced-motion setting.
 */
export type MotionChoice = "system" | "normal" | "fast" | "off";
export type Motion = "normal" | "fast" | "off";
export const motionChoices: readonly MotionChoice[] = ["system", "normal", "fast", "off"];
/** Read at render, so the labels follow the page language. */
export const motionLabels: Record<MotionChoice, string> = {
  get system() { return t("motion.system"); }, get normal() { return t("motion.normal"); }, get fast() { return t("motion.fast"); }, get off() { return t("motion.off"); }
};
/** The motion a choice gives: `System` is `Off` when the system asks for reduced motion, otherwise `Normal`. */
export function resolveMotion(choice: MotionChoice, reduce: boolean): Motion {
  return choice === "system" ? (reduce ? "off" : "normal") : choice;
}

const reducedQuery = "(prefers-reduced-motion: reduce)";
const systemReduces = (view: Window) => Boolean(view.matchMedia?.(reducedQuery).matches);

/**
 * Sets `data-motion` on <html> (`fast` or `off`; none at `Normal`), which the stylesheet reads: `fast` halves the duration tokens and
 * `off` takes every transition and animation away. A change of the system setting applies without a reload.
 */
export function applyMotion(root: HTMLElement, choice: MotionChoice, reduce: boolean) {
  const motion = resolveMotion(choice, reduce);
  if (motion === "normal") delete root.dataset.motion;
  else root.dataset.motion = motion;
}

/** Whether open and close have motion now: the page has it on, and the browser can animate. */
export function motionOn(): boolean {
  if (typeof document === "undefined" || typeof document.documentElement.getAnimations !== "function") return false;
  return document.documentElement.dataset.motion !== "off";
}

function subscribeToMotion(notify: () => void) {
  const observer = new MutationObserver(notify);
  observer.observe(document.documentElement, {attributeFilter: ["data-motion"]});
  return () => observer.disconnect();
}

const skipMotionSubscription = () => () => undefined;
const motionDisabled = () => false;

/** Follow effective motion while a closing part is being held. */
export function useClosingMotion(closing: boolean): boolean {
  return useSyncExternalStore(
    closing ? subscribeToMotion : skipMotionSubscription,
    closing ? motionOn : motionDisabled,
    motionDisabled,
  );
}

export function useMotion(): {motion: MotionChoice; set: (motion: MotionChoice) => void} {
  const [motion, set] = usePreference("animations");
  useEffect(() => {
    if (typeof document === "undefined") return;
    const query = window.matchMedia?.(reducedQuery);
    const apply = () => applyMotion(document.documentElement, motion, Boolean(query?.matches));
    apply();
    query?.addEventListener?.("change", apply);
    return () => query?.removeEventListener?.("change", apply);
  }, [motion]);
  return {motion, set};
}
