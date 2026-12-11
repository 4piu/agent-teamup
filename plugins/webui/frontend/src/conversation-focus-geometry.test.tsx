// @vitest-environment jsdom
// The focus rule with real article geometry: a following reader stays following through a pin whose scroll event is still pending
// and a focus that scrolled nothing, a focus that scrolled records its anchor so a later remeasure holds the focused article.
import {act, useRef} from "react";
import {createRoot} from "react-dom/client";
import {expect, test, vi} from "vitest";
import {useConversationScroll, type ConversationScroll} from "./conversation-scroll";
import type {Message} from "./types";

const messages = [{id: "first", accepted_sequence: 1, sender_member_id: "other"}, {id: "last", accepted_sequence: 2, sender_member_id: "other"}] as Message[];

test.each(["native Tab", "focus without scrolling", "focus without scrolling between resizes", "focus row before remeasure", "WebKit Tab then composer layout", "focus redirected before the reveal, then layout", "folded-row reveal with a pending control near the latest"] as const)("%s followed by a list resize before scroll", async mode => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  vi.stubGlobal("requestAnimationFrame", vi.fn());
  let deliverResize!: ResizeObserverCallback;
  vi.stubGlobal("ResizeObserver", class {
    constructor(callback: ResizeObserverCallback) { deliverResize = callback; }
    observe() {}
    disconnect() {}
  });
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
    scroll = useConversationScroll(messages, undefined, "channel", "Channel", "self", {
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
    writes.length = 0;
    const resize = () => deliverResize([{target: element.querySelector("ol")!} as unknown as ResizeObserverEntry], {} as ResizeObserver);
    const focusWithoutScroll = () => element.querySelector<HTMLElement>('[data-message-id="last"] button')!.focus({preventScroll: true});
    let expected = 1200;
    if (mode === "focus without scrolling between resizes") {
      await act(async () => {
        scrollHeight = 1300;
        lastTop = 1200;
        resize();
      });
      expect(scrollTop).toBe(1200);
      // The first pin's scroll event has not arrived. A second layout change
      // grows below the visible message before an in-view focus give-back.
      scrollHeight = 1600;
      await act(async () => focusWithoutScroll());
      await act(async () => resize());
      expected = 1500;
    } else if (mode === "focus row before remeasure") {
      await act(async () => {
        element.querySelector<HTMLElement>('[data-message-id="first"] button')!.focus();
        scrollTop = 200;
      });
      await act(async () => {
        firstTop = 280;
        lastTop += 80;
        scrollHeight += 80;
        resize();
      });
      expected = 280;
    } else if (mode === "WebKit Tab then composer layout") {
      // The reveal is applied (scrollTop 0) and a composer layout change runs before its scroll event: it must not keep the pre-Tab article.
      await act(async () => element.querySelector("button")!.focus());
      scrollTop = 0;
      await act(async () => { scroll.preserveLayout(() => { scrollHeight = 1200; }); });
      await act(async () => resize());
      expected = 0;
    } else if (mode === "folded-row reveal with a pending control near the latest") {
      // A pending control comes into view 40 px above the latest; the folded-row reveal then stops following, and a later resize must not pin.
      await act(async () => element.querySelector("button")!.focus());
      scrollTop = 960; pagerTop = 960;
      await act(async () => { element.dispatchEvent(new CustomEvent("teamup-focus-reveal")); });
      await act(async () => resize());
      await act(async () => { scrollHeight = 1300; resize(); });
      expected = 960;
    } else if (mode === "focus redirected before the reveal, then layout") {
      // Tab to Load older (out of view), then focus moves to an in-view action before the reveal; the old control later enters view by layout
      // alone: that is not the old reveal, so the following reader follows.
      await act(async () => element.querySelector("button")!.focus());
      await act(async () => focusWithoutScroll());
      await act(async () => { pagerTop = 1050; scrollHeight = 1300; lastTop = 1200; resize(); });
      expected = 1200;
    } else {
      await act(async () => {
        if (mode === "native Tab") {
          scrollTop = 0; // Native focus scroll happened; its scroll event has not arrived.
          element.querySelector("button")!.focus();
        } else {
          focusWithoutScroll();
        }
        scrollHeight = 1300;
        resize();
      });
      expected = mode === "native Tab" ? 0 : 1200;
    }
    await act(async () => element.dispatchEvent(new Event("scroll")));
    expect(scrollTop).toBe(expected);
  } finally {
    await act(async () => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  }
});

test.each(["near tail", "short window", "Chromium Tab", "WebKit Tab", "Tab pending before unread", "unseen native scroll"] as const)("unread placement in a %s", async mode => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  vi.stubGlobal("requestAnimationFrame", vi.fn());
  let resize!: ResizeObserverCallback;
  vi.stubGlobal("ResizeObserver", class {
    constructor(callback: ResizeObserverCallback) { resize = callback; }
    observe() {}
    disconnect() {}
  });
  let scroll!: ConversationScroll;
  let pane!: HTMLElement;
  let target!: HTMLElement;
  let height = 300;
  let contentEnd = mode === "near tail" ? 516 : mode === "short window" ? 270 : 850;
  let offset = 0;
  const style = window.getComputedStyle;
  vi.stubGlobal("getComputedStyle", (node: HTMLElement) => node === pane
    ? {paddingBottom: "0px", scrollPaddingTop: "8px"} : style(node));

  function attach(node: HTMLElement) {
    if (pane === node) return;
    pane = node;
    target = node.querySelector("article")!;
    Object.defineProperties(node, {
      clientHeight: {get: () => height},
      scrollHeight: {get: () => Math.max(height, contentEnd)},
      scrollTop: {
        get: () => offset = Math.min(offset, pane.scrollHeight - height),
        set: (top: number) => { offset = Math.max(0, Math.min(top, pane.scrollHeight - height)); },
      },
    });
    node.getBoundingClientRect = () => new DOMRect(0, 0, 800, height);
    node.firstElementChild!.getBoundingClientRect = () => new DOMRect(0, -node.scrollTop, 800, contentEnd);
    target.getBoundingClientRect = () => new DOMRect(0, 200 - node.scrollTop, 800, 40);
    const later = node.querySelector("li + li article")!;
    later.getBoundingClientRect = () => new DOMRect(0, 500 - node.scrollTop, 800, 40);
    later.querySelector("button")!.getBoundingClientRect = () => later.getBoundingClientRect();
    target.scrollIntoView = () => { node.scrollTop = 192; };
  }
  function Conversation({arrived = false}: {arrived?: boolean}) {
    scroll = useConversationScroll(arrived ? messages : messages.slice(0, 1), arrived ? {reason: "live", serial: 1} : undefined,
      "channel", "Channel", "self");
    return <section ref={node => { scroll.scrollerRef.current = node; if (node) attach(node); }} onScroll={scroll.onScroll}>
      <ol><li data-message-id="first"><article>Unread</article></li><li data-message-id="last"><article><button>Later</button></article></li></ol>
    </section>;
  }

  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  try {
    await act(async () => root.render(<Conversation/>));
    const laterButton = pane.querySelector("button")!;
    if (mode === "Tab pending before unread") await act(async () => laterButton.focus());
    await act(async () => { scroll.revealUnread(target); });
    // The target goes as high as the conversation allows; the page never adds space below the newest message to raise it.
    expect(pane.scrollTop).toBe(mode === "short window" ? 0 : 192);
    if (mode === "unseen native scroll") {
      // A scroll the page has not been told about (its event is held) moves the reader 12 px; a later update of the messages must keep that position.
      pane.scrollTop = 204;
      await act(async () => root.render(<Conversation arrived/>));
      expect(pane.scrollTop).toBe(204);
      await act(async () => pane.dispatchEvent(new Event("scroll")));
      expect(pane.scrollTop).toBe(204);
    } else if (mode === "near tail") {
      contentEnd += 50;
      await act(async () => root.render(<Conversation arrived/>));
      expect(pane.scrollTop).toBe(192);
      height += 100;
      await act(async () => resize([], {} as ResizeObserver));
      // Less now follows the target than fills the view: the pane rests at its end and the target sits as high as that leaves it.
      expect(pane.scrollTop).toBe(pane.scrollHeight - height);
      expect(target.getBoundingClientRect().top).toBe(200 - pane.scrollTop);
    } else if (mode === "short window") {
      // Everything is in view: nothing to scroll, and no blank space was made below the newest message.
      expect(pane.scrollHeight).toBe(height);
      expect(target.getBoundingClientRect().top).toBe(200);
    } else {
      if (mode === "Chromium Tab") pane.scrollTop = 300;
      if (mode !== "Tab pending before unread") await act(async () => laterButton.focus());
      if (mode !== "Chromium Tab") pane.scrollTop = 300;
      height += 10;
      await act(async () => resize([], {} as ResizeObserver));
      expect(pane.scrollTop).toBe(mode === "Tab pending before unread" ? 192 : 300);
      expect(document.activeElement).toBe(laterButton);
    }
  } finally {
    await act(async () => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  }
});
