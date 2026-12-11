// @vitest-environment jsdom
// Opening a channel at its first new message: the new message goes as high as the conversation allows, and the page never
// adds blank space below the newest message to raise it.
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, test, vi} from "vitest";
import {useConversationScroll, type ConversationScroll} from "./conversation-scroll";
import type {Message} from "./types";

const messages = [{id: "target", accepted_sequence: 1, sender_member_id: "other"}, {id: "last", accepted_sequence: 2, sender_member_id: "other"}] as Message[];
const viewHeight = 600, padding = 8;

async function open(targetTop: number, contentEnd: number, lateGrowth = 0) {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("CSS", {escape: (value: string) => value});
  vi.stubGlobal("requestAnimationFrame", vi.fn());
  let resized: () => void = () => {};
  vi.stubGlobal("ResizeObserver", class { constructor(callback: () => void) { resized = callback; } observe() {} disconnect() {} });
  const style = window.getComputedStyle;
  let pane!: HTMLElement, scroll!: ConversationScroll;
  vi.stubGlobal("getComputedStyle", (node: HTMLElement) => node === pane ? {paddingBottom: "0px", scrollPaddingTop: `${padding}px`} : style(node));
  let offset = 0;
  // Whatever space a page puts under the newest message through its style variable is part of the range.
  const space = () => parseFloat(pane.style.getPropertyValue("--unread-scroll-space")) || 0;
  const attach = (node: HTMLElement) => {
    if (pane === node) return;
    pane = node;
    const target = node.querySelector("article")!;
    Object.defineProperties(node, {
      clientHeight: {get: () => viewHeight},
      // The browser's own range: never less than the view, never more than the content.
      scrollHeight: {get: () => Math.max(viewHeight, contentEnd + space())},
      scrollTop: {get: () => offset, set: (top: number) => { offset = Math.max(0, Math.min(top, Math.max(viewHeight, contentEnd + space()) - viewHeight)); }},
    });
    node.getBoundingClientRect = () => new DOMRect(0, 0, 800, viewHeight);
    node.firstElementChild!.getBoundingClientRect = () => new DOMRect(0, -offset, 800, contentEnd);
    target.getBoundingClientRect = () => new DOMRect(0, targetTop - offset, 800, 40);
    // The browser puts the element's top at the scroller's padding, clamped to the range.
    target.scrollIntoView = () => { node.scrollTop = targetTop - padding; };
  };
  function Conversation() {
    scroll = useConversationScroll(messages, undefined, "channel", "Channel", "self");
    return <section ref={node => { scroll.scrollerRef.current = node; if (node) attach(node); }} onScroll={scroll.onScroll}>
      <ol><li data-message-id="target"><article>New</article></li><li data-message-id="last"><article>Later</article></li></ol>
    </section>;
  }
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  try {
    await act(async () => root.render(<Conversation/>));
    await act(async () => { scroll.revealUnread(pane.querySelector("article")!); });
    // Rows that finish measuring after the placement make the content taller.
    if (lateGrowth) {
      contentEnd += lateGrowth;
      const target = pane.querySelector("article")!;
      const placed = targetTop;
      target.getBoundingClientRect = () => new DOMRect(0, placed - offset, 800, 40);
      await act(async () => resized());
    }
    return {top: pane.scrollTop, range: pane.scrollHeight, targetTop: pane.querySelector("article")!.getBoundingClientRect().top};
  } finally {
    await act(async () => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  }
}

test("one new message after a long read history: the view rests at its end with no space below the newest message", async () => {
  const contentEnd = 9000;
  const result = await open(contentEnd - 40, contentEnd); // the new message is the last one
  expect(result.range).toBe(contentEnd);
  expect(result.top).toBe(contentEnd - viewHeight);
  expect(result.targetTop).toBe(viewHeight - 40); // its bottom is the scroller's bottom
});

test("rows that grow after the view rested at its end keep it at the end", async () => {
  const contentEnd = 9000, growth = 24;
  const result = await open(contentEnd - 40, contentEnd, growth);
  expect(result.range).toBe(contentEnd + growth);
  expect(result.top).toBe(contentEnd + growth - viewHeight);
});

test("many new messages: the first new message's top sits at the scroll padding", async () => {
  const result = await open(4000, 9000);
  expect(result.top).toBe(4000 - padding);
  expect(result.targetTop).toBe(padding);
});

test("fewer new messages than fill the view: the view rests at its end, the target as high as that leaves it", async () => {
  const contentEnd = 9000;
  const result = await open(contentEnd - 200, contentEnd); // 200 px of new messages
  expect(result.range).toBe(contentEnd);
  expect(result.top).toBe(contentEnd - viewHeight);
  expect(result.targetTop).toBe(viewHeight - 200);
});

import {needsOlderToFill} from "./conversation-scroll";
test("older messages are read when the loaded ones don't fill the view, and only then", () => {
  expect(needsOlderToFill({scrollHeight: 600, clientHeight: 600}, true, false)).toBe(true);
  expect(needsOlderToFill({scrollHeight: 2000, clientHeight: 600}, true, false)).toBe(false);
  expect(needsOlderToFill({scrollHeight: 600, clientHeight: 600}, false, false)).toBe(false);
  expect(needsOlderToFill({scrollHeight: 600, clientHeight: 600}, true, true)).toBe(false);
});
