import {setChoiceByHit} from "./choice-hit";
import {openSettings as openRoomSettings} from "./phone-controls";
import {readMessageEnd} from "./seen-helpers";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Page} from "./csp-test";
import {receiptList, receiptsTrigger} from "./message-actions";
import {dismissedReceiptMember, p5Receipt, unseenDemoMessage} from "./p5-receipt-fixture";
import {reachMessage, useDemoHistory} from "./conversation-window";
import {batchReadsMessage} from "./message-batch-route";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const key = 'teamup.webui.v1:["prj_browser_test","/test-launch/","show-read-receipts"]';
const at = "2026-10-13T20:00:00Z";
const id = "msg_receipt_preference";
const row = (page: Page) => page.locator(`[data-message-id="${id}"]`);
async function load(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await reachMessage(page, id);
}
async function settings(page: Page) {
  await openRoomSettings(page);
  return page.getByRole("dialog", {name: "Settings", exact: true});
}
async function setDisplay(page: Page, show: boolean) {
  const panel = await settings(page);
  await setChoiceByHit(panel.getByRole("checkbox", {name: "Show receipts", exact: true}), show);
  await panel.getByRole("button", {name: "Close", exact: true}).click();
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await useDemoHistory(request, ["msg_079"]);
  await request.post(`${mock}/test/append-message`, {data: {id, accepted_sequence: 81,
    sender_member_id: "human_self", channel_id: "chn_global", recipient_member_ids: ["mem_codex", "mem_claude", "human_peer"],
    content: {format: "text/plain", text: "Display preference fixture"}, priority: "normal", reply_to_message_id: null, created_at: at,
    read_state: [p5Receipt("mem_codex", at), p5Receipt("mem_claude", at), p5Receipt("human_peer")]}});
  // P5 R-14: membership, fetched independently of the active-only snapshot.
  await dismissedReceiptMember(page, request, "human_peer");
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("receipts default on, hide locally across reload, and leave failure warnings visible", async ({page}) => {
  await load(page);
  await expect(receiptsTrigger(row(page))).toHaveCount(1);
  await expect(receiptsTrigger(row(page))).toHaveAttribute("aria-label", "Seen by 2; show who");
  const list = await receiptList(page, row(page));
  // P5 R-22/R-35: first presentation is Seen; Read/acknowledged is removed.
  await expect(list.locator("li").filter({hasText: "Codex"})).toContainText("Seen");
  await expect(list.locator("li").filter({hasText: "Claude"})).toContainText("Seen");
  await page.keyboard.press("Escape");
  const panel = await settings(page);
  await expect(panel.getByRole("checkbox", {name: "Show receipts", exact: true})).toBeChecked();
  await setChoiceByHit(panel.getByRole("checkbox", {name: "Show receipts", exact: true}), false);
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await expect(receiptsTrigger(row(page))).toHaveCount(0);
  await expect(row(page).locator(".read-closed")).toHaveText("Reviewer: Removed");
  expect(await page.evaluate((key) => localStorage.getItem(key), key)).toBe("false");
  await page.reload();
  await expectPageConnected(page);
  await reachMessage(page, id);
  await expect(receiptsTrigger(row(page))).toHaveCount(0);
  await expect(row(page).locator(".read-closed")).toHaveText("Reviewer: Removed");
  await setDisplay(page, true);
  await expect(receiptsTrigger(row(page))).toHaveAttribute("aria-label", "Seen by 2; show who");
});

test("hidden receipts still refetch live read state and show the current readers when re-enabled", async ({page, request}) => {
  // Start Claude unseen so the later update adds a first Seen fact rather
  // than trying to change an immutable first-presentation time (R-35).
  await request.post(`${mock}/test/update-read-state`, {data: {id, read_state: [
    p5Receipt("mem_codex", at), p5Receipt("mem_claude"), p5Receipt("human_peer")]}});
  await load(page);
  await expect(receiptsTrigger(row(page))).toHaveAttribute("aria-label", "Seen by Codex 01a0b89d; show who");
  await setDisplay(page, false);
  // Match the exact API path, preserving legitimate tab/load query metadata.
  const refreshed = page.waitForResponse(response => response.request().method() === "GET" && batchReadsMessage(new URL(response.url()), id));
  await request.post(`${mock}/test/update-read-state`, {data: {id, read_state: [
    p5Receipt("mem_codex", at), p5Receipt("mem_claude", "2026-10-13T20:01:00Z"), p5Receipt("human_peer")]}});
  await refreshed;
  await expect(receiptsTrigger(row(page))).toHaveCount(0);
  await setDisplay(page, true);
  // R-22/R-35: both remain Seen; the hidden view must fetch the current time.
  await expect(receiptsTrigger(row(page))).toHaveAttribute("aria-label", "Seen by 2; show who");
  const list = await receiptList(page, row(page));
  await expect(list.locator("li").filter({hasText: "Claude"})).toContainText("Seen");
  await expect(list.locator("li").filter({hasText: "Claude"}).locator("time")).toHaveAttribute("datetime", new Date("2026-10-13T20:01:00Z").toISOString());
});

test("presentation still marks an unseen message Seen when receipts are hidden", async ({page, request}) => {
  await page.addInitScript((key) => localStorage.setItem(key, "false"), key);
  await unseenDemoMessage(request);
  await load(page);
  await readMessageEnd(page, page.locator('#message-scroller li[data-message-id="msg_079"]'));
  await expect.poll(async () => (await (await request.get(`${mock}/test/mailbox-calls`)).json())
    .some((call: {path: string; ids?: string[]}) => call.path.endsWith("/inbox:seen") && call.ids?.includes("msg_079"))).toBe(true);
  await expect(receiptsTrigger(row(page))).toHaveCount(0);
  await expect(row(page).locator(".read-closed")).toBeVisible();
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the receipts preference is accessible and fits in ${colorScheme}`, async ({page}, testInfo) => {
    await page.emulateMedia({colorScheme});
    await load(page);
    const panel = await settings(page);
    const choice = panel.getByRole("checkbox", {name: "Show receipts", exact: true});
    await choice.focus();
    await page.keyboard.press("Space");
    await expect(choice).not.toBeChecked();
    expect(await panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);

  });
}

test("the receipts open in a popover on desktop and a sheet on a phone, and Escape returns to the trigger", async ({page}, testInfo) => {
  await load(page);
  const trigger = receiptsTrigger(row(page));
  await trigger.click();
  if (testInfo.project.name === "phone") {
    const sheet = page.getByRole("dialog", {name: "Seen by", exact: true});
    await expect(sheet).toBeVisible();
    await expect(sheet.locator(".receipt-list li")).toHaveCount(3);
  } else {
    const popover = page.getByRole("dialog", {name: "Who has seen this message", exact: true});
    await expect(popover).toBeVisible();
    await expect(popover.locator(".receipt-list li")).toHaveCount(3);
  }
  await page.keyboard.press("Escape");
  await expect(page.locator(".receipt-list:visible")).toHaveCount(0);
  await expect(trigger).toBeFocused();
});
