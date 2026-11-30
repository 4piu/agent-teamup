import {setChoiceByHit} from "./choice-hit";
import {openSettings as openRoomSettings} from "./phone-controls";
import {p5Receipt} from "./p5-receipt-fixture";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "./csp-test";

// AT-62 C1 (with AT-57's presets): the Appearance setting, six accent presets in both themes, and the semantic colours
// that must not move with them.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
// The scoped preference key (AT-45): project ID, public prefix and name.
const scoped = (projectID: string, publicPrefix: string) => `teamup.webui.v1:${JSON.stringify([projectID, publicPrefix, "accent"])}`;
const thisProject = scoped("prj_browser_test", "/test-launch/");
const presets = [["Teal", "teal"], ["Blue", "blue"], ["Violet", "violet"], ["Rose", "rose"], ["Amber", "amber"], ["Slate", "slate"]] as const;
const summary = (emoji: string, count: number, own: boolean) => ({emoji, count, reacted_by_caller: own, member_ids: ["human_peer"], more_members: Math.max(0, count - 1)});

async function seed(page: Page) {
  const reactions = [summary("👍", 2, true), summary("🎉", 1, false)];
  await page.request.post(`${mock}/test/reset`);
  await page.request.post(`${mock}/test/reactions-seed`, {data: {history: [
    {id: "msg_accent_1", accepted_sequence: 1, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"], content: {format: "text/plain", text: "A message with a reaction of your own"},
      priority: "normal", reply_to_message_id: null, created_at: "2026-10-15T00:00:00Z", read_state: [{member_id: "human_self", state: "acknowledged", acknowledged_at: "2026-10-15T00:01:00Z"}],
      attachments: [], reactions: {sequence: 2, items: reactions, more_emoji: 0, next_cursor: null}, all_reactions: reactions, reactor_pages: {}, question_batch: null},
    {id: "msg_accent_2", accepted_sequence: 2, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"], content: {format: "text/plain", text: "An unread message"},
      priority: "normal", reply_to_message_id: null, created_at: "2026-10-15T00:02:00Z", read_state: [p5Receipt("human_self")],
      attachments: [], reactions: {sequence: 0, items: [], more_emoji: 0, next_cursor: null}, all_reactions: [], reactor_pages: {}, question_batch: null}]}});
}
async function load(page: Page) { await openPaired(page); await expectPageConnected(page); }
async function openSettings(page: Page) {
  if (page.viewportSize()!.width < 600) await expect(page.getByRole("button", {name: "More", exact: true})).toBeVisible();
  await openRoomSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await expect(panel.getByRole("radio", {name: "Teal"})).toBeVisible();
  return panel;
}
const token = (page: Page, name: string) => page.evaluate((value) => getComputedStyle(document.documentElement).getPropertyValue(value).trim(), name);

test.beforeEach(async ({page}) => { await seed(page); });
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("Appearance offers the six presets after the theme, Teal by default, and each is operable by keyboard", async ({page}) => {
  await load(page);
  await expect(page.locator("html")).toHaveAttribute("data-accent", "teal");
  const panel = await openSettings(page);
  const group = panel.getByRole("radiogroup", {name: "Accent colour"});
  await expect(group.getByRole("radio")).toHaveCount(6);
  for (const [label] of presets) await expect(group.getByRole("radio", {name: label, exact: true})).toBeAttached();
  await expect(group.getByRole("radio", {name: "Teal"})).toBeChecked();
  // The theme choice is in the same Appearance group, before it.
  expect(await panel.locator(".appearance [role=radiogroup]").evaluateAll((groups) => groups.map((element) => document.getElementById(element.getAttribute("aria-labelledby")!)?.textContent))).toEqual(["Theme", "Accent colour", "Animations"]);
  await group.getByRole("radio", {name: "Teal"}).focus();
  for (const [label, id] of presets.slice(1)) {
    await page.keyboard.press("ArrowRight");
    await expect(group.getByRole("radio", {name: label, exact: true})).toBeChecked();
    await expect(page.locator("html")).toHaveAttribute("data-accent", id);
  }
});

test("a chosen preset applies at once, without a reload, and is remembered by this browser", async ({page}) => {
  await load(page);
  const panel = await openSettings(page);
  const before = await token(page, "--primary");
  let navigations = 0;
  page.on("framenavigated", (frame) => { if (frame === page.mainFrame()) navigations++; });
  await setChoiceByHit(panel.getByRole("radio", {name: "Violet"}));
  await expect(page.locator("html")).toHaveAttribute("data-accent", "violet");
  expect(await token(page, "--primary")).not.toBe(before);
  expect(navigations).toBe(0);
  expect(await page.evaluate((key) => localStorage.getItem(key), thisProject)).toBe('\"violet\"');
  expect(await page.evaluate(() => localStorage.getItem("teamup.webui.accent"))).toBeNull();
  await page.reload();
  await expectPageConnected(page);
  await expect(page.locator("html")).toHaveAttribute("data-accent", "violet");
  const again = await openSettings(page);
  await expect(again.getByRole("radio", {name: "Violet"})).toBeChecked();
});

test("an invalid stored accent is kept, reported until replaced, and never overwritten with Teal", async ({page}) => {
  await page.addInitScript(([key]) => { if (!localStorage.getItem(key)) localStorage.setItem(key, "pink-secret"); }, [thisProject]);
  await load(page);
  await expect(page.locator("html")).toHaveAttribute("data-accent", "teal");
  const notice = page.locator(".preference-notice");
  await expect(notice).toHaveCount(1);
  await expect(notice).toContainText("Accent colour");
  await expect(notice).not.toContainText("pink-secret");
  expect(await page.evaluate((key) => localStorage.getItem(key), thisProject)).toBe("pink-secret");
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-accent", "teal");
  await expect(notice).toHaveCount(1);
  expect(await page.evaluate((key) => localStorage.getItem(key), thisProject)).toBe("pink-secret");
  const panel = await openSettings(page);
  await expect(panel.getByRole("radio", {name: "Teal"})).toBeChecked();
  await setChoiceByHit(panel.getByRole("radio", {name: "Blue"}));
  await expect(notice).toHaveCount(0);
  expect(await page.evaluate((key) => localStorage.getItem(key), thisProject)).toBe('\"blue\"');
});

test("another project's or the old global accent does not apply here", async ({page}) => {
  await page.addInitScript(([other, otherPrefix]) => {
    localStorage.setItem(other, '"violet"'); localStorage.setItem(otherPrefix, '"rose"'); localStorage.setItem("teamup.webui.accent", "amber");
  }, [scoped("prj_other", "/test-launch/"), scoped("prj_browser_test", "/elsewhere/")]);
  await load(page);
  await expect(page.locator("html")).toHaveAttribute("data-accent", "teal");
  await expect(page.locator(".preference-notice")).toHaveCount(0);
  const panel = await openSettings(page);
  await expect(panel.getByRole("radio", {name: "Teal"})).toBeChecked();
});

test("a storage event for this project's key updates the accent; other keys are ignored", async ({page}) => {
  await load(page);
  await page.evaluate(([, other]) => {
    window.dispatchEvent(new StorageEvent("storage", {key: other, newValue: '"rose"'}));
    window.dispatchEvent(new StorageEvent("storage", {key: "teamup.webui.accent", newValue: '"rose"'}));
  }, [thisProject, scoped("prj_other", "/test-launch/")]);
  await expect(page.locator("html")).toHaveAttribute("data-accent", "teal");
  await page.evaluate(([mine]) => window.dispatchEvent(new StorageEvent("storage", {key: mine, newValue: '"amber"'})), [thisProject]);
  await expect(page.locator("html")).toHaveAttribute("data-accent", "amber");
});

test("blocked storage keeps the choice for this tab and shows one notice", async ({page}) => {
  await page.addInitScript(() => {
    const original = Storage.prototype.setItem;
    Storage.prototype.setItem = function (key: string, value: string) { if (key.startsWith("teamup.webui.v1:")) throw new DOMException("full", "QuotaExceededError"); return original.call(this, key, value); };
  });
  await load(page);
  const panel = await openSettings(page);
  await setChoiceByHit(panel.getByRole("radio", {name: "Rose"}));
  await expect(page.locator("html")).toHaveAttribute("data-accent", "rose");
  await expect(page.locator(".preference-notice")).toHaveCount(1);
  await expect(page.locator(".preference-notice")).toContainText("lasts for this tab");
  await setChoiceByHit(panel.getByRole("radio", {name: "Blue"}));
  await expect(page.locator(".preference-notice")).toHaveCount(1);
  expect(await page.evaluate((key) => localStorage.getItem(key), thisProject)).toBeNull();
});

test("each preset resolves its own accent while the semantic colours stay fixed", async ({page}) => {
  await load(page);
  const panel = await openSettings(page);
  const seen = new Set<string>(), fixed = ["--presence-on", "--presence-off", "--destructive", "--success", "--status-available", "--status-busy", "--status-away", "--badge-error-bg", "--connection-bg"];
  const baseline: Record<string, string> = {};
  for (const [label] of presets) {
    await setChoiceByHit(panel.getByRole("radio", {name: label, exact: true}));
    seen.add(await token(page, "--primary"));
    for (const name of fixed) { const value = await token(page, name); baseline[name] ??= value; expect(value, `${label} ${name}`).toBe(baseline[name]); }
  }
  expect(seen.size).toBe(6);
});

for (const [label, id] of presets) for (const colorScheme of ["light", "dark"] as const) {
  test(`${label} in ${colorScheme}: the channel list, a reaction, the unread badge, the composer and a primary button`, async ({page}, info) => {
    await page.emulateMedia({colorScheme});
    await load(page);
    const panel = await openSettings(page);
    await setChoiceByHit(panel.getByRole("radio", {name: label, exact: true}));
    await expect(page.locator("html")).toHaveAttribute("data-accent", id);
    await expect(panel.getByRole("radio", {name: label, exact: true})).toBeChecked();
    await page.screenshot({path: info.outputPath(`appearance-${id}-${colorScheme}-${info.project.name}.png`)});
    // The Appearance choices (General) are checked for contrast under each accent as well.
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".settings-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations.filter((violation) => violation.id === "color-contrast")).toEqual([]);
    // R-8 / AT220-01, TD-9: General has no name row; Room name and Room instructions live on the Room tab, where an unsaved draft exposes the same primary Save.
    await panel.getByRole("tab", {name: "Room", exact: true}).click();
    await panel.getByRole("textbox", {name: "Room instructions", exact: true}).fill("Accent check");
    await expect(panel.getByRole("group", {name: "Room instructions", exact: true}).getByRole("button", {name: "Save", exact: true})).toBeVisible();
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".settings-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations.filter((violation) => violation.id === "color-contrast")).toEqual([]);
    await panel.getByRole("button", {name: "Close", exact: true}).click();
    if (info.project.name === "phone") await page.getByRole("button", {name: "Channels", exact: true}).click();
    await expect(page.locator(".channel-row[data-current=\"true\"]")).toBeVisible();
    await page.waitForTimeout(250);
    await page.screenshot({path: info.outputPath(`channels-${id}-${colorScheme}-${info.project.name}.png`)});
    if (info.project.name === "phone") {
      await page.keyboard.press("Escape");
      // The drawer slides out; the picture is taken once it has settled.
      await expect.poll(() => page.locator("#channel-panel").evaluate((element) => Math.round(element.getBoundingClientRect().right))).toBeLessThanOrEqual(0);
    }
    await expect(page.locator('[data-message-id="msg_accent_1"]')).toBeVisible();
    await page.locator('[data-message-id="msg_accent_1"]').scrollIntoViewIfNeeded();
    await page.screenshot({path: info.outputPath(`messages-${id}-${colorScheme}-${info.project.name}.png`)});
  });
}
