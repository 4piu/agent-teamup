import AxeBuilder from "./axe";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {boundsFindings} from "./bounds";
import {expect, test, type Page} from "./csp-test";
import {openMemberCard, personRow} from "./member-card-helpers";
import {fixtureWorker, mock, workerFixture} from "./worker-fixture";

const member = "mem_worker1";
const name = "opencode-worker a1b2c3";
const workerPath = (path: string) => (url: URL) => url.pathname.endsWith(`/api/v1/workers/${member}/${path}`);

async function openWorkerConversation(page: Page, state: "running" | "stopped") {
  const fixture = await workerFixture(page);
  await fixture.member({worker: fixtureWorker(state, state === "running" ? "idle" : null), control_mode: "managed", profile: "worker"});
  await page.route(workerPath("conversation"), route => route.fulfill({
    json: {conversation: "c1", older: null, newer: "c1:end", replaced: false, items: []},
  }));
  await openPaired(page);
  await expectPageConnected(page);
  if (page.viewportSize()!.width < 640) await page.getByRole("button", {name: "Members", exact: true}).click();
  return openMemberCard(page, personRow(page, name));
}

test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

for (const colorScheme of ["light", "dark"] as const) {
  test(`a stopped worker's conversation cannot accept input in ${colorScheme}`, async ({page}) => {
    await page.emulateMedia({colorScheme});
    const card = await openWorkerConversation(page, "stopped");
    await card.getByRole("button", {name: "Conversation", exact: true}).click();
    const panel = page.getByRole("dialog", {name, exact: true});
    await expect(panel.getByRole("textbox", {name: `Message ${name}`, exact: true})).toBeDisabled();
    await expect(panel.getByRole("button", {name: "Send", exact: true})).toBeDisabled();
    await expect(panel.locator(".worker-conversation-status")).toHaveText(`${name} isn't running. This is its saved conversation.`);
  });

  test(`conversation input filters commands, copies replies and retries the same send in ${colorScheme}`, async ({page, context}, info) => {
    await page.emulateMedia({colorScheme});
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const card = await openWorkerConversation(page, "running");

    async function scan(scope: string, state: string) {
      const bounds = await boundsFindings(page, state, scope);
      const {violations} = await new AxeBuilder({page}).include(scope).analyze();
      if (bounds.length || violations.length) {
        await info.attach(`${state}.json`, {body: JSON.stringify({bounds, violations}, null, 2), contentType: "application/json"});
      }
      expect.soft(bounds, `${state} layout bounds`).toEqual([]);
      expect.soft(violations.map(({id, nodes}) => ({id, targets: nodes.map(node => node.target)})), `${state} axe`).toEqual([]);
    }

    const cardScope = page.viewportSize()!.width < 640 ? ".member-sheet" : ".member-card";
    await scan(cardScope, "member card");
    let commandReads = 0;
    await page.route(workerPath("app-commands"), route => {
      expect(route.request().method()).toBe("GET");
      commandReads++;
      return route.fulfill({json: {commands: [
        {name: "status", description: "Show the current status", hint: "", turn: false},
        {name: "start", description: "Start a new task", hint: "", turn: true},
        {name: "help", description: "Show available help", hint: "", turn: false},
      ]}});
    });

    const writes: Array<{key: string | undefined; body: {text: string}}> = [];
    const reply = "Worker status\n2 tasks ready";
    const unavailable = "The project room did not return a response.";
    let release!: () => void;
    const held = new Promise<void>(resolve => { release = resolve; });
    await page.route(workerPath("conversation:send"), async route => {
      const request = route.request();
      expect(request.method()).toBe("POST");
      writes.push({key: request.headers()["idempotency-key"], body: request.postDataJSON()});
      if (writes.length === 1) {
        await held;
        return route.fulfill({json: {outcome: "done", reply}});
      }
      if (writes.length === 2) return route.fulfill({status: 422, json: {error: {code: "worker_refused", message: "The worker is busy."}}});
      if (writes.length === 3) return route.abort("failed");
      if (writes.length === 5 || writes.length === 7) return route.fulfill({
        status: 502,
        headers: {"X-Teamup-Proxy-Admission": writes.length === 5 ? "unknown" : "not-sent"},
        json: {error: {code: "upstream_unavailable", message: unavailable}},
      });
      return route.fulfill({json: {outcome: "sent", reply: null}});
    });

    await card.getByRole("button", {name: "Conversation", exact: true}).click();
    const panel = page.getByRole("dialog", {name, exact: true});
    const form = panel.locator(".worker-input");
    const box = panel.getByRole("textbox", {name: `Message ${name}`, exact: true});
    const suggestions = panel.getByRole("listbox", {name: "Commands", exact: true});
    const options = suggestions.getByRole("option");
    const send = panel.getByRole("button", {name: "Send", exact: true});

    await box.press("/");
    await expect(options).toHaveCount(3);
    await expect(options.nth(0)).toContainText("/status");
    await expect(options.nth(1)).toContainText("/start");
    await expect(options.nth(2)).toContainText("/help");
    await box.pressSequentially("ST");
    await expect(options).toHaveCount(2);
    await scan(".worker-input", "command suggestions");
    if (page.viewportSize()!.width <= 640) {
      const listBounds = (await suggestions.boundingBox())!;
      const boxBounds = (await box.boundingBox())!;
      const sendBounds = (await send.boundingBox())!;
      const formBounds = (await form.boundingBox())!;
      const gutter = await page.evaluate(() => 0.75 * parseFloat(getComputedStyle(document.documentElement).fontSize));
      expect(Math.abs(listBounds.x - formBounds.x - gutter), "left suggestion gutter").toBeLessThanOrEqual(1);
      expect(Math.abs(formBounds.x + formBounds.width - listBounds.x - listBounds.width - gutter), "right suggestion gutter").toBeLessThanOrEqual(1);
      expect(listBounds.y + listBounds.height).toBeLessThanOrEqual(boxBounds.y);
      expect(sendBounds.y).toBeLessThan(boxBounds.y + boxBounds.height);
      expect(sendBounds.y + sendBounds.height).toBeGreaterThan(boxBounds.y);
      expect(sendBounds.x).toBeGreaterThanOrEqual(boxBounds.x + boxBounds.width);
    }
    await box.press("ArrowDown");
    await expect(options.nth(1)).toHaveAttribute("aria-selected", "true");
    await box.press("Enter");
    await expect(box).toHaveValue("/start ");
    await expect(suggestions).toBeHidden();
    expect(writes).toEqual([]);
    await box.fill("/he");
    await expect(options).toHaveCount(1);
    await box.press("Escape");
    await expect(suggestions).toBeHidden();
    await expect(panel).toBeVisible();
    await expect(box).toHaveValue("/he");
    await box.fill("/stat");
    await expect(options).toHaveCount(1);
    await box.press("Tab");
    await expect(box).toHaveValue("/status ");
    expect(commandReads).toBe(1);

    try {
      await send.click();
      await expect(panel.getByRole("button", {name: "Sending…", exact: true})).toBeDisabled();
      await expect(box).toBeDisabled();
    } finally {
      release();
    }
    const replyText = form.locator("pre");
    await expect(replyText).toBeVisible();
    expect(await replyText.textContent()).toBe(reply);
    await expect(box).toHaveValue("");
    expect(writes).toEqual([{key: expect.any(String), body: {text: "/status "}}]);
    await scan(".worker-input", "last reply");

    await panel.getByRole("button", {name: "Copy reply", exact: true}).click();
    await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(reply);
    await box.fill("Keep this draft");
    await send.click();
    await expect(form.getByRole("alert")).toHaveText("The worker is busy.");
    await expect(box).toHaveValue("Keep this draft");
    await expect(box).toBeEditable();

    await box.fill("Retry this exact draft");
    await send.click();
    await expect(form.getByRole("alert")).toHaveText("Couldn't confirm the message was sent.");
    await expect(box).toHaveValue("Retry this exact draft");
    await expect(box).not.toBeEditable();
    await expect(send).toBeDisabled();
    await scan(".worker-input", "uncertain send");
    await form.getByRole("button", {name: "Retry", exact: true}).click();
    await expect(box).toHaveValue("");
    await expect(form.getByRole("alert")).toHaveCount(0);
    expect(writes).toHaveLength(4);
    expect(writes[2]).toEqual({key: expect.any(String), body: {text: "Retry this exact draft"}});
    expect(writes[3]).toEqual(writes[2]);
    await box.fill("Keep this draft until admission is known");
    await send.click();
    await expect(form.getByRole("alert")).toHaveText("Couldn't confirm the message was sent.");
    await expect(box).toHaveValue("Keep this draft until admission is known");
    await expect(box).not.toBeEditable();
    await expect(send).toBeDisabled();
    await form.getByRole("button", {name: "Retry", exact: true}).click();
    await expect(box).toHaveValue("");
    await expect(form.getByRole("alert")).toHaveCount(0);
    expect(writes).toHaveLength(6);
    expect(writes[4]).toEqual({key: expect.any(String), body: {text: "Keep this draft until admission is known"}});
    expect(writes[5]).toEqual(writes[4]);

    const unsentDraft = "Send this draft again after refusal";
    await box.fill(unsentDraft);
    await send.click();
    await expect(form.getByRole("alert")).toHaveText(unavailable);
    await expect(box).toHaveValue(unsentDraft);
    await expect(box).toBeEditable();
    await expect(form.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
    await expect(send).toBeEnabled();
    await send.click();
    await expect(box).toHaveValue("");
    await expect(form.getByRole("alert")).toHaveCount(0);
    expect(writes).toHaveLength(8);
    expect(writes[6]).toEqual({key: expect.any(String), body: {text: unsentDraft}});
    expect(writes[7]).toEqual({key: expect.any(String), body: {text: unsentDraft}});
    expect(new Set([writes[0], writes[1], writes[2], writes[4], writes[6], writes[7]].map(write => write.key)).size).toBe(6);
  });
}
