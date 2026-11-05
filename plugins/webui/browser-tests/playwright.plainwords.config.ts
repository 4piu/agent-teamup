import {defineConfig, devices} from "@playwright/test";
export default defineConfig({testDir:".",testMatch:"plainwords.real.spec.ts",workers:2,fullyParallel:false,retries:0,
  timeout:90_000,expect:{timeout:7000},outputDir:process.env.PLAINWORDS_OUTPUT,
  reporter:[["line"],["json",{outputFile:process.env.PLAINWORDS_REPORT}]],
  use:{browserName:"chromium",trace:"retain-on-failure",screenshot:"only-on-failure",actionTimeout:8000},
  projects:[{name:"desktop",use:{viewport:{width:1280,height:900}}},
    {name:"phone",use:{...devices["Desktop Chrome"],viewport:{width:390,height:844},isMobile:true,hasTouch:true}}]});
