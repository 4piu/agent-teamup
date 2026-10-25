import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";

// The restructure the owner approved (2026-10-13): no Room admin or
// Runtime / Workers drawers. Channel settings live in Channel details;
// person settings and worker controls in each person's menu; Add agent in
// the People header; plugins in Settings, with internals under Diagnostics.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function loadDemo(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}
const person = (page: Page, name: string) => page.locator("#roster-panel .person").filter({hasText: name});
async function openMenu(page: Page, name: string) {
  await person(page, name).getByRole("button", {name: `Actions for ${name}`}).click();
  return page.getByRole("menu");
}
const commands = async (request: import("@playwright/test").APIRequestContext) =>
  (await (await request.get(`${mock}/test/room/api/v1/service-commands`)).json()).commands as Array<{operation_id: string; arguments: Record<string, unknown>}>;

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("there is no Room admin or Runtime / Workers drawer; Settings shows plugins in plain words", async ({page}) => {
  await loadDemo(page);
  await expect(page.getByRole("button", {name: "Room admin"})).toHaveCount(0);
  await expect(page.getByRole("button", {name: "Runtime / Workers"})).toHaveCount(0);
  if (page.viewportSize()!.width < 600) await page.keyboard.press("Escape");
  await page.getByRole("button", {name: "Settings"}).click();
  const settings = page.getByRole("dialog", {name: "Settings"});
  await settings.getByRole("tab", {name: "Plugins", exact: true}).click();
  const managed = settings.locator(".plugin-row").filter({hasText: "Managed agents"});
  await expect(managed).toContainText("On");
  await expect(settings.locator(".plugin-row").filter({hasText: "Discord bridge"}).getByRole("button", {name: "Turn on"})).toBeVisible();
  // Internal words stay in a separate Diagnostics tab.
  for (const word of ["binding", "revision", "controller", "adapter", "Owner service"]) {
    await expect(settings.getByRole("tabpanel")).not.toContainText(new RegExp(word, "i"));
  }
  await expect(settings.locator(".worker-card").first()).toBeHidden();
  await settings.getByRole("tab", {name: "Diagnostics", exact: true}).click();
  await expect(settings.locator(".worker-card").first()).toBeVisible();
});

test("Add agent starts a managed agent from an app and a model", async ({page, request}) => {
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  const app = dialog.getByRole("combobox", {name: "App"});
  await expect(app.locator("option", {hasText: "Claude Code"})).toHaveCount(1);
  await app.selectOption({label: "Claude Code"});
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await expect(dialog.getByRole("status")).toContainText("Added");
  const spawn = (await commands(request)).find((command) => command.operation_id === "worker.spawn");
  expect(spawn?.arguments).toMatchObject({harness_id: "claude"});
});

test("Add agent waits for a worker-list refresh still in progress, then loads the apps", async ({page, request}) => {
  // The first worker list is answered as queued; it completes when observed.
  await request.post(`${mock}/test/queue-next-list`);
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await expect(dialog.getByRole("combobox", {name: "App"}).locator("option", {hasText: "Claude Code"})).toHaveCount(1);
  await expect(dialog.getByRole("alert")).toHaveCount(0);
});

test("Add agent lists app names only, with no preset field", async ({page, request}) => {
  // Owner, 2026-10-14: the app list wrote an essay and pushed the dialog
  // wider than the screen; "preset name" was an internal term.
  const essay = "the native default model is not observable; select a model from the catalog";
  await request.post(`${mock}/test/spawn-options`, {data: {observed_at: new Date().toISOString(), harnesses: [
    {harness_id: "codex", availability_code: "ready", reason: essay, model_selection: "catalog", default_model: null, default_reasoning_effort: null,
      models: [{model: "gpt-5.6-a-model-name-long-enough-to-matter-at-phone-width", reasoning_efforts: ["low"]}]},
    {harness_id: "opencode", availability_code: "setup_required", reason: "OpenCode is not installed", model_selection: "unavailable", default_model: null, default_reasoning_effort: null, models: []}]}});
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  const apps = dialog.getByRole("combobox", {name: "App"});
  await expect(apps.locator("option", {hasText: "Codex"})).toHaveText("Codex");
  await expect(apps.locator("option", {hasText: "OpenCode"})).toHaveText("OpenCode");
  await expect(apps.locator("option", {hasText: "OpenCode"})).toHaveAttribute("disabled", "");
  await expect(apps.locator("option", {hasText: "OpenCode"})).toHaveAttribute("title", "OpenCode is not installed");
  await expect(apps.locator("option", {hasText: "Codex"})).not.toHaveAttribute("title", /.*/);
  await apps.selectOption({label: "Codex"});
  // The first model row that isn't the app's Default.
  await dialog.getByRole("listbox", {name: "Model"}).getByRole("option").filter({hasNotText: /^Default/}).first().click();
  await expect(dialog).not.toContainText(essay);
  await expect(dialog).not.toContainText(/preset|more options/i);
  await expect(dialog.locator("form > p")).toHaveCount(0);
  // Safari widened the dialog from the long option (owner's screenshot).
  // Chromium and Playwright's WebKit do not reproduce that widening, so
  // this bound catches other overflow only; the names above are the test.
  for (const mode of ["Start new", "Adopt existing"]) {
    await dialog.getByRole("button", {name: mode}).click();
    expect(await dialog.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
    expect((await dialog.boundingBox())!.width).toBeLessThanOrEqual(page.viewportSize()!.width);
  }
});

test("Adopt keeps the conversation's own model: no model or effort choice", async ({page}) => {
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  await expect(dialog.getByRole("combobox", {name: "Model"})).toHaveCount(0);
  await expect(dialog.getByRole("listbox", {name: "Model"})).toHaveCount(0);
  await expect(dialog.getByRole("searchbox", {name: "Search models"})).toHaveCount(0);
  await expect(dialog.getByRole("textbox", {name: "Model"})).toHaveCount(0);
  await expect(dialog.getByRole("combobox", {name: "Effort"})).toHaveCount(0);
});

test("Add agent sends the name and description with the start, so closing loses nothing", async ({page, request}) => {
  // Review of f272f70: the details belong to the command that creates the
  // member, not to a later edit from the dialog.
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  const empty = (await dialog.boundingBox())!.width;
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Claude Code"});
  expect(Math.abs((await dialog.boundingBox())!.width - empty)).toBeLessThanOrEqual(1);
  await dialog.getByRole("textbox", {name: "Name (optional)"}).fill("UI checker");
  await dialog.getByRole("textbox", {name: "Description (optional)"}).fill("Reviews landed UI commits");
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await dialog.getByRole("button", {name: "Close", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "worker.spawn")?.arguments)
    .toEqual({harness_id: "claude", display_name: "UI checker", description: "Reviews landed UI commits"});
  expect(await (await request.get(`${mock}/test/last-member-mutation`)).json()).toBeNull();
});

test("blank details are left out, and the default name stays", async ({page, request}) => {
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Claude Code"});
  await dialog.getByRole("textbox", {name: "Name (optional)"}).fill("   ");
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "worker.spawn")?.arguments)
    .toEqual({harness_id: "claude"});
});

test("details over the room's byte limits are refused before anything starts and stay editable", async ({page, request}) => {
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Claude Code"});
  const name = dialog.getByRole("textbox", {name: "Name (optional)"});
  const start = dialog.getByRole("button", {name: "Start", exact: true});
  const reason = dialog.locator(".disabled-reason", {has: page.getByRole("button", {name: "Start", exact: true})});
  await name.fill("é".repeat(65)); // 130 bytes
  // Owner, 2026-10-14: Start stays off while a field is over its limit.
  await expect(start).toBeDisabled();
  await expect(reason).toHaveAttribute("title", "The name is over 128 bytes.");
  expect((await commands(request)).some((command) => command.operation_id === "worker.spawn")).toBe(false);
  await expect(name).toBeEditable();
  await name.fill("é".repeat(64)); // exactly 128 bytes
  const description = dialog.getByRole("textbox", {name: "Description (optional)"});
  await description.fill("x".repeat(4097));
  await expect(description).toHaveAttribute("aria-invalid", "true");
  await expect(reason).toHaveAttribute("title", "The description is over 4,096 bytes.");
  await description.fill("x".repeat(4096));
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "worker.spawn")?.arguments)
    .toEqual({harness_id: "claude", display_name: "é".repeat(64), description: "x".repeat(4096)});
});

test("Adopt sends the details with the enrollment too", async ({page, request}) => {
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  await dialog.getByRole("option", {name: /Fix the flaky attachment test/}).click();
  await dialog.getByRole("textbox", {name: "Name (optional)"}).fill("Old review thread");
  await dialog.getByRole("button", {name: "Adopt", exact: true}).click();
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "worker.enroll")?.arguments)
    .toEqual({harness_id: "codex", native_conversation_id: "019a3f12-0000-7000-8000-000000000001", display_name: "Old review thread"});
});

test("Adopt lists this project's conversations, with why some cannot be adopted", async ({page}) => {
  // Owner, 2026-10-14: "Adopt existing should show a list of conversations
  // instead of asking for id."
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  const list = dialog.getByRole("listbox", {name: "Codex conversations"});
  await expect(list.getByRole("option")).toHaveCount(4);
  await expect(dialog.getByRole("textbox", {name: /Conversation ID/})).toHaveCount(0);
  await expect(list.getByRole("option", {name: /Untitled · 019a3f12/})).toHaveCount(1);
  const inRoom = list.getByRole("option", {name: /Owner notes round four/});
  await expect(inRoom).toHaveAttribute("aria-disabled", "true");
  await expect(inRoom).toHaveAttribute("title", "Already in the room as Codex 01a0b89d");
  await expect(list.getByRole("option", {name: /Old migration spike/})).toHaveAttribute("title", "Removed earlier from this room");
  const adopt = dialog.getByRole("button", {name: "Adopt", exact: true});
  await expect(adopt).toBeDisabled();
  await inRoom.dispatchEvent("click");
  await expect(inRoom).toHaveAttribute("aria-selected", "false");
  await expect(adopt).toBeDisabled();
  await list.getByRole("option", {name: /Fix the flaky attachment test/}).click();
  await expect(list.getByRole("option", {name: /Fix the flaky attachment test/})).toHaveAttribute("aria-selected", "true");
  await expect(adopt).toBeEnabled();
  for (const mode of ["Adopt existing"]) {
    await dialog.getByRole("button", {name: mode}).focus();
    expect(await dialog.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
  }
});

test("Adopt reads past empty filtered pages and continues on scroll", async ({page, request}) => {
  const row = (index: number) => ({native_conversation_id: `019a3f12-0000-7000-8000-${String(index).padStart(12, "0")}`, title: `Conversation ${index}`, updated_at: "2026-10-14T06:00:00Z", state: "adoptable", member_id: null});
  await request.post(`${mock}/test/candidate-pages`, {data: {codex: {
    "": {conversations: [], next_cursor: "c2"},
    c2: {conversations: [], next_cursor: "c3"},
    c3: {conversations: Array.from({length: 30}, (_, index) => row(index + 1)), next_cursor: "c4"},
    c4: {conversations: [row(31), row(32)], next_cursor: null}}}});
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  const list = dialog.getByRole("listbox", {name: "Codex conversations"});
  // Two empty pages are read without any scrolling: nothing was shown yet.
  await expect(list.getByRole("option")).toHaveCount(30);
  await expect(list.getByText("No conversations")).toHaveCount(0);
  await list.getByRole("option", {name: "Conversation 30"}).scrollIntoViewIfNeeded();
  await list.evaluate((element) => { element.scrollTop = element.scrollHeight; });
  await expect(list.getByRole("option")).toHaveCount(32);
  const reads = (await commands(request)).filter((command) => command.operation_id === "worker.enroll-candidates").map((command) => command.arguments.cursor ?? "");
  expect(reads).toEqual(["", "c2", "c3", "c4"]);
});

test("Adopt says when an app has no conversations here, and a failed page offers Retry", async ({page, request}) => {
  await request.post(`${mock}/test/candidate-pages`, {data: {opencode: {"": {conversations: [], next_cursor: null}}, codex: {"": {fail: "Codex did not return a readable conversation list"}}}});
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "OpenCode"});
  await expect(dialog.getByText("No conversations for this project in OpenCode.")).toBeVisible();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  const alert = dialog.getByRole("alert");
  await expect(alert).toContainText("Couldn't load.");
  await request.post(`${mock}/test/candidate-pages`, {data: {codex: {"": {conversations: [{native_conversation_id: "019a3f12-0000-7000-8000-000000000009", title: "Recovered", updated_at: "2026-10-14T06:00:00Z", state: "adoptable", member_id: null}], next_cursor: null}}}});
  await alert.getByRole("button", {name: "Retry"}).click();
  await expect(dialog.getByRole("option", {name: /Recovered/})).toBeVisible();
});

test("a late page for the previous app never reaches the new app's list", async ({page, request}) => {
  // Review of fa4153bb: switching App while a page request is in flight.
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  let intercepted!: () => void;
  const codexRequested = new Promise<void>((resolve) => { intercepted = resolve; });
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string; arguments?: {harness_id?: string}} | null;
    if (input?.operation_id === "worker.enroll-candidates" && input.arguments?.harness_id === "codex") { intercepted(); await held; }
    return route.continue();
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  // The Codex page request exists and is held before the app changes.
  await codexRequested;
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "OpenCode"});
  release();
  await expect(dialog.getByText("No conversations for this project in OpenCode.")).toBeVisible();
  await page.waitForTimeout(500);
  await expect(dialog.getByRole("listbox", {name: "OpenCode conversations"}).getByRole("option")).toHaveCount(0);
  const reads = (await commands(request)).filter((command) => command.operation_id === "worker.enroll-candidates");
  expect(reads.filter((command) => command.arguments.harness_id === "opencode").every((command) => command.arguments.cursor === undefined)).toBe(true);
});

test("a previous app's cursor is never sent for the next app", async ({page, request}) => {
  await request.post(`${mock}/test/candidate-pages`, {data: {
    codex: {"": {conversations: [], next_cursor: "c2"}, c2: {conversations: [{native_conversation_id: "019a3f12-0000-7000-8000-000000000005", title: "Second page", updated_at: "2026-10-14T06:00:00Z", state: "adoptable", member_id: null}], next_cursor: null}},
    opencode: {"": {conversations: [], next_cursor: null}}}});
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  await expect(dialog.getByRole("option", {name: /Second page/})).toBeVisible();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "OpenCode"});
  await expect(dialog.getByText("No conversations for this project in OpenCode.")).toBeVisible();
  const opencode = (await commands(request)).filter((command) => command.operation_id === "worker.enroll-candidates" && command.arguments.harness_id === "opencode");
  expect(opencode.map((command) => command.arguments.cursor ?? "")).toEqual([""]);
});

test("Retry after a lost page response resends that exact request and shows its page", async ({page}) => {
  // Review of fa4153bb (R2): the runtime keeps a lost request uncertain; only
  // its exact retry (same key, same arguments) may settle it.
  const keys: string[] = [];
  let lose = true;
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string; arguments?: unknown} | null;
    if (input?.operation_id !== "worker.enroll-candidates") return route.continue();
    keys.push(`${route.request().headers()["idempotency-key"]}|${JSON.stringify(input.arguments)}`);
    if (!lose) return route.continue();
    lose = false;
    await route.fetch();
    return route.abort("failed");
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  const alert = dialog.getByRole("alert");
  await expect(alert).toHaveText(/Couldn't load\./);
  await alert.getByRole("button", {name: "Retry"}).click();
  await expect(dialog.getByRole("option", {name: /Fix the flaky attachment test/})).toBeVisible();
  expect(keys).toHaveLength(2);
  expect(keys[1]).toBe(keys[0]);
});

test("rows arriving in the conversation list move nothing else in the dialog", async ({page}) => {
  // Review of fa4153bb (R4): a populated first page arriving grew the list
  // and moved Name and the actions.
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string} | null;
    if (input?.operation_id === "worker.enroll-candidates") await held;
    return route.continue();
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  await expect(dialog.getByText("Loading conversations…")).toBeVisible();
  const where = async () => ({name: (await dialog.getByRole("textbox", {name: "Name (optional)"}).boundingBox())!.y,
    adopt: (await dialog.getByRole("button", {name: "Adopt", exact: true}).boundingBox())!.y, top: (await dialog.boundingBox())!.y});
  const before = await where();
  release();
  await expect(dialog.getByRole("listbox").getByRole("option")).toHaveCount(4);
  const after = await where();
  for (const key of ["name", "adopt", "top"] as const) expect(Math.abs(after[key] - before[key])).toBeLessThanOrEqual(1);
});

test("the conversation list keeps its place and is accessible while loading, empty and failed", async ({page, request}) => {
  // Review of fa4153bb: rows arriving must not move the fields below (R4);
  // feedback sits outside the listbox (R3).
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  await request.post(`${mock}/test/candidate-pages`, {data: {opencode: {"": {conversations: [], next_cursor: null}}, codex: {"": {fail: "Codex did not return a readable conversation list"}}}});
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string} | null;
    if (input?.operation_id === "worker.enroll-candidates") await held;
    return route.continue();
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "OpenCode"});
  const name = dialog.getByRole("textbox", {name: "Name (optional)"});
  await expect(dialog.getByText("Loading conversations…")).toBeVisible();
  const before = (await name.boundingBox())!.y;
  release();
  await expect(dialog.getByText("No conversations for this project in OpenCode.")).toBeVisible();
  expect(Math.abs((await name.boundingBox())!.y - before)).toBeLessThanOrEqual(1);
  expect((await new AxeBuilder({page}).include(".adopt-list").analyze()).violations).toEqual([]);
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  await expect(dialog.getByRole("alert")).toBeVisible();
  expect((await new AxeBuilder({page}).include(".adopt-list").analyze()).violations).toEqual([]);
});

test("a recovery in flight is shared across an app switch, and its late reply settles only itself", async ({page}) => {
  // Review of 376d0462 (R2b): overlapping exact retries let an older reply
  // clear a newer request, stranding the next list on Loading.
  const posts: string[] = [];
  let lostOnce = false;
  let releaseRetry!: () => void;
  const heldRetry = new Promise<void>((resolve) => { releaseRetry = resolve; });
  let retryHeld!: () => void;
  const retryArrived = new Promise<void>((resolve) => { retryHeld = resolve; });
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string; arguments?: {harness_id?: string}} | null;
    if (input?.operation_id !== "worker.enroll-candidates") return route.continue();
    const key = route.request().headers()["idempotency-key"];
    posts.push(`${input.arguments?.harness_id}:${key}`);
    if (input.arguments?.harness_id === "codex" && !lostOnce) { lostOnce = true; await route.fetch(); return route.abort("failed"); }
    if (input.arguments?.harness_id === "codex") { retryHeld(); await heldRetry; }
    return route.continue();
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  await dialog.getByRole("alert").getByRole("button", {name: "Retry"}).click();
  await retryArrived;
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "OpenCode"});
  // The new list shows why it is waiting, and its Retry joins the same recovery.
  const alert = dialog.getByRole("alert");
  await expect(alert).toBeVisible();
  await alert.getByRole("button", {name: "Retry"}).click();
  await page.waitForTimeout(300);
  expect(posts.filter((post) => post.startsWith("codex:"))).toHaveLength(2);
  releaseRetry();
  await expect(dialog.getByText("No conversations for this project in OpenCode.")).toBeVisible();
  const codexKeys = posts.filter((post) => post.startsWith("codex:"));
  expect(codexKeys[1]).toBe(codexKeys[0]);
  expect(posts.filter((post) => post.startsWith("opencode:"))).toHaveLength(1);
});

for (const size of [{width: 390, height: 844}, {width: 320, height: 568}]) {
  test(`a failed page says so on one line at ${size.width}px`, async ({page, request}) => {
    // Review of 376d0462 (R5). Phone widths belong to the phone project.
    test.skip(test.info().project.name !== "phone", "phone widths");
    await request.post(`${mock}/test/candidate-pages`, {data: {opencode: {"": {fail: "OpenCode did not return a readable conversation list"}}}});
    await page.setViewportSize(size);
    await loadDemo(page);
    await page.getByRole("button", {name: "Add agent"}).click();
    const dialog = page.getByRole("dialog", {name: "Add agent"});
    await dialog.getByRole("button", {name: "Adopt existing"}).click();
    await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "OpenCode"});
    const alert = dialog.getByRole("alert");
    await expect(alert).toBeVisible();
    await expect(alert).toHaveAttribute("title", /OpenCode did not return a readable conversation list/);
    // One row: the alert is no taller than its Retry control.
    const height = (await alert.boundingBox())!.height, retry = (await alert.getByRole("button", {name: "Retry"}).boundingBox())!.height;
    expect(height).toBeLessThanOrEqual(retry + 2);
  });
}

test("a discarded request's late page never reaches a replacement list (review of 08b492fa, R2c)", async ({page, request}, info) => {
  // Codex-Reviewer's repro: A is lost, its Retry held; A's token is
  // discarded in Diagnostics; a new list's B is lost and retried before A
  // replies. The new list shows nothing of A, and B's own page after.
  const posts: string[] = [];
  let release!: () => void, held!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; }), arrived = new Promise<void>((resolve) => { held = resolve; });
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const body = route.request().postDataJSON() as {operation_id?: string} | null;
    if (body?.operation_id !== "worker.enroll-candidates") return route.continue();
    posts.push(route.request().headers()["idempotency-key"]);
    if (posts.length === 1 || posts.length === 3) { await route.fetch(); return route.abort("failed"); }
    if (posts.length === 2) { const response = await route.fetch(); held(); await gate; return route.fulfill({response}); }
    return route.continue();
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  let dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  await dialog.getByRole("alert").getByRole("button", {name: "Retry"}).click();
  await arrived;
  await dialog.getByRole("button", {name: "Cancel", exact: true}).click();
  if (info.project.name === "phone") await page.keyboard.press("Escape");
  await page.getByRole("button", {name: "Settings", exact: true}).click();
  const settings = page.getByRole("dialog", {name: "Settings"});
  await settings.getByRole("tab", {name: "Diagnostics", exact: true}).click();
  await settings.getByRole("button", {name: "Discard retry token"}).click();
  await request.post(`${mock}/test/candidate-pages`, {data: {codex: {"": {conversations: [{native_conversation_id: "019a3f12-0000-7000-8000-000000000201", title: "Replacement page from request B", updated_at: "2026-10-14T06:00:00Z", state: "adoptable", member_id: null}], next_cursor: null}}}});
  await page.keyboard.press("Escape");
  if (info.project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  await page.getByRole("button", {name: "Add agent"}).click();
  dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  const alert = dialog.getByRole("alert");
  await expect(alert).toBeVisible();
  await alert.getByRole("button", {name: "Retry"}).click();
  release();
  await expect(dialog.getByRole("option", {name: /Replacement page from request B/})).toBeVisible();
  await expect(dialog.getByRole("listbox").getByRole("option")).toHaveCount(1);
  await expect(alert).toHaveCount(0);
  expect(posts).toHaveLength(4);
  expect(posts[1]).toBe(posts[0]);
  expect(posts[3]).toBe(posts[2]);
  expect(posts[2]).not.toBe(posts[0]);
});

test("Adopt offers only apps whose conversations can be listed", async ({page}) => {
  // Design D5: an app without a listing is not offered for Adopt; there is
  // no fallback to typing a conversation ID. Here the manager lists Codex
  // and OpenCode but not Copilot.
  await page.route("**/api/v1/services", async (route) => {
    const body = await (await route.fetch()).json() as {services: Array<{plugin_id: string; operations: Array<{id: string; input_schema: {properties: {harness_id: {enum: string[]}}}}>}>};
    for (const service of body.services) for (const operation of service.operations)
      if (operation.id === "worker.enroll-candidates") operation.input_schema.properties.harness_id.enum = ["codex", "opencode"];
    await route.fulfill({contentType: "application/json", body: JSON.stringify(body)});
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  const apps = dialog.getByRole("combobox", {name: "App"});
  await expect(apps.locator("option", {hasText: "Codex"})).toHaveCount(1);
  await expect(apps.locator("option", {hasText: "OpenCode"})).toHaveCount(1);
  await expect(apps.locator("option", {hasText: "Copilot"})).toHaveCount(0);
  await expect(dialog.getByRole("textbox", {name: /Conversation ID/})).toHaveCount(0);
});

test("Adopt lists Copilot's conversations and adopts one", async ({page, request}) => {
  // Owner, 2026-10-14: "you can work on copilot adoption".
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Copilot"});
  const list = dialog.getByRole("listbox", {name: "Copilot conversations"});
  await list.getByRole("option", {name: /Call the status tool from the teamup MCP/}).click();
  await dialog.getByRole("button", {name: "Adopt", exact: true}).click();
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "worker.enroll")?.arguments)
    .toEqual({harness_id: "copilot", native_conversation_id: "1ab90560-6fa2-4d64-a7d8-ef307056ad7a"});
});

test("a refused app list is read once and offers Try again", async ({page}) => {
  let reads = 0;
  let refuse = true;
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string} | null;
    if (input?.operation_id !== "worker.spawn-options") return route.continue();
    reads++;
    if (refuse) return route.fulfill({status: 403, contentType: "application/json", body: JSON.stringify({error: {code: "forbidden", message: "refused for the test"}})});
    return route.continue();
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await expect(dialog.getByRole("alert")).toContainText("Could not load the apps");
  await page.waitForTimeout(800);
  expect(reads).toBe(1);
  refuse = false;
  await dialog.getByRole("button", {name: "Try again"}).click();
  await expect(dialog.getByRole("combobox", {name: "App"}).locator("option", {hasText: "Claude Code"})).toHaveCount(1);
  expect(reads).toBe(2);
});

test("a lost Start response keeps its error on screen", async ({page}) => {
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string} | null;
    if (input?.operation_id !== "worker.spawn") return route.continue();
    await route.fetch();
    return route.abort("failed");
  });
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Claude Code"});
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  const alert = dialog.getByRole("alert");
  await expect(alert).toBeVisible();
  await page.waitForTimeout(800);
  await expect(alert).toBeVisible();
});

test("an open action menu floats above everything, fully on screen", async ({page}) => {
  // Owner, 2026-10-14: the row was clipped by the members panel's edge.
  await loadDemo(page);
  const row = await openMenu(page, "claude-live 6b4ffc41");
  await expect(row).toBeVisible();
  // It is drawn in its own layer above the page, not inside the clipped members panel.
  expect(await row.evaluate((element) => element.closest(".roster") === null)).toBe(true);
  const box = (await row.boundingBox())!, viewport = page.viewportSize()!;
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(viewport.width);
  // Nothing covers it: the element at each action's centre is that action.
  for (const button of await row.getByRole("menuitem").all()) {
    const at = (await button.boundingBox())!;
    expect(await page.evaluate(([x, y]) => document.elementFromPoint(x, y)?.closest(".member-menu") !== null, [at.x + at.width / 2, at.y + at.height / 2])).toBe(true);
  }
});

test("a managed worker's actions stay steady while the runtime refreshes", async ({page}) => {
  // Owner, 2026-10-14: Pause and Change model flickered every 2 s.
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string} | null;
    if (input?.operation_id === "worker.list") await new Promise((resolve) => setTimeout(resolve, 400));
    return route.continue();
  });
  await loadDemo(page);
  const row = await openMenu(page, "claude-live 6b4ffc41");
  const model = page.getByRole("menuitem", {name: "Change model"});
  await expect(model).toHaveAttribute("aria-disabled", "false");
  await row.evaluate((element) => {
    const changes: string[] = [];
    (window as unknown as {menuChanges: string[]}).menuChanges = changes;
    new MutationObserver((records) => { for (const record of records) changes.push(`${(record.target as Element).getAttribute("aria-label")}=${(record.target as Element).getAttribute("aria-disabled")}`); })
      .observe(element, {subtree: true, attributes: true, attributeFilter: ["aria-disabled"]});
  });
  await page.waitForTimeout(5000);
  expect(await page.evaluate(() => (window as unknown as {menuChanges: string[]}).menuChanges)).toEqual([]);
});

test("saving an agent's details shows no warning on the way to closing", async ({page}) => {
  // Owner, 2026-10-14: an orange warning flashed while the dialog closed.
  await loadDemo(page);
  const row = await openMenu(page, "opencode-worker a1b2c3");
  await page.getByRole("menuitem", {name: "Edit details"}).click();
  const dialog = page.getByRole("dialog", {name: "Edit opencode-worker a1b2c3"});
  await dialog.evaluate((element) => {
    const seen: string[] = [];
    (window as unknown as {warnings: string[]}).warnings = seen;
    new MutationObserver(() => { for (const notice of element.querySelectorAll(".notice.warning")) seen.push(notice.textContent ?? ""); })
      .observe(element, {subtree: true, childList: true});
  });
  await dialog.getByRole("textbox", {name: "Name"}).fill("Store refactor");
  await dialog.getByRole("radio").nth(2).check();
  await dialog.getByRole("button", {name: "Save"}).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator("#roster-panel .person").filter({hasText: "Store refactor"})).toHaveCount(1);
  expect(await page.evaluate(() => (window as unknown as {warnings: string[]}).warnings)).toEqual([]);
});

test("a released managed worker shown as byoc still offers Resume from its menu", async ({page, request}) => {
  // Owner, 2026-10-14: after a server restart the managed reviewers read
  // "byoc" (released and handed back) and their menu had no Resume, although
  // the manager kept their bindings.
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const released = (member: {id: string; control_mode?: string}) => member.id === "mem_worker2" ? {...member, control_mode: "byoc"} : member;
  await request.post(`${mock}/test/snapshot`, {data: {...snapshot, members: snapshot.members.map(released), live: {...snapshot.live, members: snapshot.live.members.map(released)}}});
  await loadDemo(page);
  const menu = await openMenu(page, "claude-live 6b4ffc41");
  const resume = page.getByRole("menuitem", {name: "Resume"});
  await expect(resume).toHaveAttribute("aria-disabled", "false");
  await expect(page.getByRole("menuitem", {name: "Pause room delivery"})).toHaveCount(0);
  await resume.click();
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "controller.acquire")?.arguments)
    .toEqual({binding_id: "bnd_01JWORKER2CLAUDE00000000000", expected_revision: 4});
});

test("until the worker list says otherwise, a byoc-flagged agent's delivery controls wait (review of bf7ecbd9)", async ({page, request}) => {
  // A retained managed worker reads "byoc" before the binding list arrives;
  // a raw delivery fence must not be possible in that window.
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const released = (member: {id: string; control_mode?: string}) => member.id === "mem_worker2" ? {...member, control_mode: "byoc"} : member;
  await request.post(`${mock}/test/snapshot`, {data: {...snapshot, members: snapshot.members.map(released), live: {...snapshot.live, members: snapshot.live.members.map(released)}}});
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const input = route.request().postDataJSON() as {operation_id?: string} | null;
    if (input?.operation_id === "worker.list") await held;
    return route.continue();
  });
  await loadDemo(page);
  const menu = await openMenu(page, "claude-live 6b4ffc41");
  const pause = page.getByRole("menuitem", {name: "Pause room delivery"});
  await expect(pause).toHaveAttribute("aria-disabled", "true");
  await expect(pause).toHaveAttribute("data-tooltip", /not available now/);
  release();
  await expect(page.getByRole("menuitem", {name: "Resume"})).toBeVisible();
  await expect(page.getByRole("menuitem", {name: "Pause room delivery"})).toHaveCount(0);
});

test("a known binding keeps the worker managed while the manager is briefly unavailable (review of bf7ecbd9)", async ({page, request}) => {
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const released = (member: {id: string; control_mode?: string}) => member.id === "mem_worker2" ? {...member, control_mode: "byoc"} : member;
  await request.post(`${mock}/test/snapshot`, {data: {...snapshot, members: snapshot.members.map(released), live: {...snapshot.live, members: snapshot.live.members.map(released)}}});
  await page.clock.install();
  await loadDemo(page);
  const menu = await openMenu(page, "claude-live 6b4ffc41");
  await expect(page.getByRole("menuitem", {name: "Resume"})).toHaveAttribute("aria-disabled", "false");
  // The manager's service goes away; service health is not an event, so the
  // next 30 s safety refresh (AT-94 §2.3) sees none. Pass exactly one.
  await page.route("**/api/v1/services", (route) => route.fulfill({status: 200, contentType: "application/json", body: JSON.stringify({services: []})}));
  await page.clock.runFor(30_000);
  // Still managed: its manager controls show, unavailable while the manager
  // is down; the raw BYOC delivery fence never appears.
  await expect(page.getByRole("menuitem", {name: "Pause", exact: true})).toHaveAttribute("aria-disabled", "true", {timeout: 6000});
  await expect(page.getByRole("menuitem", {name: "Pause room delivery"})).toHaveCount(0);
  await expect(page.getByRole("menuitem", {name: "Resume room delivery"})).toHaveCount(0);
});

test("a byoc agent the complete worker list shows unbound gets its delivery menu", async ({page}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  // Verified unbound once the manager's worker list is complete.
  await expect(page.getByRole("menuitem", {name: "Pause room delivery"})).toHaveAttribute("aria-disabled", "false");
  await expect(page.getByRole("menuitem", {name: "Resume"})).toHaveCount(0);
});

test("a byoc agent gets its delivery menu when no session manager is enabled", async ({page}) => {
  await page.route("**/api/v1/plugins", async (route) => {
    const response = await route.fetch();
    const body = await response.json() as {plugins: Array<{plugin_id: string; enabled: boolean}>};
    return route.fulfill({response, json: {...body, plugins: body.plugins.map((plugin) => plugin.plugin_id === "teamup.session-manager" ? {...plugin, enabled: false} : plugin)}});
  });
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  await expect(page.getByRole("menuitem", {name: "Pause room delivery"})).toHaveAttribute("aria-disabled", "false");
});

test("a paused managed worker resumes from its menu with its exact record", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "claude-live 6b4ffc41");
  const resume = page.getByRole("menuitem", {name: "Resume"});
  await expect(resume).toHaveAttribute("aria-disabled", "false");
  await resume.click();
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "controller.acquire")?.arguments)
    .toEqual({binding_id: "bnd_01JWORKER2CLAUDE00000000000", expected_revision: 4});
});

test("an OpenCode worker's Pause is greyed out and says which apps support it", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "opencode-worker a1b2c3");
  // The menu asks for an inspection to learn the worker's app.
  await expect.poll(async () => (await commands(request)).some((command) => command.operation_id === "worker.inspect")).toBe(true);
  const pause = page.getByRole("menuitem", {name: "Pause"});
  await expect(pause).toHaveAttribute("aria-disabled", "true");
  await pause.click({force: true});
  const dialog = page.getByRole("dialog", {name: "Pause is not available"});
  await expect(dialog).toContainText(/Codex and Claude|Checking/);
});

test("Change model stays open, lists the worker's models and changes its model", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "opencode-worker a1b2c3");
  await page.getByRole("menuitem", {name: "Change model"}).click();
  const dialog = page.getByRole("dialog", {name: "Change opencode-worker a1b2c3's model"});
  await page.waitForTimeout(500);
  await expect(dialog).toBeVisible();
  const model = dialog.getByRole("listbox", {name: "Model"}).getByRole("option", {name: "opencode/big-pickle", exact: true});
  await expect(model).toHaveText("Big Pickle");
  await model.click();
  await expect(model).toHaveAttribute("aria-selected", "true");
  await dialog.getByRole("button", {name: "Change model"}).click();
  await expect(dialog.getByRole("status")).toContainText("Model set to opencode/big-pickle");
  await dialog.getByRole("button", {name: "Close", exact: true}).click();
  await expect(dialog).toHaveCount(0);
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "worker.configure")?.arguments)
    .toMatchObject({binding_id: "bnd_01JWORKER1OPENCODE000000000", expected_revision: 1, model: "opencode/big-pickle"});
});

test("a Pause confirmation still submits after the menu has closed", async ({page, request}) => {
  await loadDemo(page);
  // Resume the paused Claude worker first; once inspected, it can Pause.
  let menu = await openMenu(page, "claude-live 6b4ffc41");
  await page.getByRole("menuitem", {name: "Resume"}).click();
  await expect.poll(async () => (await commands(request)).some((command) => command.operation_id === "controller.acquire")).toBe(true);
  menu = await openMenu(page, "claude-live 6b4ffc41");
  const pause = page.getByRole("menuitem", {name: "Pause", exact: true});
  await expect(pause).toHaveAttribute("aria-disabled", "false");
  await pause.click();
  // The menu is closed now; the confirmation must still act.
  const confirm = page.getByRole("dialog", {name: "Pause claude-live 6b4ffc41?"});
  await page.waitForTimeout(300);
  await confirm.getByRole("button", {name: "Pause", exact: true}).click();
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "controller.pause")?.arguments)
    .toEqual({binding_id: "bnd_01JWORKER2CLAUDE00000000000", expected_revision: 5});
});

test("Edit details renames a member through a dialog", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  await page.getByRole("menuitem", {name: "Edit details"}).click();
  const dialog = page.getByRole("dialog", {name: "Edit Codex 01a0b89d"});
  await dialog.getByRole("textbox", {name: "Name"}).fill("Codex reviewer");
  await dialog.getByRole("button", {name: "Save"}).click();
  await expect(dialog).toHaveCount(0);
  await expect(person(page, "Codex reviewer")).toHaveCount(1);
  expect(await (await request.get(`${mock}/test/last-member-mutation`)).json()).toMatchObject({method: "PATCH", body: {display_name: "Codex reviewer", expected_revision: 1}});
});

test("Remove from room explains, confirms with Cancel focused, and removes", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Reviewer");
  await page.getByRole("menuitem", {name: "Remove from room"}).click();
  const dialog = page.getByRole("dialog", {name: "Remove Reviewer from the room?"});
  await expect(dialog).toContainText("leaves the room for good");
  await expect(dialog.getByRole("button", {name: "Cancel"})).toBeFocused();
  await dialog.getByRole("button", {name: "Remove from room"}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-member-mutation`)).json())?.path).toBe("/api/v1/members/human_peer:dismiss");
});

test("the owner makes an agent a coordinator from its menu", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  await page.getByRole("menuitem", {name: "Make a coordinator"}).click();
  await page.getByRole("dialog", {name: "Make Codex 01a0b89d a coordinator?"}).getByRole("button", {name: "Make coordinator"}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-member-mutation`)).json())?.body?.profile).toBe("coordinator");
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`Settings, Add agent and a managed menu have no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    await loadDemo(page);
    await openMenu(page, "opencode-worker a1b2c3");
    const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
    // An open menu is modal (Base UI's default): Escape closes it, and only then is the page behind it reachable.
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).toHaveCount(0);
    await page.getByRole("button", {name: "Add agent"}).click();
    await expect(page.getByRole("dialog", {name: "Add agent"})).toBeVisible();
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
  });
}

// Owner, 2026-10-14: after an install the server had not restarted for,
// Add agent showed an empty app list and a dead Adopt button. A running
// manager without this Web UI's operations now says why.
async function runningManager(page: Page, restartNeeded: boolean, change: (operations: Array<{id: string; version: number}>) => Array<{id: string; version: number}>) {
  await page.route("**/api/v1/plugins", async (route) => {
    const body = await (await route.fetch()).json() as {plugins: Array<{plugin_id: string; restart_needed: boolean}>};
    for (const plugin of body.plugins) if (plugin.plugin_id === "teamup.session-manager") plugin.restart_needed = restartNeeded;
    await route.fulfill({contentType: "application/json", body: JSON.stringify(body)});
  });
  await page.route("**/api/v1/services", async (route) => {
    const body = await (await route.fetch()).json() as {services: Array<{plugin_id: string; operations: Array<{id: string; version: number}>}>};
    for (const service of body.services) if (service.plugin_id === "teamup.session-manager") service.operations = change(service.operations);
    await route.fulfill({contentType: "application/json", body: JSON.stringify(body)});
  });
}

test("Add agent names a pending server restart instead of an empty app list", async ({page}) => {
  // The live manager at the report: start v2, adopt v3, no conversation list.
  await runningManager(page, true, (operations) => operations.filter((operation) => operation.id !== "worker.enroll-candidates")
    .map((operation) => operation.id === "worker.spawn" ? {...operation, version: 2} : operation.id === "worker.enroll" ? {...operation, version: 3} : operation));
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  const notice = dialog.getByText("Update installed — Restart to apply", {exact: true});
  await expect(notice).toHaveAttribute("title", "An update to managed agents is installed and applies when the session manager restarts.");
  // One line (spec09 rule 5), down to a 320 px phone.
  const lines = async () => notice.evaluate((element) => { const range = document.createRange(); range.selectNodeContents(element); return new Set(Array.from(range.getClientRects()).map((rect) => Math.round(rect.top))).size; });
  expect(await lines()).toBe(1);
  if (page.viewportSize()!.width < 600) { await page.setViewportSize({width: 320, height: 568}); expect(await lines()).toBe(1); }
  await expect(dialog.getByRole("combobox", {name: "App"})).toHaveCount(0);
  await expect(dialog.getByRole("button", {name: "Close"})).toBeFocused();
  await dialog.getByRole("button", {name: "Restart session manager", exact: true}).click();
  await expect(page.getByRole("dialog", {name: "Restart to apply the update?", exact: true})).toBeVisible();
});

test("a version mismatch without a pending restart is one line too", async ({page}) => {
  await runningManager(page, false, (operations) => operations.map((operation) => operation.id === "worker.spawn" ? {...operation, version: 2} : operation));
  await loadDemo(page);
  if (page.viewportSize()!.width < 600) await page.setViewportSize({width: 320, height: 568});
  await page.getByRole("button", {name: "Add agent"}).click();
  const notice = page.getByRole("dialog", {name: "Add agent"}).getByText("Update agents and Web UI.", {exact: true});
  await expect(notice).toHaveAttribute("title", "Managed agents and this Web UI are different versions. Install both from the same Teamup build.");
  expect(await notice.evaluate((element) => { const range = document.createRange(); range.selectNodeContents(element); return new Set(Array.from(range.getClientRects()).map((rect) => Math.round(rect.top))).size; })).toBe(1);
});

test("without the conversation list, Start works and Adopt says why it is off", async ({page}) => {
  await runningManager(page, false, (operations) => operations.filter((operation) => operation.id !== "worker.enroll-candidates"));
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  await expect(dialog.getByRole("combobox", {name: "App"})).toContainText("Claude Code");
  const adopt = dialog.getByRole("button", {name: "Adopt existing"});
  await expect(adopt).toBeDisabled();
  await expect(dialog.locator(".disabled-reason", {has: page.getByRole("button", {name: "Adopt existing"})})).toHaveAttribute("title", "Update agents and Web UI. Managed agents and this Web UI are different versions. Install both from the same Teamup build.");
});

// Owner, 2026-10-14: "I tried to add opencode but model list is empty. The
// start button should be disabled if the config is incomplete, or red
// highlight the problems in the config."
test("an app with no models cannot be chosen to start, and says why", async ({page, request}) => {
  const now = new Date().toISOString();
  await request.post(`${mock}/test/spawn-options`, {data: {observed_at: now, harnesses: [
    {harness_id: "codex", availability_code: "ready", reason: null, model_selection: "catalog", default_model: "gpt-5.6", default_reasoning_effort: "medium", models: [{model: "gpt-5.6", reasoning_efforts: ["low", "medium"]}]},
    {harness_id: "opencode", availability_code: "provider_unavailable", reason: "OpenCode returned no enabled models", model_selection: "catalog", default_model: null, default_reasoning_effort: null, models: []}]}});
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  const opencode = dialog.getByRole("combobox", {name: "App"}).locator("option", {hasText: "OpenCode"});
  await expect(opencode).toHaveJSProperty("disabled", true);
  await expect(opencode).toHaveAttribute("title", "OpenCode returned no enabled models");
  // Adopt keeps the conversation's own model, so OpenCode stays adoptable.
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await expect(dialog.getByRole("combobox", {name: "App"}).locator("option", {hasText: "OpenCode"})).toHaveJSProperty("disabled", false);
});

test("Start stays off until the form is complete and names what is missing", async ({page}) => {
  await loadDemo(page);
  await page.getByRole("button", {name: "Add agent"}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent"});
  const start = dialog.getByRole("button", {name: "Start", exact: true});
  await expect(start).toBeDisabled();
  const startReason = dialog.locator(".disabled-reason", {has: page.getByRole("button", {name: "Start", exact: true})});
  await expect(startReason).toHaveAttribute("title", "Choose an app.");
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Copilot"});
  await expect(startReason).toHaveAttribute("title", "Choose a model.");
  await dialog.getByRole("listbox", {name: "Model"}).getByRole("option", {name: "gpt-5.6", exact: true}).click();
  await expect(start).toBeEnabled();
  const name = dialog.getByRole("textbox", {name: "Name (optional)"});
  await name.fill("n".repeat(129));
  await expect(name).toHaveAttribute("aria-invalid", "true");
  await expect(name).toHaveAttribute("title", "The name is over 128 bytes.");
  // Red while still typing: the focus outline is the error colour too.
  await expect(name).toBeFocused();
  const colours = await name.evaluate((element) => { const style = getComputedStyle(element); return {outline: style.outlineColor, border: style.borderTopColor}; });
  expect(colours.outline).toBe(colours.border);
  await expect(start).toBeDisabled();
  await expect(startReason).toHaveAttribute("title", "The name is over 128 bytes.");
  const box = await dialog.boundingBox();
  await name.fill("Reviewer");
  await expect(name).toHaveAttribute("aria-invalid", "false");
  await expect(start).toBeEnabled();
  expect(Math.abs((await dialog.boundingBox())!.height - box!.height)).toBeLessThanOrEqual(1);
  await dialog.getByRole("button", {name: "Adopt existing"}).click();
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Codex"});
  await expect(dialog.locator(".disabled-reason", {has: page.getByRole("button", {name: "Adopt", exact: true})})).toHaveAttribute("title", "Choose a conversation.");
});
