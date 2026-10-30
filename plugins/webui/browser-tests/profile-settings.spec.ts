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
  await expect(settings.getByRole("textbox", {name: "Project name", exact: true})).toHaveCount(0);
  await expect(settings.getByText("Change it with: teamup config set display_name <name>",{exact:true})).toBeVisible();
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

test("A24: a read-only project name shows its change command and never writes",async({page,request},info)=>{
 const writes:string[]=[];page.on("request",r=>{if(r.method()!=="GET"&&/\/(project|config)$/.test(new URL(r.url()).pathname))writes.push(r.url());});
 for(const name of [null,"Current name"]){await request.post(`${mock}/test/project-config`,{data:{display_name:name}});await page.reload();const panel=await openProjectRename(page);await expect(panel.getByRole("group",{name:"Project name",exact:true}).getByRole("textbox",{name:"Project name",exact:true})).toHaveCount(0);await expect(panel.getByText("Change it with: teamup config set display_name <name>",{exact:true})).toBeVisible();await expect(panel.getByRole("group",{name:"Project name",exact:true}).getByRole("button",{name:/^(Save|Cancel)$/})).toHaveCount(0);await page.screenshot({path:info.outputPath(`name-${name?"named":"default"}.png`)});if(name===null)await expect(page.getByRole("heading",{level:1})).toHaveCount(0);else await expect(page.getByRole("heading",{level:1})).toHaveText(name);}expect(writes).toEqual([]);
});

test("a manual status failure is dismissible and a later successful choice clears it", async ({page}, info) => {
  // Use native browser timers: a fake clock used to hide an unbound
  // clearTimeout call that crashed on activity and successful status updates.
  const errors: string[] = []; page.on("pageerror", (error) => errors.push(error.message));
  let failed = true;
  await page.route(url => /\/api\/v1\/session\/human\-status$/.test(url.pathname), (route) => failed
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
  const notice = page.locator(".ui-notice-stack .ui-alert");
  const lossAt = Date.now();
  await request.post(`${mock}/test/core-down`);
  await expect(notice.locator(".ui-alert-title")).toHaveText("Lost the live connection. Reconnecting…", {timeout: Math.max(1, lossAt + 1000 - Date.now())});
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "disconnected", {timeout: 15000});
  await expect(dot).toHaveAttribute("data-status", "offline");
  await expect(picker).toHaveAttribute("data-status", "available"); await expect(picker).toHaveAttribute("title", /Offline/);
  await page.screenshot({path: info.outputPath("profile-offline.png")});
  if (test.info().project.name === "phone") {
    await page.keyboard.press("Escape");
    await expect.poll(async () => { const box = (await page.locator("#channel-panel").boundingBox())!; return box.x + box.width; }).toBeLessThanOrEqual(0);
  }
  // P7 A6.4/A9.2/A26: loss has one notice, no extra detail or live Retry.
  await expect(notice).toHaveCount(1);
  await expect(notice.locator(".ui-alert-title")).toHaveText("Lost the live connection. Reconnecting…");
  await expect(notice.locator(".ui-alert-detail")).toHaveCount(0);
  await expect(notice.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
  await expect(notice).not.toContainText(/502|`/);
  await page.screenshot({path: info.outputPath("disconnected-notice.png")});
  await request.post(`${mock}/test/core-up`);
  // Recovery must be automatic; no click substitutes for the live reconnect.
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", {timeout: 11000});
  await expect(notice).toHaveCount(0);
  await expect(page.getByText(/Connected(?: again)?/, {exact: true})).toHaveCount(0);
  await ownProfile(page);
  await expect(dot).toHaveAttribute("data-status", "available", {timeout: 15000});
  await expect(picker).toHaveAttribute("data-status", "available");
});
