import AxeBuilder from "./axe";
import {boundsFindings} from "./bounds";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";
import {settleSeen} from "./seen-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

type ViewportSetter = (height: number, offsetTop: number) => void;

test.use({viewport: {width: 390, height: 620}, isMobile: true, hasTouch: true});

test.beforeEach(async ({page, request}) => {
  // Model a phone keyboard that both shortens and pans the visual viewport.
  // The layout viewport stays at 620px while the visible box is 360px tall
  // and begins below its top edge.
  await page.addInitScript(() => {
    const events = new EventTarget();
    const viewport = {
      height: innerHeight,
      width: innerWidth,
      offsetTop: 0,
      offsetLeft: 0,
      pageTop: 0,
      pageLeft: 0,
      scale: 1,
      addEventListener: events.addEventListener.bind(events),
      removeEventListener: events.removeEventListener.bind(events),
      dispatchEvent: events.dispatchEvent.bind(events),
    };
    Object.defineProperty(window, "visualViewport", {value: viewport, configurable: true});
    (window as unknown as {__setMentionGeometryViewport: ViewportSetter}).__setMentionGeometryViewport = (height, offsetTop) => {
      viewport.height = height;
      viewport.offsetTop = offsetTop;
      viewport.pageTop = offsetTop;
      events.dispatchEvent(new Event("resize"));
      events.dispatchEvent(new Event("scroll"));
    };
  });
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const template = snapshot.members[0];
  const extra = Array.from({length: 10}, (_, index) => ({...template, id: `MENTION_GEOMETRY_${index}`, display_name: `mention-geometry Person ${index}`}));
  snapshot.members.push(...extra);
  snapshot.live.members.push(...structuredClone(extra));
  snapshot.through_sequence++;
  await request.post(`${mock}/test/snapshot`, {data: snapshot});
  await openPaired(page);
  await expectPageConnected(page);
  await settleSeen(page);
});

async function openKeyboardViewport(page: Page) {
  await page.evaluate(() => {
    (window as unknown as {__setMentionGeometryViewport: ViewportSetter}).__setMentionGeometryViewport(360, 80);
  });
  const frame = page.locator(".authenticated-frame");
  await expect.poll(() => frame.evaluate(element => element.getBoundingClientRect().top)).toBe(80);
  await expect.poll(() => frame.evaluate(element => element.getBoundingClientRect().height)).toBe(360);
}

for (const theme of ["light", "dark"] as const) {
  test(`mention list stays inside the panned keyboard viewport in ${theme}`, async ({page}, testInfo) => {
    test.skip(testInfo.project.name !== "phone", "the phone project owns the 390px keyboard geometry");
    await page.evaluate(value => document.documentElement.dataset.theme = value, theme);
    await openKeyboardViewport(page);

    const message = page.getByRole("textbox", {name: "Message", exact: true});
    await message.fill("A tall draft\nline two\nline three\nline four\nline five\n@");
    const list = page.getByRole("listbox", {name: "Members to mention", exact: true});
    await expect(list).toBeVisible();
    await expect(list.getByRole("option")).toHaveCount(16);
    await list.evaluate(async element => {
      await Promise.all(element.getAnimations().map(animation => animation.finished.catch(() => undefined)));
    });

    const geometry = await list.evaluate(element => {
      const listBox = element.getBoundingClientRect();
      const composer = document.querySelector(".composer")!.getBoundingClientRect();
      const viewport = window.visualViewport!;
      return {
        list: {top: listBox.top, bottom: listBox.bottom, height: listBox.height},
        composerTop: composer.top,
        visibleTop: viewport.offsetTop,
        visibleBottom: viewport.offsetTop + viewport.height,
        scrolls: element.scrollHeight > element.clientHeight + 1,
      };
    });
    expect(geometry.list.top, `list starts 8px below the visible top: ${JSON.stringify(geometry)}`).toBeGreaterThanOrEqual(geometry.visibleTop + 7);
    expect(geometry.list.bottom, `list stays above the message box: ${JSON.stringify(geometry)}`).toBeLessThanOrEqual(geometry.composerTop);
    expect(geometry.composerTop - geometry.list.bottom, `list keeps its existing place on the message box: ${JSON.stringify(geometry)}`).toBeLessThanOrEqual(7);
    expect(geometry.list.bottom, `list remains inside the visible keyboard viewport: ${JSON.stringify(geometry)}`).toBeLessThanOrEqual(geometry.visibleBottom + 1);
    expect(geometry.scrolls, `extra mention rows scroll inside the capped list: ${JSON.stringify(geometry)}`).toBe(true);

    for (let press = 0; press < 12; press++) await message.press("ArrowDown");
    const activeId = await message.getAttribute("aria-activedescendant");
    expect(activeId, "ArrowDown leaves an active mention option").toBeTruthy();
    const active = page.locator(`#${activeId}`);
    await expect(active).toHaveAttribute("aria-selected", "true");
    const activeGeometry = await active.evaluate(element => {
      const option = element.getBoundingClientRect();
      const listBox = element.closest('[role="listbox"]')!.getBoundingClientRect();
      return {optionTop: option.top, optionBottom: option.bottom, listTop: listBox.top, listBottom: listBox.bottom};
    });
    expect(activeGeometry.optionTop, `active option starts inside the list: ${JSON.stringify(activeGeometry)}`).toBeGreaterThanOrEqual(activeGeometry.listTop - 1);
    expect(activeGeometry.optionBottom, `active option ends inside the list: ${JSON.stringify(activeGeometry)}`).toBeLessThanOrEqual(activeGeometry.listBottom + 1);
  });

  test(`every mention arrow moves once and the active row is highlighted in ${theme}`, async ({page}, testInfo) => {
    test.skip(testInfo.project.name !== "phone", "the phone project owns the real-key and real-cascade case");
    await page.evaluate(value => document.documentElement.dataset.theme = value, theme);
    await openKeyboardViewport(page);

    const message = page.getByRole("textbox", {name: "Message", exact: true});
    await message.fill("A tall draft\nline two\nline three\nline four\nline five\n@");
    const list = page.getByRole("listbox", {name: "Members to mention", exact: true});
    const options = list.getByRole("option");
    await expect(list).toBeVisible();
    await expect(options).toHaveCount(16);
    await list.evaluate(async element => {
      await Promise.all(element.getAnimations().map(animation => animation.finished.catch(() => undefined)));
    });

    const activeIndex = () => options.evaluateAll(rows => rows.findIndex(row => row.getAttribute("aria-selected") === "true"));
    await expect.poll(activeIndex, "the list starts on its first option").toBe(0);
    const active = options.nth(0);
    const colours = await active.evaluate(element => {
      const probe = document.createElement("span");
      probe.style.background = "var(--accent)";
      document.body.append(probe);
      const result = {
        active: getComputedStyle(element).backgroundColor,
        accent: getComputedStyle(probe).backgroundColor,
      };
      probe.remove();
      return result;
    });
    expect.soft(colours.active, `the active option paints the page's accent: ${JSON.stringify(colours)}`).toBe(colours.accent);
    expect.soft(colours.active, "the active option is visibly marked").not.toMatch(/^(rgba\(0, 0, 0, 0\)|transparent)$/);

    const observed: number[] = [];
    for (const key of ["ArrowDown", "ArrowDown", "ArrowUp", "ArrowUp", "ArrowUp", "ArrowDown"] as const) {
      await message.press(key);
      observed.push(await activeIndex());
    }
    expect.soft(observed, "each real arrow key moves once, including the first, and wraps").toEqual([1, 2, 1, 0, 15, 0]);

    const findings = await boundsFindings(page, `mention-hit-target mention list ${theme}`, ".mention-picker");
    expect(findings.map(finding => `${finding.kind}: ${finding.elements.join(" | ")} (${finding.note})`), "mention-list layout bounds").toEqual([]);
    const axe = await new AxeBuilder({page}).include(".mention-picker").analyze();
    expect(axe.violations, "mention-list accessibility scan").toEqual([]);
  });
}
