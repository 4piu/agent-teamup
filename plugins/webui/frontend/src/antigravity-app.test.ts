import { expect, it } from "vitest";
import { adapterName } from "./worker-ui";

// AT-345: antigravity-acp is a known app, shown as Antigravity.
it("shows antigravity-acp as Antigravity and the other apps as before", () => {
  expect(adapterName("antigravity-acp")).toBe("Antigravity");
  expect(adapterName("copilot-acp")).toBe("Copilot");
  expect(adapterName("opencode-service")).toBe("OpenCode");
  expect(adapterName("claude-stream-json")).toBe("Claude Code");
  expect(adapterName("codex-app-server")).toBe("Codex");
  expect(adapterName("unknown-app")).toBe("unknown-app");
});
