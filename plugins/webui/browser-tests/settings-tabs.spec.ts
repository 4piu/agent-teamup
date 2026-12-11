import AxeBuilder from "./axe";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {expectLayoutBounds} from "./bounds";
import {expect, test, type Locator, type Page} from "./csp-test";
import {openSettings} from "./phone-controls";

// (styling-only, phone Settings tabs), tester-owned focused cases from
// Alice's rules: each phone tab has 8 px padding on each side and is at
// least 44 px tall; at 390 px at least three labels are fully visible; the
// selected tab is whole in view; a cue never sits on a fully shown label;
// scrolled to the start, the first label lines up with the panel's content
// edge ("Appearance"). Layout bounds and an accessibility scan at 390 and 360.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const box = async (locator: Locator) => (await locator.boundingBox())!;

async function open(page: Page, tab: "General" | "Diagnostics") {
  await openPaired(page);
  await expectPageConnected(page);
  await openSettings(page);
  const dialog = page.getByRole("dialog", {name: "Settings", exact: true});
  if (tab !== "General") await dialog.getByRole("tab", {name: tab, exact: true}).click();
  await expect(dialog.getByRole("tab", {name: tab, exact: true})).toHaveAttribute("aria-selected", "true");
  await page.waitForTimeout(400); // the strip's own scroll-into-view settles
  return dialog;
}

for (const width of [390, 360]) {
  test.describe(`Settings tabs at ${width}`, () => {
    test.use({viewport: {width, height: 800}, isMobile: true, hasTouch: true});
    test.beforeEach(async ({request}) => {
      await request.post(`${mock}/test/reset`);
      await request.post(`${mock}/test/seed-demo`);
    });
    test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

    for (const tab of ["General", "Diagnostics"] as const) {
      test(`${tab}: spacing, visibility, cues, alignment, bounds and accessibility`, async ({page}, info) => {
        test.skip(info.project.name === "phone", "the case sets its own widths");
        const dialog = await open(page, tab);
        const strip = dialog.locator(".settings-tabs");
        const stripBox = await box(strip);
        const tabs = dialog.getByRole("tab");
        const count = await tabs.count();
        const boxes: Array<{name: string; rect: {x: number; y: number; width: number; height: number}; padL: number; padR: number; lines: number}> = [];
        for (let i = 0; i < count; i++) {
          const item = tabs.nth(i);
          const rect = await box(item);
          const measured = await item.evaluate(element => {
            const style = getComputedStyle(element);
            const range = document.createRange();
            range.selectNodeContents(element);
            const tops = new Set(Array.from(range.getClientRects()).filter(r => r.width > 0).map(r => Math.round(r.top)));
            return {padL: parseFloat(style.paddingLeft), padR: parseFloat(style.paddingRight), lines: tops.size};
          });
          boxes.push({name: (await item.innerText()).trim(), rect, ...measured});
        }
        for (const t of boxes) {
          expect(t.rect.height, `${t.name}: tap target height`).toBeGreaterThanOrEqual(44);
          expect(t.padL, `${t.name}: left padding`).toBe(8);
          expect(t.padR, `${t.name}: right padding`).toBe(8);
          expect(t.lines, `${t.name}: one line, never wrapped`).toBe(1);
        }
        // Alice's ruling : a tab is whole when its box lies inside the strip's span minus the area of any showing cue.
        const cues = dialog.locator(".settings-tab-cue");
        const showing: Array<{side: string; x: number; right: number; chevron: {x: number; right: number}}> = [];
        for (let i = 0; i < await cues.count(); i++) {
          const cue = cues.nth(i);
          if (!await cue.isVisible()) continue;
          const c = await box(cue);
          const chevron = await box(cue.locator("svg").first());
          expect(chevron.width, "the cue uses a 16 px design-system chevron").toBeCloseTo(16, 1);
          expect(chevron.height, "the cue uses a 16 px design-system chevron").toBeCloseTo(16, 1);
          expect(Math.abs(chevron.x + chevron.width / 2 - (c.x + c.width / 2)), "the chevron is centred horizontally").toBeLessThanOrEqual(.5);
          expect(Math.abs(chevron.y + chevron.height / 2 - (c.y + c.height / 2)), "the chevron is centred vertically").toBeLessThanOrEqual(.5);
          showing.push({side: (await cue.getAttribute("data-side"))!, x: c.x, right: c.x + c.width, chevron: {x: chevron.x, right: chevron.x + chevron.width}});
        }
        for (const cue of showing) {
          const cover = await dialog.locator(".settings-tabs-wrap").evaluate((element, side) => {
            const probe = document.createElement("span");
            probe.style.backgroundColor = "var(--surface-raised)";
            element.append(probe);
            const surface = getComputedStyle(probe).backgroundColor;
            probe.remove();
            const style = getComputedStyle(element, side === "left" ? "::before" : "::after");
            const alpha = (color: string) => {
              const slash = color.match(/\/\s*(\d*\.?\d+)(%)?/);
              if (slash) return parseFloat(slash[1]) * (slash[2] ? .01 : 1);
              const rgba = color.match(/^rgba\([^,]+,[^,]+,[^,]+,\s*(\d*\.?\d+)\)$/);
              return rgba ? parseFloat(rgba[1]) : 1;
            };
            return {
              content: style.content,
              width: parseFloat(style.width) || 0,
              image: style.backgroundImage,
              color: style.backgroundColor,
              opacity: alpha(style.backgroundColor),
              elementOpacity: parseFloat(style.opacity),
              surface,
            };
          }, cue.side);
          expect(cover.content, `${cue.side} strip cover is present`).not.toBe("none");
          expect(cover.width, `${cue.side} strip cover has width`).toBeGreaterThan(0);
          expect(cover.image, `${cue.side} strip edge is a solid cover, not a fade`).toBe("none");
          expect(cover.opacity, `${cue.side} strip edge is opaque`).toBe(1);
          expect(cover.elementOpacity, `${cue.side} strip edge element itself is opaque`).toBe(1);
          expect(cover.color, `${cue.side} strip edge uses the raised surface colour`).toBe(cover.surface);
        }
        const left = showing.find(c => c.side === "left");
        const right = showing.find(c => c.side === "right");
        const spanLeft = left ? left.right : stripBox.x;
        const spanRight = right ? right.x : stripBox.x + stripBox.width;
        const whole = boxes.filter(t => t.rect.x >= spanLeft - 0.5 && t.rect.x + t.rect.width <= spanRight + 0.5);
        info.annotations.push({type: "visible-tabs", description: `${width}px ${tab}: ${whole.length} whole of ${count}: ${whole.map(t => t.name).join(", ")}; cues: ${showing.map(c => c.side).join("+") || "none"}`});
        if (width === 390) expect(whole.length, "at 390 px at least three tabs are whole").toBeGreaterThanOrEqual(3);
        const selected = boxes.find(t => t.name === tab)!;
        expect(whole.includes(selected), "the selected tab is whole (and clear of any cue)").toBe(true);
        const wholeIndexes = whole.map(t => boxes.indexOf(t));
        for (const cue of showing) {
          const reaching = boxes.map((t, i) => ({t, i})).filter(({t}) => Math.min(cue.right, t.rect.x + t.rect.width) - Math.max(cue.x, t.rect.x) > 0.5);
          for (const {t, i} of reaching) {
            // Only the outermost tab on a cue's side may reach into it.
            const outward = cue.side === "right" ? wholeIndexes.some(w => w > i) : wholeIndexes.some(w => w < i);
            expect(outward, `${t.name} reaches into the ${cue.side} cue but has a whole tab outward of it`).toBe(false);
          }
          expect(cue.chevron.x, `${cue.side} chevron starts inside its button`).toBeGreaterThan(cue.x);
          expect(cue.chevron.right, `${cue.side} chevron ends inside its button`).toBeLessThan(cue.right);
        }
        // No cue on a side: no area reserved there.
        const reserved = await strip.evaluate(element => { const style = getComputedStyle(element); return {start: parseFloat(style.scrollPaddingInlineStart) || 0, end: parseFloat(style.scrollPaddingInlineEnd) || 0}; });
        if (!left) expect(reserved.start, "no left cue: no reserved area on the left").toBeLessThanOrEqual(8);
        if (!right) expect(reserved.end, "no right cue: no reserved area on the right").toBeLessThanOrEqual(8);
        if (tab === "General") {
          // Scrolled to the start, the first label lines up with the panel's content edge.
          const first = boxes[0];
          const edge = await box(dialog.getByText("Appearance", {exact: true}).first());
          expect(Math.abs(first.rect.x + first.padL - edge.x), "General's label starts at the panel's content edge").toBeLessThanOrEqual(1.5);
        }
        await expectLayoutBounds(page, info, `settings-tabs Settings ${tab} at ${width}`);
        const results = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
        expect(results.violations).toEqual([]);
      });
    }
  });
}
