import {test} from "node:test";
import assert from "node:assert/strict";
import {searchExcerpt} from "./mock-search.mjs";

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
