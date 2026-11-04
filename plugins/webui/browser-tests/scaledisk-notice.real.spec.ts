import {expect, test, type Page} from "@playwright/test";
import {closeSync, ftruncateSync, mkdirSync, openSync, readdirSync} from "node:fs";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {pairFromTerminal} from "./auth-helpers";
import {W6RealRoom} from "./w6-real-fixture";

// SCALEDISK A-16 (page) and A-17 (page): the attachment notice in
// Settings → Diagnostics (R-22), against a real room with 20 GiB of sparse
// attachment files (200 sparse files adding up to 20 GiB, R-19).
const pluginRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const text = "Attachments use 20 GB. Nothing is removed automatically.";
let room: W6RealRoom;

test.beforeEach(async ({}, info) => {
  room = new W6RealRoom(`${info.project.name}-scaledisk-${info.title.slice(0, 5).replace(/\W/g, "")}`, pluginRoot);
  await room.start(pluginRoot);
  const dir = join(room.project, ".teamup", "data", "attachments");
  mkdirSync(dir, {recursive: true, mode: 0o700});
  // 20 GiB exactly (200 x 100 MiB is 19.5 GiB and would read "19.5 GB").
  const total = 20 * 1024 ** 3, each = Math.floor(total / 200);
  for (let i = 0; i < 200; i++) {
    const fd = openSync(join(dir, `att_sd${String(i).padStart(4, "0")}`), "w", 0o600);
    ftruncateSync(fd, i === 199 ? each + (total - each * 200) : each);
    closeSync(fd);
  }
});
test.afterEach(async () => {if (room) await room.cleanup();});

async function diagnostics(page: Page) {
  await pairFromTerminal(page, room.launchURL, () => room.browserOutput);
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const dialog = page.getByRole("dialog", {name: "Settings", exact: true});
  await dialog.getByRole("tab", {name: "Diagnostics", exact: true}).click();
  return dialog.getByRole("tabpanel");
}

for (const width of [1280, 390]) {
  test(`A16 page: the attachment notice is first in Diagnostics at ${width} px`, async ({page}, info) => {
    await page.setViewportSize({width, height: width === 390 ? 844 : 900});
    const panel = await diagnostics(page);
    const notice = panel.getByText(text, {exact: true});
    await expect(notice, "R-22: the warning with the attachment text").toBeVisible();
    const first = await panel.evaluate((el) => (el.firstElementChild as HTMLElement | null)?.innerText ?? "");
    expect(first, "R-22: the notice is the first thing in the tab panel").toContain(text);
    const above = await panel.getByRole("button", {name: "Refresh runtime", exact: true}).boundingBox();
    const box = await notice.boundingBox();
    expect(box!.y, "above Refresh runtime").toBeLessThan(above!.y);
    const sideways = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
    expect(sideways, "nothing scrolls sideways").toBe(false);
    expect(await panel.evaluate((el) => el.scrollWidth > el.clientWidth), "the panel does not scroll sideways").toBe(false);
    await info.attach(`a16-${width}.png`, {body: await page.screenshot(), contentType: "image/png"});
    const files = readdirSync(join(room.project, ".teamup", "data", "attachments")).length;
    expect(files, "nothing removed").toBe(200);
  });
}

test("A17 page: raising attachments_warn_bytes removes the notice within 30 s", async ({page}) => {
  const panel = await diagnostics(page);
  await expect(panel.getByText(text, {exact: true})).toBeVisible();
  room.teamup("config", "set", "attachments_warn_bytes", String(30 * 1024 ** 3));
  await expect(panel.getByText(text, {exact: true}), "R-22: gone at the next read").toHaveCount(0, {timeout: 35_000});
  await expect(panel.getByRole("button", {name: "Refresh runtime", exact: true})).toBeVisible();
});
