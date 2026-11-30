import {openPaired} from "./auth-helpers";
import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {memberCard, openMemberCard, personRow} from "./member-card-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const worker = "opencode-worker a1b2c3";
type Observation = {texts: string[]; left: number; closeStarted: number; firstGone: number; reopened: boolean; lostDuringRest: boolean};
declare global {
  interface Window {at351: {state: Observation; observer: MutationObserver; sample: () => void}}
}
async function control(request: APIRequestContext, action: "start" | "stop" | "grow") {
  const response = await request.post(`${mock}/test/member-hover`, {data: {action}});
  expect(response.ok(), `hover fixture ${action}`).toBe(true);
  return response.json();
}
async function load(page: Page) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
}
test.beforeEach(async ({request}, info) => {
  test.skip(info.project.name !== "desktop", "HC hover rules apply to pointer popovers");
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
});
test.afterEach(async ({request}) => {
  // Stops the interval even after a failed assertion; reset also stops it.
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
});

for (const width of [1440, 900]) {
  for (const corner of ["top-left", "top-right", "bottom-left", "bottom-right"]) {
    test(`AT-351 B-1 ${width} ${corner}: outer padding holds the card open`, async ({page}, info) => {
      await page.setViewportSize({width, height: 900});
      await load(page);
      const card = await openMemberCard(page, personRow(page, worker));
      // Probe the settled outer padding, rather than a moving scale-in edge.
      await card.evaluate(element => Promise.all(element.getAnimations().map(animation => animation.finished)));
      const box = (await card.boundingBox())!;
      const point = {x: corner.endsWith("left") ? box.x + 2 : box.x + box.width - 2,
        y: corner.startsWith("top") ? box.y + 2 : box.y + box.height - 2};
      // Verify the fixture reaches the outer box, outside the content event target.
      const hit = await page.evaluate(({x, y}) => {
        const element = document.elementFromPoint(x, y);
        return {card: Boolean(element?.closest(".member-card")), content: Boolean(element?.closest(".member-card-content"))};
      }, point);
      // Rounded paint can leave a geometric border-box corner unhittable;
      // HC-1 still defines that position as inside. Preserve that diagnostic.
      expect(hit.content, "point is outside the inner content box").toBe(false);
      await info.attach("corner-hit", {body: JSON.stringify({box, point, hit}), contentType: "application/json"});
      await page.mouse.move(point.x, point.y);
      await page.waitForTimeout(1000);
      await expect(card).toBeVisible();
      await page.screenshot({path: info.outputPath("padding.png")});
    });
  }
}

test("AT-351 B-2: 500 ms managed activity updates cannot hold or reopen a departed card", async ({page, request}, info) => {
  await page.setViewportSize({width: 1440, height: 900});
  await control(request, "start");
  await load(page);
  const card = await openMemberCard(page, personRow(page, worker));
  await card.locator(".member-card-name").hover();
  // Browser-owned observation verifies rendered activity and continuous absence,
  // including brief reopenings that an end-of-wait assertion would miss.
  await page.evaluate(() => {
    const state: Observation = {texts: [], left: 0, closeStarted: 0, firstGone: 0, reopened: false, lostDuringRest: false};
    const sample = () => {
      const card = document.querySelector(".member-card");
      const text = card?.querySelector(".worker-activity")?.textContent;
      if (text && !state.texts.includes(text)) state.texts.push(text);
      if (!state.left && !card) state.lostDuringRest = true;
      if (state.left && card?.matches("[data-ending-style],[data-closed],[data-closing]" ) && !state.closeStarted) state.closeStarted = performance.now();
      if (state.left && !card && !state.firstGone) state.firstGone = performance.now();
      if (state.firstGone && card) state.reopened = true;
    };
    const observer = new MutationObserver(sample);
    observer.observe(document.body, {subtree: true, childList: true, characterData: true, attributes: true});
    sample();
    Object.assign(window, {at351: {state, observer, sample}});
  });
  await page.waitForTimeout(2000);
  await expect(card).toBeVisible();
  const texts = await page.evaluate(() => window.at351.state.texts);
  expect(texts.length, "activity changed on the rendered card during the 2 s rest").toBeGreaterThanOrEqual(4);
  const empty = {x: 700, y: 850};
  expect(await page.evaluate(({x, y}) => Boolean(document.elementFromPoint(x, y)?.closest(".member-card, .member-avatar-button")), empty)).toBe(false);
  expect(await page.evaluate(() => Boolean(document.activeElement?.closest(".member-card")))).toBe(false);
  await page.evaluate(({x, y}) => {
    // Start the deadline at the actual pointer event, excluding tool/IPC time.
    const left = (event: PointerEvent) => {
      if (event.clientX !== x || event.clientY !== y) return;
      window.at351.state.left = performance.now();
      window.at351.sample();
      document.removeEventListener("pointermove", left, true);
    };
    document.addEventListener("pointermove", left, true);
  }, empty);
  await page.mouse.move(empty.x, empty.y);
  // Preserve the 400 ms close-start deadline; allow the specified 120 ms close
  // and one rendered frame, then observe a full 3 s absence interval.
  await page.waitForTimeout(3550);
  const observation = await page.evaluate(() => {
    const {state, observer, sample} = window.at351;
    sample(); observer.disconnect(); return state;
  });
  const fixture = await control(request, "stop");
  await info.attach("hover-observation", {body: JSON.stringify({observation, fixture}, null, 2), contentType: "application/json"});
  expect(observation.lostDuringRest, "card stays open during activity updates before leaving").toBe(false);
  expect(observation.left, "empty-space pointer event recorded").toBeGreaterThan(0);
  expect(observation.firstGone, "card disappeared after pointer leave").toBeGreaterThan(0);
  expect(observation.closeStarted, "closing state recorded before removal").toBeGreaterThan(0);
  expect(observation.closeStarted - observation.left).toBeLessThanOrEqual(400);
  expect(observation.firstGone - observation.closeStarted).toBeLessThanOrEqual(150);
  expect(observation.reopened, "no reopening during continuing activity updates").toBe(false);
  await expect(memberCard(page)).toHaveCount(0);
});

test("AT-351 B-3: a bottom-edge card grows away from its avatar and scrolls inside", async ({page, request}, info) => {
  await page.setViewportSize({width: 1440, height: 900});
  // Start with a short report that fits above the avatar. The full demo report
  // is already taller than that space and legitimately opens to the left,
  // which never exercises the specified above/below growth transition.
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  for (const list of [snapshot.members, snapshot.live.members]) {
    const member = list.find((item: {id: string}) => item.id === "mem_worker1");
    member.runtime = null;
    member.worker.context = null;
    member.activity.observed_at = null;
  }
  expect((await request.post(`${mock}/test/snapshot`, {data: snapshot})).ok()).toBe(true);
  await load(page);
  const row = personRow(page, worker);
  const trigger = row.locator(".member-avatar-button");
  const original = (await trigger.boundingBox())!;
  // Put the real roster avatar near the bottom by resizing the viewport before
  // opening; no injected positioning styles or synthetic pointer events.
  await page.setViewportSize({width: 1440, height: Math.ceil(original.y + original.height + 24)});
  await trigger.scrollIntoViewIfNeeded();
  const anchor = (await trigger.boundingBox())!;
  expect(page.viewportSize()!.height - anchor.y - anchor.height).toBeLessThanOrEqual(80);
  const card = await openMemberCard(page, row);
  await expect(card).toHaveAttribute("data-side", "top");
  // Compare settled boxes on both sides of the growth; retain the strict 1px limit.
  await card.evaluate(element => Promise.all(element.getAnimations().map(animation => animation.finished)));
  const before = (await card.boundingBox())!;
  await control(request, "grow");
  await expect(card.locator(".member-usage-block")).toHaveCount(24);
  // Read settled geometry, with soft checks retaining all placement failures.
  await page.waitForTimeout(300);
  const after = (await card.boundingBox())!;
  expect.soft(await card.getAttribute("data-side")).toBe("top");
  expect.soft(Math.abs(after.x - before.x), "left edge stays fixed").toBeLessThanOrEqual(1);
  expect.soft(Math.abs(after.y + after.height - before.y - before.height), "edge next to avatar stays fixed").toBeLessThanOrEqual(1);
  expect.soft(after.y, "growth goes upward, away from avatar").toBeLessThanOrEqual(before.y + 1);
  const scroll = await card.evaluate(element => {
    const el = element as HTMLElement;
    const css = getComputedStyle(el);
    el.scrollTop = 100;
    return {height: el.clientHeight, content: el.scrollHeight, top: el.scrollTop, overflow: css.overflowY,
      maxHeight: parseFloat(css.maxHeight), boxHeight: el.getBoundingClientRect().height};
  });
  expect.soft(scroll.content).toBeGreaterThan(scroll.height);
  expect.soft(scroll.overflow).toMatch(/auto|scroll/);
  expect.soft(scroll.top, "card itself scrolls").toBeGreaterThan(0);
  expect.soft(scroll.boxHeight).toBeLessThanOrEqual(scroll.maxHeight + 1);
  expect.soft(after.y).toBeGreaterThanOrEqual(0);
  expect.soft(after.y + after.height).toBeLessThanOrEqual(page.viewportSize()!.height);
  await info.attach("growth-geometry", {body: JSON.stringify({anchor, before, after, scroll}, null, 2), contentType: "application/json"});
  await page.screenshot({path: info.outputPath("grown-card.png")});
});
