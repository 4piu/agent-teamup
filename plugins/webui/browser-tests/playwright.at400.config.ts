import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: ".", testMatch: "at400-error-reports.case.ts", workers: 1, retries: 0,
  timeout: 60_000, expect: {timeout: 6_000}, outputDir: process.env.AT400_OUTPUT,
  reporter: [["line"], ["json", {outputFile: process.env.AT400_REPORT}]],
  use: {browserName: "chromium", viewport: {width: 1440, height: 900}, trace: "retain-on-failure"},
});
