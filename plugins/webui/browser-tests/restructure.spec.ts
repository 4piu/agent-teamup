import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Page} from "@playwright/test";

// The restructure the owner approved (2026-10-13): no Room admin or
// Runtime / Workers drawers. Channel settings live in Channel details;
// person settings and worker controls in each person's menu; Add agent in
// the People header; plugins in Settings, with internals under Diagnostics.
const mock = "http://127.0.0.1:4179";

async function loadDemo(page: Page) {
  await page.goto("./#test-secret");
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
}
const person = (page: Page, name: string) => page.locator("#roster-panel .person").filter({hasText: name});
async function openMenu(page: Page, name: string) {
  await person(page, name).getByRole("button", {name: `Actions for ${name}`}).click();
  return person(page, name).locator(".member-action-row");
}
const commands = async (request: import("@playwright/test").APIRequestContext) =>
  (await (await request.get(`${mock}/test-launch/api/v1/service-commands`)).json()).commands as Array<{operation_id: string; arguments: Record<string, unknown>}>;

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

test("a paused managed worker resumes from its menu with its exact record", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "claude-live 6b4ffc41");
  const resume = menu.getByRole("button", {name: "Resume"});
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
  const pause = menu.getByRole("button", {name: "Pause"});
  await expect(pause).toHaveAttribute("aria-disabled", "true");
  await pause.click({force: true});
  const dialog = page.getByRole("dialog", {name: "Pause is not available"});
  await expect(dialog).toContainText(/Codex and Claude|Checking/);
});

test("Change model stays open, lists the worker's models and changes its model", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "opencode-worker a1b2c3");
  await menu.getByRole("button", {name: "Change model"}).click();
  const dialog = page.getByRole("dialog", {name: "Change opencode-worker a1b2c3's model"});
  await page.waitForTimeout(500);
  await expect(dialog).toBeVisible();
  const model = dialog.getByRole("combobox", {name: "Model"});
  await expect(model.locator("option", {hasText: "Big Pickle"})).toHaveCount(1);
  await model.selectOption({label: "Big Pickle"});
  await dialog.getByRole("button", {name: "Change model"}).click();
  await expect(dialog).toHaveCount(0);
  await expect.poll(async () => (await commands(request)).find((command) => command.operation_id === "worker.configure")?.arguments)
    .toMatchObject({binding_id: "bnd_01JWORKER1OPENCODE000000000", expected_revision: 1, model: "opencode/big-pickle"});
});

test("a Pause confirmation still submits after the menu has closed", async ({page, request}) => {
  await loadDemo(page);
  // Resume the paused Claude worker first; once inspected, it can Pause.
  let menu = await openMenu(page, "claude-live 6b4ffc41");
  await menu.getByRole("button", {name: "Resume"}).click();
  await expect.poll(async () => (await commands(request)).some((command) => command.operation_id === "controller.acquire")).toBe(true);
  menu = await openMenu(page, "claude-live 6b4ffc41");
  const pause = menu.getByRole("button", {name: "Pause", exact: true});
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
  await menu.getByRole("button", {name: "Edit details"}).click();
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
  await menu.getByRole("button", {name: "Remove from room"}).click();
  const dialog = page.getByRole("dialog", {name: "Remove Reviewer from the room?"});
  await expect(dialog).toContainText("leaves the room for good");
  await expect(dialog.getByRole("button", {name: "Cancel"})).toBeFocused();
  await dialog.getByRole("button", {name: "Remove from room"}).click();
  await expect.poll(async () => (await (await request.get(`${mock}/test/last-member-mutation`)).json())?.path).toBe("/api/v1/members/human_peer:dismiss");
});

test("the owner makes an agent a coordinator from its menu", async ({page, request}) => {
  await loadDemo(page);
  const menu = await openMenu(page, "Codex 01a0b89d");
  await menu.getByRole("button", {name: "Make a coordinator"}).click();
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
    await page.getByRole("button", {name: "Add agent"}).click();
    await expect(page.getByRole("dialog", {name: "Add agent"})).toBeVisible();
    expect((await new AxeBuilder({page}).withTags(tags).analyze()).violations).toEqual([]);
  });
}
