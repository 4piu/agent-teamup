// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {expect, it} from "vitest";
import {Popover} from "./ui/popover";

function pointer(target: HTMLElement, type: string) {
  target.dispatchEvent(new PointerEvent(type, {bubbles: true, pointerType: "mouse"}));
}

it.each([
  {scenario: "when the closed select has focus", usedList: false},
  {scenario: "after the native option list has closed", usedList: true},
])("dismisses on the first outside click $scenario", async ({usedList}) => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(<>
      <Popover label="Choose your status" trigger={<button type="button">Your status</button>}>
        <select aria-label="Away after idle"><option>10 min</option><option>30 min</option></select>
      </Popover>
      <div id="outside">Conversation</div>
    </>));
    const trigger = host.querySelector("button")!;
    await act(async () => trigger.click());
    expect(trigger.getAttribute("aria-expanded")).toBe("true");

    const select = document.querySelector("select")!;
    await act(async () => {
      select.focus();
      if (usedList) {
        pointer(select, "pointerdown");
        select.dispatchEvent(new MouseEvent("mousedown", {bubbles: true}));
        // The native option list consumes the release, then returns a change.
        select.selectedIndex = 1;
        select.dispatchEvent(new Event("change", {bubbles: true}));
      }
    });
    expect(document.activeElement).toBe(select);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");

    const outside = host.querySelector<HTMLElement>("#outside")!;
    await act(async () => {
      pointer(outside, "pointerdown");
      pointer(outside, "pointerup");
      outside.dispatchEvent(new MouseEvent("click", {bubbles: true, detail: 1}));
    });
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
  } finally {
    await act(async () => root.unmount());
    host.remove();
  }
});

it("keeps the popover open when a press on its text ends outside", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(<>
      <Popover label="Choose your status" trigger={<button type="button">Your status</button>}>
        <p id="status-text">Select this text</p>
      </Popover>
      <div id="outside">Conversation</div>
    </>));
    const trigger = host.querySelector("button")!;
    await act(async () => trigger.click());
    expect(trigger.getAttribute("aria-expanded")).toBe("true");

    const text = document.querySelector<HTMLElement>("#status-text")!;
    const outside = host.querySelector<HTMLElement>("#outside")!;
    await act(async () => {
      pointer(text, "pointerdown");
      text.dispatchEvent(new MouseEvent("mousedown", {bubbles: true}));
    });
    await act(async () => {
      pointer(outside, "pointerup");
      outside.dispatchEvent(new MouseEvent("click", {bubbles: true, detail: 1}));
    });
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
  } finally {
    await act(async () => root.unmount());
    host.remove();
  }
});
