import {openPhoneSearch} from "./phone-controls";
import {openSettings as openRoomSettings} from "./phone-controls";
import {expect, test, type Page, type Locator} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {p5Receipt} from "./p5-receipt-fixture";
import {attachmentRowAction} from "./attachment-row-actions";
import {conversationList, expectWindowCount, windowCount} from "./conversation-window";

// JUMPTO B-3 / A-4c, dev-notes 110f386. One shared mock per isolated shard.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const targetID = "a4c_ops_140", needle = "a4cneedle";
const row = (page: Page, id: string) => page.locator(`#message-scroller li[data-message-id="${id}"]`);
const message = (n: number, channel: string, id: string) => ({
  id, accepted_sequence: n, channel_id: channel, sender_member_id: "mem_codex", recipient_member_ids: ["human_self"],
  content: {format: "text/plain", text: id === targetID ? `${needle} target in operations` : `Origin history ${id}`},
  priority: "normal", reply_to_message_id: null as string | null, regarding_message_id: null as string | null,
  attachments: [] as object[], created_at: "2026-11-05T04:00:00Z", read_state: [p5Receipt("human_self", "2026-11-05T04:01:00Z")]
});
async function openChannels(page: Page) {
  const button = page.getByRole("button", {name: "Channels", exact: true});
  if (test.info().project.name === "phone") await expect(button).toBeVisible();
  if (await button.isVisible() && await button.getAttribute("aria-expanded") !== "true") await button.click();
}
for (const origin of ["Search", "attachments", "Teamup mail", "reply quote", "Open the reply"] as const) {
  test(`JUMPTO A-4c ${origin}: cross-channel failure stays at its control and Retry opens the target`, async ({page, request}) => {
    await request.post(`${mock}/test/reset`);
    await request.post(`${mock}/test/seed-demo`);
    const history = [
      ...Array.from({length: 80}, (_, i) => message(i + 1, "chn_global", `a4c_global_${i + 1}`)),
      ...Array.from({length: 80}, (_, i) => message(101 + i, "chn_ops", `a4c_ops_${101 + i}`))
    ];
    history[79].reply_to_message_id = targetID;
    if (origin === "Open the reply") {
      const question = {...message(120, "chn_ops", "a4c_question"), question_batch: {
        answerer_member_id: "human_self", state: "answered", sequence: 190,
        questions: [{id: "q_a4c", prompt: "Which reply?", multi_select: false, choices: []}],
        answers: [{question_id: "q_a4c", choice_ids: [], text: "The operations target"}],
        closed_by_member_id: "human_self", closed_at: "2026-11-05T04:01:00Z",
        reply_status: "sent", reply_message_id: targetID
      }};
      history.splice(history.findIndex(m => m.id === "a4c_ops_120"), 1, question);
    }
    const file = {id: "att_a4c", file_name: "a4c.log", media_type: "text/plain", size_bytes: 3, sha256: "a".repeat(64),
      removed: false, message_id: targetID, channel_id: "chn_ops", sender_member_id: "mem_codex",
      created_at: "2026-11-05T04:00:00Z", accepted_sequence: 140};
    history.find(m => m.id === targetID)!.attachments = [file];
    const mail = {...message(181, "chn_a4c_mail", "a4c_mail"), sender_member_id: "mem_a4c_system", sender_label: "Teamup", regarding_message_id: targetID};
    history.push(mail);
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    snapshot.through_sequence = 200;
    snapshot.channels.push({...snapshot.channels[0], id: "chn_a4c_mail", name: "Teamup", kind: "private_mail", global: false});
    snapshot.cohorts.push({channel_id: "chn_a4c_mail", member_ids: ["human_self"]});
    await request.post(`${mock}/test/snapshot`, {data: snapshot});
    await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false, next_after_sequence: 200, unseen_total: 0, unseen_urgent: 0}}});
    await request.post(`${mock}/test/attachments`, {data: {entries: [{...file, base64: Buffer.from("log").toString("base64")}]}});
    await openPaired(page); await expectPageConnected(page);
    await expectWindowCount(page, 80);
    let control: Locator, notice: Locator, overlay: Locator | undefined;
    if (origin === "Search") {
      await openPhoneSearch(page); const search = page.getByRole("combobox", {name: "Search messages"});
      await search.fill(needle); await search.press("Enter");
      overlay = page.getByRole("dialog", {name: "Search messages", exact: true});
      control = overlay.locator(".search-result").filter({hasText: needle});
      await expect(control).toHaveCount(1);
      notice = overlay;
    } else if (origin === "attachments") {
      await openRoomSettings(page);
      overlay = page.getByRole("dialog", {name: "Settings", exact: true});
      await overlay.getByRole("tab", {name: "Attachments", exact: true}).click();
      notice = overlay.locator('[data-attachment-id="att_a4c"]');
      control = await attachmentRowAction(notice, "a4c.log", "Go to message");
    } else if (origin === "Teamup mail") {
      await openChannels(page);
      await page.locator(".channel-button").filter({hasText: /^Teamup$/}).click();
      await expect(row(page, "a4c_mail")).toBeVisible();
      notice = row(page, "a4c_mail");
      control = notice.getByRole("button", {name: "Open the message", exact: true});
    } else if (origin === "Open the reply") {
      await openChannels(page);
      await page.getByRole("button", {name: /^Questions/}).click();
      await expect(page.locator("#messages-heading")).toHaveText("Questions");
      await page.getByRole("button", {name: "Answered", exact: true}).click();
      await page.locator(".question-row .ui-list-primary").click();
      notice = page.locator(".questions-view .question-outcome");
      control = notice.getByRole("button", {name: "Open the reply", exact: true});
      await expect(control).toBeVisible();
    } else {
      notice = row(page, "a4c_global_80").locator(".reply-quote");
      control = notice.getByRole("button");
      await expect(control).toBeVisible();
    }
    const heading = await page.locator("#messages-heading").textContent();
    // Questions detail has no conversation window. A failed jump must leave it that way.
    const originalCount = origin === "Open the reply" ? undefined : await windowCount(page);
    if (originalCount === undefined) await expect(conversationList(page)).toHaveCount(0);
    let fail = true, targetReads = 0, olderReads = 0, newerReads = 0;
    await page.route(url => url.pathname.endsWith(`/api/v1/messages/${targetID}`), route => {
      targetReads++; return route.continue();
    });
    await page.route(url => url.pathname.endsWith("/api/v1/messages"), route => {
      const query = new URL(route.request().url()).searchParams;
      if (query.get("channel_id") !== "chn_ops" || !["60", "100"].includes(query.get("limit") ?? "")) return route.continue();
      if (query.get("after_sequence") === "140") newerReads++;
      if (query.get("at_or_before_sequence") === "140") {
        olderReads++;
        if (fail) return route.fulfill({status: 500, json: {error: {code: "unavailable"}}});
      }
      return route.continue();
    });
    await control.click();
    if (origin === "Search") {
      const status = notice.getByRole("status");
      await expect(status).toBeVisible();
      await expect(status).toHaveCount(1);
      await expect(status).toHaveText(/^Couldn't open the message\.\s*Retry$/);
    } else {
      await expect(notice.getByText("Couldn't open the message.", {exact: true})).toBeVisible();
      await expect(notice.getByText("Couldn't open the message.", {exact: true})).toHaveCount(1);
    }
    const retry = notice.getByRole("button", {name: "Retry", exact: true});
    await expect(retry).toBeVisible();
    if (overlay) await expect(overlay).toBeVisible();
    await expect(page.locator("#messages-heading")).toHaveText(heading!);
    if (originalCount === undefined) await expect(conversationList(page)).toHaveCount(0);
    else expect(await windowCount(page)).toBe(originalCount);
    await expect(row(page, targetID)).toHaveCount(0);
    if (origin === "Open the reply") {
      await expect(control).toBeVisible();
      await expect(page.locator(".question-source")).toHaveText("Origin history a4c_question");
    }
    await expect.poll(() => ({olderReads, newerReads})).toEqual({olderReads: 1, newerReads: 1});
    expect(targetReads).toBeGreaterThan(0);
    const firstTargetReads = targetReads;
    fail = false;
    await retry.click();
    await expect(page.locator("#messages-heading")).toHaveText("# ops");
    if (overlay) await expect(overlay).toHaveCount(0);
    await expect(row(page, targetID).locator("article")).toBeFocused();
    await expect(row(page, targetID).locator("article")).toBeInViewport();
    // JUMPTO acceptance definition, dev-notes b554491.
    const geometry = await page.evaluate(id => {
      const target = document.querySelector(`[data-message-id="${id}"]`)!.getBoundingClientRect();
      const view = document.querySelector("#message-scroller")!.getBoundingClientRect();
      return {inside: target.left >= view.left && target.top >= view.top && target.right <= view.right && target.bottom <= view.bottom, delta: Math.abs(target.top + target.height / 2 - view.top - view.height / 2), height: view.height};
    }, targetID);
    expect(geometry.inside).toBe(true);
    expect(geometry.delta).toBeLessThanOrEqual(geometry.height * .25);
    expect({olderReads, newerReads}).toEqual({olderReads: 2, newerReads: 2});
    expect(targetReads).toBeGreaterThan(firstTargetReads);
  });
}
