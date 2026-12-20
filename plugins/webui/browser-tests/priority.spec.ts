import {expectComposerText} from "./composer-editor-helpers";
import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";

// the composer offers Low, Normal and Urgent; all three effects
// are the field's tooltip and accessible description; the priority
// is remembered across sends (Urgent applies to one message, then the last non-urgent choice returns) and is kept for an exact retry.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const tooltip = [
  "Urgent: Arrives now, even mid-task.",
  "Normal: Arrives in about 1 minute; an agent in the middle of a task gets it when the task ends.",
  "Low: Arrives in about 30 minutes; an agent in the middle of a task gets it when the task ends.",
].join("\n");

const priority = (page: Page) => page.getByRole("combobox", {name: "Priority", exact: true});
const lastMessage = async (request: import("@playwright/test").APIRequestContext) => (await (await request.get(`${mock}/test/last-message`)).json());

test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  let configReads = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/config"), async route => {
    configReads++; const response = await route.fetch(), body = await response.json();
    const delays = [{key: "normal_delay_ms", running: 60000}, {key: "low_delay_ms", running: 1800000}]
      .map(entry => ({...entry, saved: entry.running, default: entry.running, start_only: false, applies_at_next_start: false, meaning: "Fixture delay"}));
    return route.fulfill({response, json: {...body, entries: [...body.entries.filter((entry: {key: string}) => !delays.some(delay => delay.key === entry.key)), ...delays]}});
  });
  await openPaired(page);
  await expect.poll(() => configReads).toBeGreaterThan(0);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.locator("#message-scroller li[data-message-id]").first()).toBeVisible();
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("the priority choice offers Low, Normal and Urgent, defaults to Normal and explains all three", async ({page}, testInfo) => {
  await expect(priority(page).locator("option")).toHaveText(["Low", "Normal", "Urgent"]);
  await expect(priority(page)).toHaveValue("normal");
  const described = page.locator("#priority-explanation");
  await expect(priority(page)).toHaveAttribute("aria-describedby", "priority-explanation");
  for (const choice of ["low", "urgent", "normal"] as const) {
    await priority(page).selectOption(choice);
    await expect(described).toHaveText(tooltip);
    await expect(page.locator(".priority-field")).toHaveAttribute("data-tooltip", tooltip);
  }
  await priority(page).selectOption("low");
  for (const theme of ["light", "dark"]) {
    await page.evaluate((value) => { document.documentElement.dataset.theme = value; }, theme);
    await page.locator(".priority-field").hover();
    await expect(page.locator(".tooltip-layer, [role=tooltip]").filter({hasText: tooltip}).first()).toBeVisible();


  }
});

for (const theme of ["light", "dark"] as const) {
  test(`priority text clears the chevron in ${theme}`, async ({page}, info) => {
    const width = info.project.name === "phone" ? 390 : 1440;
    await page.setViewportSize({width, height: info.project.name === "phone" ? 844 : 900});
    await page.emulateMedia({colorScheme: theme});
    const select = priority(page);
    const chevron = select.locator("..").locator('[data-slot="native-select-icon"]');
    await expect(select).toBeVisible();
    await expect(chevron).toBeVisible();
    await expect(select.locator("option")).toHaveText(["Low", "Normal", "Urgent"]);
    await page.evaluate(() => document.fonts.ready);

    for (const choice of ["low", "normal", "urgent"] as const) {
      await select.selectOption(choice);
      const geometry = await select.evaluate((element: HTMLSelectElement) => {
        const icon = element.parentElement!.querySelector<SVGSVGElement>('[data-slot="native-select-icon"]')!;
        const stroke = icon.querySelector<SVGGraphicsElement>("polyline, path")!;
        const style = getComputedStyle(element);
        // Native select text has no DOM text box. Measure its selected label in the
        // live control's font and locate the painted chevron rather than its SVG viewport.
        const ctx = document.createElement("canvas").getContext("2d")!;
        ctx.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
        ctx.letterSpacing = style.letterSpacing === "normal" ? "0px" : style.letterSpacing;
        const text = ctx.measureText(element.selectedOptions[0].label);
        const box = element.getBoundingClientRect();
        const textStart = box.left + parseFloat(style.borderLeftWidth) + parseFloat(style.paddingLeft);
        const contentEnd = box.right - parseFloat(style.borderRightWidth) - parseFloat(style.paddingRight);
        const scale = icon.getBoundingClientRect().width / icon.viewBox.baseVal.width;
        const strokeLeft = stroke.getBoundingClientRect().left - parseFloat(getComputedStyle(stroke).strokeWidth) * scale / 2;
        return {
          textFitsBy: contentEnd - textStart - text.width,
          gap: strokeLeft - (textStart + text.actualBoundingBoxRight),
        };
      });
      const state = `${width}px ${theme} ${choice}: ${JSON.stringify(geometry)}`;
      expect.soft(geometry.textFitsBy, `The full label fits in the select. ${state}`).toBeGreaterThanOrEqual(-0.25);
      expect.soft(geometry.gap, `There is visible space between the label and chevron. ${state}`).toBeGreaterThan(1);
    }
  });
}

for (const choice of ["low", "urgent"] as const) {
  test(`a ${choice} message is sent with that priority and ${choice === "low" ? "Low is remembered" : "the composer returns to the last non-urgent choice, Normal"}`, async ({page, request}) => {
    await priority(page).selectOption(choice);
    await page.getByRole("textbox", {name: "Message"}).fill(`One-off ${choice}`);
    await page.getByRole("button", {name: "Send message"}).click();
    await expect.poll(async () => (await lastMessage(request))?.priority).toBe(choice);
    await expectComposerText(page.getByRole("textbox", {name: "Message"}), "");
    const after = choice === "low" ? "low" : "normal";
    await expect(priority(page)).toHaveValue(after);
    await expect(page.locator("#priority-explanation")).toHaveText(tooltip);
  });
}

test("a lost response keeps the priority for the exact retry, and the success then keeps it remembered", async ({page, request}) => {
  await priority(page).selectOption("low");
  await page.getByRole("textbox", {name: "Message"}).fill("Lost reply");
  await request.post(`${mock}/test/lose-next-message-response`);
  await page.getByRole("button", {name: "Send message"}).click();
  await expect(page.locator(".composer").getByRole("button", {name: "Retry", exact: true})).toBeVisible();
  await expect(priority(page)).toHaveValue("low");
  await page.locator(".composer").getByRole("button", {name: "Retry", exact: true}).click();
  await expectComposerText(page.getByRole("textbox", {name: "Message"}), "");
  await expect(priority(page)).toHaveValue("low");
  const attempts = await (await request.get(`${mock}/test/message-attempts`)).json();
  expect(attempts.admissions).toBe(1);
  expect((await lastMessage(request)).priority).toBe("low");
});

test("a Low message shows a Low marker, an Urgent one an Urgent marker, and Normal none", async ({page, request}, testInfo) => {
  const at = new Date().toISOString();
  const append = async (id: string, level: string, text: string) => request.post(`${mock}/test/append-message`, {data: {
    id, accepted_sequence: (await (await request.get(`${mock}/test/snapshot`)).json()).through_sequence + 1, sender_member_id: "human_self", channel_id: "chn_global", recipient_member_ids: ["human_peer"], priority: level,
    content: {format: "text/plain", text}, reply_to_message_id: null, created_at: at, attachments: [], read_state: []}});
  await append("msg_prio_low", "low", "FYI for the next read");
  await append("msg_prio_urgent", "urgent", "Needs attention now");
  await append("msg_prio_normal", "normal", "Ordinary message");
  const row = (id: string) => page.locator(`#message-scroller li[data-message-id="${id}"]`);
  // Badges after the time: neutral "Low", danger "Urgent", and none for Normal.
  await expect(row("msg_prio_low").locator(".ui-badge")).toHaveText("Low");
  await expect(row("msg_prio_low").locator(".ui-badge")).toHaveAttribute("data-tone", "neutral");
  await expect(row("msg_prio_urgent").locator(".ui-badge")).toHaveText("Urgent");
  await expect(row("msg_prio_urgent").locator(".ui-badge")).toHaveAttribute("data-tone", "danger");
  await expect(row("msg_prio_normal").locator(".ui-badge")).toHaveCount(0);
  // The marker follows the time inside the header's identity line (a continued row hides its time, so compare the document order).
  for (const id of ["msg_prio_low", "msg_prio_urgent"]) {
    expect(await row(id).locator("header .message-ident").evaluate((ident) => {
      const time = ident.querySelector("time")!, badge = ident.querySelector(".ui-badge")!;
      return Boolean(time.compareDocumentPosition(badge) & Node.DOCUMENT_POSITION_FOLLOWING);
    })).toBe(true);
  }
  for (const theme of ["light", "dark"]) {
    await page.evaluate((value) => { document.documentElement.dataset.theme = value; }, theme);
    await row("msg_prio_low").scrollIntoViewIfNeeded();

  }
});

async function openChannel(page: Page, name: string) {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.locator(".channel-button").filter({hasText: `# ${name}`}).click();
  await expect(page.locator("#messages-heading")).toHaveText(`# ${name}`);
  if (page.viewportSize()!.width < 600) {
    await expect.poll(() => page.locator("#channel-panel").evaluate((element) => element.getBoundingClientRect().right)).toBeLessThanOrEqual(0);
  }
}

test("an older send finishing after a channel switch leaves the newer draft's priority and payload alone", async ({page, request}) => {
  const text = page.getByRole("textbox", {name: "Message", exact: true});
  await priority(page).selectOption("low");
  await text.fill("Old low draft");
  await request.post(`${mock}/test/hold-next-message-response`);
  await page.getByRole("button", {name: "Send message"}).click();
  await expect.poll(async () => (await lastMessage(request))?.priority).toBe("low");
  // The reply is still pending; a newer draft starts in another channel.
  await openChannel(page, "ops");
  await priority(page).selectOption("urgent");
  await text.fill("New urgent draft");
  await request.post(`${mock}/test/release-message-response`);
  // The old send settles: it must not touch the newer draft's choice or text.
  await expect.poll(async () => (await (await request.get(`${mock}/test/message-attempts`)).json()).attempts.length).toBeGreaterThan(0);
  await expect(priority(page)).toHaveValue("urgent");
  await expect(page.locator("#priority-explanation")).toHaveText(tooltip);
  await expectComposerText(text, "New urgent draft");
  const retarget = page.getByRole("button", {name: /^Retarget draft/});
  if (await retarget.count()) await retarget.click();
  await page.getByRole("button", {name: "Send message"}).click();
  await expect.poll(async () => (await lastMessage(request))?.content?.text).toBe("New urgent draft");
  const sent = await lastMessage(request);
  expect(sent.priority).toBe("urgent");
  // Urgent applied to that one message; the last non-urgent choice (the old draft's Low) returns.
  await expect(priority(page)).toHaveValue("low");
});
