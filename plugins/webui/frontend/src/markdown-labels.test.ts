// @vitest-environment jsdom
import {afterEach, describe, expect, it} from "vitest";
import {renderMarkdown} from "./markdown";
import {i18n} from "./i18n";

afterEach(() => { i18n.removeResourceBundle("fr", "translation"); void i18n.changeLanguage("en"); });

describe("translated labels in rendered Markdown (AT-460 L-10)", () => {
  it("keep their quotes, ampersands and brackets as text, not as markup", () => {
    i18n.addResourceBundle("fr", "translation", {"markdown.copyCode": 'Copier le "code" <b> & co', "markdown.codeBlock": 'Bloc de "code"', "markdown.newTab": 'dans un "nouvel" onglet'});
    void i18n.changeLanguage("fr");
    const page = document.createElement("div");
    page.innerHTML = renderMarkdown("[a](https://example.com)\n\n```\nx\n```");
    expect(page.querySelector(".code-copy")!.getAttribute("aria-label")).toBe('Copier le "code" <b> & co');
    expect(page.querySelector(".code-copy")!.getAttribute("data-tooltip")).toBe('Copier le "code" <b> & co');
    expect(page.querySelector("pre")!.getAttribute("aria-label")).toBe('Bloc de "code"');
    expect(page.querySelector("a .visually-hidden")!.textContent).toBe(' (dans un "nouvel" onglet)');
  });
});
