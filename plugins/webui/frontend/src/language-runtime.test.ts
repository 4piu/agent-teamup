// @vitest-environment jsdom
import {afterEach, describe, expect, it, vi} from "vitest";
import {applyLanguage, catalogURL, failedLanguage, languageFailureText, resetLanguageForTest, shownDirection, shownLanguage} from "./language-runtime";
import {i18n, t} from "./i18n";

const answer = (body: unknown, status = 200) => Promise.resolve(new Response(JSON.stringify(body), {status, headers: {"Content-Type": "application/json"}}));
afterEach(() => resetLanguageForTest());

describe("showing a language (AT-460 L-1 to L-4)", () => {
  it("swaps the catalog and document direction on auto and explicit switches (AT-481)", async () => {
    const seen: string[][] = [];
    const observe = () => {
      const {lang, dir} = document.documentElement;
      seen.push([lang, dir, shownDirection(), t("settings.language")]);
    };
    i18n.on("languageChanged", observe);
    try {
      const fetcher = vi.fn(() => answer({"settings.language": "اللغة"}));
      await applyLanguage("auto", ["ar-EG"], fetcher);
      await applyLanguage("en", [], fetcher);
      await applyLanguage("ar", [], fetcher);
      expect(seen).toEqual([
        ["ar", "rtl", "rtl", "اللغة"],
        ["en", "ltr", "ltr", "Language"],
        ["ar", "rtl", "rtl", "اللغة"],
      ]);
      expect(fetcher).toHaveBeenCalledTimes(1);
    } finally {
      i18n.off("languageChanged", observe);
    }
  });
  it("fetches the chosen catalog, then switches the texts and <html lang> at once", async () => {
    const fetcher = vi.fn(() => answer({"settings.language": "Langue"}));
    await applyLanguage("fr", [], fetcher);
    expect(fetcher).toHaveBeenCalledWith(catalogURL("fr"), expect.anything());
    expect(shownLanguage()).toBe("fr");
    expect(document.documentElement.lang).toBe("fr");
    expect(t("settings.language")).toBe("Langue");
  });
  it("follows the browser on auto, and loads a language once", async () => {
    const fetcher = vi.fn(() => answer({"settings.language": "Idioma"}));
    await applyLanguage("auto", ["de", "es-MX"], fetcher);
    expect(shownLanguage()).toBe("es");
    await applyLanguage("en", [], fetcher);
    await applyLanguage("es", [], fetcher);
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(shownLanguage()).toBe("es");
  });
  it("a key a language lacks shows its English text, never the key (L-4)", async () => {
    await applyLanguage("ru", [], () => answer({}));
    expect(shownLanguage()).toBe("ru");
    expect(t("settings.language")).toBe("Language");
  });
  it("a failed load keeps the previous language and reports in English; the next try loads (L-3)", async () => {
    await applyLanguage("fr", [], () => answer({"settings.language": "Langue"}));
    await applyLanguage("ru", [], () => answer({}, 503));
    expect(shownLanguage()).toBe("fr");
    expect(failedLanguage()).toBe("ru");
    expect(languageFailureText("ru")).toBe("Couldn't load Русский. Showing English.");
    await applyLanguage("ru", [], () => answer({"settings.language": "Язык"}));
    expect(failedLanguage()).toBe("ru"); // the same language asked for again is the same load: its failure stays shown
    await applyLanguage("en", []);
    await applyLanguage("ru", [], () => answer({"settings.language": "Язык"}));
    expect(failedLanguage()).toBeUndefined();
    expect(t("settings.language")).toBe("Язык");
  });
  it("the page start and the mounted app asking for one language make one request", async () => {
    const fetcher = vi.fn(() => answer({}));
    await Promise.all([applyLanguage("zh", [], fetcher), applyLanguage("zh", [], fetcher)]);
    expect(fetcher).toHaveBeenCalledTimes(1);
  });
  it("a load that was superseded by a later choice is dropped", async () => {
    let release!: (value: Response) => void;
    const slow = new Promise<Response>(resolve => { release = resolve; });
    const first = applyLanguage("zh", [], () => slow);
    await applyLanguage("en", []);
    release(new Response("{}"));
    await first;
    expect(shownLanguage()).toBe("en");
  });
  it("a body that is not a catalog fails the load", async () => {
    await applyLanguage("zh", [], () => answer([1]));
    expect(failedLanguage()).toBe("zh");
    expect(shownLanguage()).toBe("en");
  });
});
