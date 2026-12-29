import {composerText} from "./composer-editor-helpers";
import {expect, test} from "./csp-test";
import {openPaired} from "./auth-helpers";
import {openSettings} from "./phone-controls";
import {seedCatalogRoom, useMock} from "./catalog-surfaces";
import {reachMessage, useDemoHistory} from "./conversation-window";
import {languageSwitchLocales, catalog, catalogText, chooseLanguage, languageStorageKey, openInStoredLanguage, pluralText, setStoredLanguage, translated, type LanguageSwitchLocale} from "./language-fixtures";

const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4179);
const mock = `http://127.0.0.1:${port}`;
useMock(mock);

test.beforeEach(async ({page, request}) => seedCatalogRoom(page, request));

for (const [languages, expected] of [["fr-CA", "fr"], ["zh-TW", "zh"], ["de", "en"]] as const) {
  test(`auto chooses ${expected} for navigator.languages starting ${languages}`, async ({page}) => {
    await page.addInitScript(values => {
      Object.defineProperty(navigator, "languages", {configurable: true, get: () => values});
      Object.defineProperty(navigator, "language", {configurable: true, get: () => values[0]});
    }, [languages]);
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await expect(page.locator("html")).toHaveAttribute("lang", expected);
  });
}

test("a chosen Russian language applies immediately and survives reload", async ({page}) => {
  await openPaired(page);
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await chooseLanguage(page, "ru");
  expect(await page.evaluate(key => localStorage.getItem(key), languageStorageKey)).toBe('"ru"');
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("lang", "ru");
});

test("a failed Russian catalog is silent before mount, then shows one dismissible room notice and retries", async ({page}) => {
  let attempts = 0;
  let fail = true;
  await page.route(url => /(?:^|[./_-])ru(?:[./_-]|$)/i.test(url.pathname), route => {
    attempts++;
    if (fail) {
      return route.abort("failed");
    }
    return route.continue();
  });

  await setStoredLanguage(page, "ru");
  const fixture = await (await page.request.get(`${mock}/test/auth`)).json() as {public_prefix: string; code: string};
  const catalogFailed = page.waitForEvent("console", message =>
    message.type() === "warning" && message.text().startsWith("Teamup language catalog failed ru "));
  await page.goto(`${mock}${fixture.public_prefix}`);
  await catalogFailed;
  await expect(page.getByRole("textbox", {name: "Enter code", exact: true})).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await expect(page.getByText("Couldn't load Русский. Showing English.", {exact: true})).toHaveCount(0);

  await page.getByRole("textbox", {name: "Enter code", exact: true}).fill(fixture.code);
  await page.getByRole("button", {name: "Pair browser", exact: true}).click();
  await page.getByRole("textbox", {name: "Browser name", exact: true}).fill("language-switch language handoff");
  await page.getByRole("button", {name: "Save and continue", exact: true}).click();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  const notice = page.getByRole("alert").filter({hasText: "Couldn't load Русский. Showing English."});
  await expect(notice).toBeVisible();
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  expect(await notice.evaluate(element => {
    const box = element.getBoundingClientRect();
    const painted = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
    return painted !== null && element.contains(painted);
  }), "the mounted room's language notice is the painted element at its centre").toBe(true);
  await notice.getByRole("button", {name: "Dismiss", exact: true}).click();
  await expect(notice).toHaveCount(0);
  expect(await page.evaluate(key => localStorage.getItem(key), languageStorageKey)).toBe('"ru"');

  fail = false;
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("lang", "ru");
  expect(attempts, "the saved choice asks for Russian again").toBeGreaterThanOrEqual(2);
});

test("a live Spanish switch retranslates a rendered code block and a retained error", async ({page, request}) => {
  await useDemoHistory(request, ["msg_054", "msg_055"]);
  await page.route(url => url.pathname.endsWith("/api/v1/messages"), route => route.request().method() === "POST"
    ? route.fulfill({status: 500, headers: {"X-Teamup-Proxy-Admission": "unknown"},
      json: {error: {code: "internal", message: "language-switch uncertain send"}}})
    : route.continue());
  await openPaired(page);
  const message = await reachMessage(page, "msg_055");
  const snippet = message.locator(".code-snippet").first();
  await expect(snippet.getByRole("button", {name: "Copy code", exact: true})).toBeVisible();
  await expect(snippet.getByRole("group", {name: "Code block", exact: true})).toBeVisible();

  const composer = page.locator("form.composer");
  await composer.getByRole("textbox", {name: "Message", exact: true}).fill("language-switch retained error");
  await composer.getByRole("button", {name: "Send message", exact: true}).click();
  const error = composer.locator('.notice[role="status"]');
  await expect(error).toHaveText(catalogText("en", "state.mayHaveSent") + "Retry");

  await openSettings(page);
  const settings = page.getByRole("dialog").filter({has: page.locator('[role="tablist"]')});
  await expect(settings).toHaveAccessibleName("Settings");
  const language = settings.getByRole("combobox", {name: "Language", exact: true});
  await expect(language).toBeVisible();
  await language.selectOption("es");
  await expect(page.locator("html")).toHaveAttribute("lang", "es");
  await expect(error).toHaveText(catalogText("es", "state.mayHaveSent") + catalogText("es", "app.retry"));

  await settings.getByRole("button", {name: catalogText("es", "ui.close"), exact: true}).click();
  await expect(snippet.getByRole("button", {name: catalogText("es", "markdown.copyCode"), exact: true})).toBeVisible();
  await expect(snippet.getByRole("group", {name: catalogText("es", "markdown.codeBlock"), exact: true})).toBeVisible();
});

test("an updating plugin badge is Spanish", async ({page}) => {
  await page.route(url => url.pathname.endsWith("/api/v1/plugin-releases"), route => route.fulfill({json: {
    releases_state: "available",
    plugins: [{plugin_id: "teamup.session-manager", newest_version: "1.0.0", versions: ["1.0.0"]}],
  }}));
  await openPaired(page);
  const phone = page.viewportSize()!.width <= 640;
  let settingsButton: ReturnType<typeof page.getByRole>;
  if (phone) {
    const more = page.getByRole("button", {name: catalogText("en", "app.moreUpdate"), exact: true});
    await expect(more).toBeVisible();
    await expect(more.locator(".update-dot-button")).toBeVisible();
    await more.click();
    settingsButton = page.getByRole("menuitem", {name: catalogText("en", "app.settingsUpdate"), exact: true});
  } else {
    settingsButton = page.getByRole("button", {name: catalogText("en", "app.settingsUpdate"), exact: true});
  }
  await expect(settingsButton).toBeVisible();
  await expect(settingsButton.locator(phone ? ".update-dot-tab" : ".update-dot-button")).toBeVisible();
  await settingsButton.click();
  const settings = page.getByRole("dialog").filter({has: page.locator('[role="tablist"]')});
  await settings.getByRole("combobox", {name: "Language", exact: true}).selectOption("es");
  await expect(page.locator("html")).toHaveAttribute("lang", "es");
  await expect(settings).toHaveAccessibleName(catalogText("es", "runtime.settings"));
  await settings.getByRole("tab", {name: catalogText("es", "runtime.tab.pluginsUpdate"), exact: true}).click();

  const update = settings.getByRole("button", {name: catalogText("es", "runtime.updateTo", {version: "1.0.0"}), exact: true});
  const plugin = update.locator("xpath=ancestor::li[contains(@class, 'plugin-row')]");
  await update.click();
  const dialog = page.getByRole("dialog").last();

  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  const installRoute = (url: URL) => url.pathname.endsWith("/api/v1/plugin-releases:install");
  await page.route(installRoute, async route => {
    await held;
    await route.fulfill({json: {outcome: "installed"}});
  });
  try {
    await dialog.getByRole("button", {name: catalogText("es", "runtime.update"), exact: true}).click();
    await expect(plugin.locator(".plugin-state")).toHaveText(catalogText("es", "runtime.pendingLabel", {
      label: catalogText("es", "runtime.release.Updating"),
    }));
  } finally {
    release();
    await page.unroute(installRoute);
  }
});

async function openSpanishRoom(page: import("@playwright/test").Page) {
  await page.route(url => url.pathname.endsWith("/api/v1/config"), route => route.request().method() === "GET"
    ? route.fulfill({json: {
      revision: "language-switch-config-1", problems: [], plugins: {}, templates: {}, entries: [{
        key: "display_name", label: "Room name fallback", group: "room", unit: "text",
        minimum: null, maximum: null, never_value: null, saved: "Teamup", running: "Teamup", default: null,
        start_only: false, applies_at_next_start: false, meaning: "English fallback must not be shown.",
      }],
    }}) : route.continue());
  await openPaired(page);
  await chooseLanguage(page, "es");
  const settings = page.getByRole("dialog").filter({has: page.locator('[role="tablist"]')});
  await settings.getByRole("tab", {name: translated("es", "Room"), exact: true}).click();
  const row = settings.locator('[data-config-key="display_name"]');
  const label = catalog("es")["room.setting.display_name.label"];
  expect(label, "Spanish Room name label exists in the catalog").toBeDefined();
  await expect(row.locator(".ui-form-label-text")).toHaveText(label);
  const tip = row.locator(".ui-info-tip");
  const described = await tip.getAttribute("aria-describedby");
  expect(described).toBeTruthy();
  const help = catalog("es")["room.setting.display_name.help"];
  expect(help, "Spanish Room name help exists in the catalog").toBeDefined();
  await tip.focus();
  const helpParagraph = page.locator(`#${described}`).locator(":scope > p").first();
  await expect(helpParagraph).toBeVisible();
  await expect(helpParagraph).toHaveText(help);
  await tip.press("Escape");
  return {settings, row};
}

for (const refusal of [
  {name: "known", code: "channel_archived", message: "room English must not leak", expected: () => catalog("es")["room.error.channel_archived"]},
  {name: "unknown", code: "future_room_reason", message: "The room's exact English future refusal.", expected: () => catalog("es")["failure.conflict"]},
] as const) {
  test(`Spanish Room settings and a ${refusal.name} room refusal`, async ({page}) => {
    await page.route(url => url.pathname.endsWith("/api/v1/config/settings"), route => route.request().method() === "PUT"
      ? route.fulfill({status: 409, json: {error: {code: refusal.code, message: refusal.message}}}) : route.continue());
    const {row} = await openSpanishRoom(page);
    const input = row.locator("input").first();
    await input.fill(`${await composerText(input)} language-switch`);
    await row.getByRole("button", {name: translated("es", "Save"), exact: true}).click();
    const message = refusal.expected();
    expect(message, "Spanish refusal text exists in the catalog").toBeDefined();
    await expect(row.getByRole("alert").locator("p")).toHaveText([message]);
  });
}

async function formatChecks(page: import("@playwright/test").Page, locale: LanguageSwitchLocale, count: number) {
  await page.route(url => url.pathname.endsWith("/api/v1/members/human_self/question-batches") && url.searchParams.get("state") === "open", async route => {
    const response = await route.fetch(), body = await response.json(); body.total = count; await route.fulfill({response, json: body});
  });
  await openInStoredLanguage(page, locale);
  await reachMessage(page, "msg_000");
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

for (const locale of languageSwitchLocales) test(`${locale} formats a message time, day and count`, async ({page}) => formatChecks(page, locale, 2));
for (const count of [1, 5, 21]) test(`Russian plural at ${count}`, async ({page}) => formatChecks(page, "ru", count));
