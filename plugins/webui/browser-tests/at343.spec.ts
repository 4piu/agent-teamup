import {expect, test, type Locator, type Page} from "./csp-test";
import AxeBuilder from "@axe-core/playwright";
import {openPaired} from "./auth-helpers";
import {p6Fixture, p6Worker, mock} from "./p6-fixture";
import {memberCard, openMemberCard, personRow} from "./member-card-helpers";
import {expectLayoutBounds} from "./bounds";

// AT-343 frozen spec dev-notes/implementation/2026-11-29-at343-tool-call-details-contract-claude.md, case B-1 (RT-2, RT-3, RT-4, RT-5).
// Wire fixtures only (page.route on the page's own reads), as workerui.spec.ts B-5. Desktop project runs at 1440, phone project at 390.
const member = "mem_worker1", name = "opencode-worker a1b2c3";
const LONG = "x".repeat(300);
const inputText = `echo start\n${LONG}\necho end`;
const outputLines = Array.from({length: 40}, (_, i) => `output line ${i + 1}`);
const outputText = outputLines.join("\n");
const phone = (page: Page) => page.viewportSize()!.width < 640;
type Item = {id: string; kind: string; at: string | null; text?: string; text_bytes?: number; tool?: {name: string; summary: string; status: string; input: string; output: string; input_bytes: number; output_bytes: number}};
const toolItem = (input: string, output: string): Item => ({id: "t1", kind: "tool", at: null, tool: {name: "Bash", summary: "run the long command", status: "done", input, output, input_bytes: input.length, output_bytes: output.length}});
const history = (items: Item[]) => ({conversation: "c1", older: null, newer: "c1:end", replaced: false, items});
const turn = (input: string, output: string) => history([
  {id: "p1", kind: "prompt", at: "2026-11-18T05:00:00Z", text: "Request 1", text_bytes: 9}, toolItem(input, output),
  {id: "r1", kind: "reply", at: null, text: "Reply 1", text_bytes: 7}]);

test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); });
test.afterEach(async ({request}) => { await request.post(`${mock}/test/reset`); });

async function open(page: Page, input: string, output: string) {
  if (!phone(page)) await page.setViewportSize({width: 1440, height: 900});
  const fixture = await p6Fixture(page);
  await fixture.member({worker: p6Worker("running", "busy"), description: "d", control_mode: "managed", profile: "worker", presence: "online"});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (phone(page)) await page.getByRole("button", {name: "Members", exact: true}).click();
  await page.route(url => url.pathname.endsWith(`/api/v1/workers/${member}/conversation`), route => route.fulfill({json: turn(input, output)}));
  const card = await openMemberCard(page, personRow(page, name));
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name, exact: true});
  await expect(panel.getByText("Reply 1")).toBeVisible();
  const before = (await panel.boundingBox())!.width;
  await panel.getByRole("button", {name: "Details", exact: true}).click();
  return {panel, before};
}
const box = (panel: Locator, which: "Input" | "Output") => panel.getByRole("group", {name: which, exact: true});
const copy = (panel: Locator, which: "input" | "output") => panel.getByRole("button", {name: `Copy ${which}`, exact: true});
const opacity = (el: Locator) => el.evaluate(e => parseFloat(getComputedStyle(e).opacity));

for (const colorScheme of ["light", "dark"] as const) {
  test.describe(`B-1 tool call details, ${colorScheme}`, () => {
    test.use({colorScheme});

    test("no wrapping, 15 lines then scroll, Copy writes the box's exact text", async ({page, context}, info) => {
      await context.grantPermissions(["clipboard-read", "clipboard-write"]);
      const {panel, before} = await open(page, inputText, outputText);
      const input = box(panel, "Input"), output = box(panel, "Output");
      await expect(input).toBeVisible(); await expect(output).toBeVisible();
      for (const b of [input, output]) { await expect(b).toHaveAttribute("tabindex", "0"); }
      // RT-2: no wrapped line; a long line scrolls sideways; the panel does not widen.
      const geo = await input.evaluate(el => {const s = getComputedStyle(el); const pre = el.querySelector("pre") ?? el; const p = getComputedStyle(pre); return {white: p.whiteSpace, overflowX: s.overflowX === "auto" || s.overflowX === "scroll" || p.overflowX === "auto" || p.overflowX === "scroll", sw: Math.max(el.scrollWidth, pre.scrollWidth), cw: Math.min(el.clientWidth, pre.clientWidth)};});
      expect(geo.white).toBe("pre"); expect(geo.overflowX).toBe(true); expect(geo.sw).toBeGreaterThan(geo.cw);
      expect((await panel.boundingBox())!.width).toBeCloseTo(before, 0);
      // RT-3: the Output box shows 15 lines, then scrolls inside; the full text stays in the document.
      const h = await output.evaluate(el => {const s = getComputedStyle(el); return {lines: (el.clientHeight - parseFloat(s.paddingTop) - parseFloat(s.paddingBottom)) / parseFloat(s.lineHeight), overflowing: el.scrollHeight > el.clientHeight, y: s.overflowY};});
      expect(h.lines).toBeCloseTo(15, 0); expect(h.overflowing).toBe(true); expect(["auto", "scroll"]).toContain(h.y);
      expect(await output.evaluate(el => el.textContent)).toContain("output line 40");
      // RT-4: Copy hidden at rest, shown on hover and focus (desktop); always shown without hover (phone).
      const button = copy(panel, "output");
      const inside = (await button.boundingBox())!, outer = (await output.boundingBox())!;
      expect(inside.x).toBeGreaterThanOrEqual(outer.x); expect(inside.x + inside.width).toBeLessThanOrEqual(outer.x + outer.width + 1);
      expect(inside.y).toBeGreaterThanOrEqual(outer.y); expect(inside.y + inside.height).toBeLessThanOrEqual(outer.y + outer.height + 1);
      await page.mouse.move(2, 2);
      if (phone(page)) {
        expect(await page.evaluate(() => matchMedia("(hover: none)").matches)).toBe(true);
        expect(await opacity(button)).toBe(1);
      } else {
        expect(await opacity(button)).toBe(0);
        await output.hover(); await expect.poll(() => opacity(button)).toBe(1);
        await page.mouse.move(2, 2); await expect.poll(() => opacity(button)).toBe(0);
        await output.focus(); await expect.poll(() => opacity(button)).toBe(1);
        await page.mouse.move(2, 2); await page.keyboard.press("Tab"); await expect(button).toBeFocused(); expect(await opacity(button)).toBe(1);
      }
      await button.click({force: true});
      expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(outputText);
      await expect(panel.getByRole("status").filter({hasText: "Copied."})).toHaveCount(1);
      await copy(panel, "input").click({force: true});
      expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(inputText);
      // Layout bounds and accessibility.
      await expectLayoutBounds(page, info, `AT-343 B-1 ${colorScheme}`);
      const axe = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include('dialog[open], [role=dialog]').analyze();
      expect(axe.violations.map(v => v.id)).toEqual([]);
    });

    test("empty output says No output and offers no Copy (RT-5)", async ({page}) => {
      const {panel} = await open(page, "ls", "");
      await expect(box(panel, "Output")).toHaveText("No output");
      await expect(copy(panel, "output")).toHaveCount(0);
      await expect(copy(panel, "input")).toHaveCount(1);
    });
  });
}
