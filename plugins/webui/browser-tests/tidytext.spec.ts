import {openSettings as openRoomSettings} from "./phone-controls";
import {expect, test, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {mock, p6Fixture, p6Worker} from "./p6-fixture";
import {openMemberCard, personRow} from "./member-card-helpers";

// AT-325 TIDYTEXT B-1..B-3, frozen 2026-11-18. Wire fixtures, no product formatters.
const seen = "2026-11-18T12:34:00.000Z";
async function load(page: Page) {await openPaired(page); await expectPageConnected(page);}
async function members(page: Page) {
  await load(page);
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Members", exact: true}).click();
}
async function patchMember(page: Page, id: string, patch: Record<string, unknown>) {
  const room = await (await page.request.get(`${mock}/test/snapshot`)).json();
  for (const list of [room.members, room.live.members]) {
    const member = list.find((item: {id: string}) => item.id === id);
    expect(member, `fixture member ${id}`).toBeTruthy();
    Object.assign(member, patch);
  }
  expect((await page.request.post(`${mock}/test/snapshot`, {data: room})).ok()).toBe(true);
}
async function settings(page: Page) {
  await openRoomSettings(page);
  return page.getByRole("dialog", {name: "Settings", exact: true});
}

test.beforeEach(async ({page}) => {await p6Fixture(page);});
test.afterAll(async ({request}) => {await request.post(`${mock}/test/reset`);});

for (const [name, explanation] of [
  ["For you", "Messages you sent, received, or that directly reply to yours, across all channels."],
  ["Mentions", "Messages where someone mentioned you directly."],
  ["Questions", "Question batches waiting for you and the ones you answered."]
]) test(`TIDYTEXT B-1 TT-2 ${name}: one title, description removed`, async ({page}) => {
  await load(page);
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name, exact: true}).click();
  const pane = page.locator("#main-content"), title = pane.locator("#messages-heading");
  await expect(title).toHaveText(name);
  await expect.soft(pane.getByText(name, {exact: true})).toHaveCount(1);
  await expect(pane.getByText(explanation, {exact: true})).toHaveCount(0);
  await expect.soft(pane.getByRole("heading", {name, exact: true})).toHaveCount(1);
  if (name === "Questions") {
    const show = pane.getByRole("group", {name: page.viewportSize()!.width < 640 ? "Questions" : "Show", exact: true});
    await expect(show).toBeVisible();
    await expect(show.getByRole("button", {name: "Needs your answer", exact: true})).toBeVisible();
    await expect(show.getByRole("button", {name: "Answered", exact: true})).toBeVisible();
  }
});

for (const presence of ["online", "offline"] as const) test(`TIDYTEXT B-2 TT-3 busy person ${presence}: presence independent of status`, async ({page}) => {
  await patchMember(page, "human_peer", {display_name: "Tidy busy person", presence, last_online_at: seen,
    human_status: {state: "busy", automatic: false, updated_at: seen}});
  await members(page);
  const row = personRow(page, "Tidy busy person");
  await expect(row.getByRole("img", {name: presence === "online" ? "Online" : "Offline", exact: true})).toBeVisible();
  await expect(row.locator(".person-badge")).toHaveText("Busy");
  await expect.soft(row.locator(".person-line")).toHaveText(presence === "online" ? "Busy" : /^Busy · Last seen .+$/);
  await expect.soft(row.locator(".person-line")).not.toContainText(/Online|Offline|Available|Away/);
  await expect.soft(row.locator(`.person-line time[datetime="${seen}"]`)).toHaveCount(presence === "offline" ? 1 : 0);
  const card = await openMemberCard(page, row);
  const cardPresence = card.locator(".member-presence");
  await expect.soft(cardPresence).toHaveText(presence === "online" ? "Online" : /^Offline · last seen .+$/);
  await expect.soft(cardPresence).not.toContainText(/Available|Busy|Away/);
  await expect.soft(cardPresence.locator(`time[datetime="${seen}"]`)).toHaveCount(presence === "offline" ? 1 : 0);
});

for (const lastSeen of [seen, null]) test(`TIDYTEXT B-2 TT-4 offline managed worker ${lastSeen ? "with last seen" : "without timestamp"}: one session note`, async ({page}) => {
  await patchMember(page, "mem_worker1", {display_name: "Tidy offline worker", presence: "offline", last_online_at: lastSeen,
    control_mode: "managed", runtime: null, activity: null, worker: {...p6Worker("stopped"), model: "last-session-model", effort: "high"}});
  await members(page);
  const row = personRow(page, "Tidy offline worker"), card = await openMemberCard(page, row);
  await expect(card).toContainText("last-session-model");
  await expect.soft(card.locator(".member-card-note")).toHaveText("Values below are from the last session.");
  await expect.soft(card.locator(".member-presence")).toHaveText(lastSeen ? /^Offline · last seen .+$/ : "Offline");
  await expect.soft(card.locator(`time[datetime="${seen}"]`)).toHaveCount(lastSeen ? 1 : 0);
  await expect.soft(row.locator(`.person-body > small time[datetime="${seen}"]`)).toHaveCount(lastSeen ? 1 : 0);
  await expect.soft(card.locator(".member-card-note time")).toHaveCount(0);
});

test("TIDYTEXT B-2 TT-4 online agent with historical values: earlier-session note retained", async ({page}) => {
  await patchMember(page, "mem_codex", {display_name: "Tidy historical agent", presence: "online", control_mode: "byoc", worker: null,
    runtime: {model: {id: "earlier-session-model", effort: null, observed_at: seen, source: "test", historical: true}, harness: null, credits: null, session_cost: null, cwd: null, branch: null, subagents: null, compaction: null, title: null, limits: [], context: null, plan: null}});
  await members(page);
  const card = await openMemberCard(page, personRow(page, "Tidy historical agent"));
  await expect(card).toContainText("earlier-session-model");
  await expect(card.locator(".member-card-note")).toHaveText("Some values below are from an earlier session.");
  await expect(card.locator(".member-presence")).toHaveText("Online");
});

test("TIDYTEXT B-3 TT-5 Settings General has no room-name row when the name is absent", async ({page}) => {
  // Use the mock server config, including running display_name; P6 stubs only worker settings.
  await page.unrouteAll({behavior: "wait"});
  await page.request.post(`${mock}/test/project-config`, {data: {display_name: null}});
  await load(page);
  const dialog = await settings(page);
  await expect.soft(dialog.getByRole("group", {name: "Room name", exact: true})).toHaveCount(0);
  await expect.soft(dialog.locator(".project-name-value")).toHaveCount(0);
});

test("TIDYTEXT B-3 TT-6 channel details: description appears once in its row", async ({page}) => {
  const room = await (await page.request.get(`${mock}/test/snapshot`)).json();
  room.caller = {role: "agent", member_id: "mem_codex"};
  await page.request.post(`${mock}/test/snapshot`, {data: room});
  await load(page);
  await page.getByRole("button", {name: "Channel details", exact: true}).click();
  const sheet = page.getByRole("dialog", {name: "# global", exact: true});
  await expect(sheet.getByRole("heading", {name: "# global", exact: true})).toBeVisible();
  await expect.soft(sheet.getByText("Room-wide coordination", {exact: true})).toHaveCount(1);
  await expect(sheet.locator("dt").filter({hasText: /^Description$/}).locator("xpath=following-sibling::dd[1]")).toHaveText("Room-wide coordination");
});

test("TIDYTEXT B-3 TT-7 Plugins tab: starts with release status, Diagnostics retains Plugins", async ({page}) => {
  await load(page);
  const dialog = await settings(page);
  await dialog.getByRole("tab", {name: "Plugins", exact: true}).click();
  const panel = dialog.getByRole("tabpanel");
  await expect(panel.getByText("No Teamup releases are available yet.", {exact: true})).toBeVisible();
  await expect.soft(panel.getByRole("heading", {name: "Plugins", exact: true})).toHaveCount(0);
  await expect(panel.locator(".plugin-list")).toBeVisible();
  await dialog.getByRole("tab", {name: "Diagnostics", exact: true}).click();
  await expect(dialog.getByRole("tabpanel").getByRole("heading", {name: "Plugins", exact: true})).toBeVisible();
});
