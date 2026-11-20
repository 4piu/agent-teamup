import {expect, test, type APIRequestContext, type Page} from "@playwright/test";
import {boundsFindings, type BoundsFinding} from "./bounds";
import {openPaired} from "./auth-helpers";
import {settleSeen} from "./seen-helpers";
import {messageAction, openChannelDetails} from "./message-actions";
import {prepareWorkerCard, seedCatalogRoom, settleOpening, settleScroll, surfaces, useMock} from "./catalog-surfaces";

// BOUNDS A-2 / BD-6(a): one walk over every screen the catalog reaches (channel view with messages, composer states, every Settings
// section, member card, worker panel tabs, channel details, search with results, dialogs and menus), at 1440, 900 and 390 px,
// light and dark. A finding fails the case for that screen and width; the findings are attached as JSON.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
useMock(mock);
const themes = ["light", "dark"] as const;

/** BD-6(a) screens the catalog has no scene for: the composer with a reply (and with Reply all's recipients) and channel details as a reader. */
const phoneWidth = (page: Page) => page.viewportSize()!.width < 600;
const replyScene = (action: "Reply" | "Reply all") => async (page: Page) => {
  const row = page.locator('[data-message-id="msg_real_eight"]');
  await row.scrollIntoViewIfNeeded();
  await messageAction(page, row, action);
  await expect(page.locator(".composer-reply")).toBeVisible();
  await page.waitForTimeout(300);
};
const extras: Array<{id: string; prepare?: (request: APIRequestContext) => Promise<void>; open: (page: Page) => Promise<void>}> = [
  {id: "composer-reply", open: replyScene("Reply")},
  {id: "composer-reply-all", open: replyScene("Reply all")},
  {id: "dialog-channel-details-reader",
    prepare: async (request) => {
      const room = await (await request.get(`${mock}/test/snapshot`)).json();
      await request.post(`${mock}/test/snapshot`, {data: {...room, caller: {role: "agent", member_id: "mem_codex"}}});
    },
    open: async (page) => {
      if (phoneWidth(page)) await page.getByRole("button", {name: "Channels", exact: true}).click();
      await openChannelDetails(page, page.locator(".channel-row").filter({has: page.locator(".channel-button").filter({hasText: /^# global$/})}), "# global");
      await expect(page.getByRole("dialog").last()).toBeVisible();
      await page.waitForTimeout(300);
    }}
];

for (const width of [1440, 900, 390]) {
  test.describe(`bounds walk ${width}`, () => {
    const phone = width < 600;
    test.use({viewport: {width, height: phone ? 844 : 900}, isMobile: phone, hasTouch: phone});
    for (const surface of [...surfaces.map((item) => ({...item, prepare: undefined as ((request: APIRequestContext) => Promise<void>) | undefined})), ...extras]) {
      test(`${surface.id} at ${width}`, async ({page, request}, info) => {
        // The walk sets its own widths; the two default projects would run it twice.
        test.skip(info.project.name === "phone", "the walk runs once, at its own widths");
        test.setTimeout(60_000);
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
        const all: BoundsFinding[] = [];
        for (const theme of themes) {
          await page.evaluate((value) => { document.documentElement.dataset.theme = value; }, theme);
          await page.waitForTimeout(100);
          all.push(...await boundsFindings(page, `${surface.id}`));
        }
        if (all.length > 0) await info.attach(`layout-bounds-${surface.id}-${width}.json`, {body: JSON.stringify(all, null, 2), contentType: "application/json"});
        expect(all.map((finding) => `${finding.kind} ${finding.theme}: ${finding.elements.join("  |  ")} (${finding.note})`), `layout bounds of ${surface.id} at ${width}px`).toEqual([]);
      });
    }
  });
}
