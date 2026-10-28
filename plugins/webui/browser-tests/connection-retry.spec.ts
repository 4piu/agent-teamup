import {expect, test} from "@playwright/test";
import {openPaired} from "./auth-helpers";

// P7 A6.4 and A9.2: stream loss has one notice; it recovers automatically.
const streamLossText = "Lost the live connection. Reconnecting…";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? "4179"}`;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});

async function forceDisconnected(page: import("@playwright/test").Page) {
  let reconnect = false;
  const fail = (route: import("@playwright/test").Route) => reconnect ? route.continue() : route.abort("failed");
  await page.route("**/api/v1/events?*", fail);
  await openPaired(page);
  await expect(page.getByText(streamLossText, {exact: true})).toBeVisible();
  return () => { reconnect = true; };
}

test("C-2: Retry completes when the replacement stream opens (P7 A8.1)", async ({page}) => {
  const reconnect = await forceDisconnected(page);
  const requests: string[] = [];
  page.on("request", request => requests.push(new URL(request.url()).pathname));
  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  await page.route("**/api/v1/snapshot", async route => { await held; await route.continue(); }, {times: 1});
  reconnect();
  await page.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(page.getByText("Reconnecting…", {exact: true})).toBeVisible();
  release();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.locator(".ui-notice-stack").getByText("Reconnecting…", {exact: true})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Retrying…", exact: true})).toHaveCount(0);
  expect(requests.filter(path => path.endsWith("/api/v1/snapshot"))).toHaveLength(1);
  expect(requests.filter(path => path.endsWith("/api/v1/events"))).toHaveLength(1);
});

for (const failure of ["snapshot", "history", "pre-snapshot stream"] as const) {
  test(`C-3: ${failure} failure settles the explicit Retry and leaves it available`, async ({page}) => {
    const reconnect = await forceDisconnected(page);
    // A6.4/A9.2 replace the old additional unreachable detail with the sole loss notice.
    await expect(page.getByText(streamLossText, {exact: true})).toBeVisible();
    const pattern = failure === "snapshot" ? "**/api/v1/snapshot" : failure === "history" ? "**/api/v1/messages?*" : "**/api/v1/events?*";
    await page.route(pattern, route => route.abort("failed"), {times: 1});
    reconnect();
    await page.getByRole("button", {name: "Retry", exact: true}).click();
    await expect(page.getByRole("button", {name: "Retry", exact: true})).toBeEnabled();
    await expect(page.getByText(streamLossText, {exact: true})).toBeVisible();
    await expect(page.getByText("Still can't reach the room.", {exact: true})).toBeVisible();
  });
}

for (const clicks of [1, 2] as const) {
  test(`C-7: ${clicks === 1 ? "one click" : "a double click"} owns one snapshot, history and stream request while scrolled back`, async ({page}) => {
    const reconnect = await forceDisconnected(page);
    await page.locator("#message-scroller").evaluate(node => { node.scrollTop = 0; });
    const counts = {snapshot: 0, history: 0, stream: 0};
    page.on("request", request => {
      const url = new URL(request.url());
      if (url.pathname.endsWith("/api/v1/snapshot")) counts.snapshot++;
      if (url.pathname.endsWith("/api/v1/messages") && url.searchParams.has("channel_id")) counts.history++;
      if (url.pathname.endsWith("/api/v1/events")) counts.stream++;
    });
    const retry = page.getByRole("button", {name: "Retry", exact: true});
    reconnect();
    if (clicks === 1) await retry.click();
    else await retry.evaluate((button: HTMLButtonElement) => { button.click(); button.click(); });
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    expect(counts).toEqual({snapshot: 1, history: 1, stream: 1});
  });
}

test("C-9: a held limits read shows loading and disables an attachment send until the limits arrive", async ({page}) => {
  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  await page.route("**/api/v1/config", async route => { await held; await route.continue(); });
  await openPaired(page);
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "held.txt", mimeType: "text/plain", buffer: Buffer.from("held")});
  await expect(page.getByText("Checking file limits…", {exact: true})).toBeVisible();
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeDisabled();
  release();
  await expect(page.getByText("Checking file limits…", {exact: true})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
});

test("C-10: a failed limits read exposes one clean Retry and Retry performs exactly one read", async ({page}) => {
  let reads = 0;
  await page.route("**/api/v1/config", async route => {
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
  await expect.poll(() => reads).toBe(beforeRetry + 1);
  await expect(alert).toBeVisible();
});

for (const limits of ["loading", "failed"] as const) {
  test(`C-12: a message without attachments sends while limits are ${limits}`, async ({page, request}) => {
    let release: (() => void) | undefined;
    const held = new Promise<void>(resolve => { release = resolve; });
    await page.route("**/api/v1/config", route => limits === "loading" ? held.then(() => route.continue()) : route.abort("failed"), {times: 1});
    await openPaired(page);
    await page.getByRole("textbox", {name: "Message", exact: true}).fill(`No attachment, limits ${limits}`);
    await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
    await page.getByRole("button", {name: "Send message", exact: true}).click();
    await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content?.text).toBe(`No attachment, limits ${limits}`);
    release?.();
  });
}

test("a user retry is visible while its snapshot is pending", async ({page}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.route("**/api/v1/events?*", (route) => route.abort("failed"));
  await page.reload();
  await expect(page.getByText(streamLossText, {exact: true})).toBeVisible();
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route("**/api/v1/snapshot", async (route) => { await held; await route.continue(); }, {times: 1});
  await page.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(page.getByText("Reconnecting…", {exact: true})).toBeVisible();
  await expect(page.getByRole("button", {name: "Retrying…", exact: true})).toBeDisabled();
  release();
});

test("attachment limits load and permit a file send even while live events fail", async ({page}) => {
  await page.route("**/api/v1/events?*", (route) => route.abort("failed"));
  await openPaired(page);
  await expect(page.getByText(streamLossText, {exact: true})).toBeVisible();
  await page.getByLabel("Choose attachments", {exact: true}).setInputFiles({name: "proof.log", mimeType: "text/plain", buffer: Buffer.from("proof")});
  await expect(page.getByText("Checking file limits…", {exact: true})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Send message", exact: true})).toBeEnabled();
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect(page.locator('[data-message-id="msg_upload_1"]')).toContainText("proof.log");
});

test("one page generation shares a tab lease and reload creates a new one", async ({page}) => {
  const requests: {url: string; body: unknown}[] = [];
  page.on("request", request => {
    if (/browser-presence|api\/v1\/events|browser-session:alive/.test(request.url())) {
      requests.push({url: request.url(), body: request.postData() ? request.postDataJSON() : null});
    }
  });
  await openPaired(page);
  await expect.poll(() => requests.filter(item => item.url.includes("browser-session:alive")).length).toBeGreaterThan(0);
  await expect.poll(() => requests.filter(item => item.url.includes("api/v1/events")).length).toBeGreaterThan(0);
  const firstPresence = requests.find(item => item.url.includes("browser-presence"));
  const firstEvents = requests.find(item => item.url.includes("api/v1/events"));
  const firstAlive = requests.find(item => item.url.includes("browser-session:alive"));
  const tab = new URL(firstEvents!.url).searchParams.get("tab");
  expect(tab).toMatch(/^[0-9a-f]{32}$/);
  expect(new URL(firstPresence!.url).searchParams.get("tab")).toBe(tab);
  expect(firstAlive!.body).toEqual({tab});

  requests.length = 0;
  await page.reload();
  await expect.poll(() => requests.filter(item => item.url.includes("browser-session:alive")).length).toBeGreaterThan(0);
  await expect.poll(() => requests.filter(item => item.url.includes("api/v1/events")).length).toBeGreaterThan(0);
  const reloaded = new URL(requests.find(item => item.url.includes("api/v1/events"))!.url).searchParams.get("tab");
  expect(reloaded).toMatch(/^[0-9a-f]{32}$/);
  expect(reloaded).not.toBe(tab);
  expect(requests.find(item => item.url.includes("browser-session:alive"))!.body).toEqual({tab: reloaded});
});
