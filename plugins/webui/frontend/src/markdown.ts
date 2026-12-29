import MarkdownIt from "markdown-it";
import {t} from "./i18n";

/**
 * Message formatting. The supported syntax is an allowlist:
 * paragraphs and line breaks, emphasis and strong, inline and fenced code,
 * ordered and unordered lists, block quotes, headings, links and tables, including tables in agent messages. Raw HTML, images, horizontal
 * rules, strikethrough and automatic linking are off. A link is kept only for http, https and mailto URLs; any other target
 * renders as text. Links open in a new tab and say so.
 */
const allowedLink = /^(https?:|mailto:)/i;

/** A translated text goes into the serialized HTML as text or as an attribute value: its quotes, ampersands and angle brackets must not end either. */
const escapeHtml = (text: string): string => text.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
const renderer = new MarkdownIt("commonmark", {html: false, linkify: false, typographer: false, breaks: true})
  .disable(["image", "html_block", "html_inline", "hr"])
  .enable(["table"]);

// Previews produce React text only, never links or HTML. Preserve the source
// target instead of URL/punycode normalization, which would destroy match
// annotations inside a URL. This projection has no clickable targets.
const previewParser = new MarkdownIt("commonmark", {html: false, linkify: false, typographer: false, breaks: true})
  .disable(["image", "html_block", "html_inline", "hr"]).enable(["table"]);
previewParser.normalizeLink = (value) => value;
previewParser.normalizeLinkText = (value) => value;
previewParser.validateLink = () => true;

renderer.validateLink = (url) => allowedLink.test(url.trim());

for (const kind of ["paragraph_open", "heading_open", "list_item_open", "th_open", "td_open"] as const) {
  const render = renderer.renderer.rules[kind] ?? ((tokens, index, options, _env, self) => self.renderToken(tokens, index, options));
  renderer.renderer.rules[kind] = (tokens, index, options, env, self) => {
    tokens[index].attrSet("dir", "auto");
    return render(tokens, index, options, env, self);
  };
}

const renderInlineCode = renderer.renderer.rules.code_inline!;
renderer.renderer.rules.code_inline = (...args) => renderInlineCode(...args).replace("<code>", '<code dir="ltr">');

const defaultLinkOpen = renderer.renderer.rules.link_open ?? ((tokens, index, options, _env, self) => self.renderToken(tokens, index, options));
renderer.renderer.rules.link_open = (tokens, index, options, env, self) => {
  tokens[index].attrSet("target", "_blank");
  tokens[index].attrSet("rel", "noopener noreferrer");
  return defaultLinkOpen(tokens, index, options, env, self);
};
renderer.renderer.rules.link_close = () => `<span class="visually-hidden"> (${escapeHtml(t("markdown.newTab"))})</span></a>`;

// A wide table scrolls inside the message instead of widening the page. The
// scroll box takes keyboard focus so it can be scrolled without a pointer.
renderer.renderer.rules.table_open = () => '<div class="table-scroll" tabindex="0"><table>\n';
renderer.renderer.rules.table_close = () => '</table></div>\n';

// Decision: wrap the existing code renderer with a snippet Copy control.
// Serves: copying one snippet with a familiar chat and code-host control.
// Evidence: the renderer's escaped <code> text already isolates the payload.
// Alternatives: copy the message (includes prose), reparse on click (extra work).
// Cost: one wrapper/control/status per block; Markdown's allowlist stays unchanged.
// Decision: focusable named pre group (snippets are content, not landmarks). Serves:
// keyboard access to wide snippets; evidence: 320px axe failure on scrollable
// pre. Alternatives: region duplicates landmarks across snippets; wrapping code
// changes formatting. Cost: one Tab stop/block; no numbering/context machinery.
for (const kind of ["fence", "code_block"] as const) {
  const renderCode = renderer.renderer.rules[kind]!;
  renderer.renderer.rules[kind] = (...args) => '<div class="code-snippet"><button type="button" class="ui-button icon-button code-copy" data-variant="ghost" data-size="icon" aria-label="' + escapeHtml(t("markdown.copyCode")) + '" data-tooltip="' + escapeHtml(t("markdown.copyCode")) + '"><svg class="icon" data-icon="copy" viewBox="0 0 24 24" aria-hidden="true" focusable="false" fill="none" stroke="currentColor" stroke-width="2"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V6a2 2 0 012-2h8"/></svg><svg class="icon" data-icon="check" hidden viewBox="0 0 24 24" aria-hidden="true" focusable="false" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12l4 4L19 6"/></svg></button><span class="code-copy-status visually-hidden" role="status"></span>' + renderCode(...args).replace('<pre>', '<pre dir="ltr" tabindex="0" role="group" aria-label="' + escapeHtml(t("markdown.codeBlock")) + '">') + '</div>\n';
}

/** Renders markdown message text to safe HTML. Throws only on renderer failure. */
export function renderMarkdown(text: string): string {
  return renderer.render(text);
}

/** Whether a message's content is rendered as markdown or kept as plain text. */
export function isMarkdown(format: string): boolean {
  return format === "text/markdown";
}

/** Plain preview text with matches kept in code-point coordinates. */
export function plainMarkdownExcerpt(text: string, ranges: Array<[number, number]>): {text: string; ranges: Array<[number, number]>} {
  // Decision: annotate source matches, parse the bounded excerpt, then strip
  // token structure and recover coordinates. Serves: readable search without
  // displaced highlights. Evidence: stripping ** shifts the server offsets.
  // Alternative: render fragments independently breaks nested formatting.
  // Cost: one small parse; incomplete Markdown remains literal, as in a body.
  let serial = 0, open: string, close: string;
  do { open = `\uE000${serial}o\uE001`; close = `\uE000${serial++}c\uE001`; } while (text.includes(open) || text.includes(close));
  const points = Array.from(text); let at = 0, annotated = "";
  for (const [start, end] of ranges) {
    if (start < at || end <= start || end > points.length) break;
    annotated += points.slice(at, start).join("") + open + points.slice(start, end).join("") + close; at = end;
  }
  annotated += points.slice(at).join("");
  const flatten = (tokens: ReturnType<typeof renderer.parse>): string => {
    let result = ""; const links: Array<{href: string; automatic: boolean}> = [];
    for (const token of tokens) {
      if (token.type === "inline" && token.children) result += flatten(token.children);
      else if (token.type === "link_open") {
        const href = String(token.attrGet("href") ?? "");
        links.push({href, automatic: token.markup === "autolink"});
      } else if (token.type === "link_close") {
        const link = links.pop();
        // A match in a destination must remain visible; previews never link.
        if (link && !link.automatic && link.href.includes(open)) result += ` (${link.href})`;
      } else if (["text", "code_inline", "code_block", "fence"].includes(token.type)) result += token.content;
      else if (["softbreak", "hardbreak", "paragraph_close", "heading_close", "tr_close", "list_item_close"].includes(token.type)) result += "\n";
      else if (token.type === "th_close" || token.type === "td_close") result += " ";
    }
    return result;
  };
  const plain = flatten(previewParser.parse(annotated, {})).replace(/\n{2,}/g, "\n").trim();
  let output = "", index = 0, count = 0, start: number | undefined;
  const mapped: Array<[number, number]> = [];
  while (index < plain.length) {
    if (plain.startsWith(open, index)) { start = count; index += open.length; }
    else if (plain.startsWith(close, index)) { if (start !== undefined && count > start) mapped.push([start, count]); start = undefined; index += close.length; }
    else { const point = String.fromCodePoint(plain.codePointAt(index)!); output += point; index += point.length; count++; }
  }
  return {text: output, ranges: mapped};
}
