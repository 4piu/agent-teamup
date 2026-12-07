import {defineConfig} from "@playwright/test";

// SCALEDISK page cases against a real room (RealBrowserRoom environment).
export default defineConfig({
  testDir: ".",
  outputDir: process.env.TEAMUP_BROWSER_OUTPUT_DIR ? `${process.env.TEAMUP_BROWSER_OUTPUT_DIR}/artifacts` : undefined,
  testMatch: ["scaledisk-notice.real.spec.ts"],
  timeout: 120_000,
  expect: {timeout: 10_000},
  fullyParallel: false,
  workers: 1,
  preserveOutput: "always",
  use: {browserName: "chromium", viewport: {width: 1280, height: 900}, trace: "retain-on-failure"},
  projects: [{name: "desktop"}]
});
