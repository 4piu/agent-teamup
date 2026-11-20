import {readFileSync} from "node:fs";
import {expect, it} from "vitest";

it("main.tsx makes its root through createPageRoot, never a plain createRoot", () => {
  const main = readFileSync(new URL("./main.tsx", import.meta.url), "utf8");
  expect(main).toContain("createPageRoot(");
  expect(main).not.toMatch(/\bcreateRoot\(/);
});
