import AxeBuilder from "@axe-core/playwright";
import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {settleSeen} from "./seen-helpers";

// Spec UIFIX2 acceptance A-1..A-8 (page.md CH-5, MB-2, MD-3, KA-5, table 5.5, R-48,
// CO-18, P-7, CO-25, R-49, UI-23). Oracles are the spec's texts and states.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? "4179"}`;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterEach(async ({request}) => {await request.post(`${mock}/test/reset`);});

async function ready(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await settleSeen(page);
}

test("A-1 a channel creation with a lost answer can be closed; the channel appears; reopening shows Retry", async ({page, request}, info) => {
  test.skip(info.project.name !== "desktop", "desktop administration flow");
  const original = await (await request.get(`${mock}/test/snapshot`)).json();
  let attempts = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/channels"), async route => {
    if (route.request().method() !== "POST") return route.continue();
    attempts++;
    const body = route.request().postDataJSON();
    const channel = {id: "chn_lost_a1", ...body, global: false, status: "active", revision: 1, created_at: "2026-11-03T12:00:00Z", updated_at: "2026-11-03T12:00:00Z"};
    await request.post(`${mock}/test/snapshot?notify=0`, {data: {...original, through_sequence: original.through_sequence + 1, channels: [...original.channels, channel]}});
    await request.post(`${mock}/test/p6-event`, {data: {event_type: "channel.created", resource_type: "channel", resource_id: channel.id}});
    return route.fulfill({status: 502, headers: {"Content-Type": "application/json", "X-Teamup-Proxy-Admission": "unknown"}, body: JSON.stringify({error: {code: "upstream_unavailable"}})});
  });
  await ready(page);
  await page.getByRole("button", {name: "New channel"}).click();
  const dialog = page.getByRole("dialog", {name: "New channel"});
  await dialog.getByRole("textbox", {name: "Name", exact: true}).first().fill("lost-answer");
  await dialog.getByRole("textbox", {name: "Description", exact: true}).first().fill("Answer is lost");
  await dialog.getByRole("button", {name: "Create", exact: true}).click();
  await expect(dialog.getByRole("button", {name: "Retry exact channel creation"})).toBeVisible();
  expect(attempts).toBe(1);
  const close = dialog.getByRole("button", {name: "Close", exact: true});
  await expect(close, "Close stays enabled while the creation is uncertain").toBeEnabled();
  await close.click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator(".channel-button").filter({hasText: "# lost-answer"}), "the created channel appears with no reload").toBeVisible();
  await page.getByRole("button", {name: "New channel"}).click();
  await expect(dialog.getByRole("button", {name: "Retry exact channel creation"})).toBeVisible();
  await expect(dialog.getByRole("status")).toContainText("lost-answer");
});

function mention(index: number, base: number) {
  return {id: `msg_m2_${String(index).padStart(2, "0")}`, accepted_sequence: base + 1 + index, sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["human_peer"],
    content: {format: "text/markdown", text: `Mention ${index} @Owner`}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-18T12:00:00Z", read_state: [],
    mentions: [{start: 9 + String(index).length, length: 6, kind: "member", id: "human_self", name: "Owner", state: "active", source: "explicit"}]};
}
async function append(request: APIRequestContext, message: unknown) {
  expect((await request.post(`${mock}/test/append-message`, {data: message})).ok()).toBe(true);
}

test("A-2 Mentions keeps two loaded older pages when a new mention arrives", async ({page, request}, info) => {
  await ready(page);
  const base = (await (await request.get(`${mock}/test/snapshot`)).json()).through_sequence as number;
  for (let index = 0; index < 45; index++) await append(request, mention(index, base));
  if (info.project.name === "phone") await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "Mentions", exact: true}).click();
  const rows = page.locator(".mentions-view li");
  await expect(rows).toHaveCount(20);
  await page.getByRole("button", {name: "Load older mentions"}).click();
  await expect(rows).toHaveCount(40);
  await page.getByRole("button", {name: "Load older mentions"}).click();
  await expect(rows).toHaveCount(45);
  await append(request, mention(45, base));
  await expect(rows.first()).toContainText("Mention 45");
  await expect(rows, "all 46 rows remain listed").toHaveCount(46);
  const texts = await rows.evaluateAll(nodes => nodes.map(node => (node.textContent ?? "").match(/Mention (\d+)/)?.[1]));
  expect(new Set(texts).size, "no duplicates").toBe(46);
  expect(texts.map(Number), "newest first").toEqual(Array.from({length: 46}, (_, i) => 45 - i));
});

test("A-3 Markdown tables are focusable scroll areas without a region role or name", async ({page, request}) => {
  const table = (tag: string) => `| ${tag} A | ${tag} B |\n| --- | --- |\n| 1 | 2 |`;
  await append(request, {id: "msg_two_tables", accepted_sequence: 90, sender_member_id: "mem_claude", channel_id: "chn_global", recipient_member_ids: ["human_self"],
    content: {format: "text/markdown", text: `First\n\n${table("One")}\n\nSecond\n\n${table("Two")}`}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-13T18:35:00Z", read_state: []});
  await ready(page);
  const message = page.locator('#message-scroller [data-message-id="msg_two_tables"]');
  await message.scrollIntoViewIfNeeded();
  const areas = message.locator("div.table-scroll");
  await expect(areas).toHaveCount(2);
  for (let index = 0; index < 2; index++) {
    const area = areas.nth(index);
    await expect(area).not.toHaveAttribute("role", /.*/);
    await expect(area).not.toHaveAttribute("aria-label", /.*/);
    await expect(area).not.toHaveAttribute("aria-labelledby", /.*/);
    await expect(area).toHaveAttribute("tabindex", "0");
  }
  await areas.first().focus();
  await expect(areas.first()).toBeFocused();
  const axe = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"]).analyze();
  expect(axe.violations.filter(v => /landmark|region/.test(v.id)), "no duplicate-region finding").toEqual([]);
});

for (const status of [404, 500] as const) {
  test(`A-4 a restart setting read ${status} offers Retry, and Retry shows the restart select once the room recovers`, async ({page, request}) => {
    await request.post(`${mock}/test/at12`, {data: {setting: {mode: String(status)}}});
    await ready(page);
    await page.getByRole("button", {name: "Settings", exact: true}).click();
    const panel = page.getByRole("dialog", {name: "Settings", exact: true});
    await panel.getByRole("tab", {name: "Room", exact: true}).click();
    const error = panel.getByRole("alert").filter({hasText: "Couldn't load restart behavior"});
    await expect(error).toBeVisible();
    const retry = error.getByRole("button", {name: "Retry", exact: true});
    await expect(retry).toBeVisible();
    await request.post(`${mock}/test/at12`, {data: {setting: {mode: "absent"}}});
    await retry.click();
    await expect(panel.getByRole("combobox", {name: "Managed agents after the server restarts", exact: true})).toHaveValue("last_state");
    await expect(error).toHaveCount(0);
  });
}

async function openChannelDetails(page: Page, name: string) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
  await page.getByRole("button", {name: /^(Edit channel|Channel details)$/}).click();
  return page.getByRole("dialog", {name: /^# /});
}

for (const arm of ["500", "lost answer"] as const) {
  test(`A-5 a channel name save that ends in ${arm} shows the failure with Retry, sending the same change`, async ({page}) => {
    const bodies: string[] = [];
    await ready(page);
    await page.route(url => /\/api\/v1\/channels\/chn_webui$/.test(url.pathname), route => {
      if (route.request().method() !== "PATCH") return route.continue();
      bodies.push(route.request().postData() ?? "");
      if (arm === "500") return route.fulfill({status: 500, contentType: "application/json", body: JSON.stringify({error: {code: "internal_error"}})});
      return route.abort("failed");
    });
    const dialog = await openChannelDetails(page, "webui");
    const form = dialog.locator("form.channel-settings");
    await form.getByRole("textbox", {name: "Name", exact: true}).fill("webui-renamed");
    await form.getByRole("button", {name: "Save", exact: true}).click();
    const retry = dialog.getByRole("button", {name: "Retry", exact: true});
    await expect(dialog.getByRole("alert")).toBeVisible();
    await expect(retry).toBeVisible();
    expect(bodies).toHaveLength(1);
    await retry.click();
    await expect.poll(() => bodies.length).toBe(2);
    expect(bodies[1], "Retry sends the same change").toBe(bodies[0]);
  });
}

test("A-5 a 409 refusal of a channel name save shows no Retry", async ({page}) => {
  await ready(page);
  await page.route(url => /\/api\/v1\/channels\/chn_webui$/.test(url.pathname), route => {
    if (route.request().method() !== "PATCH") return route.continue();
    return route.fulfill({status: 409, contentType: "application/json", body: JSON.stringify({error: {code: "revision_conflict"}})});
  });
  const dialog = await openChannelDetails(page, "webui");
  const form = dialog.locator("form.channel-settings");
  await form.getByRole("textbox", {name: "Name", exact: true}).fill("webui-renamed");
  await form.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog.getByRole("alert")).toBeVisible();
  await expect(dialog.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
});

test("A-6 Remove permanently is the destructive button when removing a file from inside a message", async ({page, request}) => {
  const entry = {id: "att_a6", file_name: "a6.log", media_type: "text/plain", size_bytes: 1001, sha256: "a".repeat(64), removed: false, message_id: "msg_a6_files",
    channel_id: "chn_ops", sender_member_id: "mem_codex", created_at: "2026-10-13T20:00:00Z", accepted_sequence: 100, base64: Buffer.from("log").toString("base64")};
  await request.post(`${mock}/test/attachments`, {data: {entries: [entry]}});
  await request.post(`${mock}/test/append-message`, {data: {id: "msg_a6_files", accepted_sequence: 81, sender_member_id: "mem_codex", channel_id: "chn_ops",
    recipient_member_ids: ["human_self"], content: {format: "text/plain", text: "A file in operations"}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-13T20:00:00Z", read_state: [], attachments: [entry]}});
  await ready(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: "# ops"}).click();
  const message = page.locator('#message-scroller [data-message-id="msg_a6_files"]');
  await message.getByRole("button", {name: "Remove attachment a6.log", exact: true}).click();
  const confirmation = page.getByRole("dialog", {name: "Remove a6.log?", exact: true});
  await expect(confirmation).toBeVisible();
  await expect(confirmation.getByRole("button", {name: "Remove permanently", exact: true})).toHaveAttribute("data-variant", "destructive");
});

test("A-7 after a lost send's Retry is admitted the recipients return to the channel default and the box is empty", async ({page, request}) => {
  await ready(page);
  const {clearDefaultRecipients, chooseRecipient} = await import("./composer-helpers");
  const chips = page.locator(".recipient-chips li");
  await expect(chips, "setup: the default is Everyone").toHaveText(["Everyone in # global"]);
  await clearDefaultRecipients(page);
  await chooseRecipient(page, "human_peer");
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Lost then retried");
  await request.post(`${mock}/test/lose-next-message-response`);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const retry = page.locator(".composer").getByRole("button", {name: "Retry", exact: true});
  await expect(retry).toBeVisible();
  await retry.click();
  await expect(retry).toHaveCount(0);
  await expect(chips).toHaveText(["Everyone in # global"]);
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toHaveValue("");
});

test("A-8 a channel-dialog save error, a plugin action error and a plugin-list read error can each be dismissed", async ({page}) => {
  await ready(page);
  const requests: string[] = [];
  page.on("request", r => {if (r.method() !== "GET" || /\/api\/v1\/plugins$/.test(new URL(r.url()).pathname)) requests.push(`${r.method()} ${new URL(r.url()).pathname}`);});
  // channel dialog save
  let patchFails = true;
  await page.route(url => /\/api\/v1\/channels\/chn_webui$/.test(url.pathname), route => {
    if (route.request().method() !== "PATCH" || !patchFails) return route.continue();
    return route.fulfill({status: 500, contentType: "application/json", body: JSON.stringify({error: {code: "internal_error"}})});
  });
  const dialog = await openChannelDetails(page, "webui");
  const form = dialog.locator("form.channel-settings");
  await form.getByRole("textbox", {name: "Description", exact: true}).fill("Changed for A-8");
  await form.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog.getByRole("alert")).toBeVisible();
  let before = requests.length;
  await dialog.getByRole("button", {name: "Dismiss error", exact: true}).click();
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  expect(requests.length, "dismissing sends no request").toBe(before);
  patchFails = false;
  await form.getByRole("button", {name: "Save", exact: true}).click();
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  await dialog.getByRole("button", {name: "Close", exact: true}).click();
  // plugin list read, then a plugin action
  let readFails = true, actionFails = true;
  const list = {plugins: [{plugin_id: "teamup.discord-bridge", component_kind: "service", state: "registered", enabled: false, enablement_revision: 1, restart_needed: false, managed_adapters: []}]};
  await page.route(url => /\/api\/v1\/plugins$/.test(url.pathname), route => readFails
    ? route.fulfill({status: 500, contentType: "application/json", body: JSON.stringify({error: {code: "internal_error"}})}) : route.fulfill({json: list}));
  await page.route(url => /\/api\/v1\/plugins\/.+/.test(url.pathname), route => route.request().method() !== "GET" && actionFails
    ? route.fulfill({status: 500, contentType: "application/json", body: JSON.stringify({error: {code: "internal_error"}})}) : route.fulfill({json: {ok: true}}));
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const settings = page.getByRole("dialog", {name: "Settings", exact: true});
  await settings.getByRole("tab", {name: "Plugins", exact: true}).click();
  await expect(settings.getByRole("alert")).toBeVisible();
  before = requests.length;
  await settings.getByRole("button", {name: "Dismiss error", exact: true}).click();
  await expect(settings.getByRole("alert")).toHaveCount(0);
  expect(requests.length, "dismissing sends no request").toBe(before);
  readFails = false;
  // The list is read again when the tab is opened afresh (PL-1).
  await settings.getByRole("button", {name: "Close", exact: true}).click();
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  await settings.getByRole("tab", {name: "Plugins", exact: true}).click();
  await expect(settings.locator(".plugin-row").first()).toBeVisible();
  await expect(settings.getByRole("alert")).toHaveCount(0);
  await settings.locator(".plugin-row").filter({hasText: "Discord bridge"}).getByRole("button", {name: "Turn on"}).click();
  await expect(settings.getByRole("alert")).toBeVisible();
  before = requests.length;
  await settings.getByRole("button", {name: "Dismiss error", exact: true}).click();
  await expect(settings.getByRole("alert")).toHaveCount(0);
  expect(requests.length, "dismissing sends no request").toBe(before);
  actionFails = false;
});
