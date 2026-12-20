import {expectComposerText} from "./composer-editor-helpers";
import {expect, test, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const messages = (url: URL) => url.pathname.endsWith("/api/v1/messages");
const paint = (page: Page) => page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));

test.beforeEach(async ({request, page}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/append-message`, {data: {
    id: "msg_sendfocus", accepted_sequence: 1, sender_member_id: "human_peer", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format: "text/plain", text: "Keep reading this message during Send"},
    priority: "normal", reply_to_message_id: null, created_at: "2026-11-06T00:00:00Z", read_state: []
  }});
  await openPaired(page);
  await expectPageConnected(page);
});

test("refused Send returns focus to Message and keeps the draft", async ({page}) => {
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  await page.route(messages, route => route.request().method() === "POST"
    ? route.fulfill({status: 403, json: {error: {code: "forbidden", message: "Controlled send refusal"}}})
    : route.continue());
  await box.fill("Refused draft stays here");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  await expect(page.locator(".composer [role=alert]")).toBeVisible();
  await expectComposerText(box, "Refused draft stays here");
  await expect(box).toBeFocused();
});

test("lost Send and its exact Retry each return focus to Message", async ({page, request}) => {
  const box = page.getByRole("textbox", {name: "Message", exact: true});
  await request.post(`${mock}/test/lose-next-message-response`);
  await box.fill("Lost response exact draft");
  await page.getByRole("button", {name: "Send message", exact: true}).click();
  const retry = page.locator(".composer").getByRole("button", {name: "Retry", exact: true});
  await expect(retry).toBeVisible();
  await expectComposerText(box, "Lost response exact draft");
  // Keep both answer oracles observable on the failing base.
  await expect.soft(box, "focus after the lost answer").toBeFocused();
  await retry.click();
  await expect(retry).toHaveCount(0);
  await expectComposerText(box, "");
  await expect.soft(box, "focus after the admitted Retry").toBeFocused();
  const ledger = await (await request.get(`${mock}/test/message-attempts`)).json();
  expect(ledger.attempts).toHaveLength(2);
  expect(ledger.attempts[1]).toEqual(ledger.attempts[0]);
  expect(ledger.admissions).toBe(1);
});

for (const answer of ["admitted", "refused", "lost"] as const) {
  test(`${answer} Send preserves focus moved into the message list`, async ({page}) => {
    let release!: () => void;
    const held = new Promise<void>(resolve => { release = resolve; });
    let intercepted = 0;
    await page.route(messages, async route => {
      if (route.request().method() !== "POST") return route.continue();
      intercepted++;
      await held;
      if (answer === "refused") return route.fulfill({status: 403, json: {error: {code: "forbidden", message: "Controlled send refusal"}}});
      if (answer === "lost") return route.fulfill({status: 502, headers: {"X-Teamup-Proxy-Admission": "unknown"}, json: {error: {code: "upstream_unavailable"}}});
      return route.continue();
    });
    const box = page.getByRole("textbox", {name: "Message", exact: true});
    const article = page.locator('[data-message-id="msg_sendfocus"] article');
    await box.fill("Read while sending");
    await page.getByRole("button", {name: "Send message", exact: true}).click();
    await expect.poll(() => intercepted).toBe(1);
    await expect(page.getByRole("button", {name: "Sending…", exact: true})).toBeDisabled();
    try {
      await article.click();
      await expect(article).toBeFocused();
    } finally { release(); }
    if (answer === "admitted") await expectComposerText(box, "");
    else if (answer === "refused") await expect(page.locator(".composer [role=alert]")).toBeVisible();
    else await expect(page.locator(".composer").getByRole("button", {name: "Retry", exact: true})).toBeVisible();
    await paint(page);
    await expect(article).toBeFocused();
  });
}
