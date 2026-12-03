// @vitest-environment jsdom
import {act} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it} from "vitest";
import {languageNotices} from "./language-notice";
import {applyLanguage, resetLanguageForTest, useFailedLanguage} from "./language-runtime";
import {NoticeStack} from "./ui/notice-stack";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
afterEach(() => resetLanguageForTest());
const failing = () => Promise.resolve(new Response("{}", {status: 503}));

// The room page's notice stack, as the app builds it from the failure.
function Page() { return <NoticeStack notices={languageNotices(useFailedLanguage(), "Dismiss")}/>; }

describe("the catalog-failure notice on the room page (AT-460 L-3)", () => {
  it("shows once, in English, as a dismissible notice, and is gone after it is dismissed", async () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => { root.render(<Page/>); });
    expect(host.textContent).toBe("");
    await act(async () => { await applyLanguage("fr", [], failing); });
    expect(host.textContent).toContain("Couldn't load Français. Showing English.");
    expect(host.querySelectorAll('[data-tone="warning"]')).toHaveLength(1);
    const dismiss = host.querySelector<HTMLButtonElement>('button[aria-label="Dismiss"]')!;
    expect(dismiss).not.toBeNull();
    await act(async () => { dismiss.click(); });
    expect(host.textContent).toBe("");
    await act(async () => { root.render(<Page/>); });
    expect(host.textContent).toBe("");
    await act(async () => { await applyLanguage("ru", [], failing); });
    expect(host.textContent).toContain("Couldn't load Русский. Showing English.");
    await act(async () => root.unmount());
  });
  it("is the notice of a failure that happened before the room page mounted", async () => {
    await applyLanguage("zh", [], failing);
    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => { root.render(<Page/>); });
    expect(host.textContent).toContain("Couldn't load 中文. Showing English.");
    await act(async () => root.unmount());
  });
});
