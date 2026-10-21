import {expect, test} from "@playwright/test";
import {openPaired} from "./auth-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? "4179"}`;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});

test("a user retry is visible while its snapshot is pending", async ({page}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.route("**/api/v1/events?*", (route) => route.abort("failed"));
  await page.reload();
  await expect(page.getByText("Disconnected.", {exact: true})).toBeVisible();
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
  await expect(page.getByText("Disconnected.", {exact: true})).toBeVisible();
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
