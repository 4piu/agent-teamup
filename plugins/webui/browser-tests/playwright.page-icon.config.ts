import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: ["page-icon.real.spec.ts", "unread-tab-title.real.spec.ts"],
  outputDir: process.env.TEAMUP_REAL_BROWSER_OUTPUT_DIR,
  timeout: 90_000,
  expect: {timeout: 8_000},
  workers: 1,
  retries: 0,
  projects: [
    {name: "chromium", use: {browserName: "chromium"}},
    {name: "webkit", use: {browserName: "webkit"}},
  ],
  use: {viewport: {width: 1280, height: 900}, trace: "retain-on-failure"},
});
