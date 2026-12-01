// The plugin has no @types/node; the tests that touch node builtins need only these.
declare module "node:fs" {
  export function copyFileSync(source: URL | string, destination: URL | string): void;
  export function existsSync(path: URL | string): boolean;
  export function readFileSync(path: URL | string, encoding: "utf8"): string;
  export function readdirSync(path: URL | string): string[];
  export function statSync(path: URL | string): {isDirectory(): boolean};
  export function mkdirSync(path: URL | string, options?: {recursive?: boolean}): void;
  export function mkdtempSync(prefix: string): string;
  export function rmSync(path: URL | string, options?: {recursive?: boolean, force?: boolean}): void;
  export function writeFileSync(path: URL | string, data: string, options?: {mode?: number}): void;
}
declare module "node:os" {
  export function tmpdir(): string;
}
declare module "node:path" {
  export function join(...parts: string[]): string;
  export function resolve(...parts: string[]): string;
}
declare module "node:url" {
  export function fileURLToPath(url: string | URL): string;
}
declare module "node:child_process" {
  export function execFileSync(command: string, args: string[], options?: {cwd?: string, stdio?: "ignore"}): unknown;
  export function spawnSync(command: string, args: string[], options?: {cwd?: string, encoding?: "utf8", timeout?: number, env?: Record<string, string | undefined>}): {status: number | null, stdout: string, stderr: string};
}
declare const process: {execPath: string, env: Record<string, string | undefined>};
