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
    return {set: (value: boolean) => act(async () => set(value)), popup: () => document.querySelector<HTMLElement>("[aria-label='Card']")!};
  }
  it("takes no Tab stop from the moment it starts to close", async () => {
    const {set, popup} = await mount();
    expect(popup().hasAttribute("inert")).toBe(false);
    await set(false);
    expect(popup()).not.toBeNull();
    expect(popup().hasAttribute("inert")).toBe(true);
    expect(popup().closest("[inert]")).toBe(popup());
  });
  it("is live again when it is reopened during the close, on the same element", async () => {
    const {set, popup} = await mount();
    const element = popup();
    await set(false);
    expect(element.hasAttribute("inert")).toBe(true);
    await set(true);
    expect(popup()).toBe(element);
    expect(element.hasAttribute("inert")).toBe(false);
  });
});
