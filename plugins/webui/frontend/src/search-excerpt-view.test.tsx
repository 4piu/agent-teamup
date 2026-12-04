import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {Excerpt, SearchResultBody} from "./search";
import type {Message} from "./types";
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

describe("SearchResultBody: the files line (MB-5b)", () => {
  const late = "quarterly-planning-notes-for-the-whole-team-2026-final.pdf";
  const message = {
    content: {format: "text/plain", text: ""},
    attachments: [{id: "a1", file_name: late}, {id: "a2", file_name: late.replace("quarterly", "annual")}],
    search_files: [{attachment_id: "a1", ranges: [range]}, {attachment_id: "a2", ranges: [[range[0] - 3, range[1] - 3]]}],
  } as unknown as Message;
  it("trims only the first matched name; the second is shown whole from its start with its match marked", () => {
    const html = renderToStaticMarkup(<SearchResultBody message={message} />);
    const names = [...html.matchAll(/<span class="search-file-name" dir="auto">(.*?)<\/span>/g)].map((match) => match[1]);
    expect(names).toHaveLength(2);
    expect(names[0]).toContain("…");
    expect(names[0]).not.toContain("quarterly");
    expect(names[1]).not.toContain("…");
    expect(names[1]).toContain("annual-planning-notes");
    expect(names[1]).toContain("<mark>final</mark>");
  });
});
