import {defineConfig} from '@playwright/test';
export default defineConfig({testDir:'.',testMatch:'keepplace.real.spec.ts',workers:1,retries:0,timeout:60000,expect:{timeout:5000},outputDir:process.env.KEEPPLACE_OUTPUT,
 reporter:[['line'],['json',{outputFile:process.env.KEEPPLACE_REPORT}]],use:{browserName:'chromium',trace:'retain-on-failure',screenshot:'only-on-failure'},
 projects:[{name:'desktop',use:{viewport:{width:1280,height:900}}},{name:'phone',use:{viewport:{width:320,height:568},isMobile:true,hasTouch:true}}]});
