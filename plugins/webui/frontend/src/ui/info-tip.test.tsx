// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, describe, expect, it} from "vitest";
import {FormRow} from "./form-layout";
import {InfoTip} from "./info-tip";
import {WebUISettings} from "../settings-webui";
import {i18n} from "../i18n";
import fr from "../locales/fr.json";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement, root: Root;
beforeEach(() => { host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(async () => { await act(async () => root.unmount()); host.remove(); document.body.replaceChildren(); });
const icon = () => host.querySelector<HTMLButtonElement>(".ui-info-tip")!;
const bubble = () => document.querySelector<HTMLElement>("[data-open]");
const description = (button: Element) => document.getElementById(button.getAttribute("aria-describedby")!)!.textContent;

describe("AT-426 InfoTip", () => {
  it("A-3 names the icon and describes it with the bubble text", async () => {
    await act(async () => root.render(<><InfoTip kind="info" label="Idle timeout">Stops an unused room.</InfoTip><InfoTip kind="warning" label="Sound">Blocked.</InfoTip></>));
    const [info, warn] = [...host.querySelectorAll(".ui-info-tip")];
    expect(info.getAttribute("aria-label")).toBe("About Idle timeout");
    expect(description(info)).toBe("Stops an unused room.");
    expect(warn.getAttribute("aria-label")).toBe("Why Sound is unavailable");
    expect(description(warn)).toBe("Blocked.");
  });
  it("AT-482 localizes both accessible names around the translated setting label", async () => {
    i18n.addResourceBundle("fr", "translation", fr);
    const previousLanguage = i18n.language;
    try {
      await act(async () => {
        await i18n.changeLanguage("fr");
        const label = i18n.t("prefs.label.language");
        root.render(<><InfoTip kind="info" label={label}>Aide</InfoTip><InfoTip kind="warning" label={label}>Bloqué</InfoTip></>);
      });
      expect([...host.querySelectorAll(".ui-info-tip")].map(button => button.getAttribute("aria-label"))).toEqual([
        "À propos de « Langue »",
        "Pourquoi « Langue » est indisponible",
      ]);
    } finally {
      await act(async () => { await i18n.changeLanguage(previousLanguage); });
      i18n.removeResourceBundle("fr", "translation");
    }
  });
  it("A-2 opens on click and closes on a second click, Escape and an outside click", async () => {
    await act(async () => root.render(<><InfoTip kind="info" label="Idle timeout">Stops an unused room.</InfoTip><button id="outside">x</button></>));
    expect(icon().getAttribute("aria-expanded")).toBe("false");
    await act(async () => icon().click());
    expect(icon().getAttribute("aria-expanded")).toBe("true");
    await act(async () => icon().click());
    expect(icon().getAttribute("aria-expanded")).toBe("false");
    await act(async () => icon().click());
    await act(async () => { document.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true})); });
    expect(icon().getAttribute("aria-expanded")).toBe("false");
    await act(async () => icon().click());
    await act(async () => { document.getElementById("outside")!.dispatchEvent(new MouseEvent("pointerdown", {bubbles: true})); document.getElementById("outside")!.click(); });
    expect(icon().getAttribute("aria-expanded")).toBe("false");
    expect(bubble()).toBeNull();
  });
  it("A-2 opens on keyboard focus and closes on blur", async () => {
    await act(async () => root.render(<><InfoTip kind="info" label="Idle timeout">Stops an unused room.</InfoTip><button id="after">x</button></>));
    await act(async () => icon().focus());
    expect(icon().getAttribute("aria-expanded")).toBe("true");
    await act(async () => document.getElementById("after")!.focus());
    expect(icon().getAttribute("aria-expanded")).toBe("false");
  });
  it("A-2 Escape closes the bubble and returns focus to the icon", async () => {
    await act(async () => root.render(<InfoTip kind="info" label="Idle timeout">Stops an unused room.</InfoTip>));
    await act(async () => icon().click());
    expect(icon().getAttribute("aria-expanded")).toBe("true");
    await act(async () => { document.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true})); });
    expect(icon().getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(icon());
  });
  it("shows a warning's text first, then the row's help, on one ⚠", async () => {
    await act(async () => root.render(<FormRow label="Message sound" warning="Blocked." help="Plays a tone.">x</FormRow>));
    expect(host.querySelectorAll(".ui-info-tip")).toHaveLength(1);
    expect(icon().getAttribute("aria-label")).toBe("Why Message sound is unavailable");
    expect(description(icon())).toBe("Blocked.Plays a tone.");
  });
  it("keeps both visible label parts associated with the field and gives the tip its own label", async () => {
    await act(async () => root.render(<FormRow label="Room name" htmlFor="room-name" help="Shown at the top.">
      <input id="room-name" />
    </FormRow>));
    const field = host.querySelector("input")!;
    expect(Array.from(field.labels!, label => label.textContent).join(" ")).toBe("Room name");
    expect(icon().closest("label")).toBeNull();
    expect(icon().getAttribute("aria-label")).toBe("About Room name");
  });
  it("shows no icon and no description line when a row has neither help nor warning", async () => {
    await act(async () => root.render(<FormRow label="Theme">x</FormRow>));
    expect(host.querySelector(".ui-info-tip")).toBeNull();
    expect(host.querySelector(".ui-form-help")).toBeNull();
  });
});

describe("AT-426 Settings warnings", () => {
  const noop = () => undefined;
  const base = {theme: {theme: "system" as const, set: noop}, accent: {accent: "blue" as never, set: noop}, motion: {motion: "system" as const, set: noop},
    recipients: {choice: "everyone" as const, set: noop}, receipts: {show: true, set: noop, hideOwn: false, setHideOwn: noop}, sendKey: {choice: "enter" as const, set: noop},
    historyScroll: {enabled: true, set: noop}, markReadOnScroll: {enabled: true, set: noop}};
  const notifications = (extra: object) => ({enabled: false, support: "available" as const, requestFailed: false, toggle: noop, sound: false, toggleSound: noop, soundBlocked: false, ...extra});
  const tips = () => [...host.querySelectorAll<HTMLElement>(".ui-info-tip-warning")].map((el) => [el.getAttribute("aria-label"), description(el)]);
  it("A-4 shows a ⚠ for each reason notifications are unavailable, and none when they are", async () => {
    for (const [support, text] of [["denied", "Your browser blocked notifications for this page."], ["insecure", "Notifications require HTTPS or localhost."], ["unsupported", "This browser cannot show notifications."]] as const) {
      await act(async () => root.render(<WebUISettings {...base} notifications={notifications({support})} />));
      expect(tips()).toEqual([["Why Desktop notifications is unavailable", text]]);
      expect(host.textContent).not.toContain(text);
    }
    await act(async () => root.render(<WebUISettings {...base} notifications={notifications({})} />));
    expect(tips()).toEqual([]);
  });
  it("A-4 shows a ⚠ on Message sound when the browser blocked sound", async () => {
    await act(async () => root.render(<WebUISettings {...base} notifications={notifications({sound: true, soundBlocked: true})} />));
    expect(tips()).toEqual([["Why Message sound is unavailable", "This browser didn't allow sound."]]);
  });
});

describe("AT-426 InfoTip focus rules", () => {
  it("a pointer press that focuses the icon does not open it before its click, so the click opens it once", async () => {
    await act(async () => root.render(<InfoTip kind="info" label="Idle timeout">Stops an unused room.</InfoTip>));
    await act(async () => { icon().dispatchEvent(new Event("pointerdown", {bubbles: true})); icon().focus(); });
    expect(icon().getAttribute("aria-expanded")).toBe("false");
    await act(async () => icon().click());
    expect(icon().getAttribute("aria-expanded")).toBe("true");
  });
  it("a keyboard focus right after a hover close opens it again", async () => {
    await act(async () => root.render(<InfoTip kind="info" label="Idle timeout">Stops an unused room.</InfoTip>));
    await act(async () => icon().click());
    await act(async () => icon().click());
    expect(icon().getAttribute("aria-expanded")).toBe("false");
    await act(async () => icon().focus());
    expect(icon().getAttribute("aria-expanded")).toBe("true");
  });
  it("moving focus away from an open icon leaves focus where it went", async () => {
    await act(async () => root.render(<><InfoTip kind="info" label="Idle timeout">Stops an unused room.</InfoTip><button id="after">x</button></>));
    await act(async () => icon().focus());
    await act(async () => document.getElementById("after")!.focus());
    expect(document.activeElement).toBe(document.getElementById("after"));
  });
});

describe("AT-429 the bubble takes no Tab stop", () => {
  it("closes on Tab and on Shift+Tab before focus moves, so none of its focus guards catches the key", async () => {
    await act(async () => root.render(<InfoTip kind="info" label="Idle timeout">Stops an unused room.</InfoTip>));
    for (const shiftKey of [false, true]) {
      await act(async () => icon().focus());
      expect(icon().getAttribute("aria-expanded")).toBe("true");
      await act(async () => { icon().dispatchEvent(new KeyboardEvent("keydown", {key: "Tab", shiftKey, bubbles: true, cancelable: true})); });
      expect(icon().getAttribute("aria-expanded")).toBe("false");
      await act(async () => icon().blur());
    }
  });
});
