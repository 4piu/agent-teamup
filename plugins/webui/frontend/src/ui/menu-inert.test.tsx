// @vitest-environment jsdom
import {act, useState} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it} from "vitest";
import {Menu} from "./menu";

afterEach(() => { document.body.replaceChildren(); });

describe("CP-7 a closing menu is inert", () => {
  async function mount() {
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    let set: (value: boolean) => void = () => undefined;
    function Harness() {
      const [open, setOpen] = useState(true); set = setOpen;
      return <Menu open={open} trigger={<button id="trigger">menu</button>} items={[{id: "one", label: "One"}]} onSelect={() => undefined} />;
    }
    const host = document.createElement("div"); document.body.append(host);
    await act(async () => createRoot(host).render(<Harness />));
    return {set: (value: boolean) => act(async () => set(value)), positioner: () => document.querySelector<HTMLElement>(".ui-positioner")!};
  }
  it("takes no Tab stop from the start of its close, and is live again when it reopens, on the same element", async () => {
    const {set, positioner} = await mount();
    const frame = positioner();
    expect(frame.hasAttribute("inert")).toBe(false);
    await set(false);
    expect(positioner()).toBe(frame);
    // The whole positioner is inert, so the popup and Base UI's tabbable focus guards beside it are out of the Tab order (AT-396).
    expect(frame.hasAttribute("inert")).toBe(true);
    for (const guard of frame.querySelectorAll("[data-base-ui-focus-guard]")) expect(guard.closest("[inert]")).toBe(frame);
    await set(true);
    expect(positioner()).toBe(frame);
    expect(frame.hasAttribute("inert")).toBe(false);
  });
});
