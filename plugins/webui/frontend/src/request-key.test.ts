import {readdirSync, readFileSync, statSync} from "node:fs";
import {afterEach, expect, it, vi} from "vitest";
import {newRequestKey} from "./request-key";

afterEach(() => vi.unstubAllGlobals());

it("U-1 generates distinct UUID v4 request keys without randomUUID", () => {
  vi.stubGlobal("crypto", {getRandomValues: crypto.getRandomValues.bind(crypto)});
  const keys = Array.from({length: 32}, () => newRequestKey());
  for (const key of keys) {
    expect(key).toMatch(/^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/);
  }
  expect(new Set(keys).size).toBe(keys.length);
});

it("U-1 finds no direct calls to randomUUID in page source", () => {
  const dir = new URL("./", import.meta.url);
  const walk = (folder: string): string[] => readdirSync(new URL(folder, dir)).flatMap(name => {
    const path = folder + name;
    return statSync(new URL(path, dir)).isDirectory() ? walk(path + "/") : [path];
  });
  const sources = walk("").filter(file => /\.tsx?$/.test(file) && !/\.test\.tsx?$/.test(file));
  const callers = sources.filter(file => /\bcrypto\s*\.\s*randomUUID\b/.test(readFileSync(new URL(file, dir), "utf8")));
  expect(callers).toEqual([]);
});
