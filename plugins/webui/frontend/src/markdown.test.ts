import {describe, expect, it} from "vitest";
import {isMarkdown, plainMarkdownExcerpt, renderMarkdown} from "./markdown";

describe("message markdown", () => {
  it("renders the allowed syntax", () => {
    const html = renderMarkdown("**bold** and *em* and `code`\n\n- one\n- two\n\n1. first\n\n> quoted\n\n# Heading\n\n```go\nfunc x() {}\n```");
    expect(html).toContain("<strong>bold</strong>");
    expect(html).toContain("<em>em</em>");
    expect(html).toContain("<code dir=\"ltr\">code</code>");
    expect(html).toContain("<ul>");
    expect(html).toContain("<ol>");
    expect(html).toContain("<blockquote>");
    expect(html).toContain("<h1 dir=\"auto\">Heading</h1>");
    expect(html).toContain('<pre dir="ltr" tabindex="0" role="group" aria-label="Code block"><code class="language-go">func x() {}');
  });

  it("adds one copy action only to each block and keeps escaped payload bytes", () => {
    const html = renderMarkdown("Prose `inline`\n\n```txt\n  λ & <tag> \\path\t\n\n```\n\n    indented\n");
    expect(html.match(/aria-label="Copy code"/g)).toHaveLength(2);
    expect(html).toContain('<code class="language-txt">  λ &amp; &lt;tag&gt; \\path\t\n\n</code>');
    expect(html).toContain('<pre dir="ltr" tabindex="0" role="group" aria-label="Code block"><code>indented\n</code>');
    expect(html).toContain('<code dir="ltr">inline</code>');
  });

  it("lets each paragraph resolve its direction while code stays left to right", () => {
    expect(renderMarkdown("English\n\nالعربية\n\n`teamup --help`")).toContain(
      '<p dir="auto">English</p>\n<p dir="auto">العربية</p>\n<p dir="auto"><code dir="ltr">teamup --help</code></p>',
    );
  });

  it("keeps raw HTML as text", () => {
    const html = renderMarkdown('<img src=x onerror="alert(1)"> <script>alert(2)</script>');
    expect(html).not.toContain("<img");
    expect(html).not.toContain("<script");
    expect(html).toContain("&lt;img");
  });

  it("renders tables inside a scroll box, with cell text escaped", () => {
    const html = renderMarkdown("| a | b |\n|---|---|\n| 1 | <script>x</script> |");
    expect(html).toContain('<div class="table-scroll" tabindex="0"><table>');
    expect(html).toContain('<th dir="auto">a</th>');
    expect(html).toContain('<td dir="auto">1</td>');
    expect(html).not.toContain("<script");
  });

  it("does not render images, horizontal rules or strikethrough", () => {
    const html = renderMarkdown("![alt](https://example.com/a.png)\n\n---\n\n~~gone~~");
    expect(html).not.toContain("<hr");
    expect(html).not.toContain("<img");
    expect(html).not.toContain("<s>");
    expect(html).not.toContain("<del>");
  });

  it("links only http, https and mailto, and says links open a new tab", () => {
    const allowed = renderMarkdown("[site](https://example.com) [plain](http://example.com) [mail](mailto:a@example.com)");
    expect(allowed.match(/<a /g)).toHaveLength(3);
    expect(allowed).toContain('target="_blank"');
    expect(allowed).toContain('rel="noopener noreferrer"');
    expect(allowed).toContain('<span class="visually-hidden"> (opens in a new tab)</span></a>');
    for (const target of ["javascript:alert(1)", "data:text/html,x", "vbscript:x", "file:///etc/passwd", "/relative"]) {
      const html = renderMarkdown(`[bad](${target})`);
      expect(html, target).not.toContain("<a ");
    }
  });

  it("does not turn bare URLs into links", () => {
    expect(renderMarkdown("see https://example.com now")).not.toContain("<a ");
  });

  it("treats only text/markdown as markdown", () => {
    expect(isMarkdown("text/markdown")).toBe(true);
    expect(isMarkdown("text/plain")).toBe(false);
  });
});

describe("plain search excerpts", () => {
  const project = (text: string, words: string[]) => {
    const ranges = words.map((word): [number, number] => { const start = Array.from(text.slice(0, text.indexOf(word))).length; return [start, start + Array.from(word).length]; }).sort((a, b) => a[0] - b[0]);
    const result = plainMarkdownExcerpt(text, ranges);
    expect(result.ranges.map(([start, end]) => Array.from(result.text).slice(start, end).join(""))).toEqual(words);
    return result.text;
  };
  it("strips formatting while preserving emoji and accented match coordinates", () => {
    expect(project("# Plan\n\n😀 **café** and _work_ with `code`", ["café", "code"])).toBe("Plan\n😀 café and work with code");
  });
  it("preserves nested emphasis matches and punctuation inside code", () => {
    expect(project("***bold*** and `a_b **code**`", ["bold", "code"])).toBe("bold and a_b **code**");
  });
  it("shows a matched URL target without creating an interactive link", () => {
    expect(project("[site](https://example.com/path)", ["example"])).toBe("site (https://example.com/path)");
    expect(project("[site](https://example.com/path)", ["site"])).toBe("site");
    expect(project("<https://example.com/path>", ["example"])).toBe("https://example.com/path");
  });
  it("keeps raw HTML literal and makes no markup from it", () => {
    expect(project('<script>alert(1)</script> **text**', ["alert"])).toBe('<script>alert(1)</script> text');
  });
  it("does not confuse source text with the private coordinate annotations", () => {
    expect(project("\uE0000o\uE001 **word**", ["word"])).toBe("\uE0000o\uE001 word");
  });
});
