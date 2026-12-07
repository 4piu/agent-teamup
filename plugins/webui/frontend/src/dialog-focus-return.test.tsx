// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it, vi} from "vitest";
import {FocusKeeper} from "./focus-keeper";
import {Dialog} from "./ui/dialog";

// actual dialog cleanup, with independently ordered frame queues.
const keeperFrames: Array<() => void> = [];
const dialogFrames: Array<() => void> = [];
const mutations = async () => { await new Promise((resolve) => setTimeout(resolve, 0)); };
const drain = (frames: Array<() => void>) => { while (frames.length) frames.shift()!(); };
const element = (id: string) => document.getElementById(id)!;
let keeper: FocusKeeper;
let root: Root;
const originalShow = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, "showModal");
const originalClose = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, "close");

beforeEach(() => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  keeperFrames.length = dialogFrames.length = 0;
  document.body.innerHTML = `<main><section id="pane" style="overflow-y:auto"><button id="before">Before</button><button id="named">Named return</button><button id="opener">Actions</button><button id="after">After</button></section><button id="unrelated">Outside the pane</button></main><div id="host"></div>`;
  // jsdom has no top layer. Model native opening and closing focus, leaving
  // the keeper and the Dialog's own cleanup responsible for the return.
  Object.defineProperty(HTMLDialogElement.prototype, "showModal", {configurable: true, value: function (this: HTMLDialogElement) {
    this.open = true;
    this.querySelector<HTMLElement>("button")!.focus();
  }});
  Object.defineProperty(HTMLDialogElement.prototype, "close", {configurable: true, value: function (this: HTMLDialogElement) {
    if (this.contains(document.activeElement)) (document.activeElement as HTMLElement).blur();
    this.open = false;
  }});
  vi.stubGlobal("requestAnimationFrame", (run: () => void) => { dialogFrames.push(run); return dialogFrames.length; });
  keeper = new FocusKeeper(document, {frame: (run) => keeperFrames.push(run), rendered: () => true});
  keeper.start();
  root = createRoot(element("host"));
});

afterEach(async () => {
  await act(async () => root.unmount());
  keeper.stop();
  if (originalShow) Object.defineProperty(HTMLDialogElement.prototype, "showModal", originalShow);
  else Reflect.deleteProperty(HTMLDialogElement.prototype, "showModal");
  if (originalClose) Object.defineProperty(HTMLDialogElement.prototype, "close", originalClose);
  else Reflect.deleteProperty(HTMLDialogElement.prototype, "close");
  vi.unstubAllGlobals();
  document.body.innerHTML = "";
});

describe.each(["keeper first", "dialog first"])("restores focus in %s order", (order) => {
  const flushClose = async () => {
    await mutations();
    if (order === "keeper first") { drain(keeperFrames); drain(dialogFrames); }
    else { drain(dialogFrames); drain(keeperFrames); }
    await mutations();
    drain(keeperFrames);
  };

  const open = async (returnTo?: HTMLElement) => {
    const returnRef: {current: HTMLElement | null} | undefined = returnTo ? {current: returnTo} : undefined;
    element("opener").focus();
    await act(async () => root.render(<Dialog title="Pause" onClose={() => {}} actions="none" returnTo={returnRef}>
      <button id="confirm">Pause</button>
    </Dialog>));
    const confirm = element("confirm") as HTMLButtonElement;
    confirm.focus();
    confirm.disabled = true;
    // Browser fix-up may leave the disabled control active until rendering;
    // the keeper must lend focus to the dialog in either case.
    await mutations(); drain(keeperFrames); await mutations();
    expect(document.activeElement).toBe(document.querySelector("[role='dialog']"));
    return returnRef;
  };

  const close = async () => {
    await act(async () => root.render(null));
    await mutations();
    await flushClose();
  };

  it("returns from the disabled confirmation to the opener", async () => {
    await open(); await close();
    expect(document.activeElement).toBe(element("opener"));
  });

  it("returns to the named control instead of the opener", async () => {
    await open(element("named")); await close();
    expect(document.activeElement).toBe(element("named"));
  });

  it("uses the removed opener's neighbour", async () => {
    await open();
    element("opener").remove();
    await close();
    expect(document.activeElement).toBe(element("after"));
  });

  it("keeps the named target's place when its React ref is cleared on removal", async () => {
    const ref = await open(element("named"));
    element("named").remove(); ref!.current = null;
    await close();
    expect(document.activeElement).toBe(element("opener"));
  });

  it("lends to the disabled opener's region, then returns when enabled", async () => {
    await open();
    (element("opener") as HTMLButtonElement).disabled = true;
    await close();
    expect(document.activeElement).toBe(element("pane"));
    (element("opener") as HTMLButtonElement).disabled = false;
    await mutations(); drain(keeperFrames);
    expect(document.activeElement).toBe(element("opener"));
  });

  it("lends to the inert target's region, then returns when available", async () => {
    await open(element("named"));
    element("named").setAttribute("inert", "");
    await close();
    expect(document.activeElement).toBe(element("pane"));
    element("named").removeAttribute("inert");
    await mutations(); drain(keeperFrames);
    expect(document.activeElement).toBe(element("named"));
  });

  it("uses the target region's place when that whole region is removed", async () => {
    await open();
    element("pane").remove();
    await close();
    expect(document.activeElement).toBe(element("unrelated"));
  });

  it("hands focus on when a control is removed without a dialog", async () => {
    element("opener").focus(); element("opener").remove();
    await flushClose();
    expect(document.activeElement).toBe(element("after"));
  });
});
