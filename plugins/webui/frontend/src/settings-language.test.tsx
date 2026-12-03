// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {WebUISettings} from "./settings-webui";

const props = {
  theme: {theme: "system" as const, set: vi.fn()}, accent: {accent: "blue" as never, set: vi.fn()}, motion: {motion: "system" as const, set: vi.fn()},
  recipients: {choice: "everyone" as const, set: vi.fn()}, receipts: {show: true, set: vi.fn(), hideOwn: true, setHideOwn: vi.fn()},
  sendKey: {choice: "enter" as const, set: vi.fn()}, historyScroll: {enabled: true, set: vi.fn()}, markReadOnScroll: {enabled: true, set: vi.fn()},
};
const render = (setting: "auto" | "en" | "ru") => renderToStaticMarkup(<WebUISettings {...props} language={{setting, set: vi.fn()}} />);

describe("the Language row (AT-460)", () => {
  it("offers Automatic and each language in its own language", () => {
    const html = render("en");
    expect(html).toContain('id="settings-language"');
    for (const name of ["Automatic", "English", "中文", "Français", "Русский", "Español", "العربية"]) expect(html).toContain(`>${name}</option>`);
  });
  it("shows the ⓘ (the AI-translation note) for a non-English choice only", () => {
    expect(render("ru")).toContain('aria-label="About Language"');
    expect(render("en")).not.toContain("About Language");
  });
});
