import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";

// AT-448 L-4 (Alice's ruling, msg_zyy01bcnze8v3gfkj3tjanyevr): type until the text wraps to a second and a
// third line. After every key, the composer box shows every line (up to its maximum) and the caret line is inside it.
const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const box = (page: Page) => page.locator("#composer-text");
const paint = (page: Page) => page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
const words = "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma tau upsilon phi chi psi omega ";

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
});

test("AT-448 L-4: the composer shows every line and the caret line after every key", async ({page}, info) => {
  test.setTimeout(120_000);
  if (info.project.name === "desktop") await page.setViewportSize({width: 1440, height: 900});
  await openPaired(page);
  await box(page).click();
  const lineHeight = await box(page).evaluate(element => parseFloat(getComputedStyle(element).lineHeight) || 20);
  const text = words.repeat(4);
  const faults: string[] = [];
  let tallest = 0;
  for (let index = 0; index < text.length; index++) {
    await page.keyboard.type(text[index]);
    await paint(page);
    const state = await box(page).evaluate(element => {
      const style = getComputedStyle(element);
      const max = style.maxHeight === "none" ? Infinity : parseFloat(style.maxHeight);
      return {client: element.clientHeight, content: element.scrollHeight, top: element.scrollTop, max};
    });
    tallest = Math.max(tallest, state.content);
    // The box equals the content height up to its maximum, and the caret (at the end of the text) is inside it. 3 px absorbs the phone box's 2 px border on main.
    if (state.client < Math.min(state.content, state.max) - 3) faults.push(`key ${index + 1}: box ${state.client}px for ${state.content}px of text (max ${state.max})`);
    else if (state.top + state.client < state.content - 3) faults.push(`key ${index + 1}: caret line below the box (scrollTop ${state.top}, box ${state.client}, content ${state.content})`);
  }
  expect(tallest, "the text reached a third line").toBeGreaterThanOrEqual(lineHeight * 3 - 1);
  expect(faults.slice(0, 5), `${faults.length} keys left lines or the caret outside the box`).toEqual([]);
});
