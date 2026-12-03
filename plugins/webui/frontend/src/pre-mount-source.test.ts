import {readFileSync} from "node:fs";
import {describe, expect, it} from "vitest";

// AT-460 L-3: the pairing form is a pre-mount screen, so it is drawn inside the frame that carries the catalog-failure notice.
describe("the pre-mount screens in main.tsx", () => {
  it("draws every pairing form inside PreMountFrame", () => {
    const source = readFileSync(new URL("./main.tsx", import.meta.url), "utf8");
    const uses = [...source.matchAll(/<PairingView\b/g)].map(match => source.slice(Math.max(0, match.index - 15), match.index));
    expect(uses.length).toBeGreaterThan(0);
    for (const before of uses) expect(before, "a PairingView outside PreMountFrame").toMatch(/<PreMountFrame>$/);
  });
});
