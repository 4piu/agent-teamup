import {readToLatest} from "./readscroll-test-setup";
import {settleSeen} from "./seen-helpers";
import {createHash} from "node:crypto";
import {expect, test} from "./csp-test";
import {conversationRows, expectWindowCount, windowCount} from "./conversation-window";
import {openPaired} from "./auth-helpers";

// P7 A6.4 and A9.2: stream loss has one notice; it recovers automatically.
const streamLossText = "Lost the live connection. Reconnecting…";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? "4179"}`;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});

// P7 A26 replaces the seven manual-live-Retry cases; ordinary-read Retry below stays.
async function recoveryPage(page: import("@playwright/test").Page) {
  // 6924946: initial Seen events advance the resume cursor; observe them before opening.
  const seenPending = new Set<import("@playwright/test").Request>();
  let seenStarted = 0, seenFinished = 0;
  page.on("request", request => {if (new URL(request.url()).pathname.endsWith("/inbox:seen")) {seenPending.add(request); seenStarted++;}});
  page.on("requestfinished", request => {if (seenPending.delete(request)) seenFinished++;});
  page.on("requestfailed", request => seenPending.delete(request));
  await openPaired(page);
  await expect(page.locator(".connection"), "setup: stream opened before loss").toHaveAttribute("data-state", "connected");
  await readToLatest(page); // R-2: the demo opens at its first unread; reading to the latest produces the initial Seen this set-up observes
  await settleSeen(page);
  const attempts: Array<{at: number; cursor: string | null}> = [];
  const active = new Set<import("@playwright/test").Request>();
  let maximum = 0;
  const counts = {snapshot: 0, history: 0, probe: 0};
  page.on("request", request => {
    const url = new URL(request.url());
    if (url.pathname.endsWith("/api/v1/events")) {
      attempts.push({at: Date.now(), cursor: url.searchParams.get("after_sequence")});
      active.add(request); maximum = Math.max(maximum, active.size);
    }
    if (url.pathname.endsWith("/api/v1/snapshot")) counts.snapshot++;
    if (url.pathname.endsWith("/api/v1/messages") && url.searchParams.has("channel_id")) counts.history++;
    if (url.pathname.endsWith("/api/v1/room/instructions")) counts.probe++;
  });
  page.on("requestfinished", request => active.delete(request));
  page.on("requestfailed", request => active.delete(request));
  await expect.poll(() => seenFinished > 0 && seenPending.size === 0, {message: "setup: initial Seen completed before cursor capture"}).toBe(true);
  const seenAtCursor = seenStarted;
  const snapshot = await (await page.request.get(`${mock}/test/snapshot`)).json();
  return {attempts, counts, cursor: String(snapshot.through_sequence), maximum: () => maximum,
    assertSeenSettled: () => expect(seenStarted, "no Seen starts after cursor capture").toBe(seenAtCursor)};
}
async function drop(page: import("@playwright/test").Page, duplicate = false) {
  const at = Date.now();
  await page.request.post(`${mock}/test/recovery`, {data: {drop: true, quiet: true, duplicate}});
  await expect(page.getByText(streamLossText, {exact: true})).toBeVisible({timeout: Math.max(1, at + 1000 - Date.now())});
  await expect(page.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
  return at;
}
async function recovered(page: import("@playwright/test").Page) {
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 11_000});
  await expect(page.getByText(streamLossText, {exact: true})).toHaveCount(0);
  await expect(page.getByText(/Connected(?: again)?/, {exact: true})).toHaveCount(0);
}
function resumeOnly(log: Awaited<ReturnType<typeof recoveryPage>>) {
  log.assertSeenSettled();
  expect(log.attempts.length).toBeGreaterThan(0);
  expect(log.attempts.every(attempt => attempt.cursor === log.cursor)).toBe(true);
  test.info().annotations.push({type:"recovery requests",description:JSON.stringify({attempts:log.attempts,counts:log.counts})});
  expect(log.maximum(), "A26: no overlapping reconnect requests").toBe(1);
}
test("C-2 A26: automatic recovery completes on quiet stream headers without a snapshot frame", async ({page}) => {
  const log = await recoveryPage(page);
  await drop(page); await recovered(page);
  resumeOnly(log);
});
for (const arm of ["snapshot", "history"] as const) {
  test(`C-3 ${arm} A26: cursor replay keeps every old item and adds new items exactly once`, async ({page}) => {
    const log = await recoveryPage(page);
    const beforeCount = await windowCount(page);
    const old = (await conversationRows(page).evaluateAll(nodes => nodes.map(n => ({id: n.getAttribute("data-message-id"), text: n.querySelector(".message-content")?.textContent ?? ""})))).slice(-3);
    expect(old.length, "setup: populated history").toBeGreaterThan(0);
    let release!: () => void; const held = new Promise<void>(resolve => {release = resolve;});
    let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/events"), async route => {intercepted++; await held; await route.continue();}, {times: 1});
    try {
      await drop(page, arm === "history");
      await expect.poll(() => log.attempts.length).toBe(1);
    await expect.poll(() => intercepted).toBe(1);
      const snapshot = await (await page.request.get(`${mock}/test/snapshot`)).json();
      for (let index = 1; index <= 2; index++) {
        const id = `msg_a26_${arm}_${index}`;
        const response = await page.request.post(`${mock}/test/append-message`, {data: {id, accepted_sequence: snapshot.through_sequence + index,
          sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["human_self"], priority: "normal",
          content: {format: "text/plain", text: `A26 ${arm} new ${index}`}, created_at: new Date().toISOString(), read_state: [], attachments: []}});
        expect(response.ok()).toBe(true);
      }
      release(); await recovered(page);
      for (let index = 1; index <= 2; index++) {
        const row = page.locator(`[data-message-id="msg_a26_${arm}_${index}"]`);
        await expect(row).toHaveCount(1); await expect(row).toContainText(`A26 ${arm} new ${index}`);
      }
      await expectWindowCount(page, beforeCount + 2);
      for (const row of old) {const item=page.locator(`[data-message-id="${row.id}"]`);await expect(item).toHaveCount(1);await expect(item.locator(".message-content")).toHaveText(row.text);}
      // Mounted rows are a view over the preserved window; they still have unique identities and end with both replayed arrivals.
      const ids = await conversationRows(page).evaluateAll(nodes => nodes.map(n => n.getAttribute("data-message-id")));
      expect(new Set(ids).size).toBe(ids.length);
      expect(ids.slice(-2)).toEqual([`msg_a26_${arm}_1`, `msg_a26_${arm}_2`]);
      resumeOnly(log);
    } finally {release();}
  });
}
test("C-3 pre-open A26: eight serial attempts follow P3 backoff through its 10 s cap with one probe each", async ({page}, info) => {
  test.setTimeout(60_000);
  const log = await recoveryPage(page);
  const failures: number[] = [];
  let remaining = 7;
  await page.route(url => url.pathname.endsWith("/api/v1/events"), async route => {
    if (remaining-- > 0) {failures.push(Date.now()); await route.abort("failed");} else await route.continue();
  });
  const lost = await drop(page);
  await expect.poll(() => failures.length, {timeout:45000}).toBe(7);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 45_000});
  await recovered(page); resumeOnly(log);
  expect(log.attempts, "eight attempts exercise every required P3 backoff interval").toHaveLength(8);
  expect(log.counts.probe, "P3 probes each of the seven failed attempts").toBe(7);
  const delays = [250, 500, 1000, 2000, 4000, 8000, 10000, 10000];
  const intervals = log.attempts.map((attempt, i) => attempt.at - (i === 0 ? lost : failures[i - 1]));
  for (let i = 0; i < intervals.length; i++) {
    expect(intervals[i], `attempt ${i + 1} not before P3 delay minus clock/scheduling tolerance`).toBeGreaterThanOrEqual(delays[i] - 40);
    expect(intervals[i], `attempt ${i + 1} occurs by configured backoff + 1 s`).toBeLessThanOrEqual(delays[i] + 1000);
  }
  await info.attach("a26-backoff.json", {body: JSON.stringify({lost, attempts: log.attempts, failure_times: failures, expected_delays: delays, observed_intervals: intervals, counts: log.counts}), contentType: "application/json"});
});
for (const repeated of [false, true]) {
  test(`C-7 ${repeated ? "rapid repeated loss/restore" : "one loss"} A26: one attempt owns recovery while scrolled back`, async ({page}, info) => {
    const log = await recoveryPage(page);
    const scroller = page.locator("#message-scroller");
    expect(await scroller.evaluate(node => node.scrollHeight > node.clientHeight), "setup: populated history actually scrolls").toBe(true);
    await scroller.evaluate(node => {node.scrollTop = 0;});
    await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
    const position = () => scroller.evaluate(node => {
      const row = node.querySelector("li[data-message-id]")!;
      return {top: node.scrollTop, first: row.getAttribute("data-message-id"), offset: row.getBoundingClientRect().top - node.getBoundingClientRect().top};
    });
    const before = await position();
    expect(before.top, "setup: reader is scrolled to the top, away from the newest messages").toBe(0);
    const rounds = repeated ? 3 : 1;
    for (let round = 0; round < rounds; round++) {
      let release!: () => void; const held = new Promise<void>(resolve => {release = resolve;});
      let intercepted = 0;
      await page.route(url => url.pathname.endsWith("/api/v1/events"), async route => {intercepted++; await held; await route.continue();}, {times: 1});
      try {
        await drop(page); await expect.poll(() => log.attempts.length).toBe(round + 1);
        await expect.poll(() => intercepted).toBe(1);
        if (repeated) for (let n = 0; n < 3; n++) await page.request.post(`${mock}/test/recovery`, {data: {drop: true, quiet: true}});
        // Longer than the first two P3 delays: a pending attempt must not spawn another timer's request.
        await page.waitForTimeout(1100);
        expect(log.attempts).toHaveLength(round + 1); expect(log.maximum()).toBe(1);
        release(); await recovered(page);
        const after = await position();
        expect(after.top, "C-7: recovery keeps the reader scrolled back").toBe(0);
        expect(after.first).toBe(before.first);
        expect(Math.abs(after.offset - before.offset), "C-7: same first-row anchor relative to the scroller").toBeLessThanOrEqual(1);
        await info.attach(`c7-scroll-round-${round + 1}.json`, {body: JSON.stringify({before, after, counts: log.counts, attempts: log.attempts.length, maximum_in_flight: log.maximum()}), contentType: "application/json"});
      } finally {release();}
    }
    resumeOnly(log);
  });
}

test("C-9: a held limits read shows loading and disables an attachment send until the limits arrive", async ({page}) => {
  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  await page.route(url => /\/api\/v1\/config$/.test(url.pathname), async route => { await held; await route.continue(); });
  await openPaired(page);
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "held.txt", mimeType: "text/plain", buffer: Buffer.from("held")});
  await expect(page.getByText("Checking file limits…", {exact: true})).toBeVisible();
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
  release();
  await expect(page.getByText("Checking file limits…", {exact: true})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
});

test("C-10: a failed limits read exposes a clean explicit Retry without an automatic loop", async ({page}) => {
  let reads = 0;
  await page.route(url => /\/api\/v1\/config$/.test(url.pathname), async route => {
    reads++;
    await route.fulfill({status: 503, contentType: "application/json", body: JSON.stringify({error: {code: "fixture_secret", message: "raw cause must stay hidden"}})});
  });
  await openPaired(page);
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "retry.txt", mimeType: "text/plain", buffer: Buffer.from("retry")});
  const alert = page.getByRole("alert").filter({hasText: "Couldn't check file limits."});
  await expect(alert).toBeVisible();
  await expect(page.locator("body")).not.toContainText("raw cause must stay hidden");
  const beforeRetry = reads;
  await alert.getByRole("button", {name: "Retry", exact: true}).click();
  await expect.poll(() => reads).toBeGreaterThan(beforeRetry);
  await expect(alert).toBeVisible();
  const afterRetry = reads;
  await page.waitForTimeout(500);
  expect(reads, "failed limits wait for another explicit Retry").toBe(afterRetry);
});

for (const limits of ["loading", "failed"] as const) {
  test(`C-12: a message without attachments sends while limits are ${limits}`, async ({page, request}) => {
    let release: (() => void) | undefined;
    const held = new Promise<void>(resolve => { release = resolve; });
    await page.route(url => /\/api\/v1\/config$/.test(url.pathname), route => limits === "loading" ? held.then(() => route.continue()) : route.abort("failed"), {times: 1});
    await openPaired(page);
    await page.getByRole("textbox", {name: "Message", exact: true}).fill(`No attachment, limits ${limits}`);
    await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
    await page.getByRole("button", {name: "Send message", exact: true}).click();
    await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe(`No attachment, limits ${limits}`);
    release?.();
  });
}

test("A26 pending recovery: one loss notice appears within 1 s, stays while pending and clears on open", async ({page}) => {
  const log = await recoveryPage(page);
  let release!: () => void; const held = new Promise<void>(resolve => {release = resolve;});
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/events"), async route => {intercepted++; await held; await route.continue();}, {times: 1});
  try {
    await drop(page); await expect.poll(() => log.attempts.length).toBe(1);
    await expect.poll(() => intercepted).toBe(1);
    await page.waitForTimeout(1100); await expect(page.getByText(streamLossText, {exact: true})).toBeVisible();
    expect(log.attempts).toHaveLength(1); release(); await recovered(page); resumeOnly(log);
  } finally {release();}
});

// P7 R-41 keeps the attachment property but forbids sending during loss.
test("R-41: attachment limits load during loss and the file sends after reconnecting", async ({page, request}) => {
  await request.post(`${mock}/test/attachments`, {data: {limits: {max_message_bytes: 16384, max_attachment_bytes: 5, max_message_attachments: 1}}});
  let streamFailed = true, intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/events"), route => {if(streamFailed){intercepted++;return route.abort("failed");}return route.continue();});
  const configRead = page.waitForResponse(r => new URL(r.url()).pathname.endsWith("/api/v1/config") && r.status() === 200);
  await openPaired(page);
  const config = await (await configRead).json();
  await expect.poll(() => intercepted).toBeGreaterThan(0);
  expect(config.entries.find((entry: {key: string}) => entry.key === "max_attachment_bytes").running).toBe(5);
  expect(config.entries.find((entry: {key: string}) => entry.key === "max_message_attachments").running).toBe(1);
  await expect(page.getByText(streamLossText, {exact: true})).toBeVisible();
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "proof.log", mimeType: "text/plain", buffer: Buffer.from("proof")});
  await expect(page.getByText("Checking file limits…", {exact: true})).toHaveCount(0);
  const send = page.getByRole("button", {name: "Send message", exact: true});
  await expect(send).toBeDisabled();
  await expect(page.getByText("Not connected. Your message will be ready to send when the connection is back.", {exact: true})).toBeVisible();
  expect((await (await request.get(`${mock}/test/message-attempts`)).json()).admissions).toBe(0);
  streamFailed = false;
  await recovered(page);
  await expect(send).toBeEnabled();
  // Reconnection retains the file and never submits it automatically.
  expect((await (await request.get(`${mock}/test/message-attempts`)).json()).admissions).toBe(0);
  await send.click();
  await expect(page.locator('[data-message-id="msg_upload_1"]')).toContainText("proof.log");
  const result = await (await request.get(`${mock}/test/message-attempts`)).json();
  expect(result.admissions).toBe(1);
  expect(result.attempts).toHaveLength(1);
  expect(result.attempts[0].files).toEqual([{file_name: "proof.log", media_type: "text/plain", size_bytes: 5, sha256: createHash("sha256").update("proof").digest("hex")}]);
});

test("S5 A30: one page shares its lease and ordinary reload keeps the tab ID", async ({page}, info) => {
  // BT-11/BT-13: one events stream, lease renewals, and no retired presence stream.
  // Real room wake/admission coverage lives in ONESTREAM A-2, not this wire fixture.
  await page.clock.install();
  const requests: {url: string; body: unknown}[] = [];
  // Browser requestfinished/requestfailed does not reliably retire an SSE on reload.
  // Observe open server responses instead of treating a request history as concurrency.
  const activeEvents = async () => (await (await page.request.get(`${mock}/test/event-streams`)).json()).urls as string[];
  const aliveResponses: {status:number; body:unknown; renewAfter:number}[] = [];
  let presenceRequests = 0;
  page.on("response", async response => {
    if (new URL(response.url()).pathname.endsWith("browser-session:alive")) {
      const answer = await response.json();
      aliveResponses.push({status:response.status(), body:response.request().postDataJSON(), renewAfter:answer.renew_after_ms});
    }
  });
  page.on("request", request => {
    if (request.url().includes("browser-presence")) presenceRequests++;
    if (/browser-presence|api\/v1\/events|browser-session:alive/.test(request.url())) {
      requests.push({url: request.url(), body: request.postData() ? request.postDataJSON() : null});
    }
  });
  await openPaired(page);
  await expect.poll(() => requests.filter(item => item.url.includes("browser-session:alive")).length).toBeGreaterThan(0);
  await expect.poll(() => requests.filter(item => item.url.includes("api/v1/events")).length).toBeGreaterThan(0);
  const firstEvents = requests.find(item => item.url.includes("api/v1/events"));
  const firstAlive = requests.find(item => item.url.includes("browser-session:alive"));
  const tab = new URL(firstEvents!.url).searchParams.get("tab");
  expect(tab).toMatch(/^[0-9a-f]{32}$/);
  expect(firstAlive!.body).toMatchObject({tab});

  const firstLoadID = new URL(firstEvents!.url).searchParams.get("load");
  await expect.poll(() => aliveResponses.length).toBe(1);
  expect(aliveResponses[0]).toEqual({status:200, body:{tab,load:firstLoadID}, renewAfter:30000});
  await expect.poll(activeEvents).toEqual([new URL(firstEvents!.url).pathname+new URL(firstEvents!.url).search]);
  await page.clock.fastForward(aliveResponses[0].renewAfter);
  await expect.poll(() => aliveResponses.length).toBe(2);
  expect(aliveResponses[1]).toEqual(aliveResponses[0]);
  await expect.poll(activeEvents).toEqual([new URL(firstEvents!.url).pathname+new URL(firstEvents!.url).search]);
  expect(presenceRequests).toBe(0);
  requests.length = 0;
  await page.reload();
  await expect.poll(() => requests.filter(item => item.url.includes("browser-session:alive")).length).toBeGreaterThan(0);
  await expect.poll(() => requests.filter(item => item.url.includes("api/v1/events")).length).toBeGreaterThan(0);
  const reloaded = new URL(requests.find(item => item.url.includes("api/v1/events"))!.url).searchParams.get("tab");
  expect(reloaded).toMatch(/^[0-9a-f]{32}$/);
  const reloadEvents = requests.find(item => item.url.includes("api/v1/events"))!;
  const reloadAlive = requests.find(item => item.url.includes("browser-session:alive"))!;
  await info.attach("s5-tab-lifetime.json", {body: JSON.stringify({first_tab: tab, reloaded_tab: reloaded,
    first_events_load: new URL(firstEvents!.url).searchParams.get("load"), reloaded_events_load: new URL(reloadEvents.url).searchParams.get("load"),
    first_alive: firstAlive!.body, reload_alive: reloadAlive.body}), contentType: "application/json"});
  // A30 is checked first: the old page must fail for recreating the tab ID.
  expect(reloaded, "A30 ordinary reload retains the same sessionStorage tab ID").toBe(tab);
  // A31 preserves the separate per-load lifetime and exact lease body shape.
  const firstLoad = new URL(firstEvents!.url).searchParams.get("load");
  const reloadLoad = new URL(reloadEvents.url).searchParams.get("load");
  expect(firstLoad).toMatch(/^[0-9a-f]{32}$/);
  expect(reloadLoad).toMatch(/^[0-9a-f]{32}$/);
  expect(reloadLoad).not.toBe(firstLoad);
  expect(firstAlive!.body).toEqual({tab, load: firstLoad});
  expect(reloadAlive.body).toEqual({tab, load: reloadLoad});
  await expect.poll(() => aliveResponses.length).toBe(3);
  expect(aliveResponses[2]).toEqual({status:200, body:{tab,load:reloadLoad}, renewAfter:30000});
  await expect.poll(activeEvents).toEqual([new URL(reloadEvents.url).pathname+new URL(reloadEvents.url).search]);
  await page.clock.fastForward(aliveResponses[2].renewAfter);
  await expect.poll(() => aliveResponses.length).toBe(4);
  expect(aliveResponses[3]).toEqual(aliveResponses[2]);
  await expect.poll(activeEvents).toEqual([new URL(reloadEvents.url).pathname+new URL(reloadEvents.url).search]);
  expect(presenceRequests, "BT-11: no presence request on either load or renewal").toBe(0);
  await info.attach("s5-lease-renewals.json", {body:JSON.stringify({aliveResponses,presenceRequests,activeStreams:await activeEvents()}),contentType:"application/json"});
});
