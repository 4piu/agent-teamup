import {openPaired} from "./auth-helpers";
import {expect, test, type APIRequestContext, type Locator, type Page} from "@playwright/test";
import {readFileSync} from "node:fs";
import {dirname, join} from "node:path";
import {fileURLToPath} from "node:url";

// OpenCode managed worker, T-4 (contract 2026-10-22-opencode-managed-worker-
// contract-claude.md, D4, D5, A1.6; Claude-Tester). The owner adds an OpenCode
// worker: finds a model by typing part of its name, keeps the default effort
// and confirms. The catalog is OpenCode's real one, recorded from the owner's
// sign-in on 2026-10-22 (68 models, two providers, same-named models under
// both). The server end of this flow runs against the real OpenCode in
// acceptance/opencode (C-1 to C-8).
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const catalog = JSON.parse(readFileSync(join(dirname(fileURLToPath(import.meta.url)), "opencode-catalog.json"), "utf8")) as {
  models: Array<{model: string; reasoning_efforts: string[]}>;
};
const other = (id: string) => ({harness_id: id, availability_code: "unverified", reason: "checked at launch", model_selection: "unavailable",
  default_model: null, default_reasoning_effort: null, models: []});

async function addOpenCode(page: Page, request: APIRequestContext) {
  await request.post(`${mock}/test/spawn-options`, {data: {observed_at: new Date().toISOString(), harnesses: [other("claude"), catalog]}});
  await openPaired(page);
  await expect(page.getByRole("status").filter({hasText: "Connected"})).toBeVisible();
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Members", exact: true}).click();
  await page.getByRole("button", {name: "Add agent", exact: true}).click();
  const dialog = page.getByRole("dialog", {name: "Add agent", exact: true});
  await dialog.getByRole("combobox", {name: "App"}).selectOption({label: "OpenCode"});
  await expect(dialog.getByRole("listbox", {name: "Model"})).toBeVisible();
  return dialog;
}
const search = (dialog: Locator) => dialog.getByRole("searchbox", {name: "Search models"});
const list = (dialog: Locator) => dialog.getByRole("listbox", {name: "Model"});
const rows = async (dialog: Locator) => list(dialog).getByRole("option").evaluateAll((options) => options.map((option) => option.getAttribute("aria-label") ?? ""));
const groups = async (dialog: Locator) => list(dialog).getByRole("group").evaluateAll((elements) => elements.map((element) => element.getAttribute("aria-label") ?? ""));
const spawns = async (request: APIRequestContext) =>
  ((await (await request.get(`${mock}/test/room/api/v1/service-commands`)).json()).commands as Array<{operation_id: string; arguments: Record<string, unknown>}>)
    .filter((command) => command.operation_id === "worker.spawn");
const collator = new Intl.Collator("en", {sensitivity: "base", numeric: true});

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  await request.post(`${mock}/test/manager-script`, {data: []});
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("every model is offered, grouped by provider A to Z and by name within each group", async ({page, request}) => {
  const dialog = await addOpenCode(page, request);
  const offered = await rows(dialog);
  expect([...offered].sort()).toEqual(catalog.models.map((entry) => entry.model).sort());
  const providers = await groups(dialog);
  expect(providers).toEqual(["opencode", "opencode-go"]);
  for (const provider of providers) {
    const group = list(dialog).getByRole("group", {name: provider, exact: true});
    const ids = await group.getByRole("option").evaluateAll((options) => options.map((option) => option.getAttribute("aria-label") ?? ""));
    expect(ids.every((id) => id.startsWith(`${provider}/`)), provider).toBe(true);
    const names = await group.getByRole("option").allInnerTexts();
    expect(names, provider).toEqual([...names].sort(collator.compare));
  }
  // A model of the same name from both providers appears under each.
  for (const id of ["opencode/kimi-k3", "opencode-go/kimi-k3"]) await expect(list(dialog).getByRole("option", {name: id, exact: true})).toHaveCount(1);
});

test("typing part of a name narrows the list; no match says so and Clear brings it back", async ({page, request}) => {
  const dialog = await addOpenCode(page, request);
  await search(dialog).fill("kimi");
  await expect.poll(() => rows(dialog)).toEqual(["opencode/kimi-k2.7-code", "opencode/kimi-k3", "opencode-go/kimi-k2.7-code", "opencode-go/kimi-k3"]);
  await search(dialog).fill("KIMI k3");
  await expect.poll(() => rows(dialog)).toEqual(["opencode/kimi-k3", "opencode-go/kimi-k3"]);
  await search(dialog).fill("opencode-go/");
  await expect.poll(async () => (await rows(dialog)).every((id) => id.startsWith("opencode-go/"))).toBe(true);
  await search(dialog).fill("zzzz");
  await expect(dialog.getByText("No model matches “zzzz”.")).toBeVisible();
  await dialog.getByRole("button", {name: "Clear", exact: true}).click();
  await expect(search(dialog)).toHaveValue("");
  await expect.poll(async () => (await rows(dialog)).length).toBe(catalog.models.length);
});

test("the chosen model stays chosen while a search hides it", async ({page, request}) => {
  const dialog = await addOpenCode(page, request);
  await search(dialog).fill("kimi k3");
  const row = list(dialog).getByRole("option", {name: "opencode-go/kimi-k3", exact: true});
  await row.click();
  await expect(row).toHaveAttribute("aria-selected", "true");
  await expect(dialog.getByText(/^Selected: /)).toBeVisible();
  await search(dialog).fill("deepseek");
  await expect(row).toHaveCount(0);
  await expect(dialog.getByText(/^Selected: /)).toBeVisible();
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await expect.poll(async () => (await spawns(request)).length).toBe(1);
  expect((await spawns(request))[0].arguments).toMatchObject({harness_id: "opencode", model: "opencode-go/kimi-k3"});
});

test("effort follows the chosen model, starts on Default, and Default sends no effort", async ({page, request}) => {
  const dialog = await addOpenCode(page, request);
  const effort = dialog.getByRole("combobox", {name: "Effort"});
  const levels = catalog.models.find((entry) => entry.model === "opencode/deepseek-v4.1-flash-free")!.reasoning_efforts;
  await search(dialog).fill("deepseek-v4.1-flash-free");
  await list(dialog).getByRole("option", {name: "opencode/deepseek-v4.1-flash-free", exact: true}).click();
  await expect(effort).toBeVisible();
  await expect(effort).toHaveValue("");
  expect((await effort.locator("option").allInnerTexts()).slice(1)).toEqual(levels);
  expect((await effort.locator("option").first().innerText()).startsWith("Default")).toBe(true);
  // A model with no named levels: no effort control at all.
  await search(dialog).fill("mimo-v2.6-flash-free");
  await list(dialog).getByRole("option", {name: "opencode/mimo-v2.6-flash-free", exact: true}).click();
  await expect(effort).toHaveCount(0);
  // Back to a model with levels: Default again, after a level was chosen before.
  await search(dialog).fill("kimi k3");
  await list(dialog).getByRole("option", {name: "opencode/kimi-k3", exact: true}).click();
  await effort.selectOption("high");
  await list(dialog).getByRole("option", {name: "opencode-go/kimi-k3", exact: true}).click();
  await expect(effort).toHaveValue("");
  const texts = await effort.locator("option").allInnerTexts();
  expect(texts[0]).toMatch(/^Default/);
  expect(texts.slice(1)).toEqual(["max"]);
  await expect(dialog).not.toContainText(/not supported|unsupported/i);
  await dialog.getByRole("button", {name: "Start", exact: true}).click();
  await expect.poll(async () => (await spawns(request)).length).toBe(1);
  const sent = (await spawns(request))[0].arguments;
  expect(sent).toMatchObject({harness_id: "opencode", model: "opencode-go/kimi-k3"});
  expect(sent).not.toHaveProperty("reasoning_effort");
});

test("the dialog uses plain words and only the model list scrolls", async ({page, request}) => {
  const dialog = await addOpenCode(page, request);
  await expect(dialog).not.toContainText(/harness|opencode-service|catalog|unsupported|reasoning_effort|model_selection|availability/i);
  const scroller = list(dialog);
  expect(await scroller.evaluate((element) => element.scrollHeight > element.clientHeight)).toBe(true);
  expect(await dialog.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
  expect((await dialog.boundingBox())!.width).toBeLessThanOrEqual(page.viewportSize()!.width);
  // The list's last row is reachable by scrolling the list itself.
  const last = scroller.getByRole("option").last();
  await last.scrollIntoViewIfNeeded();
  await expect(last).toBeInViewport();
});
