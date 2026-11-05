import {expect, test} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {clearDefaultRecipients} from "./composer-helpers";
import {settleSeen} from "./seen-helpers";

// The recipient picker keeps no nodes or listeners after 50 open and close cycles (the Web UI's retention oracle, as for
// the menus and the emoji picker). repro/base-ui-combobox/DECISION.md is why this picker stays custom: Base UI's Combobox does not pass it.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

test("50 opens and closes of the recipient picker retain no DOM nodes or listeners", async ({page, request, browserName}, info) => {
  test.skip(browserName !== "chromium" || info.project.name !== "desktop", "Chromium exposes the DOM and listener counters");
  test.setTimeout(240_000);
  await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  // The page renders its messages' read receipts (4 receipt lists, 8 elements) after the first reads settle;
  // taking the baseline before them counts live page content as growth.
  await settleSeen(page);
  await clearDefaultRecipients(page);
  const cdp = await page.context().newCDPSession(page);
  const text = page.getByRole("textbox", {name: "Message", exact: true});
  const trigger = page.getByRole("button", {name: "Add recipient", exact: true});
  const popup = page.getByRole("dialog", {name: "Add recipient", exact: true});
  // Chromium keeps the last removed subtree alive while it held focus, so each reading is taken with focus in the composer.
  const measure = async () => {
    await text.focus(); await page.mouse.move(1, 1); await page.waitForTimeout(400);
    for (let i = 0; i < 3; i++) await cdp.send("HeapProfiler.collectGarbage");
    const counted = await cdp.send("Memory.getDOMCounters");
    return {nodes: counted.nodes, listeners: counted.jsEventListeners, elements: await page.evaluate(() => document.getElementsByTagName("*").length)};
  };
  const cycle = async () => {
    await trigger.click();
    await expect(popup.getByRole("textbox", {name: "Find recipient"})).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(popup).toBeHidden();
  };
  await cycle(); await cycle();
  const baseline = await measure();
  for (let i = 0; i < 50; i++) await cycle();
  const after = await measure();
  expect({nodes: Math.max(0, after.nodes - baseline.nodes), listeners: Math.max(0, after.listeners - baseline.listeners), elements: Math.max(0, after.elements - baseline.elements)}).toEqual({nodes: 0, listeners: 0, elements: 0});
});
