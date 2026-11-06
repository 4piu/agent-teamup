import {p5Receipt} from "./p5-receipt-fixture";
import {openPaired} from "./auth-helpers";
import AxeBuilder from "@axe-core/playwright";
import {expect, test, type APIRequestContext, type Page} from "@playwright/test";
import {actionControl, messageAction} from "./message-actions";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const script = "<script>window.teamupTableScriptRan = true</script>";
const smallTable = `| Channel | Purpose | Example |\n| --- | --- | --- |\n| **webui** | UI reviews | ${script} |\n| core | Storage & API | \`revision\` |`;
const wideTable = [
  "| " + Array.from({length: 24}, (_, index) => `Field ${index + 1}`).join(" | ") + " |",
  "| " + Array.from({length: 24}, () => "---").join(" | ") + " |",
  "| " + Array.from({length: 24}, (_, index) => `column_${index + 1}_long_value`).join(" | ") + " |"
].join("\n");

async function append(request: APIRequestContext, id: string, text: string, format = "text/markdown") {
  const response = await request.post(`${mock}/test/append-message`, {data: {
    id, accepted_sequence: 81, sender_member_id: "mem_claude", channel_id: "chn_global",
    recipient_member_ids: ["human_self"], content: {format, text}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-10-13T18:35:00Z", read_state: [p5Receipt("human_self")]
  }});
  expect(response.ok()).toBe(true);
}

async function load(page: Page, id: string) {
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const message = page.locator(`#message-scroller [data-message-id="${id}"]`);
  await message.scrollIntoViewIfNeeded();
  return message;
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

// Decision: check the built UI, not just the renderer string. Serves: tables
// must be readable on phones as well as desktops. Evidence: raw-pipe output
// was reported in a real message. Alternative: unit-only checks miss layout
// and accessibility. Cost: focused cases in both existing viewport projects.
test("a Markdown table has headers and cells, and raw script markup remains literal text", async ({page, request}) => {
  await append(request, "msg_markdown_table", smallTable);
  const message = await load(page, "msg_markdown_table");
  const table = message.getByRole("table");
  await expect(table).toBeVisible();
  await expect(table.getByRole("columnheader")).toHaveText(["Channel", "Purpose", "Example"]);
  await expect(table.getByRole("row")).toHaveCount(3);
  await expect(table.getByRole("cell").filter({hasText: script})).toHaveText(script);
  await expect(table.locator("strong")).toHaveText("webui");
  await expect(table.locator("code")).toHaveText("revision");
  await expect(message.locator("script")).toHaveCount(0);
  expect(await page.evaluate(() => "teamupTableScriptRan" in window)).toBe(false);
});

test("plain-text table syntax stays plain", async ({page, request}) => {
  await append(request, "msg_plain_table", smallTable, "text/plain");
  const message = await load(page, "msg_plain_table");
  await expect(message.locator(".message-content.plain")).toHaveText(smallTable);
  await expect(message.getByRole("table")).toHaveCount(0);
  await expect(message.locator("script")).toHaveCount(0);
});

test("a wide table scrolls inside its message without widening the page", async ({page, request}, testInfo) => {
  await append(request, "msg_wide_table", wideTable);
  const message = await load(page, "msg_wide_table");
  const scroll = message.locator(".table-scroll");
  await expect(scroll.getByRole("columnheader")).toHaveCount(24);
  const geometry = await scroll.evaluate((element) => ({
    client: element.clientWidth, content: element.scrollWidth, overflow: getComputedStyle(element).overflowX,
    page: document.documentElement.scrollWidth, viewport: window.innerWidth,
    right: element.getBoundingClientRect().right
  }));
  expect(geometry.overflow).toBe("auto");
  expect(geometry.page).toBeLessThanOrEqual(geometry.viewport + 1);
  expect(geometry.right).toBeLessThanOrEqual(geometry.viewport + 1);
  if (testInfo.project.name === "phone") {
    expect(geometry.content).toBeGreaterThan(geometry.client);
    await scroll.evaluate((element) => { element.scrollLeft = 100; });
    await expect.poll(() => scroll.evaluate((element) => element.scrollLeft)).toBeGreaterThan(0);
  }
});

test("a keyboard user can focus a wide table and scroll horizontally", async ({page, request}) => {
  await append(request, "msg_keyboard_table", wideTable);
  const message = await load(page, "msg_keyboard_table");
  const scroll = message.locator(".table-scroll");
  await expect(scroll).not.toHaveAttribute("role");
  await expect(scroll).not.toHaveAttribute("aria-label");
  await (await actionControl(page, message, "Copy text")).focus();
  await page.keyboard.press("Tab");
  await expect(scroll).toBeFocused();
  expect(await scroll.evaluate((element) => getComputedStyle(element).outlineStyle)).not.toBe("none");
  await page.keyboard.press("ArrowRight");
  await expect.poll(() => scroll.evaluate((element) => element.scrollLeft)).toBeGreaterThan(0);
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`a wide Markdown table has no axe violations in ${colorScheme}`, async ({page, request}) => {
    await page.emulateMedia({colorScheme});
    await append(request, "msg_table_accessibility", wideTable);
    await load(page, "msg_table_accessibility");
    expect((await new AxeBuilder({page}).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).options({resultTypes: ["violations"]}).analyze()).violations).toEqual([]);
  });
}
