import AxeBuilder from "@axe-core/playwright";
import {expect, test, type Locator, type Page} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {mock, p6Fixture, p6Worker} from "./p6-fixture";
import {openMemberCard, personRow} from "./member-card-helpers";
import {expectLayoutBounds} from "./bounds";

// AT-347 B-1 (UL-1, sheet): each usage window is a full-width bar with one caption under it,
// the same width as the Context bar; no caption breaks inside a word.
const item = () => ({observed_at: new Date().toISOString(), source: "test", historical: false});
const day = 86400000;
const limit = (slot: string, kind: string, minutes: number, used: number, resetsIn: number | null) =>
  ({...item(), bucket_id: "b", bucket_label: null, slot, kind, window_minutes: minutes, used_percent: used,
    resets_at: resetsIn === null ? null : new Date(Date.now() + resetsIn).toISOString()});
const fact = (card: Locator, label: string) => card.locator(".fact").filter({has: card.page().locator("dt", {hasText: new RegExp(`^${label}$`)})});

async function load(page: Page, theme: "light" | "dark") {
  const fixture = await p6Fixture(page);
  // A managed Claude card: 5-hour and weekly windows, plus its Context bar.
  await fixture.member({control_mode: "managed", profile: "worker", worker: {...p6Worker("running", "idle"),
    context: {...item(), used_tokens: 384500, window_tokens: 1000000},
    limits: [limit("primary", "five_hour", 300, 20, 3 * 3600000), limit("secondary", "weekly", 10080, 4, 3 * day)]}});
  // An owner-run Codex card: one weekly window.
  const snapshot = await (await page.request.get(`${mock}/test/snapshot`)).json();
  for (const list of [snapshot.members, snapshot.live.members]) {
    const codex = list.find((m: {id: string}) => m.id === "mem_codex");
    codex.runtime = {...codex.runtime, limits: [{...limit("secondary", "weekly", 10080, 4, 3 * day), bucket_id: "codex"}]};
    const claude = list.find((m: {id: string}) => m.id === "mem_claude");
    claude.runtime = {...claude.runtime, limits: []};
  }
  await page.request.post(`${mock}/test/snapshot`, {data: snapshot});
  await page.emulateMedia({colorScheme: theme});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
}

for (const theme of ["light", "dark"] as const) for (const width of [1440, 900, 390]) {
  test(`AT-347 B-1 usage layout ${width}px ${theme}`, async ({page}, info) => {
    test.skip((info.project.name === "phone") !== (width === 390), "each width runs in its own project");
    await page.setViewportSize({width, height: 900});
    await load(page, theme);
    if (width === 390) await page.getByRole("button", {name: "Members", exact: true}).click();
    else { // the Members panel at its narrowest (Home on its resize handle)
      await page.getByRole("separator", {name: "Resize members", exact: true}).focus();
      await page.keyboard.press("Home");
    }
    for (const [name, windows] of [["Codex 01a0b89d", ["Weekly"]], ["opencode-worker a1b2c3", ["5-hour", "Weekly"]]] as const) {
      const card = await openMemberCard(page, personRow(page, name));
      const usage = fact(card, "Usage");
      await expect(usage).toHaveCount(1);
      const meters = usage.getByRole("meter");
      await expect(meters).toHaveCount(windows.length);
      for (const [i, w] of windows.entries()) await expect(meters.nth(i)).toHaveAttribute("aria-label", `${w} limit`);
      // The bars line up with Context's: the Context bar's track on the managed card, the usage bars on both.
      const reference = await (name.startsWith("opencode") ? fact(card, "Context").locator(".limit-track") : card.locator(".member-facts")).first().boundingBox();
      expect(reference).not.toBeNull();
      const ctx = name.startsWith("opencode") ? reference! : null;
      const column = (await usage.locator("dd").boundingBox())!;
      const edges = await meters.evaluateAll(els => els.map(e => {const r = e.getBoundingClientRect(); return {left: r.left, right: r.right, height: r.height};}));
      for (const e of edges) {
        if (ctx) {expect.soft(Math.abs(e.left - ctx.x), "bar left edge vs Context").toBeLessThanOrEqual(1); expect.soft(Math.abs(e.right - (ctx.x + ctx.width)), "bar right edge vs Context").toBeLessThanOrEqual(1);}
        // Full width of the value column.
        expect.soft(Math.abs(e.left - column.x), "bar left edge vs value column").toBeLessThanOrEqual(1);
        expect.soft(Math.abs(e.right - (column.x + column.width)), "bar right edge vs value column").toBeLessThanOrEqual(1);
      }
      // One caption under each bar, "<name> · <N>%[ · resets <time>]", whole words only.
      const captions = usage.getByText(/^\S.* · \d+%( · resets .+)?$/);
      await expect.soft(captions).toHaveCount(windows.length);
      for (const [i, w] of windows.entries()) {
        if (i >= await captions.count()) break;
        await expect.soft(captions.nth(i)).toHaveText(new RegExp(`^${w} · \\d+% · resets `));
        const below = await captions.nth(i).evaluate((c, k) => {const bar = c.closest(".fact")!.querySelectorAll('[role="meter"]')[k].getBoundingClientRect(); return c.getBoundingClientRect().top >= bar.bottom - 1;}, i);
        expect.soft(below, "caption under its bar").toBe(true);
      }
      const broken = await usage.locator("dd").evaluateAll(els => els.flatMap(el => {
        const out: string[] = [], walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
        for (let n = walker.nextNode(); n; n = walker.nextNode()) for (const m of (n.textContent ?? "").matchAll(/\S+/g)) {
          const range = document.createRange(); range.setStart(n, m.index!); range.setEnd(n, m.index! + m[0].length);
          if (new Set([...range.getClientRects()].map(r => Math.round(r.top))).size > 1) out.push(m[0]);
        }
        return out;
      }));
      expect.soft(broken, "words broken across lines").toEqual([]);
      await card.screenshot({path: info.outputPath(`${name.split(" ")[0]}-${width}-${theme}.png`)});
      await expectLayoutBounds(page, info, `${info.title} ${name}`);
      expect((await new AxeBuilder({page}).options({resultTypes: ["violations"]}).include(".member-card, .member-sheet").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze()).violations).toEqual([]);
      await page.keyboard.press("Escape");
      await expect(page.locator(".member-card, .member-sheet")).toHaveCount(0);
    }
  });
}
