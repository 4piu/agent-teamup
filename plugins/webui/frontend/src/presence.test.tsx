// @vitest-environment jsdom
import {afterEach, expect, it, vi} from "vitest";
import {act, useEffect, type ReactElement} from "react";
import {createRoot, type Root} from "react-dom/client";
import {Presence, useClosing, useReleaseClosed} from "./presence";
import {Popover} from "./ui/popover";

// AT-364: a part its owner stops rendering stays on the page, the same element, until its close motion has run.
let root: Root | undefined, host: HTMLElement | undefined;
afterEach(() => {
  act(() => root?.unmount()); host?.remove(); root = undefined; host = undefined;
  delete (document.documentElement as unknown as {getAnimations?: unknown}).getAnimations;
  delete document.documentElement.dataset.motion;
  vi.useRealTimers();
});
const events: string[] = [];
function Part() {
  const closing = useClosing();
  useEffect(() => { events.push("mount"); return () => { events.push("unmount"); }; }, []);
  return <p id="part" data-closing={closing || undefined}>part</p>;
}
const mount = async (node: (wanted: boolean) => ReactElement) => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  events.length = 0;
  (document.documentElement as unknown as {getAnimations: () => unknown[]}).getAnimations = () => [];
  host = document.body.appendChild(document.createElement("div")); root = createRoot(host);
  await act(async () => root!.render(node(true)));
  return async (wanted: boolean) => { await act(async () => root!.render(node(wanted))); };
};

it("keeps the same element, closing, until the hold has passed, then removes it with no timer left", async () => {
  vi.useFakeTimers();
  const render = await mount((wanted) => <Presence>{wanted && <Part />}</Presence>);
  const element = document.getElementById("part")!;
  expect(element.hasAttribute("data-closing")).toBe(false);
  await render(false);
  expect(document.getElementById("part")).toBe(element);
  expect(element.hasAttribute("data-closing")).toBe(true);
  await act(async () => { vi.runAllTimers(); });
  expect(document.getElementById("part")).toBeNull();
  expect(vi.getTimerCount()).toBe(0);
  expect(events).toEqual(["mount", "unmount"]);
});

it("a part wanted again during its close, with reuse, is the same instance, not remounted, and no stale timer removes it", async () => {
  vi.useFakeTimers();
  const render = await mount((wanted) => <Presence reuse>{wanted && <Part />}</Presence>);
  const element = document.getElementById("part")!;
  await render(false);
  await render(true);
  expect(document.getElementById("part")).toBe(element);
  expect(element.hasAttribute("data-closing")).toBe(false);
  await act(async () => { vi.runAllTimers(); });
  expect(document.getElementById("part")).toBe(element);
  expect(events).toEqual(["mount"]);
});

it("the owner unmounting during a close leaves no timer", async () => {
  vi.useFakeTimers();
  const render = await mount((wanted) => <Presence>{wanted && <Part />}</Presence>);
  await render(false);
  expect(vi.getTimerCount()).toBeGreaterThan(0);
  act(() => root!.unmount()); root = undefined;
  expect(vi.getTimerCount()).toBe(0);
});

it("a plain element takes the closing props", async () => {
  const render = await mount((wanted) => <Presence closing={{"data-closing": "", inert: true}}>{wanted && <div id="list">x</div>}</Presence>);
  await render(false);
  const list = document.getElementById("list")!;
  expect(list.hasAttribute("data-closing")).toBe(true);
  expect(list.hasAttribute("inert")).toBe(true);
});

it("with motion off a part is removed at once", async () => {
  const render = await mount((wanted) => <Presence>{wanted && <Part />}</Presence>);
  document.documentElement.dataset.motion = "off";
  await render(false);
  expect(document.getElementById("part")).toBeNull();
});

it("releases a closing part when motion turns off without a render from its owner", async () => {
  vi.useFakeTimers();
  const render = await mount(wanted => <Presence>{wanted && <Part />}</Presence>);
  await render(false);
  expect(document.getElementById("part")?.hasAttribute("data-closing")).toBe(true);
  await act(async () => { document.documentElement.dataset.motion = "off"; });
  expect(document.getElementById("part")).toBeNull();
  await act(async () => { delete document.documentElement.dataset.motion; });
  expect(document.getElementById("part")).toBeNull();
});

it("without reuse a part wanted again during its close is a new one, so its state starts afresh", async () => {
  vi.useFakeTimers();
  const render = await mount((wanted) => <Presence>{wanted && <Part />}</Presence>);
  const first = document.getElementById("part")!;
  await render(false);
  await render(true);
  expect(document.querySelectorAll("#part")).toHaveLength(1);
  expect(document.getElementById("part")).not.toBe(first);
  expect(events).toEqual(["mount", "unmount", "mount"]);
});

it("is taken away as soon as the part says its close ended, not at the fallback", async () => {
  vi.useFakeTimers();
  let release: () => void = () => undefined;
  function Releasing() { release = useReleaseClosed(); return <p id="part">part</p>; }
  const render = await mount((wanted) => <Presence>{wanted && <Releasing />}</Presence>);
  await render(false);
  expect(document.getElementById("part")).not.toBeNull();
  await act(async () => { release(); });
  expect(document.getElementById("part")).toBeNull();
});

it("a plain element wanted again during its close, with reuse, is the same node and no longer closing", async () => {
  const render = await mount((wanted) => <Presence reuse closing={{"data-closing": "", inert: true}}>{wanted && <div id="list">x</div>}</Presence>);
  const list = document.getElementById("list")!;
  await render(false);
  expect(list.hasAttribute("data-closing")).toBe(true);
  await render(true);
  expect(document.getElementById("list")).toBe(list);
  expect(list.hasAttribute("data-closing")).toBe(false);
  expect(list.hasAttribute("inert")).toBe(false);
});

it("a release while the part is wanted again does not take it away", async () => {
  vi.useFakeTimers();
  let release: () => void = () => undefined;
  function Releasing() { release = useReleaseClosed(); return <p id="part">part</p>; }
  const render = await mount((wanted) => <Presence reuse>{wanted && <Releasing />}</Presence>);
  await render(false);
  await render(true);
  await act(async () => { release(); });
  expect(document.getElementById("part")).not.toBeNull();
});

it("a kit popover under Presence is taken away when its own close ends, before the fallback timer", async () => {
  vi.useFakeTimers();
  const anchor = document.body.appendChild(document.createElement("button"));
  const render = await mount((wanted) => <Presence reuse>{wanted && <Popover anchor={anchor} open label="p"><p id="pop">content</p></Popover>}</Presence>);
  expect(document.getElementById("pop")).not.toBeNull();
  await render(false);
  // Well inside the hold (the longest duration plus a margin, 260 ms at the default tokens): only the popover's own completion can have removed it.
  await act(async () => { vi.advanceTimersByTime(60); });
  await act(async () => { await Promise.resolve(); });
  expect(document.getElementById("pop")).toBeNull();
});

it("releases an already closing part on the next owner commit after motion turns off", async () => {
  vi.useFakeTimers();
  const render = await mount(wanted => <Presence>{wanted && <Part />}</Presence>);
  await render(false);
  expect(document.getElementById("part")?.hasAttribute("data-closing")).toBe(true);
  document.documentElement.dataset.motion = "off";
  await render(false);
  expect(document.getElementById("part")).toBeNull();
  expect(vi.getTimerCount()).toBe(0);
});

it.each([true, false])("releases the motion observer once closed with motion off (off before close: %s)", async offBeforeClose => {
  vi.useFakeTimers();
  const observe = vi.spyOn(MutationObserver.prototype, "observe");
  const disconnect = vi.spyOn(MutationObserver.prototype, "disconnect");
  try {
    const render = await mount(wanted => <Presence>{wanted && <Part />}</Presence>);
    if (offBeforeClose) document.documentElement.dataset.motion = "off";
    await render(false);
    if (!offBeforeClose) {
      expect(document.getElementById("part")).not.toBeNull();
      await act(async () => { document.documentElement.dataset.motion = "off"; });
    }
    expect(document.getElementById("part")).toBeNull();
    expect(vi.getTimerCount()).toBe(0);
    const motionObservers = observe.mock.calls.flatMap(([target, options], index) =>
      target === document.documentElement && options?.attributeFilter?.includes("data-motion")
        ? [observe.mock.contexts[index]]
        : [],
    );
    if (!offBeforeClose) expect(motionObservers.length).toBeGreaterThan(0);
    expect(motionObservers.filter(observer => !disconnect.mock.contexts.includes(observer))).toHaveLength(0);
  } finally {
    observe.mockRestore();
    disconnect.mockRestore();
  }
});
