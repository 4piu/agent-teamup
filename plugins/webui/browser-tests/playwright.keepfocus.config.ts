import {defineConfig, devices} from '@playwright/test';
export default defineConfig({testDir:'.', testMatch:'keepfocus.real.spec.ts', workers:1, retries:0,
  timeout:90_000, expect:{timeout:7000}, outputDir:process.env.KEEPFOCUS_OUTPUT,
  reporter:[['line'],['json',{outputFile:process.env.KEEPFOCUS_REPORT}]],
  use:{browserName:'chromium', trace:'retain-on-failure', screenshot:'only-on-failure'},
  projects:[{name:'desktop',use:{viewport:{width:1280,height:900}}},
    {name:'phone',use:{...devices['Desktop Chrome'],viewport:{width:320,height:568},isMobile:true,hasTouch:true}}]});
