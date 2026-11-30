import {openPhoneSearch} from "./phone-controls";
import {memberCard} from "./member-card-helpers";
import {seedDemoRead} from "./readscroll-test-setup";
import {settleSeen} from "./seen-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await seedDemoRead(request); // the page opens at the latest; sending from a first-unread open reads the channel (R-2)
});

async function ready(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await settleSeen(page);
}

async function openPersonal(page: Page, project: string, name: "Mentions" | "For you" | "Questions") {
  if (project === "phone") await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: name === "Questions" ? /^Questions/ : name, exact: name !== "Questions"}).click();
}

function mentioned(id: string, sequence: number, text: string, mentions: unknown[], patch: Record<string, unknown> = {}) {
  return {id, accepted_sequence: sequence, sender_member_id: "mem_codex", channel_id: "chn_global", recipient_member_ids: ["human_peer"],
    content: {format: "text/markdown", text}, priority: "normal", reply_to_message_id: null, created_at: "2026-10-18T12:00:00Z", read_state: [], mentions, ...patch};
}

async function append(request: APIRequestContext, message: unknown) {
  await request.post(`${mock}/test/append-message`, {data: message});
}

test("keyboard and touch mention picks send exact spans without changing addressing", async ({page, request}, info) => {
  await ready(page);
  const notification = page.getByRole("button", {name: "Notifications", includeHidden: true});
  const sound = page.getByRole("button", {name: "Message sound", includeHidden: true});
  const beforeNotification = await notification.getAttribute("aria-pressed");
  const beforeSound = await sound.getAttribute("aria-pressed");
  const beforeUnread = await page.locator(".unread-badge").count();
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  await box.fill("Hello @own");
  await expect(page.getByRole("listbox", {name: "Members to mention"})).toBeVisible();
  await box.press("Enter");
  await box.type("and #web");
  const list = page.getByRole("listbox", {name: "Channels to mention"});
  await expect(list).toBeVisible();
  for (const theme of ["light", "dark"]) {
    await page.evaluate(value => document.documentElement.dataset.theme = value, theme);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include('[role="listbox"]').analyze()).violations).toEqual([]);

  }
  const option = page.getByRole("option", {name: /#webui/});
  if (info.project.name === "phone") await option.tap(); else await option.click();
  await box.press("Control+Enter");
  await expect.poll(async () => await (await request.get(`${mock}/test/last-message`)).json()).toMatchObject({
    recipient_member_ids: expect.any(Array),
    mentions: [{start: 6, length: 6, kind: "member", id: "human_self"}, {start: 17, length: 6, kind: "channel", id: "chn_webui"}],
  });
  const sent = await (await request.get(`${mock}/test/last-message`)).json();
  expect(sent.recipient_member_ids).not.toContain("human_self");
  await expect(notification).toHaveAttribute("aria-pressed", beforeNotification!);
  await expect(sound).toHaveAttribute("aria-pressed", beforeSound!);
  await expect(page.locator(".unread-badge")).toHaveCount(beforeUnread);
});

test("one Escape closes a pasted mention list until typing or a caret move reopens it", async ({page, context}) => {
  await ready(page);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.evaluate(() => navigator.clipboard.writeText("@Owner"));
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  const list = page.getByRole("listbox", {name: "Members to mention", exact: true});
  await box.focus();
  await box.press("Control+V");
  await expect(box).toHaveValue("@Owner");
  await expect(list).toBeVisible();

  await box.press("Escape");
  await expect(list, "one Escape closes the pasted mention suggestions").toHaveCount(0);
  await page.waitForTimeout(250);
  await expect(list, "the dismissed list does not reopen on its own").toHaveCount(0);

  await box.type("x");
  await expect(list, "typing is allowed to reopen mention suggestions").toBeVisible();
  await box.press("Escape");
  await expect(list).toHaveCount(0);
  await box.press("ArrowLeft");
  await expect(list, "moving the caret inside the mention is allowed to reopen suggestions").toBeVisible();
});

test("one Escape closes a programmatically filled mention list until a new input event", async ({page}) => {
  await ready(page);
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  const list = page.getByRole("listbox", {name: "Members to mention", exact: true});
  await box.fill("@Owner");
  await expect(list).toBeVisible();

  await box.press("Escape");
  await expect(list, "one Escape closes suggestions after a programmatic value change").toHaveCount(0);
  await page.waitForTimeout(250);
  await expect(list, "the dismissed list stays closed without a new input event").toHaveCount(0);

  await box.type("x");
  await expect(list, "typing is allowed to reopen mention suggestions").toBeVisible();
  await box.press("Escape");
  await expect(list).toHaveCount(0);
  await box.press("ArrowLeft");
  await expect(list, "moving the caret into a mention is allowed to reopen suggestions").toBeVisible();
});

test("picker keeps every candidate and follows saved member order", async ({page, request}) => {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const extra = Array.from({length: 10}, (_, index) => ({...snapshot.members[0], id: `mem_extra_${index}`, display_name: `Person ${index}`}));
  snapshot.members.push(...extra); snapshot.live.members.push(...structuredClone(extra)); snapshot.through_sequence++;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  const order = ["mem_extra_9", "human_self", ...extra.slice(0, 9).map((member: {id: string}) => member.id)];
  await request.post(`${mock}/test/sidebar-order`, {data: {revision: 1, channels: [], members: order}});
  await ready(page);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("@");
  const list = page.getByRole("listbox");
  const options = list.getByRole("option");
  await expect(options).toHaveCount(16);
  await expect(options.nth(0)).toContainText("Person 9");
  await expect(options.nth(1)).toContainText("Owner");
  await expect(options.nth(0).locator("img.member-avatar")).toBeVisible();
  await expect(options.last()).toBeVisible();
  expect(await list.evaluate(element => element.scrollHeight > element.clientHeight)).toBe(true);
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  for (let index = 0; index < 10; index++) await box.press("ArrowDown");
  await expect(box).toHaveAttribute("aria-activedescendant", await options.nth(9).getAttribute("id") ?? "missing-option-id");
  await expect(options.nth(9)).toBeInViewport();
});

test("search keeps a late matched excerpt when an earlier mention is outside it", async ({page, request}, info) => {
  test.skip(info.project.name !== "desktop", "the desktop probe permanently pins the reviewer regression");
  const text = `@Owner ${"x".repeat(220)} needle`;
  await append(request, mentioned("msg_late_search", 201, text, [{start: 0, length: 6, kind: "member", id: "human_self", name: "Owner", state: "active", source: "explicit"}]));
  await ready(page);
  await openPhoneSearch(page); const search = page.getByRole("combobox", {name: "Search messages"});
  await search.fill("needle"); await search.press("Enter");
  const result = page.getByRole("dialog", {name: "Search messages"}).locator(".search-result").filter({hasText: "needle"});
  await expect(result.locator("mark")).toHaveText("needle");
  const excerpt = result.locator(".search-excerpt");
  await expect(excerpt).toContainText("…");
  const shown = (await excerpt.textContent())!, before = shown.slice(0, shown.indexOf("needle")).replace(/^…/u, "");
  expect(Array.from(before).length).toBeLessThanOrEqual(40);
  await expect(result.getByRole("button", {name: "Member Owner"})).toHaveCount(0);
});

test("mentioned code keeps the latest copy attempt status", async ({page, request}, info) => {
  test.skip(info.project.name !== "desktop", "one controlled browser is sufficient for the copy race");
  await page.addInitScript(() => {const state=window as unknown as {copyRequests:Array<{resolve:()=>void;reject:(error:Error)=>void}>};state.copyRequests=[];Object.defineProperty(navigator,"clipboard",{value:{writeText:()=>new Promise<void>((resolve,reject)=>state.copyRequests.push({resolve,reject}))}});});
  await append(request, mentioned("msg_code_mention", 201, "```\n@Owner\n```", [{start: 4, length: 6, kind: "member", id: "human_self", name: "Owner", state: "active", source: "explicit"}]));
  await ready(page);
  const snippet=page.locator('[data-message-id="msg_code_mention"] .code-snippet'),button=snippet.getByRole("button",{name:"Copy code"});
  await button.click();await button.click();
  const settle=async(index:number,success:boolean)=>page.evaluate(async({index,success})=>{const item=(window as unknown as {copyRequests:Array<{resolve:()=>void;reject:(error:Error)=>void}>}).copyRequests[index];success?item.resolve():item.reject(new DOMException("Denied","NotAllowedError"));await Promise.resolve();await Promise.resolve();},{index,success});
  await settle(1,true);await expect(snippet.getByRole("status")).toHaveText("Code copied.");
  await settle(0,false);await expect(snippet.getByRole("status")).toHaveText("Code copied.");
});

test("Markdown and code keep formatting while chips rename on every body projection", async ({page, request}, info) => {
  const original = mentioned("msg_markdown", 201, "**Hi @Local_Boss** and `@Local_Boss` in #webui", [
    {start: 5, length: 11, kind: "member", id: "human_self", name: "Local_Boss", state: "active", source: "explicit"},
    {start: 24, length: 11, kind: "member", id: "human_self", name: "Local_Boss", state: "active", source: "explicit"},
    {start: 40, length: 6, kind: "channel", id: "chn_webui", name: "webui", state: "active", source: "explicit"},
  ], {recipient_member_ids: ["human_self"]});
  await append(request, original);
  await append(request, mentioned("msg_reply", 202, "Reply", [], {reply_to_message_id: "msg_markdown"}));
  await ready(page);
  const row = page.locator('[data-message-id="msg_markdown"]');
  await expect(row.locator(".message-content strong")).toContainText("Hi");
  await expect(row.locator("code").getByRole("button", {name: "Member Owner"})).toBeVisible();
  await row.getByRole("button", {name: "Member Owner"}).first().click();
  await expect(memberCard(page)).toContainText("Owner");
  await page.keyboard.press("Escape");
  await expect(page.locator('[data-message-id="msg_reply"] .reply-quote').getByRole("button", {name: "Member Owner"}).first()).toBeVisible();

  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  snapshot.members.find((member: {id: string}) => member.id === "human_self").display_name = "Renamed Owner";
  snapshot.live.members.find((member: {id: string}) => member.id === "human_self").display_name = "Renamed Owner";
  snapshot.channels.find((channel: {id: string}) => channel.id === "chn_webui").name = "frontend";
  snapshot.through_sequence++;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  await expect(row.getByRole("button", {name: "Member Renamed Owner"}).first()).toBeVisible();

  await openPersonal(page, info.project.name, "For you");
  await expect(page.getByRole("region", {name: "Messages for you"}).locator(".mention-chip").filter({hasText:"Renamed Owner"}).first()).toBeVisible();
  if (info.project.name === "desktop") {
    await openPhoneSearch(page); const search = page.getByRole("combobox", {name: "Search messages"});
    await search.fill("Local_Boss"); await search.press("Enter");
    await expect(page.getByRole("dialog", {name: "Search messages"}).locator(".mention-chip").filter({hasText:"Renamed Owner"}).first()).toBeVisible();
    await search.press("Escape");
  }
  await page.getByRole("region", {name: "Messages for you"}).locator(".ui-list-primary").first().click();
  await expect(page.getByRole("heading", {name: "# global", exact: true})).toBeVisible();
});

test("Questions list and detail render annotated body chips", async ({page, request}, info) => {
  const questions=[{id:"q1",prompt:"Choose",multi_select:false,choices:[]}];
  await request.post(`${mock}/test/qa-seed`,{data:[mentioned("msg_question_mention",201,"Ask @Owner",[{start:4,length:6,kind:"member",id:"human_self",name:"Owner",state:"active",source:"explicit"}],{sender_member_id:"human_peer",recipient_member_ids:["human_self"],question_batch:{answerer_member_id:"human_self",state:"open",questions,answers:null,closed_by_member_id:null,closed_at:null,reply_status:null,reply_message_id:null}})]});
  await ready(page);await openPersonal(page,info.project.name,"Questions");
  await expect(page.locator(".question-row .mention-chip").filter({hasText:"Owner"})).toBeVisible();
  await page.locator(".question-row .ui-list-primary").click();
  await expect(page.locator(".question-source").getByRole("button",{name:"Member Owner"})).toBeVisible();
});

test("dismissed chips use one serialized read, AT-46 card, fallback and Retry", async ({page, request}, info) => {
  await request.post(`${mock}/test/former-member`, {data: {fail_reads: 1}});
  await append(request, mentioned("msg_former", 201, "Hello @Former", [{start: 6, length: 7, kind: "member", id: "human_former", name: "Former", state: "dismissed", source: "explicit"}]));
  await ready(page);
  const chip = page.getByRole("button", {name: "Member Former, dismissed"});
  await chip.click();
  await expect(page.getByRole("status").filter({hasText: "Couldn’t load member."})).toBeVisible();
  await page.locator(".mention-card").filter({hasText: "Couldn’t load member."}).getByRole("button", {name: "Retry", exact: true}).click();
  const card = memberCard(page);
  await expect(card).toContainText("Former Teammate");
  expect(await (await request.get(`${mock}/test/former-member`)).json()).toMatchObject({reads: 2});
  await page.keyboard.press("Escape"); await chip.click();
  await expect(card).toContainText("Former Teammate");
  expect(await (await request.get(`${mock}/test/former-member`)).json()).toMatchObject({reads: 2});
});

test("Mentions handles empty, error Retry, paging, live refresh, and opening", async ({page, request}, info) => {
  await ready(page); await openPersonal(page, info.project.name, "Mentions");
  await expect(page.getByText("No one has mentioned you yet.")).toBeVisible();
  await request.post(`${mock}/test/mention-pages`, {data: {fail_reads: 1}});
  // R-36a: only a refresh re-reads an open personal view; a cursor_reset is one.
  await request.post(`${mock}/test/pagepaths/action`, {data: {cursor_reset: true}});
  await expect(page.getByRole("alert")).toContainText("The room had a problem with this. Try again; if it keeps happening, restart the room.");
  await page.locator(".mentions-view").getByRole("alert").filter({hasText: "Couldn’t load mentions"}).getByRole("button", {name: "Retry", exact: true}).click();
  await expect(page.getByText("No one has mentioned you yet.")).toBeVisible();

  // MB-2 merges arrivals into an open view, so the 21 mentions are in the room before the view opens.
  if (info.project.name === "phone") await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: "# global", exact: true}).click();
  for (let index = 0; index < 21; index++) await append(request, mentioned(`msg_page_${index}`, 201 + index, `Mention ${index} @Owner`, [{start: 9 + String(index).length, length: 6, kind: "member", id: "human_self", name: "Owner", state: "active", source: "explicit"}]));
  // The page has the last arrival (and so the new head) before the view reads its first page.
  await expect(page.locator('[data-message-id="msg_page_20"]')).toBeVisible();
  await openPersonal(page, info.project.name, "Mentions");
  await expect(page.getByText("Mention 20")).toBeVisible();
  await expect(page.locator(".mentions-view li")).toHaveCount(20);
  await page.getByRole("button", {name: "Load older mentions"}).click();
  await expect(page.locator(".mentions-view li")).toHaveCount(21);
  await page.locator(".mentions-view li").filter({hasText: "Mention 0"}).locator(".ui-list-primary").click();
  await expect(page.getByRole("heading", {name: "# global", exact: true})).toBeVisible();
});

test("a removed mention target reports failure and leaves the list (BASEFIXPAGE G-4)", async ({page, request}, info) => {
  // In # webui, which the page has not loaded, so opening a row reads the message itself.
  const mention = (id: string, sequence: number) => mentioned(id, sequence, `Gone test ${id} @Owner`, [{start: 15 + id.length, length: 6, kind: "member", id: "human_self", name: "Owner", state: "active", source: "explicit"}], {channel_id: "chn_webui"});
  await append(request, mention("msg_gone_a", 201));
  await append(request, mention("msg_gone_b", 202));
  await ready(page); await openPersonal(page, info.project.name, "Mentions");
  const rows = page.locator(".mentions-view li");
  await expect(rows).toHaveCount(2);
  await page.route((url) => url.pathname.endsWith("/api/v1/messages/msg_gone_a"), (route) => route.fulfill({status: 404, json: {error: {code: "not_found", message: "no such message"}}}));
  await rows.filter({hasText: "msg_gone_a"}).locator(".ui-list-primary").click();
  await expect(page.getByRole("alert").filter({hasText: "This message isn't available."})).toBeVisible();
  await expect(rows).toHaveCount(1);
  await expect(rows.filter({hasText: "msg_gone_a"})).toHaveCount(0);
});

test("uncertain retry reuses exact mention spans and draft retarget keeps them", async ({page, request}, info) => {
  await ready(page);
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  await box.fill("Hi @cod"); await box.press("Enter");
  if(info.project.name === "phone") await page.getByRole("button", {name:"Channels",exact:true}).click();
  await page.getByRole("button", {name: "# webui", exact: true}).click();
  await expect(page.locator(".draft-retarget")).toBeVisible();
  await page.getByRole("button", {name: /Retarget draft/}).click();
  await request.post(`${mock}/test/lose-next-message-response`);
  await box.press("Control+Enter");
  await expect(page.locator(".composer").getByRole("button", {name: "Retry", exact: true})).toBeVisible();
  await page.locator(".composer").getByRole("button", {name: "Retry", exact: true}).click();
  const result = await (await request.get(`${mock}/test/message-attempts`)).json();
  expect(result.attempts).toHaveLength(2);
  expect(result.attempts[1]).toEqual(result.attempts[0]);
  expect(result.attempts[0].body.mentions).toEqual([{start: 3, length: 15, kind: "member", id: "mem_codex"}]);
});

test("chips and Mentions view are accessible in both themes", async ({page, request}, info) => {
  await append(request, mentioned("msg_mention_self", 201, "Hello @Local Boss in #webui", [
    {start: 6, length: 11, kind: "member", id: "human_self", name: "Local Boss", state: "active", source: "explicit"},
    {start: 21, length: 6, kind: "channel", id: "chn_webui", name: "webui", state: "active", source: "explicit"},
  ]));
  await ready(page); await openPersonal(page, info.project.name, "Mentions");
  await expect(page.getByRole("region", {name: "Mentions"})).toContainText("Hello");
  await expect(page.locator(".mentions-view .mention-chip").filter({hasText:"Owner"})).toBeVisible();
  for (const theme of ["light", "dark"]) {
    await page.evaluate(value => document.documentElement.dataset.theme = value, theme);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include('[aria-label="Mentions"]').analyze()).violations).toEqual([]);

  }
});
