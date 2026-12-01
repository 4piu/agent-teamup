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
