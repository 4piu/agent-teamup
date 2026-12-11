/**
 * What a pointer press found open, read before anything reacts to it, so the click that follows can tell a press that only
 * dismissed something from one that means to open a member card.
 */
interface Press { at: number; menuOpen: boolean; openMember?: string }
let last: Press | undefined;

if (typeof window !== "undefined") {
  window.addEventListener("pointerdown", (event) => {
    const positioners = [...document.querySelectorAll(".ui-positioner:not([hidden])")];
    const card = document.querySelector<HTMLElement>(".member-card-content[data-member-id]");
    last = {at: event.timeStamp, menuOpen: positioners.some(item => !item.querySelector(".member-card-content")), openMember: card?.dataset.memberId};
  }, true);
  window.addEventListener("keydown", () => { last = undefined; }, true);
}

/** What a click on a member's card trigger does: "open" the card, "switch" to it from another member's open card, or "ignore" the click. */
export type PressVerdict = "open" | "switch" | "ignore";

/**
 * A click that only dismissed a menu or popover does nothing else; a click on the trigger whose card is open leaves it closed
 * (the press already closed it, with its close motion); a click on another member's trigger while a card is open switches.
 * A click with no press before it (a key, or a script) is a plain open.
 */
export function pressVerdict(click: {detail: number; timeStamp: number}, memberID: string): PressVerdict {
  const press = last;
  if (click.detail <= 0 || !press || click.timeStamp - press.at > 3000) return "open";
  last = undefined;
  if (press.menuOpen) return "ignore";
  if (press.openMember === memberID) return "ignore";
  return press.openMember ? "switch" : "open";
}

/** True when a press that would close the card for `memberID` is on another member's card trigger: that trigger's click moves the card. */
export function pressIsOnOtherTrigger(target: EventTarget | null | undefined, memberID: string): boolean {
  if (!(target instanceof Element)) return false;
  if (target.closest(".member-actions")) return false;
  const trigger = target.closest<HTMLElement>("[data-card-trigger]");
  return Boolean(trigger && trigger.dataset.cardTrigger !== memberID);
}

export const cardSwitchEvent = "member-card-switch";
/** Tells every other open card that `memberID`'s card has taken over. */
export function announceSwitch(memberID: string): void { window.dispatchEvent(new CustomEvent(cardSwitchEvent, {detail: memberID})); }
