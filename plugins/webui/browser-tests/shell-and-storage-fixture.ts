import {test as base, expect, type Page} from "@playwright/test";
import {dirname, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {pairFromTerminalLaunch} from "./settings-and-pairing-helpers";
import type {RoomSnapshot} from "../frontend/src/types";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
type Fixture = {room: RealBrowserRoom; agent: {id: string; handle: string}};
export const test = base.extend<Fixture>({
  room: async ({}, use, info) => {
    const room = new RealBrowserRoom(`shell-storage-${info.project.name}-${info.testId.replace(/[^a-zA-Z0-9_-]/g, "_")}`, pluginRoot);
    try {await room.start(pluginRoot); await use(room);} finally {await room.cleanup();}
  },
  agent: async ({room}, use) => {
    const identity = {connector_protocol: 1, adapter_id: "fixture.local", adapter_version: "1", subject_namespace: "fixture",
      subject_value: "shell-storage-peer", display_name: "Shell and storage peer"};
    const joined = await room.coreCall<{outcome: string}>("POST", "/v1/sessions/agent:join", {...identity, idempotency_key: "shell-storage-peer-join"});
    expect(joined.status, "fixture: model-free peer enrollment").toBe(200);
    expect(joined.body.outcome).toBe("enrolled");
    const attached = await room.coreCall<{session_handle: string; member: {id: string}}>("POST", "/v1/sessions/agent", identity);
    expect(attached.status, "fixture: model-free peer attach").toBe(201);
    try {await use({id: attached.body.member.id, handle: attached.body.session_handle});}
    finally {expect((await room.coreCall("DELETE", "/v1/session", undefined, attached.body.session_handle)).status).toBe(204);}
  }
});

export async function openRoom(page: Page, room: RealBrowserRoom): Promise<RoomSnapshot> {
  const response = page.waitForResponse(value => value.status() === 200 && new URL(value.url()).pathname.endsWith("/api/v1/snapshot"));
  await pairFromTerminalLaunch(page, room.launchURL, () => room.browserOutput);
  const snapshot = await (await response).json() as RoomSnapshot;
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeEnabled();
  await page.evaluate(() => document.fonts.ready);
  return snapshot;
}

export async function panelBoxes(page: Page) {
  const panels = {channels: page.locator("#channel-panel"), members: page.locator("#roster-panel"), main: page.locator("main"),
    channelsSeparator: page.getByRole("separator", {name: "Resize channels", exact: true}),
    membersSeparator: page.getByRole("separator", {name: "Resize members", exact: true})};
  return Object.fromEntries(await Promise.all(Object.entries(panels).map(async ([name, locator]) => [name, await locator.boundingBox()])));
}

export async function navigation(page: Page) {
  const toggle = page.getByRole("button", {name: "Channels", exact: true});
  if (await toggle.isVisible() && await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
}

export {expect};
