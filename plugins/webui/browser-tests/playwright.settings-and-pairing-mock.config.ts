import {defineConfig, devices} from "@playwright/test";
const port = Number(process.env.TEAMUP_MOCK_PORT);
if (!port || port === 4179) throw new Error("Settings and pairing requires its own TEAMUP_MOCK_PORT");
const origin = `http://127.0.0.1:${port}`;
export default defineConfig({testDir: ".", testMatch: "settings-and-pairing.mock.spec.ts", workers: 1, fullyParallel: false, retries: 0,
  timeout: 30000, expect: {timeout: 3000}, outputDir: process.env.TEAMUP_SETTINGS_AND_PAIRING_OUTPUT_DIR,
  use: {baseURL: `${origin}/test-launch/`, browserName: "chromium", actionTimeout: 3000, trace: "retain-on-failure"},
  projects: [{name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone-390", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}],
  webServer: {command: `TEAMUP_MOCK_PORT=${port} node browser-tests/mock-server.mjs`, cwd: "..", url: `${origin}/health`, reuseExistingServer: false, timeout: 10000}});
