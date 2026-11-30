// @vitest-environment jsdom
import {afterEach, describe, expect, it} from "vitest";
import {act, useRef} from "react";
import {createRoot, type Root} from "react-dom/client";
import {useReturnFocusAtClose} from "./focus-at-close";

let root: Root | undefined, host: HTMLElement | undefined;
afterEach(() => { act(() => root?.unmount()); host?.remove(); root = undefined; host = undefined; });

function mount(open: boolean, onChange?: () => void) {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  function Part({open}: {open: boolean}) {
    const popup = useRef<HTMLDivElement>(null), target = useRef<HTMLButtonElement>(null);
    useReturnFocusAtClose(open, popup, () => target.current);
    onChange?.();
    return <><button ref={target} id="target">t</button><div ref={popup} id="popup"><button id="inside">i</button></div><button id="elsewhere">e</button></>;
  }
  host ??= document.body.appendChild(document.createElement("div"));
  root ??= createRoot(host);
  return (value: boolean) => act(() => root!.render(<Part open={value} />));
}
const flush = () => act(async () => { await Promise.resolve(); });
/** Runs after every animation-frame callback already requested: the hook's own "next frame" has happened by then, however loaded the machine is (a fixed timeout can end before jsdom's frame timer fires). */
const nextFrame = () => act(async () => { await new Promise<void>((resolve) => requestAnimationFrame(() => resolve())); });

describe("AT-364 MO-2: focus returns as a popup starts to close", () => {
  it("moves focus from inside the popup to the target at once, not after the exit motion", async () => {
    const render = mount(true); render(true);
    document.getElementById("inside")!.focus();
    render(false); await flush();
    expect(document.activeElement?.id).toBe("target");
  });
  it("leaves focus alone when it is already elsewhere", async () => {
    const render = mount(true); render(true);
    document.getElementById("elsewhere")!.focus();
    render(false); await flush();
    expect(document.activeElement?.id).toBe("elsewhere");
  });
  it("puts focus back once more a frame later when an outside press leaves it on the body (F-3)", async () => {
    const render = mount(true); render(true);
    document.getElementById("inside")!.focus();
    // Only microtasks pass between the close and the press's mousedown, as in a browser (an act() flush can yield to a frame that the loaded machine has already due, which would spend the hook's frame before the blur).
    render(false); await Promise.resolve(); await Promise.resolve();
    expect(document.activeElement?.id).toBe("target");
    // The press's own mousedown now takes focus to the body, after the popup's pointerdown handler closed it.
    (document.activeElement as HTMLElement).blur();
    expect(document.activeElement).toBe(document.body);
    await nextFrame();
    expect(document.activeElement?.id).toBe("target");
  });
  it("AT-376: Escape returns a focus that is on the body (a popup opened by touch never took it)", async () => {
    const render = mount(true); render(true);
    (document.activeElement as HTMLElement | null)?.blur();
    expect(document.activeElement).toBe(document.body);
    document.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true}));
    render(false); await flush();
    expect(document.activeElement?.id).toBe("target");
  });
  it("AT-376: a close that is not Escape leaves a body focus alone", async () => {
    const render = mount(true); render(true);
    (document.activeElement as HTMLElement | null)?.blur();
    render(false); await flush();
    await nextFrame();
    expect(document.activeElement).toBe(document.body);
  });
  it("AT-376: an Escape in an earlier opening does not count for the next one", async () => {
    const render = mount(true); render(true);
    document.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true}));
    render(false); await flush();
    // The first close's own next-frame check is done before the popup opens again, as it is in a browser.
    await nextFrame();
    render(true);
    (document.activeElement as HTMLElement | null)?.blur();
    render(false); await flush();
    expect(document.activeElement).toBe(document.body);
  });
});
