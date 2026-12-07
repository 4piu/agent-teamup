import AxeBuilder from "./axe";
import {expect, test, type Locator, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {clearDefaultRecipients} from "./composer-helpers";
import {openSettings} from "./phone-controls";
import {boundsFindings} from "./bounds";
import {replyReceipt} from "./receipt-fixture";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const fields = 'input:not([type]), input[type="text"], input[type="search"], input[type="number"], input[type="email"], input[type="url"], input[type="password"], textarea, select, [contenteditable="true"]';

test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expectPageConnected(page);
});

const phone = (page: Page) => page.viewportSize()!.width <= 640;
const coarsePointer = (page: Page) => page.evaluate(() => matchMedia("(pointer: coarse)").matches);

function expectWithinPixels(actual: number, expected: number, tolerance: number, label: string) {
  expect(Math.abs(actual - expected), `${label}: ${actual}px is within ${tolerance}px of ${expected}px`).toBeLessThanOrEqual(tolerance);
}

async function visibleFieldMetrics(scope: Locator) {
  return scope.locator(fields).evaluateAll(elements => elements.flatMap(element => {
    const node = element as HTMLElement, style = getComputedStyle(node), box = node.getBoundingClientRect();
    if (style.display === "none" || style.visibility === "hidden" || box.width === 0 || box.height === 0) return [];
    return [{tag: node.tagName.toLowerCase(), name: node.getAttribute("aria-label") ?? node.getAttribute("name") ?? node.id, font: parseFloat(style.fontSize), height: box.height}];
  }));
}

async function expectFieldContract(scope: Locator, isPhone: boolean, surface: string, requireField = true) {
  const metrics = await visibleFieldMetrics(scope);
  if (requireField) expect(metrics.length, `${surface} exposes at least one field`).toBeGreaterThan(0);
  for (const metric of metrics) {
    expect(metric.font, `${surface}: ${metric.tag} ${metric.name} font`).toBe(isPhone ? 16 : 14);
  }
}

async function closeDialog(page: Page, name: string) {
  const dialog = page.getByRole("dialog", {name, exact: true});
  await dialog.getByRole("button", {name: "Close", exact: true}).click();
  await expect(dialog).toHaveCount(0);
}

async function openRecipient(page: Page) {
  await clearDefaultRecipients(page);
  await page.getByRole("button", {name: "Add recipient", exact: true}).click();
  const picker = page.getByRole("dialog", {name: "Add recipient", exact: true});
  await expect(picker).toBeVisible();
  return picker;
}

async function openMention(page: Page) {
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  await box.fill("@O");
  const list = page.getByRole("listbox", {name: "Members to mention", exact: true});
  await expect(list).toBeVisible();
  return list;
}

test("touch fields stay at 16 px without changing desktop controls", async ({page}, info) => {
  const coarse = await coarsePointer(page);
  await expectFieldContract(page.locator("body"), coarse, "main room");

  await openSettings(page);
  const settings = page.getByRole("dialog", {name: "Settings", exact: true});
  await expectFieldContract(settings, coarse, "Settings", false);
  await closeDialog(page, "Settings");

  const picker = await openRecipient(page);
  await expectFieldContract(picker, coarse, "recipient picker");
  await page.keyboard.press("Escape");
  await expect(picker).toHaveCount(0);

  const mention = await openMention(page);
  await expectFieldContract(page.locator(".composer"), coarse, "mention list composer");
  await page.keyboard.press("Escape");
  await expect(mention).toHaveCount(0);

  if (phone(page)) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "New channel", exact: true}).click();
  const channel = page.getByRole("dialog", {name: "New channel", exact: true});
  await expectFieldContract(channel, coarse, "New channel dialog");
  await closeDialog(page, "New channel");

  if (phone(page)) await page.getByRole("button", {name: "Members", exact: true}).click();
  await page.getByRole("button", {name: "Add agent", exact: true}).click();
  await page.getByRole("menuitem", {name: "Create agent", exact: true}).click();
  const agent = page.getByRole("dialog", {name: "Create agent", exact: true});
  await expectFieldContract(agent, coarse, "Create agent dialog");
  await info.attach("field-metrics.json", {body: Buffer.from(JSON.stringify({project: info.project.name, metrics: await visibleFieldMetrics(agent)}, null, 2)), contentType: "application/json"});
});

test("keeps the zoomable viewport contract", async ({page}) => {
  const content = await page.locator('meta[name="viewport"]').getAttribute("content");
  expect(content).toBe("width=device-width, initial-scale=1.0, interactive-widget=resizes-content");
  expect(content).not.toMatch(/maximum-scale|user-scalable\s*=\s*no/i);
});

test("phone recipient and More rows use the compact dimensions", async ({page, request}) => {
  test.skip(!phone(page), "Phone density only");
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const template = snapshot.members.find((member: {id: string}) => member.id === "human_peer");
  const long = {...template, id: "long_recipient", display_name: "A recipient name long enough to require one-line ellipsis on a phone"};
  snapshot.members.push(long); snapshot.live.members.push({...long}); snapshot.through_sequence++;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});

  const picker = await openRecipient(page);
  const search = picker.getByRole("textbox", {name: "Find recipient", exact: true});
  const heading = picker.getByRole("group", {name: "In channel", exact: true}).locator(":scope > p");
  const choice = picker.locator('[data-recipient-id="long_recipient"]');
  await expect(choice).toBeVisible();
  await expect(search).toHaveCSS("font-size", "16px");
  expectWithinPixels((await search.boundingBox())!.height, 40, 1, "recipient search height");
  expectWithinPixels((await heading.boundingBox())!.height, 24, 1, "recipient heading height");
  expectWithinPixels((await choice.boundingBox())!.height, 40, 1, "recipient row height");
  expect((await choice.locator(".member-avatar").boundingBox())!.width).toBeCloseTo(24, 0);
  const recipientName = choice.locator(".recipient-name");
  const recipientHead = recipientName.locator(".ui-truncated-head");
  await expect(recipientName).toHaveCSS("font-size", "14px");
  expect(await recipientHead.evaluate(element => element.scrollWidth > element.clientWidth)).toBe(true);
  await expect(recipientHead).toHaveCSS("text-overflow", "ellipsis");
  expect(await picker.evaluate(element => parseFloat(getComputedStyle(element).paddingTop))).toBe(8);
  await page.keyboard.press("Escape");

  await page.getByRole("button", {name: "More", exact: true}).click();
  const menu = page.getByRole("menu");
  await expect(menu).toBeVisible();
  await page.evaluate(async () => Promise.all(document.getAnimations().map(animation => animation.finished.catch(() => undefined))));
  const items = menu.getByRole("menuitem");
  const reasonItem = menu.locator('.ui-menu-item:has(.ui-menu-detail)');
  await expect(reasonItem, "the unavailable Notifications reason stays on its own line").toHaveCount(1);
  for (const item of await items.all()) {
    const detail = item.locator(".ui-menu-detail");
    const itemBox = (await item.boundingBox())!;
    if (await detail.count()) {
      expect(itemBox.height, "a reason row grows to fit both lines").toBeGreaterThanOrEqual(40);
      const geometry = await item.evaluate(node => {
        const box = node.getBoundingClientRect();
        const label = node.querySelector<HTMLElement>(".ui-menu-label")!.getBoundingClientRect();
        const value = node.querySelector<HTMLElement>(".ui-menu-value")!.getBoundingClientRect();
        const reason = node.querySelector<HTMLElement>(".ui-menu-detail")!;
        const reasonBox = reason.getBoundingClientRect();
        return {box, label, value, reason: reasonBox, reasonFits: reason.scrollWidth <= reason.clientWidth + 1 && reason.scrollHeight <= reason.clientHeight + 1};
      });
      expect(Math.abs(geometry.label.y - geometry.value.y), "label and On/Off stay on line one").toBeLessThanOrEqual(1);
      expect(geometry.reason.top, "the reason starts on line two").toBeGreaterThanOrEqual(geometry.label.bottom - 1);
      expect(geometry.reason.bottom, "the reason stays inside its row").toBeLessThanOrEqual(geometry.box.bottom + 1);
      expect(geometry.reasonFits, "the reason is not ellipsized or clipped").toBe(true);
    } else {
      expectWithinPixels(itemBox.height, 40, 1, "single-line page-drawn row height");
    }
  }
  for (const icon of await menu.locator(".icon").all()) expect((await icon.boundingBox())!.width).toBeCloseTo(24, 0);
  expect(await menu.evaluate(element => parseFloat(getComputedStyle(element).paddingTop))).toBe(8);
  const boxes = await items.evaluateAll(nodes => nodes.map(node => node.getBoundingClientRect()));
  for (let index = 1; index < boxes.length; index++) expect(boxes[index].top - boxes[index - 1].bottom).toBeCloseTo(0, 0);
});

async function checkScreen(page: Page, name: string, scope = "body") {
  await page.evaluate(async () => Promise.all(document.getAnimations().map(animation => animation.finished.catch(() => undefined))));
  expect(await boundsFindings(page, name, scope), `${name} layout bounds`).toEqual([]);
  expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(scope).analyze()).violations, `${name} accessibility`).toEqual([]);
}

test("touched screens keep layout bounds and accessibility", async ({page}) => {
  await checkScreen(page, "phone-zoom-density main room");
  await openSettings(page);
  await checkScreen(page, "phone-zoom-density Settings", ".settings-panel");
  await closeDialog(page, "Settings");
  const picker = await openRecipient(page);
  await checkScreen(page, "phone-zoom-density recipient picker", '.recipient-picker');
  await page.keyboard.press("Escape"); await expect(picker).toHaveCount(0);
  const mention = await openMention(page);
  await checkScreen(page, "phone-zoom-density mention list", '.mention-picker');
  await page.keyboard.press("Escape"); await expect(mention).toHaveCount(0);
  if (phone(page)) {
    await page.getByRole("button", {name: "More", exact: true}).click();
    await checkScreen(page, "phone-zoom-density More menu", '.more-menu');
  }
});

test("the counted Jump to latest button and badge stay inside the pane", async ({page, request}) => {
  const scroller = page.locator("#message-scroller");
  await expect(scroller.locator("li[data-message-id]").first()).toBeVisible();

  // WebKit applies the initial latest placement after the first paint. Let it
  // settle before recording the reader's intent to leave the bottom.
  await page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
      }),
  );
  await scroller.evaluate((element, touch) => {
    if (touch) element.dispatchEvent(new Event("touchmove"));
    element.scrollTop = 0;
    element.dispatchEvent(new Event("scroll"));
  }, phone(page));
  await expect(page.getByRole("button", {name: "Jump to latest", exact: true})).toBeVisible();
  await request.post(`${mock}/test/append-message`, {data: {
    id: "msg_ZOOM_DENSITY_EDGE_arrival", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/markdown", text: "zoom-density-edge counted arrival"}, priority: "normal",
    reply_to_message_id: null, created_at: "2026-12-02T12:00:00Z", read_state: [replyReceipt("human_self")],
  }});

  const pane = page.locator(".message-pane");
  const jump = page.getByRole("button", {name: "Jump to latest: 1 new message", exact: true});
  await expect(jump).toBeVisible();
  const paneBox = (await pane.boundingBox())!;
  const jumpBox = (await jump.boundingBox())!;
  const radius = await jump.evaluate(element => parseFloat(getComputedStyle(element).borderTopLeftRadius));
  expect.soft(jumpBox.width, "the Jump button is 40 px wide").toBeCloseTo(40, 0);
  expect.soft(jumpBox.height, "the Jump button is 40 px tall").toBeCloseTo(40, 0);
  expect.soft(radius, "the Jump button is round").toBeGreaterThanOrEqual(20);
  expect.soft(jumpBox.x, "the Jump button starts inside the pane").toBeGreaterThanOrEqual(paneBox.x - 1);
  expect.soft(jumpBox.y, "the Jump button starts inside the pane").toBeGreaterThanOrEqual(paneBox.y - 1);
  expect.soft(jumpBox.x + jumpBox.width, "the Jump button ends inside the pane").toBeLessThanOrEqual(paneBox.x + paneBox.width + 1);
  expect.soft(jumpBox.y + jumpBox.height, "the Jump button ends inside the pane").toBeLessThanOrEqual(paneBox.y + paneBox.height + 1);

  const badge = jump.locator(".ui-badge");
  await expect.soft(badge, "a counted Jump has an accent badge").toHaveCount(1);
  if (await badge.count()) {
    await expect.soft(badge).toHaveText("1");
    await expect.soft(badge).toHaveAttribute("data-tone", "accent");
    await expect.soft(badge).toHaveCSS("font-size", "12px");
    await expect.soft(badge).toHaveCSS("font-weight", "600");
    const badgeBox = (await badge.boundingBox())!;
    expect.soft(badgeBox.width, "the count badge is at least 20 px wide").toBeGreaterThanOrEqual(20);
    expect.soft(badgeBox.height, "the count badge is at least 20 px tall").toBeGreaterThanOrEqual(20);
    expect.soft(badgeBox.x, "the badge starts inside the pane").toBeGreaterThanOrEqual(paneBox.x - 1);
    expect.soft(badgeBox.y, "the badge starts inside the pane").toBeGreaterThanOrEqual(paneBox.y - 1);
    expect.soft(badgeBox.x + badgeBox.width, "the badge ends inside the pane").toBeLessThanOrEqual(paneBox.x + paneBox.width + 1);
    expect.soft(badgeBox.y + badgeBox.height, "the badge ends inside the pane").toBeLessThanOrEqual(paneBox.y + paneBox.height + 1);
  }
  await checkScreen(page, `zoom-density-edge Jump to latest ${page.viewportSize()!.width}`);
});
