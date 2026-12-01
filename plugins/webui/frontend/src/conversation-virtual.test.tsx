// @vitest-environment jsdom
import {act, useMemo, useRef} from "react";
import {createPortal} from "react-dom";
import {createRoot} from "react-dom/client";
import {afterEach, beforeEach, expect, test, vi} from "vitest";
import {useConversationScroll} from "./conversation-scroll";
import {useConversationFocus, useConversationVirtual} from "./conversation-virtual";
import type {Message} from "./types";

const height = 600;
const header = 48;
const messages = Array.from({length: 450}, (_, index) => ({
  id: `m${index}`, accepted_sequence: index, sender_member_id: "other",
} as Message));
const windowAt = (start: number) => messages.slice(start, start + 300);
let addedHeight = 0;
const size = (element: HTMLElement) => element.matches("li")
  ? 135 + Number(element.dataset.messageId?.slice(1)) % 3 * 12 + addedHeight
  : height;
let host: HTMLDivElement;
let root: ReturnType<typeof createRoot>;

beforeEach(() => {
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
      return new DOMRect(0, row.getBoundingClientRect().top + 12, 800, size(row) - 12);
    }
    return new DOMRect(0, 0, 800, height);
  });
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

test("mounts only the view and overscan, holds two capped prepends, and mounts an offscreen target", async () => {
  let conversation: ReturnType<typeof useConversationVirtual>;
  let viewport: HTMLElement;
  function Harness({start, serial = 0}: {start: number; serial?: number}) {
    const rows = useMemo(() => windowAt(start), [start]);
    const scroller = useRef<HTMLElement | null>(null);
    conversation = useConversationVirtual(rows, scroller, true, true);
    const {virtualizer, setList, list, offsetForMessage} = conversation;
    const change = useMemo(() => serial ? {reason: "older" as const, serial} : undefined, [serial]);
    const scroll = useConversationScroll(rows, change, "room", "Room", undefined,
      {scroller, list, offsetForMessage, reachesLatest: false});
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
            queueMicrotask(() => element.dispatchEvent(new Event("scroll")));
          },
        },
      });
      element.scrollTo = (options?: ScrollToOptions | number, y?: number) => {
        element.scrollTop = (typeof options === "number" ? y : options?.top) ?? 0;
      };
    }}>
      <button>Load older messages</button>
      <ol ref={setList} data-window-count={rows.length}>{virtualizer.getVirtualItems().map(({index, key}) =>
        <li key={key} ref={virtualizer.measureElement} data-index={index} data-message-id={rows[index].id}><article>{key}</article></li>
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

  await act(async () => root.render(<Harness start={100} />));
  checkMounted();
  expect(row("m320")).toBeNull();
  await act(async () => expect(conversation.scrollToMessage("m120", "center")).toBe(true));
  const anchor = [...host.querySelectorAll<HTMLElement>("li")].find(node => node.getBoundingClientRect().bottom > 0)!;
  const offset = anchor.getBoundingClientRect().top;
  for (const [serial, start] of [[1, 70], [2, 40]]) {
    await act(async () => root.render(<Harness start={start} serial={serial} />));
    expect(Math.abs(anchor.getBoundingClientRect().top - offset)).toBeLessThanOrEqual(1);
    expect(anchor.isConnected).toBe(true);
    checkMounted();
  }

  expect(row("m320")).toBeNull();
  await act(async () => expect(conversation.scrollToMessage("m320", "center")).toBe(true));
  expect(row("m320")?.getBoundingClientRect().top).toBeGreaterThan(0);
  expect(row("m320")?.getBoundingClientRect().bottom).toBeLessThan(height);

  // Rows near m120 were measured at the previous width and have unmounted.
  // Their next placement must use new geometry even before a ResizeObserver delivery.
  expect(row("m120")).toBeNull();
  addedHeight = 40;
  await act(async () => expect(conversation.scrollToMessage("m120", "center")).toBe(true));
  const target = row("m120")!;
  const next = row("m121")!;
  expect(Math.abs(next.getBoundingClientRect().top - target.getBoundingClientRect().bottom)).toBeLessThanOrEqual(1);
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
