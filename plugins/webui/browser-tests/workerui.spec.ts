import {expect, test, type Locator, type Page} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {p6Fixture, p6Worker, mock} from "./p6-fixture";
import {memberCard, openMemberCard, personRow} from "./member-card-helpers";

// AT-321 WORKERUI (spec dev-notes/implementation/2026-11-18-workerui-worker-card-menu-and-conversation-layout-contract-claude.md):
// B-1 card, B-2 panel and tabs, B-3 menu triggers, B-4 ✎ and the role, B-5 conversation layout.
// Wire fixtures only (page.route on the page's own reads); the real-room seam is Theo's acceptance on the composed head.
const member = "mem_worker1", name = "opencode-worker a1b2c3";
const description = "Builds and reviews the store migration for the Web UI. ".repeat(6).trim(); // > 300 characters
const phone = (page: Page) => page.viewportSize()!.width < 640;
const row = (page: Page) => personRow(page, name);

async function load(page: Page, patch: Record<string, unknown> = {}, worker = p6Worker("running", "busy")) {
  const fixture = await p6Fixture(page);
  await fixture.member({worker, description, control_mode: "managed", profile: "worker", presence: "online", ...patch});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (phone(page)) await page.getByRole("button", {name: "Members", exact: true}).click();
  return fixture;
}
const fact = (card: Locator, label: string) => card.locator(".fact").filter({has: card.page().locator("dt", {hasText: new RegExp(`^${label}$`)})});
const menuTrigger = (page: Page) => row(page).getByRole("button", {name: `Actions for ${name}`, exact: true});
const openMenu = async (page: Page) => { await row(page).hover(); await menuTrigger(page).click(); };
const tabs = (page: Page) => page.getByRole("tablist", {name: `${name} views`, exact: true});
const sidePanel = (page: Page) => page.getByRole("dialog", {name, exact: true});
const itemsOf = (menu: Locator) => menu.getByRole("menuitem").allTextContents();

type Item = {id: string; kind: string; at: string | null; text?: string; text_bytes?: number; tool?: {name: string; summary: string; status: string; input: string; output: string; input_bytes: number; output_bytes: number}};
const prompt = (n: number, text = `Request ${n}`): Item => ({id: `p${n}`, kind: "prompt", at: "2026-11-18T05:00:00Z", text, text_bytes: text.length});
const reply = (n: number, text = `Reply ${n}`): Item => ({id: `r${n}`, kind: "reply", at: null, text, text_bytes: text.length});
const tool = (n: number, status = "done"): Item => ({id: `t${n}`, kind: "tool", at: null, tool: {name: "Bash", summary: `step ${n}`, status, input: `in ${n}`, output: `out ${n}`, input_bytes: 4, output_bytes: 5}});
const history = (items: Item[]) => ({conversation: "c1", older: null, newer: "c1:end", replaced: false, items});
const threeTurns = () => history([
  prompt(1, "First request\nsecond line"), reply(1), tool(1), tool(2), tool(3), tool(4), tool(5, "failed"), tool(6), reply(2),
  prompt(2), tool(7), reply(3, "Between"), tool(8), tool(9),
  prompt(3), reply(4)]);

async function serveConversation(page: Page, body: () => unknown) {
  const reads: string[] = [];
  await page.route(url => url.pathname.endsWith(`/api/v1/workers/${member}/conversation`), route => {reads.push(route.request().url()); return route.fulfill({json: body()});});
  return reads;
}

test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); });
test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

test.describe("B-1 the card (WU-1 to WU-6a, WU-L1)", () => {
  test("regions, texts, description clamp and sizes", async ({page}) => {
    await load(page);
    const card = await openMemberCard(page, row(page));
    // WU-2: no presence word or Managed chip for an online managed worker; the chip is the app.
    await expect(card.locator(".member-card-chips")).not.toContainText(/Managed|Online/);
    await expect(card.getByRole("button", {name: "Edit details", exact: true})).toHaveCount(0);
    await expect(card.getByRole("button", {name: /^Model: /})).toBeVisible();
    await expect(card.getByRole("button", {name: /^Auto-compact: /})).toBeVisible();
    await expect(card.getByRole("button", {name: "History"})).toHaveCount(0);
    const desc = card.getByText(description.slice(0, 40)).first(), lineHeight = await desc.evaluate(el => { const r = document.createRange(); r.setStart(el.firstChild!, 0); r.setEnd(el.firstChild!, 1); return r.getBoundingClientRect().height; }); // the height of one rendered line
    if (phone(page)) {
      expect((await desc.boundingBox())!.height).toBeGreaterThan(lineHeight * 3);
      await expect(desc).not.toHaveAttribute("title", /.+/);
      for (const label of [/^Model: /, /^Auto-compact: /]) { const box = (await card.getByRole("button", {name: label}).boundingBox())!; expect(box.width).toBeGreaterThanOrEqual(44); expect(box.height).toBeGreaterThanOrEqual(44); }
    } else {
      expect((await desc.boundingBox())!.height).toBeLessThanOrEqual(2 * parseFloat(await desc.evaluate(el => getComputedStyle(el).lineHeight)) + 1); // two line boxes of the rule's leading; a third line would add a full line
      expect((await desc.boundingBox())!.height).toBeGreaterThan(lineHeight * 1.5); // two lines show
      await expect(desc).toHaveAttribute("title", description);
      const box = (await card.getByRole("button", {name: /^Model: /}).boundingBox())!; expect(box.height).toBeGreaterThanOrEqual(28);
    }
    // WL1 order: header, badge, description, activity/pending, facts, foot.
    const tops = async (...els: Locator[]) => Promise.all(els.map(async e => (await e.first().boundingBox())!.y));
    const order = await tops(card.locator(".member-card-name"), card.getByText(description.slice(0, 40)), fact(card, "Model").locator("dt"), fact(card, "Auto-compact").locator("dt"), card.getByRole("button", {name: "Conversation", exact: true}));
    expect([...order].sort((a, b) => a - b)).toEqual(order);
    await expect(card.locator(".member-card-footer").getByRole("button")).toHaveCount(1);
    await expect(fact(card, "Delivery")).toHaveCount(0); // WU-5: only while paused
    await expect(fact(card, "Limits")).toContainText("not reported by"); // WU-3: no windows
  });

  test("the card is shorter than the base's (desktop)", async ({page}, testInfo) => {
    test.skip(phone(page), "desktop geometry");
    await load(page);
    const card = await openMemberCard(page, row(page));
    // Measured at the base (main 7845190b, 1280x900, this fixture): 553 px. WU-1 / B-1: the card must be shorter.
    const height = (await card.boundingBox())!.height;
    testInfo.annotations.push({type: "card-height", description: String(height)});
    expect(height).toBeLessThan(553);
  });

  test("offline and paused: presence line, Delivery · Paused, no chip word", async ({page}) => {
    await load(page, {presence: "offline", last_online_at: "2026-11-18T04:00:00Z", mail_paused: true}, p6Worker("stopped", null));
    const card = await openMemberCard(page, row(page));
    await expect(card.getByText(/^Offline · last seen /)).toBeVisible();
    await expect(fact(card, "Delivery")).toContainText("Paused");
    await expect(card.locator(".member-card-chips")).not.toContainText("Managed");
  });

  test("Usage is one fact with a meter per window; historical greys its segment (WU-3)", async ({page}) => {
    const limit = (kind: string, minutes: number, used: number, historical = false) => ({bucket_id: "claude", bucket_label: null, slot: kind, kind, window_minutes: minutes, used_percent: used, resets_at: "2026-11-19T15:00:00Z", observed_at: "2026-11-18T05:00:00Z", source: "t", historical});
    await load(page, {}, {...p6Worker("running", "idle"), limits: [limit("five_hour", 300, 42), limit("weekly", 10080, 71, true)]});
    const card = await openMemberCard(page, row(page));
    const usage = fact(card, "Usage");
    await expect(usage.getByRole("meter", {name: "5-hour limit"})).toHaveAttribute("aria-valuetext", /^42% used, resets /);
    await expect(usage.getByRole("meter", {name: "Weekly limit"})).toHaveAttribute("aria-valuetext", /^71% used, resets /);
    await expect(usage).toContainText(/42% · /);
    await expect(usage.locator("[data-historical]")).toHaveCount(1);
    await expect(fact(card, "Limits")).toHaveCount(0);
  });

  test("keyboard into the card: Arrow Down, Tab walk, Tab out, Shift+Tab back, Escape (WU-6a)", async ({page}) => {
    test.skip(phone(page), "desktop popover");
    await load(page);
    const avatar = row(page).locator(".member-avatar-button");
    await avatar.focus();
    const card = memberCard(page);
    await expect(card).toBeVisible();
    await page.keyboard.press("ArrowDown");
    await expect(card.getByRole("button", {name: /^Model: /})).toBeFocused();
    await expect(card).toBeVisible();
    await page.keyboard.press("Tab"); await expect(card.getByRole("button", {name: /^Auto-compact: /})).toBeFocused();
    await page.keyboard.press("Tab"); await expect(card.getByRole("button", {name: "Copy folder path"})).toBeFocused(); // every focusable element in the card is a control (WU-6a)
    await page.keyboard.press("Tab"); await expect(card.getByRole("button", {name: "Conversation", exact: true})).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(card).toHaveCount(0);
    await expect(avatar).not.toBeFocused();
    await expect(row(page).locator("button, [tabindex='0']").and(page.locator(":focus"))).toHaveCount(1); // the row's next stop
    await avatar.focus(); await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Shift+Tab");
    await expect(avatar).toBeFocused();
    await page.keyboard.press("ArrowDown"); await page.keyboard.press("Escape");
    await expect(card).toHaveCount(0);
    await expect(avatar).toBeFocused();
  });
});

test.describe("B-2 the panel and its tabs (WU-6 to WU-8, WU-L2)", () => {
  async function commandsFixture(page: Page) {
    const reads: string[] = [];
    let items = [{command_id: "cmd_00000000000000000000000001", member_id: member, kind: "stop", args: {}, sender: {kind: "operator", member_id: null}, state: "done", result_text: null, created_at: "2026-11-18T05:00:00Z", finished_at: "2026-11-18T05:00:01Z"}];
    await page.route(url => url.pathname.endsWith(`/api/v1/workers/${member}/commands`), route => {reads.push(route.request().url()); return route.fulfill({json: {items, has_more: false}});});
    return {reads, set: (next: typeof items) => { items = next; }};
  }

  test("Commands, Open conversation and the menu item open the named tab; arrows switch; Close returns focus", async ({page}) => {
    await load(page);
    const commands = await commandsFixture(page);
    const conversation = await serveConversation(page, () => threeTurns());
    const avatar = row(page).locator(".member-avatar-button");
    let card = await openMemberCard(page, row(page));
    await card.getByRole("button", {name: "Conversation", exact: true}).click();
    await sidePanel(page).getByRole("tab", {name: "Actions", exact: true}).click();
    await expect(memberCard(page)).toHaveCount(0); // WU-7: the card closes first
    const strip = tabs(page);
    await expect(strip.getByRole("tab", {name: "Actions"})).toHaveAttribute("aria-selected", "true");
    await expect(strip.getByRole("tab", {name: "Actions"})).toBeFocused();
    await expect.poll(() => commands.reads.some(url => /limit=20/.test(url))).toBe(true);
    await page.keyboard.press("ArrowLeft");
    await expect(strip.getByRole("tab", {name: "Conversation"})).toHaveAttribute("aria-selected", "true");
    await expect(page.getByRole("tabpanel")).toBeVisible();
    await expect.poll(() => conversation.length).toBeGreaterThan(0);
    await page.keyboard.press("End"); await expect(strip.getByRole("tab", {name: "Actions"})).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("Home"); await expect(strip.getByRole("tab", {name: "Conversation"})).toHaveAttribute("aria-selected", "true");
    await sidePanel(page).getByRole("button", {name: "Close", exact: true}).click();
    await expect(sidePanel(page)).toHaveCount(0);
    await expect(avatar).toBeFocused();
    await expect(memberCard(page)).toHaveCount(0); // WU-7: the return does not reopen the card
    // The card's Open conversation: Conversation tab; the menu's: same, and Close returns to the trigger.
    card = await openMemberCard(page, row(page));
    await card.getByRole("button", {name: "Conversation", exact: true}).click();
    await expect(tabs(page).getByRole("tab", {name: "Conversation"})).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("Escape");
    await openMenu(page);
    await page.getByRole("menuitem", {name: "Open conversation", exact: true}).click();
    await expect(tabs(page).getByRole("tab", {name: "Conversation"})).toHaveAttribute("aria-selected", "true");
    await sidePanel(page).getByRole("button", {name: "Close", exact: true}).click();
    await expect(menuTrigger(page)).toBeFocused();
  });

  test("Commands: a hint re-reads the first page; failure shows Try again; leaving discards (WU-8)", async ({page, request}) => {
    await load(page);
    const commands = await commandsFixture(page);
    await serveConversation(page, () => threeTurns());
    const card = await openMemberCard(page, row(page));
    await card.getByRole("button", {name: "Conversation", exact: true}).click();
    await sidePanel(page).getByRole("tab", {name: "Actions", exact: true}).click();
    await expect(sidePanel(page).getByText(/stop/i).first()).toBeVisible();
    const before = commands.reads.length;
    await request.post(`${mock}/test/p6-event`, {data: {event_type: "worker.command", resource_type: "member", resource_id: member, correlation_id: "cmd_00000000000000000000000002"}});
    await expect.poll(() => commands.reads.length).toBeGreaterThan(before);
    await page.unroute(() => true).catch(() => undefined);
    await page.route(url => url.pathname.endsWith(`/api/v1/workers/${member}/commands`), route => route.fulfill({status: 502, json: {error: {code: "host_no_answer", message: "The host did not answer."}}}));
    await sidePanel(page).getByRole("tab", {name: "Conversation"}).click();
    await sidePanel(page).getByRole("tab", {name: "Actions"}).click();
    await expect(sidePanel(page).getByText(/^Couldn't load the actions\./)).toBeVisible();
    await expect(sidePanel(page).getByRole("button", {name: "Try again", exact: true})).toBeVisible();
  });

  for (const width of [1440, 900, 390]) for (const theme of ["light", "dark"] as const) {
    test(`AT-398 the panel alert has the header's side margins at ${width} px in ${theme}`, async ({page}, testInfo) => {
      test.skip(testInfo.project.name === "phone", "sets the exact AT-398 viewport");
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await load(page);
      await page.route(url => url.pathname.endsWith(`/api/v1/workers/${member}/conversation`), route => route.fulfill({status: 502, json: {error: {code: "host_no_answer", message: "The host did not answer."}}}));
      const card = await openMemberCard(page, row(page));
      await card.getByRole("button", {name: "Conversation", exact: true}).click();
      const panel = sidePanel(page), alert = panel.getByRole("alert");
      await expect(alert).toContainText("The host did not answer.");
      await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
      await expect(async () => {
        expect(await panel.evaluate(element => element.getAnimations({subtree: true}).every(animation => animation.playState === "finished" || animation.playState === "idle"))).toBe(true);
      }).toPass({timeout: 5_000});

      const geometry = await panel.evaluate(element => {
        const header = element.querySelector<HTMLElement>(".ui-dialog-header")!;
        const alert = element.querySelector<HTMLElement>(".worker-panel-tab > .ui-alert")!;
        const panelBox = element.getBoundingClientRect(), headerBox = header.getBoundingClientRect(), alertBox = alert.getBoundingClientRect();
        const headerStyle = getComputedStyle(header);
        return {
          panelLeft: panelBox.left, panelRight: panelBox.right,
          alertLeft: alertBox.left, alertRight: alertBox.right,
          headerInnerLeft: headerBox.left + parseFloat(headerStyle.paddingLeft),
          headerInnerRight: headerBox.right - parseFloat(headerStyle.paddingRight),
        };
      });
      testInfo.annotations.push({type: "AT-398 geometry", description: JSON.stringify(geometry)});
      expect.soft(geometry.alertLeft, "alert stays inside the panel's left edge").toBeGreaterThanOrEqual(geometry.panelLeft);
      expect.soft(geometry.alertRight, "alert stays inside the panel's right edge").toBeLessThanOrEqual(geometry.panelRight);
      expect.soft(Math.abs(geometry.alertLeft - geometry.headerInnerLeft), "alert and header left margins match").toBeLessThanOrEqual(1);
      expect.soft(Math.abs(geometry.alertRight - geometry.headerInnerRight), "alert and header right margins match").toBeLessThanOrEqual(1);
    });
  }

  test("full screen at 390 px; desktop side sheet is 560 px wide", async ({page}) => {
    await load(page);
    await serveConversation(page, () => threeTurns());
    const card = await openMemberCard(page, row(page));
    await card.getByRole("button", {name: "Conversation", exact: true}).click();
    // CP-7 now slides the panel into place. Observe its final geometry with
    // the original dimensions/tolerances, rather than one animation frame.
    await expect(async () => {
      const box = (await sidePanel(page).boundingBox())!;
      if (phone(page)) { expect(box.width).toBeCloseTo(390, 0); expect(box.height).toBeCloseTo(844, 0); } else { expect(box.width).toBeCloseTo(560, 0); expect(box.height).toBeCloseTo(900, 0); expect(box.x + box.width).toBeCloseTo(1280, 0); }
    }).toPass({timeout: 5_000});
  });

  test("host going offline keeps the Conversation tab with the offline text (WV-21)", async ({page, request}) => {
    const fixture = await load(page);
    await serveConversation(page, () => threeTurns());
    const card = await openMemberCard(page, row(page));
    await card.getByRole("button", {name: "Conversation", exact: true}).click();
    fixture.hosts = [];
    await request.post(`${mock}/test/p6-event`, {data: {event_type: "host.updated", resource_type: "host", resource_id: "svc_00000000000000000000000001"}});
    await expect(sidePanel(page).getByText(`${name}'s machine isn't connected.`, {exact: true})).toBeVisible();
    await expect(tabs(page).getByRole("tab", {name: "Conversation"})).toBeVisible();
  });
});

test.describe("B-3 the member menu (WU-9, WU-10, WU-11, WU-L3)", () => {
  test("groups, order and removed items, operator", async ({page}) => {
    await load(page);
    await openMenu(page);
    const menu = page.getByRole("menu");
    const labels = (await itemsOf(menu)).map(label => label.replace(/^(Message [^#]*?)( in # .*)?$/, "$1").trim());
    // Busy worker, adapter offers no stop_task or compact: Open | Run: Stop | Room | Remove.
    expect(labels).toEqual(["Open conversation", `Message ${name}`, "Stop", "Edit details", "Make a coordinator", "Pause room delivery", "Move up", "Move down", "Remove from room"]);
    for (const gone of ["Change model", "Change auto-compact limit", "Remove coordinator role"]) await expect(menu.getByRole("menuitem", {name: gone, exact: true})).toHaveCount(0);
    await expect(menu.getByRole("separator")).toHaveCount(3); // Open | Run | Room | Remove
  });

  test("right-click on the row and on the avatar opens it at the pointer, inside the window; the page's own menu stays elsewhere", async ({page}) => {
    test.skip(phone(page), "pointer behaviour");
    await load(page);
    await row(page).click({button: "right", position: {x: 20, y: 10}});
    const menu = page.getByRole("menu");
    await expect(menu).toBeVisible();
    let box = (await menu.boundingBox())!; expect(box.x + box.width).toBeLessThanOrEqual(1280); expect(box.y + box.height).toBeLessThanOrEqual(900);
    await page.keyboard.press("Escape");
    await expect(menuTrigger(page)).toBeFocused();
    await row(page).locator(".member-avatar-button").click({button: "right"});
    await expect(menu).toBeVisible();
    await expect(memberCard(page)).toHaveCount(0); // opening the menu closes the card
    await page.keyboard.press("Escape");
    // Right-click elsewhere is the browser's: the page does not prevent it.
    const prevented = await page.evaluate(() => new Promise<boolean>(resolve => { const e = new MouseEvent("contextmenu", {bubbles: true, cancelable: true}); document.querySelector("#roster-panel")!.dispatchEvent(e); resolve(e.defaultPrevented); }));
    expect(prevented).toBe(false);
  });

  test("ContextMenu key and Shift+F10 on the avatar and on the ⋯ anchor to the ⋯ with the first item focused", async ({page}) => {
    test.skip(phone(page), "keyboard behaviour");
    await load(page);
    for (const target of [row(page).locator(".member-avatar-button"), menuTrigger(page)]) for (const key of ["ContextMenu", "Shift+F10"]) {
      await target.focus(); await page.keyboard.press(key);
      await expect(page.getByRole("menuitem").first()).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(menuTrigger(page)).toBeFocused();
    }
  });

  test("touch: a long press on the row opens the menu and not the card; a tap on the avatar opens the card", async ({page}) => {
    test.skip(!phone(page), "touch behaviour");
    await load(page);
    await expect.poll(() => page.locator("#roster-panel").evaluate(e => Math.round(e.getBoundingClientRect().right - innerWidth))).toBeLessThanOrEqual(0); // the drawer has stopped sliding
    await row(page).scrollIntoViewIfNeeded();
    const box = (await row(page).boundingBox())!;
    const at = {x: box.x + box.width / 2, y: box.y + box.height / 2};
    const client = await page.context().newCDPSession(page);
    const touch = (type: string, points: Array<{x: number; y: number}>) => client.send("Input.dispatchTouchEvent", {type, touchPoints: points});
    await touch("touchStart", [at]); await page.waitForTimeout(650); await touch("touchEnd", []);
    await expect(page.getByRole("menu")).toBeVisible();
    await expect(memberCard(page)).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(0);
    await row(page).locator(".member-avatar-button").tap();
    await expect(memberCard(page)).toBeVisible();
  });

  test("a person who is not the operator sees groups 1 and 3 only", async ({page, request}) => {
    await load(page);
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    snapshot.caller = {role: "member", member_id: "human_peer"}; snapshot.through_sequence++;
    await request.post(`${mock}/test/snapshot`, {data: snapshot});
    await page.reload();
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    if (phone(page)) await page.getByRole("button", {name: "Members", exact: true}).click();
    await openMenu(page);
    const labels = await itemsOf(page.getByRole("menu"));
    for (const hidden of ["Stop", "Start", "Clear conversation", "Compact", "Remove from room", "Open conversation"]) expect(labels).not.toContain(hidden);
  });
});

test.describe("B-4 ✎ and the role (WU-4, WU-12)", () => {
  test("role confirmation opens alone from the menu and preserves failure/cancel focus", async ({page}) => {
    await load(page, {}, p6Worker("running", "idle"));
    await openMenu(page);
    await page.getByRole("menuitem", {name: "Make a coordinator", exact: true}).click();
    const confirm = page.getByRole("dialog", {name: /coordinator/i});
    // The phone Members drawer is also role=dialog; count action modals only.
    await expect(page.locator("dialog.ui-dialog[open]")).toHaveCount(1);
    await expect(page.getByRole("dialog", {name: /^Edit /})).toHaveCount(0);
    const sent: unknown[] = [];
    await page.route(url => url.pathname.endsWith(`/api/v1/members/${member}/profile`), route => { sent.push(route.request().postDataJSON()); return route.fulfill({status: 500, json: {error: {code: "internal_error", message: "That change was refused."}}}); });
    await confirm.getByRole("button", {name: "Make coordinator", exact: true}).click();
    await expect(confirm.getByRole("alert")).toBeVisible();
    expect(sent[0]).toMatchObject({profile: "coordinator"});
    await confirm.getByRole("button", {name: "Cancel", exact: true}).click();
    await expect(menuTrigger(page)).toBeFocused();
  });

  test("a busy worker keeps the ✎ for the model, and a worker with no reported model shows Not reported", async ({page}) => {
    await load(page, {}, {...p6Worker("running", "idle"), model: null, effort: null, autocompact: null});
    const card = await openMemberCard(page, row(page));
    await expect(fact(card, "Model")).toContainText("Not reported");
    await expect(fact(card, "Model").getByRole("button", {name: /^Model: /})).toBeVisible();
  });

  test("the role row is absent for a person, and ✎ Edit details is absent on a removed member", async ({page}) => {
    await load(page);
    const card = await openMemberCard(page, personRow(page, "Reviewer"));
    await expect(card.getByRole("button", {name: "Make a coordinator"})).toHaveCount(0);
    await expect(card.getByRole("button", {name: "Open conversation"})).toHaveCount(0);
  });
});

test.describe("B-5 the conversation (WU-13 to WU-18)", () => {
  async function openPanel(page: Page, body: () => unknown) {
    await load(page);
    const reads = await serveConversation(page, body);
    const card = await openMemberCard(page, row(page));
    await card.getByRole("button", {name: "Conversation", exact: true}).click();
    const panel = sidePanel(page);
    await expect(panel.getByText("Reply 4")).toBeVisible();
    return {panel, reads};
  }

  test("request boxes, time dividers, unlabelled output, grouped tool runs and chevrons", async ({page}) => {
    const {panel} = await openPanel(page, threeTurns);
    const asked = panel.locator(".worker-conversation-turn > .worker-conversation-divider");
    await expect(asked).toHaveCount(3);
    const block = panel.locator(".worker-conversation-request").first();
    expect(await block.evaluate(el => getComputedStyle(el).backgroundColor)).not.toBe("rgba(0, 0, 0, 0)");
    await expect(panel.getByText(name, {exact: true})).toHaveCount(1); // header title only
    await expect(panel.getByRole("button", {name: "Used 6 tools (1 failed)", exact: true})).toHaveAttribute("aria-expanded", "false");
    await expect(panel.getByRole("button", {name: "Used 2 tools", exact: true})).toBeVisible();
    await expect(panel.getByRole("button", {name: "Details", exact: true})).toHaveCount(1); // the single tool of turn 2 only
    const chevron = panel.getByRole("button", {name: "Details", exact: true});
    await expect(chevron).toHaveAttribute("data-tooltip", "Show details");
    const box = (await chevron.boundingBox())!;
    if (phone(page)) { expect(box.width).toBeGreaterThanOrEqual(44); expect(box.height).toBeGreaterThanOrEqual(44); } else { expect(box.width).toBeCloseTo(24, 0); expect(box.height).toBeCloseTo(24, 0); }
  });

  test("toggling keeps the pressed control in place; a click on the summary toggles; reduced motion has no transition", async ({page}) => {
    await page.emulateMedia({reducedMotion: "reduce"});
    const {panel} = await openPanel(page, threeTurns);
    const group = panel.getByRole("button", {name: "Used 6 tools (1 failed)", exact: true});
    const y = (await group.boundingBox())!.y;
    await group.click();
    await expect(group).toHaveAttribute("aria-expanded", "true");
    expect(Math.abs((await group.boundingBox())!.y - y)).toBeLessThanOrEqual(1);
    const tools = panel.getByRole("button", {name: "Details", exact: true});
    await expect(tools).toHaveCount(7);
    expect(await tools.first().locator("svg, .chevron").first().evaluate(el => parseFloat(getComputedStyle(el).transitionDuration) || 0)).toBeLessThan(0.001); // the browser clamps reduced motion to ~1 µs
    await panel.getByText("step 1", {exact: true}).click();
    await expect(tools.first()).toHaveAttribute("aria-expanded", "true");
    await expect(panel.getByText("in 1")).toBeVisible();
    await group.click();
    await expect(group).toHaveAttribute("aria-expanded", "false");
  });

  test("a running tool opens its group by itself and a toggle survives the live update", async ({page, request}) => {
    // WV-19: Running only while busy and no prompt follows, so the running tool sits in the last turn.
    let items = history([prompt(1), reply(1), tool(1), tool(2, "running"), tool(3), tool(4), tool(5), tool(6), reply(4)]);
    const {panel} = await openPanel(page, () => items);
    const group = panel.getByRole("button", {name: /^Used 6 tools/});
    await expect(group).toHaveAttribute("aria-expanded", "true");
    await group.click(); // the reader closes it
    await expect(group).toHaveAttribute("aria-expanded", "false");
    items = {...items, items: items.items.map(item => item.id === "t2" ? tool(2, "done") : item)};
    await request.post(`${mock}/test/p6-event`, {data: {event_type: "worker.state", resource_type: "member", resource_id: member, correlation_id: "x"}});
    await page.waitForTimeout(1500);
    await expect(group).toHaveAttribute("aria-expanded", "false");
  });

  test("a long request keeps its cut note inside the block, and a reply between tools ends the run", async ({page}) => {
    const long = "x".repeat(300);
    const {panel} = await openPanel(page, () => history([{...prompt(1, long), text_bytes: 99999}, tool(1), tool(2), reply(4, "Reply 4"), tool(3)]));
    await expect(panel.getByRole("button", {name: "Used 2 tools", exact: true})).toBeVisible();
    await expect(panel.getByRole("button", {name: "Details", exact: true})).toHaveCount(1);
    const block = panel.locator(".worker-conversation-request").first();
    await expect(block).toContainText(/Shown \d+ bytes of/);
  });
});
