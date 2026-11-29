import {openPaired, expectPageConnected} from "./auth-helpers";
import {expect, test} from "./csp-test";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const uncertainText = "The message may have been sent. Retry sends the same message; it won't arrive twice.";

test.beforeEach(async ({request}) => { await request.post(`${mock}/test/reset`); });
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("AT-354 B-1 a failed send shows only the message and action for that failure", async ({page, request}, info) => {
  test.skip(info.project.name !== "desktop", "B-1 covers the desktop composer reviewed in V-1");
  const keys: string[] = [];
  let writes = 0;
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), route => {
    if (route.request().method() !== "POST") return route.continue();
    writes++;
    keys.push(route.request().headers()["idempotency-key"]);
    if (writes === 1) return route.fulfill({status: 500, headers: {"X-Teamup-Proxy-Admission": "unknown"},
      json: {error: {code: "internal", message: "Injected uncertain send"}}});
    if (writes === 3) return route.fulfill({status: 422, headers: {"X-Teamup-Proxy-Admission": "not-sent"},
      json: {error: {code: "invalid_request", message: "Injected refused send"}}});
    return route.continue();
  });

  await openPaired(page);
  await expectPageConnected(page);
  const composer = page.locator("form.composer");
  const box = composer.getByRole("textbox", {name: "Message", exact: true});
  const send = composer.getByRole("button", {name: "Send message", exact: true});

  const uncertainMessage = "AT-354 uncertain message arrives once";
  await box.fill(uncertainMessage);
  await send.click();
  await expect.poll(() => writes).toBe(1);
  const notice = composer.locator(".notice.warning");
  await expect(notice).toHaveCount(1);
  await expect(notice).toHaveText(uncertainText + "Retry");
  await expect(composer.locator('[role="alert"].validation-error')).toHaveCount(0);
  await expect(composer.locator('.notice.warning, [role="alert"].validation-error')).toHaveCount(1);
  const paragraphMargins = await notice.locator("p").evaluate(element => {
    const style = getComputedStyle(element);
    return {top: style.marginTop, bottom: style.marginBottom};
  });
  expect(paragraphMargins).toEqual({top: "0px", bottom: "0px"});

  await notice.getByRole("button", {name: "Retry", exact: true}).click();
  await expect.poll(() => writes).toBe(2);
  await expect(notice).toHaveCount(0);
  expect(keys[1]).toBe(keys[0]);
  await expect(page.getByText(uncertainMessage, {exact: true})).toHaveCount(1);
  const ledger = await (await request.get(`${mock}/test/message-attempts`)).json();
  expect(ledger.admissions).toBe(1);
  expect(ledger.attempts).toHaveLength(1);
  expect(ledger.attempts[0].key).toBe(keys[0]);

  await box.fill("AT-354 refused message stays as a draft");
  await send.click();
  await expect.poll(() => writes).toBe(3);
  const refused = composer.locator('[role="alert"].validation-error');
  await expect(refused).toHaveCount(1);
  await expect(refused).not.toBeEmpty();
  await expect(composer.locator(".notice.warning")).toHaveCount(0);
  await expect(composer.getByRole("button", {name: "Retry", exact: true})).toHaveCount(0);
  await expect(composer.locator('.notice.warning, [role="alert"].validation-error')).toHaveCount(1);
});
