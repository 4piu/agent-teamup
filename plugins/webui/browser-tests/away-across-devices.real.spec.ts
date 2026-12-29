import {request as unixRequest} from "node:http";
import {dirname, resolve} from "node:path";
import {setTimeout as sleep} from "node:timers/promises";
import {fileURLToPath} from "node:url";
import {expect, test, type Page, type Request} from "./csp-test";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {pairFromTerminalLaunch, profile} from "./settings-and-pairing-helpers";

const plugin = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const minute = 60_000;
const idle = 5 * minute;
const statusSuffix = "/api/v1/session/human-status";
const activitySuffix = "/api/v1/session/human-activity";
const statusButton = (page: Page) => page.getByRole("button", {name: "Your status", exact: true, includeHidden: true});
const composer = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const connected = (page: Page) => expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 15_000});
type HumanStatus = {state: string; automatic: boolean; updated_at: string};
type Snapshot = {caller: {member_id: string}; through_sequence: number; members: {id: string; human_status?: HumanStatus}[]};
type Refusal = {error: string; retry_after_ms: number};
type StatusCall = {at: number; state: string; automatic: boolean; idle_minutes?: number; status?: number; retry_after_ms?: number; error?: string};
type Event = {sequence: number; event_type: string; resource_id: string};

let room: RealBrowserRoom;
const twoBrowserPresenceTitle = "two browsers stay Available during activity, go Away once, and return on input";

test.beforeEach(async ({}, info) => {
  test.skip(info.project.name !== "desktop", "one real-room run per case");
  room = new RealBrowserRoom(info.title === twoBrowserPresenceTitle ? "away-across-devices-journey" : "away-across-devices-restart", plugin);
  await room.start(plugin);
});
test.afterEach(async () => { await room?.cleanup(); });

async function pair(page: Page) {
  const activation = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/browser-session:activate") && response.ok());
  await pairFromTerminalLaunch(page, room.launchURL, () => room.browserOutput);
  await connected(page);
  const {client_id: clientID} = await (await activation).json();
  expect(clientID).toMatch(/^wcl_[0-9a-f]{32}$/);
  return clientID as string;
}

async function selectFiveMinutes(page: Page, network: ReturnType<typeof observe>) {
  const menu = await profile(page);
  const select = menu.getByRole("combobox", {name: "Away after idle", exact: true});
  await select.selectOption("5");
  await expect(select).toHaveValue("5");
  await page.keyboard.press("Escape");
  // Pairing can focus the room before the profile opens. That first report
  // may already be complete, with the profile input coalesced behind it.
  await expect.poll(() => network.activity.length, {message: "real launcher forwards an activity report to the room"}).toBeGreaterThan(0);
}

function observe(page: Page) {
  const calls: StatusCall[] = [];
  const activity: number[] = [];
  const pending = new Map<Request, StatusCall>();
  const activityRequests = new Map<Request, number>();
  const activityAdmissions: {at: number; status: number}[] = [];
  page.on("request", request => {
    const path = new URL(request.url()).pathname;
    if (path.endsWith(activitySuffix) && request.method() === "POST") activityRequests.set(request, Date.now());
    if (!path.endsWith(statusSuffix) || request.method() !== "PUT") return;
    const call: StatusCall = {at: Date.now(), ...request.postDataJSON()};
    calls.push(call);
    pending.set(request, call);
  });
  page.on("response", async response => {
    const activityAt = activityRequests.get(response.request());
    if (activityAt !== undefined) {
      activityRequests.delete(response.request());
      if (response.status() === 204) activity.push(Date.now());
      activityAdmissions.push({at: activityAt, status: response.status()});
    }
    const call = pending.get(response.request());
    if (!call) return;
    pending.delete(response.request());
    call.status = response.status();
    if (call.status === 409) {
      const body = await response.json() as Refusal;
      call.error = body.error;
      call.retry_after_ms = body.retry_after_ms;
    }
  });
  return {calls, activity, activityAdmissions};
}

async function roomObserver() {
  const operator = await room.coreCall<{session_handle: string}>("POST", "/v1/sessions/operator", {attach_human: true, connector_protocol: 1});
  expect(operator.status, "scratch observer authorization").toBe(201);
  const handle = operator.body.session_handle;
  const snapshot = async () => {
    const result = await room.coreCall<Snapshot>("GET", "/v1/snapshot", undefined, handle);
    expect(result.status).toBe(200);
    return result.body;
  };
  const baseline = await snapshot();
  const member = baseline.caller.member_id;
  expect(member).toBeTruthy();
  const events: Event[] = [];
  const liveStates: string[] = [];
  const stream = unixRequest({
    socketPath: `\0teamup-v1-u${process.getuid?.()}-${room.roomID}`, agent: false,
    path: `/v1/events?after_sequence=${baseline.through_sequence}`,
    headers: {Accept: "text/event-stream", Authorization: `TeamupSession ${handle}`},
  });
  let ended = false;
  await new Promise<void>((ready, failed) => {
    stream.on("error", failed);
    stream.on("response", response => {
      if (response.statusCode !== 200) { failed(new Error(`Room event stream status ${response.statusCode}`)); return; }
      response.on("close", () => { ended = true; });
      response.setEncoding("utf8");
      let buffer = "";
      response.on("data", (chunk: string) => {
        buffer += chunk;
        for (let end = buffer.indexOf("\n\n"); end !== -1; end = buffer.indexOf("\n\n")) {
          const frame = buffer.slice(0, end);
          buffer = buffer.slice(end + 2);
          const data = frame.split("\n").find(line => line.startsWith("data: "));
          if (!data) continue;
          if (frame.includes("event: durable.event\n")) {
            const event = JSON.parse(data.slice(6)) as Event;
            if (event.event_type === "member.updated" && event.resource_id === member) events.push(event);
          } else if (frame.includes("event: live.member\n")) {
            const entry = JSON.parse(data.slice(6)) as Snapshot["members"][number];
            if (entry.id === member && entry.human_status) liveStates.push(entry.human_status.state);
          }
        }
      });
      ready();
    });
    stream.end();
  });
  return {
    events, liveStates,
    status: async () => (await snapshot()).members.find(entry => entry.id === member)?.human_status,
    isOpen: () => !ended,
    close: async () => { stream.destroy(); await room.coreCall("DELETE", "/v1/session", undefined, handle); },
  };
}

test(twoBrowserPresenceTitle, async ({browser}, info) => {
  test.setTimeout(21 * minute);
  const [deviceA, deviceB] = await Promise.all([browser.newContext(), browser.newContext()]);
  const [a, b] = await Promise.all([deviceA.newPage(), deviceB.newPage()]);
  const networkA = observe(a), networkB = observe(b);
  const inputs: number[] = [];
  let observer: Awaited<ReturnType<typeof roomObserver>> | undefined;
  let lastInput = 0, awayAt = 0, returnAt = 0;
  try {
    const first = await pair(a);
    const second = await pair(b);
    expect(second, "independent browser identities").not.toBe(first);
    observer = await roomObserver();
    expect(await observer.status()).toMatchObject({state: "available"});
    await selectFiveMinutes(a, networkA);
    await selectFiveMinutes(b, networkB);
    // Offset the input cadence from the report cadence so the final input
    // does not race the minute boundary or consume the entire six-minute window.
    const started = Date.now() + 10_000;
    for (let step = 0; step <= 36; step++) {
      await sleep(Math.max(0, started + step * 20_000 - Date.now()));
      lastInput = Date.now();
      inputs.push(lastInput);
      await composer(b).press("a");
      await expect(statusButton(a)).toHaveAttribute("data-status", "available");
      await expect(statusButton(b)).toHaveAttribute("data-status", "available");
      expect(await observer.status(), `room stays Available at input ${step + 1}`).toMatchObject({state: "available"});
    }
    expect(observer.isOpen(), "the independent durable-event witness stayed connected").toBe(true);
    expect(observer.events.length).toBeLessThanOrEqual(2);
    expect(observer.liveStates.every(state => state === "available"), "the room never announced an intermediate status").toBe(true);
    const activeEvents = observer.events.length;
    const refusals = networkA.calls.filter(call => call.status === 409);
    expect(refusals.length, "idle browser A was refused by the actual room").toBeGreaterThan(0);
    for (const call of refusals) {
      expect(call).toMatchObject({state: "away", automatic: true, idle_minutes: 5, error: "active_elsewhere"});
      expect(call.retry_after_ms).toBeGreaterThan(0);
      expect(call.retry_after_ms).toBeLessThanOrEqual(idle);
    }
    const attempts = networkA.calls.filter(call => call.state === "away");
    for (const [index, call] of attempts.entries()) {
      const next = attempts[index + 1];
      if (next && call.retry_after_ms) expect(next.at - call.at, "A must honor the room's retry deadline").toBeGreaterThanOrEqual(call.retry_after_ms);
    }
    await expect.poll(observer.status, {timeout: Math.max(1, lastInput + 6 * minute - Date.now())}).toMatchObject({state: "away", automatic: true});
    const away = await observer.status();
    awayAt = Date.parse(away!.updated_at);
    expect(awayAt - lastInput).toBeGreaterThanOrEqual(idle);
    expect(awayAt - lastInput).toBeLessThanOrEqual(6 * minute);
    await expect(statusButton(a)).toHaveAttribute("data-status", "away");
    await expect(statusButton(b)).toHaveAttribute("data-status", "away");
    await expect.poll(() => observer?.events.length).toBe(activeEvents + 1);

    returnAt = Date.now();
    await composer(a).press("b", {timeout: 1000});
    await expect(statusButton(a)).toHaveAttribute("data-status", "available", {timeout: Math.max(1, returnAt + 1000 - Date.now())});
    const available = await observer.status();
    expect(available).toMatchObject({state: "available", automatic: false});
    await expect.poll(() => networkA.activityAdmissions.some(call => call.at >= returnAt && call.status === 204),
      {message: "the room admits A's activity after return input"}).toBe(true);
    expect(Date.parse(available!.updated_at) - returnAt).toBeLessThanOrEqual(1000);
    await expect(statusButton(b)).toHaveAttribute("data-status", "available");
    await expect.poll(() => observer?.events.length).toBe(activeEvents + 2);
    expect(observer.isOpen()).toBe(true);
    expect(networkA.calls.filter(call => call.at >= returnAt && call.state === "available"),
      "A leaves the status restoration to the room").toEqual([]);
  } finally {
    await info.attach("away-across-devices-journey.json", {
      body: JSON.stringify({inputs, networkA, networkB, awayAt, returnAt, memberUpdates: observer?.events, liveStatuses: observer?.liveStates}, null, 2),
      contentType: "application/json",
    });
    try { await observer?.close(); } finally { await Promise.all([deviceA.close(), deviceB.close()]); }
  }
});

test("restart arm the real room refuses early Away from a browser that was idle before restart", async ({page}, info) => {
  test.setTimeout(120_000);
  const network = observe(page);
  await page.clock.install();
  await pair(page);
  await selectFiveMinutes(page, network);
  // Let the trailing activity report finish before the restart. Advance only
  // the browser clock afterward. The room's new and old deadlines differ by
  // the real 12-second gap, so leftover activity cannot make this pass.
  await expect.poll(() => network.activity.length, {timeout: 65_000, intervals: [1000]}).toBe(2);
  await sleep(12_000);
  const reportsBefore = network.activity.length;
  room.stopRoom();
  expect(room.status().reachable).toBe(false);
  await expect(page.locator(".connection")).not.toHaveAttribute("data-state", "connected");
  const restartingAt = Date.now();
  room.startRoom();
  const startedBy = Date.now();
  await connected(page);
  await page.clock.fastForward(idle);
  await expect.poll(() => network.calls.find(call => call.status === 409 && call.error === "active_elsewhere")).toBeDefined();
  const refusal = network.calls.find(call => call.status === 409)!;
  expect(refusal).toMatchObject({state: "away", automatic: true, idle_minutes: 5});
  expect(refusal.retry_after_ms).toBeGreaterThan(0);
  const deadline = refusal.at + refusal.retry_after_ms!;
  // Allow a network scheduling margin for using the browser's send timestamp.
  expect(deadline).toBeGreaterThanOrEqual(restartingAt + idle - 1000);
  expect(deadline).toBeLessThanOrEqual(startedBy + idle + 1000);
  expect(network.activity, "no post-restart activity reset the room clock").toHaveLength(reportsBefore);
  await expect(statusButton(page)).toHaveAttribute("data-status", "available");
  await info.attach("away-across-devices-restart.json", {body: JSON.stringify({restartingAt, startedBy, network}, null, 2), contentType: "application/json"});
});
