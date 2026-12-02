import {openSettings as openRoomSettings} from "./phone-controls";
import {readMessageEnd} from "./seen-helpers";
import {openPaired, expectPageConnected} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Locator, type Page} from "./csp-test";
import {closeMemberCard, openMemberCard} from "./member-card-helpers";
import {chooseRecipient,clearDefaultRecipients} from "./composer-helpers";
// ca46296 M-090/M-091: event fixtures share this origin in both affected tests.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadRoom(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await expect.poll(() => page.url()).not.toContain("#test-secret");
}

async function expectAccessible(page: Page) {
  const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(results.violations).toEqual([]);
}

test.beforeEach(async ({request}) => { await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/reset`); });

test("P6 R-31: BYOC dismissal retains the native conversation and offers no deletion", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const worker = {id: "mem_dismiss", kind: "agent", display_name: "Dismiss worker", membership: "active", authority_epoch: 1,
    presence: "online", runtime: null, activity: {status: "idle", reason: null, observed_at: "2026-10-11T12:00:00Z", historical: false}, mail_paused: false, last_online_at: null, control_mode: "byoc", worker:null, revision: 1,
    created_at: "2026-10-11T12:00:00Z", updated_at: "2026-10-11T12:00:00Z"};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, members: [...original.members, worker]}});
  await loadRoom(page);
  // Removal lives in the person's menu and is confirmed in a dialog.
  const person = page.locator("#roster-panel .person").filter({hasText: "Dismiss worker"});
  const opener = person.getByRole("button", {name: "Actions for Dismiss worker"});
  await person.hover();
  await opener.click();
  await page.getByRole("menuitem", {name: "Remove from room"}).click();
  const confirmation = page.getByRole("dialog", {name: "Remove Dismiss worker?", exact: true});
  await expect(confirmation.getByText("Its own conversation history in its app is kept.")).toBeVisible();
  await expect(confirmation.getByRole("checkbox")).toHaveCount(0);
  await expect(confirmation.getByRole("button", {name: "Remove from room"})).toBeVisible();
  // Focus starts on Cancel, the safe choice, and returns to the opener.
  await expect(confirmation.getByRole("button", {name: "Cancel"})).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(confirmation).toHaveCount(0);
  await expect(opener).toBeFocused();
});

test("proxy response loss after admission keeps the exact browser send", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  await loadRoom(page);
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Remote Boss"});
  await page.getByRole("textbox", {name: "Message"}).fill("Only one admission");
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/lose-next-message-response`);
  await page.getByRole("button", {name: "Send message"}).click();
  await expect(page.locator(".composer").getByRole("button", {name: "Retry", exact: true})).toBeVisible();
  await expect(page.getByRole("textbox", {name: "Message"})).toHaveValue("Only one admission");
  await expect(page.getByRole("button", {name: "Send message"})).toBeDisabled();
  await page.locator(".composer").getByRole("button", {name: "Retry", exact: true}).click();
  await expect(page.getByRole("article", {name: "Message from Local Boss"}).getByText("Only one admission")).toBeVisible();
  const observed = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/message-attempts`)).json();
  expect(observed.admissions).toBe(1);
  expect(observed.attempts).toHaveLength(2);
  expect(observed.attempts[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect(observed.attempts[1]).toEqual(observed.attempts[0]);
});

test("an archived channel drops its unsent draft and opens the global channel empty", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const build = {id: "chn_build", name: "build", global: false, status: "active", revision: 1, created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z"};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, through_sequence: 1, channels: [...original.channels, build]}});
  await loadRoom(page);
  await page.locator(".channel-button").filter({hasText: "# build"}).click();
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Remote Boss"});
  await page.getByRole("textbox", {name: "Message"}).fill("Keep this exact draft");
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, through_sequence: 2,
    channels: [...original.channels, {...build, status: "archived", archived_at: "2026-09-21T12:00:01Z", revision: 2}]}});
  await request.post(`${mock}/test/p6-event`, {data:{event_type:"channel.updated",resource_type:"channel",resource_id:"chn_build"}});
  // AT-412 rule 5: the archived channel's draft is removed; the composer is the open channel's own (empty).
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await expect(page.getByText(/This draft was started in/)).toHaveCount(0);
  await expect(page.getByRole("textbox", {name: "Message"})).toHaveValue("");
  expect(await page.evaluate(() => Object.keys(localStorage).filter(key => key.includes('"draft"')))).toEqual([]);
  expect(await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json()).toBeNull();
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Remote Boss"});
  await page.getByRole("textbox", {name: "Message"}).fill("Keep this exact draft");
  await page.getByRole("button", {name: "Send message"}).click();
  await expect.poll(async () => await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json()).toMatchObject({channel_id: "chn_global", recipient_member_ids: ["human_peer"], content: {text: "Keep this exact draft"}});
});

test("lost channel creation retries its exact request after refresh and navigation without clearing a newer draft", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop administration flow");
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const attempts: Array<{key: string; body: string | null}> = [];
  let admissions = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/channels"), async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    attempts.push({key: route.request().headers()["idempotency-key"], body: route.request().postData()});
    const body = route.request().postDataJSON();
    const channel = {id: "chn_original", ...body, global: false, status: "active", revision: 1,
      created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z"};
    if (attempts.length === 1) {
      admissions++;
      await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot?notify=0`, {data: {...original, through_sequence: 1, channels: [...original.channels, channel]}});
      await request.post(`${mock}/test/p6-event`, {data:{event_type:"channel.created",resource_type:"channel",resource_id:channel.id}});
      return route.fulfill({status: 502, headers: {"Content-Type": "application/json", "X-Teamup-Proxy-Admission": "unknown"}, body: JSON.stringify({error: {code: "upstream_unavailable"}})});
    }
    expect(attempts[1]).toEqual(attempts[0]);
    return route.fulfill({status: 200, contentType: "application/json", body: JSON.stringify(channel)});
  });
  await loadRoom(page);
  // Channel creation lives in New channel, beside the channel list.
  await page.getByRole("button", {name: "New channel"}).click();
  const admin = page.getByRole("dialog", {name: "New channel"});
  await admin.getByRole("textbox", {name: "Name", exact: true}).first().fill("original-name");
  await admin.getByRole("textbox", {name: "Description", exact: true}).first().fill("Original description");
  await admin.getByRole("button", {name: "Create", exact: true}).click();
  await expect(admin.getByRole("button", {name: "Retry exact channel creation"})).toBeVisible();
  expect(attempts).toHaveLength(1);
  await page.keyboard.press("Escape");
  await page.locator(".channel-button").filter({hasText: "# original-name"}).click();
  await page.getByRole("button", {name: "New channel"}).click();
  await expect(admin.getByRole("status")).toContainText("Original channel: original-name.");
  await admin.getByRole("textbox", {name: "Name", exact: true}).first().fill("newer-draft");
  await admin.getByRole("textbox", {name: "Description", exact: true}).first().fill("Newer description");
  await expect(admin.getByRole("button", {name: "Create", exact: true})).toBeDisabled();
  await admin.getByRole("button", {name: "Retry exact channel creation"}).click();
  await expect(admin.getByRole("button", {name: "Retry exact channel creation"})).toHaveCount(0);
  await expect(admin.getByRole("textbox", {name: "Name", exact: true}).first()).toHaveValue("newer-draft");
  await expect(admin.getByRole("textbox", {name: "Description", exact: true}).first()).toHaveValue("Newer description");
  await expect(admin.getByRole("button", {name: "Create", exact: true})).toBeEnabled();
  const stored = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  expect(stored.channels.filter((channel: {name: string}) => channel.name === "original-name")).toHaveLength(1);
  expect(stored.channels.some((channel: {name: string}) => channel.name === "newer-draft")).toBe(false);
  expect(admissions).toBe(1);
  expect(attempts).toHaveLength(2);
  expect(attempts[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect(JSON.parse(attempts[0].body!)).toEqual({name: "original-name", description: "Original description"});
});

test("empty instruction submits one ordinary update and refreshes its announcement without a message wake", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop administration flow");
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const updates: unknown[] = [];
  let messagePosts = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), async (route) => {
    if (route.request().method() === "POST") messagePosts++;
    return route.continue();
  });
  await page.route(url => url.pathname.endsWith("/api/v1/channels/chn_global/instructions"), async (route) => {
    // ca46296 M-092: the editor's GET must reach the ordinary fixture.
    if (route.request().method() !== "PUT") return route.continue();
    expect(route.request().method()).toBe("PUT");
    const body = route.request().postDataJSON();
    updates.push(body);
    const instruction = {...original.instructions[0], text: body.text, revision: body.expected_revision + 1, updated_at: "2026-09-21T12:00:01Z"};
    // The existing instruction-update announcement invalidates the snapshot;
    // it does not submit an ordinary message or start a native task.
    await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, through_sequence: 1, instructions: [instruction]}});
    return route.fulfill({status: 200, contentType: "application/json", body: JSON.stringify(instruction)});
  });
  await loadRoom(page);
  // A channel's settings live in its Channel details.
  await page.getByRole("button", {name: "Edit channel", exact: true}).click();
  const card = page.getByRole("dialog", {name: "# global"});
  await card.getByRole("textbox", {name: "Instruction", exact: true}).fill("");
  await expect(card.getByRole("button", {name: "Save", exact: true})).toBeEnabled();
  await card.getByRole("button", {name: "Save", exact: true}).click();
  await expect.poll(() => updates.length).toBe(1);
  await expect.poll(async () => (await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json()).instructions[0]).toMatchObject({text: "", revision: 2});
  await expect(card.getByRole("textbox", {name: "Instruction", exact: true})).toHaveValue("");
  await page.keyboard.press("Escape");
  await expect(page.locator(".instruction")).toHaveCount(0);
  expect(updates).toEqual([{expected_revision: 1, text: ""}]);
  expect(messagePosts).toBe(0);
  expect(await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json()).toBeNull();
});

test("unrelated snapshot keeps dirty cohort and a rejected create keeps its fields", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const build = {id: "chn_build", name: "build", global: false, status: "active", revision: 1, created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z"};
  const worker = {id: "mem_worker", kind: "agent", display_name: "Worker", membership:"active",presence:"offline",runtime: null, activity:null,worker:null,mail_paused:false,last_online_at:null,control_mode:"byoc",revision:1, created_at:"2026-09-21T12:00:00Z",updated_at:"2026-09-21T12:00:00Z"};
  const prepared = {...original, through_sequence: 1, channels: [...original.channels, build], members: [...original.members, worker]};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: prepared});
  await loadRoom(page);
  await page.locator(".channel-button").filter({hasText: "# build"}).click();
  await page.getByRole("button", {name: "Edit channel", exact: true}).click();
  const card = page.getByRole("dialog", {name: "# build"});
  await card.getByRole("checkbox", {name: "Worker"}).check();
  const refreshed = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith("/api/v1/snapshot") && response.status() === 200);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...prepared, through_sequence: 2}});
  await refreshed;
  await expect(card.getByRole("checkbox", {name: "Worker"})).toBeChecked();
  const changed = page.waitForResponse((response) => new URL(response.url()).pathname.endsWith("/api/v1/snapshot") && response.status() === 200);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...prepared, through_sequence: 3,
    channels: [...original.channels, {...build, revision: 2}]}});
  await changed;
  await expect(card.getByRole("checkbox", {name: "Worker"})).toBeChecked();
  await expect(card.getByRole("button", {name: "Save", exact: true})).toBeDisabled();
  await expect(card.getByRole("button", {name: "Use theirs", exact: true})).toBeVisible();
  await expect(card.getByRole("button", {name: "Keep my selection", exact: true})).toHaveCount(0);
  await card.getByRole("button", {name: "Keep mine", exact: true}).click();
  await expect(card.getByRole("button", {name: "Save", exact: true})).toBeEnabled();
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/reject-next-channel-create`);
  await page.keyboard.press("Escape");
  await page.getByRole("button", {name: "New channel"}).click();
  const admin = page.getByRole("dialog", {name: "New channel"});
  await admin.getByRole("textbox", {name: "Name"}).first().fill("draft-name");
  await admin.getByRole("textbox", {name: "Description"}).first().fill("draft-description");
  await admin.getByRole("button", {name: "Create"}).click();
  await expect(admin.getByRole("alert")).toHaveCount(1);
  await expect(admin.getByRole("alert")).toHaveText("Couldn't save the channel. Try again.");
  await expect(admin.getByRole("textbox", {name: "Name"}).first()).toHaveValue("draft-name");
  await expect(admin.getByRole("textbox", {name: "Description"}).first()).toHaveValue("draft-description");
  await admin.getByRole("button", {name: "Create"}).click();
  await expect(admin).toHaveCount(0);
  const created = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-channel-create`)).json();
  expect(created.body).toEqual({name: "draft-name", description: "draft-description"});
  expect(created.idempotency_key).toMatch(/^[0-9a-f-]{36}$/);
});

test("desktop supports secure bootstrap, keyboard composition, and modal focus", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  await loadRoom(page);
  expect(new URL(page.url()).pathname).toBe("/test-launch/");
  await expectAccessible(page);

  // The recipient picker works from the keyboard: focus it and choose.
  await clearDefaultRecipients(page);
  const recipient = page.getByRole("button", {name: "Add recipient", exact: true});
  await recipient.focus(); await chooseRecipient(page, {label: "Remote Boss"}, true);
  await expect(page.locator(".recipient-chips")).toContainText("Remote Boss");
  const message = page.getByRole("textbox", {name: "Message"});
  await message.focus(); await page.keyboard.type("Browser keyboard proof");
  const send = page.getByRole("button", {name: "Send message"});
  const sendElement = await send.elementHandle(); // the page behind a modal leaves the accessibility tree; keep the element itself
  await send.focus(); await page.keyboard.press("Enter");
	await expect(page.getByRole("article", {name: "Message from Local Boss"}).getByText("Browser keyboard proof")).toBeVisible();
  const recorded = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json();
  expect(recorded).toEqual({channel_id: "chn_global", recipient_member_ids: ["human_peer"], priority:"normal", content:{format:"text/markdown",text:"Browser keyboard proof"},reply_to_message_id:null,selector_provenance:null,mentions:[]});

  const admin = page.getByRole("button", {name: page.viewportSize()!.width <= 640 ? "More" : "Settings",exact:true});
  await admin.focus(); await page.keyboard.press("Enter");
  if(page.viewportSize()!.width <= 640){await page.keyboard.press("End");await page.keyboard.press("Enter");}
  const adminDialog = page.getByRole("dialog", {name: "Settings"});
  await expect(adminDialog).toBeVisible();
  await expect(adminDialog.getByRole("button", {name: "Close"})).toBeFocused();
	expect(await page.locator("main").evaluate((element) => (element as HTMLElement).inert)).toBe(true);
	await sendElement!.evaluate((element) => (element as HTMLElement).focus());
	await expect(adminDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Shift+Tab");
  await expect(adminDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(admin).toBeFocused();

  const details = page.getByRole("button", {name: "Edit channel", exact: true});
  await details.focus(); await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog", {name: "# global"}).getByRole("button", {name: "Close"})).toBeFocused();
  await page.keyboard.press("Escape"); await expect(details).toBeFocused();
});

test("P6 R-29/R-30/R-35: managed Pause is mail-only, and Stop current task is a separate command",async({page,request})=>{
  const mock=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT??4179}`;
  await request.post(`${mock}/test/seed-demo`);
  const snapshot=await(await request.get(`${mock}/test/snapshot`)).json();
  const worker=snapshot.members.find((member:{id:string})=>member.id==="mem_worker1");
  worker.display_name="Worker";
  worker.worker={...worker.worker,adapter:"codex-app-server",state:"running",sub_state:"busy",resumes_at:null,limits:[]};
  for(const members of [snapshot.members,snapshot.live.members])Object.assign(members.find((member:{id:string})=>member.id===worker.id),worker);
  await request.post(`${mock}/test/snapshot`,{data:snapshot});
  let refuse=true;const posts:Array<{kind:string;args:unknown;idempotency_key:string}>=[];
  await page.route(url=>url.pathname.endsWith(`/api/v1/workers/${worker.id}/commands`),route=>{
    if(route.request().method()!=="POST")return route.continue();
    const input=route.request().postDataJSON();
    if(input.kind==="pause" && refuse)return route.fulfill({status:409,json:{error:{code:"refused",message:"The room refused to pause this worker."}}});
    posts.push(input);return route.continue();
  });
  await loadRoom(page);
  await openRoomSettings(page);
  const panel=page.getByRole("dialog",{name:"Settings"});
  await panel.getByRole("tab",{name:"Diagnostics",exact:true}).click();
  await expect(panel.locator(".binding")).toHaveCount(0);
  await expect(panel.getByRole("button",{name:"Pause worker"})).toHaveCount(0);
  await expect(panel.getByRole("button",{name:"Inspect binding"})).toHaveCount(0);
  await expect(panel.getByText("Secondary controls")).toHaveCount(0);
  await panel.getByRole("button",{name:"Close",exact:true}).click();
  if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();
  const person=page.locator("#roster-panel .person").filter({hasText:"Worker"});
  const opener=person.getByRole("button",{name:"Actions for Worker",exact:true});
  await person.hover();
  await opener.click();await page.getByRole("menuitem",{name:"Pause room delivery",exact:true}).click();
  const dialog=page.getByRole("dialog",{name:"Pause room delivery for Worker?",exact:true});
  await expect(dialog.getByRole("button",{name:"Cancel",exact:true})).toBeFocused();
  await dialog.getByRole("button",{name:"Pause room delivery",exact:true}).click();
  await expect(dialog.getByRole("alert")).toHaveCount(1);
  await expect(dialog.getByRole("alert")).toContainText("Someone changed this first. Refresh and try again.");
  await expect(dialog.getByRole("button",{name:"Pause room delivery",exact:true})).toBeEnabled();
  expect(posts).toHaveLength(0);
  refuse=false;await dialog.getByRole("button",{name:"Pause room delivery",exact:true}).click();
  await expect(dialog).toHaveCount(0);await expect(opener).toBeFocused();
  expect(posts).toEqual([{kind:"pause",args:{},idempotency_key:expect.any(String)}]);
  const after=await(await request.get(`${mock}/test/snapshot`)).json();
  expect(after.members.find((member:{id:string})=>member.id===worker.id).worker).toEqual(worker.worker);
  await expect(person.locator(".person-badge")).toHaveText("Busy · messages paused");
  await person.hover();
  await opener.click();await page.getByRole("menuitem",{name:"Stop current task",exact:true}).click();
  const stop=page.getByRole("dialog",{name:"Stop current task for Worker?",exact:true});
  await expect(stop).toContainText("Codex stops what it's doing now. The conversation is kept.");
  await expect(stop.getByRole("button",{name:"Cancel",exact:true})).toBeFocused();
  await stop.getByRole("button",{name:"Stop current task",exact:true}).click();
  expect(posts[1]).toEqual({kind:"stop_task",args:{},idempotency_key:expect.any(String)});
  const ledger=await(await request.get(`${mock}/test/worker-posts`)).json();
  await request.post(`${mock}/test/finish-command`,{data:{command_id:ledger.posts[1].command_id,state:"done"}});
  await expect(stop).toHaveCount(0);await expect(opener).toBeFocused();
});

test("phone exposes one keyboard-safe drawer without overflow", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "phone-only flow");
  await page.emulateMedia({reducedMotion: "reduce"});
  await loadRoom(page);
  await expectAccessible(page);
  const channels = page.getByRole("button", {name: "Channels"});
	const people = page.getByRole("button", {name: "Members"});
  await channels.focus(); await page.keyboard.press("Enter");
  const channelDialog = page.getByRole("dialog", {name: "Room navigation"});
  await expect(channelDialog.getByRole("button", {name: "Close"})).toBeFocused();
  expect(await page.locator("main").evaluate((element) => (element as HTMLElement).inert)).toBe(true);
  await people.evaluate((element) => element.focus());
  await expect(channelDialog.locator(":focus")).toHaveCount(1);
  await expect(page.getByRole("dialog")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(channels).toBeFocused();

  await people.focus(); await page.keyboard.press("Enter");
  const peopleDialog = page.getByRole("dialog", {name: "Members"});
  await expect(peopleDialog.getByRole("button", {name: "Close"})).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(peopleDialog.locator(":focus")).toHaveCount(1);
  // The first stop is a member's avatar. On a phone its card is a sheet, which focus does not open (Enter does); the
  // sheet's Escape dismisses it and the drawer stays.
  await expect(peopleDialog.locator(":focus")).toHaveClass(/member-avatar-button/);
  await expect(page.locator(".member-card, .member-sheet")).toHaveCount(0);
  await page.keyboard.press("Enter");
  await expect(page.locator(".member-sheet")).toHaveCount(1);
  await page.keyboard.press("Escape");
  await expect(page.locator(".member-card, .member-sheet")).toHaveCount(0);
  await expect(peopleDialog).toBeVisible();
  await page.keyboard.press("Escape"); await expect(people).toBeFocused();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
});

test("canonical busy-plus-Pause and unavailable/offline recipients remain addressable",async({page,request})=>{
  const original=await(await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const now="2026-09-21T12:00:00Z";
  const agents=[
    {id:"agent_busy",kind:"agent",display_name:"Busy worker",membership:"active",presence:"online",runtime:{harness:null,plan:null,credits:null,session_cost:null,cwd:null,model:{id:"gpt-x",effort:"high",observed_at:now,source:"codex.rollout.turn_context",historical:false},context:{used_tokens:103360,window_tokens:258400,observed_at:now,source:"codex.rollout.token_count",historical:false},limits:[{bucket_id:"codex",bucket_label:null,slot:"primary",kind:"weekly",window_minutes:10080,used_percent:87,resets_at:now,observed_at:now,source:"codex.rollout.token_count",historical:false}],branch:{name:"main",observed_at:now,source:"codex.rollout.session_meta",historical:false},subagents:{running:2,observed_at:now,source:"claude.hook.subagent",historical:false},compaction:{in_progress:true,last_finished_at:null,observed_at:now,source:"claude.hook.compact",historical:false},title:{text:"Release review",kind:"custom",observed_at:now,source:"claude.hook.session_start",historical:false}}, activity:{status:"busy",reason:null,observed_at:now,historical:false},mail_paused:true,last_online_at:now,worker:null,control_mode:"byoc",revision:1,created_at:now,updated_at:now},
    {id:"agent_offline",kind:"agent",display_name:"Offline worker",membership:"active",presence:"offline",runtime: null, activity:{status:"idle",reason:null,observed_at:now,historical:true},mail_paused:false,last_online_at:now,worker:null,control_mode:"byoc",revision:1,created_at:now,updated_at:now},
    {id:"agent_unavailable",kind:"agent",display_name:"Quota worker",membership:"active",presence:"online",runtime: null, activity:{status:"unavailable",reason:{code:"quota",summary:"Quota exhausted",retry_at:now},observed_at:now,historical:false},mail_paused:false,worker:null,last_online_at:now,control_mode:"byoc",revision:1,created_at:now,updated_at:now}
  ];
  const members=[...original.members,...agents];
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`,{data:{...original,members,live:{...original.live,members}}});
  await loadRoom(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button",{name:"Members",exact:true}).click();
  const roster=page.locator("#roster-panel");
  const busy=roster.locator(".person").filter({hasText:"Busy worker"});
  // The row is a glance: the avatar with its dot, the name and the activity line;
  // the model, context, limit, subagents and compaction are in the card.
  // ca46296 M-093 / P7 R-19: mail pause also qualifies the row badge.
  await expect(busy.locator(".person-badge")).toHaveText("Busy · messages paused");
  await expect(busy).not.toContainText("gpt-x");
  await expect(busy.locator(".session-title")).toHaveCount(0);
  const fact=(card:Locator,label:string)=>card.locator(".fact").filter({has:page.locator("dt",{hasText:new RegExp(`^${label}$`)})});
  let card=await openMemberCard(page,busy);
  await expect(fact(card,"Delivery")).toContainText("Paused");
  await expect(card.locator(".member-card-chips")).toContainText("Busy");
  await expect(fact(card,"Activity")).toContainText("Observed");
  await expect(fact(card,"Model")).toContainText("gpt-x · high");
  await expect(fact(card,"Context")).toContainText("40%");
  await expect(fact(card,"Usage").getByRole("meter",{name:"Weekly limit"})).toHaveAttribute("aria-valuetext",/^87% used/); // WU-3
  await expect(fact(card,"Subagents")).toContainText("2 running");
  await expect(fact(card,"Compaction")).toContainText("In progress");
  await expect(fact(card,"Conversation")).toContainText("Release review");
  await expect(card.locator("dt",{hasText:/^Branch$/})).toHaveCount(1);
  await closeMemberCard(page);
  card=await openMemberCard(page,roster.locator(".person").filter({hasText:"Quota worker"}));
  await expect(card.getByText(/Quota exhausted/)).toBeVisible();
  await closeMemberCard(page);
  // An offline member shows a hollow dot and no activity line; the card has its retained last state and when it was last observed online.
  const offline=roster.locator(".person").filter({hasText:"Offline worker"});
  // 68ab605 / P7 P-5: presence is a dot in the roster badge and text in the body.
  await expect(offline.locator(".person-badge")).toHaveCount(0);
  await expect(offline.getByRole("img", {name: "Offline", exact: true})).toHaveAttribute("data-presence", "offline");
  await expect(offline.locator(".person-body > small")).toHaveText(/^Last seen /);
  await expect(offline.locator('.presence-dot[data-online="false"]')).toBeVisible();
  card=await openMemberCard(page,offline);
  await expect(fact(card,"Activity")).toHaveAttribute("data-historical","true");
  await expect(card.locator(".member-card-chips")).toContainText("Offline");
  await expect(card.locator(".member-card-note")).toHaveText("Values below are from the last session.");
  await expect(card.locator(".member-presence")).toHaveText(/^Offline · last seen .+$/);
  await expect(card.locator(".member-card-note time")).toHaveCount(0);
  await closeMemberCard(page);
  if(page.viewportSize()!.width < 600) await page.keyboard.press("Escape");
  await clearDefaultRecipients(page);
  for(const name of ["Busy worker","Offline worker","Quota worker"]) await chooseRecipient(page, {label:name});
  await expect(page.getByLabel("Delivery method",{exact:true})).toHaveCount(0);
  await expect(page.getByLabel("Importance",{exact:true})).toHaveCount(0);
  await expect(page.getByRole("checkbox",{name:"Address as inbox history only"})).toHaveCount(0);
  await page.getByRole("combobox",{name:"Priority",exact:true}).selectOption("urgent");
  await page.getByRole("textbox",{name:"Message"}).fill("Retain all queued recipients");
  await expect(page.getByRole("button",{name:"Send message"})).toBeEnabled();
  await page.getByRole("button",{name:"Send message"}).click();
  const article=page.getByRole("article",{name:"Message from Local Boss"});
  await expect(article.getByText("Retain all queued recipients")).toBeVisible();
  // W5-2: recipients with no Seen mark retain the Sent footer.
  await expect(article.getByRole("button", {name: "Sent; show who", exact: true})).toBeVisible();
  for(const removed of ["Queued in Teamup","Recipient actions","Redeliver","Outcome unknown"]) await expect(page.getByText(removed)).toHaveCount(0);
  const body=await(await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json();
  expect(body.priority).toBe("urgent");
  expect(Object.keys(body).sort()).toEqual(["channel_id","content","mentions","priority","recipient_member_ids","reply_to_message_id","selector_provenance"]);
});

// P5 R-22/R-23/R-28/R-34: Seen replaces acknowledgment; notices/dismissal
// are deleted as obsolete. Keep the avatars, unread and presentation oracles.
test("read avatars, unread badge and presentation Seen without retired notices",async({page,request},testInfo)=>{
  test.skip(testInfo.project.name!=="desktop","desktop mailbox flow");
  const now="2026-09-21T12:00:00Z";
  const message=(id:string,sequence:number,read_state:unknown)=>({id,accepted_sequence:sequence,sender_member_id:"human_peer",channel_id:"chn_global",
    recipient_member_ids:["human_self","human_peer"],content:{format:"text/plain",text:`Body ${id}`},priority:"normal",created_at:now,read_state});
  const unread=message("msg_unread",2,[{member_id:"human_self",seen_at:null,reply_state:null,replied_at:null},
    {member_id:"human_peer",seen_at:now,reply_state:null,replied_at:null}]);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/mailbox`,{data:{
    history:[message("msg_untracked",1,null),unread],
    inbox:{messages:[unread],has_more:false,next_after_sequence:2,unseen_total:1,unseen_urgent:0}}});
  await loadRoom(page);
  await readMessageEnd(page, page.locator('#message-scroller li[data-message-id="msg_unread"]'));
  const receipts = page.locator('[data-message-id="msg_unread"]').getByRole("button", {name: /^Seen by/});
  await expect(receipts).toHaveCount(1);
  await receipts.click();
  await expect(page.locator(".receipt-list:visible li").filter({hasText: "Remote Boss"})).toContainText("Seen");
  await page.keyboard.press("Escape");
  // No room-wide unread total in the top bar; channels carry their own counts.
  await expect(page.locator(".unread-total")).toHaveCount(0);
  await expect.poll(async () => {
    const calls: {path: string}[] = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/mailbox-calls`)).json();
    return calls.filter(call => call.path.endsWith("/inbox:seen"));
  }).toEqual([{path: "/api/v1/members/human_self/inbox:seen", ids: ["msg_unread"]}]);
  await expect(receipts).toHaveAttribute("aria-label", "Seen by Remote Boss; show who");
  await receipts.click();
  await expect(page.locator(".receipt-list:visible li").filter({hasText: "Local Boss"})).toHaveCount(0);
  await expect(page.locator(".receipt-list:visible li").filter({hasText: "Remote Boss"})).toContainText("Seen");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("region",{name:"Notices"})).toHaveCount(0);
  await expect(page.getByRole("button",{name:"Clear pending queue"})).toHaveCount(0);
  await expect(page.locator(".receipt-list:visible")).toHaveCount(0); // the popover has finished closing before the scan
  await expectAccessible(page);
});

test("P6 R-30/R-35: BYOC Pause/Resume uses worker commands and leaves native Stop separate",async({page,request},testInfo)=>{
  test.skip(testInfo.project.name!=="desktop","desktop control flow");
  const mock=`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT??4179}`;
  const original=await(await request.get(`${mock}/test/snapshot`)).json();
  const now="2026-09-21T12:00:00Z";
  const agent={id:"agent_byoc",kind:"agent",display_name:"BYOC worker",membership:"active",presence:"online",runtime:null,worker:null,activity:{status:"busy",reason:null,observed_at:now,historical:false},mail_paused:false,last_online_at:now,control_mode:"byoc",revision:1,created_at:now,updated_at:now};
  const members=[...original.members,agent];await request.post(`${mock}/test/snapshot`,{data:{...original,members,live:{...original.live,members}}});
  await loadRoom(page);
  const person=page.locator(".person").filter({hasText:"BYOC worker"});
  await person.hover();
  await person.getByRole("button",{name:"Actions for BYOC worker"}).click();
  await page.getByRole("menuitem",{name:"Pause room delivery"}).click();
  const confirm=page.getByRole("dialog",{name:"Pause room delivery for BYOC worker?"});
  await expect(confirm).toContainText("It is not woken for new messages, which stay unread until you resume.");
  await confirm.getByRole("button",{name:"Pause room delivery",exact:true}).click();
  await expect(confirm).toHaveCount(0);
  let card=await openMemberCard(page,person);
  await expect(card.locator(".fact").filter({has:page.locator("dt",{hasText:/^Delivery$/})})).toContainText("Paused");
  await closeMemberCard(page);
  await person.hover();
  await person.getByRole("button",{name:"Actions for BYOC worker"}).click();
  await page.getByRole("menuitem",{name:"Resume room delivery"}).click();
  const resume=page.getByRole("dialog",{name:"Resume room delivery for BYOC worker?"});
  await resume.getByRole("button",{name:"Resume room delivery",exact:true}).click();await expect(resume).toHaveCount(0);
  card=await openMemberCard(page,person);
  await expect(card.locator(".fact").filter({has:page.locator("dt",{hasText:/^Delivery$/})})).toHaveCount(0); // WU-5: no fact while delivery is active
  await closeMemberCard(page);
  const {posts}=await(await request.get(`${mock}/test/worker-posts`)).json();
  expect(posts).toHaveLength(2);
  expect(posts[0]).toMatchObject({member_id:agent.id,kind:"pause",args:{},idempotency_key:expect.any(String)});
  expect(posts[1]).toMatchObject({member_id:agent.id,kind:"resume",args:{},idempotency_key:expect.any(String)});
  expect(posts[1].idempotency_key).not.toBe(posts[0].idempotency_key);
  await expect(person.getByRole("button",{name:/Stop task/})).toHaveCount(0);
});

test("late send receipt stays in its original channel and preserves a newer draft",async({page,request},testInfo)=>{
  test.skip(testInfo.project.name!=="desktop","desktop navigation flow");
  const original=await(await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const now="2026-09-21T12:00:00Z";
  const build={id:"chn_build",name:"build",global:false,status:"active",revision:1,created_at:now,updated_at:now};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`,{data:{...original,channels:[...original.channels,build]}});
  let entered=false;
  let release!:()=>void;
  const barrier=new Promise<void>(resolve=>{release=resolve;});
  await page.route(url => url.pathname.endsWith("/api/v1/messages"),async route=>{
    if(route.request().method()!=="POST")return route.continue();
    const input=route.request().postDataJSON();
    if(input.channel_id==="chn_global"){entered=true;await barrier;}
    return route.fulfill({status:201,contentType:"application/json",body:JSON.stringify({
      message:{id:input.channel_id==="chn_global"?"msg_original":"msg_newview",accepted_sequence:2,sender_member_id:"human_self",...input,created_at:now},
      idempotency_replayed:false
    })});
  });
  await loadRoom(page);
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Remote Boss"});
  await page.getByRole("textbox",{name:"Message"}).fill("Original delayed send");
  await page.getByRole("button",{name:"Send message"}).click();
  await expect.poll(()=>entered).toBe(true);
  await page.locator(".channel-button").filter({hasText:"# build"}).click();
  await page.getByRole("textbox",{name:"Message"}).fill("New view message");
  await page.getByRole("button",{name:"Send message"}).click();
  await expect(page.getByRole("article",{name:"Message from Local Boss"}).getByText("New view message")).toBeVisible();
  await page.getByRole("textbox",{name:"Message"}).fill("Newer unsent draft");
  const originalResponse=page.waitForResponse(response=>response.request().method()==="POST" && response.request().postDataJSON().channel_id==="chn_global");
  release();await originalResponse;
  await expect(page.getByRole("textbox",{name:"Message"})).toHaveValue("Newer unsent draft");
  await expect(page.getByRole("article",{name:"Message from Local Boss"}).getByText("Original delayed send")).toHaveCount(0);
});

test("a stopped room shows the disconnected banner and reconnects when it returns", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  await loadRoom(page);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/core-down`);
  const banner = page.getByRole("alert").filter({hasText: "Lost the live connection. Reconnecting…"});
  await expect(banner).toHaveText("Lost the live connection. Reconnecting…", {timeout: 1000});
  await expect(banner.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
  await expect(page.getByText("The room stopped.")).toHaveCount(0);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/core-up`);
  await expect(page.locator('.connection[data-state="connected"]')).toHaveCount(1, {timeout: 11_000});
  await expect(banner).toHaveCount(0, {timeout: 11_000});
});

test("an observed stop shows the single loss notice", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  await loadRoom(page);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/core-stopping`);
  await expect(page.getByRole("alert").filter({hasText: "Lost the live connection. Reconnecting…"})).toBeVisible({timeout: 1000});
  await expect(page.getByText("The room stopped.")).toHaveCount(0);
});
