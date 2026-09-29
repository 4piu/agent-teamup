import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";

async function loadRoom(page: Page) {
  await page.goto("./#test-secret");
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await expect.poll(() => page.url()).not.toContain("#test-secret");
}

async function expectAccessible(page: Page) {
  const results = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(results.violations).toEqual([]);
}

test.beforeEach(async ({request}) => { await request.post("http://127.0.0.1:4179/test/reset"); });

test("proxy response loss after admission keeps the exact browser send", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  await loadRoom(page);
  await page.getByRole("checkbox", {name: /Remote Boss/}).check();
  await page.getByRole("textbox", {name: "Plain-text message"}).fill("Only one admission");
  await request.post("http://127.0.0.1:4179/test/lose-next-message-response");
  await page.getByRole("button", {name: "Send message"}).click();
  await expect(page.getByRole("button", {name: "Retry exact request"})).toBeVisible();
  await expect(page.getByRole("textbox", {name: "Plain-text message"})).toHaveValue("Only one admission");
  await expect(page.getByRole("button", {name: "Send message"})).toBeDisabled();
  await page.getByRole("button", {name: "Retry exact request"}).click();
  await expect(page.getByRole("article", {name: "Message from Local Boss"}).getByText("Only one admission")).toBeVisible();
  const observed = await (await request.get("http://127.0.0.1:4179/test/message-attempts")).json();
  expect(observed.admissions).toBe(1);
  expect(observed.attempts).toHaveLength(2);
  expect(observed.attempts[0].key).toMatch(/^[0-9a-f-]{36}$/);
  expect(observed.attempts[1]).toEqual(observed.attempts[0]);
});

test("an archived channel cannot silently retarget an unsent draft", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  const original = await (await request.get("http://127.0.0.1:4179/test/snapshot")).json();
  const build = {id: "chn_build", name: "build", global: false, status: "active", revision: 1, created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z"};
  await request.post("http://127.0.0.1:4179/test/snapshot", {data: {...original, through_sequence: 1, channels: [...original.channels, build]}});
  await loadRoom(page);
  await page.getByRole("button", {name: "# build"}).click();
  await page.getByRole("checkbox", {name: /Remote Boss/}).check();
  await page.getByRole("textbox", {name: "Plain-text message"}).fill("Keep this exact draft");
  const refreshed = page.waitForResponse((response) => response.url().endsWith("/api/v1/snapshot") && response.status() === 200);
  await request.post("http://127.0.0.1:4179/test/snapshot", {data: {...original, through_sequence: 2,
    channels: [...original.channels, {...build, status: "archived", archived_at: "2026-09-21T12:00:01Z", revision: 2}]}});
  await refreshed;
  await expect(page.getByText(/This draft was started in # build/)).toBeVisible();
  await expect(page.getByRole("textbox", {name: "Plain-text message"})).toHaveValue("Keep this exact draft");
  await expect(page.getByRole("checkbox", {name: /Remote Boss/})).toBeChecked();
  await expect(page.getByRole("button", {name: "Send message"})).toBeDisabled();
  expect(await (await request.get("http://127.0.0.1:4179/test/last-message")).json()).toBeNull();
  await page.getByRole("button", {name: "Retarget draft to # global"}).click();
  await page.getByRole("button", {name: "Send message"}).click();
  await expect.poll(async () => await (await request.get("http://127.0.0.1:4179/test/last-message")).json()).toMatchObject({channel_id: "chn_global", recipient_member_ids: ["human_peer"], content: {text: "Keep this exact draft"}});
});

test("unrelated snapshot keeps dirty cohort and a rejected create keeps its fields", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  const original = await (await request.get("http://127.0.0.1:4179/test/snapshot")).json();
  const build = {id: "chn_build", name: "build", global: false, status: "active", revision: 1, created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z"};
  const worker = {id: "mem_worker", kind: "agent", display_name: "Worker", status: "active", revision: 1, created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z", online: false};
  const prepared = {...original, through_sequence: 1, channels: [...original.channels, build], members: [...original.members, worker]};
  await request.post("http://127.0.0.1:4179/test/snapshot", {data: prepared});
  await loadRoom(page);
  await page.getByRole("button", {name: "Room admin"}).click();
  const admin = page.getByRole("dialog", {name: "Room administration"});
  const card = admin.locator("details.admin-card").filter({has: page.locator("summary", {hasText: "# build"})});
  await card.locator("summary").click();
  await card.getByRole("checkbox", {name: "Worker"}).check();
  const refreshed = page.waitForResponse((response) => response.url().endsWith("/api/v1/snapshot") && response.status() === 200);
  await request.post("http://127.0.0.1:4179/test/snapshot", {data: {...prepared, through_sequence: 2}});
  await refreshed;
  await expect(card.getByRole("checkbox", {name: "Worker"})).toBeChecked();
  const changed = page.waitForResponse((response) => response.url().endsWith("/api/v1/snapshot") && response.status() === 200);
  await request.post("http://127.0.0.1:4179/test/snapshot", {data: {...prepared, through_sequence: 3,
    channels: [...original.channels, {...build, revision: 2}]}});
  await changed;
  await expect(card.getByRole("checkbox", {name: "Worker"})).toBeChecked();
  await expect(card.getByRole("button", {name: "Replace agent cohort"})).toBeDisabled();
  await card.getByRole("button", {name: "Review current cohort and keep draft"}).click();
  await expect(card.getByRole("button", {name: "Replace agent cohort"})).toBeEnabled();
  await request.post("http://127.0.0.1:4179/test/reject-next-channel-create");
  await admin.getByRole("textbox", {name: "Name"}).first().fill("draft-name");
  await admin.getByRole("textbox", {name: "Description"}).first().fill("draft-description");
  await admin.getByRole("button", {name: "Create channel"}).click();
  await expect(admin.getByRole("alert")).toContainText("400");
  await expect(admin.getByRole("textbox", {name: "Name"}).first()).toHaveValue("draft-name");
  await expect(admin.getByRole("textbox", {name: "Description"}).first()).toHaveValue("draft-description");
  await admin.getByRole("button", {name: "Create channel"}).click();
  await expect(admin.getByRole("textbox", {name: "Name"}).first()).toHaveValue("");
  const created = await (await request.get("http://127.0.0.1:4179/test/last-channel-create")).json();
  expect(created.body).toEqual({name: "draft-name", description: "draft-description"});
  expect(created.idempotency_key).toMatch(/^[0-9a-f-]{36}$/);
});

test("desktop supports secure bootstrap, keyboard composition, and modal focus", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  await loadRoom(page);
  expect(new URL(page.url()).pathname).toBe("/test-launch/");
  await expectAccessible(page);

  const recipient = page.getByRole("checkbox", {name: /Remote Boss/});
  await recipient.focus(); await page.keyboard.press("Space");
  const message = page.getByRole("textbox", {name: "Plain-text message"});
  await message.focus(); await page.keyboard.type("Browser keyboard proof");
  const send = page.getByRole("button", {name: "Send message"});
  await send.focus(); await page.keyboard.press("Enter");
	await expect(page.getByRole("article", {name: "Message from Local Boss"}).getByText("Browser keyboard proof")).toBeVisible();
  const recorded = await (await request.get("http://127.0.0.1:4179/test/last-message")).json();
  expect(recorded).toEqual({channel_id: "chn_global", recipient_member_ids: ["human_peer"], importance: "normal", content: {format: "text/plain", text: "Browser keyboard proof"}});

  const admin = page.getByRole("button", {name: "Room admin"});
  await admin.focus(); await page.keyboard.press("Enter");
  const adminDialog = page.getByRole("dialog", {name: "Room administration"});
  await expect(adminDialog).toBeVisible();
  await expect(adminDialog.getByRole("button", {name: "Close"})).toBeFocused();
	expect(await page.locator("main").evaluate((element) => (element as HTMLElement).inert)).toBe(true);
	await send.evaluate((element) => element.focus());
	await expect(adminDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Shift+Tab");
  await expect(adminDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(admin).toBeFocused();

  const runtime = page.getByRole("button", {name: "Runtime / Workers"});
  await runtime.focus(); await page.keyboard.press("Enter");
  const runtimeDialog = page.getByRole("dialog", {name: "Runtime and workers"});
  await expect(runtimeDialog.getByRole("button", {name: "Close"})).toBeFocused();
  await page.keyboard.press("Escape"); await expect(runtime).toBeFocused();
});

test("managed Pause and separate Stop task require current adapter inspection", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop-only flow");
  const original = await (await request.get("http://127.0.0.1:4179/test/snapshot")).json();
  const worker = {id: "mem_worker", kind: "agent", display_name: "Worker", status: "active", revision: 1,
    created_at: "2026-09-21T12:00:00Z", updated_at: "2026-09-21T12:00:00Z", online: true};
  await request.post("http://127.0.0.1:4179/test/snapshot", {data: {...original, members: [...original.members, worker]}});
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
  await page.getByRole("button", {name: "Runtime / Workers"}).click();
  const panel = page.getByRole("dialog", {name: "Runtime and workers"});
  const workerView = panel.locator(".binding");
  await expect(workerView.getByText("bnd_00000000000000000000000000", {exact: false})).toBeVisible();
  await expect(workerView.getByRole("button", {name: "Pause worker"})).toHaveCount(0);
  await workerView.getByRole("button", {name: "Inspect binding"}).click();
  await expect(workerView.getByRole("button", {name: "Pause worker"})).toBeVisible();
  page.once("dialog", (dialog) => void dialog.accept());
  await workerView.getByRole("button", {name: "Pause worker"}).click();
  await expect(workerView.getByText("Pausing — new deliveries are blocked. The current task may still be running; controller release is pending.")).toBeVisible();
  expect(lastPause).toEqual({binding_id: binding.binding_id, expected_revision: 1});
  await expect(workerView.getByRole("button", {name: "Pause worker"})).toHaveCount(0);
  await expect(workerView.getByRole("button", {name: "Stop task"})).toHaveCount(0);
  await workerView.getByRole("button", {name: "Inspect binding"}).click();
  await expect(workerView.getByRole("button", {name: "Stop task"})).toBeVisible();
  page.once("dialog", (dialog) => void dialog.accept());
  await workerView.getByRole("button", {name: "Stop task"}).click();
  expect(lastStop).toEqual({binding_id: binding.binding_id, expected_revision: 2});
  await expect(panel.getByText("Codex confirmed the exact task ended as interrupted. Inspect the worker for its current Pause status.")).toBeVisible();
  await expect(workerView.getByRole("button", {name: "Stop task"})).toHaveCount(0);
});

test("phone exposes one keyboard-safe drawer without overflow", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "phone-only flow");
  await page.emulateMedia({reducedMotion: "reduce"});
  await loadRoom(page);
  await expectAccessible(page);
  const channels = page.getByRole("button", {name: "Channels"});
	const people = page.getByRole("button", {name: "People"});
  await channels.focus(); await page.keyboard.press("Enter");
  const channelDialog = page.getByRole("dialog", {name: "Channels"});
  await expect(channelDialog.getByRole("button", {name: "Close"})).toBeFocused();
  expect(await page.locator("main").evaluate((element) => (element as HTMLElement).inert)).toBe(true);
  await people.evaluate((element) => element.focus());
  await expect(channelDialog.locator(":focus")).toHaveCount(1);
  await expect(page.getByRole("dialog")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(channels).toBeFocused();

  await people.focus(); await page.keyboard.press("Enter");
  const peopleDialog = page.getByRole("dialog", {name: "People"});
  await expect(peopleDialog.getByRole("button", {name: "Close"})).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(peopleDialog.locator(":focus")).toHaveCount(1);
  await page.keyboard.press("Escape"); await expect(people).toBeFocused();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
});
