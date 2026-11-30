// @vitest-environment jsdom
import {createRoot} from "react-dom/client";
import {act} from "react";
import {describe, expect, it} from "vitest";
import {Menu} from "./menu";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;

describe("Menu disabled items", () => {
  it("exposes a disabled item as aria-disabled and an enabled one as not", async () => {
    const host = document.createElement("div"); document.body.append(host);
    const root = createRoot(host);
    await act(async () => { root.render(<Menu open trigger={<button>More</button>} items={[{id: "a", label: "Keep"}, {id: "b", label: "Delete", disabled: true}]} onSelect={() => undefined} />); });
    const item = (name: string) => [...document.querySelectorAll('[role="menuitem"]')].find((node) => node.textContent?.includes(name));
    expect(item("Delete")?.getAttribute("aria-disabled")).toBe("true");
    expect(item("Keep")?.getAttribute("aria-disabled")).toBe("false");
    await act(async () => root.unmount()); host.remove();
  });
});
