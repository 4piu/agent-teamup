import {defineConfig, devices} from "@playwright/test";

export default defineConfig({
  testDir: ".", testMatch: "shell-and-storage.real.spec.ts", timeout: 60_000,
  expect: {timeout: 10_000}, fullyParallel: false, workers: 1,
  use: {browserName: "chromium", trace: "retain-on-failure"},
  projects: [
    {name: "desktop", use: {viewport: {width: 1280, height: 800}}},
    {name: "phone", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}
  ]
});
