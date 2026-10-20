import {expect, test} from "@playwright/test";
import {axeFindings, pageFindings, type Finding} from "./detectors";

// Each detector has one passing and one failing fixture page (UI-7 §9). The pages are static HTML, so no room is needed.

const page = (body: string, css = "") => `<!doctype html><meta charset="utf-8"><style>body{margin:0;font:16px sans-serif}${css}</style><main id="root">${body}</main>`;
const only = (findings: Finding[], detector: string) => findings.filter((finding) => finding.detector === detector);

test.describe("overflow", () => {
  test("passes a box that fits and a clipped ellipsis", async ({page: p}) => {
    await p.setContent(page(`<div style="width:200px;overflow:hidden"><span style="display:block;width:150px">fits</span><span style="display:block;width:400px;text-overflow:ellipsis;overflow:hidden;white-space:nowrap">an intended ellipsis that is much longer than its box</span></div>`));
    expect(only(await pageFindings(p), "overflow")).toEqual([]);
  });
  test("fails a box cut off by a clipping ancestor and a page that scrolls sideways", async ({page: p}) => {
    await p.setContent(page(`<div style="width:200px;overflow:hidden"><span style="display:block;width:400px">cut off</span></div><div style="width:3000px">wide</div>`));
    const found = only(await pageFindings(p), "overflow");
    expect(found.some((finding) => /past/.test(finding.note))).toBe(true);
    expect(found.some((finding) => finding.selector === "html")).toBe(true);
  });
});

test.describe("unbroken text", () => {
  test("passes short words, a TruncatedText and code", async ({page: p}) => {
    await p.setContent(page(`<p>short words only</p><span class="ui-truncated">${"x".repeat(60)}</span><code>${"y".repeat(60)}</code>`));
    expect(only(await pageFindings(p), "unbroken-text")).toEqual([]);
  });
  test("fails a 41-character run in ordinary text", async ({page: p}) => {
    await p.setContent(page(`<p>${"z".repeat(41)}</p>`));
    expect(only(await pageFindings(p), "unbroken-text")).toHaveLength(1);
  });
});

test.describe("duplicate text", () => {
  test("passes a row whose texts differ, and the same text in two rows", async ({page: p}) => {
    await p.setContent(page(`<ul><li><b>Codex</b> <span>Idle</span> <span>Working on it</span></li><li><b>Claude</b> <span>Idle</span></li></ul>`));
    expect(only(await pageFindings(p), "duplicate-text")).toEqual([]);
  });
  test("fails the same visible text twice in one row", async ({page: p}) => {
    await p.setContent(page(`<ul><li><b>Codex</b> <span>Working</span> <span>Working</span></li></ul>`));
    const found = only(await pageFindings(p), "duplicate-text");
    expect(found).toHaveLength(1);
    expect(found[0].text).toBe("Working");
  });
});

test.describe("small targets", () => {
  test("passes 24 px controls and an inline link", async ({page: p}) => {
    await p.setContent(page(`<button style="width:24px;height:24px">a</button><p>Read <a href="#x">the guide</a> first, then continue with the rest of the sentence.</p>`));
    expect(only(await pageFindings(p), "small-target")).toEqual([]);
  });
  test("fails a 16 px button", async ({page: p}) => {
    await p.setContent(page(`<button aria-label="tiny" style="width:16px;height:16px;padding:0">x</button>`));
    const found = only(await pageFindings(p), "small-target");
    expect(found).toHaveLength(1);
    expect(found[0].note).toBe("16×16px");
  });
});

test.describe("raw controls", () => {
  test("passes a ui-button", async ({page: p}) => {
    await p.setContent(page(`<button class="ui-button" data-variant="outline">Save</button>`));
    expect(only(await pageFindings(p), "raw-control")).toEqual([]);
  });
  test("fails a button without the ui- class", async ({page: p}) => {
    await p.setContent(page(`<button class="legacy">Save</button><button>Cancel</button>`));
    expect(only(await pageFindings(p), "raw-control")).toHaveLength(2);
  });
});

test.describe("axe contrast and target size", () => {
  test("pass readable text on its background", async ({page: p}) => {
    await p.setContent(page(`<p style="color:#111;background:#fff">Readable text</p>`));
    expect(await axeFindings(p, "#root")).toEqual([]);
  });
  test("fail low-contrast text and two touching 12 px targets", async ({page: p}) => {
    await p.setContent(page(`<p style="color:#777;background:#808080">Hard to read</p><button aria-label="tiny one" style="width:12px;height:12px;padding:0;margin:0">x</button><button aria-label="tiny two" style="width:12px;height:12px;padding:0;margin:0">y</button>`));
    const found = await axeFindings(p, "#root");
    expect(found.some((finding) => finding.detector === "contrast")).toBe(true);
    expect(found.some((finding) => finding.detector === "small-target")).toBe(true);
  });
});
