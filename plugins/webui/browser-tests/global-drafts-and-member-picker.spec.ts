import {expectComposerText} from "./composer-editor-helpers";
import {setChoiceByHit} from "./choice-hit";
import {togglePreference} from "./preference-controls";
import {openSettings as openRoomSettings} from "./phone-controls";
import {replyReceipt} from "./receipt-fixture";
import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expect, test, type Page, type APIRequestContext} from "./csp-test";
import {chooseRecipient,clearDefaultRecipients,defaultEveryone} from "./composer-helpers";
import {openProjectRename} from "./preference-controls";
import {reachMessage, useDemoHistory} from "./conversation-window";

// Decision: assert browser-observable results, including CAS race cuts and
// audio API calls. Serves: the owner's fifth UI review. Evidence: alias and
// sound cross asynchronous boundaries. Alternative: DOM-only smoke tests
// miss stale saves and silent chimes. Cost: a recording audio/notification
// stand-in; this proves scheduling, not audible hardware output or Safari.
// a failed name read is logged; the last header name remains and focus retries.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
async function load(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
}
async function selectChannel(page: Page, name: string) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
}
async function settings(page: Page) {
  await openRoomSettings(page);
  return page.getByRole("dialog", {name: "Settings", exact: true});
}
async function rename(page: Page) {
  return openProjectRename(page);
}
async function setName(request:APIRequestContext,display_name:string|null){const r=await request.post(`${mock}/test/project-config`,{data:{display_name}});expect(r.ok()).toBe(true);}
async function configReload(page: Page, request: APIRequestContext) {
  const reply = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith("/api/v1/config") && response.request().method() === "GET");
  const event = await request.post(`${mock}/test/live-event`, {data: {event_type: "config.changed", resource_type: "config", resource_id: "settings"}});
  expect(event.ok()).toBe(true);
  await reply;
}
test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("new global drafts address everyone with one inline To chip and send exact IDs", async ({page, request}) => {
  await defaultEveryone(page);
  await load(page);
  const chips = page.locator(".recipient-chips li");
  await expect(chips).toHaveText(["Everyone in # global"]);
  await expect(page.getByRole("button", {name: "Add recipient", exact: true})).toHaveCount(0);
  const label = (await page.locator(".to-label").boundingBox())!;
  const chip = (await chips.boundingBox())!;
  expect(Math.abs(label.y + label.height / 2 - (chip.y + chip.height / 2))).toBeLessThan(3);
  expect(label.x + label.width).toBeLessThan(chip.x);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("For the channel");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const expected = snapshot.members.filter((member: {id: string; membership: string}) => member.id !== snapshot.caller.member_id && member.membership === "active").map((member: {id: string}) => member.id);
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.recipient_member_ids).toEqual(expected);
  await expectComposerText(page.getByRole("textbox", {name: "Message", exact: true}), "");
  await expect(chips).toHaveText(["Everyone in # global"]);
});

test("the add picker expands the channel audience, not unrelated agents", async ({page, request}) => {
  await defaultEveryone(page);
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  room.cohorts = room.cohorts.filter((item: {channel_id: string}) => item.channel_id !== "chn_webui");
  room.cohorts.push({channel_id: "chn_webui", member_ids: ["mem_codex"], revision: 1});
  await request.post(`${mock}/test/snapshot`, {data: room});
  await load(page);
  await selectChannel(page, "webui");
  await expect(page.locator(".recipient-chips li")).toHaveText(["Everyone in # webui"]);
  await clearDefaultRecipients(page);
  const picker = page.getByRole("button", {name: "Add recipient", exact: true});
  await expect(picker).toHaveAttribute("aria-haspopup", "dialog");
  await chooseRecipient(page, "*");
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Cohort plus people");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.recipient_member_ids).toEqual(["human_peer", "mem_codex"]);
  await picker.click();
  const choices = page.getByRole("dialog", {name: "Add recipient", exact: true});
  await expect(choices.locator('[data-recipient-id="*"]')).toHaveCount(0);
  await expect(choices.locator('[data-recipient-id="mem_claude"]')).toBeVisible();
  await page.keyboard.press("Escape");
});

test("last-used recipients are per channel, remembered after reload and restored after send", async ({page, request}) => {
  await load(page);
  const panel = await settings(page);
  await setChoiceByHit(panel.getByRole("radio", {name: "Last recipients", exact: true}));
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await clearDefaultRecipients(page);
  await chooseRecipient(page, "mem_codex");
  const input = page.getByRole("textbox", {name: "Message", exact: true});
  await input.fill("Remember Codex here");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expectComposerText(input, "");
  await expect(page.locator(".recipient-chips li")).toHaveText(["Codex 01a0b89d"]);
  await selectChannel(page, "webui");
  await clearDefaultRecipients(page);
  await chooseRecipient(page, "human_peer");
  await input.fill("Remember Reviewer there");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expectComposerText(input, "");
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.channel_id).toBe("chn_webui");
  expect(await page.evaluate(() => localStorage.getItem('teamup.webui.v1:["prj_browser_test","/test-launch/","recipient-default"]'))).toBe('"last"');
  expect(await page.evaluate(() => JSON.parse(localStorage.getItem('teamup.webui.v1:["prj_browser_test","/test-launch/","last-recipients"]')!))).toEqual({chn_global: ["mem_codex"], chn_webui: ["human_peer"]});
  await page.reload();
  await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
  await selectChannel(page, "global");
  await expect(page.locator(".recipient-chips li")).toHaveText(["Codex 01a0b89d"]);
  await selectChannel(page, "webui");
  await expect(page.locator(".recipient-chips li")).toHaveText(["Reviewer"]);
});

test("last-used defaults exclude dismissed recipients without changing an active draft", async ({page, request}) => {
  await page.addInitScript(() => {
    localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","recipient-default"]', '"last"');
    localStorage.setItem('teamup.webui.v1:["prj_browser_test","/test-launch/","last-recipients"]', JSON.stringify({chn_global: ["mem_codex", "mem_gone"]}));
  });
  await load(page);
  await expect(page.locator(".recipient-chips li")).toHaveText(["Codex 01a0b89d"]);
  await page.getByRole("textbox", {name: "Message", exact: true}).fill("Keep my explicit draft");
  const panel = await settings(page);
  await setChoiceByHit(panel.getByRole("radio", {name: "Everyone", exact: true}));
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await expect(page.locator(".recipient-chips li")).toHaveText(["Codex 01a0b89d"]);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.recipient_member_ids).toEqual(["mem_codex"]);
  await expect(page.locator(".recipient-chips li")).toHaveText(["Everyone in # global"]);
});

test("Settings separates General, Room, Access, Attachments, Plugins and Diagnostics with keyboard tabs", async ({page}) => {
  await load(page);
  const panel = await settings(page);
  await expect(panel.getByRole("tab")).toHaveText(["General", "Room", "Access", "Attachments", "Plugins", "Diagnostics"]);
  const web = panel.getByRole("tab", {name: "General", exact: true});
  await expect(web).toHaveAttribute("aria-selected", "true");
  await expect(panel.getByText("Default recipients", {exact: true})).toBeVisible();
  await expect(panel.getByRole("radio", {name: "Everyone", exact: true})).toBeChecked();
  await expect(panel.locator(".plugin-row, .worker-card")).toHaveCount(0);
  await web.focus();
  await page.keyboard.press("ArrowRight");
  await expect(panel.getByRole("tab", {name: "Room", exact: true})).toBeFocused();
  await expect(panel.getByRole("textbox", {name: "Room instructions", exact: true})).toBeVisible();
  await expect(panel.getByRole("radio", {name: "Everyone", exact: true})).toHaveCount(0);
  await page.keyboard.press("ArrowRight");
  await expect(panel.getByRole("tab", {name: "Access", exact: true})).toBeFocused();
  await expect(panel.getByRole("region", {name: "Trusted browsers", exact: true})).toBeVisible();
  await expect(panel.getByRole("radio", {name: "Everyone", exact: true})).toHaveCount(0);
  await page.keyboard.press("ArrowRight");
  await expect(panel.getByRole("tab", {name: "Attachments", exact: true})).toBeFocused();
  await expect(panel.getByRole("region", {name: "Room attachments", exact: true})).toBeVisible();
  await page.keyboard.press("ArrowRight");
  await expect(panel.getByRole("tab", {name: "Plugins", exact: true})).toBeFocused();
  await expect(panel.locator(".plugin-row").first()).toBeVisible();
  await expect(panel.locator(".worker-card")).toHaveCount(0);
  await page.keyboard.press("ArrowRight");
  await expect(panel.getByRole("tab", {name: "Diagnostics", exact: true})).toBeFocused();
  await expect(panel.locator(".worker-card")).toHaveCount(0);
  await expect(panel.getByRole("heading", {name:"Plugins", exact:true})).toBeVisible();
  await page.keyboard.press("ArrowRight");
  await expect(web).toBeFocused();
  await page.keyboard.press("ArrowLeft");
  await expect(panel.getByRole("tab", {name: "Diagnostics", exact: true})).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
  await expect(page.getByRole("button", {name: page.viewportSize()!.width <= 640 ? "More" : "Settings", exact: true})).toBeFocused();
});

test("a non-admin has personal Web UI settings but no plugin or diagnostics controls", async ({page, request}) => {
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  await request.post(`${mock}/test/snapshot`, {data: {...room, caller: {role: "agent", member_id: "mem_codex"}}});
  await load(page);
  const panel = await settings(page);
  // No administrator tabs; Access is not tied to plugin administration, so it may be there.
  await expect(panel.getByRole("tab", {name: /^(Room|Attachments|Plugins|Diagnostics)$/})).toHaveCount(0);
  await expect(panel.getByRole("radio", {name: "Light", exact: true})).toBeVisible();
  await expect(panel.locator(".plugin-row, .worker-card")).toHaveCount(0);
  await expect(panel.getByText("Diagnostics", {exact: true})).toHaveCount(0);
  await setChoiceByHit(panel.getByRole("radio", {name: "Dark", exact: true}));
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
});

test("theme stays in Settings and sound stays in the app bar after reload", async ({page}) => {
  await load(page);
  const sound = page.getByRole("button", {name: "Message sound", exact: true, includeHidden: true});
  await expect(sound).toHaveAttribute("aria-pressed", "true");
  await togglePreference(page,"sound");
  await expect(sound).toHaveAttribute("aria-pressed", "false");
  const panel = await settings(page);
  await expect(panel.getByRole("checkbox", {name: "Play a sound", exact: true})).toHaveCount(0);
  await setChoiceByHit(panel.getByRole("radio", {name: "Dark", exact: true}));
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await page.reload();
  await expect(sound).toHaveAttribute("aria-pressed", "false");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  const again = await settings(page);
  await expect(again.getByRole("checkbox", {name: "Play a sound", exact: true})).toHaveCount(0);
  await expect(again.getByRole("radio", {name: "Dark", exact: true})).toBeChecked();
});

// The demo room starts with seven unread messages. Name updates preserve that count.
test("configured room name is shared across pages, reloads and clears to no heading",async({page,context,request})=>{
 await setName(request,"协作 🚀");await load(page);await expect(page.getByRole("heading",{level:1})).toHaveText("协作 🚀");await expect(page).toHaveTitle("(7) 协作 🚀 · Teamup");const dialog=await settings(page);await expect(dialog.getByText("Change it with: teamup config set display_name <name>",{exact:true})).toHaveCount(0);await expect(dialog.getByRole("group",{name:"Room name",exact:true})).toHaveCount(0);const peer=await context.newPage();await load(peer);await expect(peer.getByRole("heading",{level:1})).toHaveText("协作 🚀");await peer.close();await page.reload();await expect(page).toHaveTitle("(7) 协作 🚀 · Teamup");await setName(request,null);await configReload(page,request);await expect(page.getByRole("heading",{level:1})).toHaveCount(0);await expect(page).toHaveTitle("(7) Teamup");
});

test("an untouched Room name follows an external config refresh without conflict actions",async({page,request})=>{
 await setName(request,"First");await load(page);await expect(page.getByRole("heading",{level:1})).toHaveText("First");await setName(request,"Someone else's name");await configReload(page,request);await expect(page.getByRole("heading",{level:1})).toHaveText("Someone else's name");await expect(page.getByRole("alert").filter({hasText:"Changed elsewhere"})).toHaveCount(0);
});

test("external name refresh has no editable draft or Cancel and writes nothing",async({page,request})=>{
 const writes:string[]=[];page.on("request",r=>{if(r.method()!=="GET"&&/\/(project|config)$/.test(new URL(r.url()).pathname))writes.push(r.url());});await load(page);await setName(request,"New shared name");await configReload(page,request);await expect(page.getByRole("heading",{level:1})).toHaveText("New shared name");await expect(page.getByRole("button",{name:"Cancel",exact:true})).toHaveCount(0);expect(writes).toEqual([]);
});

test("delayed older config read cannot roll back a newer running-name read",async({page,request})=>{
 await load(page);let release!:()=>void;const gate=new Promise<void>(r=>release=r);let start!:()=>void;const pending=new Promise<void>(r=>start=r);await page.route(url => /\/api\/v1\/config$/.test(url.pathname),async route=>{const response=await route.fetch();start();await gate;await route.fulfill({response});},{times:1});
 try{const first=configReload(page,request);await pending;await setName(request,"Newest");const queued=request.post(`${mock}/test/live-event`,{data:{event_type:"config.changed",resource_type:"config",resource_id:"settings"}});release();await first;expect((await queued).ok()).toBe(true);await expect(page.getByRole("heading",{level:1})).toHaveText("Newest");await page.evaluate(()=>new Promise<void>(done=>requestAnimationFrame(()=>requestAnimationFrame(()=>done()))));await expect(page.getByRole("heading",{level:1})).toHaveText("Newest");await expect(page).toHaveTitle("(7) Newest · Teamup");}finally{release();}
});

test("a failed config name read is logged, keeps the last header name and retries on focus",async({page,request})=>{
 await setName(request,"Last known name");await load(page);const consoleMessages:string[]=[];page.on("console",message=>consoleMessages.push(message.text()));await page.route(url => /\/api\/v1\/config$/.test(url.pathname),route=>route.fulfill({status:500,json:{error:{code:"internal",message:"Config read failed"}}}),{times:1});await configReload(page,request);await expect(page.getByRole("heading",{level:1})).toHaveText("Last known name");await expect(page).toHaveTitle("(7) Last known name · Teamup");await expect.poll(()=>consoleMessages).toEqual(expect.arrayContaining([expect.stringContaining("Config read failed")]));await expect(page.getByText("Config read failed",{exact:true})).toHaveCount(0);await setName(request,"Recovered name");await configReload(page,request);await expect(page.getByRole("heading",{level:1})).toHaveText("Recovered name");
});


test("a configured 128-code-point Unicode name renders without truncating emoji",async({page,request})=>{
 const name="🚀".repeat(128);await setName(request,name);await load(page);await expect(page.getByRole("heading",{level:1})).toHaveText(name);expect(await page.locator(".topbar").evaluate(n=>n.scrollWidth-n.clientWidth)).toBeLessThanOrEqual(1);const panel=await settings(page);await expect(panel.getByRole("group",{name:"Room name",exact:true})).toHaveCount(0);
});


test("the owner's composed Markdown is admitted as Markdown and rendered with line breaks", async ({page, request}) => {
  await load(page);
  const body = "**Owner-written Markdown**\nA line\nAnother line\n\n- First item\n- Second item\n\n[Safe link](https://example.com/)";
  await page.getByRole("textbox", {name: "Message", exact: true}).fill(body);
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-message`)).json())?.content).toEqual({format: "text/markdown", text: body});
  const content = page.locator('[data-message-id="msg_browser"] .message-content');
  await expect(content.locator("strong")).toHaveText("Owner-written Markdown");
  await expect(content.locator("li")).toHaveText(["First item", "Second item"]);
  await expect(content.getByRole("link", {name: "Safe link (opens in a new tab)", exact: true})).toHaveAttribute("href", "https://example.com/");
  await expect(content.locator("br")).toHaveCount(2);
});

test("same-sender messages to different people show a fresh header; reordered identical recipients continue", async ({page, request}) => {
  await useDemoHistory(request);
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  const audience = room.members.filter((member: {id: string}) => member.id !== "human_self");
  const everyone = audience.map((member: {id: string}) => member.id);
  for (const [index, recipient_member_ids] of [["mem_codex"], everyone, [...everyone].reverse()].entries()) {
    await request.post(`${mock}/test/append-message`, {data: {id: `msg_address_group_${index}`, accepted_sequence: 201 + index,
      sender_member_id: "human_self", channel_id: "chn_global", recipient_member_ids, priority: "normal", reply_to_message_id: null,
      content: {format: "text/markdown", text: `Header grouping ${index}`}, created_at: `2026-10-13T16:00:0${index}Z`,
      read_state: recipient_member_ids.map((member_id: string) => replyReceipt(member_id))}});
  }
  await load(page);
  await reachMessage(page, "msg_address_group_2");
  const first = page.locator('[data-message-id="msg_address_group_0"]');
  const second = page.locator('[data-message-id="msg_address_group_1"]');
  const third = page.locator('[data-message-id="msg_address_group_2"]');
  await expect(first.locator("article")).toHaveAttribute("data-continued", "false");
  await expect(first.locator(".recipients")).toBeVisible();
  await expect(first.locator(".recipients")).toContainText("Codex 01a0b89d");
  await expect(second.locator("article")).toHaveAttribute("data-continued", "false");
  await expect(second.locator(".sender").getByRole("button")).toBeVisible();
  await expect(second.locator(".message-avatar img")).toHaveCount(1);
  await expect(second.locator(".recipients")).toBeVisible();
  for (const member of audience) await expect(second.locator(".recipients")).toContainText(member.display_name);
  await expect(third.locator("article")).toHaveAttribute("data-continued", "true");
  // The sender remains accessible but is visually clipped on continuations.
  expect(await third.locator(".sender").evaluate((element) => getComputedStyle(element).clip)).toBe("rect(0px, 0px, 0px, 0px)");
  await expect(third.locator(".sender").getByRole("button")).toHaveCount(0);
  await expect(third.locator(".recipients")).toBeHidden();
  await expect(third.locator(".message-avatar img")).toHaveCount(0);
});


test("Add agent stays unavailable during later host capability refreshes", async ({page, request}) => {
  let polls = 0;
  await page.route(url => /\/api\/v1\/hosts$/.test(url.pathname), async (route) => {
    polls++;
    if (polls > 1) await new Promise((resolve) => setTimeout(resolve, 250));
    await route.fulfill({json:{hosts:[]}});
  });
  await page.clock.install();
  await load(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  await page.getByRole("button", {name: "Add agent", exact: true}).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
  const dialog = page.getByRole("dialog", {name: "Create agent", exact: true});
  const unavailable = "Managed agents are starting or not running. Check them in Settings.";
  await expect(dialog).toContainText(unavailable);
  // Sample every render, including each intentionally slow host refresh.
  await dialog.evaluate((element) => {
    const states: string[] = [];
    const observe = () => states.push(element.textContent ?? "");
    const observer = new MutationObserver(observe);
    observer.observe(element, {subtree: true, childList: true, characterData: true});
    observe(); (window as unknown as {agentPollStates: string[]}).agentPollStates = states;
  });
  // host.updated triggers capability reads; no service polling.
  const before = polls;
  for (let refresh = 1; refresh <= 3; refresh++) {
    await page.clock.runFor(30_000);
    expect((await request.post(`${mock}/test/live-event`, {data:{event_type:"host.updated", resource_type:"host", resource_id:"svc_00000000000000000000000001"}})).ok()).toBe(true);
    await expect.poll(() => polls).toBeGreaterThanOrEqual(before + refresh);
    await page.waitForTimeout(300);
  }
  const states = await page.evaluate(() => (window as unknown as {agentPollStates: string[]}).agentPollStates);
  expect(states.every((text) => text.includes(unavailable) && !text.includes("Loading…"))).toBe(true);
  // The disabled Template field stays unavailable throughout the refresh.
  const template = dialog.getByRole("combobox", {name: "Template", exact: true});
  await expect(template).toBeVisible();
  await expect(template).toBeDisabled();
  await expect(template.locator("option")).toHaveText(["Unavailable"]);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`the new settings tabs and rename dialog have no axe violations in ${colorScheme}`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await load(page);
    const panel = await settings(page);
    const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
    for (const tab of ["General", "Room", "Access", "Plugins", "Diagnostics"]) {
      await panel.getByRole("tab", {name: tab, exact: true}).click();
      expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze()).violations).toEqual([]);
    }
    await panel.getByRole("button", {name: "Close", exact: true}).click();
    // reopen after the previous Settings instance finishes its close.
    await expect(panel).toHaveCount(0, {timeout: 420});
    await rename(page);
    expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze()).violations).toEqual([]);
  });
}
