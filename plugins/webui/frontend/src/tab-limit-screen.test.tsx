// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it} from "vitest";
import {TabLimitScreen} from "./tab-limit-screen";
import {applyLanguage, resetLanguageForTest} from "./language-runtime";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
afterEach(() => resetLanguageForTest());

describe("the tab-limit waiting screen (AT-460 L-2, L-10)", () => {
  it("shows English at once and turns to the language when its catalog arrives", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => { root.render(<TabLimitScreen/>); });
    expect(host.querySelector("h1")!.textContent).toBe("Too many Teamup tabs");
    await act(async () => {
      await applyLanguage("fr", [], () => Promise.resolve(new Response(JSON.stringify({"tabLimit.heading": "Trop d'onglets Teamup", "tabLimit.message": "4 onglets sont déjà ouverts."}))));
    });
    expect(host.querySelector("h1")!.textContent).toBe("Trop d'onglets Teamup");
    expect(host.querySelector("p")!.textContent).toBe("4 onglets sont déjà ouverts.");
    await act(async () => root.unmount());
  });
  it("says so, in English, when the catalog cannot be loaded, and keeps waiting in English (L-3)", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => { root.render(<TabLimitScreen/>); });
    await act(async () => { await applyLanguage("fr", [], () => Promise.resolve(new Response("{}", {status: 503}))); });
    expect(host.querySelector("[role=status].storage-notice")!.textContent).toBe("Couldn't load Français. Showing English.");
    expect(host.querySelector("h1")!.textContent).toBe("Too many Teamup tabs");
    await act(async () => root.unmount());
  });
});
