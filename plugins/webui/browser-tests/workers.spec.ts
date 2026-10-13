import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";

// Phase 4 of the Web UI polish plan: the runtime panel organised around
// workers, launch forms in disclosures, and the inline dismiss confirmation.
const mock = "http://127.0.0.1:4179";

async function openWorkers(page: Page) {
  await page.goto("./#test-secret");
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await page.getByRole("button", {name: "Runtime / Workers"}).click();
  const panel = page.getByRole("dialog", {name: "Runtime and workers"});
  await expect(panel.locator(".worker-card").first()).toBeVisible();
  return panel;
}
const card = (panel: ReturnType<Page["locator"]>, name: string) => panel.getByRole("article", {name});

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("each agent has one card: its state as chips, its actions, and internals under Diagnostics", async ({page}) => {
  const panel = await openWorkers(page);
  const working = card(panel, "opencode-worker a1b2c3");
  await expect(working.locator(".runtime-chip")).toHaveText(["Binding: managed", "Pause: none", "Turn: working", "Provider: ready"]);
  await expect(working.locator(".binding-id")).toContainText("bnd_01JWORKER1OPENCODE000000000 · revision 1");
  await expect(working.getByRole("button", {name: "Inspect binding"})).toBeVisible();
  // Per-binding fields are filled in, not shown.
  await expect(working.getByRole("textbox", {name: "Binding ID"})).toHaveCount(0);
  await expect(working.getByText("Controller", {exact: true})).toBeHidden();
  await working.getByText("Diagnostics", {exact: true}).click();
  await expect(working.getByText("Controller", {exact: true})).toBeVisible();
  // BYOC agents are listed without controls.
  await expect(panel.locator(".worker-card.uncorrelated").filter({hasText: "Claude 98d7fe32"})).toContainText("Not correlated to a manager binding.");
});

test("each card shows room presence and activity apart from the manager facts, and follows live updates", async ({page, request}) => {
  const panel = await openWorkers(page);
  const offline = card(panel, "claude-live 6b4ffc41");
  await expect(offline.locator(".room-status")).toContainText("Presence");
  await expect(offline.locator(".room-status dd").first()).toHaveText(/^Offline · last online /);
  await expect(offline.locator(".room-status dd").nth(1)).toHaveText("Last seen Idle");
  await expect(offline.locator(".runtime-chip").filter({hasText: "Turn:"})).toHaveText("Turn: idle");
  // A live change arrives while the modal panel is open.
  const room = await (await request.get(`${mock}/test/snapshot`)).json();
  const busy = (member: {id: string}) => member.id === "mem_worker1" ? {...member, activity: {status: "waiting", reason: null, observed_at: "2026-10-12T12:05:00Z", historical: false}} : member;
  await request.post(`${mock}/test/snapshot`, {data: {...room, through_sequence: room.through_sequence + 1, members: room.members.map(busy), live: {...room.live, members: room.live.members.map(busy)}}});
  await expect(card(panel, "opencode-worker a1b2c3").locator(".room-status dd").nth(1)).toHaveText("Waiting");
});

test("an OpenCode binding offers no Pause after inspection, and the outcome shows on its card", async ({page}) => {
  const panel = await openWorkers(page);
  const working = card(panel, "opencode-worker a1b2c3");
  await expect(working.getByText("Inspect this binding to check whether Pause is supported.")).toBeVisible();
  await working.getByRole("button", {name: "Inspect binding"}).click();
  await expect(working.getByRole("status")).toContainText("Last action: Inspect binding · succeeded");
  await expect(working.getByRole("button", {name: "Pause worker"})).toHaveCount(0);
  await working.getByText("Diagnostics", {exact: true}).click();
  await expect(working.getByText("opencode-service")).toBeVisible();
});

test("a keyboard user keeps their place when a card action disables its form while busy", async ({page}) => {
  const panel = await openWorkers(page);
  const working = card(panel, "opencode-worker a1b2c3");
  const inspect = working.getByRole("button", {name: "Inspect binding"});
  await inspect.focus();
  await page.keyboard.press("Enter");
  await expect(working.getByRole("status")).toContainText("Inspect binding · succeeded");
  // Focus never fell out of the dialog, and returns to the control used.
  await expect(inspect).toBeFocused();
  await page.keyboard.press("Tab");
  expect(await panel.evaluate((element) => element.contains(document.activeElement))).toBe(true);
});

test("a paused Claude worker resumes from its card with its exact binding and revision", async ({page, request}) => {
  const panel = await openWorkers(page);
  const paused = card(panel, "claude-live 6b4ffc41");
  await expect(paused.getByText(/^Paused — wake-ups are paused/)).toBeVisible();
  page.once("dialog", (dialog) => void dialog.accept());
  await paused.getByRole("button", {name: "Resume worker"}).click();
  await expect(paused.locator(".runtime-chip").filter({hasText: "Pause:"})).toHaveText("Pause: none");
  await expect(paused.getByRole("button", {name: "Resume worker"})).toHaveCount(0);
  const commands = (await (await request.get(`${mock}/test-launch/api/v1/service-commands`)).json()).commands as Array<{operation_id: string; arguments: unknown}>;
  expect(commands.find((command) => command.operation_id === "controller.acquire")?.arguments).toEqual({binding_id: "bnd_01JWORKER2CLAUDE00000000000", expected_revision: 4});
});

test("Spawn worker sits in a disclosure with its launch choices beside it", async ({page}) => {
  const panel = await openWorkers(page);
  await expect(panel.getByRole("button", {name: "Spawn worker"})).toBeHidden();
  const spawn = panel.locator("details").filter({has: page.locator("summary", {hasText: /^Spawn worker$/})});
  await spawn.locator("summary").click();
  await spawn.getByRole("button", {name: "Load worker launch choices"}).click();
  const harness = spawn.getByRole("combobox", {name: "Harness"});
  await expect(harness.locator("option")).toHaveCount(5);
  await harness.selectOption("claude");
  await expect(spawn.getByRole("combobox", {name: "Model"})).toBeVisible();
  await expect(spawn.getByRole("button", {name: "Spawn worker"})).toBeEnabled();
});

test("dismissal is confirmed inline: focus goes to Cancel and back to the opener", async ({page}) => {
  await page.goto("./#test-secret");
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  await page.getByRole("button", {name: "Room admin"}).click();
  const admin = page.locator("details.admin-card").filter({hasText: "opencode-worker a1b2c3 · agent"});
  await admin.locator("summary").click();
  const opener = admin.getByRole("button", {name: "Dismiss from room…"});
  await opener.click();
  const confirmation = admin.getByRole("group", {name: "Dismiss opencode-worker a1b2c3?"});
  await expect(confirmation.getByRole("button", {name: "Cancel"})).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(confirmation.getByRole("button", {name: "Dismiss permanently"})).toBeFocused();
  await confirmation.getByRole("button", {name: "Cancel"}).click();
  await expect(opener).toBeFocused();
});

for (const size of [{width: 1440, height: 900}, {width: 850, height: 900}, {width: 833, height: 700}, {width: 390, height: 844}, {width: 320, height: 568}, {width: 640, height: 360}]) {
  test(`the worker panel does not overflow at ${size.width}×${size.height} with everything open`, async ({page}) => {
    await page.setViewportSize(size);
    const panel = await openWorkers(page);
    for (const summary of await panel.locator("summary").all()) await summary.click();
    expect(await panel.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`the open worker panel has no axe violations in the ${colorScheme} theme`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    const panel = await openWorkers(page);
    await card(panel, "opencode-worker a1b2c3").getByRole("button", {name: "Inspect binding"}).click();
    await expect(card(panel, "opencode-worker a1b2c3").getByRole("status")).toContainText("succeeded");
    for (const summary of await panel.locator("summary").all()) await summary.click();
    const results = await new AxeBuilder({page}).include(".details-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    expect(results.violations).toEqual([]);
  });
}
