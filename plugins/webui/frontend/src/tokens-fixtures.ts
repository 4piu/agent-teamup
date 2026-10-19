import {readdirSync, readFileSync} from "node:fs";

// The stylesheets read from disk: vitest stubs a stylesheet import, even with ?raw, to an empty string.
const dir = new URL("./", import.meta.url);
const read = (folder: string) => readdirSync(new URL(folder, dir)).filter((name) => name.endsWith(".css")).map((name) => [folder === "./" ? name : `${folder.slice(2)}${name}`, readFileSync(new URL(`${folder}${name}`, dir), "utf8")] as const);
export const stylesheets: Record<string, string> = Object.fromEntries([...read("./"), ...read("./ui/")]);

/** The custom properties declared in the nth block of a stylesheet that starts with the selector text. */
export function tokenBlock(css: string, selectorStart: string, nth = 0): Record<string, string> {
  let from = -1;
  for (let found = 0; found <= nth; found++) from = css.indexOf(selectorStart, from + 1);
  if (from < 0) throw new Error(`No block "${selectorStart}" in the stylesheet.`);
  const open = css.indexOf("{", from), close = css.indexOf("}", open);
  return Object.fromEntries([...css.slice(open + 1, close).matchAll(/(--[a-z0-9-]+):\s*([^;]+);/g)].map((match) => [match[1], match[2].trim()]));
}
