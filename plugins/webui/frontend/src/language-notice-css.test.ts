import {readFileSync} from "node:fs";
import {describe, expect, it} from "vitest";

// AT-460 L-3: the language notice must paint above the full-screen waiting and connection overlay. A DOM assertion cannot see occlusion
// (jsdom has no layout), so the stacking is pinned here and checked for real by the browser case.
const css = readFileSync(new URL("./styles.css", import.meta.url), "utf8");
const lift = (selector: string) => Number(new RegExp(`${selector.replace(".", "\\.")}\\s*\\{[^}]*z-index:\\s*calc\\(var\\(--z-tooltip\\)\\s*\\+\\s*(\\d+)\\)`).exec(css)?.[1]);

describe("the language notice's stacking", () => {
  it("is above the overlay that covers the page while it waits or reconnects", () => {
    expect(lift(".auth-overlay")).toBeGreaterThan(0);
    expect(lift(".language-notice")).toBeGreaterThan(lift(".auth-overlay"));
  });
});
