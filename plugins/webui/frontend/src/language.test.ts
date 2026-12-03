import {describe, expect, it} from "vitest";
import {chooseLanguage} from "./language";
import {t, i18n} from "./i18n";

describe("choosing the language (AT-460 L-1)", () => {
  it("follows the first browser language we have", () => {
    expect(chooseLanguage("auto", ["fr-CA", "en"])).toBe("fr");
    expect(chooseLanguage("auto", ["de", "es-MX"])).toBe("es");
    expect(chooseLanguage("auto", ["ru-RU"])).toBe("ru");
  });
  it("takes any zh as Simplified Chinese and otherwise English", () => {
    expect(chooseLanguage("auto", ["zh-TW"])).toBe("zh");
    expect(chooseLanguage("auto", ["zh_Hant_HK"])).toBe("zh");
    expect(chooseLanguage("auto", ["de", "it"])).toBe("en");
    expect(chooseLanguage("auto", [])).toBe("en");
  });
  it("a chosen language wins over the browser", () => { expect(chooseLanguage("ru", ["fr"])).toBe("ru"); expect(chooseLanguage("en", ["zh"])).toBe("en"); });
});

describe("the translate function", () => {
  it("shows the English text, never the key, for a key English has; interpolates without escaping", () => {
    i18n.addResource("en", "translation", "test.hello", "Hello {{name}}");
    i18n.addResource("en", "translation", "test.count_one", "{{count}} thing");
    i18n.addResource("en", "translation", "test.count_other", "{{count}} things");
    expect(t("test.hello", {name: "<b>&Ana</b>"})).toBe("Hello <b>&Ana</b>");
    expect(t("test.count", {count: 1})).toBe("1 thing");
    expect(t("test.count", {count: 5})).toBe("5 things");
  });
});
