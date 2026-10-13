import MarkdownIt from "markdown-it";

/**
 * Message formatting (plan D5). The supported syntax is an allowlist:
 * paragraphs and line breaks, emphasis and strong, inline and fenced code,
 * ordered and unordered lists, block quotes, headings, links and tables
 * (owner, 2026-10-13: agents send tables). Raw HTML, images, horizontal
 * rules, strikethrough and automatic linking are off. A link is kept only for http, https and mailto URLs; any other target
 * renders as text. Links open in a new tab and say so.
 */
const allowedLink = /^(https?:|mailto:)/i;

const renderer = new MarkdownIt("commonmark", {html: false, linkify: false, typographer: false, breaks: true})
  .disable(["image", "html_block", "html_inline", "hr"])
  .enable(["table"]);

renderer.validateLink = (url) => allowedLink.test(url.trim());

const defaultLinkOpen = renderer.renderer.rules.link_open ?? ((tokens, index, options, _env, self) => self.renderToken(tokens, index, options));
renderer.renderer.rules.link_open = (tokens, index, options, env, self) => {
  tokens[index].attrSet("target", "_blank");
  tokens[index].attrSet("rel", "noopener noreferrer");
  return defaultLinkOpen(tokens, index, options, env, self);
};
renderer.renderer.rules.link_close = () => '<span class="visually-hidden"> (opens in a new tab)</span></a>';

// A wide table scrolls inside the message instead of widening the page. The
// scroll box takes keyboard focus so it can be scrolled without a pointer.
renderer.renderer.rules.table_open = () => '<div class="table-scroll" tabindex="0" role="region" aria-label="Table"><table>\n';
renderer.renderer.rules.table_close = () => '</table></div>\n';

/** Renders markdown message text to safe HTML. Throws only on renderer failure. */
export function renderMarkdown(text: string): string {
  return renderer.render(text);
}

/** Whether a message's content is rendered as markdown or kept as plain text. */
export function isMarkdown(format: string): boolean {
  return format === "text/markdown";
}
