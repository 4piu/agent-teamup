import assert from "node:assert/strict";
import {execFileSync} from "node:child_process";
import {createHash} from "node:crypto";
import {readFile, readdir} from "node:fs/promises";
import {join} from "node:path";
import {fileURLToPath} from "node:url";

const root = fileURLToPath(new URL("../../", import.meta.url));
async function snapshot(dir) {
  const directory = join(root, dir);
  const entries = await readdir(directory, {recursive: true, withFileTypes: true});
  const result = {};
  for (const entry of entries.filter(entry => entry.isFile())) {
    const path = join(entry.parentPath, entry.name);
    result[path.slice(directory.length + 1)] = createHash("sha256").update(await readFile(path)).digest("hex");
  }
  return result;
}

async function checkBuild() {
  execFileSync(join(root, "../../scripts/build-webui-assets.sh"), {stdio: "inherit"});
  const assets = await snapshot("assets");
  const maps = await snapshot("sourcemaps");
  const scripts = Object.keys(assets).filter(file => file.endsWith(".js")).sort();
  assert(scripts.includes("app.js"), "app.js was not built");
  assert(!Object.keys(assets).some(file => file.endsWith(".map")), "source map in shipping assets");
  assert.deepEqual(Object.keys(maps).sort(), scripts.map(file => `${file}.map`), "map files do not match shipping JavaScript");
  for (const file of scripts) {
    const script = await readFile(join(root, "assets", file), "utf8");
    const map = JSON.parse(await readFile(join(root, "sourcemaps", `${file}.map`), "utf8"));
    const id = script.match(/^\/\/# debugId=([0-9a-f-]{36})$/m)?.[1];
    assert(id && map.debug_id === id, `debug ID mismatch for ${file}`);
    assert(!/\/\/[#@]\s*sourceMappingURL=|\/\*[#@]\s*sourceMappingURL=/.test(script), `source map URL in ${file}`);
  }
  return {assets, maps};
}

const first = await checkBuild();
assert.deepEqual(await checkBuild(), first, "clean builds produced different assets or maps");
console.log("Build checks passed: matching debug IDs, byte-identical outputs, and private maps");
