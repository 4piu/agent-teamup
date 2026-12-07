import {defineConfig, devices} from "@playwright/test";

// Real core/browser set only. Caller suites which require /test fixture controls
// are collected separately and never relabelled as real-server acceptance.
export default defineConfig({
  testDir: ".",
  testMatch: ["real-room.spec.ts", "managed-live.spec.ts"],
  timeout: 60_000,
  expect: {timeout: 10_000},
  fullyParallel: false,
  workers: 1,
  use: {browserName: "chromium", trace: "retain-on-failure"},
  projects: [
    {name: "desktop", use: {viewport: {width: 1280, height: 800}}},
    {name: "phone", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}
  ]
});
