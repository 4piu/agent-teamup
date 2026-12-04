import {openPhoneSearch} from "./phone-controls";
import {settleSeen} from "./seen-helpers";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type APIRequestContext, type Locator, type Page} from "./csp-test";
import {actionControl, messageAction, touchDevice} from "./message-actions";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const summary = (emoji: string, count: number, own = false) => ({emoji, count, reacted_by_caller: own, member_ids: ["human_peer"], more_members: Math.max(0, count - 1)});
const reactors = ["Ada", "Bob", "Cyd", "Dee"].map((display_name, index) => ({member_id: `mem_${display_name.toLowerCase()}`, display_name,
  membership: index === 3 ? "dismissed" : "active", created_at: `2026-10-15T00:00:0${index}Z`}));

function fixture() {
  const all = [summary("👍", 1), summary("✅", 1), summary("🎉", 2), summary("😂", 1)];
  return {history: [{id: "msg_reactions", accepted_sequence: 1, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
    content: {format: "text/plain", text: "Reaction browser oracle"}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-15T00:00:00Z",
    read_state: [{member_id: "human_self", seen_at: "2026-10-15T00:01:00Z", reply_state: null, replied_at: null}],
    attachments: [{id: "att_reactions", file_name: "evidence.txt", media_type: "text/plain", size_bytes: 8, sha256: "0".repeat(64), removed: false}],
    reactions: {sequence: 5, items: all.slice(0, 2), more_emoji: 2, next_cursor: "emoji-2"}, all_reactions: all,
    reactor_pages: {"👍": reactors, "✅": reactors.slice(0, 1), "🎉": reactors.slice(0, 2), "😂": reactors.slice(0, 1)}, question_batch: null},
  {id: "msg_no_reactions", accepted_sequence: 2, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
    content: {format: "text/plain", text: "No reactions yet"}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-15T00:01:00Z",
    read_state: [{member_id: "human_self", seen_at: "2026-10-15T00:02:00Z", reply_state: null, replied_at: null}], question_batch: null}],
    lose: {POST: 1, DELETE: 1}, summary_conflict: true, reactor_conflict: true};
}

async function seed(request: APIRequestContext) { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/reactions-seed`, {data: fixture()}); }
async function load(page: Page) { await openPaired(page); await expectPageConnected(page); }
const row = (page: Page) => page.locator('[data-message-id="msg_reactions"]');
const emptyRow = (page: Page) => page.locator('[data-message-id="msg_no_reactions"]');
const chip = (page: Page) => row(page).getByRole("button", {name: /^👍, /});

test.beforeEach(async ({request}) => seed(request));
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

// SENDFOCUS A-3 / F-2: leave the existing capture("error") oracle unchanged.
for (const theme of ["light", "dark"] as const) for (const state of ["plain", "hovered", "focused"] as const) {
  if (theme === "light" && state === "plain") continue; // existing capture("error")
  test(`SENDFOCUS A-3 reaction failure contrast in ${theme}, ${state} row`, async ({page}, info) => {
    test.skip(info.project.name !== "desktop", "The existing capture oracle uses desktop for axe; phone send arms run separately.");
    await load(page);
    await settleSeen(page);
    await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
    await chip(page).click(); // fixture admits the reaction but loses its first answer
    const message = row(page);
    await expect(message.getByRole("alert")).toContainText("Couldn't add 👍");
    const box = page.getByRole("textbox", {name: "Message", exact: true});
    await box.focus();
    await box.hover();
    if (state === "hovered") await message.hover();
    if (state === "focused") await message.getByRole("button", {name: "Retry", exact: true}).focus();
    const article = message.locator("article");
    expect(await article.evaluate(element => ({hovered: element.matches(":hover"), focused: element.matches(":focus-within")})))
      .toEqual({hovered: state === "hovered", focused: state === "focused"});
    await page.evaluate(() => Promise.all(document.getAnimations().map(animation => animation.finished.catch(() => undefined))));
    const result = await new AxeBuilder({page}).options({resultTypes: ["violations", "incomplete"]}).include('[data-message-id="msg_reactions"] .reaction-error').withRules(["color-contrast"]).analyze();
    await info.attach("reaction-error-contrast.json", {body: JSON.stringify(result, null, 2), contentType: "application/json"});
    expect(result.incomplete, "axe must evaluate the failure text and buttons").toEqual([]);
    expect(result.violations.filter(value => value.impact === "serious" || value.impact === "critical")).toEqual([]);
  });
}

test("reactions remain local, ordered, retryable, live, paged, accessible, and archived read-only", async ({page, request}, testInfo) => {
  test.setTimeout(120_000);
  const apiMutations: string[] = [];
  page.on("request", (value) => { if (!["GET", "HEAD"].includes(value.method()) && value.url().includes("/api/")) apiMutations.push(new URL(value.url()).pathname); });
  await load(page);
  await settleSeen(page);
  apiMutations.length = 0; // count only the actions under test, after initial reading
  const message = row(page);
  await expect(message).toBeVisible();

  await expect(message.locator(".seen-marker")).toHaveCount(0);
  // Attachments, reactions, then the receipt footer; READSCROLL removes the end marker.
  expect(await message.locator(".message-main").evaluate((main) => {
    const children = [...main.children];
    return [children.findIndex((node) => node.classList.contains("message-attachments")),
      children.findIndex((node) => node.classList.contains("message-reactions")), children.findIndex((node) => node.tagName === "FOOTER")];
  })).toEqual([2, 3, 4]);
  await expect(chip(page)).toHaveAttribute("aria-pressed", "false");
  await expect(chip(page)).toHaveAccessibleName("👍, 1 reaction; add your reaction");
  await expect(emptyRow(page).locator(".message-reactions")).toHaveCount(0);
  await expect(await actionControl(page, emptyRow(page), "Add reaction")).toHaveCount(1);

  const capture = async (name: string, target: Locator, axeTarget: string) => {
    if (testInfo.project.name !== "desktop") return;
    for (const colorScheme of ["light", "dark"] as const) for (const width of [1280, 390, 320]) {
      await page.emulateMedia({colorScheme}); await page.setViewportSize({width, height: 900});
      if (width === 390 && ["chips", "pending", "error", "archived"].includes(name)) await page.waitForTimeout(220); // the 180ms drawer transition
      // A Button's colours transition on a theme change; axe must read the settled colours, not the ones in between.
      await page.evaluate(() => Promise.all(document.getAnimations().map((animation) => animation.finished.catch(() => undefined))));
      if (colorScheme === "light" && width === 1280) expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(axeTarget).analyze()).violations, name).toEqual([]);

    }
  };
  await capture("chips", message, '[data-message-id="msg_reactions"]');
  await message.hover();
  await capture("actions-with-reactions-hover", message, '[data-message-id="msg_reactions"]');
  await (await actionControl(page, message, "Add reaction")).focus();
  await capture("actions-with-reactions-focus", message, '[data-message-id="msg_reactions"]');
  await emptyRow(page).hover();
  await capture("actions-without-reactions-hover", emptyRow(page), '[data-message-id="msg_no_reactions"]');
  await (await actionControl(page, emptyRow(page), "Add reaction")).focus();
  await capture("actions-without-reactions-focus", emptyRow(page), '[data-message-id="msg_no_reactions"]');
  await page.setViewportSize({width: 390, height: 900});
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1)).toBe(true);

  // Hold the first add at the network boundary for pending evidence, then let
  // the mock commit it and lose the reply. Retry must reuse the exact key.
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  let hold = true, heldAdds = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages/msg_reactions/reactions"), async (route) => {
    if (route.request().method() === "POST" && hold) { heldAdds++; hold = false; await held; }
    return route.continue();
  });
  const pendingClick = chip(page).click();
  await expect.poll(() => heldAdds).toBe(1);
  await expect(chip(page)).toBeDisabled();
  await capture("pending", message, '[data-message-id="msg_reactions"]');
  release();
  await pendingClick;
  await expect(message.getByRole("alert")).toContainText("Couldn't add 👍");
  await capture("error", message, '[data-message-id="msg_reactions"]');
  await message.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(chip(page)).toHaveAttribute("aria-pressed", "true");
  await expect(chip(page)).toHaveAccessibleName("👍, 2 reactions; remove your reaction");

  await chip(page).click();
  await expect(message.getByRole("alert")).toContainText("Couldn't remove 👍");
  await message.getByRole("button", {name: "Retry", exact: true}).click();
  await expect(chip(page)).toHaveAttribute("aria-pressed", "false");
  const ledger = await (await request.get(`${mock}/test/reaction-calls`)).json();
  const writes = ledger.calls.filter((call: {method: string}) => ["POST", "DELETE"].includes(call.method));
  expect(writes.map((call: {method: string}) => call.method)).toEqual(["POST", "POST", "DELETE", "DELETE"]);
  expect(writes[0].key).toBe(writes[1].key); expect(writes[2].key).toBe(writes[3].key); expect(writes[0].key).not.toBe(writes[2].key);
  expect(ledger.messageAdmissions).toBe(0);

  // Keyboard and touch both open the standard picker: the nine titled sections, Recent (seeded) first.
  const add = message.getByRole("button", {name: "Add reaction", exact: true});
  if (testInfo.project.name === "phone") await messageAction(page, message, "Add reaction");
  else { await add.focus(); await page.keyboard.press("Enter"); }
  const dialog = page.getByRole("dialog", {name: "Reactions", exact: true});
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("searchbox", {name: "Search emoji"})).toBeFocused();
  await expect(dialog.getByRole("heading", {level: 3}).first()).toHaveText("RecentClear all");
  await capture("picker", dialog, ".reaction-popover");
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  // Focus returns to what opened the picker: the Add reaction button, or the overflow button on touch.
  await expect(testInfo.project.name === "phone" ? message.getByRole("button", {name: "Message actions", exact: true}) : add).toBeFocused();

  // "+2 more" loads the remaining chips in place (one 409, automatic page-one restart) and opens nothing.
  await message.getByRole("button", {name: "+2 more", exact: true}).click();
  await expect(message.getByRole("button", {name: /^🎉, 2 reactions/})).toBeVisible();
  await expect(message.getByRole("button", {name: /^😂, 1 reaction/})).toBeVisible();
  await expect(message.getByRole("button", {name: /more$/})).toHaveCount(0);
  await expect(page.getByRole("dialog", {name: "Reactions", exact: true})).toHaveCount(0);

  // Who reacted is the chip's tooltip: reactor names and the emoji, never a raw member id.
  const tip = page.locator(".tooltip-layer");
  if (testInfo.project.name === "phone") {
    // A tap toggles; a long press shows who (the finger stays down).
    const at = (await chip(page).boundingBox())!, x = at.x + at.width / 2, y = at.y + at.height / 2, cdp = await page.context().newCDPSession(page);
    await cdp.send("Input.dispatchTouchEvent", {type: "touchStart", touchPoints: [{x, y}]});
    await page.waitForTimeout(650);
    await expect(tip).toHaveText(/ reacted with 👍$/);
    await cdp.send("Input.dispatchTouchEvent", {type: "touchEnd", touchPoints: []});
  } else { await page.mouse.move(1, 1); await chip(page).hover(); }
  await expect(tip).toHaveText(/ reacted with 👍$/);
  await expect(tip).not.toContainText("mem_");
  await capture("detail", message, '[data-message-id="msg_reactions"]');
  await expect(page.getByRole("dialog", {name: "👍 reactions", exact: true})).toHaveCount(0);
  await message.getByRole("button", {name: "See who reacted 👍", exact: true}).count().then((n) => expect(n).toBe(0));

  // A held older reaction read may arrive last, but sequence 20 cannot replace 21.
  const olderRead = (url: URL) => url.pathname.endsWith("/api/v1/messages:batch-get") &&
    url.searchParams.get("message_ids")?.split(",").includes("msg_reactions") === true;
  let releaseOlder!: () => void;
  const holdOlder = new Promise<void>(resolve => { releaseOlder = resolve; });
  let readSequence: number | undefined;
  await page.route(olderRead, async route => {
    const response = await route.fetch();
    const body = await response.json();
    readSequence = body.messages.find((row: {id: string}) => row.id === "msg_reactions")?.reactions.sequence;
    await holdOlder;
    await route.fulfill({response});
  }, {times: 1});
  try {
    await expect(await request.post(`${mock}/test/reactions-event`, {data: {message_id: "msg_reactions", reactions: {sequence: 20, items: [summary("👍", 4, true)], more_emoji: 0, next_cursor: null}}})).toBeOK();
    await expect.poll(() => readSequence).toBe(20);
    await expect(await request.post(`${mock}/test/reactions-event`, {data: {message_id: "msg_reactions", reactions: {sequence: 21, items: [summary("👍", 5, true)], more_emoji: 0, next_cursor: null}}})).toBeOK();
    // Owed per-message reads are serialized. A cursor reset starts an
    // independent history read that can publish 21 while the batch is held.
    await expect(await request.post(`${mock}/test/pagepaths/action`, {data: {cursor_reset: true}})).toBeOK();
    await expect(chip(page)).toContainText("5");
    const delivered = page.waitForResponse(response => olderRead(new URL(response.url())));
    releaseOlder();
    const response = await delivered;
    expect(await response.finished()).toBeNull();
  } finally {
    releaseOlder();
  }
  await page.waitForTimeout(150);
  await expect(chip(page)).toContainText("5");

  // A local failure may predate archival; its exact-request Retry locks too.
  let refusedRemovals = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages/msg_reactions/reactions"), route => {
    // ca46296 M-074: removing your reaction is DELETE; reads do not consume the fault.
    if(route.request().method()!=="DELETE")return route.continue();
    refusedRemovals++;return route.fulfill({status:503,contentType:"application/json",headers:{"X-Teamup-Proxy-Admission":"not-sent"},body:JSON.stringify({error:{code:"upstream_unavailable",message:"offline"}})});
  });
  await chip(page).click();
  await expect.poll(() => refusedRemovals).toBe(1);
  await expect(message.getByRole("alert")).toContainText("Couldn't remove 👍");

  // Archived channels expose no add/remove or retained Retry mutation.
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  snapshot.channels[0] = {...snapshot.channels[0], status: "archived", archived_at: "2026-10-15T01:00:00Z"};
  snapshot.through_sequence++;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  await request.post(`${mock}/test/p6-event`, {data:{event_type:"channel.updated",resource_type:"channel",resource_id:snapshot.channels[0].id}});
  await expect(chip(page)).toBeDisabled();
  // E-7 makes only adding and removing read-only: who reacted (R-1) stays on an archived message.
  if (testInfo.project.name === "phone") {
    const at = (await chip(page).boundingBox())!, cdp = await page.context().newCDPSession(page);
    await cdp.send("Input.dispatchTouchEvent", {type: "touchStart", touchPoints: [{x: at.x + at.width / 2, y: at.y + at.height / 2}]});
    await page.waitForTimeout(650);
    await expect(tip).toHaveText(/ reacted with 👍$/);
    await cdp.send("Input.dispatchTouchEvent", {type: "touchEnd", touchPoints: []});
    await page.locator("#messages-heading").tap(); // dismiss on the channel heading; (5,5) is the phone navigation trigger
  } else {
    await page.mouse.move(1, 1); await chip(page).hover();
    await expect(tip, "archived: hover says who reacted").toHaveText(/ reacted with 👍$/);
    await page.mouse.move(1, 1);
    // A real keyboard path (a script focus is not :focus-visible): from the search box at the top, Tab forward to the chip.
    await openPhoneSearch(page);
    await page.getByRole("combobox", {name: "Search messages"}).focus();
    for (let step = 0; step < 150 && !(await chip(page).evaluate(element => element === document.activeElement)); step++) await page.keyboard.press("Tab");
    await expect(chip(page), "archived: the chip takes keyboard focus").toBeFocused();
    await expect(tip, "archived: keyboard focus says who reacted").toHaveText(/ reacted with 👍$/);
  }
  if (await touchDevice(page)) {
    // On touch the archived message's sheet offers no Add reaction.
    await message.getByRole("button", {name: "Message actions", exact: true}).click();
    await expect(page.getByRole("dialog", {name: "Message actions", exact: true}).getByRole("button")).toHaveText(["Reply", "Reply all", "Copy text"]);
    await page.keyboard.press("Escape");
  } else await expect(message.getByRole("button", {name: "Add reaction", exact: true})).toHaveCount(0);
  await expect(message.getByRole("button", {name: "Retry", exact: true})).toBeDisabled();
  await capture("archived", message, '[data-message-id="msg_reactions"]');

  // Reaction UI never emits message admission, receipt mutation, notification,
  // or wake endpoints. Test controls are outside /api and excluded here.
  expect(apiMutations.filter((path) => path.endsWith("/api/v1/messages") || /inbox:seen|read.state|notification|wake/.test(path))).toEqual([]);
});
