import {defineConfig, devices} from "@playwright/test";
const port=Number(process.env.TEAMUP_MOCK_PORT??4179),host=process.env.TEAMUP_MOCK_HOST??"127.0.0.1",origin=`http://${host}:${port}`;
const resolverHosts = [...new Set([host, "insecure-http.test", "phone-layout.test"])].filter(value => value !== "127.0.0.1");

export default defineConfig({
  testDir: "./browser-tests",
  outputDir: process.env.TEAMUP_BROWSER_OUTPUT_DIR ? `${process.env.TEAMUP_BROWSER_OUTPUT_DIR}/artifacts` : undefined,
  testIgnore: ["pluginpage.real.spec.ts", "pluginsource.real.spec.ts", "real-room.spec.ts", "qa-real.spec.ts", "catalog.spec.ts", "readme-capture.spec.ts", "composer-chip-timing.real.spec.ts", "worker-lifecycle.real.spec.ts", "pagescale-soak.spec.ts", "pagepaths.spec.ts", "scaledisk-notice.real.spec.ts", "viewer-touch.spec.ts"],
  grepInvert: /@idle-timing\b/,
  timeout: 30_000,
  expect: {timeout: 5_000},
  fullyParallel: false,
  // Both viewport projects share one mutable mock server; serialize them.
  workers: 1,
  use: {
    baseURL: `${origin}/test-launch/`,
    browserName: "chromium",
    launchOptions: {args: [`--host-resolver-rules=${resolverHosts.map(value => `MAP ${value} 127.0.0.1`).join(", ")}`]},
    trace: "retain-on-failure"
  },
  projects: [
    {name: "desktop", use: {viewport: {width: 1280, height: 900}}},
    {name: "phone", use: {...devices["Desktop Chrome"], viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true}}
  ],
  webServer: {
    command: `TEAMUP_MOCK_PORT=${port} TEAMUP_MOCK_HOST=${host} node browser-tests/mock-server.mjs`,
    url: `http://127.0.0.1:${port}/health`,
    reuseExistingServer: false,
    timeout: 10_000
  }
});
