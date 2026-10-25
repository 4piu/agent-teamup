import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Locator, type Page} from "@playwright/test";
import {closeMemberCard, openMemberCard} from "./member-card-helpers";
import {chooseRecipient,clearDefaultRecipients} from "./composer-helpers";

async function loadRoom(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await expect.poll(() => page.url()).not.toContain("#test-secret");
}

async function expectAccessible(page: Page) {
  const results = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(results.violations).toEqual([]);
}

test.beforeEach(async ({request}) => { await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/reset`); });

test("room dismissal retains the native conversation and offers no deletion", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const worker = {id: "mem_dismiss", kind: "agent", display_name: "Dismiss worker", membership: "active", authority_epoch: 1,
    presence: "online", runtime: null, activity: {status: "idle", reason: null, observed_at: "2026-10-11T12:00:00Z", historical: false}, delivery_paused: false, last_online_at: null, control_mode: "managed", revision: 1,
    created_at: "2026-10-11T12:00:00Z", updated_at: "2026-10-11T12:00:00Z"};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, members: [...original.members, worker]}});
  await loadRoom(page);
  // Removal lives in the person's menu and is confirmed in a dialog.
  const person = page.locator("#roster-panel .person").filter({hasText: "Dismiss worker"});
  const opener = person.getByRole("button", {name: "Actions for Dismiss worker"});
  await opener.click();
  await page.getByRole("menuitem", {name: "Remove from room"}).click();
  const confirmation = page.getByRole("dialog", {name: "Remove Dismiss worker from the room?", exact: true});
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
  await expect(page.getByRole("button", {name: "Retry exact request"})).toBeVisible();
  await expect(page.getByRole("textbox", {name: "Message"})).toHaveValue("Only one admission");
  await expect(page.getByRole("button", {name: "Send message"})).toBeDisabled();
  await page.getByRole("button", {name: "Retry exact request"}).click();
  await expect(page.getByRole("article", {name: "Message from Local Boss"}).getByText("Only one admission")).toBeVisible();
  const observed = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/message-attempts`)).json();
  expect(observed.admissions).toBe(1);
  expect(observed.attempts).toHaveLength(2);
  expect(observed.attempts[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect(observed.attempts[1]).toEqual(observed.attempts[0]);
});

test("an archived channel cannot silently retarget an unsent draft", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const build = {id: "chn_build", name: "build", global: false, status: "active", revision: 1, created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z"};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, through_sequence: 1, channels: [...original.channels, build]}});
  await loadRoom(page);
  await page.locator(".channel-button").filter({hasText: "# build"}).click();
  await clearDefaultRecipients(page);
  await chooseRecipient(page, {label: "Remote Boss"});
  await page.getByRole("textbox", {name: "Message"}).fill("Keep this exact draft");
  const refreshed = page.waitForResponse((response) => response.url().endsWith("/api/v1/snapshot") && response.status() === 200);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, through_sequence: 2,
    channels: [...original.channels, {...build, status: "archived", archived_at: "2026-09-21T12:00:01Z", revision: 2}]}});
  await refreshed;
  await expect(page.getByText(/This draft was started in # build/)).toBeVisible();
  await expect(page.getByRole("textbox", {name: "Message"})).toHaveValue("Keep this exact draft");
  await expect(page.locator(".recipient-chips")).toContainText("Remote Boss");
  await expect(page.getByRole("button", {name: "Send message"})).toBeDisabled();
  expect(await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json()).toBeNull();
  await page.getByRole("button", {name: "Retarget draft to # global"}).click();
  await page.getByRole("button", {name: "Send message"}).click();
  await expect.poll(async () => await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json()).toMatchObject({channel_id: "chn_global", recipient_member_ids: ["human_peer"], content: {text: "Keep this exact draft"}});
});

test("lost channel creation retries its exact request after refresh and navigation without clearing a newer draft", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop administration flow");
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const attempts: Array<{key: string; body: string | null}> = [];
  let admissions = 0;
  await page.route("**/api/v1/channels", async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    attempts.push({key: route.request().headers()["idempotency-key"], body: route.request().postData()});
    const body = route.request().postDataJSON();
    const channel = {id: "chn_original", ...body, global: false, status: "active", revision: 1,
      created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z"};
    if (attempts.length === 1) {
      admissions++;
      await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, through_sequence: 1, channels: [...original.channels, channel]}});
      return route.fulfill({status: 502, headers: {"Content-Type": "application/json", "X-Teamup-Proxy-Admission": "unknown"}, body: JSON.stringify({error: {code: "upstream_unavailable"}})});
    }
    expect(attempts[1]).toEqual(attempts[0]);
    return route.fulfill({status: 200, contentType: "application/json", body: JSON.stringify({channel, idempotency_replayed: true})});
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
  await page.route("**/api/v1/messages", async (route) => {
    if (route.request().method() === "POST") messagePosts++;
    return route.continue();
  });
  await page.route("**/api/v1/channels/chn_global/instructions", async (route) => {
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
  const worker = {id: "mem_worker", kind: "agent", display_name: "Worker", membership:"active",presence:"offline",runtime: null, activity:null,delivery_paused:false,last_online_at:null,control_mode:"byoc",revision:1, created_at:"2026-09-21T12:00:00Z",updated_at:"2026-09-21T12:00:00Z"};
  const prepared = {...original, through_sequence: 1, channels: [...original.channels, build], members: [...original.members, worker]};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: prepared});
  await loadRoom(page);
  await page.locator(".channel-button").filter({hasText: "# build"}).click();
  await page.getByRole("button", {name: "Edit channel", exact: true}).click();
  const card = page.getByRole("dialog", {name: "# build"});
  await card.getByRole("checkbox", {name: "Worker"}).check();
  const refreshed = page.waitForResponse((response) => response.url().endsWith("/api/v1/snapshot") && response.status() === 200);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...prepared, through_sequence: 2}});
  await refreshed;
  await expect(card.getByRole("checkbox", {name: "Worker"})).toBeChecked();
  const changed = page.waitForResponse((response) => response.url().endsWith("/api/v1/snapshot") && response.status() === 200);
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
  await send.focus(); await page.keyboard.press("Enter");
	await expect(page.getByRole("article", {name: "Message from Local Boss"}).getByText("Browser keyboard proof")).toBeVisible();
  const recorded = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json();
  expect(recorded).toEqual({channel_id: "chn_global", recipient_member_ids: ["human_peer"], priority:"normal", content:{format:"text/markdown",text:"Browser keyboard proof"},reply_to_message_id:null,selector_provenance:null,mentions:[]});

  const admin = page.getByRole("button", {name: "Settings"});
  await admin.focus(); await page.keyboard.press("Enter");
  const adminDialog = page.getByRole("dialog", {name: "Settings"});
  await expect(adminDialog).toBeVisible();
  await expect(adminDialog.getByRole("button", {name: "Close"})).toBeFocused();
	expect(await page.locator("main").evaluate((element) => (element as HTMLElement).inert)).toBe(true);
	await send.evaluate((element) => element.focus());
	await expect(adminDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Shift+Tab");
  await expect(adminDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(admin).toBeFocused();

  const details = page.getByRole("button", {name: "Edit channel", exact: true});
  await details.focus(); await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog", {name: "# global"}).getByRole("button", {name: "Close"})).toBeFocused();
  await page.keyboard.press("Escape"); await expect(details).toBeFocused();
});

test("managed Pause and separate Stop task require current adapter inspection", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "one run is enough; a narrow viewport keeps Members closed");
  // This exercises the cold inspection gates; keep automatic Members
  // preparation off, rather than racing it against the manual inspection.
  await page.setViewportSize({width: 390, height: 844});
  const original = await (await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const worker = {id: "mem_worker", kind: "agent", display_name: "Worker", membership:"active",presence:"online",runtime: null, activity:{status:"unknown",reason:null,observed_at:null,historical:false},delivery_paused:false,last_online_at:null,control_mode:"managed",revision:1,
    created_at:"2026-09-21T12:00:00Z",updated_at:"2026-09-21T12:00:00Z"};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`, {data: {...original, members: [...original.members, worker]}});
  const now = "2026-09-21T12:00:00Z";
  const binding = {binding_id: "bnd_00000000000000000000000000", origin_command_id: "cmd_00000000000000000000000000", revision: 1,
    binding_state: "managed", pause_state: "none", profile_id: "default", member_id: worker.id, conversation_state: "available",
    controller_state: "ready", turn_state: "working", attachment_state: "online", availability_code: "ready",
    availability_observed_at: now, created_at: now, updated_at: now};
  const operations = ["worker.list", "worker.inspect", "controller.pause", "controller.stop-task"].map((id) => ({id, version: 1, description: id,
    destructive: id === "controller.pause" || id === "controller.stop-task", allowed_callers: ["operator"], input_schema: {type: "object"}, result_schema: {type: "object"}}));
  let pauseRequested = false;
  let stopRequested = false;
  let sequence = 0;
  let lastPause: Record<string, unknown> | undefined;
  let lastStop: Record<string, unknown> | undefined;
  let refusePause = true;
  await page.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname;
    const reply = async (value: unknown) => route.fulfill({status: 200, contentType: "application/json", body: JSON.stringify(value)});
    if (path.endsWith("/api/v1/plugins")) return reply({plugins: [{plugin_id: "teamup.session-manager", component_kind: "service", state: "active",
      service_id: "svc_manager", enabled: true, enablement_revision: 1, restart_needed: false, managed_adapters: []}]});
    if (path.endsWith("/api/v1/services")) return reply({services: [{service_id: "svc_manager", plugin_id: "teamup.session-manager",
      enablement_revision: 1, runtime_state: "running", availability: "ready", fresh: true, operations}]});
    if (path.endsWith("/api/v1/service-commands") && route.request().method() === "GET") return reply({commands: [], through_creation_sequence: 0, has_more: false});
    if (path.endsWith("/api/v1/services/svc_manager/commands") && route.request().method() === "POST") {
      const input = route.request().postDataJSON() as {operation_id: string; arguments: Record<string, unknown>};
      if (input.operation_id === "controller.pause" && refusePause) {
        return route.fulfill({status: 409, contentType: "application/json", body: JSON.stringify({error: {code: "refused", message: "The manager refused to pause this worker."}})});
      }
      sequence++;
      if (input.operation_id === "controller.pause") { pauseRequested = true; lastPause = input.arguments; }
      if (input.operation_id === "controller.stop-task") { stopRequested = true; lastStop = input.arguments; }
      const current = stopRequested ? {...binding, pause_state: "pausing", turn_state: "unknown", revision: 3} :
        pauseRequested ? {...binding, pause_state: "pausing", revision: 2} : binding;
      const result = input.operation_id === "worker.list" ? {bindings: [current], next_cursor: null} :
        input.operation_id === "worker.inspect" ? {...current, adapter_id: "codex-app-server"} : current;
      return reply({command: {creation_sequence: sequence, command_id: `cmd_${sequence}`, service_id: "svc_manager",
        operation_id: input.operation_id, operation_version: 1, destructive: input.operation_id === "controller.pause" || input.operation_id === "controller.stop-task",
        arguments: input.arguments, requester_role: "operator", state: "succeeded", revision: 2,
        created_at: now, updated_at: now, result}});
    }
    return route.continue();
  });
  await loadRoom(page);
  // Worker records are diagnostics; actions live in the member menu.
  await page.getByRole("button", {name: "Settings"}).click();
  const panel = page.getByRole("dialog", {name: "Settings"});
  await panel.getByRole("tab", {name: "Diagnostics", exact: true}).click();
  const workerView = panel.locator(".binding");
  await expect(workerView.locator(".binding-id")).toContainText("bnd_00000000000000000000000000");
  await expect(workerView.getByRole("button", {name: "Pause worker"})).toHaveCount(0);
  await workerView.getByRole("button", {name: "Inspect binding"}).click();
  await expect(workerView.getByRole("button", {name: "Pause worker"})).toHaveCount(0);
  await expect(workerView.getByText("Secondary controls")).toHaveCount(0);
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await page.getByRole("button", {name: "Members", exact: true}).click();
  const person = page.locator("#roster-panel .person").filter({hasText: "Worker"});
  await person.getByRole("button", {name: "Actions for Worker", exact: true}).click();
  await page.getByRole("menuitem", {name: "Pause", exact: true}).click();
  const pauseDialog = page.getByRole("dialog", {name: "Pause Worker?", exact: true});
  await expect(pauseDialog.getByRole("button", {name: "Cancel", exact: true})).toBeFocused();
  // A4: a refusal keeps the dialog open with exactly one Alert at the top of its body, and the primary action is enabled again.
  await pauseDialog.getByRole("button", {name: "Pause", exact: true}).click();
  await expect(pauseDialog.getByRole("alert")).toHaveCount(1);
  await expect(pauseDialog.getByRole("alert")).toContainText("The manager refused to pause this worker.");
  await expect(pauseDialog.getByRole("button", {name: "Pause", exact: true})).toBeEnabled();
  expect(lastPause).toBeUndefined();
  // A4: success closes the dialog and returns focus to "Actions for Worker".
  refusePause = false;
  await pauseDialog.getByRole("button", {name: "Pause", exact: true}).click();
  await expect(pauseDialog).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Actions for Worker", exact: true})).toBeFocused();
  expect(lastPause).toEqual({binding_id: binding.binding_id, expected_revision: 1});
  await person.getByRole("button", {name: "Actions for Worker", exact: true}).click();
  await page.getByRole("menuitem", {name: "Stop current task", exact: true}).click();
  const stopDialog = page.getByRole("dialog", {name: "Stop Worker's current task?", exact: true});
  await expect(stopDialog.getByRole("button", {name: "Cancel", exact: true})).toBeFocused();
  await stopDialog.getByRole("button", {name: "Stop task", exact: true}).click();
  expect(lastStop).toEqual({binding_id: binding.binding_id, expected_revision: 2});
  await expect(stopDialog).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Actions for Worker", exact: true})).toBeFocused();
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
    {id:"agent_busy",kind:"agent",display_name:"Busy worker",membership:"active",presence:"online",runtime:{harness:null,plan:null,credits:null,session_cost:null,cwd:null,model:{id:"gpt-x",effort:"high",observed_at:now,source:"codex.rollout.turn_context",historical:false},context:{used_tokens:103360,window_tokens:258400,observed_at:now,source:"codex.rollout.token_count",historical:false},limits:[{bucket_id:"codex",bucket_label:null,slot:"primary",kind:"weekly",window_minutes:10080,used_percent:87,resets_at:now,observed_at:now,source:"codex.rollout.token_count",historical:false}],branch:{name:"main",observed_at:now,source:"codex.rollout.session_meta",historical:false},subagents:{running:2,observed_at:now,source:"claude.hook.subagent",historical:false},compaction:{in_progress:true,last_finished_at:null,observed_at:now,source:"claude.hook.compact",historical:false},title:{text:"Release review",kind:"custom",observed_at:now,source:"claude.hook.session_start",historical:false}}, activity:{status:"busy",reason:null,observed_at:now,historical:false},delivery_paused:true,last_online_at:now,control_mode:"byoc",revision:1,created_at:now,updated_at:now},
    {id:"agent_offline",kind:"agent",display_name:"Offline worker",membership:"active",presence:"offline",runtime: null, activity:{status:"idle",reason:null,observed_at:now,historical:true},delivery_paused:false,last_online_at:now,control_mode:"byoc",revision:1,created_at:now,updated_at:now},
    {id:"agent_unavailable",kind:"agent",display_name:"Quota worker",membership:"active",presence:"online",runtime: null, activity:{status:"unavailable",reason:{code:"quota",summary:"Quota exhausted",retry_at:now},observed_at:now,historical:false},delivery_paused:false,last_online_at:now,control_mode:"managed",revision:1,created_at:now,updated_at:now}
  ];
  const members=[...original.members,...agents];
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`,{data:{...original,members,live:{...original.live,members}}});
  await loadRoom(page);
  if (page.viewportSize()!.width < 600) await page.getByRole("button",{name:"Members",exact:true}).click();
  const roster=page.locator("#roster-panel");
  const busy=roster.locator(".person").filter({hasText:"Busy worker"});
  // The row is a glance: the avatar with its dot, the name and the activity line;
  // the model, context, limit, subagents, compaction and pause state are in the card.
  await expect(busy.locator(".person-badge")).toHaveText("Working");
  await expect(busy).not.toContainText("gpt-x");
  await expect(busy.locator(".session-title")).toHaveCount(0);
  const fact=(card:Locator,label:string)=>card.locator(".fact").filter({has:page.locator("dt",{hasText:new RegExp(`^${label}$`)})});
  let card=await openMemberCard(page,busy);
  await expect(fact(card,"Delivery")).toContainText("Paused");
  await expect(card.locator(".member-card-chips")).toContainText("Working");
  await expect(fact(card,"Activity")).toContainText("Observed");
  await expect(fact(card,"Model")).toContainText("gpt-x · high");
  await expect(fact(card,"Context")).toContainText("40%");
  await expect(fact(card,"Weekly limit")).toContainText("87% used");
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
  await expect(offline.locator(".person-badge")).toHaveText("Offline");
  await expect(offline.locator('.presence-dot[data-online="false"]')).toBeVisible();
  card=await openMemberCard(page,offline);
  await expect(fact(card,"Activity")).toHaveAttribute("data-historical","true");
  await expect(card.locator(".member-card-chips")).toContainText("Offline");
  await expect(card.locator(".member-card-note")).toContainText("Last seen online");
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
  // Unread recipients show nothing; the old per-delivery labels and actions are gone.
  await expect(article.locator(".read-state")).toHaveCount(0);
  for(const removed of ["Queued in Teamup","Recipient actions","Redeliver","Outcome unknown"]) await expect(page.getByText(removed)).toHaveCount(0);
  const body=await(await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/last-message`)).json();
  expect(body.priority).toBe("urgent");
  expect(Object.keys(body).sort()).toEqual(["channel_id","content","mentions","priority","recipient_member_ids","reply_to_message_id","selector_provenance"]);
});

test("read avatars, unread badge, presentation acknowledgment and an explicit notice dismiss",async({page,request},testInfo)=>{
  test.skip(testInfo.project.name!=="desktop","desktop mailbox flow");
  const now="2026-09-21T12:00:00Z";
  const message=(id:string,sequence:number,read_state:unknown)=>({id,accepted_sequence:sequence,sender_member_id:"human_peer",channel_id:"chn_global",
    recipient_member_ids:["human_self","human_peer"],content:{format:"text/plain",text:`Body ${id}`},priority:"normal",created_at:now,read_state});
  const unread=message("msg_unread",2,[{member_id:"human_self",state:"unread"},{member_id:"human_peer",state:"acknowledged",acknowledged_at:now}]);
  const notice={id:"ntc_browser",sequence:3,kind:"delivery_closed",created_at:now,state:"unread",body:{message_id:"msg_lost",channel_id:"chn_old",channel_name:"old",
    recipient_member_id:"human_peer",recipient_label:"Remote Boss",closed_reason:"channel_deleted",excerpt:"Lost words",excerpt_of_bytes:10}};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/mailbox`,{data:{
    history:[message("msg_untracked",1,null),unread],
    inbox:{messages:[unread],notices:[notice],has_more:false,next_after_sequence:3,unread_total:2,unread_priority:0,unread_notices:1}}});
  await loadRoom(page);
  const receipts = page.locator('[data-message-id="msg_unread"]').getByRole("button", {name: /^Seen by/});
  await expect(receipts).toHaveCount(1);
  await receipts.click();
  await expect(page.locator(".receipt-list:visible li").filter({hasText: "Remote Boss"})).toContainText("Read");
  await page.keyboard.press("Escape");
  // No room-wide unread total in the top bar; channels carry their own counts.
  await expect(page.locator(".unread-total")).toHaveCount(0);
  await expect.poll(async()=>(await(await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/mailbox-calls`)).json()))
    .toEqual([{path:"/api/v1/members/human_self/inbox:acknowledge",ids:["msg_unread"]}]);
  await expect(receipts).toHaveAttribute("aria-label", "Seen by 2; show who");
  await receipts.click();
  await expect(page.locator(".receipt-list:visible li").filter({hasText: "Local Boss"})).toContainText("Read");
  await page.keyboard.press("Escape");
  const notices=page.getByRole("region",{name:"Notices"});
  await expect(notices.getByText("Your message in # old to Remote Boss was not read: channel deleted.")).toBeVisible();
  await expect(notices.getByText("Lost words")).toBeVisible();
  await notices.getByRole("button",{name:"Dismiss"}).click();
  await expect(notices).toHaveCount(0);
  const calls=await(await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/mailbox-calls`)).json();
  expect(calls.slice(1)).toEqual([{path:"/api/v1/session:use"},{path:"/api/v1/members/human_self/inbox:acknowledge",ids:["ntc_browser"]}]);
  await expect(page.getByRole("button",{name:"Clear pending queue"})).toHaveCount(0);
  await expectAccessible(page);
});

test("BYOC Pause/Resume uses generalized fence and leaves native Stop separate",async({page,request},testInfo)=>{
  test.skip(testInfo.project.name!=="desktop","desktop control flow");
  const original=await(await request.get(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`)).json();
  const now="2026-09-21T12:00:00Z";
  const agent={id:"agent_byoc",kind:"agent",display_name:"BYOC worker",membership:"active",presence:"online",runtime: null, activity:{status:"busy",reason:null,observed_at:now,historical:false},delivery_paused:false,last_online_at:now,control_mode:"byoc",revision:1,created_at:now,updated_at:now};
  const members=[...original.members,agent];let current={...original,members,live:{...original.live,members}};
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`,{data:current});
  let fence={member_id:agent.id,state:"released",revision:0,operation_token:""};
  const posts:Array<{path:string;body:Record<string,unknown>}>=[];
  await page.route("**/api/v1/members/agent_byoc**",async route=>{
    const path=new URL(route.request().url()).pathname;
    if(route.request().method()==="GET") return route.fulfill({status:200,contentType:"application/json",body:JSON.stringify({fence,replayed:false})});
    const body=route.request().postDataJSON();
    posts.push({path,body});
    const paused=path.endsWith(":fence-deliveries");
    fence={member_id:agent.id,state:paused?"fenced":"released",revision:fence.revision+1,operation_token:String(body.operation_token)};
    const changed={...agent,delivery_paused:paused};
    const updatedMembers=[...original.members,changed];
    current={...current,members:updatedMembers,live:{...current.live,members:updatedMembers}};
    await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/snapshot`,{data:current});
    return route.fulfill({status:200,contentType:"application/json",body:JSON.stringify({fence,replayed:false})});
  });
  await loadRoom(page);
  const person=page.locator(".person").filter({hasText:"BYOC worker"});
  await person.getByRole("button",{name:"Actions for BYOC worker"}).click();
  await page.getByRole("menuitem", {name: "Pause room delivery"}).click();
  const confirm=page.getByRole("dialog",{name:"Pause room delivery for BYOC worker?"});
  await expect(confirm).toContainText("stay unread in its mailbox");
  await confirm.getByRole("button",{name:"Pause delivery"}).click();
  let card=await openMemberCard(page,person);
  await expect(card.locator(".fact").filter({has:page.locator("dt",{hasText:/^Delivery$/})})).toContainText("Paused");
  await closeMemberCard(page);
  await person.getByRole("button",{name:"Actions for BYOC worker"}).click();
  await page.getByRole("menuitem", {name: "Resume room delivery"}).click();
  card=await openMemberCard(page,person);
  await expect(card.locator(".fact").filter({has:page.locator("dt",{hasText:/^Delivery$/})})).toContainText("Active");
  await closeMemberCard(page);
  expect(posts).toHaveLength(2);
  expect(posts[0].path).toContain("/v1/members/agent_byoc:fence-deliveries");
  expect(posts[0].body.expected_revision).toBe(0);
  expect(posts[1].path).toContain("/v1/members/agent_byoc:release-deliveries");
  expect(posts[1].body).toEqual({expected_revision:1,operation_token:posts[0].body.operation_token});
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
  await page.route("**/api/v1/messages",async route=>{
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
  await page.getByRole("button",{name:"Retarget draft to # build"}).click();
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
  const banner = page.getByRole("alert").filter({hasText: "Disconnected."});
  await expect(banner).toBeVisible();
  await expect(banner).toContainText("The room returned an error.");
  await expect(banner.getByRole("button", {name: "Retry", exact: true})).toBeVisible();
  await expect(page.getByText("The room stopped.")).toHaveCount(0);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/core-up`);
  await expect(page.locator('.connection[data-state="connected"]')).toBeVisible({timeout: 15_000});
  await expect(banner).toHaveCount(0);
});

test("an observed stop says the room stopped", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  await loadRoom(page);
  await request.post(`http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}/test/core-stopping`);
  await expect(page.getByRole("alert").filter({hasText: "The room stopped."})).toBeVisible();
});
