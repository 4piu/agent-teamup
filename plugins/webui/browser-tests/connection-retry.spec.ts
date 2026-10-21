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
