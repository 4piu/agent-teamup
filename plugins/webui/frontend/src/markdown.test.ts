import {describe, expect, it} from "vitest";
import {isMarkdown, renderMarkdown} from "./markdown";

describe("message markdown", () => {
  it("renders the allowed syntax", () => {
    const html = renderMarkdown("**bold** and *em* and `code`\n\n- one\n- two\n\n1. first\n\n> quoted\n\n# Heading\n\n```go\nfunc x() {}\n```");
    expect(html).toContain("<strong>bold</strong>");
    expect(html).toContain("<em>em</em>");
    expect(html).toContain("<code>code</code>");
    expect(html).toContain("<ul>");
    expect(html).toContain("<ol>");
    expect(html).toContain("<blockquote>");
    expect(html).toContain("<h1>Heading</h1>");
    expect(html).toContain('<pre><code class="language-go">func x() {}');
  });

  it("keeps raw HTML as text", () => {
    const html = renderMarkdown('<img src=x onerror="alert(1)"> <script>alert(2)</script>');
    expect(html).not.toContain("<img");
    expect(html).not.toContain("<script");
    expect(html).toContain("&lt;img");
  });

  it("renders tables inside a scroll box, with cell text escaped", () => {
    const html = renderMarkdown("| a | b |\n|---|---|\n| 1 | <script>x</script> |");
    expect(html).toContain('<div class="table-scroll" tabindex="0" role="region" aria-label="Table"><table>');
    expect(html).toContain("<th>a</th>");
    expect(html).toContain("<td>1</td>");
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
