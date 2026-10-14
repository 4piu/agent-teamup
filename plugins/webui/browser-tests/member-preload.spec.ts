import {expect, test, type APIRequestContext, type Page} from "@playwright/test";

const mock = "http://127.0.0.1:4179";
const worker = "claude-live 6b4ffc41";
const commands = async (request: APIRequestContext) =>
  (await (await request.get(`${mock}/test-launch/api/v1/service-commands`)).json()).commands as Array<{operation_id: string; arguments: Record<string, unknown>}>;
const row = (page: Page) => page.locator("#roster-panel .person").filter({hasText: worker});

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});

test("visible Members prepares a worker before its first menu opens", async ({page, request}) => {
  await page.goto("./#test-secret");
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect" &&
    command.arguments.binding_id === "bnd_01JWORKER2CLAUDE00000000000").length).toBe(1);
  const before = await commands(request);
  expect(before.every((command) => command.operation_id === "worker.list" || command.operation_id === "worker.inspect")).toBe(true);
  await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
  await expect(row(page).getByRole("button", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false", {timeout: 250});
  await page.keyboard.press("Escape");
  await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
  await expect(row(page).getByRole("button", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false", {timeout: 250});
  expect((await commands(request)).filter((command) => command.operation_id === "worker.inspect" &&
    command.arguments.binding_id === "bnd_01JWORKER2CLAUDE00000000000")).toHaveLength(1);
});

test("a hidden phone Members pane does not preload until opened", async ({page, request}) => {
  test.skip(test.info().project.name !== "phone", "the desktop Members pane is always visible");
  let pluginReads = 0;
  page.on("request", (call) => { if (new URL(call.url()).pathname.endsWith("/api/v1/plugins")) pluginReads++; });
  await page.goto("./#test-secret");
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.waitForTimeout(300);
  expect(await commands(request)).toEqual([]);
  await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
  await page.keyboard.press("Escape");
  const count = (await commands(request)).length;
  const reads = pluginReads;
  await page.waitForTimeout(2300);
  expect((await commands(request)).length).toBe(count);
  expect(pluginReads).toBe(reads);
});

test("resizing from a closed phone pane to desktop starts preload without a menu", async ({page, request}) => {
  await page.setViewportSize({width: 390, height: 844});
  await page.goto("./#test-secret");
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  expect(await commands(request)).toEqual([]);
  await page.setViewportSize({width: 1280, height: 900});
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
  await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
  await expect(row(page).getByRole("button", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false", {timeout: 250});
});

test("a hidden document releases preload and becoming visible refreshes it", async ({page, request}) => {
  await page.addInitScript(() => {
    let value = "visible";
    Object.defineProperty(document, "visibilityState", {configurable: true, get: () => value});
    document.addEventListener("test-visibility", (event) => {
      value = (event as CustomEvent<string>).detail;
      document.dispatchEvent(new Event("visibilitychange"));
    });
  });
  let pluginReads = 0;
  page.on("request", (call) => { if (new URL(call.url()).pathname.endsWith("/api/v1/plugins")) pluginReads++; });
  await page.goto("./#test-secret");
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
  await page.evaluate(() => document.dispatchEvent(new CustomEvent("test-visibility", {detail: "hidden"})));
  const reads = pluginReads;
  const lists = (await commands(request)).filter((command) => command.operation_id === "worker.list").length;
  await page.waitForTimeout(2300);
  expect(pluginReads).toBe(reads);
  await page.evaluate(() => document.dispatchEvent(new CustomEvent("test-visibility", {detail: "visible"})));
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.list").length).toBeGreaterThan(lists);
});
