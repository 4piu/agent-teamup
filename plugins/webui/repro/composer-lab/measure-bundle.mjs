// Prints the production bundle sizes of two asset directories (the base and the lab build) and their difference:
// minified bytes and gzip (level 9), the method of the design-system spike's production-bundle check.
//   node measure-bundle.mjs <base assets dir> <lab assets dir>
import {readFileSync} from "node:fs";
import {gzipSync} from "node:zlib";

const [base, lab] = process.argv.slice(2);
if (!base || !lab) throw new Error("usage: node measure-bundle.mjs <base assets dir> <lab assets dir>");
const size = (dir, name) => { const bytes = readFileSync(`${dir}/${name}`); return {min: bytes.length, gzip: gzipSync(bytes, {level: 9}).length}; };
const result = {};
for (const name of ["app.js", "app.css"]) {
  const before = size(base, name), after = size(lab, name);
  result[name] = {base: before, lab: after, delta: {min: after.min - before.min, gzip: after.gzip - before.gzip}, gzipPercent: Number(((after.gzip - before.gzip) / before.gzip * 100).toFixed(2))};
}
console.log(JSON.stringify(result, null, 2));
