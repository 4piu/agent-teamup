// @vitest-environment jsdom
import {act, useState} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it} from "vitest";
import {Popover} from "./popover";

afterEach(() => { document.body.replaceChildren(); });

describe("CP-7 a closing popover is inert", () => {
  async function mount() {
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    let set: (value: boolean) => void = () => undefined;
    function Harness() {
      const [open, setOpen] = useState(true); set = setOpen;
      return <><button id="anchor">anchor</button><Popover label="Card" open={open} anchor={document.body}><button id="inside">inside</button></Popover></>;
    }
    const host = document.createElement("div"); document.body.append(host);
    await act(async () => createRoot(host).render(<Harness />));
    return {set: (value: boolean) => act(async () => set(value)), popup: () => document.querySelector<HTMLElement>("[aria-label='Card']")!, positioner: () => document.querySelector<HTMLElement>("[aria-label='Card']")!.closest<HTMLElement>(".ui-positioner")!};
  }
  it("takes no Tab stop from the moment it starts to close", async () => {
    const {set, popup, positioner} = await mount();
    expect(positioner().hasAttribute("inert")).toBe(false);
    await set(false);
    expect(popup()).not.toBeNull();
    // The whole positioner is inert, so the popup and Base UI's tabbable focus guards beside it are out of the Tab order (AT-396).
    expect(positioner().hasAttribute("inert")).toBe(true);
    expect(popup().closest("[inert]")).toBe(positioner());
    for (const guard of positioner().querySelectorAll("[data-base-ui-focus-guard]")) expect(guard.closest("[inert]")).toBe(positioner());
  });
  it("is live again when it is reopened during the close, on the same element", async () => {
    const {set, popup, positioner} = await mount();
    const element = popup(), frame = positioner();
    await set(false);
    expect(frame.hasAttribute("inert")).toBe(true);
    await set(true);
    expect(popup()).toBe(element);
    expect(frame.hasAttribute("inert")).toBe(false);
  });
});
