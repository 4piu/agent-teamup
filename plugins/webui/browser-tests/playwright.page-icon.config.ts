import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "page-icon.real.spec.ts",
  outputDir: process.env.TEAMUP_REAL_BROWSER_OUTPUT_DIR,
  timeout: 90_000,
  expect: {timeout: 8_000},
  workers: 1,
  retries: 0,
  use: {browserName: "chromium", viewport: {width: 1280, height: 900}, trace: "retain-on-failure"},
});
