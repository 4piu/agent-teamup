// Deterministic browser-fixture matching: Latin accent folding, whole words,
// phrases and prefixes. Real-core tests, not this fixture, prove FTS5 itself.
const fold = text => text.normalize("NFD").replace(/\p{M}/gu, "").toLowerCase();
function tokens(text) {
  return [...text.matchAll(/[\p{L}\p{N}\p{M}\p{Co}]+/gu)].map(match => ({
    word: fold(match[0]), start: Array.from(text.slice(0, match.index)).length,
    end: Array.from(text.slice(0, match.index + match[0].length)).length,
  }));
}
function parseTerms(query) {
  if (Buffer.byteLength(query) > 8192) throw new Error("q is longer than 8192 bytes");
  const terms = [...query.matchAll(/"([^"]*)(?:"|$)|(\S+)/gu)].flatMap(match => {
    const prefix = match[2]?.endsWith("*") ?? false;
    const words = tokens((match[1] ?? match[2]).replace(/\*+$/, "")).map(token => token.word);
    return words.length ? [{words, prefix}] : [];
  });
  if (!terms.length) throw new Error("q has no searchable words");
  return terms;
}
function spans(body, term) {
  const hits = [];
  for (let index = 0; index + term.words.length <= body.length; index++) {
    if (term.words.every((word, offset) => term.prefix && offset === term.words.length - 1
      ? body[index + offset].word.startsWith(word) : body[index + offset].word === word)) {
      hits.push([body[index].start, body[index + term.words.length - 1].end]);
    }
  }
  return hits;
}
function merge(ranges) {
  ranges.sort((a, b) => a[0] - b[0] || a[1] - b[1]);
  const merged = [];
  for (const span of ranges) {
    const prior = merged.at(-1);
    if (prior && span[0] <= prior[1]) prior[1] = Math.max(prior[1], span[1]);
    else merged.push([...span]);
  }
  return merged;
}
function excerptOf(text, merged) {
  const points = Array.from(text), budget = 512;
  let begin = merged[0]?.[0] ?? 0, lead = 0;
  while (begin > 0 && lead + Buffer.byteLength(points[begin - 1]) <= budget / 4) lead += Buffer.byteLength(points[--begin]);
  let end = begin, bytes = 0;
  while (end < points.length && bytes + Buffer.byteLength(points[end]) <= budget) bytes += Buffer.byteLength(points[end++]);
  return {text: points.slice(begin, end).join(""), text_start: begin, ranges: merged.filter(([a, b]) => b > begin && a < end).map(([a, b]) => [Math.max(a, begin) - begin, Math.min(b, end) - begin]), cut_before: begin > 0, cut_after: end < points.length};
}
// ATTACHSEARCH AS-1..AS-3: a message is its text plus its file names (one
// field, send order, line-feed separated); every term must be found in either.
// Returns null, or {search_excerpt, search_files}. `files` = [{id, file_name}].
export function searchMessage(text, files, query) {
  const terms = parseTerms(query);
  const body = tokens(text), field = files.map(file => file.file_name).join("\n"), names = tokens(field);
  const textRanges = [], nameRanges = [];
  for (const term of terms) {
    const inText = spans(body, term), inNames = spans(names, term);
    if (!inText.length && !inNames.length) return null;
    textRanges.push(...inText); nameRanges.push(...inNames);
  }
  const lines = [];
  let offset = 0;
  for (const file of files) { const length = Array.from(file.file_name).length; lines.push({id: file.id, start: offset, end: offset + length}); offset += length + 1; }
  const search_files = [];
  for (const line of lines) {
    const own = [];
    for (const [a, b] of merge(nameRanges)) {
      const from = Math.max(a, line.start), to = Math.min(b, line.end);
      if (to > from) own.push([from - line.start, to - line.start]);
    }
    if (own.length) search_files.push({attachment_id: line.id, ranges: own});
  }
  return {search_excerpt: excerptOf(text, merge(textRanges)), search_files};
}
export function searchExcerpt(text, query) {
  const terms = parseTerms(query), body = tokens(text), ranges = [];
  for (const term of terms) {
    const hits = spans(body, term);
    if (!hits.length) return null;
    ranges.push(...hits);
  }
  return excerptOf(text, merge(ranges));
}
