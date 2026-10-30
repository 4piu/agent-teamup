import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";
import {chooseRecipient,clearDefaultRecipients} from "./composer-helpers";
import {cycleTheme} from "./preference-controls";
import {actionControl, messageAction, touchDevice} from "./message-actions";

// The owner's third round of notes (2026-10-13): thinner bars, aligned
// heading actions, no unread total, a theme override, resizable panels,
// menus that close on outside clicks, one-line names, a visible missing-
// recipient error, plain hints and a single Add agent dialog.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadDemo(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
}
const desktopOnly = (testInfo: import("@playwright/test").TestInfo) => test.skip(testInfo.project.name !== "desktop", "desktop layout");

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("the top bar is thin and has no unread total; heading actions sit at the right", async ({page}, testInfo) => {
  desktopOnly(testInfo);
  await loadDemo(page);
  expect((await page.locator(".topbar").boundingBox())!.height).toBeLessThanOrEqual(48);
  await expect(page.locator(".topbar")).not.toContainText("unread");
  for (const [panel, label] of [["#channel-panel", "New channel"], ["#roster-panel", "Add agent"]] as const) {
    const panelBox = (await page.locator(panel).boundingBox())!;
    const add = (await page.getByRole("button", {name: label}).boundingBox())!;
    expect(panelBox.x + panelBox.width - (add.x + add.width)).toBeLessThan(32);
    // There is no Close on desktop, where the panels are not drawers.
    await expect(page.locator(panel).getByRole("button", {name: "Close"})).toBeHidden();
  }
  await expect(page.getByRole("heading", {name: "Members"})).toBeVisible();
});

test("the theme follows the system, or light or dark, and is remembered", async ({page}) => {
  await page.emulateMedia({colorScheme: "light"});
  await loadDemo(page);
  const background = () => page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  const light = await background();
  await cycleTheme(page);
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await cycleTheme(page);
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(await background()).not.toBe(light);
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await cycleTheme(page);
  await expect(page.locator("html")).not.toHaveAttribute("data-theme", /.+/);
});

test("sending without a recipient marks the To field instead of doing nothing", async ({page, request}) => {
  await loadDemo(page);
  await clearDefaultRecipients(page);
  await page.getByRole("textbox", {name: "Message"}).fill("Who is this for?");
  await page.keyboard.press("Control+Enter");
  await expect(page.getByRole("alert").filter({hasText: "Choose who this message is for."})).toBeVisible();
  await expect(page.locator(".recipients-field")).toHaveAttribute("data-invalid", "true");
  await expect(page.getByRole("button", {name: "Add recipient", exact: true})).toBeFocused();
  expect(await (await request.get(`${mock}/test/last-message`)).json()).toBeNull();
  await chooseRecipient(page, {label: "Codex 01a0b89d"});
  await expect(page.getByText("Choose who this message is for.")).toHaveCount(0);
});

test("a corrected send leaves the next empty draft unmarked", async ({page}) => {
  await loadDemo(page);
  await clearDefaultRecipients(page);
  const text = page.getByRole("textbox", {name: "Message"});
  await text.fill("First try");
  await page.keyboard.press("Control+Enter");
  await expect(page.getByText("Choose who this message is for.")).toBeVisible();
  await chooseRecipient(page, {label: "Codex 01a0b89d"});
  await text.focus();
  await page.keyboard.press("Control+Enter");
  await expect(text).toHaveValue("");
  await expect(page.getByText("Choose who this message is for.")).toHaveCount(0);
  await expect(page.locator(".recipients-field")).toHaveAttribute("data-invalid", "false");
});

test("side panels resize by keyboard and pointer, and keep their width", async ({page}, testInfo) => {
  desktopOnly(testInfo);
  await loadDemo(page);
  const handle = page.getByRole("separator", {name: "Resize channels"});
  const width = async () => (await page.locator("#channel-panel").boundingBox())!.width;
  const before = await width();
  await handle.focus();
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("ArrowRight");
  expect(await width()).toBeGreaterThan(before + 20);
  await expect(handle).toHaveAttribute("aria-valuenow", String(Math.round(before) + 32));
  const box = (await handle.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + 200);
  await page.mouse.down();
  await page.mouse.move(box.x + 80, box.y + 200, {steps: 4});
  await page.mouse.up();
  const dragged = await width();
  expect(dragged).toBeGreaterThan(before + 60);
  await page.reload();
  await expectPageConnected(page);
  expect(Math.abs(await width() - dragged)).toBeLessThan(2);
  const roster = page.getByRole("separator", {name: "Resize members"});
  await roster.focus();
  await page.keyboard.press("End");
  await expect(roster).toHaveAttribute("aria-valuenow", "560");
});

test("message actions have no disclosure state", async ({page}) => {
  await loadDemo(page);
  const message = page.locator('#message-scroller li[data-message-id="msg_079"]');
  if (await touchDevice(page)) {
    // On touch the actions are one overflow button; it opens a sheet and has no expanded state of its own.
    const overflow = message.getByRole("button", {name: "Message actions", exact: true});
    await expect(overflow).toHaveCount(1);
    await expect(overflow).not.toHaveAttribute("aria-expanded", /.*/);
    return;
  }
  await message.hover();
  await expect(message.getByRole("button", {name: "Message actions"})).toHaveCount(0);
  await expect(message.getByRole("button", {name: "Reply all"})).toBeVisible();
  await page.locator("#messages-heading").click();
  await message.hover();
  await page.keyboard.press("Escape");
  await expect(message.getByRole("button", {name: "Reply all"})).toBeVisible();
});

test("Reply is one direct click; Send shows a spinner, not a notice, while sending", async ({page}) => {
  await loadDemo(page);
  const message = page.locator('#message-scroller li[data-message-id="msg_079"]');
  await messageAction(page, message, "Reply");
  await expect(page.getByRole("textbox", {name: "Message"})).toBeFocused();
  await expect(page.locator(".recipient-chips li")).not.toHaveCount(0);
  // Hold the send so its in-flight state is visible.
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  let intercepted = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), async (route) => { if (route.request().method() === "POST") {intercepted++; await held;} return route.continue(); });
  await page.getByRole("textbox", {name: "Message"}).fill("Spinner check");
  await page.getByRole("button", {name: "Send message"}).click();
  await expect.poll(()=>intercepted).toBe(1);
  await expect(page.getByRole("button", {name: "Sending…"})).toBeDisabled();
  await expect(page.locator(".composer .notice")).toHaveCount(0);
  release();
  await expect(page.getByRole("button", {name: "Send message"})).toBeVisible();
});

for (const edge of ["Home", "End"] as const) test(`names stay on one line and the row's activity line, avatar and menu stay inside the panel at its ${edge === "Home" ? "narrowest" : "widest"}`, async ({page}, testInfo) => {
  desktopOnly(testInfo);
  await loadDemo(page);
  await page.getByRole("separator", {name: "Resize members"}).focus();
  await page.keyboard.press(edge);
  const panel = (await page.locator("#roster-panel").boundingBox())!;
  for (const name of ["opencode-worker a1b2c3", "claude-live 6b4ffc41"]) {
    const row = page.locator("#roster-panel .person").filter({hasText: name});
    const strong = row.locator(".person-name");
    expect(await strong.evaluate((element) => getComputedStyle(element).whiteSpace)).toBe("nowrap");
    await expect(strong).toHaveAttribute("title", name);
    // An offline member has no activity line; its avatar button and menu are checked.
    const activity = row.locator(".person-fact");
    for (const part of [...(await activity.count() ? [activity] : []), row.locator(".member-avatar-button"), row.getByRole("button", {name: /^Actions for/})]) {
      const box = (await part.boundingBox())!;
      expect(box.x + box.width).toBeLessThanOrEqual(panel.x + panel.width);
    }
  }
});

test("Message from the menu names the channel it goes to", async ({page}) => {
  await loadDemo(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  const row = page.locator("#roster-panel .person").filter({hasText: "Codex 01a0b89d"});
  await row.getByRole("button", {name: "Actions for Codex 01a0b89d"}).click();
  await expect(page.getByRole("menuitem", {name: "Message Codex 01a0b89d in # global"})).toBeVisible();
});

// R-46a at dev-notes c6cd7f8; Alice msg_20mgwacebxjmbq12th04r6mktc.
test("without a connected host, Add agent shows its unavailable state in one steady dialog", async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await openPaired(page);
  await expectPageConnected(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  const opened = await page.evaluate(() => {
    (window as unknown as {dialogOpens: number}).dialogOpens = 0;
    const show = HTMLDialogElement.prototype.showModal;
    HTMLDialogElement.prototype.showModal = function () { (window as unknown as {dialogOpens: number}).dialogOpens++; return show.call(this); };
    return true;
  });
  expect(opened).toBe(true);
  await page.getByRole("button", {name: "Add agent"}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
  const dialog = page.getByRole("dialog", {name: "Create agent"});
  await expect(dialog.getByRole("status")).toHaveText("Managed agents are starting or not running. Check them in Settings.");
  await expect(dialog).not.toContainText("Turn them on in Settings.");
  await page.waitForTimeout(500);
  expect(await page.evaluate(() => (window as unknown as {dialogOpens: number}).dialogOpens)).toBe(1);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`this round's views have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    await clearDefaultRecipients(page);
    await page.getByRole("textbox", {name: "Message"}).fill("no recipient");
    await page.keyboard.press("Control+Enter");
    await expect(page.getByText("Choose who this message is for.")).toBeVisible();
    const results = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
