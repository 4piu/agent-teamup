import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {receiptList, receiptsTrigger} from "./message-actions";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const key = 'teamup.webui.v1:["prj_browser_test","/test-launch/","show-read-receipts"]';
const at = "2026-10-13T20:00:00Z";
const id = "msg_receipt_preference";
const row = (page: Page) => page.locator(`[data-message-id="${id}"]`);
async function load(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
}
async function settings(page: Page) {
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  return page.getByRole("dialog", {name: "Settings", exact: true});
}
async function setDisplay(page: Page, show: boolean) {
  const panel = await settings(page);
  await panel.getByRole("checkbox", {name: "Show read and seen receipts", exact: true}).setChecked(show);
  await panel.getByRole("button", {name: "Close", exact: true}).click();
}
test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await request.post(`${mock}/test/append-message`, {data: {id, accepted_sequence: 81,
    sender_member_id: "human_self", channel_id: "chn_global", recipient_member_ids: ["mem_codex", "mem_claude", "human_peer"],
    content: {format: "text/plain", text: "Display preference fixture"}, priority: "normal", reply_to_message_id: null, created_at: at,
    read_state: [{member_id: "mem_codex", state: "acknowledged", acknowledged_at: at},
      {member_id: "mem_claude", state: "unread", seen_at: at},
      {member_id: "human_peer", state: "closed", closed_reason: "recipient_dismissed", closed_at: at}]}});
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("receipts default on, hide locally across reload, and leave failure warnings visible", async ({page}) => {
  await load(page);
  await expect(receiptsTrigger(row(page))).toHaveCount(1);
  await expect(receiptsTrigger(row(page))).toHaveAttribute("aria-label", "Seen by 2; show who");
  const list = await receiptList(page, row(page));
  await expect(list.locator("li").filter({hasText: "Codex"})).toContainText("Read");
  await expect(list.locator("li").filter({hasText: "Claude"})).toContainText("Seen");
  await page.keyboard.press("Escape");
  const panel = await settings(page);
  await expect(panel.getByRole("checkbox", {name: "Show read and seen receipts", exact: true})).toBeChecked();
  await panel.getByRole("checkbox", {name: "Show read and seen receipts", exact: true}).uncheck();
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await expect(receiptsTrigger(row(page))).toHaveCount(0);
  await expect(row(page).locator(".read-closed")).toHaveText("⚠ Reviewer: recipient dismissed");
  expect(await page.evaluate((key) => localStorage.getItem(key), key)).toBe("false");
  await page.reload();
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await expect(receiptsTrigger(row(page))).toHaveCount(0);
  await expect(row(page).locator(".read-closed")).toHaveText("⚠ Reviewer: recipient dismissed");
  await setDisplay(page, true);
  await expect(receiptsTrigger(row(page))).toHaveAttribute("aria-label", "Seen by 2; show who");
});

test("hidden receipts still refetch live read state and show the current readers when re-enabled", async ({page, request}) => {
  await load(page);
  await setDisplay(page, false);
  const refreshed = page.waitForResponse((response) => response.url().endsWith(`/api/v1/messages/${id}`));
  await request.post(`${mock}/test/update-read-state`, {data: {id, read_state: [
    {member_id: "mem_codex", state: "acknowledged", acknowledged_at: at},
    {member_id: "mem_claude", state: "acknowledged", seen_at: at, acknowledged_at: at},
    {member_id: "human_peer", state: "closed", closed_reason: "recipient_dismissed", closed_at: at}]}});
  await refreshed;
  await expect(receiptsTrigger(row(page))).toHaveCount(0);
  await setDisplay(page, true);
  // Both recipients have now read it: the trigger counts two, and the list says Read for Claude, not Seen.
  await expect(receiptsTrigger(row(page))).toHaveAttribute("aria-label", "Seen by 2; show who");
  const list = await receiptList(page, row(page));
  await expect(list.locator("li").filter({hasText: "Claude"})).toContainText("Read");
  await expect(list.locator("li").filter({hasText: "Claude"})).not.toContainText("Seen");
});

test("presentation still acknowledges an unread message when receipts are hidden", async ({page, request}) => {
  await page.addInitScript((key) => localStorage.setItem(key, "false"), key);
  await load(page);
  await expect.poll(async () => (await (await request.get(`${mock}/test/mailbox-calls`)).json())
    .some((call: {path: string; ids?: string[]}) => call.path.endsWith("/inbox:acknowledge") && call.ids?.includes("msg_079"))).toBe(true);
  await expect(receiptsTrigger(row(page))).toHaveCount(0);
  await expect(row(page).locator(".read-closed")).toBeVisible();
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the receipts preference is accessible and fits in ${colorScheme}`, async ({page}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await load(page);
    const panel = await settings(page);
    const choice = panel.getByRole("checkbox", {name: "Show read and seen receipts", exact: true});
    await choice.focus();
    await page.keyboard.press("Space");
    await expect(choice).not.toBeChecked();
    expect(await panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    expect((await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await page.screenshot({path: testInfo.outputPath(`receipt-settings-${colorScheme}.png`)});
  });
}

test("the receipts open in a popover on desktop and a sheet on a phone, and Escape returns to the trigger", async ({page}, testInfo) => {
  await load(page);
  const trigger = receiptsTrigger(row(page));
  await trigger.click();
  if (testInfo.project.name === "phone") {
    const sheet = page.getByRole("dialog", {name: "Seen by", exact: true});
    await expect(sheet).toBeVisible();
    await expect(sheet.locator(".receipt-list li")).toHaveCount(2);
  } else {
    const popover = page.getByRole("dialog", {name: "Who has seen this message", exact: true});
    await expect(popover).toBeVisible();
    await expect(popover.locator(".receipt-list li")).toHaveCount(2);
  }
  await page.keyboard.press("Escape");
  await expect(page.locator(".receipt-list:visible")).toHaveCount(0);
  await expect(trigger).toBeFocused();
});
