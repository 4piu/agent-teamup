import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type APIRequestContext, type Locator, type Page} from "@playwright/test";

// Add agent and Change model show how a request ended (owner,
// msg_54nzdjcnndjve552wzbkgbn2xw). Decision: drive the real dialogs against
// a scripted session manager and count the commands it received. Serves:
// proof that a sent operation cannot be changed or repeated, which unit
// renders of each state cannot show. Evidence: Codex-PM's review of
// 09f05835 found controls that still changed a pending entry. Alternative:
// unit tests only, which prove the state, not the browser's actual inputs.
// Cost: four test hooks in the mock manager; Chromium only.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
type Step = {operation_id: string; state?: string; terminal_code?: string; terminal_summary?: string; hold?: boolean; lose?: boolean};

async function load(page: Page) {
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}
const script = (request: APIRequestContext, steps: Step[]) => request.post(`${mock}/test/manager-script`, {data: steps});
const commands = async (request: APIRequestContext, operation: string) =>
  ((await (await request.get(`${mock}/test/room/api/v1/service-commands`)).json()).commands as Array<{command_id: string; operation_id: string; arguments: Record<string, unknown>}>)
    .filter((command) => command.operation_id === operation);

async function addAgent(page: Page) {
  await page.getByRole("button", {name: "Add agent", exact: true}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent", exact: true});
  const app = dialog.getByRole("combobox", {name: "App"});
  await expect(app.locator("option", {hasText: "Claude Code"})).toHaveCount(1);
  return dialog;
}
async function start(dialog: Locator, name: string) {
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "Claude Code"});
  await dialog.getByRole("textbox", {name: "Name (optional)"}).fill(name);
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
}
// The model picker (OpenCode D4): a search box over a list of options.
const pickerSearch = (dialog: Locator) => dialog.getByRole("searchbox", {name: "Search models"});
const pickerOptions = (dialog: Locator) => dialog.getByRole("listbox", {name: "Model"}).getByRole("option");
const chosenModel = async (dialog: Locator) => (await pickerOptions(dialog).evaluateAll((options) =>
  options.filter((option) => option.getAttribute("aria-selected") === "true").map((option) => option.getAttribute("aria-label") ?? option.textContent))).join(",");
/** Every control that defines the operation; Close stays outside them. */
const entry = (dialog: Locator) => [
  dialog.getByRole("button", {name: "Start new", exact: true}), dialog.getByRole("button", {name: "Adopt existing", exact: true}),
  dialog.getByRole("combobox", {name: "App"}), pickerSearch(dialog), pickerOptions(dialog).first(), pickerOptions(dialog).last(),
  dialog.getByRole("combobox", {name: "Effort"}),
  dialog.getByRole("textbox", {name: "Name (optional)"}), dialog.getByRole("textbox", {name: "Description (optional)"})];
async function expectFrozen(dialog: Locator) {
  for (const control of entry(dialog)) await expect(control).toBeDisabled();
  for (const option of await pickerOptions(dialog).all()) await expect(option).toBeDisabled();
  await expect(dialog.getByRole("button", {name: "Close", exact: true})).toBeEnabled();
  await expect(dialog.getByRole("button", {name: "Cancel", exact: true})).toHaveCount(0);
  await expect(dialog.getByRole("button", {name: "Add another", exact: true})).toHaveCount(0);
  // Close only (contract D4): no inert Start or Adopt is offered.
  for (const primary of ["Start", "Adopt"]) await expect(dialog.getByRole("button", {name: primary, exact: true})).toHaveCount(0);
}
/** Tries to change the frozen entry the way a person would; nothing may move. */
const spawnPosts = async (request: APIRequestContext) =>
  ((await (await request.get(`${mock}/test/manager-posts`)).json()).posts as Array<{operation_id: string}>).filter((post) => post.operation_id === "worker.spawn").length;
async function tryToChange(page: Page, dialog: Locator, request: APIRequestContext) {
  const counts = async () => ({posts: await spawnPosts(request), commands: (await commands(request, "worker.spawn")).length});
  const sentBefore = await counts();
  const controls = {app: dialog.getByRole("combobox", {name: "App"}), model: pickerSearch(dialog),
    effort: dialog.getByRole("combobox", {name: "Effort"}), name: dialog.getByRole("textbox", {name: "Name (optional)"}),
    description: dialog.getByRole("textbox", {name: "Description (optional)"})};
  const values = async () => ({app: await controls.app.inputValue(), model: await chosenModel(dialog), search: await controls.model.inputValue(), effort: await controls.effort.inputValue(),
    name: await controls.name.inputValue(), description: await controls.description.inputValue(),
    mode: await dialog.getByRole("button", {name: "Start new", exact: true}).getAttribute("aria-pressed")});
  const before = await values();
  // A real pointer and keyboard attempt on every operation-defining control.
  await dialog.getByRole("button", {name: "Adopt existing", exact: true}).click({force: true});
  // A pointer attempt on a model row other than the chosen one.
  await pickerOptions(dialog).last().click({force: true});
  for (const select of [controls.app, controls.effort]) {
    await select.click({force: true});
    await page.keyboard.press("ArrowDown");
    // A frozen select cannot take focus either, so the arrow changes nothing.
    expect(await select.evaluate((element: HTMLSelectElement) => { element.focus(); return document.activeElement === element; })).toBe(false);
  }
  for (const field of [controls.model, controls.name, controls.description]) {
    await field.click({force: true});
    await page.keyboard.type("changed");
    // A frozen field cannot take focus, so no keystroke reaches it.
    expect(await field.evaluate((input: HTMLInputElement) => { input.focus(); return document.activeElement === input; })).toBe(false);
  }
  // The React guard: a programmatic submit of the frozen form sends nothing.
  // (Not a field-Enter path: a frozen field cannot take focus at all.)
  await dialog.locator("form").evaluate((form: HTMLFormElement) => form.requestSubmit());
  await page.waitForTimeout(300);
  expect(await values()).toEqual(before);
  expect(before.mode).toBe("true");
  expect(await counts()).toEqual(sentBefore);
}
/** The keyboard route a person has: Enter on Close closes the dialog and admits nothing. */
async function closeWithEnter(page: Page, dialog: Locator, request: APIRequestContext, spawns: number) {
  const posts = await spawnPosts(request);
  await dialog.getByRole("button", {name: "Close", exact: true}).focus();
  await page.keyboard.press("Enter");
  await expect(dialog).toHaveCount(0);
  await page.waitForTimeout(300);
  expect(await commands(request, "worker.spawn")).toHaveLength(spawns);
  expect(await spawnPosts(request)).toBe(posts);
}

/** The one result line, found the same way in every phase, with its role. */
async function expectResult(dialog: Locator, role: "alert" | "status", text: string, kind?: RegExp) {
  const line = dialog.locator(".dialog-result");
  await expect(line).toHaveText(text);
  await expect(line).toHaveAttribute("role", role);
  if (kind) await expect(line).toHaveClass(kind);
}
const added = "Added. It appears in People when it joins the room.";

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await script(request, []);
});
test.afterAll(async ({request}) => { await script(request, []); await request.post(`${mock}/test/reset`); });

test("a delayed admission freezes every control from Submit and sends one command", async ({page, request}) => {
  await script(request, [{operation_id: "worker.spawn", hold: true}]);
  await load(page);
  const dialog = await addAgent(page);
  await start(dialog, "first agent");
  await expect.poll(async () => (await (await request.get(`${mock}/test/held-commands`)).json()).held).toBe(1);
  await expectFrozen(dialog);
  await tryToChange(page, dialog, request);
  await request.post(`${mock}/test/release-held-command`);
  await expectResult(dialog, "status", added, /result-success/);
  const spawns = await commands(request, "worker.spawn");
  expect(spawns).toHaveLength(1);
  expect(spawns[0].arguments).toMatchObject({harness_id: "claude", display_name: "first agent"});
  await closeWithEnter(page, dialog, request, 1);
});

test("a success stays frozen until Add another, which sends nothing and starts a fresh entry", async ({page, request}) => {
  await load(page);
  const dialog = await addAgent(page);
  await start(dialog, "one");
  await expectResult(dialog, "status", added, /result-success/);
  for (const control of entry(dialog)) await expect(control).toBeDisabled();
  await expect(dialog.getByRole("button", {name: "Close", exact: true})).toBeEnabled();
  await dialog.getByRole("button", {name: "Add another", exact: true}).click();
  await expect(dialog.locator(".dialog-result")).toHaveCount(0);
  const name = dialog.getByRole("textbox", {name: "Name (optional)"});
  await expect(name).toBeFocused();
  await expect(name).toHaveValue("");
  await expect(dialog.getByRole("combobox", {name: "App"})).toHaveValue("claude");
  for (const control of [dialog.getByRole("combobox", {name: "App"}), name, dialog.getByRole("button", {name: "Start new", exact: true})]) await expect(control).toBeEnabled();
  await page.waitForTimeout(500);
  expect(await commands(request, "worker.spawn")).toHaveLength(1);
  await expect(dialog.getByRole("button", {name: "Cancel", exact: true})).toBeVisible();
  await name.fill("two");
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await expectResult(dialog, "status", added, /result-success/);
  const spawns = await commands(request, "worker.spawn");
  expect(spawns.map((command) => command.arguments.display_name)).toEqual(["one", "two"]);
});

test("a failure is red, unlocks the entry, and the next Start sends exactly one new command", async ({page, request}) => {
  await script(request, [{operation_id: "worker.spawn", state: "failed", terminal_code: "spawn_failed", terminal_summary: "Claude Code is not installed"}]);
  await load(page);
  const dialog = await addAgent(page);
  await start(dialog, "first");
  await expectResult(dialog, "alert", "Could not add it: Claude Code is not installed.", /result-failure/);
  for (const control of [dialog.getByRole("combobox", {name: "App"}), dialog.getByRole("textbox", {name: "Name (optional)"}),
    dialog.getByRole("button", {name: "Start new", exact: true})]) await expect(control).toBeEnabled();
  await expect(dialog.getByRole("button", {name: "Close", exact: true})).toBeVisible();
  await dialog.getByRole("textbox", {name: "Name (optional)"}).fill("second");
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await expectResult(dialog, "status", added, /result-success/);
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  expect((await commands(request, "worker.spawn")).map((command) => command.arguments.display_name)).toEqual(["first", "second"]);
});

test("dismissing a failure sends nothing and keeps the entry; the next Start sends one command", async ({page, request}) => {
  await script(request, [{operation_id: "worker.spawn", state: "failed", terminal_summary: "Claude Code is not installed"}]);
  await load(page);
  const dialog = await addAgent(page);
  await dialog.getByRole("textbox", {name: "Description (optional)"}).fill("kept description");
  await start(dialog, "kept name");
  await expectResult(dialog, "alert", "Could not add it: Claude Code is not installed.", /result-failure/);
  await dialog.getByRole("button", {name: "Dismiss error", exact: true}).click();
  await expect(dialog.locator(".dialog-result")).toHaveCount(0);
  await page.waitForTimeout(500);
  expect(await commands(request, "worker.spawn")).toHaveLength(1);
  // No spawn POST between the dismiss and the next explicit Start.
  expect(await spawnPosts(request)).toBe(1);
  const name = dialog.getByRole("textbox", {name: "Name (optional)"});
  await expect(name).toBeEnabled();
  await expect(name).toHaveValue("kept name");
  await expect(dialog.getByRole("textbox", {name: "Description (optional)"})).toHaveValue("kept description");
  await expect(dialog.getByRole("combobox", {name: "App"})).toHaveValue("claude");
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await expectResult(dialog, "status", added, /result-success/);
  expect((await commands(request, "worker.spawn")).map((command) => command.arguments.display_name)).toEqual(["kept name", "kept name"]);
  expect(await spawnPosts(request)).toBe(2);
});

test("a pending add stays frozen until it ends, with no duplicate", async ({page, request}) => {
  await script(request, [{operation_id: "worker.spawn", state: "dispatched"}]);
  await load(page);
  const dialog = await addAgent(page);
  await start(dialog, "pending");
  await expectResult(dialog, "status", "Adding…");
  await expectFrozen(dialog);
  await tryToChange(page, dialog, request);
  const [spawn] = await commands(request, "worker.spawn");
  await request.post(`${mock}/test/finish-command`, {data: {command_id: spawn.command_id, state: "succeeded", result: {}}});
  await expectResult(dialog, "status", added, /result-success/);
  expect(await commands(request, "worker.spawn")).toHaveLength(1);
  await closeWithEnter(page, dialog, request, 1);
});

test("an unknown outcome stays frozen in amber, with no Add another and no duplicate", async ({page, request}) => {
  await script(request, [{operation_id: "worker.spawn", state: "outcome_unknown"}]);
  await load(page);
  const dialog = await addAgent(page);
  await start(dialog, "unknown");
  await expectResult(dialog, "alert", "The result is unknown; check People and Settings › Diagnostics before trying again.", /result-unknown/);
  // The only reason the form is frozen cannot be dismissed (contract D5).
  await expect(dialog.getByRole("button", {name: "Dismiss error", exact: true})).toHaveCount(0);
  await expectFrozen(dialog);
  await tryToChange(page, dialog, request);
  await page.waitForTimeout(500);
  expect(await commands(request, "worker.spawn")).toHaveLength(1);
  await closeWithEnter(page, dialog, request, 1);
});

test("a lost admission response stays frozen and sends nothing more", async ({page, request}) => {
  await script(request, [{operation_id: "worker.spawn", lose: true}]);
  await load(page);
  // Browser-side evidence that the injected reply was unusable.
  const failed: string[] = [];
  page.on("requestfailed", (failure) => { if (failure.url().endsWith("/services/svc_manager/commands")) failed.push(failure.failure()?.errorText ?? "failed"); });
  const dialog = await addAgent(page);
  await start(dialog, "lost");
  await expectResult(dialog, "alert", "The add may have started; check People and Settings › Diagnostics before trying again.", /result-unknown/);
  await expect(dialog.getByRole("button", {name: "Dismiss error", exact: true})).toHaveCount(0);
  await expectFrozen(dialog);
  await tryToChange(page, dialog, request);
  await page.waitForTimeout(500);
  // What reached the server: exactly one spawn POST, whose reply was cut
  // off after it started, and exactly one command. A repeat fails here and
  // is kept for diagnosis rather than allowed.
  const posts = ((await (await request.get(`${mock}/test/manager-posts`)).json()).posts as
    Array<{operation_id: string; idempotency_key: string | null; command_id: string | null; reply: string | null}>).filter((post) => post.operation_id === "worker.spawn");
  test.info().annotations.push({type: "spawn POSTs received", description: JSON.stringify(posts)}, {type: "browser request failures", description: JSON.stringify(failed)});
  expect(posts).toHaveLength(1);
  expect(posts[0]).toMatchObject({reply: "truncated"});
  expect(posts[0].idempotency_key).toBeTruthy();
  expect(posts[0].command_id).toBeTruthy();
  expect(failed.length).toBeGreaterThanOrEqual(1);
  expect(await commands(request, "worker.spawn")).toHaveLength(1);
  await closeWithEnter(page, dialog, request, 1);
});

// Change model.
const person = (page: Page, name: string) => page.locator("#roster-panel .person").filter({hasText: name});
async function changeModel(page: Page) {
  await person(page, "opencode-worker a1b2c3").getByRole("button", {name: "Actions for opencode-worker a1b2c3"}).click();
  await page.getByRole("menuitem", {name: "Change model"}).click();
  return page.getByRole("dialog", {name: "Change opencode-worker a1b2c3's model"});
}

test("a known model list is reused until an explicit failed refresh", async ({page, request}) => {
  await load(page);
  let dialog = await changeModel(page);
  await expect(pickerOptions(dialog).filter({hasText: "Big Pickle"})).toHaveCount(1);
  await dialog.getByRole("button", {name: "Cancel", exact: true}).click();
  const before = (await commands(request, "worker.configure-options")).length;
  await script(request, [{operation_id: "worker.configure-options", state: "failed", terminal_code: "unsupported_operation", terminal_summary: "this worker's app cannot change models"}]);
  dialog = await changeModel(page);
  await expect(dialog.getByRole("listbox", {name: "Model"})).toBeVisible();
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  expect(await commands(request, "worker.configure-options")).toHaveLength(before);
  await dialog.getByRole("button", {name: "Refresh model list", exact: true}).click();
  await expect(dialog.getByRole("alert")).toContainText("Could not load the model list: this worker's app cannot change models");
  await expect(pickerOptions(dialog).filter({hasText: "Big Pickle"})).toHaveCount(1);
  expect(await commands(request, "worker.configure-options")).toHaveLength(before + 1);
});

test("Try again sends a new model-list request; dismissing sends nothing", async ({page, request}) => {
  await script(request, [{operation_id: "worker.configure-options", state: "outcome_unknown"}, {operation_id: "worker.configure-options", state: "failed", terminal_summary: "offline"}]);
  await load(page);
  const dialog = await changeModel(page);
  await expect(dialog.getByRole("alert")).toContainText("The model list result is unknown.");
  const reads = (await commands(request, "worker.configure-options")).length;
  await dialog.getByRole("button", {name: "Try again", exact: true}).click();
  await expect(dialog.getByRole("alert")).toContainText("Could not load the model list: offline");
  expect(await commands(request, "worker.configure-options")).toHaveLength(reads + 1);
  await dialog.getByRole("button", {name: "Dismiss model list error", exact: true}).click();
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  await page.waitForTimeout(800);
  expect(await commands(request, "worker.configure-options")).toHaveLength(reads + 1);
  const model = dialog.getByRole("textbox", {name: "Model"});
  await model.fill("opencode/other");
  await expect(model).toHaveValue("opencode/other");
});

test("a dismissed local model-list error returns for the next identical failed attempt", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "one project captures both required narrow widths");
  let configureAttempts = 0, failedAttempts = 0;
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const body = route.request().postDataJSON() as {operation_id?: string} | null;
    if (body?.operation_id !== "worker.configure-options") return route.continue();
    if (++configureAttempts === 1) return route.continue();
    failedAttempts++;
    return route.fulfill({status: 503, contentType: "application/json", headers: {"X-Teamup-Proxy-Admission": "not-sent"}, body: JSON.stringify({error: {message: "catalog unavailable"}})});
  });
  await load(page);
  const dialog = await changeModel(page);
  const model = pickerSearch(dialog);
  await expect(pickerOptions(dialog).filter({hasText: "Big Pickle"})).toHaveCount(1);
  await dialog.getByRole("button", {name: "Refresh model list", exact: true}).click();
  const alert = dialog.getByRole("alert");
  await expect(alert).toContainText("Could not load the model list:");
  const firstError = await alert.locator("p").innerText();
  await expect(model).toBeEnabled();

  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({colorScheme});
    for (const width of [390, 320]) {
      await page.setViewportSize({width, height: 760});
      const retry = await alert.getByRole("button", {name: "Try again", exact: true}).boundingBox();
      const dismiss = await alert.getByRole("button", {name: "Dismiss model list error", exact: true}).boundingBox();
      expect(retry && dismiss, `${colorScheme} ${width}px`).toBeTruthy();
      expect(Math.abs((retry!.y + retry!.height / 2) - (dismiss!.y + dismiss!.height / 2)), `${colorScheme} ${width}px`).toBeLessThan(4);
      expect((await new AxeBuilder({page}).include(".ui-dialog").analyze()).violations).toEqual([]);
      await dialog.screenshot({path: testInfo.outputPath(`model-local-error-${colorScheme}-${width}.png`)});
    }
  }

  await alert.getByRole("button", {name: "Dismiss model list error", exact: true}).click();
  await expect(alert).toHaveCount(0);
  expect(failedAttempts).toBe(1);
  await expect(pickerOptions(dialog).filter({hasText: "Big Pickle"})).toHaveCount(1);
  await dialog.getByRole("button", {name: "Refresh model list", exact: true}).click();
  await expect(dialog.getByRole("alert").locator("p")).toHaveText(firstError);
  expect(failedAttempts).toBe(2);
});

test("the model-list Try again and dismiss stay on one row at 390 and 320px", async ({page, request}) => {
  await script(request, [{operation_id: "worker.configure-options", state: "failed", terminal_summary: "this worker's app cannot change models"}]);
  await page.setViewportSize({width: 390, height: 760});
  await load(page);
  const dialog = await changeModel(page);
  await expect(dialog.getByRole("alert")).toContainText("Could not load the model list");
  for (const width of [390, 320]) {
    await page.setViewportSize({width, height: 760});
    const retry = await dialog.getByRole("button", {name: "Try again", exact: true}).boundingBox();
    const dismiss = await dialog.getByRole("button", {name: "Dismiss model list error", exact: true}).boundingBox();
    const reason = await dialog.getByRole("alert").locator("p").boundingBox();
    expect(retry && dismiss && reason, `${width}px`).toBeTruthy();
    // One row box: the two controls' vertical centres line up.
    expect(Math.abs((retry!.y + retry!.height / 2) - (dismiss!.y + dismiss!.height / 2)), `${width}px`).toBeLessThan(4);
    expect(dismiss!.x, `${width}px`).toBeGreaterThan(retry!.x);
    // The reason is not clipped.
    expect(await dialog.getByRole("alert").locator("p").evaluate((p) => p.scrollWidth <= p.clientWidth + 1), `${width}px`).toBe(true);
  }
});

// Screenshots for the independent review: each result state in both
// themes, at the project's width and at 320 px.
for (const colorScheme of ["light", "dark"] as const) {
  for (const width of [undefined, 320] as const) {
    test(`result states in ${colorScheme}${width ? ` at ${width}px` : ""} pass axe and are captured`, async ({page, request}, testInfo) => {
      test.skip(width === 320 && testInfo.project.name !== "phone", "320 px is captured once, in the phone project");
      await page.emulateMedia({colorScheme});
      if (width) await page.setViewportSize({width, height: 760});
      const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
      const shoot = async (dialog: Locator, name: string) => {
        expect((await new AxeBuilder({page}).include(".ui-dialog").withTags(tags).analyze()).violations, name).toEqual([]);
        await dialog.screenshot({path: testInfo.outputPath(`${name}-${colorScheme}-${width ?? testInfo.project.name}.png`)});
        // The whole viewport too, so edge pixels around the dialog can be traced.
        await page.screenshot({path: testInfo.outputPath(`${name}-${colorScheme}-${width ?? testInfo.project.name}-full.png`)});
      };
      await script(request, [
        {operation_id: "worker.spawn", state: "failed", terminal_summary: "Claude Code is not installed"},
        {operation_id: "worker.spawn", state: "outcome_unknown"},
        {operation_id: "worker.configure-options", state: "failed", terminal_summary: "this worker's app cannot change models"}]);
      await load(page);
      let dialog = await addAgent(page);
      await start(dialog, "A long agent name that needs to fit inside the dialog without overflowing");
      await expectResult(dialog, "alert", "Could not add it: Claude Code is not installed.", /result-failure/);
      await shoot(dialog, "add-failed");
      await dialog.getByRole("button", {name: "Start", exact: true}).click();
      await expectResult(dialog, "alert", "The result is unknown; check People and Settings › Diagnostics before trying again.", /result-unknown/);
      await shoot(dialog, "add-unknown");
      await dialog.getByRole("button", {name: "Close", exact: true}).click();
      dialog = await addAgent(page);
      await start(dialog, "Reviewer");
      await expectResult(dialog, "status", added, /result-success/);
      await shoot(dialog, "add-succeeded");
      await dialog.getByRole("button", {name: "Close", exact: true}).click();
      if (page.viewportSize()!.width < 600 && !(await page.locator("#roster-panel").isVisible())) await page.getByRole("button", {name: "Members", exact: true}).click();
      dialog = await changeModel(page);
      await expect(dialog.getByRole("alert")).toContainText("Could not load the model list");
      await shoot(dialog, "model-failed");
    });
  }
}
