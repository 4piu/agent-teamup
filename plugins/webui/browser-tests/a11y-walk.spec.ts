import AxeBuilder from "@axe-core/playwright";
import {test, type APIRequestContext} from "./csp-test";
import {expect} from "@playwright/test";
import {openPaired} from "./auth-helpers";
import {settleSeen} from "./seen-helpers";
import {prepareWorkerCard, seedCatalogRoom, settleOpening, settleScroll, surfaces, useMock} from "./catalog-surfaces";
import {extras} from "./bounds-extras";

// DSYS-1 A-3: the existing axe options (violations only, WCAG 2.x A and AA tags) on every screen the BOUNDS walk visits, at 1440 and
// 390 px, light and dark, with two accents. 0 violations.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
useMock(mock);
const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
const themes = ["light", "dark"] as const;
const accents = ["violet", "amber"] as const;

for (const width of [1440, 390]) {
  test.describe(`accessibility walk ${width}`, () => {
    const phone = width < 600;
    test.use({viewport: {width, height: phone ? 844 : 900}, isMobile: phone, hasTouch: phone});
    for (const surface of [...surfaces.map((item) => ({...item, prepare: undefined as ((request: APIRequestContext) => Promise<void>) | undefined})), ...extras]) {
      test(`${surface.id} at ${width}`, async ({page, request}, info) => {
        test.skip(info.project.name === "phone", "the walk sets its own widths");
        test.setTimeout(90_000);
        await seedCatalogRoom(page, request);
        if (surface.id === "member-card-worker") await prepareWorkerCard(page);
        await surface.prepare?.(request);
        await openPaired(page);
        await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
        await settleOpening(page);
        await surface.open(page);
        await settleOpening(page, true);
        await settleSeen(page);
        await page.waitForTimeout(250);
        await settleScroll(page);
        const found: string[] = [];
        for (const accent of accents) for (const theme of themes) {
          await page.evaluate(([t, a]) => { document.documentElement.dataset.theme = t; document.documentElement.dataset.accent = a; }, [theme, accent]);
          await page.waitForTimeout(100);
          const result = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze();
          for (const violation of result.violations) found.push(`${theme}/${accent}: ${violation.id}: ${violation.nodes.map((node) => node.target.join(" ")).join(" | ")}`);
        }
        expect(found, `axe violations on ${surface.id} at ${width}px`).toEqual([]);
      });
    }
  });
}
