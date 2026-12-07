import AxeBuilder from "./axe";
import {boundsFindings} from "./bounds";
import {expect, test} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {prepareWorkerCard, seedCatalogRoom, settleOpening, settleScroll, surfaces, useMock} from "./catalog-surfaces";
import {settleSeen} from "./seen-helpers";
import {chooseLanguageFromOtherTab, type LanguageSwitchLocale} from "./language-fixtures";

const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179);
const mock = `http://127.0.0.1:${port}`;
useMock(mock);
const languages: Exclude<LanguageSwitchLocale, "en">[] = ["zh", "fr", "ru", "es"];
const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

for (const width of [1440, 390]) test.describe(`translated catalog at ${width}`, () => {
  const phone = width === 390;
  test.use({viewport: {width, height: phone ? 844 : 900}, isMobile: phone, hasTouch: phone});
  for (const locale of languages) for (const surface of surfaces) {
    test(`${locale} ${surface.id}`, async ({page, request}, info) => {
      test.setTimeout(90_000);
      await seedCatalogRoom(page, request, surface.history);
      if (surface.id === "member-card-worker") await prepareWorkerCard(page);
      await openPaired(page);
      await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
      await page.evaluate(() => { document.documentElement.dataset.theme = "light"; });
      await settleOpening(page);
      // The disconnected scene deliberately takes the mock room down. Change
      // its language first so the control tab can connect; all other scenes
      // keep the switch after opening so their English locators remain useful.
      if (surface.id === "state-disconnected") await chooseLanguageFromOtherTab(page, locale);
      await surface.open(page);
      await settleOpening(page, true);
      await settleSeen(page);
      await page.waitForTimeout(250);
      await settleScroll(page);
      if (surface.id !== "state-disconnected") await chooseLanguageFromOtherTab(page, locale);

      const findings = await boundsFindings(page, `${locale}-${surface.id}-${width}`, surface.scope ?? "body");
      if (findings.length) await info.attach("layout-bounds.json", {body: JSON.stringify(findings, null, 2), contentType: "application/json"});
      expect(findings.map(item => `${item.kind}: ${item.elements.join(" | ")} (${item.note})`), "translated layout bounds").toEqual([]);

      const axe = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze();
      if (axe.violations.length) await info.attach("axe.json", {body: JSON.stringify(axe.violations, null, 2), contentType: "application/json"});
      expect(axe.violations, "translated accessibility scan").toEqual([]);
      await page.screenshot({path: info.outputPath(`${locale}-${width}-${surface.id}.png`), fullPage: false});
    });
  }
});
