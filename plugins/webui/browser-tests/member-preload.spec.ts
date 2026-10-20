import {openPaired} from "./auth-helpers";
import {expect, test, type APIRequestContext, type Page} from "@playwright/test";

const mock = "http://127.0.0.1:4179";
const worker = "claude-live 6b4ffc41";
const commands = async (request: APIRequestContext) =>
  (await (await request.get(`${mock}/test/room/api/v1/service-commands`)).json()).commands as Array<{operation_id: string; arguments: Record<string, unknown>}>;
const row = (page: Page) => page.locator("#roster-panel .person").filter({hasText: worker});

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});

test("visible Members prepares a worker before its first menu opens", async ({page, request}) => {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect" &&
    command.arguments.binding_id === "bnd_01JWORKER2CLAUDE00000000000").length).toBe(1);
  const before = await commands(request);
  const reads = new Set(["worker.list", "worker.inspect", "worker.turns", "worker.conversation", "worker.processes"]);
  expect(before.every((command) => reads.has(command.operation_id))).toBe(true);
  await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
  await expect(page.getByRole("menuitem", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false", {timeout: 250});
  await page.keyboard.press("Escape");
  await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
  await expect(page.getByRole("menuitem", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false", {timeout: 250});
  expect((await commands(request)).filter((command) => command.operation_id === "worker.inspect" &&
    command.arguments.binding_id === "bnd_01JWORKER2CLAUDE00000000000")).toHaveLength(1);
});

test("a hidden phone Members pane does not preload until opened", async ({page, request}) => {
  test.skip(test.info().project.name !== "phone", "the desktop Members pane is always visible");
  let pluginReads = 0;
  page.on("request", (call) => { if (new URL(call.url()).pathname.endsWith("/api/v1/plugins")) pluginReads++; });
  await openPaired(page);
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
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  expect(await commands(request)).toEqual([]);
  await page.setViewportSize({width: 1280, height: 900});
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
  await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
  await expect(page.getByRole("menuitem", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false", {timeout: 250});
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
  await openPaired(page);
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

for (const operation of ["controller.acquire", "worker.remove", "recovery"]) {
  test(`a warm menu reclassifies after external ${operation}`, async ({page, request}) => {
    let changed = false;
    let template: Record<string, unknown>;
    // Model a manager change without remounting the pane. While the room stream is connected the Web UI learns of an external
    // command from its `service.command.<state>` event on that stream, then reads that command exactly; it no longer polls the
    // commands page. The mock announces a command a test submits straight to the room (see announceCommand in mock-server.mjs).
    // The route below changes what the page sees of the worker; the external command itself is submitted to the room once the
    // change is on (recovery has no command at all).
    await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
      const response = await route.fetch();
      const value = await response.json();
      const command = value.command;
      template = command;
      if (changed && command.operation_id === "worker.list") {
        command.result.bindings = command.result.bindings.flatMap((binding: Record<string, unknown>) =>
          binding.member_id !== "mem_worker2" ? [binding] : operation === "worker.remove" ? [] :
            [{...binding, revision: 5, pause_state: "none", controller_state: "ready", turn_state: "idle", attachment_state: "online"}]);
      }
      if (changed && command.operation_id === "worker.inspect" && command.result?.member_id === "mem_worker2") {
        Object.assign(command.result, {revision: 5, pause_state: "none", controller_state: "ready", turn_state: "idle", attachment_state: "online"});
      }
      await route.fulfill({response, json: value});
    });
    await page.route("**/api/v1/service-commands?*", async (route) => {
      const response = await route.fetch();
      const value = await response.json();
      if (changed && operation !== "recovery") value.commands.push({...template, command_id: "cmd_external_terminal", creation_sequence: 9999,
        operation_id: operation, state: "succeeded", revision: 2, result: {}});
      await route.fulfill({response, json: value});
    });
    await openPaired(page);
    if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
    await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
    await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
    await expect(page.getByRole("menuitem", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false");
    await page.keyboard.press("Escape");
    const lists = (await commands(request)).filter((command) => command.operation_id === "worker.list").length;
    changed = true;
    // A real external command, submitted straight to the room: the mock announces it on the durable stream and the page reads it.
    if (operation !== "recovery") await request.post(`${mock}/test/room/api/v1/services/svc_manager/commands`, {data: {operation_id: operation, operation_version: 1,
      arguments: {binding_id: "bnd_01JWORKER2CLAUDE00000000000", expected_revision: 4}}});
    if (operation !== "recovery") {
      // The ordinary two-second poll, not menu opening, must discover it.
      await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.list").length).toBeGreaterThan(lists);
    }
    await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
    if (operation === "worker.remove") {
      await expect(page.getByRole("menuitem", {name: "Resume", exact: true})).toHaveCount(0);
      await expect(page.getByRole("menuitem", {name: "Pause", exact: true})).toHaveAttribute("aria-disabled", "true");
      await page.getByRole("menuitem", {name: "Pause", exact: true}).click({force: true});
      await expect(page.getByRole("dialog", {name: "Pause is not available", exact: true})).toContainText("no managed record");
      await expect(page.getByRole("menuitem", {name: "Resume room delivery", exact: true})).toHaveCount(0);
    } else {
      await expect(page.getByRole("menuitem", {name: "Pause", exact: true})).toHaveAttribute("aria-disabled", "false");
      await expect(page.getByRole("menuitem", {name: "Resume", exact: true})).toHaveCount(0);
    }
  });
}

for (const theme of ["light", "dark"]) for (const outcome of ["unchanged", "changed", "uncertain"]) {
  test(`warm Resume works through a slow ${outcome} refresh in ${theme}`, async ({page, request}) => {
    await page.emulateMedia({colorScheme: theme as "light" | "dark"});
    await openPaired(page);
    if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
    await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
    let release!: () => void;
    const held = new Promise<void>((resolve) => { release = resolve; });
    let admitted = false;
    await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
      if (admitted || route.request().postDataJSON().operation_id !== "worker.list") { await route.continue(); return; }
      const response = await route.fetch();
      const value = await response.json();
      admitted = true;
      await held;
      if (outcome === "uncertain") { await route.abort(); return; }
      if (outcome === "changed") value.command.result.bindings = value.command.result.bindings.map((binding: Record<string, unknown>) =>
        binding.member_id === "mem_worker2" ? {...binding, revision: Number(binding.revision) + 1} : binding);
      await route.fulfill({response, json: value});
    });
    try {
      await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
      await expect.poll(() => admitted).toBe(true);
      await page.waitForTimeout(300);
      await expect(page.getByRole("menuitem", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false");
      await page.getByRole("menuitem", {name: "Resume", exact: true}).click();
      await expect(row(page).getByRole("status")).toContainText("Checking the latest worker details");
      expect((await commands(request)).filter((command) => command.operation_id === "controller.acquire")).toHaveLength(0);
      release();
      if (outcome === "unchanged") {
        await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "controller.acquire").length).toBe(1);
        const action = (await commands(request)).find((command) => command.operation_id === "controller.acquire")!;
        expect(action.arguments).toEqual({binding_id: "bnd_01JWORKER2CLAUDE00000000000", expected_revision: 4});
        await expect(row(page).getByRole("alert")).toHaveCount(0);
      } else {
        const refusal = row(page).getByRole("alert");
        await expect(refusal).toContainText(outcome === "changed" ? "Changed. Reopen menu." : "No reply. Open Settings.");
        await expect(refusal.locator("span")).toHaveAttribute("title", new RegExp(outcome === "changed" ? "This agent changed" : "Settings → Diagnostics"));
        const lines = await refusal.locator("span").evaluate((element) => {
          const range = document.createRange(); range.selectNodeContents(element);
          return new Set(Array.from(range.getClientRects(), (rect) => Math.round(rect.top))).size;
        });
        expect(lines).toBe(1);
        expect((await commands(request)).filter((command) => command.operation_id === "controller.acquire")).toHaveLength(0);
      }
    } finally { release(); }
  });
}

test("Resume waits for the terminal result of an already admitted list", async ({page, request}) => {
  await openPaired(page);
  if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
  await request.post(`${mock}/test/queue-next-list`);
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  let observed = false;
  await page.route("**/api/v1/service-commands/*", async (route) => {
    const response = await route.fetch();
    const value = await response.json();
    if (value.command.operation_id === "worker.list") { observed = true; await held; }
    await route.fulfill({response, json: value});
  });
  try {
    await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
    await expect.poll(() => observed).toBe(true);
    await expect(page.getByRole("menuitem", {name: "Resume", exact: true})).toHaveAttribute("aria-disabled", "false");
    await page.getByRole("menuitem", {name: "Resume", exact: true}).click();
    await expect(row(page).getByRole("status")).toContainText("Checking the latest worker details");
    expect((await commands(request)).filter((command) => command.operation_id === "controller.acquire")).toHaveLength(0);
    release();
    await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "controller.acquire").length).toBe(1);
    await expect(row(page).getByRole("alert")).toHaveCount(0);
  } finally { release(); }
});

test("a dialog stays explanatory if its refresh removes the worker", async ({page, request}) => {
  const errors: string[] = []; page.on("pageerror", (error) => errors.push(error.message));
  await openPaired(page);
  if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
  await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
  const firstList = page.waitForResponse((response) => response.request().method() === "POST" && response.url().endsWith("/services/svc_manager/commands") &&
    response.request().postDataJSON().operation_id === "worker.list");
  await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
  await firstList;
  await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => resolve())));
  await expect(page.getByRole("menuitem", {name: "Change model", exact: true})).toHaveAttribute("aria-disabled", "false");
  let remove = false;
  await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
    const response = await route.fetch();
    const value = await response.json();
    if (remove && value.command.operation_id === "worker.list") value.command.result.bindings = value.command.result.bindings.filter((binding: Record<string, unknown>) => binding.member_id !== "mem_worker2");
    await route.fulfill({response, json: value});
  });
  remove = true;
  await page.getByRole("menuitem", {name: "Change model", exact: true}).click();
  await expect(page.getByRole("dialog", {name: `Change ${worker}'s model`, exact: true})).toContainText("managed details are no longer available");
  expect(errors).toEqual([]);
  expect((await commands(request)).filter((command) => command.operation_id === "worker.configure")).toHaveLength(0);
});

for (const externalOperation of ["controller.acquire", "worker.remove"]) {
  test(`a waiting Resume never overtakes an external ${externalOperation} observed during its list`, async ({page, request}) => {
    await openPaired(page);
    if (test.info().project.name === "phone") await page.getByRole("button", {name: "Members", exact: true}).click();
    await expect.poll(async () => (await commands(request)).filter((command) => command.operation_id === "worker.inspect").length).toBe(2);
    const mutations: unknown[] = [];
    page.on("request", (call) => {
      if (call.method() === "POST" && call.url().endsWith("/services/svc_manager/commands") && call.postDataJSON().operation_id === "controller.acquire") mutations.push(call.postDataJSON());
    });
    let release!: () => void;
    const held = new Promise<void>((resolve) => { release = resolve; });
    let lists = 0, externalID = "", externalRead = false;
    // The page learns of the external command from its stream event and then reads that command exactly.
    page.on("request", (call) => { if (externalID && call.url().includes(`/service-commands/${externalID}`)) externalRead = true; });
    await page.route("**/api/v1/services/svc_manager/commands", async (route) => {
      const response = await route.fetch();
      const value = await response.json();
      if (value.command.operation_id === "worker.list") {
        lists++;
        if (lists === 1) await held;
        else if (externalOperation === "worker.remove") value.command.result.bindings = value.command.result.bindings.filter((binding: Record<string, unknown>) => binding.member_id !== "mem_worker2");
      }
      await route.fulfill({response, json: value});
    });
    await page.route("**/api/v1/service-commands?*", async (route) => {
      const response = await route.fetch();
      const value = await response.json();
      await route.fulfill({response, json: value});
    });
    try {
      await row(page).getByRole("button", {name: `Actions for ${worker}`}).click();
      await expect.poll(() => lists).toBe(1);
      await page.getByRole("menuitem", {name: "Resume", exact: true}).click();
      await expect(row(page).getByRole("status")).toContainText("Checking the latest worker details");
      const external = await request.post(`${mock}/test/room/api/v1/services/svc_manager/commands`, {data: {operation_id: externalOperation, operation_version: 1,
        arguments: {binding_id: "bnd_01JWORKER2CLAUDE00000000000", expected_revision: 4}}});
      externalID = (await external.json()).command.command_id;
      await expect.poll(() => externalRead).toBe(true);
      await page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => resolve())));
      release();
      await expect(row(page).getByRole("alert")).toContainText("Changed. Reopen menu.");
      await expect.poll(() => lists).toBe(2);
      expect(mutations).toEqual([]);
    } finally { release(); }
  });
}
