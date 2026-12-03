import type {Member, MemberActivity} from "./types";
import {t} from "./i18n";

/** How long the pointer rests on an avatar before its card opens, and how long it may take to reach the card. */
export const hoverDelayMs = 300;
export const graceMs = 200;

export interface CardTimers {
  set(run: () => void, ms: number): unknown;
  clear(handle: unknown): void;
}

/**
 * When a member's profile card is open (contract AT-46 §2.3): hover for
 * about 300 ms, keyboard focus, or a tap on touch opens it; Escape, the
 * pointer or focus leaving (after a short grace so the pointer can reach the
 * card), or a tap outside closes it. Touch never hovers, so a tap toggles.
 */
export class CardMachine {
  open = false;
  private timer: unknown;
  private overCard = false;
  private focusWithin = false;
  constructor(private readonly timers: CardTimers, private readonly changed: (open: boolean) => void) {}
  private set(open: boolean): void { if (open !== this.open) { this.open = open; this.changed(open); } }
  private cancel(): void { if (this.timer !== undefined) { this.timers.clear(this.timer); this.timer = undefined; } }
  private later(open: boolean, ms: number): void { this.cancel(); this.timer = this.timers.set(() => { this.timer = undefined; this.set(open); }, ms); }
  hoverEnter(pointer: string): void { if (pointer === "touch") return; if (this.open) this.cancel(); else this.later(true, hoverDelayMs); }
  hoverLeave(pointer: string): void { if (pointer === "touch") return; if (this.open && !this.focusWithin) this.later(false, graceMs); else this.cancel(); }
  cardEnter(): void { this.overCard = true; this.cancel(); }
  cardLeave(): void { this.overCard = false; if (!this.focusWithin) this.later(false, graceMs); }
  /** Only keyboard-visible focus holds the card open; the focus a click leaves on a control inside it does not. */
  cardFocusIn(keyboard: boolean): void { this.focusWithin = keyboard; if (keyboard) this.cancel(); }
  cardFocusOut(toAnchor: boolean): void { this.focusWithin = false; if (!this.overCard && !toAnchor) { this.cancel(); this.set(false); } }
  /** Only keyboard-visible focus opens it; a click's focus does not. */
  focus(keyboard: boolean): void { if (keyboard) { this.cancel(); this.set(true); } }
  /** Focus leaving closes it at once (the next Tab stop must not sit under it), unless the pointer rests on the card. */
  blur(): void { if (this.open && !this.overCard) { this.cancel(); this.set(false); } }
  /** A mouse or key activation opens; a touch tap toggles. */
  activate(pointer: string): void { this.cancel(); this.set(pointer === "touch" ? !this.open : true); }
  escape(): void { this.cancel(); this.set(false); }
  outside(): void { this.cancel(); this.set(false); }
  dispose(): void { this.cancel(); }
}

export interface Rect { left: number; top: number; right: number; bottom: number }
export interface Size { width: number; height: number }

/**
 * Where the card goes: below the anchor, or above when there is no room
 * below, shifted so it stays inside the viewport. When neither fits (a short
 * viewport), beside the anchor, left first, so it never covers what it
 * describes; a card that fits nowhere is pinned inside the viewport (the
 * caller scrolls it).
 */
export function placeCard(anchor: Rect, card: Size, viewport: Size, margin = 8, gap = 6): {left: number; top: number} {
  const left = Math.max(margin, Math.min(anchor.left, viewport.width - card.width - margin));
  const below = anchor.bottom + gap;
  const above = anchor.top - gap - card.height;
  if (below + card.height <= viewport.height - margin) return {left, top: below};
  if (above >= margin) return {left, top: above};
  const top = Math.max(margin, Math.min(anchor.top, viewport.height - card.height - margin));
  const beside = anchor.left - gap - card.width >= margin ? anchor.left - gap - card.width
    : anchor.right + gap + card.width <= viewport.width - margin ? anchor.right + gap : undefined;
  if (beside !== undefined) return {left: beside, top};
  return {left, top: Math.max(margin, viewport.height - card.height - margin)};
}

/** Green at 0% used, through yellow, to red at 100%, on one continuous hue run. */
export function limitHue(usedPercent: number): number {
  return Math.round(120 * (1 - Math.min(100, Math.max(0, usedPercent)) / 100));
}

/** The short activity word: Busy, the same word as the row's badge. */
export function activityText(activity: MemberActivity | null | undefined): string {
  switch (activity?.status) {
    case "idle": return t("memberCardState.idle");
    case "busy": return t("memberCardState.busy");
    case "waiting": return t("memberCardState.waiting");
    case "unavailable": return t("memberCardState.unavailable");
    default: return t("memberCardState.unknown");
  }
}

export type ActivityIcon = "moon" | "bolt" | "clock" | "blocked" | "info";
export function activityIcon(activity: MemberActivity | null | undefined): ActivityIcon {
  switch (activity?.status) {
    case "idle": return "moon";
    case "busy": return "bolt";
    case "waiting": return "clock";
    case "unavailable": return "blocked";
    default: return "info";
  }
}

/** The row's activity line shows for online agents only; the dot already says offline, and people have none. */
export function showsActivityLine(member: Pick<Member, "kind" | "presence">): boolean {
  return member.kind !== "human" && member.presence === "online";
}

/** The avatar's accessible name: who, and whether connected. */
export function avatarName(member: Pick<Member, "display_name" | "presence">): string {
  return t(member.presence === "online" ? "memberCardState.avatarOnline" : "memberCardState.avatarOffline", {name: member.display_name});
}
