/**
 * Before landing a change that affects any of the following, run at428-webkit
 * for 100 attempts per project at 1440 and 390 px.
 *
 * - Conversation scroller pins, anchors, or placement.
 * - Virtual list setup, rendered range, measurement, or TanStack version.
 * - Focus keeper behavior or any page focus into the scroller.
 * - Scroller layout, including its box, paging controls, and unread bar.
 * - Playwright or WebKit version.
 *
 * The dedicated suite runs separately from the regular and install full suites.
 */
import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test} from "./csp-test";
import {armNativeTabScroll, expectNativeTabScroll} from "./native-tab-scroll";
import {seedLongDemo} from "./readscroll-test-setup";
import {openHistory, variableHeightHistory} from "./conversation-history-fixture";
import {expectWindowCount} from "./conversation-window";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;

test("AT-428 native Tab to Load older keeps the reader in view", async ({page, request}, info) => {
  await request.post(`${mock}/test/reset`);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  await seedLongDemo(request, 200, true);
  await openPaired(page);
  await expectPageConnected(page);
  const scroller = page.locator("#message-scroller");
  await expect(scroller.locator('li[data-message-id="msg_199"]')).toBeVisible();
  await expect(page.getByRole("button", {name: /^Jump to first unread:/})).toHaveCount(0);
  await scroller.focus();
  await expect(scroller).toBeFocused();
  await expect(page.getByRole("button", {name: "Load older messages", exact: true})).toBeAttached();
  await armNativeTabScroll(page, 2);
  const start = await test.step("setup: wait for two stable scroller frames", () => scroller.evaluate(async element => {
    const nextFrame = () => new Promise<{top: number; height: number; gap: number}>(resolve => {
      requestAnimationFrame(() => {
        const {scrollTop: top, scrollHeight: height, clientHeight} = element;
        resolve({top, height, gap: height - clientHeight - top});
      });
    });
    let before = await nextFrame();
    for (;;) {
      const current = await nextFrame();
      if (current.top === before.top && current.height === before.height) return current;
      before = current;
    }
  }));
  expect(start.top, "setup: a long channel open at its latest messages").toBeGreaterThan(0);
  expect(Math.abs(start.gap), "setup: the reader is following the latest message").toBeLessThanOrEqual(2);

  await page.keyboard.press("Tab");
  await expectNativeTabScroll(page, start.top, info, 2);
});

test("AT438 WebKit wheel autoload holds a variable-height article through a deferred correction", async ({page, request}, info) => {
  await openHistory(page, request, variableHeightHistory("An earlier note or reply."));
  const root = page.locator("#message-scroller");
  await root.hover();
  await expect.poll(() => root.evaluate(async element => {
    if (element.scrollTop !== 8) {
      element.scrollTop = 8;
      element.dispatchEvent(new Event("scroll"));
    }
    const height = element.scrollHeight;
    await new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done())));
    return element.scrollTop === 8 && element.scrollHeight === height;
  }), {message: "the original window is settled just above the top"}).toBe(true);
  await expectWindowCount(page, 100);

  let releasePage!: () => void;
  const wheelLanded = new Promise<void>(done => { releasePage = done; });
  await page.exposeFunction("at438WheelLanded", releasePage);
  await page.route(url => url.pathname.endsWith("/api/v1/messages") && url.searchParams.has("at_or_before_sequence"), async route => {
    // An upward wheel can start loading on the way to zero. Let the page
    // commit as soon as the native scroll lands and the original row is read.
    await wheelLanded;
    await route.continue();
  });
  const sampled = root.evaluate(element => new Promise<{
    id?: string;
    landed?: number;
    commitAge?: number;
    first?: number;
    settled?: number;
    settledAge?: number;
  }>(resolve => {
    const list = element.querySelector(".message-list")!;
    const windowCount = () => list.getAttribute("data-window-count");
    const viewportTop = () => element.getBoundingClientRect().top;
    const row = (id: string) => element.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(id)}"] article`);
    const offset = (id: string) => (row(id)?.getBoundingClientRect().top ?? Number.NaN) - viewportTop();
    let wheelAt: number | undefined;
    let held: {id: string; top: number} | undefined;
    const observation: Parameters<typeof resolve>[0] = {};
    element.addEventListener("wheel", event => {
      if (event.isTrusted && event.deltaY < 0) wheelAt = performance.now();
    }, {capture: true});
    element.addEventListener("scroll", () => {
      if (held || wheelAt === undefined || element.scrollTop !== 0 || windowCount() !== "100") return;
      const top = viewportTop();
      const bottom = element.getBoundingClientRect().bottom;
      const article = [...list.querySelectorAll<HTMLElement>("li[data-message-id] article")].find(item => {
        const box = item.getBoundingClientRect();
        return box.bottom > top && box.top < bottom;
      });
      if (!article) return;
      const id = article.closest<HTMLElement>("li[data-message-id]")!.dataset.messageId!;
      held = {id, top: offset(id)};
      observation.id = id;
      observation.landed = element.scrollTop;
      const callbacks = window as unknown as {at438WheelLanded: () => Promise<void>};
      void callbacks.at438WheelLanded();
    }, {capture: true});
    const observer = new MutationObserver(() => {
      if (windowCount() !== "200" || wheelAt === undefined) return;
      observer.disconnect();
      observation.commitAge = performance.now() - wheelAt;
      if (!held) return resolve(observation);
      const {id, top} = held;
      const wheel = wheelAt;
      requestAnimationFrame(() => {
        observation.first = offset(id) - top;
        const settle = (now: number) => {
          if (now - wheel < 180) return requestAnimationFrame(settle);
          requestAnimationFrame(() => {
            observation.settled = offset(id) - top;
            observation.settledAge = performance.now() - wheel;
            resolve(observation);
          });
        };
        requestAnimationFrame(settle);
      });
    });
    observer.observe(list, {attributes: true, attributeFilter: ["data-window-count"]});
    element.dataset.at438Sampler = "ready";
  }));
  await expect(root).toHaveAttribute("data-at438-sampler", "ready");
  await page.mouse.wheel(0, -120);
  await expectWindowCount(page, 200);
  const observation = await sampled;
  await info.attach("at438-wheel-autoload.json", {body: JSON.stringify(observation, null, 2), contentType: "application/json"});

  expect(observation.landed, "the native wheel reaches the top of the original page").toBe(0);
  expect(observation.commitAge, "the autoload commits before the wheel correction can flush").toBeLessThan(150);
  expect(Math.abs(observation.first ?? Number.NaN), "first painted frame holds the reader's place").toBeLessThanOrEqual(1);
  expect(Math.abs(observation.settled ?? Number.NaN), "the held correction flushes without displacing the reader").toBeLessThanOrEqual(1);
});
