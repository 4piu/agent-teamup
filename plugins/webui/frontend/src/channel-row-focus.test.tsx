// @vitest-environment jsdom
import {readFileSync} from "node:fs";
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {ChannelRow} from "./channel-row";
import {FocusKeeper} from "./focus-keeper";
import type {Reorder} from "./sidebar-order-ui";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;

it.each([
  ["keyboard", "remove-before-queued-focus", "channel-actions"],
  ["row-context-menu", "remove", "channel-button"],
  ["pointer-on-actions", "remove", "channel-button"],
  ["keyboard", "escape", "channel-button"],
  ["pointer-on-actions", "escape", "channel-button"],
  ["row-context-menu", "escape", "channel-button"],
])("%s open and %s return focus to %s", async (how, close, expectedClass) => {
  vi.stubGlobal("ResizeObserver", class {observe() {} unobserve() {} disconnect() {}});
  const scrollIntoView = Element.prototype.scrollIntoView;
  Element.prototype.scrollIntoView = vi.fn();
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  const frames: (() => void)[] = [];
  const keeper = new FocusKeeper(document, {frame: (run) => frames.push(run), rendered: () => true});
  const sheet = document.createElement("style");
  if (close === "remove-before-queued-focus") {
    sheet.textContent = readFileSync("frontend/src/styles.css", "utf8");
    document.head.append(sheet);
  }
  const settle = async () => {
    await act(async () => { await new Promise((done) => setTimeout(done, 35)); });
    await act(async () => { for (const frame of frames.splice(0)) frame(); });
  };
  const key = (element: Element, value: string) => element.dispatchEvent(new KeyboardEvent("keydown", {key: value, bubbles: true, cancelable: true}));
  const reorder = {rowProps: () => ({}), menuOrder: () => ({up: vi.fn(), down: vi.fn()})} as unknown as Reorder;
  keeper.start();
  try {
    await act(async () => root.render(<><main><button>Main control</button></main>
      <aside data-focus-region><ul><ChannelRow id="channel" name="# ops" current administrator unread={false} marking={false}
        reorder={reorder} onEdit={vi.fn()} onMarkRead={vi.fn()}><button className="channel-button">ops</button></ChannelRow>
        <li><button data-next-channel>Next channel</button></li></ul></aside></>));
    const actions = host.querySelector<HTMLButtonElement>(".channel-actions")!;
    await act(async () => {
      if (how === "row-context-menu") {
        host.querySelector("li")!.dispatchEvent(new MouseEvent("contextmenu", {bubbles: true, cancelable: true, clientX: 40, clientY: 50}));
      } else if (how === "keyboard") {
        actions.focus();
        key(actions, "ArrowDown");
      } else {
        const press = new MouseEvent("pointerdown", {bubbles: true, cancelable: true, detail: 1});
        Object.defineProperty(press, "pointerType", {value: "mouse"});
        actions.dispatchEvent(press);
        actions.dispatchEvent(new MouseEvent("mousedown", {bubbles: true, cancelable: true, detail: 1, button: 0}));
        actions.dispatchEvent(new MouseEvent("mouseup", {bubbles: true, cancelable: true, detail: 1, button: 0}));
        actions.dispatchEvent(new MouseEvent("click", {bubbles: true, cancelable: true, detail: 1, button: 0}));
      }
    });
    await settle();
    const popup = document.querySelector<HTMLElement>('[role="menu"]')!;
    expect(popup).not.toBeNull();
    const item = popup.querySelector<HTMLElement>('[role="menuitem"]')!;
    await act(async () => item.focus());
    expect(document.activeElement).toBe(item);

    if (close === "escape") {
      await act(async () => key(item, "Escape"));
      await settle();
      expect(document.activeElement).toBe(host.querySelector("." + expectedClass));
    } else {
      const parent = popup.parentElement!;
      const next = popup.nextSibling;
      const guard = parent.querySelector<HTMLElement>("[data-base-ui-focus-guard]");
      // Remove only the portal to model its owner closing without an Escape.
      popup.remove();
      try {
        await settle();
        if (close === "remove-before-queued-focus") {
          expect(document.activeElement).toBe(actions);
          expect(guard?.isConnected).toBe(true);
          // jsdom lets scripts focus display:none descendants. Model the browser's
          // layout gate before the queued initial focus reaches the surviving guard.
          if (getComputedStyle(parent).display !== "none") host.querySelector<HTMLButtonElement>("[data-next-channel]")!.focus();
        }
        expect(document.activeElement).toBe(host.querySelector("." + expectedClass));
      } finally {
        parent.insertBefore(popup, next);
      }
    }
  } finally {
    keeper.stop();
    await act(async () => root.unmount());
    host.remove();
    sheet.remove();
    Element.prototype.scrollIntoView = scrollIntoView;
    vi.unstubAllGlobals();
  }
});
