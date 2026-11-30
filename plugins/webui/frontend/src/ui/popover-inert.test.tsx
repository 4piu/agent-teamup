// @vitest-environment jsdom
import {act, useState} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it} from "vitest";
import {Popover} from "./popover";

afterEach(() => { document.body.replaceChildren(); });

describe("CP-7 a closing popover is inert", () => {
  it("takes no Tab stop from the moment it starts to close, and is live again when it opens", async () => {
    (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
    let set: (value: boolean) => void = () => undefined;
    function Harness() {
      const [open, setOpen] = useState(true); set = setOpen;
      return <><button id="anchor">anchor</button><Popover label="Card" open={open} anchor={document.body}><button id="inside">inside</button></Popover></>;
    }
    const host = document.createElement("div"); document.body.append(host);
    await act(async () => createRoot(host).render(<Harness />));
    const popup = () => document.querySelector<HTMLElement>("[aria-label='Card']")!;
    expect(popup().hasAttribute("inert")).toBe(false);
    await act(async () => set(false));
    expect(popup()).not.toBeNull();
    expect(popup().hasAttribute("inert")).toBe(true);
    expect(popup().closest("[inert]")).toBe(popup());
    await act(async () => set(true));
    expect(popup().hasAttribute("inert")).toBe(false);
  });
});
