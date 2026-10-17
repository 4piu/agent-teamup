// The plugin has no @types/node; the tests that read stylesheets from disk need only these two functions.
declare module "node:fs" {
  export function readFileSync(path: URL | string, encoding: "utf8"): string;
  export function readdirSync(path: URL | string): string[];
}
