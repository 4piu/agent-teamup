import {defineConfig,devices} from "@playwright/test";
const port=Number(process.env.TEAMUP_MOCK_PORT??4179);
export default defineConfig({testDir:".",testMatch:["workerview.real.spec.ts","workerview-conformance.spec.ts","workerview-access.spec.ts"],fullyParallel:true,workers:2,retries:0,
  timeout:120000,expect:{timeout:7000},outputDir:process.env.WORKERVIEW_OUTPUT,
  reporter:process.env.WORKERVIEW_REPORT?[["line"],["json",{outputFile:process.env.WORKERVIEW_REPORT}]]:[["line"]],
  webServer:{command:`node browser-tests/mock-server.mjs`,url:`http://127.0.0.1:${port}/health`,reuseExistingServer:false,timeout:10000},
  use:{browserName:"chromium",trace:"retain-on-failure",screenshot:"only-on-failure",actionTimeout:8000},
  projects:[{name:"desktop",use:{viewport:{width:1280,height:900}}},
    {name:"phone",testIgnore:"workerview-conformance.spec.ts",use:{...devices["Desktop Chrome"],viewport:{width:390,height:844},isMobile:true,hasTouch:true}}]});
