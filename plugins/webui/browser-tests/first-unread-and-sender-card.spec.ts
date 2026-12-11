import {openPaired} from "./auth-helpers";
import AxeBuilder from "./axe";
import {expectLayoutBounds} from "./bounds";
import {expect, test, type APIRequestContext, type Locator, type Page} from "./csp-test";
import {closeMemberCard, memberCard, openMemberCard, personRow} from "./member-card-helpers";
import {navigation, pane} from "./readscroll-fixture";
import {replyReceipt} from "./receipt-fixture";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const names = ["Codex 01a0b89d", "Claude 98d7fe32"];
const article = (page: Page, n: number) => page.locator(`#message-scroller [data-message-id="history_${n}"] article`);
const nameButton = (page: Page, n: number) => article(page, n).getByRole("button", {name: names[n % 2], exact: true, includeHidden: true});

async function waitForCardToSettle(card: Locator) {
  // Scan the rendered colors after the card's opening opacity transition.
  await expect.poll(() => card.evaluate(element => ({
    opacity: Number(getComputedStyle(element).opacity),
    moving: element.getAnimations().some(animation => animation.pending || animation.playState === "running"),
  }))).toEqual({opacity: 1, moving: false});
}

async function audit(page: Page, info: Parameters<typeof expectLayoutBounds>[1], label: string) {
  await expectLayoutBounds(page, info, label);
  const result = await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect(result.violations, label).toEqual([]);
}

async function openAtUnread(page: Page, request: APIRequestContext, unread: number, theme: "light" | "dark") {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  const last = 200 + unread;
  const history = Array.from({length: last}, (_, i) => ({
    id: `history_${i + 1}`, accepted_sequence: i + 1,
    sender_member_id: i % 2 ? "mem_codex" : "mem_claude", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], priority: "normal", reply_to_message_id: null,
    content: {format: "text/plain", text: `Conversation message ${i + 1}.`},
    created_at: new Date(Date.UTC(2026, 9, 12, 10) + i * 1000).toISOString(),
    read_state: [replyReceipt("human_self", i < 200 ? "2026-10-22T12:00:00Z" : null)],
  }));
  expect((await request.post(`${mock}/test/mailbox`, {data: {
    history, inbox: {messages: history.slice(200), has_more: false, next_after_sequence: last, unseen_total: unread, unseen_urgent: 0},
  }})).ok()).toBe(true);
  // Start in the other channel so opening the app cannot already
  // reveal and mark the sole unread message before the test's click.
  await page.addInitScript(() => localStorage.setItem(
    'teamup.webui.v1:["prj_browser_test","/test-launch/","last-channel","human_self"]',
    JSON.stringify("chn_ops"),
  ));
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
  await expect(page.locator("#messages-heading")).toHaveText("# ops");
  await navigation(page);
  await page.getByRole("button", {name: new RegExp(`^Jump to first unread in # global: ${unread} unread message`)}).click();
  await expect(page.locator("#messages-heading")).toHaveText("# global");
  await expect(article(page, 201)).toBeFocused();
}

async function expectUnreadPlacement(page: Page, unread: number) {
  const tolerance = 4;
  const geometry = () => article(page, 201).evaluate((target, atEnd) => {
    const scroller = target.closest("#message-scroller")!;
    const top = scroller.getBoundingClientRect().top + scroller.clientTop;
    const inset = parseFloat(getComputedStyle(scroller).scrollPaddingTop);
    if (!atEnd) return Math.abs(target.getBoundingClientRect().top - top - inset);

    // The ordinary gap is the scroller's bottom padding plus the list's standard margin.
    // Resolve the spacing tokens without using the live list's margin or adding scroll range.
    const probe = document.createElement("div");
    probe.style.cssText = "position:fixed; visibility:hidden; height:calc(var(--space-4) + var(--space-2));";
    document.body.append(probe);
    const expectedGap = probe.getBoundingClientRect().height;
    probe.remove();

    const newest = target.closest("li")!;
    const gap = top + scroller.clientHeight - newest.getBoundingClientRect().bottom;
    const remaining = scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop;
    return Math.max(Math.abs(remaining), Math.abs(gap - expectedGap));
  }, unread === 1);
  await expect(pane(page)).toBeVisible();
  await expect.poll(geometry, {
    message: unread === 1 ? "newest message at the natural end with ordinary spacing" : "first unread aligned to the scroll inset",
  }).toBeLessThanOrEqual(tolerance);
}

for (const width of [1440, 900, 390]) {
  const phone = width === 390;
  test.describe(`conversation and member card at ${width}px`, () => {
    test.use({viewport: {width, height: phone ? 844 : 900}, isMobile: phone, hasTouch: phone});
    for (const theme of ["light", "dark"] as const) {
      test.describe(theme, () => {
        test.use({colorScheme: theme});
        for (const unread of [1, 40]) {
          test(`opening a channel at ${unread} unread messages`, async ({page, request}, info) => {
            test.skip(info.project.name === "phone", "the case supplies its own viewport and input");
            await openAtUnread(page, request, unread, theme);
            if (unread === 40) {
              await expectUnreadPlacement(page, unread);
              return;
            }

            await expect(article(page, 201)).toBeInViewport();
            await expect(article(page, 198)).toBeInViewport();
            await expectUnreadPlacement(page, unread);
            await audit(page, info, "first unread near the end");
            await page.screenshot({path: info.outputPath(`first-unread-${width}-${theme}.png`)});
          });
        }

        test("message sender and roster open the same member card", async ({page, request}, info) => {
          test.skip(info.project.name === "phone", "the case supplies its own viewport and input");
          await openAtUnread(page, request, 1, theme);
          const sender = nameButton(page, 201);
          await expect(sender).toHaveAttribute("aria-haspopup", "dialog");
          await expect(sender).toHaveAttribute("aria-expanded", "false");
          if (phone) await sender.tap();
          else await sender.press("Enter");
          const card = memberCard(page);
          const presentation = phone ? "member-sheet" : "member-card";
          await expect(card).toBeVisible();
          await expect(card).toContainClass(presentation);
          await expect(card).toContainText(names[1]);
          await expect(sender).toHaveAttribute("aria-expanded", "true");
          await waitForCardToSettle(card);
          await audit(page, info, "card opened from a message");
          await page.screenshot({path: info.outputPath(`message-sender-card-${width}-${theme}.png`)});
          await closeMemberCard(page);

          const avatar = article(page, 201).locator(".message-avatar-trigger");
          if (phone) await avatar.tap();
          else await avatar.click();
          await expect(card).toBeVisible();
          await expect(card).toContainClass(presentation);
          await expect(card).toContainText(names[1]);
          if (phone) await closeMemberCard(page);
          else {
            await avatar.click();
            await expect(card).toHaveCount(0);
            await sender.press("Space");
            await expect(card).toBeVisible();
            await expect(card).toContainClass(presentation);
            await closeMemberCard(page);
            await sender.click();
            await expect(card).toBeVisible();
            await expect(card).toContainClass(presentation);
            await sender.click();
            await expect(card).toHaveCount(0);
          }

          const roster = page.locator("#roster-panel");
          if (phone) await page.getByRole("button", {name: "Members", exact: true}).click();
          await expect(roster).toBeVisible();
          await audit(page, info, "member roster");
          const rosterCard = await openMemberCard(page, personRow(page, names[1]));
          await expect(rosterCard).toContainClass(presentation);
          await expect(rosterCard).toContainText(names[1]);
          await waitForCardToSettle(rosterCard);
          await audit(page, info, "card opened from the roster");
        });
      });
    }
  });
}
