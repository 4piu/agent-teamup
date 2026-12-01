// @vitest-environment jsdom
import {renderToStaticMarkup} from "react-dom/server";
import {renderedMarkup} from "./test-render";

// jsdom has no layout, so it has no scrollIntoView; the panels that scroll a section into view only need it to exist.
Element.prototype.scrollIntoView = () => {};
import {describe, expect, it, vi} from "vitest";
import {OwnWording} from "./failure";
import {codeCopied, codeCopyFailed, copyPairingCode, expiryOptions, expiryPresets, expiryText, PairingCodeBlock, saveExpiry} from "./trusted-clients-settings";
import * as trustedModule from "./trusted-clients-settings";
import {WebUISettings} from "./settings-webui";
import type {BrowserAccess} from "./browser-session";
import {SettingsPanel, settingsTabs} from "./runtime-ui";
import {RoomInstructionsSettings} from "./room-instructions-ui";
import {RecipientPicker} from "./recipient-picker";
import type {RoomController} from "./state";
import type {RoomInstructionsStore} from "./room-instructions";
import type {ProjectStore} from "./project";
import type {Member, RoomInstructions, RoomSnapshot} from "./types";

describe("the expiry presets", () => {
  it("offers Never, After 1 day, 7, 30 and 90 days", () => {
    expect(expiryPresets.map((preset) => preset.label)).toEqual(["Never", "After 1 day", "After 7 days", "After 30 days", "After 90 days"]);
    expect(expiryOptions(null)).toEqual({options: expiryPresets, selected: "never"});
    expect(expiryOptions("30")).toEqual({options: expiryPresets, selected: "30"});
  });
  it("shows a stored non-preset value as an extra current option until a preset is chosen", () => {
    const {options, selected} = expiryOptions("14");
    expect(selected).toBe("current");
    expect(options.at(-1)).toEqual({value: "current", label: "14 days (current)"});
    expect(options.slice(0, -1)).toEqual(expiryPresets);
    expect(expiryOptions("14").options.map((option) => option.label)).not.toContain("1 day (current)");
  });
  it("saves a chosen preset at once, Never as null, and does nothing for the current value", async () => {
    const save = vi.fn(async (_days: string | null) => {});
    expect(await saveExpiry(save, "7")).toBeUndefined();
    expect(save).toHaveBeenLastCalledWith("7");
    expect(await saveExpiry(save, "never")).toBeUndefined();
    expect(save).toHaveBeenLastCalledWith(null);
    expect(await saveExpiry(save, "current")).toBeUndefined();
    expect(save).toHaveBeenCalledTimes(2);
  });
  it("reports a failed save with its message", async () => {
    expect(await saveExpiry(async () => { throw new OwnWording("Trusted browsers changed elsewhere. Review the list and try again."); }, "30")).toBe("Trusted browsers changed elsewhere. Review the list and try again.");
    expect(await saveExpiry(async () => { throw "odd"; }, "30")).toBe("Something went wrong on this page. Reload it.");
  });
});

describe("the expiry shown for a browser", () => {
  it("is the date and time it expires, or Never expires", () => {
    const now = Date.parse("2026-10-20T10:00:00Z");
    expect(expiryText({expire_after_days: "7", expires_at: "2026-10-24T18:20:00Z"}, {timeZone: "UTC", locale: "en-GB", now})).toBe("Expires 24 Oct");
    expect(expiryText({expire_after_days: "7", expires_at: "2026-10-24T18:20:00Z"}, {timeZone: "Asia/Tokyo", locale: "en-GB", now})).toBe("Expires 25 Oct");
    expect(expiryText({expire_after_days: "90", expires_at: "2027-01-18T18:20:00Z"}, {timeZone: "UTC", locale: "en-GB", now})).toBe("Expires 18 Jan 2027");
    expect(expiryText({expire_after_days: "1", expires_at: "2026-10-20T18:20:00Z"}, {timeZone: "UTC", locale: "en-GB", now})).toBe("Expires 18:20");
    expect(expiryText({expire_after_days: null, expires_at: null})).toBe("Never expires");
  });
  it("says so when a duration is too far ahead to show a date", () => {
    expect(expiryText({expire_after_days: "9223372036854775807", expires_at: null})).toBe("Expiry too far ahead to show");
  });
  it("no longer carries the help texts about what the days count from or whom the default applies to (UI round 2, B.4)", () => {
    expect(Object.keys(trustedModule)).not.toContain("expiryHelp");
    expect(Object.keys(trustedModule)).not.toContain("defaultExpiryHelp");
  });
});

describe("the pairing code", () => {
  const code = {code: "ABCD-1234", expires_at: "2026-10-17T12:00:00Z", reset_at: "2026-10-17T12:05:00Z", window_ms: 600_000, remaining_ms: 252_000, locked: false};
  it("ST-7 shows the code, Copy and time left in the pairing row", () => {
    const markup = renderToStaticMarkup(<PairingCodeBlock code={code} receivedAt={0} now={() => 0} />);
    expect(markup).toContain(">Pair a browser<");
    expect(markup).not.toContain("Enter the code in the browser you want to trust.");
    expect(markup).toMatch(/<output class="pairing-code" aria-label="Current pairing code">ABCD-1234<\/output>/);
    expect(markup).toMatch(/<button[^>]*>Copy<\/button>/);
    expect(markup).toMatch(/<span class="pairing-code-expiry"[^>]*>4:12 left<\/span>/);
    expect(markup).toContain('class="pairing-copy-status" role="status"');
    expect(markup.match(/role="status"/g)).toHaveLength(1);
    expect(markup).not.toContain("aria-live");
    expect(renderToStaticMarkup(<PairingCodeBlock code={code} receivedAt={1000} now={() => 61_000} />)).toContain("3:12 left");
  });
  it("keeps locked and expired states in the hint and removes Copy", () => {
    const locked = renderToStaticMarkup(<PairingCodeBlock code={{...code, locked: true, code: null, remaining_ms: 185_000}} now={() => 0} />);
    expect(locked).toContain("Locked · Reopens in 3:05");
    const expired = renderToStaticMarkup(<PairingCodeBlock code={code} now={() => 252_000} />);
    expect(expired).toContain("Unavailable · Expires in 0:00");
    expect(expired).not.toContain("ABCD-1234");
    for (const markup of [locked, expired, renderToStaticMarkup(<PairingCodeBlock code={undefined} />)]) {
      expect(markup).not.toMatch(/>Copy<\/button>/);
    }
  });
  it("U-2 copies the exact selected text without navigator.clipboard and reports refusal", async () => {
    const text = "  α example\nsecond line  ";
    const execCommand = vi.fn((command: string) => {
      expect(command).toBe("copy");
      const field = document.activeElement;
      expect(field).toBeInstanceOf(HTMLTextAreaElement);
      const {value, selectionStart, selectionEnd} = field as HTMLTextAreaElement;
      expect(value.slice(selectionStart, selectionEnd)).toBe(text);
      return true;
    });
    const button = document.createElement("button");
    document.body.append(button);
    button.focus();
    vi.stubGlobal("navigator", {});
    Object.defineProperty(document, "execCommand", {configurable: true, value: execCommand});
    try {
      expect(await copyPairingCode(text)).toBe(codeCopied);
      expect(document.activeElement).toBe(button);
      expect(document.querySelector("textarea")).toBeNull();
      execCommand.mockReturnValueOnce(false);
      expect(await copyPairingCode(text)).toBe(codeCopyFailed);
      expect(execCommand).toHaveBeenCalledTimes(2);
      expect(document.activeElement).toBe(button);
      expect(document.querySelector("textarea")).toBeNull();
    } finally {
      Reflect.deleteProperty(document, "execCommand");
      vi.unstubAllGlobals();
      button.remove();
    }
  });
  it("announces a successful copy, and says the copy failed instead of failing silently", async () => {
    const writeText = vi.fn(async () => {});
    vi.stubGlobal("navigator", {clipboard: {writeText}});
    try {
      expect(await copyPairingCode("ABCD-1234")).toBe(codeCopied);
      expect(writeText).toHaveBeenCalledWith("ABCD-1234");
      expect(codeCopied).toBe("Code copied.");
      writeText.mockRejectedValueOnce(new Error("denied"));
      expect(await copyPairingCode("ABCD-1234")).toBe(codeCopyFailed);
      expect(codeCopyFailed).toBe("Copying failed; select the code instead.");
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

describe("the Settings tabs", () => {
  it("run General, Room, Access, Attachments, Plugins, Diagnostics", () => {
    expect(settingsTabs(true, true)).toEqual(["webui", "room", "access", "attachments", "plugins", "diagnostics"]);
  });
  it("show Access without plugin administration, and no Access without its surface", () => {
    expect(settingsTabs(false, true)).toEqual(["webui", "access"]);
    expect(settingsTabs(false, false)).toEqual(["webui"]);
    expect(settingsTabs(true, false)).toEqual(["webui", "room", "attachments", "plugins", "diagnostics"]);
  });
  it("renders the Access tab beside General for a person who cannot administer plugins, with the access controls only there", async () => {
    const controller = {current: () => ({connection: "connected", messages: [], hasMore: false, loadingOlder: false}), subscribe: () => () => undefined} as unknown as RoomController;
    const markup = await renderedMarkup(<SettingsPanel controller={controller} close={() => undefined} webui={<p>general-content</p>} access={<p>access-content</p>} attachments={null} />);
    const panel = (shown: string) => markup.includes(shown);
    expect(markup.match(/role="tab"[^>]*>([^<]*)</g)?.map((tab) => tab.replace(/.*>/, "").replace("<", ""))).toEqual(["General", "Access"]);
    expect(panel("general-content")).toBe(true);
    expect(panel("access-content")).toBe(false);
  });
});

const instructions = (patch: Partial<RoomInstructions> = {}): RoomInstructions => ({room_id: "room_1", text: "Work together clearly.", revision: 7, author_role: "operator", author_member_id: "mem_a", updated_at: "2026-10-16T12:00:00Z", ...patch});
const snapshot = (role: "operator" | "agent" = "operator") => ({caller: {role, member_id: "mem_a"}, members: [{id: "mem_a", display_name: "Ada"}]} as unknown as RoomSnapshot);
const instructionStore = (value: RoomInstructions) => { const current = {value}; return {subscribe: () => () => undefined, current: () => current, load: async () => {}} as unknown as RoomInstructionsStore; };

function settingsGroups(markup: string) {
  const host = document.createElement("div");
  host.innerHTML = markup;
  return [...host.querySelectorAll(".ui-form-section")].map(section => [
    section.querySelector("legend")?.textContent ?? null,
    [...section.querySelectorAll(".ui-form-group > .ui-form-row .ui-form-label-text")].map(label => label.textContent),
  ]);
}

it("U-1 groups General rows in layout order", () => {
  const noop = () => undefined;
  const setting = {enabled: true, set: noop};
  const markup = renderToStaticMarkup(<WebUISettings
    theme={{theme: "system", set: noop}} accent={{accent: "blue", set: noop}} motion={{motion: "system", set: noop}}
    recipients={{choice: "everyone", set: noop}} receipts={{show: true, set: noop, hideOwn: false, setHideOwn: noop}}
    sendKey={{choice: "enter", set: noop}} historyScroll={setting} markReadOnScroll={setting}
    notifications={{enabled: true, support: "available", requestFailed: false, toggle: noop, sound: true, toggleSound: noop, soundBlocked: false}} />);
  expect(settingsGroups(markup)).toEqual([
    ["Appearance", ["Theme", "Accent colour", "Animations"]],
    ["Notifications", ["Desktop notifications", "Message sound"]],
    ["Messages", ["New messages are addressed to", "Message display", "Send messages with"]],
  ]);
  const host = document.createElement("div");
  host.innerHTML = markup;
  const switches = [...host.querySelectorAll<HTMLInputElement>('input[role="switch"]')];
  expect(switches.map(control => [...control.labels!].map(label => label.textContent).filter(Boolean))).toEqual([
    ["Desktop notifications"], ["Message sound"],
  ]);
  expect(host.querySelectorAll('input[type="checkbox"]:not([role="switch"])')).toHaveLength(4);
});

it("U-1 groups Access pairing and default expiry and omits the list while loading", () => {
  const markup = renderToStaticMarkup(<trustedModule.TrustedClientSettings access={{path: "/example/"} as BrowserAccess} />);
  expect(settingsGroups(markup)).toEqual([
    [null, ["Pair a browser", "Default expiry for new browsers"]],
  ]);
});

it("U-1 shows the Trusted browsers group once its list has loaded", async () => {
  const access = {path: "/example/", wait: async () => () => undefined} as unknown as BrowserAccess;
  vi.stubGlobal("fetch", vi.fn(async (url: string) => url.includes("/trusted-clients")
    ? Response.json({revision: 1, default_expire_after_days: null, current_client_id: "", clients: []})
    : Response.json({code: null, remaining_ms: 0, locked: true})));
  try {
    const markup = await renderedMarkup(<trustedModule.TrustedClientSettings access={access} />);
    expect(settingsGroups(markup)).toEqual([
      [null, ["Pair a browser", "Default expiry for new browsers"]],
      ["Trusted browsers", []],
    ]);
    expect(markup).toContain("No trusted browsers.");
  } finally {
    vi.unstubAllGlobals();
  }
});

describe("room instructions in Settings", () => {
  it.each(["operator","agent"] as const)("General retains instructions only for a non-operator (role=%s)", async role => {
    const roomSnapshot=snapshot(role);
    const view={snapshot:roomSnapshot};const controller={current:()=>view,subscribe:()=>()=>undefined} as unknown as RoomController;
    const markup=await renderedMarkup(<SettingsPanel controller={controller} close={()=>undefined} webui={<p>Personal settings</p>} attachments={null}
      generalInstructions={<RoomInstructionsSettings store={instructionStore(instructions())} snapshot={roomSnapshot}/>} />);
    expect(markup.includes("Work together clearly.")).toBe(role!=="operator");
    expect(markup).not.toContain("<textarea");expect(markup).not.toContain(">Save<");
    expect(markup.includes(">Room</button>")).toBe(role==="operator");
    if(role!=="operator") expect(markup.indexOf("Work together clearly.")).toBeGreaterThan(markup.indexOf("Personal settings"));
  });

  it("shows the author, time and R-5 revision number", () => {
    const markup = renderToStaticMarkup(<RoomInstructionsSettings store={instructionStore(instructions())} snapshot={snapshot()} />);
    expect(markup).toContain(">Ada<");
    expect(markup).toContain("<time");
    expect(markup).toContain("Revision 7");
  });
  it("sits in a visible text box for an operator, with no Save or Cancel until it differs", () => {
    const markup = renderToStaticMarkup(<RoomInstructionsSettings store={instructionStore(instructions())} snapshot={snapshot()} />);
    expect(markup).toMatch(/<textarea[^>]*aria-label="Room instructions"[^>]*>Work together clearly\.<\/textarea>/);
    expect(markup).not.toContain(">Save<");
    expect(markup).not.toContain(">Cancel<");
    expect(markup).not.toContain(">Clear<");
    expect(markup).not.toContain("Edit room instructions");
  });
  it("is plain read-only text for someone who cannot edit it", () => {
    const markup = renderToStaticMarkup(<RoomInstructionsSettings store={instructionStore(instructions())} snapshot={snapshot("agent")} />);
    expect(markup).not.toContain("<textarea");
    expect(markup).toContain("Work together clearly.");
  });
});

describe("recipient avatars", () => {
  it("shows each candidate's avatar before the name, at 20 px, from the member-list component", () => {
    const members = [{id: "a", display_name: "Ada", kind: "agent"}, {id: "p", display_name: "Pat", kind: "human"}] as Member[];
    const markup = renderToStaticMarkup(<RecipientPicker open={true} onClose={() => undefined} id="picker" channelID="c" channelName="ops" locked={false} members={members}
      recipients={[]} audience={["a", "p"]} trigger={{current: null}} composer={{current: null}} heading={{current: null}} onSelect={() => undefined} />);
    expect(markup).toMatch(/data-recipient-id="a"[^>]*><img class="member-avatar"[^>]*width="20" height="20"[^>]*\/><span class="ui-truncated recipient-name"><span class="ui-truncated-text" title="Ada"><span class="ui-truncated-head">Ada<\/span>/);
    expect(markup).toMatch(/data-recipient-id="p"[^>]*><img class="member-avatar"[^>]*width="20"/);
    expect(markup).toContain('role="group" aria-label="In channel"');
    expect(markup).not.toContain('aria-label="Not in channel"');
    // The Everyone choice names a group, so it carries no avatar, and button names are unchanged.
    expect(markup).toMatch(/data-recipient-id="\*"[^>]*>Everyone in # ops \(2\)<\/button>/);
  });
});
