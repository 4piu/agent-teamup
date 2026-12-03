import AxeBuilder from "./axe";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {expectLayoutBounds} from "./bounds";
import {expect, test, type APIRequestContext, type Page} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

async function openConversation(page: Page, request: APIRequestContext) {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  await openPaired(page);
  await expectPageConnected(page);
  await expect(page.locator("form.composer")).toBeVisible();
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
}

async function dividerPaint(page: Page, x: number, top: number, bottom: number, overComposer: number) {
  const png = await page.screenshot({scale: "css", clip: {x: x - 5, y: top, width: 11, height: bottom - top + 1}});
  return page.evaluate(async ({data, composerRow}) => {
    const bytes = Uint8Array.from(atob(data), value => value.charCodeAt(0));
    const image = await createImageBitmap(new Blob([bytes], {type: "image/png"}));
    const canvas = new OffscreenCanvas(image.width, image.height);
    const ctx = canvas.getContext("2d")!;
    ctx.drawImage(image, 0, 0);
    const pixels = ctx.getImageData(0, 0, image.width, image.height).data;
    const row = (y: number) => Array.from({length: image.width}, (_, x) =>
      pixels.slice(4 * (y * image.width + x), 4 * (y * image.width + x) + 3).join(","));
    const ink = row(0)[5];
    const paintedColumns = (y: number) => row(y).flatMap((pixel, i) => pixel === ink ? [i] : []);
    const deviations = [];
    for (let y = 0; y < image.height; y++) {
      const columns = paintedColumns(y);
      if (columns.join(",") !== "4,5,6") deviations.push({y, columns});
    }
    return {above: paintedColumns(0), composer: paintedColumns(composerRow), height: image.height,
      failedRows: deviations.length, firstFailures: deviations.slice(0, 5)};
  }, {data: png.toString("base64"), composerRow: overComposer - top});
}

for (const colorScheme of ["light", "dark"] as const) {
  test(`AT-479 paints both three-pixel dividers across the composer in ${colorScheme}`, async ({page, request}, info) => {
    test.skip(info.project.name !== "desktop", "dividers are hidden at phone width");
    await page.setViewportSize({width: 1440, height: 900});
    await page.emulateMedia({colorScheme});
    await openConversation(page, request);
    const composer = (await page.locator("form.composer").boundingBox())!;
    for (const side of ["nav", "aside"]) {
      const divider = page.locator(`${side} .panel-resizer`);
      await expect(divider).toBeVisible();
      const rect = (await divider.boundingBox())!;
      const seam = Math.round(rect.x + rect.width / 2);
      const y = Math.floor(composer.y + Math.min(22, composer.height / 2));
      const top = Math.floor(rect.y + 20);
      const bottom = Math.floor(rect.y + rect.height - 1);
      expect(y).toBeGreaterThan(top);
      expect(y).toBeLessThan(bottom);
      for (const activation of ["hover", "keyboard focus"]) {
        if (activation === "hover") {
          await page.evaluate(() => { if (document.activeElement instanceof HTMLElement) document.activeElement.blur(); });
          await page.mouse.move(seam + (side === "nav" ? -5 : 5), y);
          expect(await divider.evaluate(node => node.matches(":hover"))).toBe(true);
        } else {
          await page.mouse.move(1438, 898);
          await page.keyboard.press("Shift");
          await divider.focus();
          await expect(divider).toBeFocused();
          expect(await divider.evaluate(node => node.matches(":focus-visible"))).toBe(true);
        }
        const paint = await dividerPaint(page, seam, top, bottom, y);
        await info.attach(`${side} ${activation} paint`, {body: JSON.stringify({top, y, ...paint}), contentType: "application/json"});
        expect.soft(paint.composer, `${side} ${activation}: three painted pixels across the composer`).toEqual([4, 5, 6]);
        expect.soft(paint.failedRows, `${side} ${activation}: three painted pixels throughout the sampled divider`).toBe(0);
      }
    }
  });

  for (const width of [1440, 900, 390]) {
    test(`AT-479 channel and roster bounds and axe at ${width} ${colorScheme}`, async ({page, request}, info) => {
      test.skip((width === 390) !== (info.project.name === "phone"), "use the matching pointer and viewport project");
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await page.emulateMedia({colorScheme});
      await openConversation(page, request);
      const check = async (state: string) => {
        await expectLayoutBounds(page, info, state);
        const result = await new AxeBuilder({page}).options({resultTypes: ["violations"]})
          .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
        expect(result.violations, state).toEqual([]);
      };
      if (width === 390) {
        await expect(page.locator(".panel-resizer:visible")).toHaveCount(0);
        await check("phone conversation");
        await page.getByRole("button", {name: "Members", exact: true}).click();
        await expect(page.getByRole("heading", {name: "Members", exact: true})).toBeVisible();
        await check("phone roster");
      } else {
        await expect(page.locator(".panel-resizer:visible")).toHaveCount(2);
        await check("desktop conversation and roster");
      }
    });
  }
}

for (const {width, x, y} of [{width: 900, x: 216, y: 193}, {width: 1280, x: 894, y: 153}]) {
  test(`AT-479 the search result takes the divider-overlap click at ${width}`, async ({page, request}, info) => {
    test.skip(info.project.name !== "desktop", "divider and desktop search must overlap");
    await page.setViewportSize({width, height: 900});
    await openConversation(page, request);
    const search = page.getByRole("combobox", {name: "Search messages"});
    await search.fill("Status update");
    await search.press("Enter");
    await expect(page.locator(".search-dropdown .search-result").first()).toBeVisible();
    const inspectHit = () => page.evaluate(({x, y}) => {
      const at = (node: Element) => {
        const r = node.getBoundingClientRect();
        return r.left <= x && x < r.right && r.top <= y && y < r.bottom;
      };
      const result = [...document.querySelectorAll(".search-dropdown .search-result")].find(at);
      const divider = [...document.querySelectorAll(".panel-resizer")].find(at);
      const hit = document.elementFromPoint(x, y)?.closest(".search-result, .panel-resizer");
      return {divider: Boolean(divider), result: result?.textContent?.match(/Status update \d+/)?.[0], resultTakesHit: hit === result};
    }, {x, y});
    const sample = await inspectHit();
    await info.attach("overlap geometry", {body: JSON.stringify({x, y, ...sample}), contentType: "application/json"});
    expect(sample.divider, "click lies in the divider hit strip").toBe(true);
    expect(sample.result, "click lies on a specific search result").toBeTruthy();
    await page.mouse.move(x, y);
    expect((await inspectHit()).resultTakesHit).toBe(true);
    await expect(page.locator(".panel-resizer:hover")).toHaveCount(0);
    await page.mouse.click(x, y);
    await expect(page.locator(".search-dropdown")).toBeHidden();
    await expect(page.locator("#message-scroller article:focus")).toContainText(sample.result!);
  });
}
