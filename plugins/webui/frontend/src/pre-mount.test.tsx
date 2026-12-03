// @vitest-environment jsdom
import {act, type ReactElement} from "react";
import {createRoot} from "react-dom/client";
import {afterEach, describe, expect, it} from "vitest";
import {FatalScreen, PreMountFrame, TabLimitScreen} from "./pre-mount";
import {applyLanguage, resetLanguageForTest} from "./language-runtime";
import {PairingView} from "./pairing-view";
import {words} from "./words";
import {OwnWording} from "./failure";

(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
afterEach(() => resetLanguageForTest());

const french = {"tabLimit.heading": "Trop d'onglets Teamup", "tabLimit.message": "4 onglets sont déjà ouverts.", "main.fatal": "Teamup ne peut pas démarrer", "browserEntry.connect": "Connexion impossible. Réessayez avec l'adresse du projet."};
const loaded = () => Promise.resolve(new Response(JSON.stringify(french)));
const failing = () => Promise.resolve(new Response("{}", {status: 503}));
const noticeText = (host: HTMLElement) => host.querySelector(".storage-notice")?.textContent;

// AT-460 L-2, L-3, L-10: every screen drawn before the app mounts, against the three states of the chosen catalog.
// [name, screen, English heading, English body, French heading, French body]
const screens: Array<[string, () => ReactElement, string, string, string, string]> = [
  ["the tab waiting screen", () => <TabLimitScreen/>, "Too many Teamup tabs", "4 tabs are already open. This one connects when one closes.", french["tabLimit.heading"], french["tabLimit.message"]],
  ["the fatal page", () => <FatalScreen error={new OwnWording(words("browserEntry.connect"))}/>, "Teamup could not connect", "Could not connect. Try the project address again.", french["main.fatal"], french["browserEntry.connect"]],
];

describe("the screens before the app mounts", () => {
  for (const [name, screen, english, englishBody, frenchHeading, frenchBody] of screens) describe(name, () => {
    const mount = async () => { const host = document.createElement("div"); const root = createRoot(host); await act(async () => { root.render(screen()); }); return {host, stop: () => act(async () => root.unmount())}; };
    it("pending: shows English at once, no notice", async () => {
      const {host, stop} = await mount();
      expect(host.querySelector("h1")!.textContent).toBe(english);
      expect(host.querySelector("h1 ~ p")!.textContent).toBe(englishBody);
      expect(noticeText(host)).toBeUndefined();
      await stop();
    });
    it("loaded: turns to the language while showing", async () => {
      const {host, stop} = await mount();
      await act(async () => { await applyLanguage("fr", [], loaded); });
      expect(host.querySelector("h1")!.textContent).toBe(frenchHeading);
      expect(host.querySelector("h1 ~ p")!.textContent).toBe(frenchBody);
      expect(noticeText(host)).toBeUndefined();
      await stop();
    });
    it("failed: stays in English and says so, in English", async () => {
      const {host, stop} = await mount();
      await act(async () => { await applyLanguage("fr", [], failing); });
      expect(host.querySelector("h1")!.textContent).toBe(english);
      expect(host.querySelector("h1 ~ p")!.textContent).toBe(englishBody);
      expect(noticeText(host)).toBe("Couldn't load Français. Showing English.");
      await stop();
    });
  });
  it("the frame shows the failure notice around any child", async () => {
    const host = document.createElement("div"); const root = createRoot(host);
    await act(async () => { root.render(<PreMountFrame><p id="child">child</p></PreMountFrame>); });
    await act(async () => { await applyLanguage("fr", [], failing); });
    expect(noticeText(host)).toBe("Couldn't load Français. Showing English.");
    expect(host.querySelector("#child")!.textContent).toBe("child");
    await act(async () => root.unmount());
  });
  it("the pairing form keeps its stored error as words: English at once, the language after load, the notice when it fails", async () => {
    const entry = {projectID: "prj_test", publicPrefix: "/test-launch/"};
    const show = async (answer: () => Promise<Response>) => {
      const host = document.createElement("div"); const root = createRoot(host);
      await act(async () => { root.render(<PreMountFrame><PairingView entry={entry} initialError={words("browserEntry.pairAgain")} onComplete={() => {}}/></PreMountFrame>); });
      const english = host.textContent!;
      await act(async () => { await applyLanguage("fr", [], answer); });
      const after = host.textContent!;
      await act(async () => root.unmount());
      return {english, after};
    };
    const ok = await show(() => Promise.resolve(new Response(JSON.stringify({"browserEntry.pairAgain": "Appairez ce navigateur à nouveau."}))));
    expect(ok.english).toContain("Pair this browser again");
    expect(ok.after).toContain("Appairez ce navigateur à nouveau.");
    resetLanguageForTest();
    const bad = await show(failing);
    expect(bad.after).toContain("Pair this browser again");
    expect(bad.after).toContain("Couldn't load Français. Showing English.");
  });
});
