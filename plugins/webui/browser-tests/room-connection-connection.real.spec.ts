import {pairFromTerminal} from "./auth-helpers";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {expect, test, type BrowserContext, type Page, type TestInfo} from "./csp-test";
import {readFileSync} from "node:fs";
import {dirname, resolve} from "node:path";
import {fileURLToPath} from "node:url";

const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
let room: RealBrowserRoom;

// Each case owns a fresh room: one red baseline case must not skip later
test.beforeEach(async ({}, testInfo) => {
  test.setTimeout(120_000);
  room = new RealBrowserRoom(`${testInfo.project.name}-${testInfo.testId.replace(/[^a-zA-Z0-9_-]/g, "_")}`, pluginRoot);
  await room.start(pluginRoot);
});
test.afterEach(async () => { if (room) await room.cleanup(); });

type OpenEvidence = {origin_ms: number; event_url: string; cursor: number; snapshot_sequence: number; quiet_sequence: number; client_id: string};
type StreamRecord = {at_ms: number; owner: string; tab: string; url: string; error?: string};
type StreamLog = {requested: StreamRecord[]; finished: StreamRecord[]; failed: StreamRecord[]};
const testWithTabLifecycle = process.env.TEAMUP_REAL_BROWSER_TAB_LIFECYCLE_READY === "1" ? test : test.skip;

async function openQuiet(page: Page, testInfo: TestInfo, evidenceName = "real-room-open-preconditions.json", entry = room.launchURL, output = () => room.browserOutput): Promise<OpenEvidence> {
  let origin = 0;
  const eventRequest = new Promise<string>(resolveRequest => page.on("request", request => {
    const url = new URL(request.url());
    if (!origin && url.pathname.endsWith("/api/v1/events")) { origin = Date.now(); resolveRequest(request.url()); }
  }));
  const activated = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/browser-session:activate") && response.status() === 200);
  const snapshotResponse = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/snapshot") && response.status() === 200);
  await pairFromTerminal(page, entry, output);
  const [eventURL, response] = await Promise.all([eventRequest, snapshotResponse]);
  const snapshot = await response.json() as {through_sequence: number};
  const cursor = Number(new URL(eventURL).searchParams.get("after_sequence"));
  const quietURL = new URL(eventURL);
  quietURL.pathname = quietURL.pathname.replace(/\/events$/, "/snapshot");
  // Keep the active browser tab/load identity; only the stream cursor is inapplicable.
  quietURL.searchParams.delete("after_sequence");
  const quietResponse = await page.request.get(quietURL.href);
  expect(quietResponse.status(), "paired browser can read the same real room").toBe(200);
  const quiet = await quietResponse.json() as {through_sequence: number};
  expect(cursor, "event cursor equals the browser snapshot watermark").toBe(snapshot.through_sequence);
  expect(quiet.through_sequence, "no durable event arrived after the event request").toBe(snapshot.through_sequence);
  const client_id = (await (await activated).json()).client_id as string;
  expect(client_id).toMatch(/^wcl_[0-9a-f]{32}$/);
  const evidence = {origin_ms: origin, event_url: eventURL, cursor, snapshot_sequence: snapshot.through_sequence, quiet_sequence: quiet.through_sequence, client_id};
  await testInfo.attach(evidenceName, {body: JSON.stringify(evidence, null, 2), contentType: "application/json"});
  await testInfo.attach("room-connection-fixture-setup.json", {body: readFileSync(`${room.evidence}/setup.json`), contentType: "application/json"});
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

function eventTab(url: string): string {
  const parsed = new URL(url);
  expect(parsed.pathname.endsWith("/api/v1/events"), `room stream path for ${url}`).toBe(true);
  const tab = parsed.searchParams.get("tab") ?? "";
  expect(tab, `browser tab in ${url}`).toMatch(/^[0-9a-f]{32}$/);
  return tab;
}

function observeStreams(page: Page, owner: string): StreamLog {
  const log: StreamLog = {requested: [], finished: [], failed: []};
  const record = (url: string, error?: string): StreamRecord => ({at_ms: Date.now(), owner, tab: eventTab(url), url, ...(error ? {error} : {})});
  const roomStream = (url: string): boolean => new URL(url).pathname.endsWith("/api/v1/events");
  page.on("request", request => { if (roomStream(request.url())) log.requested.push(record(request.url())); });
  page.on("requestfinished", request => { if (roomStream(request.url())) log.finished.push(record(request.url())); });
  page.on("requestfailed", request => { if (roomStream(request.url())) log.failed.push(record(request.url(), request.failure()?.errorText ?? "unknown")); });
  return log;
}

async function replaceRoomConnection(opened: OpenEvidence) {
  // Replacement is performed by the real room, not by a second
  // EventSource at the launcher. Wait until the original stream closes.
  const replacement = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator",
    {attach_human: true, connector_protocol: 1, client: opened.client_id, tab: eventTab(opened.event_url)});
  expect(replacement.status).toBe(201);
  expect(replacement.body.session_handle).toBeTruthy();
  return replacement.body.session_handle;
}

async function replacementAlive(handle: string) {
  return (await room.coreCall("POST", "/v1/session:heartbeat", undefined, handle)).status;
}

async function openPeer(context: BrowserContext, testInfo: TestInfo): Promise<{page: Page; opened: OpenEvidence; streams: StreamLog}> {
  const page = await context.newPage();
  const streams = observeStreams(page, "peer-C");
  const opened = await openQuiet(page, testInfo, "room-connection-peer-open-preconditions.json");
  await connectedWithin(page, opened.origin_ms, 1000);
  return {page, opened, streams};
}

test("quiet valid-cursor room is usable within 1 s of the browser event request", async ({page}, testInfo) => {
  const opened = await openQuiet(page, testInfo);
  await connectedWithin(page, opened.origin_ms, 1000);
});

test("a lost live connection warns within 1 s and recovery is silent", async ({page}, testInfo) => {
  const fault = await room.protocolMismatchLauncher(false);
  try {
  const opened = await openQuiet(page, testInfo, "real-room-open-preconditions.json", fault.launchURL, fault.output); await connectedWithin(page, opened.origin_ms, 1000);
  const lostAt = Date.now();
  fault.dropEvents();
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toBeVisible({timeout: Math.max(1, lostAt + 1000 - Date.now())});
  // The fault lasts beyond a second and affects only the event route.
  await new Promise(done => setTimeout(done, Math.max(0, lostAt + 1100 - Date.now())));
  const reopened = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/events") && response.status() === 200);
  fault.restoreEvents();
  const response = await reopened; const openAt = Date.now();
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toHaveCount(0, {timeout: Math.max(1, openAt + 1000 - Date.now())});
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.getByText(/Connected(?: again)?/, {exact: true})).toHaveCount(0);
  await testInfo.attach("room-connection-loss-timing.json", {body: JSON.stringify({lost_at_ms: lostAt, reopened_status: response.status(), reopened_at_ms: openAt}, null, 2), contentType: "application/json"});
  } finally { await fault.close(); }
});

test("a real room restart recovers by running/reachable +11 s without a success banner", async ({page}, testInfo) => {
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  const channel = await page.locator("#messages-heading").textContent();
  room.stopRoom(); const lostAt = Date.now();
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toBeVisible({timeout: Math.max(1, lostAt + 1000 - Date.now())});
  room.startRoom();
  await expect.poll(() => room.status(), {timeout: 10_000}).toMatchObject({state: "running", reachable: true});
  const reachableAt = Date.now();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: Math.max(1, reachableAt + 11_000 - Date.now())});
  await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toHaveCount(0);
  await expect(page.locator("#messages-heading")).toHaveText(channel ?? "");
  await expect(page.getByText(/Connected(?: again)?/, {exact: true})).toHaveCount(0);
  await testInfo.attach("room-connection-restart-timing.json", {body: JSON.stringify({lost_at_ms: lostAt, running_reachable_at_ms: reachableAt}, null, 2), contentType: "application/json"});
});

test("an expired cursor replaces the old view in one render without a flash", async ({page, context}, testInfo) => {
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  await context.setOffline(true);
  const operator = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: true, connector_protocol: 1});
  expect(operator.status).toBe(201);
  const created = await room.coreCall<{id: string; revision: number}>("POST", "/v1/channels", {name: `room-connection-expired-${Date.now()}`, description: "cursor floor fixture"}, operator.body.session_handle, {"Idempotency-Key": `room-connection-create-${Date.now()}`});
  expect(created.status).toBe(201);
  const deleted = await room.coreCall("POST", `/v1/channels/${created.body.id}:delete`, {expected_revision: created.body.revision}, operator.body.session_handle);
  expect(deleted.status).toBe(200);
  const before = await page.locator("body").innerText();
  const frames: string[] = [];
  await page.exposeFunction("recordLiveFrame", (value: string) => frames.push(value));
  await page.evaluate(() => { const take = () => { void (window as unknown as {recordLiveFrame: (value: string) => Promise<void>}).recordLiveFrame(document.body.innerText); requestAnimationFrame(take); }; requestAnimationFrame(take); });
  await context.setOffline(false);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 11_000});
  const after = await page.locator("body").innerText();
  expect(after).not.toContain(created.body.id);
  expect(frames.some(frame => frame.length === 0)).toBe(false);
  await testInfo.attach("room-connection-cursor-reset.json", {body: JSON.stringify({old_cursor: opened.cursor, deleted_channel: created.body.id, before_length: before.length, after_length: after.length, observed_frames: frames.length}, null, 2), contentType: "application/json"});
  await room.coreCall("DELETE", "/v1/session", undefined, operator.body.session_handle);
});

test("a genuine teamup_updated refusal is terminal and offers one Reload", async ({page}, testInfo) => {
  const mismatch = await room.protocolMismatchLauncher();
  try {
    const requests: string[] = []; page.on("request", request => requests.push(request.url()));
    const refusedResponse = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/snapshot") && response.status() >= 400);
    await pairFromTerminal(page, mismatch.launchURL, mismatch.output);
    const refusal = await refusedResponse;
    const refusedAt = mismatch.refusedAt();
    expect(refusedAt, "real upstream refusal timestamp is established").toBeGreaterThan(0);
    await expect(page.getByText("Teamup was updated. Reload this page.", {exact: true})).toBeVisible({timeout: Math.max(1, refusedAt + 1000 - Date.now())});
    const reload = page.getByRole("button", {name: "Reload", exact: true}); await expect(reload).toBeVisible();
    await expect(page.getByText("Connecting…", {exact: true})).toHaveCount(0);
    const terminalCount = requests.length; await page.waitForTimeout(60_000); expect(requests).toHaveLength(terminalCount);
    const navigation = page.waitForNavigation(); const clickedAt = Date.now(); await reload.click(); await navigation;
    expect(Date.now() - clickedAt).toBeLessThanOrEqual(1000);
    await testInfo.attach("room-connection-teamup-updated.json", {body: JSON.stringify({refused_at_ms: refusedAt, browser_status: refusal.status(), terminal_request_count: terminalCount, requests}, null, 2), contentType: "application/json"});
  } finally { await mismatch.close(); }
});

testWithTabLifecycle("A room replacement passes through unchanged and makes the old tab terminal", async ({page, context}, testInfo) => {
  const primaryStreams = observeStreams(page, "old-A");
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  const oldTab = eventTab(opened.event_url);
  const peer = await openPeer(context, testInfo);
  try {
    const peerTab = eventTab(peer.opened.event_url);
    expect(peerTab, "the normal peer owns a different browser tab").not.toBe(oldTab);
    const primaryRequests: string[] = [];
    page.on("request", request => primaryRequests.push(request.url()));
    const replacedAt = Date.now();
    const replacement = await replaceRoomConnection(opened);
    await expect(page.getByText("This tab was replaced by a newer one.", {exact: true})).toBeVisible({timeout: Math.max(1, replacedAt + 1000 - Date.now())});
    await expect(page.getByRole("button", {name: "Reload", exact: true})).toBeVisible();
    expect(await replacementAlive(replacement)).toBe(200);
    const terminalRequestCount = primaryRequests.length;
    await page.waitForTimeout(60_000);
    expect(primaryRequests, "the terminal old page makes no further request").toHaveLength(terminalRequestCount);
    await expect(page.getByText("This tab was replaced by a newer one.", {exact: true})).toBeVisible();
    await expect(peer.page.locator(".connection")).toHaveAttribute("data-state", "connected");
    expect(await replacementAlive(replacement), "the newer room connection remains valid").toBe(200);
    await testInfo.attach("room-connection-replaced-requests.json", {body: JSON.stringify({old_tab_A: oldTab, peer_tab_C: peerTab,
      replacement_owner: "real-core/same-client-and-tab", terminal_request_count: terminalRequestCount, primary_requests: primaryRequests,
      primary: primaryStreams, peer: peer.streams, replacement_heartbeat: await replacementAlive(replacement)}, null, 2), contentType: "application/json"});
  } finally { await peer.page.close(); }
});

testWithTabLifecycle("Reload gives the replaced page a new tab while both visible pages stay connected", async ({page, context}, testInfo) => {
  const primaryStreams = observeStreams(page, "page-A-then-B");
  const opened = await openQuiet(page, testInfo); await connectedWithin(page, opened.origin_ms, 1000);
  const oldTab = eventTab(opened.event_url);
  const peer = await openPeer(context, testInfo);
  try {
    const peerTab = eventTab(peer.opened.event_url);
    expect(peerTab, "peer C starts with its own browser tab").not.toBe(oldTab);
    const replacedAt = Date.now();
    const replacement = await replaceRoomConnection(opened);
    await expect(page.getByText("This tab was replaced by a newer one.", {exact: true})).toBeVisible({timeout: Math.max(1, replacedAt + 1000 - Date.now())});
    expect(await replacementAlive(replacement)).toBe(200);

    let reloadEventOrigin = 0;
    const reloadedRequest = page.waitForRequest(request => {
      if (!new URL(request.url()).pathname.endsWith("/api/v1/events")) return false;
      reloadEventOrigin = Date.now(); return true;
    });
    const navigation = page.waitForNavigation();
    const reloadClickedAt = Date.now();
    const [, request] = await Promise.all([navigation, reloadedRequest, page.getByRole("button", {name: "Reload", exact: true}).click()]);
    const reloadedTab = eventTab(request.url());
    expect(reloadedTab, "Reload discards old tab A").not.toBe(oldTab);
    expect(reloadedTab, "reloaded tab B does not replace peer C").not.toBe(peerTab);
    await connectedWithin(page, reloadEventOrigin, 1000);
    await expect(peer.page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await expect(page.getByText("This tab was replaced by a newer one.", {exact: true})).toHaveCount(0);
    await expect(peer.page.getByText("This tab was replaced by a newer one.", {exact: true})).toHaveCount(0);
    await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeVisible();
    await expect(peer.page.getByRole("textbox", {name: "Message", exact: true})).toBeVisible();

    const stableAt = Date.now();
    const stableCounts = {B: primaryStreams.requested.filter(item => item.tab === reloadedTab).length,
      C: peer.streams.requested.filter(item => item.tab === peerTab).length,
      raw_A: peer.streams.requested.filter(item => item.tab === oldTab).length};
    expect(stableCounts).toEqual({B: 1, C: 1, raw_A: 0});
    await page.waitForTimeout(60_000);

    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await expect(peer.page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await expect(page.getByText("This tab was replaced by a newer one.", {exact: true})).toHaveCount(0);
    await expect(peer.page.getByText("This tab was replaced by a newer one.", {exact: true})).toHaveCount(0);
    expect(primaryStreams.requested.filter(item => item.tab === reloadedTab)).toHaveLength(stableCounts.B);
    expect(peer.streams.requested.filter(item => item.tab === peerTab)).toHaveLength(stableCounts.C);
    expect(peer.streams.requested.filter(item => item.tab === oldTab)).toHaveLength(stableCounts.raw_A);
    expect(primaryStreams.finished.filter(item => item.at_ms >= stableAt && item.tab === reloadedTab)).toEqual([]);
    expect(primaryStreams.failed.filter(item => item.at_ms >= stableAt && item.tab === reloadedTab)).toEqual([]);
    expect(peer.streams.finished.filter(item => item.at_ms >= stableAt && [peerTab, oldTab].includes(item.tab))).toEqual([]);
    expect(peer.streams.failed.filter(item => item.at_ms >= stableAt && [peerTab, oldTab].includes(item.tab))).toEqual([]);
    expect(await replacementAlive(replacement), "core replacement A remains valid while B and C coexist").toBe(200);
    await testInfo.attach("room-connection-reload-coexistence.json", {body: JSON.stringify({reload_clicked_at_ms: reloadClickedAt,
      stable_at_ms: stableAt, ownership: {old_tab_A: {page: "primary", event_url: opened.event_url},
        replacement_core_A: {client: opened.client_id, tab: oldTab}, reloaded_tab_B: {page: "primary", event_url: request.url()},
        peer_tab_C: {page: "peer", event_url: peer.opened.event_url}}, primary: primaryStreams, peer: peer.streams,
      replacement_heartbeat: await replacementAlive(replacement)}, null, 2), contentType: "application/json"});
  } finally { await peer.page.close(); }
});

test("every connection state obeys the desktop and 390 px standing screen rules", async ({page}, testInfo) => {
  // Cut the real event stream: Chromium offline does not close an
  // established loopback SSE connection, so it cannot establish this fault.
  const fault = await room.protocolMismatchLauncher(false);
  try {
  const opened = await openQuiet(page, testInfo, "real-room-open-preconditions.json", fault.launchURL, fault.output); await connectedWithin(page, opened.origin_ms, 1000);
  const lostAt = Date.now();
  fault.dropEvents();
  const notice = page.getByText("Lost the live connection. Reconnecting…", {exact: true});
  await expect(notice).toBeVisible({timeout: Math.max(1, lostAt + 1000 - Date.now())});
  const box = await notice.boundingBox(); const viewport = page.viewportSize();
  expect(box).not.toBeNull(); expect(viewport).not.toBeNull();
  expect(box!.x).toBeGreaterThanOrEqual(0); expect(box!.x + box!.width).toBeLessThanOrEqual(viewport!.width);
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
  await expect(page.locator("body")).not.toContainText(/upstream_unavailable|cursor_reset|connector_protocol|stack/i);
  await testInfo.attach("room-connection-screen-rules.json", {body: JSON.stringify({project: testInfo.project.name, viewport, notice_box: box, lost_at_ms: lostAt, visible_at_ms: Date.now(), fault: "established SSE stream destroyed"}, null, 2), contentType: "application/json"});
  } finally { await fault.close(); }
});

// Protocol refusal after a real restart.
test("an already-open page reaches the update banner after a protocol-refusing room restart", async ({page}, testInfo) => {
  const fault = await room.protocolMismatchLauncher(false);
  try {
    const opened = await openQuiet(page, testInfo, "real-room-open-preconditions.json", fault.launchURL, fault.output);
    await connectedWithin(page, opened.origin_ms, 1000);
    const responses: Array<{at_ms: number; url: string; status: number}> = [];
    page.on("response", response => {
      if (new URL(response.url()).pathname.includes("/api/v1/")) responses.push({at_ms: Date.now(), url: response.url(), status: response.status()});
    });
    const restartAt = Date.now();
    room.stopRoom();
    fault.refuseProtocol();
    room.startRoom();
    const runningAt = Date.now();
    // The real room generates the refusal: the proxy changes only the next
    // operator bootstrap's protocol, using the existing fault mechanism.
    // Allow the reconnect backoff (at most 10s), then 1s for the banner.
    await expect.poll(() => fault.refusedAt(), {timeout: 11_000, message: "restarted room actually refuses the launcher's protocol"}).toBeGreaterThan(0);
    const refusedAt = fault.refusedAt();
    try {
      await expect(page.getByText("Teamup was updated. Reload this page.", {exact: true})).toBeVisible({timeout: Math.max(1, refusedAt + 1000 - Date.now())});
      await expect(page.getByRole("button", {name: "Reload", exact: true})).toHaveCount(1);
      await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toHaveCount(0);
      await expect(page.getByText("Connecting…", {exact: true})).toHaveCount(0);
    } finally {
      await testInfo.attach("room-connection-restart-protocol-refusal.json", {body: JSON.stringify({stage: "room and page", restart_at_ms: restartAt, running_at_ms: runningAt,
        refused_at_ms: refusedAt, observed_at_ms: Date.now(), responses, fault: "real restart, next bootstrap connector_protocol 1 to 0"}, null, 2), contentType: "application/json"});
    }
  } finally { await fault.close(); }
});

// Genuine launcher minimum refusal at reconnect.
test("room_too_old at the reconnect probe is terminal for 60 s", async ({page}, testInfo) => {
  const fault = await room.protocolMismatchLauncher(false);
  const requests: Array<{url: string; at_ms: number}> = [];
  page.on("request", request => requests.push({url: request.url(), at_ms: Date.now()}));
  try {
    const opened = await openQuiet(page, testInfo, "real-room-open-preconditions.json", fault.launchURL, fault.output);
    await connectedWithin(page, opened.origin_ms, 1000);
    const probe = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/api/v1/room/instructions") && response.status() === 409);
    fault.refuseRoomProtocol();
    room.stopRoom(); room.startRoom();
    const runningAt = Date.now();
    const response = await probe;
    const refusedAt = Date.now();
    const refusal = await response.json() as {error: {code: string; message: string; details?: unknown}};
    expect(refusal.error.code, "setup: actual launcher produced the minimum-room refusal").toBe("room_too_old");
    try {
      await expect(page.getByText("Update Teamup to continue.", {exact: true})).toBeVisible({timeout: Math.max(1,refusedAt+1000-Date.now())});
      await expect(page.getByText("Lost the live connection. Reconnecting…", {exact: true})).toHaveCount(0);
      const terminalCount = requests.length;
      await page.waitForTimeout(60_000);
      expect(requests, "terminal refusal makes no request for 60 s").toHaveLength(terminalCount);
    } finally {
      await testInfo.attach("room-connection-room-too-old-probe.json", {body: JSON.stringify({stage:"room and page", running_at_ms:runningAt,refused_at_ms:refusedAt,
        probe_status:response.status(),refusal,requests,observed_at_ms:Date.now()},null,2),contentType:"application/json"});
    }
  } finally {await fault.close();}
});
