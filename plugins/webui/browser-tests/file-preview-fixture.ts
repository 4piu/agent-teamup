import {readFileSync} from "node:fs";
import {gunzipSync} from "node:zlib";
import AxeBuilder from "./axe";
import {boundsFindings} from "./bounds";
import {expect, type Page} from "./csp-test";

export function mediaFile(name: "pattern.mp4" | "tone.mp3") {
  const video = name === "pattern.mp4";
  const path = new URL(`./file-preview-fixtures/${video ? `${name}.gz` : name}`, import.meta.url);
  const bytes = readFileSync(path);
  return {name, mimeType: video ? "video/mp4" : "audio/mpeg", buffer: video ? gunzipSync(bytes) : bytes};
}

// Small, valid one-page PDF. Its byte offsets are calculated from the single-byte source.
export function pdfFile(name: string, mimeType = "application/pdf") {
  const objects = [
    "<< /Type /Catalog /Pages 2 0 R >>",
    "<< /Type /Pages /Children [3 0 R] /Count 1 >>",
    "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>",
  ];
  let source = "%PDF-1.4\n%\x80\x81\x82\x83\x00\n";
  const offsets = objects.map((object, index) => {
    const offset = source.length;
    source += `${index + 1} 0 obj\n${object}\nendobj\n`;
    return offset.toString().padStart(10, "0");
  });
  const xref = source.length;
  source += `xref\n0 4\n0000000000 65535 f \n${offsets.map(offset => `${offset} 00000 n \n`).join("")}`;
  source += `trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
  return {name, mimeType, buffer: Buffer.from(source, "latin1")};
}

export async function scanAttachmentLayout(page: Page, scope: string, state: string) {
  expect.soft(await boundsFindings(page, state, scope), `${state} bounds`).toEqual([]);
  const result = await new AxeBuilder({page}).include(scope).options({resultTypes: ["violations"]})
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  expect.soft(result.violations, `${state} accessibility`).toEqual([]);
}
