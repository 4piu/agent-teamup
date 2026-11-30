import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {Excerpt} from "./search";

const name = "quarterly-planning-notes-for-the-whole-team-2026-final.pdf";
const range: [number, number] = [49, 54];
const excerpt = (text: string) => ({text, text_start: 0, ranges: [range], cut_before: false, cut_after: false});

describe("Excerpt: which text is windowed (MB-5a, MB-5b)", () => {
  it("shows a file name whole from its start, marking the match", () => {
    const html = renderToStaticMarkup(<Excerpt className="search-file-name" excerpt={excerpt(name)} />);
    expect(html).toContain("quarterly-planning-notes");
    expect(html).not.toContain("…");
    expect(html).toContain("<mark>final</mark>");
  });
  it("trims the row's excerpt to start near its first match", () => {
    const html = renderToStaticMarkup(<Excerpt windowed excerpt={excerpt(name.replaceAll("-", " "))} />);
    expect(html).toContain("…");
    expect(html).not.toContain("quarterly planning");
    expect(html).toContain("<mark>final</mark>");
  });
});
