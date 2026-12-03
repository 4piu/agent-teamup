import {readFileSync} from "node:fs";
import {dirname, join} from "node:path";
import {fileURLToPath} from "node:url";

// The routes the real proxy lets the browser reach, read from the checked-in file that is the proxy's rule. A segment
// {} is one non-empty segment; {}:verb is a non-empty name, a colon and exactly that verb.
const file = JSON.parse(readFileSync(join(dirname(dirname(fileURLToPath(import.meta.url))), "browser-route-allowlist.json"), "utf8"));
const allowed = file.allowed.map(([method, pattern]) => ({method, segments: pattern.replace(/^\/v1\//, "").split("/")}));
// AT-481 stages the browser fixture before the product route lands, so the mock accepts Arabic alongside the
// catalogs already declared by the real proxy. The composed product head adds the same exact path to the interface file.
const catalogs = new Set([...file.catalogs, "/locales/ar.json"]);

const segmentMatches = (want, got) => {
  if (want === "{}") return got !== "";
  if (want.startsWith("{}:")) { const colon = got.indexOf(":"); return colon > 0 && got.slice(colon + 1) === want.slice(3); }
  return want === got;
};

/** True when the real proxy would forward this method and /v1 route (the path without the /api prefix). */
export function browserRouteAllowed(method, route) {
  if (!route.startsWith("/v1/") || route.includes("//") || route.endsWith("/")) return false;
  const segments = route.slice("/v1/".length).split("/");
  return allowed.some((entry) => entry.method === method && entry.segments.length === segments.length && entry.segments.every((want, index) => segmentMatches(want, segments[index])));
}

/** True when the mock may serve this exact launcher-local catalog path. */
export function browserCatalogAllowed(route) {
  return catalogs.has(route);
}
