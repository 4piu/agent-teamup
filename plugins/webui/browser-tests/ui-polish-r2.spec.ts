import {openSettings as openRoomSettings} from "./phone-controls";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";
import {clearDefaultRecipients} from "./composer-helpers";
import {messageAction} from "./message-actions";
import {openMemberCard, personRow} from "./member-card-helpers";

// UI polish round 2 (owner feedback, 2026-10-21): the contract's C-IDs, one block each.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const worker = "opencode-worker a1b2c3";

async function load(page: Page, members = true) {
  await openPaired(page);
  await expectPageConnected(page);
  if (members && page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("P6 R-35 / C-1: the member card has one CP-4 Conversation footer", async ({page}) => {
  await load(page);
  const card = await openMemberCard(page, personRow(page, worker));
  // CP-4 / WV-17: one Conversation button for this online managed worker;
  // the removed History and More actions controls stay absent.
  const foot = card.locator(".member-card-footer");
  await expect(foot.getByRole("button")).toHaveCount(1);
  await expect(foot.getByRole("button", {name:"Conversation", exact:true})).toBeVisible();
  await expect(card.getByRole("button", {name:"History", exact:true})).toHaveCount(0);
  await expect(card.getByRole("button", {name: "More actions"})).toHaveCount(0);
});

test("C-2: every recipient picker row's content starts at the row's left padding, including Everyone and the group rows", async ({page}) => {
  await load(page);
  // Clear the default recipients so the picker offers Everyone and the members.
  if (page.viewportSize()!.width < 600) await page.keyboard.press("Escape");
  await clearDefaultRecipients(page);
  await page.getByRole("button", {name: "Add recipient", exact: true}).click();
  const picker = page.getByRole("dialog", {name: "Add recipient", exact: true});
  const rows = picker.locator(".recipient-choices button[data-recipient-id]");
  await expect(rows.first()).toBeVisible();
  expect(await rows.count()).toBeGreaterThan(2);
  const offsets = await rows.evaluateAll((buttons) => buttons.map((button) => {
    const style = getComputedStyle(button), box = button.getBoundingClientRect();
    const content = box.left + parseFloat(style.paddingLeft) + parseFloat(style.borderLeftWidth);
    const first = button.firstElementChild ?? button;
    let left = first.getBoundingClientRect().left;
    if (!button.firstElementChild) { const range = document.createRange(); range.selectNodeContents(button); left = range.getBoundingClientRect().left; }
    return {id: (button as HTMLElement).dataset.recipientId, drift: Math.round((left - content) * 10) / 10};
  }));
  for (const row of offsets) expect(Math.abs(row.drift), `row ${row.id}`).toBeLessThanOrEqual(1);
  expect(offsets.some((row) => row.id === "*")).toBe(true);
});

test("C-3 / AT-369: hover and focus reveal ⋯ without moving row content; touch keeps it visible at 44 px", async ({page}, info) => {
  await load(page);
  const rows = page.locator("#roster-panel .person");
  expect(await rows.count()).toBeGreaterThan(3);
  const geometry = () => rows.evaluateAll((items) => items.map((row) => {
    const box = (selector: string) => {
      const element = row.querySelector<HTMLElement>(selector);
      if (!element) return null;
      const {x, y, width, height} = element.getBoundingClientRect();
      return {x, y, width, height};
    };
    const actions = row.querySelector<HTMLElement>(".member-actions");
    const more = row.querySelector(".member-actions .ui-button") as HTMLElement | null;
    const moreBox = more?.getBoundingClientRect();
    const {x, y, width, height} = row.getBoundingClientRect();
    return {row: {x, y, width, height}, head: box(".person-head"), name: box(".person-name"), line: box(".person-line"), badge: box(".person-badge"),
      more: more && moreBox ? {opacity: getComputedStyle(actions!).opacity, x: moreBox.x, y: moreBox.y, width: moreBox.width, height: moreBox.height} : null};
  }));
  if (info.project.name === "phone") {
    // Touch: ⋯ is always visible and retains the standing 44 px target.
    for (const row of (await geometry()).filter((item) => item.more)) {
      expect(row.more!.opacity).toBe("1");
      expect(Math.round(row.more!.width)).toBeGreaterThanOrEqual(44);
      expect(Math.round(row.more!.height)).toBeGreaterThanOrEqual(44);
      expect(row.more!.x + row.more!.width).toBeLessThanOrEqual(row.row!.x + row.row!.width + .5);
    }
    return;
  }
  await page.mouse.move(2, 2);
  const idle = await geometry();
  for (const row of idle.filter((item) => item.more)) expect(row.more!.opacity).toBe("0");
  const target = rows.nth(idle.findIndex((row) => row.more));
  await target.hover();
  const hovered = (await geometry())[idle.findIndex((row) => row.more)];
  const before = idle[idle.findIndex((row) => row.more)];
  expect(hovered.more!.opacity).toBe("1");
  for (const part of ["row", "head", "name", "line", "badge"] as const) {
    expect(Boolean(hovered[part]), `${part} still exists`).toBe(Boolean(before[part]));
    if (!before[part] || !hovered[part]) continue;
    for (const edge of ["x", "y", "width", "height"] as const) expect(Math.abs(hovered[part]![edge] - before[part]![edge]), `${part} ${edge}`).toBeLessThanOrEqual(.5);
  }
  expect(Math.abs(hovered.more!.x - before.more!.x)).toBeLessThanOrEqual(.5);
  expect(Math.abs(hovered.more!.y - before.more!.y)).toBeLessThanOrEqual(.5);
  expect(Math.abs(hovered.row!.height - 56)).toBeLessThanOrEqual(.5);
  const compact = parseFloat(await page.evaluate(() => getComputedStyle(document.documentElement).fontSize)) * 1.75;
  expect(Math.abs(hovered.more!.width - compact)).toBeLessThanOrEqual(.5);
  expect(Math.abs(hovered.more!.height - compact)).toBeLessThanOrEqual(.5);
  // Keyboard focus on ⋯ shows it too; pointer-returned focus alone stays hidden (AT-352).
  await page.mouse.move(2, 2);
  await page.keyboard.press("Tab");
  await target.locator(".member-actions .ui-button").focus();
  await expect(target.locator(".member-actions")).toHaveCSS("opacity", "1");
  const focused = (await geometry())[idle.findIndex((row) => row.more)];
  for (const part of ["row", "head", "name", "line", "badge"] as const) {
    if (!before[part] || !focused[part]) continue;
    for (const edge of ["x", "y", "width", "height"] as const) expect(Math.abs(focused[part]![edge] - before[part]![edge]), `focus ${part} ${edge}`).toBeLessThanOrEqual(.5);
  }
});

// C-4: the decided Settings texts (contract B.4). General and Access show exactly the listed help texts and labels.
async function settingsTab(page: Page, tab: string) {
  await openRoomSettings(page);
  const panel = page.getByRole("dialog", {name: "Settings", exact: true});
  await panel.getByRole("tab", {name: tab, exact: true}).click();
  return panel;
}

test("C-4: General has no help text, and its options explain themselves", async ({page}) => {
  await load(page, false);
  const panel = await settingsTab(page, "General");
  await expect(panel.getByRole("radiogroup", {name: "Theme", exact: true}).getByRole("radio", {name: "System", exact: true})).toBeVisible();
  // P7 R-1/R-9: Room entry meanings and display-name help remain.
  for (const name of ["Appearance", "Notifications", "Messages"]) {
    const section=panel.locator(".ui-form-section").filter({has:page.locator("legend",{hasText:new RegExp(`^${name}$`)})});
    await expect(section).toHaveCount(1);
    await expect(section.locator(".ui-form-help")).toHaveCount(0);
  }
  const labelsOf = (group: string) => panel.getByRole("radiogroup", {name: group, exact: true}).getByRole("radio").evaluateAll((radios) => radios.map((radio) => radio.closest("label")!.textContent!.trim()));
  expect(await labelsOf("Theme")).toEqual(["System", "Light", "Dark"]);
  // ca46296 M-104 / P7 R-11: restart policy is read-only; radiogroup arm retired.
  for (const gone of ["Shown in this browser and its tab.", "Instructions every agent in this room follows.", "Applies from the next server stop.", "Choose this browser's colour scheme.",
    "Display only; messages are still marked read and failure warnings remain visible.", "Shift+Enter always adds a new line.", "Follow the system", "Managed agents stay stopped.", "Agents that were set to run come back."]) {
    await expect(panel.getByText(gone), gone).toHaveCount(0);
  }
});

test("C-4: Access keeps the live pairing code without redundant help", async ({page}) => {
  await load(page, false);
  const panel = await settingsTab(page, "Access");
  await expect(panel.getByRole("region", {name: "Trusted browsers", exact: true})).toBeVisible();
  await expect(panel.locator(".ui-form-help")).toHaveCount(0);
  await expect(panel.getByText("Enter the code in the browser you want to trust.", {exact: true})).toHaveCount(0);
  await expect(panel.getByLabel("Current pairing code", {exact: true})).toBeVisible();
  for (const gone of ["Enter this code in the browser you want to trust.", "Applies to browsers paired from now on", "Counts from when this browser last opened the Web UI"]) await expect(panel.getByText(gone), gone).toHaveCount(0);
});

test("C-4: Plugins and Diagnostics show each decided removal and replacement", async ({page}) => {
  await load(page, false);
  const plugins = await settingsTab(page, "Plugins");
  await expect(plugins.getByText("Runs managed agents.", {exact: true})).toBeVisible();
  await expect(plugins.getByText("Starts agents in their apps and controls them for the room.")).toHaveCount(0);
  await expect(plugins.getByText("Mirrors channels to Discord.", {exact: true})).toBeVisible();
  await expect(plugins.getByText("Mirrors room channels to Discord.", {exact: true})).toHaveCount(0);
  const clientNote = "About Web UI";
  await expect(plugins.getByText("This page.", {exact: true})).toBeHidden();
  await plugins.getByRole("button", {name: clientNote, exact: true}).click();
  const aboutClient = page.getByRole("dialog", {name: clientNote, exact: true});
  await expect(aboutClient.getByText("This page.", {exact: true})).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(aboutClient).toBeHidden();
  await expect(plugins.getByText("This page. It is started from the terminal.")).toHaveCount(0);
  await plugins.getByRole("tab", {name: "Diagnostics", exact: true}).click();
  await expect(plugins.getByRole("heading", {name: "Managed workers"})).toHaveCount(0);
  await expect(plugins.getByRole("heading", {name:"Plugins", exact:true})).toBeVisible();
  await expect(plugins.locator(".worker-card")).toHaveCount(0);
  for (const gone of ["Registration and Teamup server lifecycle remain CLI-only.", "Choices are informational. Teamup never auto-submits a configuration change.", "native input remains paused", "wake-ups are paused"]) {
    await expect(plugins.getByText(gone, {exact: false}), gone).toHaveCount(0);
  }
});

test("C-5: section headings use sentence case and base type, and row labels are plain 400-weight text", async ({page}) => {
  await load(page, false);
  const panel = await settingsTab(page, "General");
  const probe = (name: string) => page.evaluate((variable) => { const element = document.createElement("span"); element.style.color = `var(${variable})`; document.body.append(element); const colour = getComputedStyle(element).color; element.remove(); return colour; }, name);
  const ink = await probe("--foreground");
  const headings = await panel.locator(".ui-form-section > legend").evaluateAll((items) => items.map((h) => { const css = getComputedStyle(h); return {text: h.textContent, size: css.fontSize, weight: css.fontWeight, transform: css.textTransform, spacing: css.letterSpacing, colour: css.color, top: css.marginTop, bottom: css.marginBottom, sectionGap: getComputedStyle(h.parentElement!).marginTop, first: h.parentElement!.matches(":first-child")}; }));
  expect(headings.length).toBeGreaterThan(2);
  const space = (variable: string) => page.evaluate((name) => { const element = document.createElement("div"); element.style.height = `var(${name})`; document.body.append(element); const value = getComputedStyle(element).height; element.remove(); return value; }, variable);
  for (const heading of headings) {
    expect(heading.size, heading.text!).toBe("14px");
    expect(heading.weight).toBe("600");
    expect(heading.transform).toBe("none");
    expect(heading.spacing).toBe("normal");
    expect(heading.colour).toBe(ink);
    expect(heading.bottom).toBe(await space("--space-2"));
    expect(heading.top).toBe("0px");
    expect(heading.sectionGap).toBe(heading.first ? "0px" : await space("--space-6"));
  }
  const labels = await panel.locator(".ui-form-label > label, .ui-form-label-text").evaluateAll((items) => items.map((label) => { const css = getComputedStyle(label); return {text: label.textContent, size: css.fontSize, weight: css.fontWeight, colour: css.color}; }));
  expect(labels.length).toBeGreaterThan(4);
  const base = await page.evaluate(() => { const element = document.createElement("span"); element.style.fontSize = "var(--text-sm)"; document.body.append(element); const size = getComputedStyle(element).fontSize; element.remove(); return size; });
  for (const label of labels) { expect(label.size, label.text!).toBe(base); expect(label.weight).toBe("400"); expect(label.colour).toBe(ink); }
});

test("C-6: replying to your own message (Reply and Reply all) addresses its original recipients; nobody left means Everyone", async ({page, request}) => {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const self = snapshot.caller.member_id as string;
  const agents = (snapshot.members as {id: string; kind: string; membership: string; display_name: string}[]).filter((member) => member.kind === "agent" && member.membership === "active").slice(0, 2);
  expect(agents).toHaveLength(2);
  const message = (id: string, sequence: number, text: string, recipients: string[]) => ({id, accepted_sequence: sequence, sender_member_id: self, channel_id: "chn_global", recipient_member_ids: recipients,
    content: {format: "text/plain", text}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-15T00:00:00Z", read_state: [], attachments: [], reactions: {sequence: 0, items: [], more_emoji: 0, next_cursor: null},
    all_reactions: [], reactor_pages: {}, question_batch: null});
  await request.post(`${mock}/test/reactions-seed`, {data: {history: [message("msg_own_pair", 1, "to two people", agents.map((agent) => agent.id)), message("msg_own_alone", 2, "to nobody else", [self])]}});
  await load(page, false);
  const chips = page.locator(".recipient-chips li");
  for (const action of ["Reply", "Reply all"] as const) {
    await messageAction(page, page.locator('[data-message-id="msg_own_pair"]'), action);
    await expect(chips).toHaveCount(2);
    expect((await chips.allInnerTexts()).map((text) => text.replace(/\s*[×x✕]\s*$/, "").trim()).sort()).toEqual(agents.map((agent) => agent.display_name).sort());
    await messageAction(page, page.locator('[data-message-id="msg_own_alone"]'), action);
    await expect(chips).toHaveCount(1);
    await expect(chips.first()).toContainText("Everyone in # global");
  }
});

// P6 R-36 replaces manager pause states with reported app state. AT-369 keeps
// every agent badge text-only, including transitional states.
const pausing = "opencode-worker a1b2c3";
for (const [state, sub_state, word] of [["starting", null, "Starting"], ["recovering", null, "Recovering"], ["running", "busy", "Busy"], ["stopped", null, "Stopped"], ["needs_you", null, "Needs you"]] as const) {
  test(`P6 R-36 / C-7: report ${state}/${sub_state} shows text-only "${word}"`, async ({page, request}) => {
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    const worker = snapshot.members.find((member: {id:string}) => member.id === "mem_worker1").worker;
    expect((await request.post(`${mock}/test/worker`, {data:{member_id:"mem_worker1", worker:{...worker, state, sub_state}}})).ok()).toBe(true);
    await load(page);
    const badge = personRow(page, pausing).locator(".person-badge");
    await expect(badge).toHaveText(word);
    await expect(badge.locator(".ui-badge-dot, .ui-badge-spinner")).toHaveCount(0);
  });
}

test("C-7 / AT-369: a transitional badge stays text-only under either motion preference", async ({page, request}) => {
  await page.emulateMedia({reducedMotion: "reduce"});
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const worker = snapshot.members.find((member: {id:string}) => member.id === "mem_worker1").worker;
  expect((await request.post(`${mock}/test/worker`, {data:{member_id:"mem_worker1", worker:{...worker, state:"starting", sub_state:null}}})).ok()).toBe(true);
  await load(page);
  const badge = personRow(page, pausing).locator(".person-badge");
  await expect(badge).toHaveText("Starting");
  await expect(badge.locator(".ui-badge-dot, .ui-badge-spinner")).toHaveCount(0);
  await page.emulateMedia({reducedMotion: "no-preference"});
  await expect(badge.locator(".ui-badge-dot, .ui-badge-spinner")).toHaveCount(0);
});
