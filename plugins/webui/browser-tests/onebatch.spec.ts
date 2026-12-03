import {expect, test} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {p5Receipt} from "./p5-receipt-fixture";
import {receiptsTrigger} from "./message-actions";
import {reachMessage} from "./conversation-window";
import {personScroll, readToLatest} from "./readscroll-test-setup";
import {batchMessageIDs} from "./message-batch-route";

// Spec ONEBATCH (AT-304) O-4 (B-1, MB-10): twenty shown messages become Seen inside one 100 ms
// read batch while the person is at the bottom. Every footer shows the new state, in one page
// update (one frame with footer changes), and the scroller moves at most once. Desktop and phone.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const COUNT = 20, at = "2026-11-07T10:00:00Z";
const ids = Array.from({length: COUNT}, (_, i) => `msg_ob_${i + 1}`);

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("O-4 twenty Seen events inside one batch update every footer in one page update and move the scroller at most once", async ({page, request}) => {
  test.setTimeout(60_000);
  for (const [i, id] of ids.entries()) {
    const snap = await (await request.get(`${mock}/test/snapshot`)).json();
    const sent = await request.post(`${mock}/test/append-message`, {data: {id, accepted_sequence: snap.through_sequence + 1, sender_member_id: "human_self", channel_id: "chn_global",
      recipient_member_ids: ["mem_codex"], content: {format: "text/markdown", text: `short ${i + 1}`}, priority: "normal", reply_to_message_id: null,
      created_at: new Date().toISOString(), attachments: [], read_state: [p5Receipt("mem_codex")]}});
    expect(sent.ok(), "setup: message appended").toBe(true);
  }
  // Each read answers a little later than the one before, as on a loaded room, so a page that applies
  // answers one by one cannot hide it by chance of timing. The batch is still one 100 ms batch.
  const reads: string[][] = [];
  await page.route(url => batchMessageIDs(url).some(id => /^msg_ob_\d+$/.test(id)), async route => {
    const requested = batchMessageIDs(new URL(route.request().url())).filter(id => /^msg_ob_\d+$/.test(id));
    reads.push(requested);
    await new Promise(done => setTimeout(done, 12 * Math.max(...requested.map(id => ids.indexOf(id) + 1))));
    await route.continue().catch(() => undefined);
  });
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const scroller = page.locator("#message-scroller");
  for (const id of ids) {
    const message = await reachMessage(page, id);
    await expect(receiptsTrigger(message), "setup: sent, not yet Seen").toHaveAttribute("aria-label", "Sent; show who");
  }
  // Scripted reaching can leave the initial unread placement active. Move away
  // and back with trusted input so the page records a reader following latest.
  const bottomGap = () => scroller.evaluate(el => el.scrollHeight - el.scrollTop - el.clientHeight);
  await personScroll(page, -120);
  await expect.poll(bottomGap, {message: "setup: wheel away from latest"}).toBeGreaterThan(48);
  await readToLatest(page);
  await expect.poll(bottomGap, {message: "setup: within 48 px of the bottom"}).toBeLessThan(48);
  await page.waitForTimeout(500);
  reads.length = 0;

  await page.evaluate(() => {
    const box = document.querySelector("#message-scroller") as HTMLElement;
    const w = window as unknown as {__ob: {footerFrames: number[]; scrolls: number}};
    let frame = 0, last = box.scrollTop;
    w.__ob = {footerFrames: [], scrolls: 0};
    const tick = () => { frame++; requestAnimationFrame(tick); };
    requestAnimationFrame(tick);
    new MutationObserver(records => {
      const targetChanged = records.some(record => {
        const element = record.target instanceof Element ? record.target : record.target.parentElement;
        const row = element?.closest<HTMLElement>("li[data-message-id]");
        return row?.dataset.messageId?.startsWith("msg_ob_") && Boolean(element?.closest(".receipt-trigger"));
      });
      if (targetChanged) w.__ob.footerFrames.push(frame);
    }).observe(box, {subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ["aria-label"]});
    box.addEventListener("scroll", () => { if (box.scrollTop !== last) { w.__ob.scrolls++; last = box.scrollTop; } });
  });
  const updates = await Promise.all(ids.map(id => request.post(`${mock}/test/update-read-state`, {data: {id, read_state: [p5Receipt("mem_codex", at)]}})));
  expect(updates.every(update => update.ok()), "setup: all twenty Seen updates were admitted").toBe(true);
  await expect.poll(() => new Set(reads.flat()).size, {message: "all loaded messages are refreshed"}).toBe(COUNT);
  await page.waitForTimeout(1000);

  const seen = await page.evaluate(() => (window as unknown as {__ob: {footerFrames: number[]; scrolls: number}}).__ob);
  expect(reads, "one batch reads each of the twenty distinct messages once (R-36b)").toHaveLength(1);
  expect([...reads[0]].sort(), "the batch contains the twenty fixture messages").toEqual([...ids].sort());
  expect(new Set(seen.footerFrames).size, "all twenty footers changed in one page update (B-1)").toBe(1);
  expect(seen.scrolls, "the scroller moved at most once after the reads (MB-10)").toBeLessThanOrEqual(1);
  expect(await bottomGap(), "the following reader stays within 48 px of the bottom").toBeLessThan(48);
  for (const id of ids) {
    const message = await reachMessage(page, id);
    await expect(receiptsTrigger(message), `${id} footer shows Seen`).toHaveAttribute("aria-label", "Seen by Codex 01a0b89d; show who");
  }
});
