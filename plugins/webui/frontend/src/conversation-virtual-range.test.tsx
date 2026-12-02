// Replay of the delivery order behind AT-440 (Rex): the scroll-rest timer reads the new offset before the native scroll arrives.
// @vitest-environment jsdom
import {act, useLayoutEffect, useRef} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {useConversationVirtual} from "./conversation-virtual";
import type {Message} from "./types";

const messages = Array.from({length: 100}, (_, index) => ({id: "m" + index} as Message));

it("a range the scroll-rest read moved before the native scroll is committed in the scroll frame, once (AT-440)", () => {
  vi.useFakeTimers({toFake: ["setTimeout", "clearTimeout"]});
  let serial = 0;
  const frames = new Map<number, FrameRequestCallback>();
  vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => {
    frames.set(++serial, callback);
    return serial;
  });
  vi.stubGlobal("cancelAnimationFrame", (id: number) => { frames.delete(id); });
  const frame = () => {
    const callbacks = Array.from(frames.values());
    frames.clear();
    for (const callback of callbacks) callback(0);
  };
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  let scroller!: HTMLElement;
  let virtualizer!: ReturnType<typeof useConversationVirtual>["virtualizer"];
  let commits = 0;
  const scrollTo = vi.fn((options: ScrollToOptions) => { scroller.scrollTop = options.top ?? 0; });
  function Harness() {
    const ref = useRef<HTMLElement | null>(null);
    const conversation = useConversationVirtual(messages, ref, true, false);
    virtualizer = conversation.virtualizer;
    useLayoutEffect(() => { commits++; });
    return <section ref={node => {
      ref.current = node;
      if (!node || node === scroller) return;
      scroller = node;
      Object.defineProperties(node, {
        offsetHeight: {value: 600},
        offsetWidth: {value: 800},
        clientHeight: {value: 600},
        scrollHeight: {value: 12000},
        scrollTo: {value: scrollTo},
      });
    }}>
      <ol ref={conversation.setList}>
        {virtualizer.getVirtualItems().map(({index, key}) => <li key={key} data-index={index}>{key}</li>)}
      </ol>
    </section>;
  }
  const current = () => host.querySelector("li")?.textContent;
  const scroll = () => scroller.dispatchEvent(new Event("scroll"));
  try {
    act(() => root.render(<Harness />));
    act(() => {
      scroller.scrollTop = 11400;
      scroll();
      frame();
    });
    expect(current()).toBe("m90");
    scrollTo.mockClear();
    act(() => {
      // The browser has moved, then the debounce reads it before native delivery.
      scroller.scrollTop = 0;
      vi.advanceTimersByTime(virtualizer.options.isScrollingResetDelay);
      expect(virtualizer.range?.startIndex).toBe(0);
      expect(virtualizer.isScrolling).toBe(false);
      expect(current()).toBe("m90");
      scroll();
      expect(virtualizer.isScrolling).toBe(false);
      expect(current()).toBe("m90");
      frame();
      expect(current()).toBe("m0");
    });
    const beforeUnchanged = commits;
    act(() => {
      scroll();
      scroll();
      frame();
      expect(commits).toBe(beforeUnchanged);
    });
    expect(scrollTo).not.toHaveBeenCalled();
    expect(scroller.scrollTop).toBe(0);
  } finally {
    act(() => root.unmount());
    host.remove();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
});
