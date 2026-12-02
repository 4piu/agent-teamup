// @vitest-environment jsdom
import {act, useMemo, useRef} from "react";
import {createPortal} from "react-dom";
import {createRoot} from "react-dom/client";
import {afterEach, beforeEach, expect, test, vi} from "vitest";
import {useConversationScroll} from "./conversation-scroll";
import {rangeNeedsCommit, useConversationFocus, useConversationVirtual} from "./conversation-virtual";
import type {Message} from "./types";

const height = 600;
let header = 48;
const dayHeadingHeight = 40;
const messages = Array.from({length: 450}, (_, index) => ({
  id: `m${index}`, accepted_sequence: index, sender_member_id: "other",
} as Message));
const windowAt = (start: number) => messages.slice(start, start + 300);
const sizes = new Map<string, number>();
let addedHeight = 0;
const size = (element: HTMLElement) => element.matches("li")
  ? (sizes.get(element.dataset.messageId!) ?? (135 + Number(element.dataset.messageId?.slice(1)) % 3 * 12 + addedHeight)) +
    (element.firstElementChild?.tagName === "H3" ? dayHeadingHeight : 0)
  : height;
let host: HTMLDivElement;
let root: ReturnType<typeof createRoot>;

beforeEach(() => {
  header = 48;
  addedHeight = 0;
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) { return size(this); });
  vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockReturnValue(800);
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    const top = this.closest("section")?.scrollTop ?? 0;
    if (this.matches("ol")) return new DOMRect(0, header - top, 800, parseFloat(this.style.height) || 0);
    if (this.matches("li")) return new DOMRect(0, header + (parseFloat(this.style.top) || 0) - top, 800, size(this));
    if (this.matches("article")) {
      const row = this.parentElement!;
      const heading = row.firstElementChild?.tagName === "H3" ? dayHeadingHeight : 0;
      return new DOMRect(0, row.getBoundingClientRect().top + 12 + heading, 800, size(row) - 12 - heading);
    }
    return new DOMRect(0, 0, 800, height);
  });
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  sizes.clear();
});

function setupVirtualHarness({deferScroll = false, showDayHeading = false} = {}) {
  let conversation: ReturnType<typeof useConversationVirtual>;
  let viewport: HTMLElement;
  function Harness({start, serial = 0, reason = "older", shown = true, pager = true}: {start: number; shown?: boolean; pager?: boolean; serial?: number; reason?: "older" | "newer" | "live" | "read-state"}) {
    const rows = useMemo(() => windowAt(start), [start, serial]);
    const scroller = useRef<HTMLElement | null>(null);
    conversation = useConversationVirtual(rows, scroller, shown, pager);
    const {virtualizer, setList, list, offsetForMessage} = conversation;
    const change = useMemo(() => serial ? {reason, serial} : undefined, [reason, serial]);
    const scroll = useConversationScroll(rows, change, shown ? "room" : undefined, "Room", undefined,
      {scroller, list, offsetForMessage});
    if (!shown) return null;
    return <section onScroll={scroll.onScroll} ref={element => {
      scroller.current = element;
      if (!element || element === viewport) return;
      viewport = element;
      let top = 0;
      Object.defineProperties(element, {
        clientHeight: {get: () => height},
        scrollHeight: {get: () => header + (parseFloat(element.querySelector("ol")?.style.height ?? "") || 0)},
        scrollTop: {
          get: () => top,
          set: (value: number) => {
            const next = Math.max(0, Math.min(value, element.scrollHeight - height));
            if (next === top) return;
            top = next;
            if (!deferScroll) queueMicrotask(() => element.dispatchEvent(new Event("scroll")));
          },
        },
      });
      element.scrollTo = (options?: ScrollToOptions | number, y?: number) => {
        element.scrollTop = (typeof options === "number" ? y : options?.top) ?? 0;
      };
    }}>
      {pager && <div className="history-paging"><button>Load older messages</button></div>}
      <ol ref={setList} data-window-count={rows.length}>{virtualizer.getVirtualItems().map(({index, key}) =>
        <li key={key} ref={virtualizer.measureElement} data-index={index} data-message-id={rows[index].id}>
          {showDayHeading && index === 0 && <h3>Day heading</h3>}<article>{key}</article>
        </li>
      )}</ol>
    </section>;
  }

  const row = (id: string) => host.querySelector<HTMLElement>(`[data-message-id="${id}"]`);
  const checkMounted = () => {
    const mounted = Array.from(host.querySelectorAll("li"));
    const visible = mounted.filter(node => {
      const box = node.getBoundingClientRect();
      return box.top < height && box.bottom > 0;
    });
    expect(visible.length).toBeGreaterThan(0);
    expect(mounted.length).toBeLessThanOrEqual(visible.length + 10);
    expect(host.querySelector("ol")?.dataset.windowCount).toBe("300");
  };

  return {Harness, row, checkMounted, conversation: () => conversation, viewport: () => viewport};
}

test("mounts only the view and overscan, holds two capped prepends, and mounts an offscreen target", async () => {
  const {Harness, row, checkMounted, conversation: getConversation} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  checkMounted();
  expect(row("m320")).toBeNull();
  await act(async () => expect(getConversation().scrollToMessage("m120", "center")).toBeTypeOf("number"));
  const anchor = [...host.querySelectorAll<HTMLElement>("li")].find(node => node.getBoundingClientRect().bottom > 0)!;
  const offset = anchor.getBoundingClientRect().top;
  for (const [serial, start] of [[1, 70], [2, 40]]) {
    await act(async () => root.render(<Harness start={start} serial={serial} />));
    expect(Math.abs(anchor.getBoundingClientRect().top - offset)).toBeLessThanOrEqual(1);
    expect(anchor.isConnected).toBe(true);
    checkMounted();
  }

  expect(row("m320")).toBeNull();
  await act(async () => expect(getConversation().scrollToMessage("m320", "center")).toBeTypeOf("number"));
  expect(row("m320")?.getBoundingClientRect().top).toBeGreaterThan(0);
  expect(row("m320")?.getBoundingClientRect().bottom).toBeLessThan(height);

  // The final candidate also tests the first measurement at the new width.
  expect(row("m120")).toBeNull();
  addedHeight = 40;
  await act(async () => expect(getConversation().scrollToMessage("m120", "center")).toBeTypeOf("number"));
  const target = row("m120")!;
  const next = row("m121")!;
  expect(Math.abs(next.getBoundingClientRect().top - target.getBoundingClientRect().bottom)).toBeLessThanOrEqual(1);
});

test("a prepend while a jump is still settling keeps the held row once the frames run", async () => {
  const {Harness, row, conversation: getConversation} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => expect(getConversation().scrollToMessage("m120", "center")).toBeTypeOf("number"));
  const anchor = [...host.querySelectorAll<HTMLElement>("li")].find(node => node.getBoundingClientRect().bottom > 0)!;
  const offset = anchor.getBoundingClientRect().top;
  await act(async () => root.render(<Harness start={70} serial={1} />));
  // Let the library's settling frames run after the window changed (the failure this guards needed them to elapse).
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 150)); });
  expect(anchor.isConnected).toBe(true);
  expect(Math.abs(anchor.getBoundingClientRect().top - offset)).toBeLessThanOrEqual(1);
  expect(row("m120")).not.toBeNull();
});

test("a prepend after the jump landed cancels nothing, and an append during a jump keeps it", async () => {
  const {Harness, conversation: getConversation} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  const cancel = vi.spyOn(getConversation().virtualizer, "cancelScroll");
  await act(async () => expect(getConversation().scrollToMessage("m120", "center")).toBeTypeOf("number"));
  await act(async () => root.render(<Harness start={100} serial={1} reason="live" />)); // same window: the index is unchanged
  expect(cancel).not.toHaveBeenCalled();
  await act(async () => getConversation().endJump());
  cancel.mockClear();
  await act(async () => root.render(<Harness start={70} serial={2} />));
  expect(cancel).not.toHaveBeenCalled();
});

test("moves focus to the scroller when a portalled row menu unmounts", async () => {
  function Harness({mounted}: {mounted: boolean}) {
    const scroller = useRef<HTMLElement | null>(null);
    const onFocus = useConversationFocus(scroller);
    return <section ref={scroller} tabIndex={0}><ol>
      {mounted && <li onFocusCapture={onFocus}>{createPortal(<button id="row-menu">Reply</button>, document.body)}</li>}
    </ol></section>;
  }

  await act(async () => root.render(<Harness mounted />));
  await act(async () => document.getElementById("row-menu")!.focus());
  expect(document.activeElement?.id).toBe("row-menu");
  const scroller = host.querySelector("section")!;
  const focus = vi.spyOn(scroller, "focus");
  await act(async () => root.render(<Harness mounted={false} />));
  expect(document.activeElement).toBe(scroller);
  expect(focus).toHaveBeenCalledWith({preventScroll: true});
});

test("an updated but unmounted message keeps the geometry until remount", async () => {
  const {Harness, row, conversation: getConversation, viewport} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => expect(getConversation().scrollToMessage("m120", "center")).toBeTypeOf("number"));
  const originalMeasuredSize = getConversation().virtualizer.itemSizeCache.get("m120");
  expect(originalMeasuredSize).toBe(135);
  await act(async () => expect(getConversation().scrollToMessage("m280", "center")).toBeTypeOf("number"));
  expect(row("m120")).toBeNull();
  const oldScrollHeight = viewport().scrollHeight;
  const original = messages[120];
  try {
    messages[120] = {...original, content: {format: "plain", text: "A live edit of a cached offscreen row"}};
    await act(async () => root.render(<Harness start={100} serial={1} reason="read-state" />));
    expect(row("m120")).toBeNull();
    expect(viewport().scrollHeight).toBe(oldScrollHeight);
  } finally {
    messages[120] = original;
  }
});

test("evicting a formerly focused row does not steal focus from outside the conversation", async () => {
  function Harness({mounted}: {mounted: boolean}) {
    const scroller = useRef<HTMLElement | null>(null);
    const onFocus = useConversationFocus(scroller);
    return <><section ref={scroller} tabIndex={0}><ol>
      {mounted && <li onFocusCapture={onFocus}><button id="row-reply">Reply</button></li>}
    </ol></section><textarea aria-label="Compose" /></>;
  }
  await act(async () => root.render(<Harness mounted />));
  const composer = host.querySelector("textarea")!;
  await act(async () => {
    host.querySelector("button")!.focus();
    composer.focus();
    composer.blur();
  });
  expect(document.activeElement).toBe(document.body);
  await act(async () => root.render(<Harness mounted={false} />));
  expect(document.activeElement).toBe(document.body);
});

const observers = new Set<ManualResizeObserver>();
class ManualResizeObserver {
  elements = new Map<Element, ResizeObserverOptions | undefined>();
  constructor(readonly callback: ResizeObserverCallback) { observers.add(this); }
  observe(node: Element, options?: ResizeObserverOptions) { this.elements.set(node, options); }
  unobserve(node: Element) { this.elements.delete(node); }
  disconnect() { observers.delete(this); this.elements.clear(); }
  fire(elements: Element[], box?: ResizeObserverBoxOptions) {
    const entries = elements.filter(element => this.elements.get(element)?.box === box && this.elements.has(element))
      .map(target => {
        const boxSize = [{blockSize: size(target as HTMLElement), inlineSize: 800}];
        return {target, borderBoxSize: boxSize, contentBoxSize: boxSize, devicePixelContentBoxSize: boxSize, contentRect: target.getBoundingClientRect()};
      });
    if (entries.length) this.callback(entries, this as unknown as ResizeObserver);
  }
}

test("keeps the paging controls in view through error entry and width reflow at the top", async () => {
  vi.stubGlobal("ResizeObserver", ManualResizeObserver);
  const {Harness, viewport, row} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  const scroller = viewport();
  await act(async () => {
    scroller.scrollTop = 0;
    scroller.dispatchEvent(new Event("scroll"));
  });
  const paging = scroller.firstElementChild!;
  const retry = paging.querySelector("button")!;
  retry.textContent = "Retry";
  const error = document.createElement("span");
  error.className = "error";
  paging.append(error);
  const article = row("m100")!.querySelector("article")!;
  const initialTop = article.getBoundingClientRect().top;
  header += 52;
  await act(async () => {
    for (const observer of observers) observer.fire([paging]);
  });
  expect(scroller.scrollTop).toBe(0);
  expect(article.getBoundingClientRect().top).toBe(initialTop + 52);

  header += 24;
  await act(async () => {
    for (const observer of observers) observer.fire([scroller, paging]);
  });
  expect(scroller.scrollTop).toBe(0);
  expect(article.getBoundingClientRect().top).toBe(initialTop + 76);
  expect(retry.isConnected).toBe(true);

  error.remove();
  header -= 76;
  await act(async () => {
    for (const observer of observers) observer.fire([paging]);
  });
  expect(scroller.scrollTop).toBe(0);
  expect(article.getBoundingClientRect().top).toBe(initialTop);
});

test("a batched width shrink above the anchor keeps the first row in place", async () => {
  vi.stubGlobal("ResizeObserver", ManualResizeObserver);
  const {Harness, conversation: getConversation, viewport} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => expect(getConversation().scrollToMessage("m220", "center")).toBeTypeOf("number"));
  for (let frame = 0; frame < 4; frame++)
    await act(async () => new Promise<void>(resolve => requestAnimationFrame(() => resolve())));
  getConversation().virtualizer.cancelScroll();
  const rootElement = viewport();
  const inView = () => Array.from(host.querySelectorAll<HTMLElement>('li')).find(n => n.getBoundingClientRect().bottom > 0)!;
  const anchor = inView();
  const before = anchor.getBoundingClientRect().top;
  const above = [anchor.previousElementSibling!, anchor.previousElementSibling!.previousElementSibling!].reverse() as HTMLElement[];
  for (const element of above)
    sizes.set(element.dataset.messageId!, 55);
  await act(async () => {
    for (const observer of observers) observer.fire([rootElement], 'border-box');
    for (const observer of observers) observer.fire([rootElement, ...above], 'border-box');
  });
  expect(anchor.isConnected).toBe(true);
  expect(above.every(element => getConversation().virtualizer.itemSizeCache.get(element.dataset.messageId!) === 55)).toBe(true);
  expect(Math.abs(anchor.getBoundingClientRect().top - before)).toBeLessThanOrEqual(1);
  expect(inView()).toBe(anchor);
});

test("reconciles an offscreen target's key when an in-flight history page prepends", async () => {
  const {Harness, row, conversation: getConversation, viewport} = setupVirtualHarness({deferScroll: true});
  const frame = () => new Promise<void>(resolve => requestAnimationFrame(() => resolve()));
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => viewport().dispatchEvent(new Event("scroll")));
  expect(row("m210")).toBeNull();
  let requestedIndex: number | undefined;
  await act(async () => {
    requestedIndex = getConversation().scrollToMessage("m210", "center");
  });
  expect(requestedIndex).toBe(110);
  await act(async () => root.render(<Harness start={70} serial={1} />));
  await act(async () => {
    expect(getConversation().scrollToMessage("m210", "center", requestedIndex)).toBe(140);
  });
  for (let i = 0; i < 5; i++) {
    await act(async () => { await frame(); viewport().dispatchEvent(new Event("scroll")); });
  }
  const target = row("m210");
  expect(target).not.toBeNull();
  expect(target!.getBoundingClientRect().top).toBeGreaterThan(0);
  expect(target!.getBoundingClientRect().bottom).toBeLessThan(height);
});

test("crossed count includes the loaded prefix beyond the mounted DOM", async () => {
  const {Harness, row, conversation: getConversation, viewport} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => expect(getConversation().scrollToMessage("m275", "center")).toBeTypeOf("number"));
  getConversation().virtualizer.cancelScroll();
  const article = row("m275")!.querySelector("article")!;
  await act(async () => { viewport().scrollTop += article.getBoundingClientRect().top; });
  expect(article.getBoundingClientRect().top).toBe(0);
  expect(row("m101")).toBeNull();
  expect(getConversation().crossedCount(viewport())).toBe(175);
  await act(async () => { viewport().scrollTop += 1; });
  expect(article.getBoundingClientRect().top).toBe(-1);
  expect(getConversation().crossedCount(viewport())).toBe(176);
});

test("follows the latest through 20 appends that trim the oldest rows", async () => {
  vi.stubGlobal("ResizeObserver", ManualResizeObserver);
  const {Harness, row, viewport} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  for (let serial = 1; serial <= 20; serial++) {
    await act(async () => root.render(<Harness start={100 + serial} serial={serial} reason="live" />));
    await act(async () => {
      const ol = host.querySelector("ol")!;
      for (const observer of observers) observer.fire([ol]);
    });
    const pane = viewport();
    expect(pane.scrollHeight - pane.clientHeight - pane.scrollTop).toBeLessThanOrEqual(1);
    expect(row('m' + (399 + serial))?.isConnected).toBe(true);
  }
});

test("loading the newest page from the bottom of an older window keeps the reader's anchor", async () => {
  const {Harness, row, viewport} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  const pane = viewport();
  expect(pane.scrollHeight - pane.clientHeight - pane.scrollTop).toBeLessThanOrEqual(1);
  const anchor = Array.from(host.querySelectorAll<HTMLElement>("li")).find(item => item.getBoundingClientRect().bottom > 0)!;
  const anchorID = anchor.dataset.messageId!;
  const before = anchor.getBoundingClientRect().top;
  expect(windowAt(120).some(message => message.id === anchorID)).toBe(true);
  await act(async () => root.render(<Harness start={120} serial={1} reason="newer" />));
  const after = row(anchorID);
  expect(after).not.toBeNull();
  expect(Math.abs(after!.getBoundingClientRect().top - before)).toBeLessThanOrEqual(1);
});

test("a passive remount of the same channel restores the row and offset", async () => {
  const {Harness, row, conversation: getConversation, viewport} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => expect(getConversation().scrollToMessage("m220", "center")).toBeTypeOf("number"));
  getConversation().virtualizer.cancelScroll();
  const anchor = Array.from(host.querySelectorAll<HTMLElement>("li")).find(item => item.getBoundingClientRect().bottom > 0)!;
  const anchorID = anchor.dataset.messageId!;
  const before = anchor.getBoundingClientRect().top;
  await act(async () => root.render(<Harness start={100} shown={false} />));
  await act(async () => root.render(<Harness start={100} />));
  const after = row(anchorID);
  expect(after).not.toBeNull();
  expect(Math.abs(after!.getBoundingClientRect().top - before)).toBeLessThanOrEqual(1);
});

test("a prepend holds the visible article when its day heading moves to the older rows", async () => {
  const {Harness, row, viewport} = setupVirtualHarness({showDayHeading: true});
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => {
    viewport().scrollTop = 0;
    viewport().dispatchEvent(new Event("scroll"));
  });
  const article = row("m100")!.querySelector("article")!;
  const top = article.getBoundingClientRect().top;
  expect(row("m100")!.querySelector("h3")).not.toBeNull();

  await act(async () => root.render(<Harness start={70} serial={1} />));

  expect(article.isConnected).toBe(true);
  expect(row("m100")!.querySelector("h3")).toBeNull();
  expect(Math.abs(article.getBoundingClientRect().top - top)).toBeLessThanOrEqual(1);
});

test("a native scroll across a virtual range records the newly mounted article before autoload", async () => {
  const {Harness, row, viewport} = setupVirtualHarness({deferScroll: true, showDayHeading: true});
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => viewport().dispatchEvent(new Event("scroll")));
  expect(row("m100")).toBeNull();

  await act(async () => {
    viewport().scrollTop = 0;
    viewport().dispatchEvent(new Event("scroll"));
  });
  const article = row("m100")!.querySelector("article")!;
  const top = article.getBoundingClientRect().top;

  await act(async () => root.render(<Harness start={70} serial={1} />));

  expect(article.isConnected).toBe(true);
  expect(Math.abs(article.getBoundingClientRect().top - top)).toBeLessThanOrEqual(1);
});

test("the position of an unread message is available before its range mounts", async () => {
  const {Harness, row, viewport, conversation: getConversation} = setupVirtualHarness({deferScroll: true});
  await act(async () => root.render(<Harness start={100} />));
  await act(async () => viewport().dispatchEvent(new Event("scroll")));
  const conversation = getConversation();
  const top = conversation.offsetForMessage("m120")!;
  expect(row("m120")).toBeNull();
  expect(conversation.isMessageStartVisible(viewport(), "m120")).toBe(false);

  viewport().scrollTop = top;
  expect(row("m120")).toBeNull();
  expect(conversation.isMessageStartVisible(viewport(), "m120")).toBe(true);
});

test("holds the article when an older pager added by forward paging resizes", async () => {
  vi.stubGlobal("ResizeObserver", ManualResizeObserver);
  const {Harness, viewport} = setupVirtualHarness();
  header = 0;
  await act(async () => root.render(<Harness start={40} pager={false} />));
  const scroller = viewport();
  const list = scroller.querySelector("ol");
  expect(scroller.querySelector(".history-paging")).toBeNull();
  header = 48;
  await act(async () => root.render(<Harness start={70} serial={1} reason="newer" />));
  expect(scroller.querySelector("ol")).toBe(list);
  const paging = scroller.querySelector(".history-paging")!;
  expect(paging).not.toBeNull();
  await act(async () => {
    scroller.scrollTop = 900;
    scroller.dispatchEvent(new Event("scroll"));
  });
  const article = Array.from(scroller.querySelectorAll("article"))
    .find(node => node.getBoundingClientRect().bottom > 0)!;
  expect(article).toBeDefined();
  const before = article.getBoundingClientRect().top;
  header += 24;
  await act(async () => {
    for (const observer of observers) observer.fire([paging]);
  });
  expect(article.isConnected).toBe(true);
  expect(Math.abs(article.getBoundingClientRect().top - before)).toBeLessThanOrEqual(1);
});

// MB-11b(2): the page waits while the person's gesture keeps the list from setting the scroll, and is woken by every release in the task of that release.
type Library = {_wheelTimer: number | null; _holdOffset: number; _canWriteScroll: () => boolean; _flushHoldIfReady: (sync: boolean) => void; _iosGesture: {end: () => void}};
const pendingState = async (resolve: () => Promise<void>) => { let done = false; void resolve().then(() => { done = true; }); await Promise.resolve(); await Promise.resolve(); return () => done; };

test("the page waits for a wheel hold and is woken by the library's release, with no timer of its own", async () => {
  const {Harness, conversation: getConversation} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  const library = getConversation().virtualizer as unknown as Library;
  expect((await pendingState(() => getConversation().whenListCanSetScroll()))()).toBe(true);
  library._wheelTimer = 1;
  const woken = await pendingState(() => getConversation().whenListCanSetScroll());
  expect(woken()).toBe(false);
  library._wheelTimer = null;
  await act(async () => library._flushHoldIfReady(true));
  expect(woken()).toBe(true);
});

test("the end of an iOS gesture that clears the tail without a held correction wakes the page", async () => {
  const {Harness, conversation: getConversation} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  const library = getConversation().virtualizer as unknown as Library;
  let motion = true;
  library._canWriteScroll = () => !motion;
  const woken = await pendingState(() => getConversation().whenListCanSetScroll());
  expect(woken()).toBe(false);
  // A command's `end()` with no correction held: the library does not flush after it.
  motion = false;
  library._iosGesture.end();
  await Promise.resolve(); await Promise.resolve(); await Promise.resolve();
  expect(woken()).toBe(true);
});

test("an end() that is followed at once by a new gesture does not wake the page", async () => {
  const {Harness, conversation: getConversation} = setupVirtualHarness();
  await act(async () => root.render(<Harness start={100} />));
  const library = getConversation().virtualizer as unknown as Library;
  let motion = true;
  library._canWriteScroll = () => !motion;
  const woken = await pendingState(() => getConversation().whenListCanSetScroll());
  library._iosGesture.end();
  await Promise.resolve(); await Promise.resolve(); await Promise.resolve();
  expect(woken()).toBe(false);
  motion = false;
  library._iosGesture.end();
  await Promise.resolve(); await Promise.resolve(); await Promise.resolve();
  expect(woken()).toBe(true);
});

test("a scroll that moved the library's range to rows that are not on screen is committed in its frame (AT-440)", () => {
  const shown = {startIndex: 89, endIndex: 99};
  expect(rangeNeedsCommit({startIndex: 0, endIndex: 8}, shown)).toBe(true);
  expect(rangeNeedsCommit({startIndex: 89, endIndex: 100}, shown)).toBe(true);
  expect(rangeNeedsCommit({startIndex: 0, endIndex: 8}, null)).toBe(true);
  // Nothing to commit when the range is the one shown, or the library has no range.
  expect(rangeNeedsCommit({startIndex: 89, endIndex: 99}, shown)).toBe(false);
  expect(rangeNeedsCommit(null, shown)).toBe(false);
  expect(rangeNeedsCommit(undefined, null)).toBe(false);
});
