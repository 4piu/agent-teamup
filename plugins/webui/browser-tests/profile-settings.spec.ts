import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import {openProjectRename} from "./preference-controls";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
async function ownProfile(page: Page) {
  const channels = page.getByRole("button", {name: "Channels", exact: true});
  if (test.info().project.name === "phone" && await channels.getAttribute("aria-expanded") !== "true") await channels.click();
  return page.getByRole("button", {name: "Your status", exact: true});
}
test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});

for (const theme of ["light", "dark"] as const) test(`one place per setting and a named project row in ${theme}`, async ({page}, info) => {
  await page.emulateMedia({colorScheme: theme});
  await expect(page.locator(".topbar .status-dot")).toHaveCount(0);
  await expect(page.getByRole("button", {name: /^Theme:/})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Notifications", exact: true})).toHaveCount(1);
  await expect(page.getByRole("button", {name: "Message sound", exact: true})).toHaveCount(1);
  await expect(page.getByRole("button", {name: "Message sound", exact: true})).toBeVisible();
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const settings = page.getByRole("dialog", {name: "Settings", exact: true});
  await expect(settings.getByRole("textbox", {name: "Project name", exact: true})).toHaveValue("");
  await expect(settings.getByRole("textbox", {name: "Project name", exact: true})).toHaveAttribute("placeholder", "Teamup");
  await expect(settings.getByRole("group", {name: "Project name", exact: true})).toBeVisible();
  await expect(settings.getByRole("checkbox", {name: "Play a sound", exact: true})).toHaveCount(0);
  await expect(settings.getByRole("checkbox", {name: /Show a notification/})).toHaveCount(0);
  await expect(settings.getByRole("combobox", {name: "Set me away after", exact: true})).toHaveCount(0);
  await settings.getByRole("radio", {name: theme === "dark" ? "Dark" : "Light", exact: true}).check();
  await page.screenshot({path: info.outputPath(`settings-${theme}.png`)});
  await page.keyboard.press("Escape");
  const picker = await ownProfile(page); await picker.click();
  await expect(page.getByRole("combobox", {name: "Set me away after", exact: true})).toHaveCount(1);
  expect((await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
  await page.screenshot({path: info.outputPath(`profile-${theme}.png`)});
});

test("an unchanged project name shows no Save or Cancel and writes nothing; the box has no redundant label or helper", async ({page, request}, info) => {
  let writes = 0; page.on("request", (req) => { if (req.url().endsWith("/project") && req.method() === "PUT") writes++; });
  for (const alias of [null, "Current name"]) {
    if (alias) { await request.put(`${mock}/test/room/project`, {data: {expected_alias: null, alias}}); await page.reload(); }
    const dialog = await openProjectRename(page);
    await expect(dialog.getByRole("textbox", {name: "Project name", exact: true})).toHaveValue(alias ?? "");
    await expect(dialog.locator(".project-name-form label, .project-name-form .field-note")).toHaveCount(0);
    await expect(dialog.getByRole("button", {name: "Save", exact: true})).toHaveCount(0);
    await expect(dialog.getByRole("button", {name: "Cancel", exact: true})).toHaveCount(0);
    await page.screenshot({path: info.outputPath(`rename-${alias ? "named" : "default"}.png`)});
    expect(writes).toBe(0);
    await expect(page.getByRole("heading", {level: 1})).toHaveText(alias ?? "Teamup");
  }
});

test("a manual status failure is dismissible and a later successful choice clears it", async ({page}, info) => {
  // Use native browser timers: a fake clock used to hide an unbound
  // clearTimeout call that crashed on activity and successful status updates.
  const errors: string[] = []; page.on("pageerror", (error) => errors.push(error.message));
  let failed = true;
  await page.route("**/api/v1/session/human-status", (route) => failed
    ? route.fulfill({status: 401, json: {error: {code: "session_expired", message: "Session expired"}}}) : route.continue());
  const picker = await ownProfile(page); await picker.click();
  await page.getByRole("dialog", {name: "Choose your status", exact: true}).getByRole("button", {name: "Busy", exact: true}).click();
  const alert = page.getByRole("alert").filter({hasText: "Couldn’t update status."});
  await expect(alert).toBeVisible(); await expect(picker).toHaveAttribute("data-status", "available");
  await page.screenshot({path: info.outputPath("status-error.png")});
  await alert.getByRole("button", {name: "Dismiss status error", exact: true}).click();
  await expect(alert).toHaveCount(0);
  await picker.click(); await page.getByRole("dialog", {name: "Choose your status", exact: true}).getByRole("button", {name: "Busy", exact: true}).click();
  await expect(alert).toBeVisible();
  failed = false; await picker.click(); await page.getByRole("dialog", {name: "Choose your status", exact: true}).getByRole("button", {name: "Busy", exact: true}).click();
  await expect(alert).toHaveCount(0); await expect(picker).toHaveAttribute("data-status", "busy");
  expect(errors).toEqual([]);
});

test("connection loss greys the profile dot without changing declared status", async ({page, request}, info) => {
  const picker = await ownProfile(page);
  const dot = picker.locator(".declared-status-dot");
  await expect(dot).toHaveAttribute("data-status", "available");
  await request.post(`${mock}/test/core-down`);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "disconnected", {timeout: 15000});
  await expect(dot).toHaveAttribute("data-status", "offline");
  await expect(picker).toHaveAttribute("data-status", "available"); await expect(picker).toHaveAttribute("title", /Offline/);
  await page.screenshot({path: info.outputPath("profile-offline.png")});
  if (test.info().project.name === "phone") {
    await page.keyboard.press("Escape");
    await expect.poll(async () => { const box = (await page.locator("#channel-panel").boundingBox())!; return box.x + box.width; }).toBeLessThanOrEqual(0);
  }
  const notice = page.locator(".ui-notice-stack .ui-alert");
  await expect(notice.locator(".ui-alert-title")).toHaveText("Disconnected.");
  await expect(notice.locator(".ui-alert-detail")).toHaveText("The room returned an error.");
  await expect(notice.getByRole("button", {name: "Retry", exact: true})).toBeVisible();
  await expect(notice).not.toContainText(/502|`/);
  await page.screenshot({path: info.outputPath("disconnected-notice.png")});
  await request.post(`${mock}/test/core-up`);
  await ownProfile(page);
  await expect(dot).toHaveAttribute("data-status", "available", {timeout: 15000});
});
