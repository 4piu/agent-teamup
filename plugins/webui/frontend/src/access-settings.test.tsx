import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it, vi} from "vitest";
import {codeCopied, codeCopyFailed, copyPairingCode, inactivityOptions, inactivityPresets, PairingCodeBlock, saveInactivity} from "./trusted-clients-settings";
import {SettingsPanel, settingsTabs} from "./runtime-ui";
import {RoomInstructionsSettings} from "./room-instructions-ui";
import {ProjectRenameAction} from "./project-name";
import {RecipientPicker} from "./recipient-picker";
import type {RoomController} from "./state";
import type {RoomInstructionsStore} from "./room-instructions";
import type {ProjectStore} from "./project";
import type {Member, RoomInstructions, RoomSnapshot} from "./types";

describe("the inactivity presets", () => {
  it("offers Off, 1, 7, 30 and 90 days", () => {
    expect(inactivityPresets.map((preset) => preset.label)).toEqual(["Off", "1 day", "7 days", "30 days", "90 days"]);
    expect(inactivityOptions(null)).toEqual({options: inactivityPresets, selected: "off"});
    expect(inactivityOptions("30")).toEqual({options: inactivityPresets, selected: "30"});
  });
  it("shows a stored non-preset value as an extra current option until a preset is chosen", () => {
    const {options, selected} = inactivityOptions("14");
    expect(selected).toBe("current");
    expect(options.at(-1)).toEqual({value: "current", label: "14 days (current)"});
    expect(options.slice(0, -1)).toEqual(inactivityPresets);
    expect(inactivityOptions("14").options.map((option) => option.label)).not.toContain("1 day (current)");
  });
  it("saves a chosen preset at once, Off as null, and does nothing for the current value", async () => {
    const policy = vi.fn(async () => {});
    expect(await saveInactivity({policy}, "7")).toBeUndefined();
    expect(policy).toHaveBeenLastCalledWith("7");
    expect(await saveInactivity({policy}, "off")).toBeUndefined();
    expect(policy).toHaveBeenLastCalledWith(null);
    expect(await saveInactivity({policy}, "current")).toBeUndefined();
    expect(policy).toHaveBeenCalledTimes(2);
  });
  it("reports a failed save with its message", async () => {
    expect(await saveInactivity({policy: async () => { throw new Error("Trusted browsers changed elsewhere. Review the list and try again."); }}, "30")).toBe("Trusted browsers changed elsewhere. Review the list and try again.");
    expect(await saveInactivity({policy: async () => { throw "odd"; }}, "30")).toBe("Could not save inactivity days.");
  });
});

describe("the pairing code", () => {
  const code = {code: "ABCD-1234", expires_at: "2026-10-17T12:00:00Z", reset_at: "2026-10-17T12:05:00Z", locked: false};
  it("shows in a monospace, selectable style with an accessible copy button, a live region and the expiry below", () => {
    const markup = renderToStaticMarkup(<PairingCodeBlock code={code} />);
    expect(markup).toMatch(/<output class="pairing-code" aria-label="Current pairing code">ABCD-1234<\/output>/);
    expect(markup).toContain('aria-label="Copy pairing code"');
    expect(markup).toContain('class="pairing-copy-status" role="status"');
    expect(markup.indexOf("pairing-code-expiry")).toBeGreaterThan(markup.indexOf("Copy pairing code"));
    expect(markup).toContain("Expires ");
  });
  it("offers no copy for a locked or unavailable code", () => {
    expect(renderToStaticMarkup(<PairingCodeBlock code={{...code, locked: true, code: null}} />)).not.toContain("Copy pairing code");
    expect(renderToStaticMarkup(<PairingCodeBlock code={{...code, code: null}} />)).not.toContain("Copy pairing code");
    expect(renderToStaticMarkup(<PairingCodeBlock code={undefined} />)).not.toContain("Copy pairing code");
  });
  it("announces a successful copy, and says the copy failed instead of failing silently", async () => {
    const writeText = vi.fn(async () => {});
    expect(await copyPairingCode("ABCD-1234", {writeText})).toBe(codeCopied);
    expect(writeText).toHaveBeenCalledWith("ABCD-1234");
    expect(codeCopied).toBe("Code copied.");
    expect(await copyPairingCode("ABCD-1234", {writeText: async () => { throw new Error("denied"); }})).toBe(codeCopyFailed);
    expect(await copyPairingCode("ABCD-1234", undefined)).toBe(codeCopyFailed);
    expect(codeCopyFailed).toBe("Copying failed; select the code instead.");
  });
});

describe("the Settings tabs", () => {
  it("run General, Access, Attachments, Plugins, Diagnostics", () => {
    expect(settingsTabs(true, true)).toEqual(["webui", "access", "attachments", "plugins", "diagnostics"]);
  });
  it("show Access without plugin administration, and no Access without its surface", () => {
    expect(settingsTabs(false, true)).toEqual(["webui", "access"]);
    expect(settingsTabs(false, false)).toEqual(["webui"]);
    expect(settingsTabs(true, false)).toEqual(["webui", "attachments", "plugins", "diagnostics"]);
  });
  it("renders the Access tab beside General for a person who cannot administer plugins, with the access controls only there", () => {
    const controller = {current: () => ({connection: "connected", messages: [], hasMore: false, loadingOlder: false}), subscribe: () => () => undefined} as unknown as RoomController;
    const panel = (shown: string) => renderToStaticMarkup(<SettingsPanel controller={controller} close={() => undefined} webui={<p>general-content</p>} access={<p>access-content</p>} attachments={null} />).includes(shown);
    const markup = renderToStaticMarkup(<SettingsPanel controller={controller} close={() => undefined} webui={<p>general-content</p>} access={<p>access-content</p>} attachments={null} />);
    expect(markup.match(/role="tab"[^>]*>([^<]*)</g)?.map((tab) => tab.replace(/.*>/, "").replace("<", ""))).toEqual(["General", "Access"]);
    expect(panel("general-content")).toBe(true);
    expect(panel("access-content")).toBe(false);
  });
});

const instructions = (patch: Partial<RoomInstructions> = {}): RoomInstructions => ({room_id: "room_1", text: "Work together clearly.", revision: 7, author_role: "operator", author_member_id: "mem_a", updated_at: "2026-10-16T12:00:00Z", ...patch});
const snapshot = (role: "operator" | "agent" = "operator") => ({caller: {role, member_id: "mem_a"}, members: [{id: "mem_a", display_name: "Ada"}]} as unknown as RoomSnapshot);
const instructionStore = (value: RoomInstructions) => ({subscribe: () => () => undefined, current: () => ({value}), load: async () => {}, save: async () => {}} as unknown as RoomInstructionsStore);

describe("room instructions in Settings", () => {
  it("shows the author and time but no revision number", () => {
    const markup = renderToStaticMarkup(<RoomInstructionsSettings store={instructionStore(instructions())} snapshot={snapshot()} />);
    expect(markup).toContain(">Ada<");
    expect(markup).toContain("<time");
    expect(markup).not.toMatch(/Revision/i);
    expect(markup).not.toContain(">7<");
  });
  it("sits in a visible text box for an operator, with no Save or Cancel until it differs", () => {
    const markup = renderToStaticMarkup(<RoomInstructionsSettings store={instructionStore(instructions())} snapshot={snapshot()} />);
    expect(markup).toMatch(/<textarea[^>]*aria-label="Room instructions"[^>]*>Work together clearly\.<\/textarea>/);
    expect(markup).not.toContain(">Save<");
    expect(markup).not.toContain(">Cancel<");
    expect(markup).not.toContain("Edit room instructions");
  });
  it("is plain read-only text for someone who cannot edit it", () => {
    const markup = renderToStaticMarkup(<RoomInstructionsSettings store={instructionStore(instructions())} snapshot={snapshot("agent")} />);
    expect(markup).not.toContain("<textarea");
    expect(markup).toContain("Work together clearly.");
  });
});

describe("the project name in Settings", () => {
  const store = (alias: string | null) => ({current: () => ({revision: 3, alias}), subscribe: () => () => undefined, loadError: () => undefined, save: async () => {}} as unknown as ProjectStore);
  it("is a text box holding the saved name, with no Save or Cancel until it differs", () => {
    const markup = renderToStaticMarkup(<ProjectRenameAction store={store("Apollo")} />);
    expect(markup).toMatch(/<input aria-label="Project name"[^>]*value="Apollo"/);
    expect(markup).toContain('placeholder="Teamup"');
    expect(markup).not.toContain(">Save<");
    expect(markup).not.toContain("Rename project");
  });
});

describe("recipient avatars", () => {
  it("shows each candidate's avatar before the name, at 20 px, from the member-list component", () => {
    const members = [{id: "a", display_name: "Ada", kind: "agent"}, {id: "p", display_name: "Pat", kind: "human"}] as Member[];
    const markup = renderToStaticMarkup(<RecipientPicker open={true} onClose={() => undefined} id="picker" channelID="c" channelName="ops" locked={false} members={members}
      recipients={[]} audience={["a", "p"]} trigger={{current: null}} composer={{current: null}} heading={{current: null}} onSelect={() => undefined} />);
    expect(markup).toMatch(/data-recipient-id="a"[^>]*><img class="member-avatar"[^>]*width="20" height="20"[^>]*\/><span class="recipient-name">Ada<\/span>/);
    expect(markup).toMatch(/data-recipient-id="p"[^>]*><img class="member-avatar"[^>]*width="20"/);
    expect(markup).toContain('role="group" aria-label="In channel"');
    expect(markup).not.toContain('aria-label="Not in channel"');
    // The Everyone choice names a group, so it carries no avatar, and button names are unchanged.
    expect(markup).toMatch(/data-recipient-id="\*"[^>]*>Everyone in # ops \(2\)<\/button>/);
  });
});
