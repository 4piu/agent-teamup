import {openSettings as openRoomSettings} from "./phone-controls";
// PAGETIDY (AT-319) B-1 to B-5: a real room and Web UI, desktop and phone. Oracles: the spec's TD-1 to TD-13 and layouts TD-L1, TD-L2.
// Row geometry is read from the row element (`.channel-row`); the badge's right edge must sit at that row's right padding.
import {expect, type Locator, type Page, type Request} from "@playwright/test";
import {automatic, channel, navigation, paint, test, type ReadscrollRoom} from "./readscroll-fixture";

const touchDevice = (page: Page) => page.evaluate(() => matchMedia("(hover: none)").matches);
const rowOf = (page: Page, name: string) => page.locator(".channel-row").filter({has: page.locator(".channel-button").filter({hasText: new RegExp(`^# ${name}$`)})});
const linkOf = (row: Locator) => row.locator(".channel-button");
const badgeOf = (row: Locator) => row.getByRole("button", {name: /^Jump to first unread in # /});
const actionsOf = (row: Locator) => row.getByRole("button", {name: /^Actions for # /});
const pencilOf = (row: Locator) => row.getByRole("button", {name: /^Edit # /});
/** A phone's drawer slides in; measure only once it rests (the sidebar-order cases wait the same way). */
async function settled(page: Page) {
  await navigation(page);
  if ((page.viewportSize()?.width ?? 1280) < 600) await expect.poll(() => page.locator("#channel-panel").evaluate(element => Math.round(element.getBoundingClientRect().x))).toBe(0);
}
/** Painted and takes space: Playwright counts opacity 0 as visible, so read the style too. */
async function shown(target: Locator): Promise<boolean> {
  if (await target.count() === 0) return false;
  return target.first().evaluate(element => {
    const box = element.getBoundingClientRect(), style = getComputedStyle(element);
    return box.width > 0 && box.height > 0 && style.visibility !== "hidden" && style.display !== "none" && Number(style.opacity) > 0;
  });
}
async function edges(row: Locator) {
  return row.evaluate(element => {
    const box = element.getBoundingClientRect(), padding = parseFloat(getComputedStyle(element).paddingRight);
    return {right: box.right, paddingRight: padding, height: box.height, contentRight: box.right - padding};
  });
}
const rightOf = async (target: Locator) => { const box = (await target.boundingBox())!; return box.x + box.width; };

/** Three channels in a known state: `quiet` (open, all read), `busy-a` and `busy-b` (12 unread each). */
async function seedThree(f: ReadscrollRoom) {
  const quiet = await f.seed("quiet", 0, 0), a = await f.seed("busy-a", 14, 12), b = await f.seed("busy-b", 14, 12);
  return {quiet, a, b};
}

test("PAGETIDY B-1 channel rows: the badge flush right, one ⋯ in its place, no pencil, the header's Edit stays", async ({page, readscroll: f}, info) => {
  const {quiet, a, b} = await seedThree(f);
  await f.open(page); await automatic(page, false); await channel(page, quiet.name); await settled(page);
  await info.attach("row-geometry.json", {contentType: "application/json", body: JSON.stringify(await page.locator(".channel-row").evaluateAll(rows => rows.map(row => ({html: row.outerHTML.slice(0, 600), box: row.getBoundingClientRect().toJSON(), padding: getComputedStyle(row).paddingRight, kids: [...row.querySelectorAll("*")].map(k => ({c: String(k.className).slice(0, 40), r: k.getBoundingClientRect().right, w: k.getBoundingClientRect().width}))}))), null, 1)});
  const touch = await touchDevice(page);
  const unreadRows = [rowOf(page, a.name), rowOf(page, b.name)], quietRow = rowOf(page, quiet.name);
  const rest: Array<{name: string; badgeRight: number; contentRight: number; height: number}> = [];
  for (const [name, row] of [[a.name, unreadRows[0]], [b.name, unreadRows[1]]] as const) {
    const edge = await edges(row);
    expect(await shown(badgeOf(row)), `${name}: the unread badge shows at rest`).toBe(true);
    expect(await shown(pencilOf(row)) || await pencilOf(row).count() > 0, `${name}: no pencil on a channel row`).toBe(false);
    rest.push({name, badgeRight: await rightOf(badgeOf(row)), contentRight: edge.contentRight, height: edge.height});
  }
  expect(Math.abs(rest[0].badgeRight - rest[1].badgeRight), "badges' right edges equal across rows (±1 px)").toBeLessThanOrEqual(1);
  for (const entry of rest) expect(Math.abs(entry.badgeRight - entry.contentRight), `${entry.name}: badge right edge at the row's right padding`).toBeLessThanOrEqual(1);
  expect(await pencilOf(quietRow).count(), "the open channel has no pencil either").toBe(0);
  expect(await shown(badgeOf(quietRow)), "the open, all-read channel has no badge").toBe(false);
  // The header's button stays (TD-5), once.
  await expect(page.getByRole("button", {name: /^(Edit channel|Channel details)$/})).toHaveCount(1);

  const gap = async (row: Locator) => (await badgeOf(row).boundingBox())!.x - await rightOf(actionsOf(row));
  if (touch) {
    // TD-2: on touch the ⋯ shows on the open channel's row only, beside its badge (4 px gap, ⋯ to the left).
    await channel(page, a.name); await settled(page);
    const open = rowOf(page, a.name);
    expect(await shown(badgeOf(open)), "touch: the open row keeps its badge").toBe(true);
    expect(await shown(actionsOf(open)), "touch: ⋯ on the open channel's row").toBe(true);
    expect(Math.abs(await gap(open) - 4), "touch: ⋯ is 4 px left of the badge").toBeLessThanOrEqual(1);
    expect(Math.abs(await rightOf(badgeOf(open)) - (await edges(open)).contentRight), "touch: the badge stays at the right padding").toBeLessThanOrEqual(1);
    expect(await shown(actionsOf(rowOf(page, b.name))), "touch: no ⋯ on another row").toBe(false);
    const hit = (await actionsOf(open).boundingBox())!;
    expect(hit.width, "touch: ⋯ hit area is at least 44 px wide (KA-8)").toBeGreaterThanOrEqual(44);
    expect(hit.height, "touch: ⋯ hit area is at least 44 px high (KA-8)").toBeGreaterThanOrEqual(44);
    await expect(page.locator(".channel-row").getByRole("button", {name: /^Drag # .* to reorder$/}), "touch: no row has a drag handle").toHaveCount(0);
    // The open row is as tall as the ⋯ needs (at least 44 px, as on main); other rows keep their height.
    expect((await edges(open)).height, "touch: the open row holds the ⋯").toBeGreaterThanOrEqual(44);
    expect((await edges(rowOf(page, b.name))).height, "touch: other rows keep their height").toBeCloseTo(rest[1].height, 0);
    const rowBox = (await open.boundingBox())!, badgeBox = (await badgeOf(open).boundingBox())!;
    expect(hit.x >= rowBox.x - 0.5 && hit.y >= rowBox.y - 0.5 && hit.x + hit.width <= rowBox.x + rowBox.width + 0.5 && hit.y + hit.height <= rowBox.y + rowBox.height + 0.5, "touch: ⋯ sits inside its row").toBe(true);
    expect(hit.x + hit.width, "touch: ⋯ does not overlap the badge").toBeLessThanOrEqual(badgeBox.x + 0.5);
    await channel(page, quiet.name); await settled(page);
    expect(await shown(actionsOf(quietRow)), "touch: ⋯ at the right padding when the open row has no badge").toBe(true);
    expect(Math.abs(await rightOf(actionsOf(quietRow)) - (await edges(quietRow)).contentRight)).toBeLessThanOrEqual(1);
    return;
  }
  // Pointer: at rest no ⋯; on hover or focus the ⋯ shows left of the badge, which stays visible and unmoved.
  for (const [row, how] of [[unreadRows[0], "hover"], [unreadRows[1], "focus"]] as const) {
    expect(await shown(actionsOf(row)), "at rest: no ⋯").toBe(false);
    const before = (await edges(row)).height, badgeBefore = await badgeOf(row).boundingBox();
    if (how === "hover") await row.hover(); else await linkOf(row).focus();
    await expect.poll(() => shown(actionsOf(row)), {message: `${how}: ⋯ shows`}).toBe(true);
    expect(await shown(badgeOf(row)), `${how}: the badge stays visible`).toBe(true);
    const badgeAfter = (await badgeOf(row).boundingBox())!;
    expect(Math.abs(badgeAfter.x - badgeBefore!.x) + Math.abs(badgeAfter.y - badgeBefore!.y), `${how}: the badge does not move`).toBeLessThanOrEqual(1);
    expect(Math.abs(await gap(row) - 4), `${how}: ⋯'s right edge is 4 px left of the badge`).toBeLessThanOrEqual(1);
    expect((await edges(row)).height, `${how}: the row's height is unchanged`).toBeCloseTo(before, 0);
    expect(await pencilOf(row).count(), `${how}: still no pencil`).toBe(0);
  }
  // Without a badge the ⋯ sits at the right padding.
  await quietRow.hover();
  await expect.poll(() => shown(actionsOf(quietRow))).toBe(true);
  expect(Math.abs(await rightOf(actionsOf(quietRow)) - (await edges(quietRow)).contentRight), "no badge: ⋯ at the right padding").toBeLessThanOrEqual(1);
  expect(await pencilOf(quietRow).count()).toBe(0);
  // The badge stays its own control: a click on it, with the row hovered, jumps to that channel's first unread.
  await badgeOf(unreadRows[0]).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${a.name}`);
});

test("PAGETIDY B-2 right-click and long press open the row menu where the pointer is", async ({page, readscroll: f}) => {
  const {quiet, a} = await seedThree(f);
  await f.open(page); await automatic(page, false); await channel(page, quiet.name); await settled(page);
  const touch = await touchDevice(page);
  const target = rowOf(page, a.name);
  const rowMenu = page.getByRole("menu").or(page.getByRole("dialog", {name: new RegExp(`^Actions for # ${a.name}$`)}));
  const heading = page.locator("#messages-heading");
  if (!touch) {
    await page.evaluate(() => {
      (window as unknown as {__ctx: boolean[]}).__ctx = [];
      window.addEventListener("contextmenu", event => (window as unknown as {__ctx: boolean[]}).__ctx.push(event.defaultPrevented));
    });
    const prevented = () => page.evaluate(() => (window as unknown as {__ctx: boolean[]}).__ctx.at(-1));
    const box = (await target.boundingBox())!, point = {x: box.x + 60, y: box.y + box.height / 2};
    await target.click({button: "right", position: {x: 60, y: box.height / 2}});
    await expect(rowMenu.first(), "the menu opens").toBeVisible();
    // The menu's entrance motion has to finish before its place is read.
    await expect.poll(async () => { const box = (await rowMenu.first().boundingBox())!; return Math.max(Math.abs(box.x - point.x), Math.abs(box.y - point.y)); }, {message: "opens at the pointer", timeout: 2000}).toBeLessThanOrEqual(2);
    expect(await prevented(), "the browser's own menu is prevented over the row").toBe(true);
    await expect(rowMenu.first().getByRole("menuitem", {name: /^(Edit channel|Channel details)$/})).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(rowMenu).toHaveCount(0);
    await expect(linkOf(target), "Escape returns focus to the row's channel link").toBeFocused();
    await expect(heading, "right-click does not open the channel").toHaveText(`# ${quiet.name}`);

    // Near the window's bottom-right: the menu stays inside the window. The window is made short so the row sits at its foot.
    await page.setViewportSize({width: page.viewportSize()!.width, height: 360});
    await paint(page);
    const rows = page.locator(".channel-row"), last = rows.last();
    await last.scrollIntoViewIfNeeded();
    const lastBox = (await last.boundingBox())!;
    await last.click({button: "right", position: {x: lastBox.width - 4, y: lastBox.height - 3}});
    await expect(rowMenu.first()).toBeVisible();
    const near = (await rowMenu.first().boundingBox())!, view = page.viewportSize()!;
    expect(near.x, "inside the window (left)").toBeGreaterThanOrEqual(0);
    expect(near.y, "inside the window (top)").toBeGreaterThanOrEqual(0);
    expect(near.x + near.width, "inside the window (right)").toBeLessThanOrEqual(view.width);
    expect(near.y + near.height, "inside the window (bottom)").toBeLessThanOrEqual(view.height);
    await page.keyboard.press("Escape");
    await page.setViewportSize({width: view.width, height: 900});
    // Elsewhere in the page the browser's menu stays: the conversation is not a channel row.
    await page.locator("#message-scroller").click({button: "right", position: {x: 40, y: 20}});
    expect(await prevented(), "right-click on the conversation keeps the browser's menu").toBe(false);
    await expect(rowMenu).toHaveCount(0);
    return;
  }
  // Touch: a long press (500 ms, still) opens the menu and does not open the channel; a short tap opens the channel.
  const cdp = await page.context().newCDPSession(page);
  const box = (await target.boundingBox())!, x = Math.round(box.x + 80), y = Math.round(box.y + box.height / 2);
  await cdp.send("Input.dispatchTouchEvent", {type: "touchStart", touchPoints: [{x, y}]});
  await page.waitForTimeout(700);
  await cdp.send("Input.dispatchTouchEvent", {type: "touchEnd", touchPoints: []});
  await expect(rowMenu.first(), "a long press opens the menu").toBeVisible();
  await expect(heading, "a long press does not open the channel").toHaveText(`# ${quiet.name}`);
  await page.keyboard.press("Escape");
  await expect(rowMenu).toHaveCount(0);
  await expect(linkOf(target), "Escape returns focus to the row's channel link").toBeFocused();
  await settled(page);
  await linkOf(target).tap();
  await expect(heading, "a short tap opens the channel").toHaveText(`# ${a.name}`);
});

test("PAGETIDY B-3 no Next unread channel button; N opens the next unread channel in sidebar order", async ({page, readscroll: f}) => {
  const {quiet, a, b} = await seedThree(f);
  await f.open(page); await automatic(page, false); await channel(page, quiet.name); await settled(page);
  const order = await page.locator(".channel-row").evaluateAll(nodes => nodes.map(node => node.querySelector(".channel-button")?.textContent?.trim()));
  const unread = [`# ${a.name}`, `# ${b.name}`];
  const expected = order.slice(order.indexOf(`# ${quiet.name}`) + 1).find(name => unread.includes(name!)) ?? order.find(name => unread.includes(name!));
  await channel(page, quiet.name); // closes a phone drawer
  await expect(page.getByRole("button", {name: /^Next unread channel/})).toHaveCount(0);
  await page.locator("#message-scroller").focus(); await page.keyboard.press("N");
  await expect(page.locator("#messages-heading")).toHaveText(expected!);
});

const tabNames = (panel: Locator) => panel.getByRole("tab").allTextContents();
async function openSettings(page: Page) {
  await openRoomSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await expect(panel).toBeVisible();
  return panel;
}

test("PAGETIDY B-4 Settings tabs and General for the operator; Room owns Room name", async ({page, readscroll: f}) => {
  await f.open(page);
  const panel = await openSettings(page);
  const tabs = await tabNames(panel);
  expect(tabs, "tab order").toEqual(["General", "Room", "Access", "Attachments", "Plugins", "Diagnostics"].filter(name => tabs.includes(name)));
  expect(tabs.slice(0, 3)).toEqual(["General", "Room", "Access"]);
  await expect(panel.getByRole("tab", {name: "General", exact: true}), "Settings opens on General").toHaveAttribute("aria-selected", "true");
  for (const section of ["Appearance", "Notifications", "Messages"]) await expect(panel.getByText(section, {exact: true}).first(), `General holds ${section}`).toBeVisible();
  for (const gone of ["Room instructions", "Managed agents after the server restarts", "Stop an unused room after", "Longest message"]) await expect(panel.getByText(gone, {exact: true}), `General holds no ${gone}`).toHaveCount(0);
  await expect(panel.getByRole("group", {name: "Room name", exact: true}), "General has no room-name row").toHaveCount(0);
  await panel.getByRole("tab", {name: "Room", exact: true}).click();
  await expect(panel.getByRole("tab", {name: "Room", exact: true})).toHaveAttribute("aria-selected", "true");
  await expect(panel.getByRole("textbox", {name: "Room name", exact: true})).toBeVisible();
});

// ---------------------------------------------------------------- B-5: the Room tab on a real room

const GROUPS: Array<[string, Array<[string, string]>]> = [
  ["", [["display_name", "Room name"], ["on_demand", "Start and stop the room automatically"], ["idle_timeout_ms", "Stop an unused room after"], ["allow_dismissed_rejoin", "Let removed agents join again"]]],
  ["Messages and delivery", [["max_message_bytes", "Longest message"], ["land_message_count", "Messages shown per delivery"], ["excerpt_bytes", "Excerpt length"], ["max_tool_result_bytes", "Largest result shown to an agent"]]],
  ["", [["normal_delay_ms", "Wait before a normal message wakes its recipient"], ["low_delay_ms", "Wait before a low message wakes its recipient"], ["fetch_interval_ms", "How often agents check for mail"]]],
  ["Attachments and usage", [["max_attachment_bytes", "Largest attached file"], ["max_message_attachments", "Files per message"], ["attachments_warn_bytes", "Warn when attachments use more than"]]],
  ["", [["usage_warn_percent", "Warn when an app's usage reaches"]]],
  ["Logs and backups", [["log_max_bytes", "Start a new log file at"], ["log_keep", "Old log files kept"], ["backup_keep", "Backups kept"]]],
  ["Advanced", [["connection_timeout_ms", "Close a silent connection after"], ["dormant_probe_interval_ms", "How often a waiting app looks for the room"], ["event_batch_window_ms", "Gather events for"],
    ["event_retention_ms", "Keep the change log for"], ["max_replay_events", "Most changes caught up one by one"], ["idempotency_ttl_ms", "Remember retried requests for"],
    ["service_change_rate_per_s", "Plugin changes per second"], ["service_change_burst", "Plugin changes in one burst"], ["format_version", "Settings file format"]]]
];

test("PAGETIDY B-5 the Room tab: groups, labels, units, bounds, Never, Save and Default on a real room", async ({page, readscroll: f}) => {
  await f.open(page);
  const panel = await openSettings(page);
  await expect(panel.getByRole("tab", {name: "Room", exact: true}), "the operator has a Room tab").toBeVisible();
  await panel.getByRole("tab", {name: "Room", exact: true}).click();
  await expect(panel.getByRole("tab", {name: "Room", exact: true})).toHaveAttribute("aria-selected", "true");

  await panel.getByRole("button", {name: /^Advanced/}).click();

  // TD-10, TD-13: every heading and entry in the table's order; each with its label; ST-9 removes raw key hint text.
  let previous = -1;
  for (const [heading, entries] of GROUPS) {
    if (heading) {
      const title = panel.getByText(heading, {exact: true}).first();
      await expect(title, `heading ${heading}`).toBeVisible();
    }
    for (const [key, label] of entries) {
      const labelBox = panel.getByText(label, {exact: true}).first(), keyBox = panel.getByText(key, {exact: true});
      await expect(labelBox, `label ${label}`).toBeVisible();
      await expect(keyBox.filter({visible:true}), `ST-9: no key hint ${key}`).toHaveCount(0);
    }
  }
  // Order: read every label's document position in one pass.
  const positions = await panel.locator("[role=tabpanel]").evaluate((root, labels) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT), found = new Map<string, number>();
    let index = 0;
    for (let node = walker.nextNode(); node; node = walker.nextNode()) { const text = node.textContent?.trim() ?? ""; if (labels.includes(text) && !found.has(text)) found.set(text, index); index++; }
    return labels.map(label => found.get(label) ?? -1);
  }, GROUPS.flatMap(([heading, entries]) => [...(heading ? [heading] : []), ...entries.map(([, label]) => label)]));
  for (const position of positions) { expect(position, "every heading and label is present").toBeGreaterThanOrEqual(0); expect(position, "table order").toBeGreaterThan(previous); previous = position; }

  const entry = (key: string) => panel.locator(`[data-config-key="${key}"]`);
  const numberOf = (key: string) => entry(key).getByRole("textbox").or(entry(key).getByRole("spinbutton")).first();
  const save = (key: string) => entry(key).getByRole("button", {name: "Save", exact: true});
  const unitOf = (key: string) => entry(key).getByRole("combobox");
  async function pick(key: string, unit: string) {
    const control = unitOf(key);
    if (await control.evaluate(element => element.tagName === "SELECT")) await control.selectOption({label: unit});
    else { await control.click(); await page.getByRole("option", {name: unit, exact: true}).click(); }
  }
  const puts: Array<{key: string; value: unknown}> = [];
  page.on("request", (request: Request) => {
    if (request.method() !== "PUT" || !new URL(request.url()).pathname.endsWith("/api/v1/config/settings")) return;
    const values = (request.postDataJSON() as {values: Record<string, unknown>}).values;
    for (const [key, value] of Object.entries(values)) puts.push({key, value});
  });

  // Opening units (TD-11) and Save hidden until a change (TD-12), the default in its info bubble (AT-426).
  await expect(numberOf("idle_timeout_ms")).toHaveValue("10");
  await expect(unitOf("idle_timeout_ms")).toHaveValue(/minutes/);
  await expect(save("idle_timeout_ms")).toHaveCount(0);
  await expect(entry("idle_timeout_ms").getByText(/^Default:/)).toHaveCount(0);
  await expect(entry("log_keep").getByText(/^Default:/)).toHaveCount(0);
  const defaultName = "About Stop an unused room after";
  const defaultTip = entry("idle_timeout_ms").getByRole("button", {name: defaultName, exact: true});
  const defaultBubble = page.getByRole("dialog", {name: defaultName, exact: true});
  async function expectIdleDefault() {
    await defaultTip.click();
    await expect(defaultBubble.getByText("Default: 10 minutes", {exact: true})).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(defaultBubble).toBeHidden();
  }
  await expectIdleDefault();

  // 15 minutes: one PUT of 900000; afterwards Save is gone and the default stays the same.
  await numberOf("idle_timeout_ms").fill("15");
  await expect(save("idle_timeout_ms")).toBeVisible();
  await numberOf("idle_timeout_ms").fill("10");
  await expect(save("idle_timeout_ms"), "back to the saved value: Save hides").toHaveCount(0);
  await numberOf("idle_timeout_ms").fill("15");
  await numberOf("idle_timeout_ms").press("Enter"); // Enter saves too
  await expect.poll(() => puts.filter(put => put.key === "idle_timeout_ms").map(put => put.value)).toEqual([900000]);
  await expect(save("idle_timeout_ms")).toHaveCount(0);
  await expectIdleDefault();

  // Longest message 2 MB: past the maximum, shown in its own units, nothing sent.
  const before = puts.length;
  await pick("max_message_bytes", "MB");
  await numberOf("max_message_bytes").fill("2");
  await save("max_message_bytes").click();
  await expect(entry("max_message_bytes").getByText("Use 1 KB to 1 MB.", {exact: true})).toBeVisible();
  await page.waitForTimeout(500);
  expect(puts.length, "an out-of-range value sends nothing").toBe(before);
  // Back to the saved value clears the edit.
  await pick("max_message_bytes", "KB"); await numberOf("max_message_bytes").fill("16");
  await expect(save("max_message_bytes")).toHaveCount(0);

  // Other bounds: a percent, and a count with only a minimum.
  await numberOf("usage_warn_percent").fill("150"); await save("usage_warn_percent").click();
  await expect(entry("usage_warn_percent").getByText("Use 1 to 100.", {exact: true})).toBeVisible();
  await numberOf("usage_warn_percent").fill("80");
  await numberOf("max_message_attachments").fill("0"); await save("max_message_attachments").click();
  await expect(entry("max_message_attachments").getByText("Use at least 1.", {exact: true})).toBeVisible();
  await numberOf("max_message_attachments").fill("10");
  await pick("idle_timeout_ms", "seconds"); await numberOf("idle_timeout_ms").fill("5"); await save("idle_timeout_ms").click();
  await expect(entry("idle_timeout_ms").getByText("Use 10 seconds to 1 day.", {exact: true})).toBeVisible();
  await pick("idle_timeout_ms", "minutes"); await numberOf("idle_timeout_ms").fill("15");
  await expect(save("idle_timeout_ms")).toHaveCount(0);
  expect(puts.length, "still nothing sent for any out-of-range value").toBe(before);

  // Never: the switch disables the number and unit, saves -1; switched off, a number saves its own value.
  const never = entry("low_delay_ms").getByRole("switch", {name: "Never", exact: true}).or(entry("low_delay_ms").getByRole("checkbox", {name: "Never", exact: true})).first();
  await expect(never).not.toBeChecked();
  await never.click();
  await expect(numberOf("low_delay_ms")).toBeDisabled(); await expect(unitOf("low_delay_ms")).toBeDisabled();
  await save("low_delay_ms").click();
  await expect.poll(() => puts.filter(put => put.key === "low_delay_ms").map(put => put.value)).toEqual([-1]);
  await expect(save("low_delay_ms")).toHaveCount(0);
  await never.click();
  await expect(numberOf("low_delay_ms")).toBeEnabled();
  await pick("low_delay_ms", "seconds"); await numberOf("low_delay_ms").fill("30");
  await save("low_delay_ms").click();
  await expect.poll(() => puts.filter(put => put.key === "low_delay_ms").map(put => put.value)).toEqual([-1, 30000]);
});
