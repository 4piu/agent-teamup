import {defineConfig} from "@playwright/test";

export default defineConfig({
  testDir: ".", testMatch: "error-reports.case.ts", workers: 1, retries: 0,
  timeout: 60_000, expect: {timeout: 6_000}, outputDir: process.env.PAGE_ERROR_REPORTS_OUTPUT,
  reporter: [["line"], ["json", {outputFile: process.env.PAGE_ERROR_REPORTS_REPORT}]],
  use: {browserName: "chromium", viewport: {width: 1440, height: 900}, trace: "retain-on-failure"},
});
