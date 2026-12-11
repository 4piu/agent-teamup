import AxeBuilder from "./axe";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {expectLayoutBounds} from "./bounds";
import {cardEdit} from "./member-card-helpers";
import {openSettings} from "./phone-controls";
import {expect, test, type Locator, type Page, type TestInfo} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const axeTags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];

async function settle(page: Page) {
  await page.evaluate(async () => {
    await Promise.all(document.getAnimations().filter(animation => animation.effect?.getTiming().iterations !== Infinity)
      .map(animation => animation.finished.catch(() => undefined)));
    await new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done())));
  });
}

async function scan(page: Page, info: TestInfo, name: string) {
  await expectLayoutBounds(page, info, name);
  const result = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(axeTags).analyze();
  expect(result.violations, `${name}: accessibility scan`).toEqual([]);
}

async function cuePresentation(wrap: Locator, side: "left" | "right") {
  const cue = wrap.locator(`.settings-tab-cue[data-side="${side}"]`);
  await expect(cue).toBeVisible();
  const values = await cue.evaluate((button, selectedSide) => {
    const box = button.getBoundingClientRect();
    const icon = button.querySelector("svg")!.getBoundingClientRect();
    const style = getComputedStyle(button);
    const wrapper = button.parentElement!;
    const cover = getComputedStyle(wrapper, selectedSide === "left" ? "::before" : "::after");
    const tab = wrapper.querySelector<HTMLElement>("[role=tab]")!.getBoundingClientRect();
    const probe = document.createElement("span");
    probe.style.backgroundColor = "var(--surface-raised)";
    wrapper.append(probe);
    const surface = getComputedStyle(probe).backgroundColor;
    probe.remove();
    const linear = (color: string) => {
      const values = color.match(/-?\d*\.?\d+(?:e[+-]?\d+)?%?/gi) ?? [];
      const number = (value: string, scale = 1) => parseFloat(value) * (value.endsWith("%") ? scale / 100 : 1);
      const alpha = number(values[3] ?? "1", 1);
      if (color.startsWith("rgb")) {
        const channels = values.slice(0, 3).map(value => number(value, 255) / 255).map(value =>
          value <= .04045 ? value / 12.92 : ((value + .055) / 1.055) ** 2.4);
        return {channels, alpha};
      }
      let L = number(values[0] ?? "0", 1), a: number, b: number;
      if (color.startsWith("oklch")) {
        const chroma = number(values[1] ?? "0", .4);
        const hue = number(values[2] ?? "0") * Math.PI / 180;
        a = chroma * Math.cos(hue); b = chroma * Math.sin(hue);
      } else {
        a = number(values[1] ?? "0", .4); b = number(values[2] ?? "0", .4);
      }
      const l = (L + .3963377774 * a + .2158037573 * b) ** 3;
      const m = (L - .1055613458 * a - .0638541728 * b) ** 3;
      const s = (L - .0894841775 * a - 1.291485548 * b) ** 3;
      const channels = [
        4.0767416621 * l - 3.3077115913 * m + .2309699292 * s,
        -1.2684380046 * l + 2.6097574011 * m - .3413193965 * s,
        -.0041960863 * l - .7034186147 * m + 1.707614701 * s,
      ].map(value => Math.min(1, Math.max(0, value)));
      return {channels, alpha};
    };
    const luminance = (channels: number[]) => .2126 * channels[0] + .7152 * channels[1] + .0722 * channels[2];
    const foreground = linear(style.color);
    const translucent = linear(style.backgroundColor);
    const behind = linear(cover.backgroundColor);
    const raised = linear(surface);
    const composite = translucent.channels.map((value, index) => value * translucent.alpha + behind.channels[index] * (1 - translucent.alpha));
    const foregroundLuminance = luminance(foreground.channels);
    const backgroundLuminance = luminance(composite);
    const contrast = (Math.max(foregroundLuminance, backgroundLuminance) + .05) / (Math.min(foregroundLuminance, backgroundLuminance) + .05);
    return {
      button: {x: box.x, y: box.y, width: box.width, height: box.height},
      tab: {x: tab.x, y: tab.y, width: tab.width, height: tab.height},
      icon: {x: icon.x, y: icon.y, width: icon.width, height: icon.height},
      radius: style.borderRadius,
      border: {width: style.borderTopWidth, style: style.borderTopStyle, color: style.borderTopColor},
      background: style.backgroundColor,
      foreground: style.color,
      contrast,
      cover: {
        content: cover.content,
        width: parseFloat(cover.width) || 0,
        image: cover.backgroundImage,
        color: cover.backgroundColor,
        opacity: behind.alpha,
        elementOpacity: parseFloat(cover.opacity),
        surface,
        surfaceDifference: Math.max(...behind.channels.map((value, index) => Math.abs(value - raised.channels[index]))),
      },
    };
  }, side);
  expect(values.icon.width, `${side}: 16 px chevron width`).toBeCloseTo(16, 1);
  expect(values.icon.height, `${side}: 16 px chevron height`).toBeCloseTo(16, 1);
  expect(Math.abs(values.icon.x + values.icon.width / 2 - (values.button.x + values.button.width / 2)), `${side}: horizontal centre`).toBeLessThanOrEqual(.5);
  expect(Math.abs(values.icon.y + values.icon.height / 2 - (values.button.y + values.button.height / 2)), `${side}: vertical centre`).toBeLessThanOrEqual(.5);
  expect(values.button.width, `${side}: round button`).toBeCloseTo(values.button.height, 1);
  expect(values.radius, `${side}: button uses the specified circular radius`).toBe("50%");
  expect(Math.abs(values.button.y + values.button.height / 2 - (values.tab.y + values.tab.height / 2)), `${side}: button aligns with the tab labels`).toBeLessThanOrEqual(.5);
  expect(values.border.width, `${side}: outline width`).toBe("1px");
  expect(values.border.style, `${side}: outline style`).toBe("solid");
  expect(values.background, `${side}: button has a fill`).not.toBe("rgba(0, 0, 0, 0)");
  expect(values.contrast, `${side}: chevron contrast (${values.foreground} on ${values.background})`).toBeGreaterThanOrEqual(3);
  expect(values.cover.content, `${side}: solid edge is present`).not.toBe("none");
  expect(values.cover.width, `${side}: solid edge has width`).toBeGreaterThan(0);
  expect(values.cover.image, `${side}: solid edge has no gradient`).toBe("none");
  expect(values.cover.opacity, `${side}: cover is opaque (${values.cover.color})`).toBe(1);
  expect(values.cover.elementOpacity, `${side}: cover element itself is opaque`).toBe(1);
  expect(values.cover.surfaceDifference, `${side}: cover ${values.cover.color} matches raised surface ${values.cover.surface}`).toBeLessThanOrEqual(.001);
}

async function offset(strip: Locator) {
  return strip.evaluate(element => Math.abs(element.scrollLeft));
}

async function exercise(page: Page, wrap: Locator, label: string) {
  const strip = wrap.locator(".settings-tabs");
  if (!await strip.evaluate(element => element.scrollWidth > element.clientWidth)) {
    await wrap.evaluate(element => { element.style.maxWidth = "300px"; });
    await settle(page);
  }
  await expect.poll(() => strip.evaluate(element => element.scrollWidth > element.clientWidth), {message: `${label}: strip overflows`}).toBe(true);
  expect(await strip.evaluate(element => getComputedStyle(element).scrollbarWidth), `${label}: scrollbar hidden`).toBe("none");
  expect(await strip.evaluate(element => getComputedStyle(element, "::-webkit-scrollbar").display), `${label}: WebKit scrollbar hidden`).toBe("none");
  expect(await page.locator("#message-scroller").evaluate(element => getComputedStyle(element).scrollbarWidth), `${label}: other scrollers remain thin`).toBe("thin");

  await strip.evaluate(element => element.scrollTo({left: 0, behavior: "auto"}));
  await settle(page);
  const towardEnd = wrap.locator('.settings-tab-cue[data-side="right"]');
  await expect(towardEnd).toBeVisible();
  await cuePresentation(wrap, "right");
  await towardEnd.click();
  await expect.poll(() => offset(strip), {message: `${label}: right arrow scrolls`}).toBeGreaterThan(4);
  const afterArrow = await offset(strip);
  await cuePresentation(wrap, "left");
  await expect(wrap.locator('.settings-tab-cue[data-side="right"]')).toBeVisible();
  await wrap.locator('.settings-tab-cue[data-side="left"]').click();
  await expect.poll(() => offset(strip), {message: `${label}: left arrow scrolls back`}).toBeLessThan(afterArrow);

  await strip.evaluate(element => element.scrollTo({left: 0, behavior: "auto"}));
  await strip.hover();
  await page.mouse.wheel(180, 0);
  await expect.poll(() => offset(strip), {message: `${label}: wheel scrolls`}).toBeGreaterThan(4);

  const tabs = strip.getByRole("tab");
  const last = tabs.last();
  await strip.evaluate(element => element.scrollTo({left: 0, behavior: "auto"}));
  await settle(page);
  await last.evaluate(element => element.focus({preventScroll: true}));
  const beforeEnter = await Promise.all([strip.boundingBox(), last.boundingBox()]);
  expect(beforeEnter[0] && beforeEnter[1] && beforeEnter[1].x + beforeEnter[1].width > beforeEnter[0].x + beforeEnter[0].width + 1,
    `${label}: target remains clipped before activation`).toBe(true);
  await page.keyboard.press("Enter");
  await expect(last).toHaveAttribute("aria-selected", "true");
  await expect.poll(async () => {
    const stripBox = await strip.boundingBox();
    const tabBox = await last.boundingBox();
    return !!stripBox && !!tabBox && tabBox.x >= stripBox.x - 1 && tabBox.x + tabBox.width <= stripBox.x + stripBox.width + 1;
  }, {message: `${label}: selected tab scrolls into view`}).toBe(true);

  await strip.evaluate(element => element.scrollTo({left: 0, behavior: "auto"}));
  await settle(page);
  await page.locator("html").evaluate(element => element.setAttribute("dir", "rtl"));
  await settle(page);
  const mirrored = wrap.locator('.settings-tab-cue[data-side="right"]');
  await expect(mirrored, `${label}: inline-end cue appears at the RTL start`).toBeVisible();
  const cueBox = await mirrored.boundingBox();
  const wrapBox = await wrap.boundingBox();
  expect(cueBox!.x, `${label}: inline-end cue mirrors to the physical left`).toBeLessThan(wrapBox!.x + wrapBox!.width / 2);
  await page.locator("html").evaluate(element => element.setAttribute("dir", "ltr"));
  await settle(page);
}

for (const width of [1440, 900, 390]) {
  for (const theme of ["light", "dark"] as const) {
    test(`${width} px ${theme}: Settings and Picture arrowed strips`, async ({page, request}, info) => {
      test.skip(info.project.name !== "desktop", "the case owns its viewport matrix");
      test.setTimeout(120_000);
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await page.emulateMedia({colorScheme: theme});
      await request.post(`${mock}/test/reset`);
      await request.post(`${mock}/test/seed-demo`);
      await openPaired(page);
      await expectPageConnected(page);

      await openSettings(page);
      const settings = page.getByRole("dialog", {name: "Settings", exact: true});
      await exercise(page, settings.locator(":scope > .settings-tabs-wrap"), `${width} ${theme} Settings`);
      await scan(page, info, `${width} ${theme} Settings`);
      await settings.getByRole("button", {name: "Close", exact: true}).click();

      const members = page.getByRole("button", {name: "Members", exact: true});
      if (width <= 640 && await members.getAttribute("aria-expanded") !== "true") await members.click();
      await cardEdit(page, "Codex 01a0b89d", "Edit details");
      const details = page.getByRole("dialog").filter({has: page.getByRole("group", {name: "Picture", exact: true})});
      const picture = details.locator(".picture-tabs-wrap");
      await exercise(page, picture, `${width} ${theme} Picture`);
      await scan(page, info, `${width} ${theme} Picture`);
    });
  }
}
