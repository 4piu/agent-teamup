// KEEPPLACE P-9 to P-11: keyboard focus never falls to the page.
//
// One page-wide observer, not code beside each control. It remembers the control that last had focus and its place in the
// document, as a live Range that the browser keeps true through any later removal (of its neighbours, or of the pane around
// it). When a DOM change
// leaves focus on the page itself (the control was removed, P-9, or became unavailable, P-10), it hands focus on in the
// same frame, after rules that name their own target (P-11) have had their turn. While focus is where it should be, a
// change costs one comparison: nothing scans the page or a list on a message arrival.

const tabbableSelector = 'a[href],button,input,select,textarea,summary,[tabindex]';
const dialogSelector = 'dialog[open],[role="dialog"],[aria-modal="true"],[data-focus-region]';
const keepers = new WeakMap<Document, FocusKeeper>();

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
    this.last = null; this.mark = null; this.lent = null;
  }

  /** P-11: return synchronously, so no queued generic settlement can take this close first. */
  captureReturn(target: HTMLElement | null): (current?: HTMLElement | null) => void {
    const place = (element: HTMLElement | null) => {
      if (!element?.isConnected) return null;
      const mark = this.doc.createRange();
      mark.setStartAfter(element);
      mark.collapse(true);
      return mark;
    };
    const mark = place(target);
    return (current = target) => {
      this.last = current;
      this.mark = current === target ? mark : place(current);
      this.lent = null;
      if (current?.isConnected && this.available(current)) current.focus();
      else this.settleFromLast();
    };
  }

  private readonly focusin = (event: Event) => {
    const target = event.target as HTMLElement | null;
    if (!target || target === this.doc.body) return;
    // A modal dialog's own focus handling puts focus on the dialog when the control that held it is removed: that is the page losing
    // focus, not the person moving it, so the place is still the removed control's.
    if (this.fellBackToRegion(target)) { this.arm(); return; }
    // The dialog takes focus once more just after a hand-on (its own handling of the removal): the hand-on stands.
    const handed = this.handed;
    if (handed && handed.isConnected && this.available(handed) && target.getAttribute("tabindex") === "-1" && target.matches(dialogSelector) && target.contains(handed)) { this.handed = null; handed.focus(); return; }
    this.last = target;
    this.mark = this.doc.createRange();
    this.mark.setStartAfter(target);
    this.mark.collapse(true);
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

  /** Focus is on a dialog (or drawer) that holds the removed control's place, and the dialog took it by script only. */
  private fellBackToRegion(node: Element): boolean {
    const mark = this.mark;
    return Boolean(this.last && !this.last.isConnected && mark && node.getAttribute("tabindex") === "-1" && node.matches(dialogSelector) && node.contains(mark.startContainer));
  }

  private changed(records: MutationRecord[]): void {
    // P-10, giving back: the lending control is available again while its region still has focus.
    if (this.lent) {
      const {control, region} = this.lent;
      if (!control.isConnected) this.lent = null;
      else if (this.doc.activeElement !== region) this.lent = null;
      else if (this.available(control)) { this.lent = null; control.focus(); return; }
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
    this.settleFromLast();
  }

  private settleFromLast(): void {
    if (!this.last) return;
    if (this.last.isConnected) {
      if (this.available(this.last)) return;
      const region = this.regionOf(this.last);
      this.lent = {control: this.last, region};
      this.focusRegion(region);
      return;
    }
    const mark = this.mark;
    this.mark = null;
    if (!mark) return;
    const region = this.regionOf(mark.startContainer);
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
    for (const element of region.querySelectorAll<HTMLElement>(tabbableSelector)) {
      if (element.tabIndex < 0 || !this.available(element) || !this.env.rendered(element)) continue;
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
