// @vitest-environment jsdom
// AT-428. The page's own navigations against a pending focus reveal, with real article geometry (orders from the AT-428 writer review): Jump to
// latest records its placement so an arrival before its scroll event follows; a native reveal that lands after the page navigated the reader is put
// back where the page left them (MB-8, MB-11b(3)) unless the reader scrolled first; older and newer paging keep a reveal held until its event.
import {act, useRef} from "react";
import {createRoot} from "react-dom/client";
import {expect, test, vi} from "vitest";
import {useConversationScroll, type ConversationScroll} from "./conversation-scroll";
import type {Message, MessageChange} from "./types";

const messages = [{id: "first", accepted_sequence: 1, sender_member_id: "other"}, {id: "last", accepted_sequence: 2, sender_member_id: "other"}] as Message[];

test.each(["jump latest then live arrival before scroll", "late native reveal after same-focus unread jump", "reader scroll after the unread jump keeps the native reveal", "older page commits before reveal scroll", "newer page commits before reveal scroll", "latest window commits before reveal scroll", "channel switch drops a pending reveal", "later message jump brings pending control into view", "own arrival wins over older unread placement", "wheel releases navigation correction but retains native reveal"] as const)("%s", async mode => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  vi.stubGlobal("requestAnimationFrame", vi.fn());
  let deliverResize!: ResizeObserverCallback;
  vi.stubGlobal("ResizeObserver", class {
    constructor(callback: ResizeObserverCallback) { deliverResize = callback; }
    observe() {}
    disconnect() {}
  });
  let roomMessages = messages;
  let change: MessageChange | undefined;
  let channelID = "channel";
  let element!: HTMLElement;
  let scroll!: ConversationScroll;
  let scrollHeight = 1100;
  let scrollTop = 0;
  let firstTop = 200, lastTop = 1000, pagerTop = 0;
  const writes: number[] = [];

  function attach(node: HTMLElement) {
    if (node === element) return;
    element = node;
    Object.defineProperties(node, {
      clientWidth: {get: () => 800},
      clientHeight: {get: () => 100},
      scrollHeight: {get: () => scrollHeight},
      scrollTop: {
        get: () => scrollTop,
        set: (value: number) => {
          writes.push(value);
          scrollTop = Math.max(0, Math.min(value, scrollHeight - 100));
        },
      },
    });
    node.getBoundingClientRect = () => new DOMRect(0, 0, 800, 100);
    node.querySelector("button")!.getBoundingClientRect = () => new DOMRect(0, pagerTop - scrollTop, 100, 20);
    for (const row of node.querySelectorAll("li")) {
      const rect = () => new DOMRect(0, (row.dataset.messageId === "first" ? firstTop : lastTop) - scrollTop, 800, 100);
      row.getBoundingClientRect = rect;
      row.querySelector("article")!.getBoundingClientRect = rect;
    }
  }

  function Conversation() {
    const scroller = useRef<HTMLElement | null>(null);
    const list = useRef<HTMLOListElement | null>(null);
    scroll = useConversationScroll(roomMessages, change, channelID, "Channel", "self", {
      scroller, list, offsetForMessage: (id) => id === "first" ? firstTop : lastTop,
    });
    return <section onScroll={scroll.onScroll} ref={node => { scroller.current = node; if (node) attach(node); }}>
      <div className="history-paging"><button>Load older messages</button></div>
      <ol ref={list}><li data-message-id="first"><article><button>Earlier action</button></article></li><li data-message-id="last"><article><button>Message action</button></article></li></ol>
    </section>;
  }

  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  try {
    await act(async () => root.render(<Conversation/>));
    expect(scrollTop).toBe(1000);
    const resize = () => deliverResize([{target: element.querySelector("ol")!} as unknown as ResizeObserverEntry], {} as ResizeObserver);
    let expected: number;
    if (mode === "jump latest then live arrival before scroll") {
      scrollTop = 200;
      await act(async () => element.dispatchEvent(new Event("scroll")));
      expect(scroll.atBottom).toBe(false);
      await act(async () => element.querySelector("button")!.focus());
      await act(async () => scroll.jumpToLatest());
      expect(scrollTop).toBe(1000);
      scrollHeight = 1200;
      change = {reason: "live", serial: 1};
      roomMessages = [...messages, {id: "new", accepted_sequence: 3, sender_member_id: "other"} as Message];
      await act(async () => root.render(<Conversation/>));
      expected = 1100;
    } else if (mode === "later message jump brings pending control into view") {
      // A second page jump to another article brings the focused pager into view itself; the first jump's put-back must not undo it.
      await act(async () => element.querySelector("button")!.focus());
      scrollTop = 200;
      await act(async () => scroll.recordPlacement());
      scrollTop = 10;
      await act(async () => scroll.recordPlacement());
      expected = 10;
    } else if (mode === "own arrival wins over older unread placement") {
      // The reader's own message replaces the unread jump's put-back, so the late reveal returns to the latest, not to the unread article.
      await act(async () => element.querySelector("button")!.focus());
      scrollTop = 200;
      await act(async () => scroll.recordPlacement());
      scrollHeight = 1200;
      change = {reason: "live", serial: 1};
      roomMessages = [...messages, {id: "own", accepted_sequence: 3, sender_member_id: "self"} as Message];
      await act(async () => root.render(<Conversation/>));
      expect(scrollTop).toBe(1100);
      scrollTop = 0;
      await act(async () => element.dispatchEvent(new Event("scroll")));
      await act(async () => resize());
      expected = 1100;
    } else if (mode === "wheel releases navigation correction but retains native reveal") {
      // A wheel that moves nothing cancels only the page's put-back; the browser's reveal still lands as a reveal even with the list growing.
      await act(async () => element.querySelector("button")!.focus());
      await act(async () => scroll.jumpToLatest());
      await act(async () => {
        element.dispatchEvent(new WheelEvent("wheel", {deltaY: 100}));
        window.dispatchEvent(new Event("pointerup"));
      });
      scrollTop = 0;
      scrollHeight = 1300;
      await act(async () => element.dispatchEvent(new Event("scroll")));
      await act(async () => resize());
      expected = 0;
    } else if (mode === "latest window commits before reveal scroll") {
      // The latest window replaces the list while the reveal is still to come; the late reveal is then put back at the latest.
      await act(async () => element.querySelector("button")!.focus());
      change = {reason: "latest", serial: 1};
      await act(async () => root.render(<Conversation/>));
      expect(scrollTop).toBe(1000);
      scrollTop = 0;
      await act(async () => element.dispatchEvent(new Event("scroll")));
      await act(async () => resize());
      expected = 1000;
    } else if (mode === "channel switch drops a pending reveal") {
      // A reveal still to come belongs to the old channel's control: when that control later comes into view by layout, it is not a reveal.
      await act(async () => element.querySelector("button")!.focus());
      channelID = "other";
      roomMessages = [...messages];
      await act(async () => root.render(<Conversation/>));
      expect(scrollTop).toBe(1000);
      pagerTop = 1050; scrollHeight = 1300;
      await act(async () => resize());
      expected = 1200;
    } else if (mode === "older page commits before reveal scroll" || mode === "newer page commits before reveal scroll") {
      firstTop = 30;
      await act(async () => element.querySelector("button")!.focus());
      scrollTop = 0;
      const direction = mode.startsWith("older") ? "older" : "newer";
      const delta = direction === "older" ? 20 : -20;
      firstTop += delta; lastTop += delta; scrollHeight += delta;
      change = {reason: direction, serial: 1};
      await act(async () => root.render(<Conversation/>));
      expected = 0;
    } else {
      await act(async () => element.querySelector("button")!.focus());
      // Automatic unread positions a message without taking focus from the pager.
      scrollTop = 200;
      await act(async () => scroll.recordPlacement());
      expect(scrollTop).toBe(200);
      expect(document.activeElement).toBe(element.querySelector("button"));
      if (mode === "reader scroll after the unread jump keeps the native reveal") element.dispatchEvent(new WheelEvent("wheel", {deltaY: 1}));
      // The browser still has that control focused and completes its native reveal.
      scrollTop = 0;
      await act(async () => element.dispatchEvent(new Event("scroll")));
      await act(async () => resize());
      expected = 200;
    }
    if (mode === "reader scroll after the unread jump keeps the native reveal") expected = 0;
    expect(scrollTop).toBe(expected);
  } finally {
    await act(async () => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  }
});
