import {expect, test, type APIRequestContext, type Page} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {reachMessage} from "./conversation-window";

// when the complete attachment name fits the tile, the tile presents
// the complete name instead of clipping it. The fixture drives the real Web UI
// through the model-free browser mock.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const fileName = "attachment-layout-proof.txt";
const messageID = "msg_ATTACHMENT_NAME_attachment_name";

async function seed(request: APIRequestContext) {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/qa-seed`, {data: [{
    id: messageID,
    sender_member_id: "human_peer",
    channel_id: "chn_global",
    recipient_member_ids: ["human_self"],
    content: {format: "text/plain", text: "Attachment filename geometry"},
    created_at: "2026-11-28T12:00:00Z",
    attachments: [{
      id: "att_ATTACHMENT_NAME_attachment_name",
      file_name: fileName,
      media_type: "text/plain",
      size_bytes: 2048,
      sha256: "0".repeat(64),
      removed: false
    }]
  }]})).ok()).toBe(true);
}

async function load(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
}

for (const width of [1440, 390]) test.describe(`attachment name at ${width}px`, () => {
  const phone = width < 640;
  test.use({viewport: {width, height: phone ? 844 : 900}, isMobile: phone, hasTouch: phone});

  test("shows the whole measured filename when it fits the attachment card", async ({page, request}, info) => {
    test.skip(info.project.name === "phone", "This geometry case sets both contract widths itself.");
    await seed(request);
    await load(page);
    await reachMessage(page, messageID);

    const attachment = page.locator(`[data-message-id="${messageID}"] [data-attachment-id="att_ATTACHMENT_NAME_attachment_name"]`);
    const name = attachment.getByRole("button", {name: fileName, exact: true});
    await expect(name).toBeVisible();
    await expect(name).toHaveAccessibleName(fileName);
    const fitted = name.locator(".ui-truncated-fitted");
    await expect(fitted).toBeVisible();
    await expect(fitted).toHaveText(fileName);

    const geometry = await name.evaluate((node) => {
      const card = node.closest<HTMLElement>(".attachment-item")!;
      const text = node.querySelector<HTMLElement>(".ui-truncated-text")!;
      const head = node.querySelector<HTMLElement>(".ui-truncated-head")!;
      const probe = text.cloneNode(true) as HTMLElement;
      probe.style.cssText = "position:fixed;visibility:hidden;width:max-content;max-width:none;overflow:visible";
      document.body.append(probe);
      const naturalWidth = probe.getBoundingClientRect().width;
      probe.remove();

      const cardBox = card.getBoundingClientRect();
      const nameBox = node.getBoundingClientRect();
      const textBox = text.getBoundingClientRect();
      const cardStyle = getComputedStyle(card);
      const availableWidth = cardBox.right - (parseFloat(cardStyle.paddingRight) || 0) - nameBox.left;
      return {
        naturalWidth,
        availableWidth,
        renderedWidth: textBox.width,
        headClientWidth: head.clientWidth,
        headScrollWidth: head.scrollWidth
      };
    });

    expect.soft(geometry.naturalWidth, "the complete fixture name fits the card's name column")
      .toBeLessThanOrEqual(geometry.availableWidth + 1);
    expect.soft(geometry.headScrollWidth, "the filename head is not clipped")
      .toBeLessThanOrEqual(geometry.headClientWidth + 1);
    expect.soft(geometry.renderedWidth, "the rendered filename occupies its complete natural width")
      .toBeGreaterThanOrEqual(geometry.naturalWidth - 1);
  });
});
