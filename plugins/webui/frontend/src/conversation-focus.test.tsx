// @vitest-environment jsdom
// AT-428 / AT-409 rule 2. Focus moving into the scroller (Tab to Load older) makes the browser scroll to the focused control, and the scroll
// event arrives later: Chromium has scrolled before the focus event, WebKit applies the reveal 10 to 210 ms after it, and in both the list can
// resize (rows mounting at the new position) before the event is delivered. Every order of those events is checked against one reference:
// a reader the focus or a hand moved away is never pulled back to the bottom, and a reader nothing moved keeps following the latest.
import {answerBatch} from "./batch-fake";
import {act, useEffect, useState} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {useConversationScroll, type ConversationScroll} from "./conversation-scroll";
import {RoomController, type RoomTransport} from "./state";
import type {Message, RoomView} from "./types";

let host: HTMLDivElement, root: Root, height: number, client: number, scroll: ConversationScroll, observers: Array<(entries: unknown[]) => void>;
const message = (n: number): Message => ({id: `m${n}`, accepted_sequence: n, channel_id: "global", sender_member_id: n >= 1000 ? "self" : "agent", recipient_member_ids: [], content: {format: "text/plain", text: String(n)}, priority: "normal", created_at: "2026-11-04T00:00:00Z"});
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("requestAnimationFrame", vi.fn());
  observers = [];
  vi.stubGlobal("ResizeObserver", class {
    private readonly callback: (entries: unknown[]) => void;
    constructor(callback: (entries: unknown[]) => void) { this.callback = callback; observers.push(callback); }
    observe() {}
    disconnect() { observers = observers.filter(item => item !== this.callback); }
  });
  height = 5093; client = 643;
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(() => height);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(() => client);
  const positions = new WeakMap<HTMLElement, number>();
  Object.defineProperty(HTMLElement.prototype, "scrollTop", {configurable: true, get() { return positions.get(this) ?? 0; }, set(value: number) { positions.set(this, Math.max(0, Math.min(value, height - client))); }});
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.restoreAllMocks(); vi.unstubAllGlobals(); delete (HTMLElement.prototype as unknown as {scrollTop?: number}).scrollTop; });

async function mount() {
  const controller = new RoomController({fetchJSON: async (path: string) => await answerBatch(path, (id) => message(Number(id.split("m").at(-1)))) ?? message(Number(path.split("/m").at(-1))), later: vi.fn(), cancelLater: vi.fn(), now: () => 0} as unknown as RoomTransport);
  Object.assign(controller, {state: {connection: "connected", selectedChannelID: "global", messages: Array.from({length: 40}, (_, i) => message(i + 1)), hasMore: true, loadingOlder: false, snapshot: {caller: {member_id: "self"}}} as RoomView});
  function View() {
    const [room, setRoom] = useState(controller.current()); useEffect(() => controller.subscribe(setRoom), []);
    scroll = useConversationScroll(room.messages, room.messageChange, "global", "global", "self");
    return <section ref={scroll.scrollerRef} onScroll={() => scroll.onScroll()}><button id="pager">Load older messages</button><ol>{room.messages.map(m => <li key={m.id} data-message-id={m.id}><article>{m.id}</article></li>)}</ol></section>;
  }
  await act(async () => root.render(<View />));
  const element = host.querySelector("section")!, pager = host.querySelector<HTMLElement>("#pager")!;
  element.getBoundingClientRect = () => new DOMRect(0, 0, 800, 600);
  return {controller, element, pager};
}

// "focusScroll": the reveal was applied before the focus event (Chromium). "focusScrollLate": the focus event, then the reveal in the same task.
// "focusThenScroll": the WebKit order, the focus event first and the reveal landing afterwards with its scroll event not yet delivered.
// "focusStay": a focus on a control already in view, which scrolls nothing. "deliverGrow": a delivered scroll event that arrives together with a
// resize (rows mounting at the new position). "grow" changes the height and leaves the resize observers pending, as in the real window before they
// run; they run at the end. "appendTrim" is an append that trims old rows above (a following reader is moved up by the trim and must still follow,
// at the cap of the window). "toBottom" is the reader scrolling back to the latest (following again). "focusPending" is a browser focus on a control
// out of view whose reveal is still to come; "focusPlain" the same focus made by script without preventScroll (the browser reveals it); "focusOther" a focus on another control that is in view (the page's preventScroll or not); "pagerLayoutIn" the pending control coming into view by layout alone, with the list growing; "mdReveal" the folded-row reveal (MD-4) that puts the reader in browsing where they are; "jumpLatest" Jump to latest; "jumpTo" the page scrolling to a message itself and recording it; "send" the reader's own message arriving; "wheelStay" a wheel gesture that moves nothing (the reader at the top, or at the bottom); "composer" a composer layout change (`preserveLayout`) that grows the list; "focusQuiet" a page focus with preventScroll on such a control (nothing will scroll); "focusOut" is focus leaving the scroller, "focusWithin" focus moving to another control inside it, "revealNow" the browser's reveal of a focus still pending (only straight after one, with nothing recorded between).
const events = ["focusScroll", "focusScrollLate", "focusThenScroll", "focusStay", "deliver", "deliverGrow", "resize", "grow", "append", "appendTrim", "hand", "toBottom", "focusPending", "focusOut", "focusWithin", "revealNow", "focusQuiet", "focusPlain", "focusOther", "pagerLayoutIn", "composer", "wheelStay", "mdReveal", "jumpLatest", "jumpTo", "send"] as const;
type Event = typeof events[number];

function sequences(length: number): Event[][] {
  if (length === 0) return [[]];
  return sequences(length - 1).flatMap(prefix => events.map(event => [...prefix, event]));
}

// Sequences the model leaves out: a reveal with no focus pending (and the control coming into view by layout alone is "pagerLayoutIn"), a browser focus whose reveal never comes (a browser reveals every
// out-of-view focus it drives; a page focus that must not scroll uses preventScroll, which is "focusQuiet").
// A pending reveal ends when it is applied (the reader's own scroll does not end it: the reveal is the browser's and still comes), or when focus moves to another control or leaves (the pending control is then forgotten).
const resolves = new Set<Event>(["revealNow", "focusScroll", "focusScrollLate", "focusThenScroll", "focusOut", "focusQuiet", "focusOther"]);
function unrealistic(sequence: Event[]) {
  let pending = false, dirty = false, far = false, then = false;
  for (const event of sequence) {
    // A jump the page made while the reveal is still to come: the reveal lands later and the page puts the reader back; the reader's own scroll cancels only that put-back.
    // The model has no article geometry, so a page jump to a message cannot be put back; the geometry cases cover that order.
    if (event === "jumpTo" && pending) return true;
    if (event === "jumpLatest" && pending) then = true;
    if (["hand", "toBottom", "wheelStay"].includes(event)) then = false;
    if (event === "send" && pending) then = true;
    // The folded-row reveal follows a move: the reader is away from the latest when it comes.
    if (event === "mdReveal" && !far) return true;
    if (["focusScroll", "focusScrollLate", "focusThenScroll", "revealNow", "hand", "jumpTo"].includes(event)) far = true;
    else if (["toBottom", "jumpLatest", "send"].includes(event)) far = false;
    // The composer's layout change reads a layout the observers have caught up with, and "focusStay" or "pagerLayoutIn" put the pending control in view with no reveal (a layout entry cannot be told from a reveal).
    if (event === "grow") dirty = true;
    else if (event === "resize" || event === "pagerLayoutIn") dirty = false;
    if (event === "composer" && dirty) return true;
    if ((event === "focusStay" || event === "pagerLayoutIn") && pending) return true;
    if (event === "revealNow" && !pending) return true;
    if (resolves.has(event)) { pending = false; then = false; }
    else if (event === "focusPending" || event === "focusPlain") { pending = true; then = false; }
  }
  return pending;
}

// Longer orders the length-3 enumeration cannot reach: a pending reveal, an explicit navigation that forgets it, the reader back at the latest,
// and the old control coming into view by layout alone.
const longer: Event[][] = [
  ["focusPending", "jumpLatest", "revealNow"], ["focusPending", "jumpLatest", "hand", "pagerLayoutIn"], ["focusPending", "jumpLatest", "append", "revealNow"],
  ["focusPlain", "jumpLatest", "send", "revealNow"], ["jumpTo", "toBottom", "send", "pagerLayoutIn"],
  ["focusPending", "jumpLatest", "wheelStay", "revealNow"], ["focusPending", "jumpLatest", "wheelStay", "grow", "revealNow"], ["focusPending", "send", "wheelStay", "revealNow"],
];
it.each([...[1, 2, 3].flatMap(length => sequences(length)), ...longer].filter(sequence => !unrealistic(sequence)).map(sequence => [sequence.join(" > "), sequence] as const))("%s", async (_name, sequence) => {
  const {controller, element, pager} = await mount();
  expect(element.scrollTop).toBe(4450);
  const accepted = controller as unknown as {applyAccepted(generation: number, ids: string[]): Promise<void>};
  // Whether the focused control is in the scroller's view: out of view at a focus the browser must reveal, in view once its reveal is applied.
  let pagerIn = true;
  pager.getBoundingClientRect = () => pagerIn ? new DOMRect(0, 40, 100, 20) : new DOMRect(0, -4000, 100, 20);
  const focusIn = (inView: boolean) => {
    pagerIn = inView;
    return act(async () => { pager.dispatchEvent(new FocusEvent("focusin", {bubbles: true})); });
  };
  let away: number | undefined, next = 41;
  let pend = false, thenSet = false;
  for (const event of sequence) {
    if ((event === "jumpTo" || event === "jumpLatest") && pend) thenSet = true;
    if (["hand", "toBottom", "wheelStay"].includes(event)) thenSet = false;
    if (event === "send" && pend) thenSet = true;
    if (event === "focusPending" || event === "focusPlain") { pend = true; thenSet = false; }
    if (event === "focusScroll") { element.scrollTop = 0; away = 0; await focusIn(true); }
    else if (event === "focusScrollLate") { await act(async () => { pagerIn = false; pager.dispatchEvent(new FocusEvent("focusin", {bubbles: true})); element.scrollTop = 0; pagerIn = true; }); away = 0; }
    else if (event === "focusThenScroll") { await focusIn(false); element.scrollTop = 0; pagerIn = true; away = 0; }
    else if (event === "focusStay") await focusIn(true);
    else if (event === "focusPending") await focusIn(false);
    else if (event === "focusPlain") await act(async () => { pagerIn = false; pager.dispatchEvent(new FocusEvent("focusout", {bubbles: true, relatedTarget: null})); pager.blur(); pager.focus(); });
    else if (event === "focusQuiet") await act(async () => { pagerIn = false; pager.dispatchEvent(new FocusEvent("focusout", {bubbles: true, relatedTarget: null})); pager.blur(); pager.focus({preventScroll: true}); });
    else if (event === "revealNow") { element.scrollTop = 0; pagerIn = true; if (!thenSet) away = 0; pend = false; thenSet = false; }
    else if (event === "focusOther") await act(async () => { const other = element.querySelector("ol")!; other.getBoundingClientRect = () => new DOMRect(0, 100, 100, 20); other.dispatchEvent(new FocusEvent("focusin", {bubbles: true})); });
    else if (event === "pagerLayoutIn") { pagerIn = true; height += 314; await act(async () => observers.slice().forEach(callback => callback([]))); }
    else if (event === "mdReveal") { away = element.scrollTop; await act(async () => { element.dispatchEvent(new CustomEvent("teamup-focus-reveal")); }); }
    else if (event === "jumpLatest") { away = undefined; window.dispatchEvent(new Event("pointerup")); await act(async () => scroll.jumpToLatest()); }
    else if (event === "jumpTo") { element.scrollTop = 2000; away = 2000; pagerIn = false; await act(async () => scroll.recordPlacement()); }
    else if (event === "send") { height += 100; away = undefined; window.dispatchEvent(new Event("keyup")); await act(async () => accepted.applyAccepted(0, [`m${1000 + next++}`])); }
    else if (event === "wheelStay") await act(async () => { element.dispatchEvent(new WheelEvent("wheel", {deltaY: away === 0 ? -100 : 100})); element.dispatchEvent(new Event("scrollend")); });
    else if (event === "composer") await act(async () => { scroll.preserveLayout(() => { height += 100; }); });
    else if (event === "focusWithin") await act(async () => { pager.dispatchEvent(new FocusEvent("focusout", {bubbles: true, relatedTarget: element.querySelector("ol")})); });
    else if (event === "focusOut") await act(async () => { pager.dispatchEvent(new FocusEvent("focusout", {bubbles: true, relatedTarget: null})); });
    else if (event === "deliver") await act(async () => element.dispatchEvent(new Event("scroll")));
    else if (event === "deliverGrow") { height += 314; await act(async () => element.dispatchEvent(new Event("scroll"))); }
    else if (event === "resize") { height += 314; await act(async () => observers.slice().forEach(callback => callback([]))); }
    else if (event === "grow") height += 314;
    else if (event === "append") { height += 100; await act(async () => accepted.applyAccepted(0, [`m${next++}`])); }
    else if (event === "appendTrim") {
      const trimmed = 600;
      if (away === undefined) { height += 100 - trimmed; element.scrollTop = element.scrollTop - trimmed; } else height += 100;
      await act(async () => accepted.applyAccepted(0, [`m${next++}`]));
    }
    else if (event === "toBottom") { element.dispatchEvent(new WheelEvent("wheel", {deltaY: 100})); element.scrollTop = height; away = undefined; pagerIn = false; await act(async () => element.dispatchEvent(new Event("scroll"))); element.dispatchEvent(new Event("scrollend")); }
    else { element.dispatchEvent(new WheelEvent("wheel", {deltaY: -100})); element.scrollTop = 1000; away = 1000; pagerIn = false; await act(async () => element.dispatchEvent(new Event("scroll"))); }
    if (["focusScroll", "focusScrollLate", "focusThenScroll", "focusOut", "focusQuiet", "focusOther"].includes(event)) { pend = false; thenSet = false; }
  }
  // the observers that were pending, then the browser's late scroll event for whatever moved the scroller last
  await act(async () => observers.slice().forEach(callback => callback([])));
  await act(async () => element.dispatchEvent(new Event("scroll")));
  if (away === undefined) expect(element.scrollHeight - element.scrollTop - element.clientHeight).toBe(0);
  else { expect(element.scrollTop).toBe(away); expect(scroll.atBottom).toBe(false); }
});

// A short reveal (a control a little above the view) that arrives while the list also grows below: the growth is larger than the reveal's move,
// which no size-based test can tell apart from a resize. The control being in view is what marks the move as the focus's.
it.each(["deliverGrow", "observer", "append"] as const)("a 100 px reveal with 120 px of growth is not followed back down (%s)", async (first) => {
  const {controller, element, pager} = await mount();
  const accepted = controller as unknown as {applyAccepted(generation: number, ids: string[]): Promise<void>};
  let pagerIn = false;
  pager.getBoundingClientRect = () => pagerIn ? new DOMRect(0, 40, 100, 20) : new DOMRect(0, -40, 100, 20);
  await act(async () => { pager.dispatchEvent(new FocusEvent("focusin", {bubbles: true})); });
  element.scrollTop = 4350; pagerIn = true; height += 120;
  if (first === "deliverGrow") await act(async () => element.dispatchEvent(new Event("scroll")));
  else if (first === "observer") await act(async () => observers.slice().forEach(callback => callback([])));
  else await act(async () => accepted.applyAccepted(0, ["m41"]));
  await act(async () => element.dispatchEvent(new Event("scroll")));
  expect(element.scrollTop).toBe(4350);
  expect(scroll.atBottom).toBe(false);
});

// Ending a pending reveal. The control is out of view at the focus; each case then puts it in view by some other means than its reveal.
function pendingFocus(setup: Awaited<ReturnType<typeof mount>>) {
  let top = -40, bottom = -20;
  setup.pager.getBoundingClientRect = () => new DOMRect(0, top, 100, bottom - top);
  return {
    focus: () => act(async () => { setup.pager.dispatchEvent(new FocusEvent("focusin", {bubbles: true})); }),
    place: (nextTop: number, nextBottom: number) => { top = nextTop; bottom = nextBottom; },
  };
}

it("focus leaving the scroller ends a pending reveal, so a later move of the control into view is not read as it", async () => {
  const room = await mount(), control = pendingFocus(room);
  await control.focus();
  await act(async () => { room.pager.dispatchEvent(new FocusEvent("focusout", {bubbles: true, relatedTarget: null})); });
  control.place(40, 60); height += 314;
  await act(async () => room.element.dispatchEvent(new Event("scroll")));
  expect(room.element.scrollHeight - room.element.scrollTop - room.element.clientHeight).toBe(0);
});

it("a reveal that leaves its control only partly in view is still the reveal", async () => {
  const room = await mount(), control = pendingFocus(room);
  await control.focus();
  room.element.scrollTop = 0; control.place(-10, 10); height += 314;
  await act(async () => room.element.dispatchEvent(new Event("scroll")));
  expect(room.element.scrollTop).toBe(0);
  expect(scroll.atBottom).toBe(false);
});

it("a pending control that left the document does not count as in view", async () => {
  const room = await mount(), control = pendingFocus(room);
  await control.focus();
  room.pager.remove(); control.place(40, 60); height += 314;
  await act(async () => room.element.dispatchEvent(new Event("scroll")));
  expect(room.element.scrollHeight - room.element.scrollTop - room.element.clientHeight).toBe(0);
});

it("a reveal is settled once: the reader who returns to the latest follows it again even with the control still in view", async () => {
  const room = await mount(), control = pendingFocus(room);
  await control.focus();
  room.element.scrollTop = 0; control.place(40, 60);
  await act(async () => room.element.dispatchEvent(new Event("scroll")));
  expect(scroll.atBottom).toBe(false);
  await act(async () => scroll.jumpToLatest());
  await act(async () => room.element.dispatchEvent(new Event("scroll")));
  height += 314;
  await act(async () => room.element.dispatchEvent(new Event("scroll")));
  expect(room.element.scrollHeight - room.element.scrollTop - room.element.clientHeight).toBe(0);
});

it("a page preventScroll focus stays quiet when the control it leaves focuses another by script", async () => {
  const room = await mount();
  let pagerIn = false;
  room.pager.getBoundingClientRect = () => pagerIn ? new DOMRect(0, 40, 100, 20) : new DOMRect(0, -40, 100, 20);
  const out = () => new DOMRect(0, -4000, 100, 20);
  const old = document.createElement("button"), third = document.createElement("button");
  old.getBoundingClientRect = third.getBoundingClientRect = out;
  room.element.append(old, third);
  await act(async () => old.focus());
  old.addEventListener("blur", () => third.focus());
  // The nested plain focus must not leave the outer focus reading "not quiet".
  await act(async () => room.pager.focus({preventScroll: true}));
  pagerIn = true; height += 314;
  await act(async () => observers.slice().forEach(callback => callback([])));
  expect(room.element.scrollHeight - room.element.scrollTop - room.element.clientHeight).toBe(0);
});
