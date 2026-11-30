// @vitest-environment jsdom
import {afterEach, describe, expect, it} from "vitest";
import {act, useRef, type ReactNode} from "react";
import {createRoot, type Root} from "react-dom/client";
import {Menu} from "./menu";
import {Popover} from "./popover";

// AT-364 MO-2: where focus goes as a menu or popover starts to close (Base UI would do it when the exit motion ends).
let root: Root | undefined, host: HTMLElement | undefined;
afterEach(() => { act(() => root?.unmount()); host?.remove(); root = undefined; host = undefined; });
const render = async (node: ReactNode) => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  Element.prototype.scrollIntoView ??= () => {};
  host ??= document.body.appendChild(document.createElement("div"));
  root ??= createRoot(host);
  await act(async () => root!.render(node));
};
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const press = (target: Element, key: string) => act(async () => { target.dispatchEvent(new KeyboardEvent("keydown", {key, bubbles: true, cancelable: true})); });
const items = [{id: "one", label: "One"}];
const byID = (id: string) => document.getElementById(id) as HTMLElement;
const openMenu = async () => { await act(async () => byID("trigger").click()); await settle(); expect(document.querySelector('[role="menu"]')).not.toBeNull(); };

describe("Menu focus at close", () => {
  const menu = (finalFocus?: () => HTMLElement | null) => <><button id="custom">custom</button><Menu trigger={<button id="trigger">open</button>} items={items} onSelect={() => undefined} finalFocus={finalFocus} /></>;
  it("with finalFocus, Escape returns focus there", async () => {
    await render(menu(() => byID("custom")));
    await openMenu();
    await press(document.querySelector('[role="menu"]')!, "Escape"); await settle();
    expect(document.activeElement?.id).toBe("custom");
  });
  it("with finalFocus, choosing an item does not take focus to it", async () => {
    await render(menu(() => byID("custom")));
    await openMenu();
    await act(async () => (document.querySelector('[role="menuitem"]') as HTMLElement).click()); await settle();
    expect(document.activeElement?.id).not.toBe("custom");
  });
  it("without finalFocus, Escape returns focus to the trigger", async () => {
    await render(menu());
    await openMenu();
    await press(document.querySelector('[role="menu"]')!, "Escape"); await settle();
    expect(document.activeElement?.id).toBe("trigger");
  });
});

describe("Popover focus at close", () => {
  const popover = (finalFocus: "none" | "false" | "ref") => {
    function Part() {
      const target = useRef<HTMLButtonElement>(null);
      return <><button id="target" ref={target}>target</button><Popover label="Thing" trigger={<button id="trigger">open</button>} finalFocus={finalFocus === "false" ? false : finalFocus === "ref" ? target : undefined}><button id="inside">inside</button></Popover></>;
    }
    return <Part />;
  };
  const openPopover = async () => { await act(async () => byID("trigger").click()); await settle(); byID("inside").focus(); };
  const close = async () => { await press(byID("inside"), "Escape"); await settle(); };
  it("finalFocus={false} leaves focus alone", async () => {
    await render(popover("false")); await openPopover(); await close();
    expect(document.activeElement?.id).not.toBe("trigger");
    expect(document.activeElement?.id).not.toBe("target");
  });
  it("a finalFocus ref takes focus, ahead of the trigger", async () => {
    await render(popover("ref")); await openPopover(); await close();
    expect(document.activeElement?.id).toBe("target");
  });
  it("without finalFocus, focus returns to the trigger", async () => {
    await render(popover("none")); await openPopover(); await close();
    expect(document.activeElement?.id).toBe("trigger");
  });
  it("a popover its owner stops rendering while open returns focus to its finalFocus ref", async () => {
    function Owner({show}: {show: boolean}) {
      const target = useRef<HTMLButtonElement>(null);
      return <><button id="target" ref={target}>target</button>{show && <Popover open label="Thing" anchor={document.body} finalFocus={target}><button id="inside">inside</button></Popover>}</>;
    }
    // A browser moves focus to the body when the focused node is removed; jsdom leaves it on the removed node.
    const own = Object.getOwnPropertyDescriptor(Document.prototype, "activeElement")!;
    Object.defineProperty(document, "activeElement", {configurable: true, get() { const element = own.get!.call(document) as Element | null; return element?.isConnected ? element : document.body; }});
    try {
    await render(<Owner show />); await settle();
    byID("inside").focus();
    expect(document.activeElement?.id).toBe("inside");
    // At once, in the same turn as the commit: not after the next frame, which is a second chance for a focus that went to the body.
    await render(<Owner show={false} />);
    expect(document.activeElement?.id).toBe("target");
    } finally { delete (document as {activeElement?: unknown}).activeElement; }
  });
});
