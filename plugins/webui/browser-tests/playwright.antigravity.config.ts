import {defineConfig} from "@playwright/test";
// Real core/host/connector cases; no mock HTTP server and no native/model calls.
export default defineConfig({testDir:".", testMatch:"antigravity.real.case.ts", fullyParallel:true, workers:2, retries:0,
  timeout:120000, expect:{timeout:7000}, outputDir:process.env.AT345_OUTPUT,
  reporter:process.env.AT345_REPORT ? [["line"], ["json", {outputFile:process.env.AT345_REPORT}]] : [["line"]],
  use:{browserName:"chromium", viewport:{width:1440, height:900}, trace:"retain-on-failure", screenshot:"only-on-failure", actionTimeout:8000}});
