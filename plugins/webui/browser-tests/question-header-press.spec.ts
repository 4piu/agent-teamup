import {expectPageConnected, openPaired} from "./auth-helpers";
import {expect, test} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const headerSelector = ".question-row-header";

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  const seeded = await request.post(`${mock}/test/qa-seed`, {data: [{
    id: "msg_press_check",
    sender_member_id: "human_peer",
    channel_id: "chn_global",
    recipient_member_ids: ["human_self"],
    content: {format: "text/plain", text: "Please decide"},
    question_batch: {
      answerer_member_id: "human_self",
      state: "open",
      questions: [{id: "q1", prompt: "Which default?", multi_select: false, choices: []}],
      answers: null,
      closed_by_member_id: null,
      closed_at: null,
      reply_status: null,
      reply_message_id: null,
    },
  }]});
  expect(seeded.ok()).toBe(true);
});

test.afterEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
});

test("the question header holds its position while active and keeps keyboard focus", async ({page}, info) => {
  await openPaired(page);
  await expectPageConnected(page);
  const phone = info.project.name === "phone";
  if (phone) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: /^Questions/}).click();
  await expect(page.locator("#messages-heading")).toHaveText("Questions");

  const header = page.locator(headerSelector);
  await expect(header).toHaveAttribute("aria-expanded", "false");
  const position = () => header.evaluate(node => {
    const {x, y} = node.getBoundingClientRect();
    return {x, y};
  });
  const initialPosition = await position();

  if (phone) {
    // A held mouse press does not reliably activate the touch profile. Set
    // the CSS state for the geometry check, then use a real tap to open.
    const session = await page.context().newCDPSession(page);
    try {
      await session.send("DOM.enable");
      await session.send("CSS.enable");
      const {root} = await session.send("DOM.getDocument");
      const {nodeId} = await session.send("DOM.querySelector", {nodeId: root.nodeId, selector: headerSelector});
      expect(nodeId).toBeGreaterThan(0);
      await session.send("CSS.forcePseudoState", {nodeId, forcedPseudoClasses: ["active"]});
      expect(await position()).toEqual(initialPosition);
      await session.send("CSS.forcePseudoState", {nodeId, forcedPseudoClasses: []});
    } finally {
      await session.detach();
    }
    await header.tap();
  } else {
    const bounds = (await header.boundingBox())!;
    await page.mouse.move(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2);
    await page.mouse.down();
    try {
      await expect.poll(() => header.evaluate(node => node.matches(":active"))).toBe(true);
      expect(await position()).toEqual(initialPosition);
    } finally {
      await page.mouse.up();
    }
  }

  await expect(header).toHaveAttribute("aria-expanded", "true");
  await header.focus();
  await header.press("Enter");
  await expect(header).toHaveAttribute("aria-expanded", "false");
  await expect(header).toBeFocused();
});
