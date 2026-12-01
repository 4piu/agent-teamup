// KEEPPLACE P-9 to P-11: keyboard focus never falls to the page.
//
// One page-wide observer, not code beside each control. It remembers the control that last had focus and its place in the
// document, as a live Range that the browser keeps true through any later removal (of its neighbours, or of the pane around
// it). When a DOM change
// leaves focus on the page itself (the control was removed, P-9, or became unavailable, P-10), it hands focus on in the
// same frame, after rules that name their own target (P-11) have had their turn. While focus is where it should be, a
// change costs one comparison: nothing scans the page or a list on a message arrival.

const tabbableSelector = 'a[href],button,input,select,textarea,summary,[tabindex]';
const menuItemSelector = '[role="menuitem"],[role="menuitemradio"],[role="menuitemcheckbox"]';
const closedPopupSelector = "[hidden],[inert],[data-closed]";
const dialogSelector = 'dialog[open],[role="dialog"],[aria-modal="true"],[data-focus-region]';
const keepers = new WeakMap<Document, FocusKeeper>();
const popupTriggers = new WeakMap<HTMLElement, HTMLElement>();

/** Associate a portalled non-modal popup with the control that opened it. */
export function registerFocusPopup(popup: HTMLElement, trigger: HTMLElement | null): void {
  if (trigger) popupTriggers.set(popup, trigger);
  else popupTriggers.delete(popup);
}

type PopupPlace = {popup: HTMLElement; trigger: HTMLElement; mark: Range | null};

function isOpenPopup(popup: HTMLElement): boolean {
  return popup.isConnected && !popup.closest(closedPopupSelector);
}

/** Capture a dialog's return place before the modal makes the page inert or its opener leaves. */
export function captureFocusReturn(doc: Document, target: HTMLElement | null): (current?: HTMLElement | null) => void {
  const keeper = keepers.get(doc);
  if (keeper) return keeper.captureReturn(target);
  // A Dialog can also be mounted without the page-wide keeper (for example in isolation).
  return (current = target) => { if (current?.isConnected && !current.matches(":disabled") && !current.closest("[inert]")) current.focus(); };
}

export interface FocusKeeperEnv {
  /** Runs `run` once, in the current frame after the callbacks already queued for it. */
  frame(run: () => void): void;
  /** Whether an element can take focus now: rendered, not hidden. */
  rendered(element: HTMLElement): boolean;
}

/** The page's own environment. */
export function pageEnv(view: Window): FocusKeeperEnv {
  return {
    frame: (run) => { view.requestAnimationFrame(() => run()); },
    rendered: (element) => element.getClientRects().length > 0 && (element.checkVisibility?.() ?? true)
  };
}

export class FocusKeeper {
  private last: HTMLElement | null = null;
  /** The place just after the last focused control, kept true by the browser through any insertion or removal around it. */
  private mark: Range | null = null;
  private popupPlaces: PopupPlace[] = [];
  /** P-10: the control that lent its focus to `region` while it is unavailable. */
  private lent: {control: HTMLElement; region: HTMLElement} | null = null;
  private handed: HTMLElement | null = null;
  private pending = false;
  private observer: MutationObserver;

  constructor(private readonly doc: Document, private readonly env: FocusKeeperEnv = pageEnv(doc.defaultView!)) {
    this.observer = new doc.defaultView!.MutationObserver((records) => this.changed(records));
  }

  start(): void {
    keepers.set(this.doc, this);
    this.doc.addEventListener("focusin", this.focusin, true);
    this.observer.observe(this.doc.body, {childList: true, subtree: true, attributes: true, attributeFilter: ["disabled", "inert"]});
  }

  stop(): void {
    if (keepers.get(this.doc) === this) keepers.delete(this.doc);
    this.doc.removeEventListener("focusin", this.focusin, true);
    this.observer.disconnect();
    this.last = null; this.mark = null; this.lent = null; this.popupPlaces = [];
  }

  /** P-11: return synchronously, so no queued generic settlement can take this close first. */
  captureReturn(target: HTMLElement | null): (current?: HTMLElement | null) => void {
    const mark = this.placeAfter(target);
    return (current = target) => {
      this.last = current;
      this.mark = current === target ? mark : this.placeAfter(current);
      this.popupPlaces = [];
      this.lent = null;
      if (current?.isConnected && this.available(current)) current.focus();
      else this.settleFromLast();
    };
  }

  private placeAfter(element: HTMLElement | null): Range | null {
    if (!element?.isConnected) return null;
    const mark = this.doc.createRange();
    mark.setStartAfter(element);
    mark.collapse(true);
    return mark;
  }

  private rememberPopups(target: HTMLElement): PopupPlace[] {
    const places: PopupPlace[] = [];
    let element: HTMLElement | null = target;
    while (element) {
      // A modal's own return rule owns focus inside it.
      if (element.matches('dialog[open],[aria-modal="true"]')) break;
      const trigger: HTMLElement | undefined = popupTriggers.get(element);
      if (!trigger) {
        element = element.parentElement;
        continue;
      }
      if (places.some(place => place.popup === element)) break;
      const previous = this.popupPlaces.find(place => place.popup === element && place.trigger === trigger);
      places.push({popup: element, trigger, mark: this.placeAfter(trigger) ?? previous?.mark ?? null});
      // A nested portal reaches its enclosing popup through its trigger.
      element = trigger;
    }
    return places;
  }

  private readonly focusin = (event: Event) => {
    const target = event.target as HTMLElement | null;
    if (!target || target === this.doc.body) return;
    // A modal dialog's own focus handling puts focus on the dialog when the control that held it is removed: that is the page losing
    // focus, not the person moving it, so the place is still the removed control's.
    if (this.fellBackToRegion(target)) { this.arm(); return; }
    // The dialog takes focus once more just after a hand-on (its own handling of the removal): the hand-on stands.
    const handed = this.handed;
    if (handed && handed.isConnected && this.available(handed) && (target === this.popupPlaces[0]?.popup || (target.getAttribute("tabindex") === "-1" && target.matches(dialogSelector))) && target.contains(handed)) { this.handed = null; handed.focus(); return; }
    this.last = target;
    this.mark = this.placeAfter(target);
    this.popupPlaces = this.rememberPopups(target);
    // The person (or a rule) moved focus: nothing is given back.
    if (this.lent && target !== this.lent.region) this.lent = null;
  };

  /**
   * Whether focus is on the page itself. A browser applies the fix-up for a control disabled under focus at its next rendering
   * update, so until then the disabled control still reads as the active element; it has already lost focus.
   */
  private onPage(): boolean {
    const active = this.doc.activeElement;
    return active === null || active === this.doc.body || (active === this.last && active instanceof HTMLElement && !this.available(active)) || this.fellBackToRegion(active);
  }

  /** The container took script focus after a control was removed, and still holds that control's place. */
  private fellBackToRegion(node: Element): boolean {
    const mark = this.mark;
    if (!this.last || this.last.isConnected || !mark || !node.contains(mark.startContainer)) return false;
    return node === this.popupPlaces[0]?.popup || (node.getAttribute("tabindex") === "-1" && node.matches(dialogSelector));
  }

  private changed(records: MutationRecord[]): void {
    // P-10, giving back: the lending control is available again while its region still has focus.
    if (this.lent) {
      const {control, region} = this.lent;
      if (!control.isConnected) this.lent = null;
      else if (this.doc.activeElement !== region) this.lent = null;
      // Without scrolling: giving focus back must not move the pane the control sits in (a Load older press at the top of the messages holds the message being read).
      else if (this.available(control)) { this.lent = null; control.focus({preventScroll: true}); return; }
    }
    if (!this.onPage() || !this.last) return;
    if (this.last.isConnected) {
      // P-10, lending: still on the page but no longer able to hold focus.
      if (!this.available(this.last)) this.arm();
      return;
    }
    // P-9: it left the page; the mark still holds where it was.
    if (this.mark) this.arm();
  }

  private available(element: HTMLElement): boolean {
    return !element.matches(":disabled") && !element.closest("[inert]");
  }

  private arm(): void {
    if (this.pending) return;
    this.pending = true;
    // A rule that names its own target runs first (P-11); this acts only if focus is still on the page.
    this.env.frame(() => { this.pending = false; this.settle(); });
  }

  private settle(): void {
    if (!this.onPage() || !this.last) return;
    let closed: PopupPlace | undefined;
    let region: HTMLElement | undefined;
    for (const place of this.popupPlaces) {
      if (isOpenPopup(place.popup)) {
        region = place.popup;
        break;
      }
      closed = place;
    }
    if (!closed) {
      this.settleFromLast(region);
      return;
    }

    const {trigger, mark} = closed;
    this.last = trigger;
    this.mark = mark;
    this.lent = null;
    if (trigger.isConnected && this.available(trigger) && this.env.rendered(trigger)) {
      trigger.focus({preventScroll: true});
    } else if (trigger.isConnected && !this.available(trigger)) {
      this.settleFromLast(region);
    } else {
      this.settleFromPlace(region);
    }
  }

  private settleFromLast(popup?: HTMLElement): void {
    if (!this.last) return;
    if (this.last.isConnected) {
      if (this.available(this.last)) return;
      const region = popup ?? this.regionOf(this.last);
      this.lent = {control: this.last, region};
      this.focusRegion(region);
      return;
    }
    this.settleFromPlace(popup);
  }

  private settleFromPlace(popup?: HTMLElement): void {
    const mark = this.mark;
    this.mark = null;
    if (!mark) return;
    const region = popup ?? this.regionOf(mark.startContainer);
    const target = this.neighbour(region, mark);
    if (target) { target.focus(); this.guard(target); } else this.focusRegion(region);
  }

  /** The nearest open dialog or drawer (a drawer marks itself `data-focus-region`); otherwise the nearest scrolling pane; otherwise the page's `main`. */
  private regionOf(node: Node): HTMLElement {
    const start = node instanceof HTMLElement ? node : node.parentElement;
    const dialog = start?.closest<HTMLElement>(dialogSelector);
    if (dialog) return dialog;
    const view = this.doc.defaultView!;
    for (let element = start; element && element !== this.doc.body; element = element.parentElement) {
      const overflow = view.getComputedStyle(element).overflowY;
      if (overflow === "auto" || overflow === "scroll" || overflow === "overlay") return element;
    }
    return this.doc.querySelector<HTMLElement>("main") ?? this.doc.body;
  }

  /** For two frames after a hand-on, a dialog taking focus by script does not take it back from the control it was handed to. */
  private guard(target: HTMLElement): void {
    this.handed = target;
    this.env.frame(() => this.env.frame(() => { if (this.handed === target) this.handed = null; }));
  }

  /** The first able element after the place within the region, else the last before it. */
  private neighbour(region: HTMLElement, mark: Range): HTMLElement | null {
    let before: HTMLElement | null = null;
    const menu = popupTriggers.has(region) && region.matches('[role="menu"]');
    for (const element of region.querySelectorAll<HTMLElement>(tabbableSelector)) {
      // A menu moves focus among its items without making them Tab stops.
      const menuItem = menu && element.matches(menuItemSelector);
      if ((element.tabIndex < 0 && !menuItem) || (menuItem && element.hasAttribute("data-disabled")) ||
          !this.available(element) || !this.env.rendered(element)) continue;
      if (mark.comparePoint(element, 0) > 0) return element;
      before = element;
    }
    return before;
  }

  /** A region that cannot take focus is made focusable by script only, so it never becomes a Tab stop. */
  private focusRegion(region: HTMLElement): void {
    if (region !== this.doc.body && !region.hasAttribute("tabindex")) region.setAttribute("tabindex", "-1");
    region.focus({preventScroll: true});
  }
}
