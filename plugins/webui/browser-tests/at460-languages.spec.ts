import {expect, test} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {openSettings} from "./phone-controls";
import {seedCatalogRoom, useMock} from "./catalog-surfaces";
import {at460Locales, catalog, chooseLanguage, languageStorageKey, openInStoredLanguage, pluralText, setStoredLanguage, translated, type AT460Locale} from "./at460-helpers";

const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179);
const mock = `http://127.0.0.1:${port}`;
useMock(mock);

test.beforeEach(async ({page, request}) => seedCatalogRoom(page, request));

for (const [languages, expected] of [["fr-CA", "fr"], ["zh-TW", "zh"], ["de", "en"]] as const) {
  test(`AT-460 A-4 auto chooses ${expected} for navigator.languages starting ${languages}`, async ({page}) => {
    await page.addInitScript(values => {
      Object.defineProperty(navigator, "languages", {configurable: true, get: () => values});
      Object.defineProperty(navigator, "language", {configurable: true, get: () => values[0]});
    }, [languages]);
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await expect(page.locator("html")).toHaveAttribute("lang", expected);
  });
}

test("AT-460 A-4 a chosen Russian language applies immediately and survives reload", async ({page}) => {
  await openPaired(page);
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await chooseLanguage(page, "ru");
  expect(await page.evaluate(key => localStorage.getItem(key), languageStorageKey)).toBe('"ru"');
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("lang", "ru");
});

test("AT-460 A-5 a failed Russian catalog keeps English painted and retries the saved choice on reload", async ({page}) => {
  let attempts = 0;
  await page.route(url => /(?:^|[./_-])ru(?:[./_-]|$)/i.test(url.pathname), route => {
    attempts++;
    return attempts === 1 ? route.abort("failed") : route.continue();
  });
  await openPaired(page);
  await openSettings(page);
  const settings = page.getByRole("dialog", {name: "Settings", exact: true});
  await settings.getByRole("tab", {name: "General", exact: true}).click();
  const language = settings.getByRole("combobox", {name: "Language", exact: true});
  await expect(language).toBeVisible();
  await language.selectOption("ru");
  await expect(page.getByText("Couldn't load Russian. Showing English.", {exact: true})).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  expect(await page.evaluate(key => localStorage.getItem(key), languageStorageKey)).toBe('"ru"');
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("lang", "ru");
  expect(attempts, "the saved choice asks for Russian again").toBeGreaterThanOrEqual(2);
});

async function openSpanishRoom(page: import("@playwright/test").Page) {
  await openPaired(page);
  await chooseLanguage(page, "es");
  const settings = page.getByRole("dialog").filter({has: page.locator('[role="tablist"]')});
  await settings.getByRole("tab", {name: translated("es", "Room"), exact: true}).click();
  const row = settings.locator('[data-config-key="display_name"]');
  await expect(row.locator(".ui-form-label-text")).toHaveText(catalog("es")["room.setting.display_name.label"]);
  const tip = row.locator(".ui-info-tip");
  const described = await tip.getAttribute("aria-describedby");
  expect(described).toBeTruthy();
  await expect(page.locator(`#${described}`)).toHaveText(catalog("es")["room.setting.display_name.help"]);
  return {settings, row};
}

for (const refusal of [
  {name: "known", code: "channel_archived", message: "room English must not leak", expected: () => catalog("es")["room.error.channel_archived"]},
  {name: "unknown", code: "future_room_reason", message: "The room's exact English future refusal.", expected: () => "The room's exact English future refusal."},
] as const) {
  test(`AT-460 A-6 Spanish Room settings and a ${refusal.name} room refusal`, async ({page}) => {
    await page.route(url => url.pathname.endsWith("/api/v1/config/settings"), route => route.request().method() === "PUT"
      ? route.fulfill({status: 409, json: {error: {code: refusal.code, message: refusal.message}}}) : route.continue());
    const {row} = await openSpanishRoom(page);
    const input = row.locator("input").first();
    await input.fill(`${await input.inputValue()} AT460`);
    await row.getByRole("button", {name: translated("es", "Save"), exact: true}).click();
    await expect(row.getByRole("alert")).toHaveText(refusal.expected());
  });
}

async function formatChecks(page: import("@playwright/test").Page, locale: AT460Locale, count: number) {
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/question-batches") && url.searchParams.get("state") === "open", async route => {
    const response = await route.fetch(), body = await response.json(); body.total = count; await route.fulfill({response, json: body});
  });
  await openInStoredLanguage(page, locale);
  const separator = page.locator(".day-separator:visible").first();
  await expect(separator).toBeVisible();
  const messageTime = separator.locator("xpath=ancestor::li[1]").locator("time").first();
  await expect(messageTime).toBeVisible();
  const instant = await messageTime.getAttribute("datetime");
  expect(instant).toBeTruthy();
  const expected = await page.evaluate(([value, language]) => ({
    day: new Intl.DateTimeFormat(language, {dateStyle: "full"}).format(new Date(value)),
    full: new Intl.DateTimeFormat(language, {dateStyle: "full", timeStyle: "short"}).format(new Date(value)),
  }), [instant!, locale] as const);
  await expect(separator).toHaveText(expected.day);
  await expect(messageTime).toHaveAttribute("title", expected.full);
  const badge = page.locator(".question-badge").first();
  await expect(badge).toHaveAttribute("aria-label", pluralText(locale, count, "waiting for your answer"));
}

for (const locale of at460Locales) test(`AT-460 A-7 ${locale} formats a message time, day and count`, async ({page}) => formatChecks(page, locale, 2));
for (const count of [1, 5, 21]) test(`AT-460 A-7 Russian plural at ${count}`, async ({page}) => formatChecks(page, "ru", count));
