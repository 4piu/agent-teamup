import {expect, test} from "./csp-test";
import {dirname, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {pairFromTerminal} from "./auth-helpers";
import {RealBrowserRoom} from "./room-connection-real-fixture";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
let room: RealBrowserRoom;

test.beforeEach(async ({}, testInfo) => {
  test.setTimeout(120_000);
  room = new RealBrowserRoom(`lf-${testInfo.project.name}-${testInfo.testId.replace(/[^a-zA-Z0-9_-]/g, "_")}`, pluginRoot);
  await room.start(pluginRoot);
});
test.afterEach(async () => { if (room) await room.cleanup(); });

// a tab that reconnects with a recent cursor learns another
// member's status change made while its stream was down, within 1 s of the new
// stream, and does not reload the room beyond the one reconnect refresh.
test("a reconnecting tab shows another member's status change within 1 s", async ({page}) => {
  const identity = {adapter_id: "livefirst-scripted", adapter_version: "1", subject_namespace: "livefirst", subject_value: "status-agent",
    display_name: "LiveFirst agent", connector_protocol: 1};
  const joined = await room.coreCall("POST", "/v1/sessions/agent:join", {...identity, idempotency_key: "livefirst-a4"});
  expect(joined.status, "setup: enroll the agent").toBe(200);
  const agent = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/agent", identity);
  expect(agent.status, "setup: the agent attaches").toBe(201);
  const fault = await room.protocolMismatchLauncher(false);
  try {
    await pairFromTerminal(page, fault.launchURL, fault.output);
    await expect(page.locator(".connection"), "setup: the tab's stream is open").toHaveAttribute("data-state", "connected");
    if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Members", exact: true}).click();
    const row = page.locator("#roster-panel .person").filter({has: page.getByText(identity.display_name, {exact: true})});
    await expect(row.getByLabel("Online", {exact: true}), "setup: the agent's dot is online").toHaveCount(1);
    fault.dropEvents();
    await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toBeVisible({timeout: 5000});
    const published = await room.coreCall("PUT", "/v1/session/agent-status", {status: "busy", reason: null, observed_at: new Date().toISOString(), limit_hold: null,
      native_support: {start: true, queue: false, steer: false, interrupt: false}}, agent.body.session_handle);
    expect(published.status, "setup: the agent's status is published while the tab is cut off").toBe(200);
    let snapshots = 0;
    page.on("request", request => { if (new URL(request.url()).pathname.endsWith("/api/v1/snapshot")) snapshots++; });
    const reopened = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/events") && response.status() === 200);
    fault.restoreEvents();
    await reopened;
    const openedAt = Date.now();
    await expect(row.locator(".person-badge"), "the changed status shows").toHaveText("Busy", {timeout: Math.max(1, openedAt + 1000 - Date.now())});
    await page.waitForTimeout(1500);
    expect(snapshots, "no room reload beyond the one reconnect refresh").toBeLessThanOrEqual(1);
  } finally {
    await fault.close();
    await room.coreCall("DELETE", "/v1/session", undefined, agent.body.session_handle);
  }
});
