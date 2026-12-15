import {defineConfig, devices} from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: ["file-preview.real.spec.ts", "attachment-list.real.spec.ts"],
  timeout: 90_000,
  expect: {timeout: 10_000},
  workers: 1,
  use: {
    // The full Chromium executable includes its PDF viewer.
    browserName: "chromium",
    channel: "chromium",
    trace: "retain-on-failure",
  },
  projects: [
    {name: "desktop", use: {viewport: {width: 1440, height: 900}}},
    {name: "phone", use: {viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true,
      deviceScaleFactor: devices["Pixel 7"].deviceScaleFactor}},
  ],
});
