import {pairFromTerminal} from "./auth-helpers";
import {W6RealRoom} from "./w6-real-fixture";
import {expect, test, type Page, type TestInfo} from "@playwright/test";
import {readFileSync} from "node:fs";
import {dirname, resolve} from "node:path";
import {fileURLToPath} from "node:url";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
let room: W6RealRoom;

test.describe.configure({mode: "serial"});
test.beforeAll(async ({}, worker) => {
  test.setTimeout(120_000);
  room = new W6RealRoom(worker.project.name, pluginRoot);
  await room.start(pluginRoot);
});
test.afterAll(async () => { if (room) await room.cleanup(); });

type OpenEvidence = {origin_ms: number; event_url: string; cursor: number; snapshot_sequence: number; quiet_sequence: number};

async function openQuiet(page: Page, testInfo: TestInfo): Promise<OpenEvidence> {
  let origin = 0;
  const eventRequest = new Promise<string>(resolveRequest => page.on("request", request => {
    const url = new URL(request.url());
    if (!origin && url.pathname.endsWith("/api/v1/events")) { origin = Date.now(); resolveRequest(request.url()); }
  }));
  const snapshotResponse = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/snapshot") && response.status() === 200);
  await pairFromTerminal(page, room.launchURL, () => room.browserOutput);
  const [eventURL, response] = await Promise.all([eventRequest, snapshotResponse]);
  const snapshot = await response.json() as {through_sequence: number};
  const cursor = Number(new URL(eventURL).searchParams.get("after_sequence"));
  const quietURL = new URL(eventURL);
  quietURL.pathname = quietURL.pathname.replace(/\/events$/, "/snapshot");
  quietURL.search = "";
  const quietResponse = await page.request.get(quietURL.href);
  expect(quietResponse.status(), "paired browser can read the same real room").toBe(200);
  const quiet = await quietResponse.json() as {through_sequence: number};
  expect(cursor, "event cursor equals the browser snapshot watermark").toBe(snapshot.through_sequence);
  expect(quiet.through_sequence, "no durable event arrived after the event request").toBe(snapshot.through_sequence);
  const evidence = {origin_ms: origin, event_url: eventURL, cursor, snapshot_sequence: snapshot.through_sequence, quiet_sequence: quiet.through_sequence};
  await testInfo.attach("w6-open-preconditions.json", {body: JSON.stringify(evidence, null, 2), contentType: "application/json"});
  await testInfo.attach("w6-fixture-setup.json", {body: readFileSync(`${room.evidence}/setup.json`), contentType: "application/json"});
  return evidence;
}

async function connectedWithin(page: Page, origin: number, milliseconds: number): Promise<void> {
  const remaining = Math.max(1, origin + milliseconds - Date.now());
  await expect(page.locator(".connection"), `connected by ${milliseconds} ms from the frozen origin`).toHaveAttribute("data-state", "connected", {timeout: remaining});
  await expect(page.getByText("Connecting…", {exact: true})).toHaveCount(0, {timeout: remaining});
  await expect(page.getByText("Connected", {exact: true})).toHaveCount(0);
  await expect(page.getByText("Connected again", {exact: true})).toHaveCount(0);
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeEnabled({timeout: remaining});
}

test("W6-01 quiet valid-cursor room is usable within 1 s of the browser event request", async ({page}, testInfo) => {
  const opened = await openQuiet(page, testInfo);
  await connectedWithin(page, opened.origin_ms, 1000);
});

test("W6-02 a lost live connection warns within 1 s and recovery is silent", async ({page, context}, testInfo) => {
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  const lostAt = Date.now();
  await context.setOffline(true);
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toBeVisible({timeout: Math.max(1, lostAt + 1000 - Date.now())});
  const reopened = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/events") && response.status() === 200);
  await context.setOffline(false);
  const response = await reopened; const openAt = Date.now();
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toHaveCount(0, {timeout: Math.max(1, openAt + 1000 - Date.now())});
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.getByText(/Connected(?: again)?/, {exact: true})).toHaveCount(0);
  await testInfo.attach("w6-loss-timing.json", {body: JSON.stringify({lost_at_ms: lostAt, reopened_status: response.status(), reopened_at_ms: openAt}, null, 2), contentType: "application/json"});
});

test("W6-03 a real room restart recovers by running/reachable +11 s without a success banner", async ({page}, testInfo) => {
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  const channel = await page.locator("#messages-heading").textContent();
  room.stopRoom(); const lostAt = Date.now();
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toBeVisible({timeout: Math.max(1, lostAt + 1000 - Date.now())});
  room.startRoom();
  const reachableAt = Date.now();
  await expect.poll(() => room.status(), {timeout: 10_000}).toMatchObject({state: "running", reachable: true});
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: Math.max(1, reachableAt + 11_000 - Date.now())});
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toHaveCount(0);
  await expect(page.locator("#messages-heading")).toHaveText(channel ?? "");
  await expect(page.getByText(/Connected(?: again)?/, {exact: true})).toHaveCount(0);
  await testInfo.attach("w6-restart-timing.json", {body: JSON.stringify({lost_at_ms: lostAt, running_reachable_at_ms: reachableAt}, null, 2), contentType: "application/json"});
});

test("W6-04 an expired cursor replaces the old view in one render without a flash", async ({page, context}, testInfo) => {
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  await context.setOffline(true);
  const operator = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: true, connector_protocol: 1});
  expect(operator.status).toBe(201);
  const created = await room.coreCall<{id: string; revision: number}>("POST", "/v1/channels", {name: `w6-expired-${Date.now()}`, description: "cursor floor fixture"}, operator.body.session_handle, {"Idempotency-Key": `w6-create-${Date.now()}`});
  expect(created.status).toBe(201);
  const deleted = await room.coreCall("POST", `/v1/channels/${created.body.id}:delete`, {expected_revision: created.body.revision}, operator.body.session_handle);
  expect(deleted.status).toBe(200);
  const before = await page.locator("body").innerText();
  const frames: string[] = [];
  await page.exposeFunction("w6Frame", (value: string) => frames.push(value));
  await page.evaluate(() => { const take = () => { void (window as unknown as {w6Frame: (value: string) => Promise<void>}).w6Frame(document.body.innerText); requestAnimationFrame(take); }; requestAnimationFrame(take); });
  await context.setOffline(false);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 11_000});
  const after = await page.locator("body").innerText();
  expect(after).not.toContain(created.body.id);
  expect(frames.some(frame => frame.length === 0)).toBe(false);
  await testInfo.attach("w6-cursor-reset.json", {body: JSON.stringify({old_cursor: opened.cursor, deleted_channel: created.body.id, before_length: before.length, after_length: after.length, observed_frames: frames.length}, null, 2), contentType: "application/json"});
  await room.coreCall("DELETE", "/v1/session", undefined, operator.body.session_handle);
});

test("W6-05 a genuine teamup_updated refusal is terminal and offers one Reload", async ({page}, testInfo) => {
  const mismatch = await room.protocolMismatchLauncher();
  try {
    const requests: string[] = []; page.on("request", request => requests.push(request.url()));
    const refusedAt = Date.now();
    await pairFromTerminal(page, mismatch.launchURL, mismatch.output);
    await expect(page.getByText("Teamup was updated. Reload this page.", {exact: true})).toBeVisible({timeout: Math.max(1, refusedAt + 1000 - Date.now())});
    const reload = page.getByRole("button", {name: "Reload", exact: true}); await expect(reload).toBeVisible();
    await expect(page.getByText("Connecting…", {exact: true})).toHaveCount(0);
    const terminalCount = requests.length; await page.waitForTimeout(60_000); expect(requests).toHaveLength(terminalCount);
    const navigation = page.waitForNavigation(); const clickedAt = Date.now(); await reload.click(); await navigation;
    expect(Date.now() - clickedAt).toBeLessThanOrEqual(1000);
    await testInfo.attach("w6-teamup-updated.json", {body: JSON.stringify({refused_at_ms: refusedAt, terminal_request_count: terminalCount, requests}, null, 2), contentType: "application/json"});
  } finally { await mismatch.close(); }
});

test("W6-06 either replaced signal makes the old tab terminal until Reload", async ({page}, testInfo) => {
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  const requests: string[] = []; page.on("request", request => requests.push(request.url()));
  await page.evaluate(url => { (window as unknown as {w6Replacement: EventSource}).w6Replacement = new EventSource(url); }, opened.event_url);
  await expect(page.getByText("This tab was replaced by a newer one.", {exact: true})).toBeVisible({timeout: 1000});
  await expect(page.getByRole("button", {name: "Reload", exact: true})).toBeVisible();
  const terminalCount = requests.length;
  await page.waitForTimeout(60_000);
  expect(requests).toHaveLength(terminalCount);
  await testInfo.attach("w6-replaced-requests.json", {body: JSON.stringify(requests, null, 2), contentType: "application/json"});
});

test("W6-07 every connection state obeys the desktop and 390 px standing screen rules", async ({page, context}, testInfo) => {
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  await context.setOffline(true);
  const notice = page.getByText("Lost the live connection. Reconnecting…", {exact: true});
  await expect(notice).toBeVisible({timeout: 1000});
  const box = await notice.boundingBox(); const viewport = page.viewportSize();
  expect(box).not.toBeNull(); expect(viewport).not.toBeNull();
  expect(box!.x).toBeGreaterThanOrEqual(0); expect(box!.x + box!.width).toBeLessThanOrEqual(viewport!.width);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
  await expect(page.locator("body")).not.toContainText(/upstream_unavailable|cursor_reset|connector_protocol|stack/i);
  await testInfo.attach("w6-screen-rules.json", {body: JSON.stringify({project: testInfo.project.name, viewport, notice_box: box}, null, 2), contentType: "application/json"});
  await context.setOffline(false);
});
