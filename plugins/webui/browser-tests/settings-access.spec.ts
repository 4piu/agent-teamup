import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {chooseRecipient, clearDefaultRecipients} from "./composer-helpers";

// AT-40: Settings → Access (pairing code, trusted browsers, inactivity presets),
// the General text boxes, and avatars in the recipient picker.
const mock = "http://127.0.0.1:4179", prefix = "/test-launch/";
async function pair(page: Page, name = "My browser") {
  const state = await (await page.request.get(`${mock}/test/auth?prefix=${encodeURIComponent(prefix)}`)).json();
  await page.goto(`${mock}${prefix}`);
  await page.getByRole("textbox", {name: "Enter code", exact: true}).fill(state.code);
  await page.getByRole("button", {name: "Verify", exact: true}).click();
  await page.getByRole("textbox", {name: "Browser name", exact: true}).fill(name);
  await page.getByRole("button", {name: "Save and continue", exact: true}).click();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
}
async function openSettings(page: Page) {
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  return page.getByRole("dialog", {name: "Settings", exact: true});
}
async function openAccess(page: Page) {
  const panel = await openSettings(page);
  await panel.getByRole("tab", {name: "Access", exact: true}).click();
  await expect(panel.getByRole("region", {name: "Trusted browsers", exact: true})).toBeVisible();
  return panel;
}
test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });

test("Access follows General, holds every access control, and General holds none of them", async ({page}) => {
  await pair(page);
  const panel = await openSettings(page);
  const tabs = await panel.getByRole("tab").allTextContents();
  expect(tabs.slice(0, 2)).toEqual(["General", "Access"]);
  expect(tabs).toEqual(["General", "Access", "Attachments", "Plugins", "Diagnostics"].filter((name) => tabs.includes(name)));
  for (const gone of [panel.getByRole("region", {name: "Trusted browsers", exact: true}), panel.getByText("Pairing code"), panel.getByRole("combobox", {name: "Inactivity expiry", exact: true})]) await expect(gone).toHaveCount(0);
  await expect(panel.getByRole("textbox", {name: "Project name", exact: true})).toBeVisible();
  await panel.getByRole("tab", {name: "Access", exact: true}).click();
  await expect(panel.getByText("Pairing code")).toBeVisible();
  await expect(panel.getByRole("region", {name: "Trusted browsers", exact: true})).toBeVisible();
  await expect(panel.getByRole("combobox", {name: "Inactivity expiry", exact: true})).toBeVisible();
  await expect(panel.getByRole("textbox", {name: "Project name", exact: true})).toHaveCount(0);
  // The strip works like the others: arrow keys move focus, and the selected tab is the one in the tab order.
  await panel.getByRole("tab", {name: "Access", exact: true}).focus();
  await page.keyboard.press("ArrowLeft");
  await expect(panel.getByRole("tab", {name: "General", exact: true})).toBeFocused();
});

test("the pairing code is monospace, large, spaced and selectable, with an announced copy button", async ({page, context}) => {
  await pair(page);
  const panel = await openAccess(page);
  const code = panel.getByLabel("Current pairing code", {exact: true});
  const style = await code.evaluate((element) => { const css = getComputedStyle(element); return {family: css.fontFamily, size: parseFloat(css.fontSize), spacing: css.letterSpacing, select: css.userSelect, body: parseFloat(getComputedStyle(document.body).fontSize)}; });
  expect(style.family).toMatch(/mono|Consolas|Menlo/i);
  expect(style.size / style.body).toBeGreaterThanOrEqual(1.45);
  expect(style.spacing).not.toBe("normal");
  expect(style.select).toBe("all");
  const expiry = panel.locator(".pairing-code-expiry");
  expect((await expiry.boundingBox())!.y).toBeGreaterThan((await code.boundingBox())!.y + (await code.boundingBox())!.height - 2);
  const status = panel.locator(".pairing-copy-status");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]).catch(() => undefined);
  await page.evaluate(() => { Object.defineProperty(navigator, "clipboard", {configurable: true, value: {writeText: async (text: string) => { (window as unknown as {copied: string}).copied = text; }}}); });
  await panel.getByRole("button", {name: "Copy pairing code", exact: true}).click();
  await expect(status).toHaveText("Code copied.");
  expect(await page.evaluate(() => (window as unknown as {copied: string}).copied)).toBe(await code.textContent());
  await page.evaluate(() => { Object.defineProperty(navigator, "clipboard", {configurable: true, value: {writeText: async () => { throw new Error("denied"); }}}); });
  await panel.getByRole("button", {name: "Copy pairing code", exact: true}).click();
  await expect(status).toHaveText("Copying failed; select the code instead.");
  await expect(status).toHaveAttribute("role", "status");
});

test("inactivity presets save on select, keep a non-preset value, and show a failed save", async ({page}) => {
  await pair(page);
  const posts: string[] = [];
  await page.route("**/trusted-clients/policy", async (route) => { posts.push(route.request().postData() ?? ""); await route.continue(); });
  const panel = await openAccess(page);
  const expiry = panel.getByRole("combobox", {name: "Inactivity expiry", exact: true});
  await expect(expiry.locator("option")).toHaveText(["Off", "1 day", "7 days", "30 days", "90 days"]);
  await expiry.selectOption("7");
  await expect.poll(() => posts.length).toBe(1);
  expect(posts[0]).toContain('"inactivity_days":7');
  await expect(expiry).toHaveValue("7");
  await expect(panel.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
  await expiry.selectOption("off");
  await expect.poll(() => posts.length).toBe(2);
  expect(posts[1]).toContain('"inactivity_days":null');
  // A stored value that is not a preset stays selectable as the current one.
  await page.unroute("**/trusted-clients/policy");
  await page.route("**/trusted-clients", async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch(); const body = await response.json(); body.inactivity_days = "14";
    await route.fulfill({response, json: body});
  });
  await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const again = await openAccess(page);
  await expect(again.getByRole("combobox", {name: "Inactivity expiry", exact: true}).locator("option:checked")).toHaveText("14 days (current)");
  // A refused save shows its notice and leaves the stored value selected.
  await page.route("**/trusted-clients/policy", (route) => route.fulfill({status: 500, contentType: "application/json", body: '{"error":{"message":"Could not save the policy."}}'}));
  await again.getByRole("combobox", {name: "Inactivity expiry", exact: true}).selectOption("30");
  // A 5xx answer to a mutation is not proof that nothing was saved, so the existing transport reports it as an uncertain mutation, not as the response body.
  await expect(again.getByRole("alert").filter({hasText: "The request may have reached Teamup, but its response was lost."})).toBeVisible();
  await expect(again.getByRole("alert")).not.toContainText("Could not save the policy.");
  await expect(again.getByRole("combobox", {name: "Inactivity expiry", exact: true}).locator("option:checked")).toHaveText("14 days (current)");
});

for (const width of [1280, 390, 320]) for (const colorScheme of ["light", "dark"] as const) {
  test(`Settings → Access at ${width} px in ${colorScheme}`, async ({page}, info) => {
    await page.setViewportSize({width, height: 800}); await page.emulateMedia({colorScheme});
    await pair(page);
    const panel = await openAccess(page);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
    expect(await panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
    expect((await new AxeBuilder({page}).include(".settings-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
    await page.screenshot({path: info.outputPath(`access-${width}-${colorScheme}-${info.project.name}.png`)});
    await panel.getByRole("combobox", {name: "Inactivity expiry", exact: true}).focus();
    await panel.getByRole("tab", {name: "General", exact: true}).click();
    await expect(panel.getByRole("textbox", {name: "Room instructions", exact: true})).toBeVisible();
    await page.screenshot({path: info.outputPath(`general-${width}-${colorScheme}-${info.project.name}.png`)});
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`the recipient picker shows each member's avatar in ${colorScheme}`, async ({page}, info) => {
    await page.emulateMedia({colorScheme});
    await pair(page);
    await clearDefaultRecipients(page);
    await page.getByRole("button", {name: "Add recipient", exact: true}).click();
    const picker = page.getByRole("dialog", {name: "Add recipient", exact: true});
    const rows = picker.locator(".recipient-choices button[data-recipient-id]:not([data-recipient-id='*'])");
    expect(await rows.count()).toBeGreaterThan(1);
    for (const row of await rows.all()) {
      const image = row.locator("img.member-avatar");
      await expect(image).toHaveCount(1);
      const box = (await image.boundingBox())!;
      expect(Math.round(box.width)).toBe(20); expect(Math.round(box.height)).toBe(20);
      expect(box.x).toBeLessThan((await row.locator(".recipient-name").boundingBox())!.x);
    }
    await expect(picker.getByRole("button", {name: "Reviewer", exact: true})).toBeVisible();
    await picker.getByRole("textbox", {name: "Find recipient", exact: true}).fill("rev");
    await expect(picker.locator(".recipient-choices button[data-recipient-id]")).toHaveCount(1);
    await page.screenshot({path: info.outputPath(`picker-avatars-${colorScheme}-${info.project.name}.png`)});
    await page.keyboard.press("Escape");
    await chooseRecipient(page, {label: "Reviewer"});
    await expect(page.locator(".recipient-chips li")).toContainText("Reviewer");
  });
}
