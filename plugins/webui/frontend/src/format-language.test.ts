import {afterEach, describe, expect, it} from "vitest";
import {formattingLocale, i18n} from "./i18n";
import {formatDay, formatTime} from "./time-format";
import {formatReplyDeadline} from "./reply-deadline";

// AT-460 L-7 / A-7: dates, times, counts and plural forms follow the active language.
const options = {timeZone: "UTC", now: Date.parse("2026-10-21T12:00:00Z")};
afterEach(async () => { await i18n.changeLanguage("en"); });

describe("formats follow the active language", () => {
  it("a date divider, a message time and a count are formatted for the active language", async () => {
    i18n.addResourceBundle("fr", "translation", {"timeFormat.minutes_one": "il y a {{count}} min", "timeFormat.minutes_other": "il y a {{count}} min"}, true, true);
    const at = Date.parse("2026-10-20T09:05:00Z");
    expect(formatDay(at, {timeZone: "UTC"})).toBe("Tuesday, October 20, 2026");
    expect(formatTime(at, options)).toBe("Tue 9:05 AM");
    expect(new Intl.NumberFormat(i18n.language).format(1234.5)).toBe("1,234.5");
    await i18n.changeLanguage("fr");
    expect(formatDay(at, {timeZone: "UTC"})).toBe("mardi 20 octobre 2026");
    expect(formatTime(at, options)).toBe("mar. 09:05");
    expect(formatTime(options.now - 5 * 60_000, options)).toBe("il y a 5 min");
    expect(new Intl.NumberFormat(i18n.language).format(1234.5)).toBe(new Intl.NumberFormat("fr").format(1234.5));
    expect(new Intl.NumberFormat(i18n.language).format(1234.5)).not.toBe("1,234.5");
  });
  it("an injected locale wins over the active language", async () => {
    await i18n.changeLanguage("fr");
    expect(formatDay(Date.parse("2026-10-20T09:05:00Z"), {timeZone: "UTC", locale: "en-US"})).toBe("Tuesday, October 20, 2026");
  });
  it("a reply deadline follows the language and keeps a 24-hour clock", async () => {
    expect(formatReplyDeadline("2026-10-21T14:02:00Z", options)).toBe("14:02");
    expect(formatReplyDeadline("2026-10-25T14:02:00Z", options)).toBe("Oct 25, 14:02");
    await i18n.changeLanguage("fr");
    expect(formatReplyDeadline("2026-10-25T14:02:00Z", options)).toContain("oct");
  });
  it("keeps Arabic date wording and Latin digits for times, counts and sizes", async () => {
    i18n.addResourceBundle("ar", "translation", {"timeFormat.minutes_two": "دقيقتان"}, true, true);
    await i18n.changeLanguage("ar");
    const date = formatDay(Date.parse("2026-10-20T09:05:00Z"), {timeZone: "UTC"});
    expect(date).toMatch(/\p{Script=Arabic}/u);
    expect(date).toContain("2026");
    expect(formatReplyDeadline("2026-10-21T14:02:00Z", options)).toBe("14:02");
    expect(new Intl.NumberFormat(formattingLocale()).format(1234.5)).toBe("1,234.5");
    expect(formatTime(options.now - 2 * 60_000, options)).toBe("دقيقتان");
  });
  it("Russian plural forms for 1, 2, 5 and 21 come from Intl.PluralRules into the catalog's categories", async () => {
    i18n.addResourceBundle("ru", "translation", {"test.items_one": "{{count}} элемент", "test.items_few": "{{count}} элемента", "test.items_many": "{{count}} элементов", "test.items_other": "{{count}} элемента"}, true, true);
    const rules = new Intl.PluralRules("ru");
    expect([1, 2, 5, 21].map(count => rules.select(count))).toEqual(["one", "few", "many", "one"]);
    await i18n.changeLanguage("ru");
    expect([1, 2, 5, 21].map(count => i18n.t("test.items", {count}))).toEqual(["1 элемент", "2 элемента", "5 элементов", "21 элемент"]);
  });
});
