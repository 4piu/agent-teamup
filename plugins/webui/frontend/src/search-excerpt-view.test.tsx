import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {Excerpt} from "./search";
import {EXCERPT_LEAD, EXCERPT_LEAD_PHONE} from "./search-excerpt";

const name = "quarterly-planning-notes-for-the-whole-team-2026-final.pdf";
const range: [number, number] = [49, 54];
const excerpt = (text: string) => ({text, text_start: 0, ranges: [range], cut_before: false, cut_after: false});

describe("Excerpt: which text is windowed (MB-5a, MB-5b)", () => {
  it("windows a file name to 16 characters before its first match, with a leading ellipsis", () => {
    const html = renderToStaticMarkup(<Excerpt className="search-file-name" lead={EXCERPT_LEAD_PHONE} excerpt={excerpt(name)} />);
    expect(html).toContain("…");
    expect(html).not.toContain("quarterly-planning");
    expect(html).toContain("<mark>final</mark>");
    const shown = html.replace(/<[^>]+>/g, "");
    expect(shown.slice(1, 1 + EXCERPT_LEAD_PHONE + 5)).toBe(name.slice(range[0] - EXCERPT_LEAD_PHONE, range[1]));
  });
  it("shows a file name whole from its start when the match is within its first 16 characters", () => {
    const early = "final-review-of-the-annual-plan.pdf";
    const html = renderToStaticMarkup(<Excerpt className="search-file-name" lead={EXCERPT_LEAD_PHONE} excerpt={{text: early, text_start: 0, ranges: [[0, 5]], cut_before: false, cut_after: false}} />);
    expect(html).not.toContain("…");
    expect(html).toContain("<mark>final</mark>-review");
  });
  it("shows text whole when no lead is given", () => {
    const html = renderToStaticMarkup(<Excerpt excerpt={excerpt(name)} />);
    expect(html).toContain("quarterly-planning-notes");
    expect(html).not.toContain("…");
  });
  it("trims the row's excerpt to start near its first match", () => {
    const html = renderToStaticMarkup(<Excerpt lead={EXCERPT_LEAD} excerpt={excerpt(name.replaceAll("-", " "))} />);
    expect(html).toContain("…");
    expect(html).not.toContain("quarterly planning");
    expect(html).toContain("<mark>final</mark>");
  });
});
