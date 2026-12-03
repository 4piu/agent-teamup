import {defineConfig} from "@playwright/test";
import browser from "./playwright.config";

export default defineConfig({
  ...browser,
  testMatch: /at460-(languages|catalog)\.spec\.ts/,
  timeout: 90_000,
  use: {...browser.use, timezoneId: "UTC", locale: "en-GB"},
  projects: [{name: "at460", use: {viewport: {width: 1440, height: 900}}}],
});
