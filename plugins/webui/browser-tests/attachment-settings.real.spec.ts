import {expect, test} from "./csp-test";
import {dirname, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {pairFromTerminal} from "./auth-helpers";
import {RealBrowserRoom} from "./room-connection-real-fixture";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
let room: RealBrowserRoom;
test.beforeEach(async ({}, info) => {
  room = new RealBrowserRoom(`${info.project.name}-attachment-settings`, pluginRoot);
  await room.start(pluginRoot);
  // Nondefault values prove the display uses the current room, rather than a
  // hardcoded default. Restart applies them even if a setting is start-only.
  room.teamup("config", "set", "max_attachment_bytes", "4096");
  room.teamup("config", "set", "max_message_attachments", "3");
  room.stopRoom(); room.startRoom();
});
test.afterEach(async () => {if (room) await room.cleanup();});

test("attachment-settings-01 slice: attachment hints show the room's current file size and count settings", async ({page}, info) => {
  const session = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: false, connector_protocol: 1});
  expect(session.status, "setup: real operator bootstrap").toBe(201);
  const settings = await room.coreCall<{revision: string; entries: Array<{key: string; running: unknown}>}>("GET", "/v1/config", undefined, session.body.session_handle);
  expect(settings.status, "setup: current settings route").toBe(200);
  const values = Object.fromEntries(settings.body.entries.map(entry => [entry.key, entry.running]));
  expect(values.max_attachment_bytes, "setup: effective file-size setting after restart").toBe(4096);
  expect(values.max_message_attachments, "setup: effective count setting after restart").toBe(3);
  await room.coreCall("DELETE", "/v1/session", undefined, session.body.session_handle);

  const reads: Array<{path: string; status: number}> = [];
  const readBodies: Array<Promise<void>> = [];
  const failures: Array<{path: string; body: string}> = [];
  page.on("response", response => {
    const path = new URL(response.url()).pathname;
    if (path.includes("/api/v1/")) reads.push({path, status: response.status()});
    if (path.endsWith("/project/limits")) {
      readBodies.push(response.text().then(body => {failures.push({path, body});}, error => {failures.push({path, body: String(error)});}));
    }
  });
  const snapshot = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/snapshot") && response.status() === 200);
  await pairFromTerminal(page, room.launchURL, () => room.browserOutput);
  await snapshot;
  const attach = page.getByRole("button", {name: "Attach files", exact: true});
  await expect(attach, "setup: real paired page renders the attachment picker").toBeVisible();
  try {
    // Assert the user's visible hint, independently of which current route
    // implements it. The retired-route trace is diagnostic evidence only.
    await expect(attach).toHaveAttribute("data-tooltip", "Attach files · 4 KB each · up to 3", {timeout: 5000});
    await expect(page.getByText("Couldn't check file limits.", {exact: true})).toHaveCount(0);
    await attach.hover({force: true});
    await expect(page.locator(".tooltip-layer")).toContainText("4 KB each · up to 3");
  } finally {
    await Promise.all(readBodies);
    await info.attach("attachment-settings-settings-and-page.json", {body: JSON.stringify({stage: "slice", settings_revision: settings.body.revision,
      expected: {max_attachment_bytes: 4096, max_message_attachments: 3}, current: values,
      observed_hint: await attach.getAttribute("data-tooltip"), reads, retired_route_responses: failures}, null, 2), contentType: "application/json"});
  }
});
