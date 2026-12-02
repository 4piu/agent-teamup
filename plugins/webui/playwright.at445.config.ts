import {defineConfig} from "@playwright/test";
import browser from "./playwright.config";

// AT-445 uses WebKit because the regression is iPhone's focus zoom.
export default defineConfig({
  ...browser,
  testMatch: "at445-phone-zoom-density.spec.ts",
  use: {...browser.use, browserName: "webkit", launchOptions: {}},
  projects: [
    {name: "at445-desktop", use: {viewport: {width: 1440, height: 900}, hasTouch: false, isMobile: false}},
    {name: "at445-phone", use: {viewport: {width: 390, height: 844}, screen: {width: 390, height: 844}, hasTouch: true, isMobile: true}}
  ]
});
