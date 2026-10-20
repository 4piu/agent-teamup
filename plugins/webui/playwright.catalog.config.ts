import {defineConfig, devices} from "@playwright/test";

// The catalog (UI-7): every surface x state on the `real` seed, at desktop 1440 and phone 390, dark and light. It has its own
// port and mock server, never the shared 4179; a reviewer may change the port only (TEAMUP_MOCK_PORT).
const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4188);
const origin = `http://127.0.0.1:${port}`;
export default defineConfig({
  testDir: "./browser-tests",
  testMatch: "catalog.spec.ts",
  timeout: 60_000,
  expect: {timeout: 5_000, toHaveScreenshot: {animations: "disabled", caret: "hide", maxDiffPixelRatio: 0.01}},
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [["list"]],
  snapshotPathTemplate: "{testDir}/catalog-baselines/{projectName}/{arg}{ext}",
  use: {baseURL: `${origin}/test-launch/`, browserName: "chromium", timezoneId: "UTC", locale: "en-GB", trace: "retain-on-failure"},
  projects: [
    {name: "desktop-1440", use: {viewport: {width: 1440, height: 900}}},
    {name: "phone-390", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true, timezoneId: "UTC", locale: "en-GB"}}
  ],
  webServer: {command: `TEAMUP_MOCK_PORT=${port} node browser-tests/mock-server.mjs`, url: `${origin}/health`, reuseExistingServer: false, timeout: 10_000}
});
