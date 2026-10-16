import {defineConfig} from "@playwright/test";
import base from "./playwright.config";

// Isolated deterministic fixture; never bind the team's shared 4179 port.
const origin = "http://127.0.0.1:4187";
export default defineConfig({...base, testMatch: "room-instructions.spec.ts", retries: 0, maxFailures: 1,
  use: {...base.use, baseURL: origin + "/test-launch/", trace: "on"},
  webServer: {command: "TEAMUP_MOCK_PORT=4187 node browser-tests/mock-server.mjs", url: origin + "/health", reuseExistingServer: false, timeout: 10_000}
});
