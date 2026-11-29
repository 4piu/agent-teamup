import AxeBuilder from "@axe-core/playwright";
import {expect, test, type APIRequestContext, type Locator, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {boundsFindings} from "./bounds";

// AT-336 B-1 (HD-3, HD-4 and the heading-row layout sheet). The mock fixture
// drives the real Web UI without starting a model-backed app.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const tags = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"];
const descriptions = [
  "Messages you sent, received, or that directly reply to yours, across all channels.",
  "Messages where someone mentioned you directly.",
  "Question batches waiting for you and the ones you answered."
];

const batch = (state: "open" | "answered") => ({
  answerer_member_id: "human_self", state,
  questions: [{id: "q1", prompt: `AT-336 ${state} question`, multi_select: false, choices: []}],
  answers: state === "answered" ? [{question_id: "q1", choice_ids: [], text: "Done"}] : null,
  closed_by_member_id: state === "answered" ? "human_self" : null,
  closed_at: state === "answered" ? "2026-11-28T12:00:00Z" : null,
  reply_status: state === "answered" ? "sent" : null,
  reply_message_id: state === "answered" ? "msg_at336_reply" : null
});

function message(id: string, text: string, patch: Record<string, unknown> = {}) {
  return {id, sender_member_id: "human_peer", channel_id: "chn_global", recipient_member_ids: ["human_self"],
    content: {format: "text/plain", text}, priority: "normal", reply_to_message_id: null,
    created_at: "2026-11-28T12:00:00Z", read_state: [], ...patch};
}

async function seed(request: APIRequestContext) {
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/qa-seed`, {data: [
    message("msg_at336_mention", "Hello @Owner", {mentions: [{start: 6, length: 6, kind: "member", id: "human_self", name: "Owner", state: "active", source: "explicit"}]}),
    message("msg_at336_open", "Open question", {question_batch: batch("open")}),
    message("msg_at336_answered", "Answered question", {question_batch: batch("answered")})
  ]})).ok()).toBe(true);
}

async function openView(page: Page, name: "For you" | "Mentions" | "Questions") {
  if (page.viewportSize()!.width < 600) await page.getByRole("button", {name: "Channels", exact: true}).click();
  await page.getByRole("button", {name: name === "Questions" ? /^Questions/ : name, exact: name !== "Questions"}).click();
  await expect(page.locator("#messages-heading")).toHaveText(name);
}

async function space3(page: Page) {
  return page.evaluate(() => {
    const probe = document.createElement("span");
    probe.style.cssText = "position:absolute;width:var(--space-3);height:0";
    document.body.append(probe);
    const value = probe.getBoundingClientRect().width;
    probe.remove();
    return value;
  });
}

async function expectControlInsideHeading(heading: Locator, control: Locator, label: string, phone: boolean) {
  await expect(control, `${label} is visible`).toBeVisible();
  const geometry = await control.evaluate((node, phone) => {
    const heading = document.querySelector<HTMLElement>(".conversation-heading")!;
    const painted = phone ? node.closest<HTMLElement>(".segmented") ?? node : node;
    const outer = heading.getBoundingClientRect(), controlBox = node.getBoundingClientRect(), box = painted.getBoundingClientRect();
    const border = parseFloat(getComputedStyle(heading).borderBottomWidth) || 0;
    return {inside: heading.contains(node), controlFullyInside: controlBox.left >= outer.left && controlBox.top >= outer.top && controlBox.right <= outer.right && controlBox.bottom <= outer.bottom - border,
      headingHeight: outer.height, paintedHeight: box.height, top: box.top - outer.top,
      divider: outer.bottom - border - box.bottom, right: outer.right - box.right,
      fullyInside: box.left >= outer.left && box.top >= outer.top && box.right <= outer.right && box.bottom <= outer.bottom - border};
  }, phone);
  expect.soft(geometry.inside, `${label} belongs to the heading row`).toBe(true);
  expect.soft(geometry.controlFullyInside, `${label} control box lies inside the heading row`).toBe(true);
  expect.soft(geometry.fullyInside, `${label} box lies inside the heading row`).toBe(true);
  if (phone) {
    expect.soft(geometry.headingHeight, `${label} is in the 44px phone banner`).toBeCloseTo(44, 0);
    expect.soft(geometry.paintedHeight, `${label} has the 32px painted phone height`).toBeCloseTo(32, 0);
    expect.soft(Math.abs(geometry.top - geometry.divider), `${label} is vertically centred above the divider`).toBeLessThanOrEqual(1);
  } else {
    expect.soft(geometry.top, `${label} has at least 8px above it`).toBeGreaterThanOrEqual(8);
    expect.soft(geometry.divider, `${label} has at least 8px above the divider`).toBeGreaterThanOrEqual(8);
  }
  expect.soft(geometry.right, `${label} has at least 8px to the heading's right edge`).toBeGreaterThanOrEqual(8);
}

async function expectContentGap(page: Page, content: Locator, label: string) {
  await expect(content, `${label} first content is visible`).toBeVisible();
  const heading = (await page.locator(".conversation-heading").boundingBox())!;
  const first = (await content.boundingBox())!;
  expect.soft(first.y - (heading.y + heading.height), `${label} starts one --space-3 below the divider`)
    .toBeCloseTo(await space3(page), 0);
}

async function expectForYouTitleLine(control: Locator, label: string) {
  const geometry = await control.evaluate((node) => {
    const heading = document.querySelector<HTMLElement>(".conversation-heading")!;
    const title = heading.querySelector<HTMLElement>("#messages-heading")!;
    const style = getComputedStyle(heading), outer = heading.getBoundingClientRect();
    const titleBox = title.getBoundingClientRect(), controlBox = node.getBoundingClientRect();
    const left = parseFloat(style.paddingLeft) || 0, right = parseFloat(style.paddingRight) || 0;
    const gap = parseFloat(style.columnGap) || parseFloat(style.gap) || 0;
    const available = heading.clientWidth - left - right;
    const required = title.scrollWidth + gap + controlBox.width;
    return {available, required,
      centerDelta: Math.abs(titleBox.top + titleBox.height / 2 - (controlBox.top + controlBox.height / 2)),
      rightDelta: Math.abs(outer.right - right - controlBox.right)};
  });
  expect.soft(geometry.required, `${label}: title and button fit in the heading's ${geometry.available}px inner width`)
    .toBeLessThanOrEqual(geometry.available);
  expect.soft(geometry.centerDelta, `${label}: Mark all as read shares the title line when it fits`).toBeLessThanOrEqual(1);
  expect.soft(geometry.rightDelta, `${label}: Mark all as read stays right-aligned in the heading padding`).toBeLessThanOrEqual(1);
}

async function checkState(page: Page, info: import("@playwright/test").TestInfo, name: string,
  content: Locator, controls: Array<[string, Locator]>, phone = false) {
  const heading = page.locator(".conversation-heading");
  await expect(heading).toBeVisible();
  for (const [label, control] of controls) await expectControlInsideHeading(heading, control, label, phone);
  await expectContentGap(page, content, name);
  const findings = await boundsFindings(page, name);
  if (findings.length) await info.attach(`layout-bounds-${name.replaceAll(" ", "-")}.json`,
    {body: JSON.stringify(findings, null, 2), contentType: "application/json"});
  expect.soft(findings, `${name} layout bounds`).toEqual([]);
  const axe = await new AxeBuilder({page}).options({resultTypes: ["violations"]}).withTags(tags).analyze();
  expect.soft(axe.violations.map(item => item.id), `${name} accessibility`).toEqual([]);
  for (const text of descriptions) await expect.soft(page.getByText(text, {exact: true})).toHaveCount(0);
  await page.screenshot({path: info.outputPath(`${name.replaceAll(" ", "-")}.png`)});
}

for (const width of [1440, 900, 390]) test.describe(`AT-336 B-1 at ${width}px`, () => {
  const phone = width < 640;
  test.use({viewport: {width, height: phone ? 844 : 900}, isMobile: phone, hasTouch: phone});
  test("For you, Mentions and both Questions tabs keep controls and content below the heading", async ({page, request}, info) => {
    test.skip(info.project.name === "phone", "B-1 sets its own three contract widths");
    test.setTimeout(120_000);
    await seed(request);
    await openPaired(page);
    await expectPageConnected(page);
    for (const theme of ["light", "dark"] as const) {
      await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);

      await openView(page, "For you");
      const markAll = page.getByRole("button", {name: "Mark all as read", exact: true});
      await checkState(page, info, `${width}-${theme}-For-you`, page.locator("[data-for-you-id]").first(), [["Mark all as read", markAll]], phone);
      if (width === 390) await expectForYouTitleLine(markAll, `390-${theme}-For-you`);

      await openView(page, "Mentions");
      await checkState(page, info, `${width}-${theme}-Mentions`, page.locator(".mentions-view .search-result").first(), []);

      await openView(page, "Questions");
      const show = page.getByRole("group", {name: phone ? "Questions" : "Show", exact: true});
      const needsAnswer = show.getByRole("button").filter({hasText: "Needs your answer"});
      const answered = show.getByRole("button", {name: "Answered", exact: true});
      await expect(needsAnswer.locator(".question-count-badge")).toHaveText("1");
      await checkState(page, info, `${width}-${theme}-Questions-needs-answer`, page.locator(".question-row").first(),
        [["Needs your answer", needsAnswer], ["Answered", answered]], phone);

      await answered.click();
      await expect(answered).toHaveAttribute("aria-pressed", "true");
      await checkState(page, info, `${width}-${theme}-Questions-answered`, page.locator(".question-row").first(),
        [["Needs your answer", needsAnswer], ["Answered", answered]], phone);
    }
  });
});
