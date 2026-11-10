import {test} from "node:test";
import assert from "node:assert/strict";
import {searchExcerpt, searchMessage} from "./mock-search.mjs";

test("search fixtures use words, accent folding, phrases and prefixes, not substrings", () => {
  assert.equal(searchExcerpt("cafeteria redeployment", "cafe deploy*"), null);
  assert.equal(searchExcerpt("Café deployment was confirmed", 'cafe "deployment confirmed"'), null);
  const found = searchExcerpt("🙂 Cafe\u0301 deployment confirmed <&>", 'cafe "deployment confirmed"');
  const points = Array.from(found.text);
  assert.deepEqual(found.ranges.map(([a, b]) => points.slice(a, b).join("")), ["Cafe\u0301", "deployment confirmed"]);
  assert.ok(searchExcerpt("Café deployment confirmed", "cafe deploy*"));
  assert.equal(searchExcerpt("Café deployment confirmed", "cafe OR missing"), null);
  assert.throws(() => searchExcerpt("x", "!!!"), /searchable words/);
});

test("search fixtures match file names as one field and report search_files", () => {
  const files = [{id: "att_a", file_name: "Q3 report.pdf"}, {id: "att_b", file_name: "notes.v2.tar.gz"}, {id: "att_c", file_name: "Résumé final.docx"}];
  const find = (text, query) => searchMessage(text, files, query);
  assert.deepEqual(find("budget", "budget pdf").search_files, [{attachment_id: "att_a", ranges: [[10, 13]]}]);
  assert.deepEqual(find("", "report.pdf").search_files, [{attachment_id: "att_a", ranges: [[3, 13]]}]);
  assert.deepEqual(find("", "resume").search_files, [{attachment_id: "att_c", ranges: [[0, 6]]}]);
  assert.deepEqual(find("", '"pdf notes"').search_files, [{attachment_id: "att_a", ranges: [[10, 13]]}, {attachment_id: "att_b", ranges: [[0, 5]]}]);
  assert.deepEqual(find("budget", "budget").search_files, []);
  assert.deepEqual(find("hello", "gz").search_excerpt, {text: "hello", text_start: 0, ranges: [], cut_before: false, cut_after: false});
  assert.equal(find("budget", "budget zip"), null);
  assert.equal(searchMessage("budget", [], "pdf"), null);
});
