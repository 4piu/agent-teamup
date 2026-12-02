import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Locator, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {clearDefaultRecipients} from "./composer-helpers";
import {openSettings} from "./phone-controls";
import {boundsFindings} from "./bounds";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const fields = 'input:not([type="hidden"]):not([type="file"]), textarea, select, [contenteditable="true"]';

test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expectPageConnected(page);
});

const phone = (page: Page) => page.viewportSize()!.width <= 640;

async function visibleFieldMetrics(scope: Locator) {
  return scope.locator(fields).evaluateAll(elements => elements.flatMap(element => {
    const node = element as HTMLElement, style = getComputedStyle(node), box = node.getBoundingClientRect();
    if (style.display === "none" || style.visibility === "hidden" || box.width === 0 || box.height === 0) return [];
    return [{tag: node.tagName.toLowerCase(), name: node.getAttribute("aria-label") ?? node.getAttribute("name") ?? node.id, font: parseFloat(style.fontSize), height: box.height}];
  }));
}

async function expectFieldContract(scope: Locator, isPhone: boolean, surface: string) {
  const metrics = await visibleFieldMetrics(scope);
  expect(metrics.length, `${surface} exposes at least one field`).toBeGreaterThan(0);
  for (const metric of metrics) {
    expect(metric.font, `${surface}: ${metric.tag} ${metric.name} font`).toBe(isPhone ? 16 : 14);
    if (isPhone) expect(metric.height, `${surface}: ${metric.tag} ${metric.name} grows by no more than 4 px`).toBeLessThanOrEqual(48);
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

test("AT-445 Z-1 touch fields stay at 16 px without changing desktop controls", async ({page}, info) => {
  const isPhone = phone(page);
  await expectFieldContract(page.locator("body"), isPhone, "main room");

  await openSettings(page);
  const settings = page.getByRole("dialog", {name: "Settings", exact: true});
  await expectFieldContract(settings, isPhone, "Settings");
  await closeDialog(page, "Settings");

  const picker = await openRecipient(page);
  await expectFieldContract(picker, isPhone, "recipient picker");
  await page.keyboard.press("Escape");
  await expect(picker).toHaveCount(0);

  const mention = await openMention(page);
  await expectFieldContract(page.locator(".composer"), isPhone, "mention list composer");
  await page.keyboard.press("Escape");
  await expect(mention).toHaveCount(0);

  if (isPhone) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "New channel", exact: true}).click();
  const channel = page.getByRole("dialog", {name: "New channel", exact: true});
  await expectFieldContract(channel, isPhone, "New channel dialog");
  await closeDialog(page, "New channel");

  if (isPhone) await page.getByRole("button", {name: "Members", exact: true}).click();
  await page.getByRole("button", {name: "Add agent", exact: true}).click();
  await page.getByRole("menuitem", {name: "Create agent", exact: true}).click();
  const agent = page.getByRole("dialog", {name: "Create agent", exact: true});
  await expectFieldContract(agent, isPhone, "Create agent dialog");
  await info.attach("field-metrics.json", {body: Buffer.from(JSON.stringify({project: info.project.name, metrics: await visibleFieldMetrics(agent)}, null, 2)), contentType: "application/json"});
});

test("AT-445 Z-2 keeps the zoomable viewport contract", async ({page}) => {
  const content = await page.locator('meta[name="viewport"]').getAttribute("content");
  expect(content).toBe("width=device-width, initial-scale=1.0, interactive-widget=resizes-content");
  expect(content).not.toMatch(/maximum-scale|user-scalable\s*=\s*no/i);
});

test("AT-445 Z-3 phone recipient and More rows use the compact dimensions", async ({page, request}) => {
  test.skip(!phone(page), "Phone density only");
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const template = snapshot.members.find((member: {id: string}) => member.id === "human_peer");
  const long = {...template, id: "long_recipient", display_name: "A recipient name long enough to require one-line ellipsis on a phone"};
  snapshot.members.push(long); snapshot.live.members.push({...long}); snapshot.through_sequence++;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});

  const picker = await openRecipient(page);
  const search = picker.getByRole("textbox", {name: "Find recipient", exact: true});
  const heading = picker.getByRole("group", {name: "Not in channel", exact: true}).locator(":scope > p");
  const choice = picker.locator('[data-recipient-id="long_recipient"]');
  await expect(choice).toBeVisible();
  await expect(search).toHaveCSS("font-size", "16px");
  expect((await search.boundingBox())!.height).toBeCloseTo(40, 0);
  expect((await heading.boundingBox())!.height).toBeCloseTo(24, 0);
  expect((await choice.boundingBox())!.height).toBeCloseTo(40, 0);
  expect((await choice.locator(".member-avatar").boundingBox())!.width).toBeCloseTo(24, 0);
  await expect(choice.locator(".recipient-name")).toHaveCSS("font-size", "14px");
  expect(await choice.locator(".recipient-name").evaluate(element => element.scrollWidth > element.clientWidth)).toBe(true);
  await expect(choice.locator(".recipient-name")).toHaveCSS("text-overflow", "ellipsis");
  expect(await picker.evaluate(element => parseFloat(getComputedStyle(element).paddingTop))).toBe(8);
  await page.keyboard.press("Escape");

  await page.getByRole("button", {name: "More", exact: true}).click();
  const menu = page.getByRole("menu");
  await expect(menu).toBeVisible();
  const items = menu.getByRole("menuitem");
  for (const item of await items.all()) expect((await item.boundingBox())!.height).toBeCloseTo(40, 0);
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

test("AT-445 Z-4 touched screens keep layout bounds and accessibility", async ({page}) => {
  await checkScreen(page, "AT-445 main room");
  await openSettings(page);
  await checkScreen(page, "AT-445 Settings", ".settings-panel");
  await closeDialog(page, "Settings");
  const picker = await openRecipient(page);
  await checkScreen(page, "AT-445 recipient picker", '.recipient-picker');
  await page.keyboard.press("Escape"); await expect(picker).toHaveCount(0);
  const mention = await openMention(page);
  await checkScreen(page, "AT-445 mention list", '.mention-picker');
  await page.keyboard.press("Escape"); await expect(mention).toHaveCount(0);
  if (phone(page)) {
    await page.getByRole("button", {name: "More", exact: true}).click();
    await checkScreen(page, "AT-445 More menu", '.more-menu');
  }
});
