import {defineConfig} from '@playwright/test';
export default defineConfig({testDir:'.',testMatch:'onestream.real.spec.ts',workers:1,retries:0,timeout:60000,expect:{timeout:5000},outputDir:process.env.ONESTREAM_OUTPUT,
 reporter:[['line'],['json',{outputFile:process.env.ONESTREAM_REPORT}]],use:{browserName:'chromium',trace:'retain-on-failure',screenshot:'only-on-failure'},
 projects:[{name:'desktop',use:{viewport:{width:1280,height:900}}},{name:'phone',use:{viewport:{width:390,height:844},isMobile:true,hasTouch:true}}]});
