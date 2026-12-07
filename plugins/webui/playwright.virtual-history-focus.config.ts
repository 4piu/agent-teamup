import {defineConfig} from "@playwright/test";
import browser from "./playwright.config";

// WebKit exercises the following-reader Tab journey without an unread bar.
export default defineConfig({
  ...browser,
  testMatch: "virtual-history-focus.webkit.ts",
  use: {...browser.use, browserName: "webkit", launchOptions: {}},
  // A hardware keyboard and wheel input on both responsive layouts.
  projects: [
    {name: "webkit-desktop", use: {viewport: {width: 1440, height: 900}}},
    {name: "webkit-phone", use: {viewport: {width: 390, height: 844}}}
  ]
});
