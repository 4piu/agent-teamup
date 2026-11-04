import {defineConfig} from '@playwright/test';
const port=Number(process.env.TEAMUP_MOCK_PORT??4342),origin=`http://127.0.0.1:${port}`;
export default defineConfig({testDir:'./browser-tests',testMatch:['pagepaths.spec.ts','jumpto.spec.ts'],timeout:60000,expect:{timeout:10000},fullyParallel:false,workers:1,retries:0,
 use:{baseURL:`${origin}/test-launch/`,browserName:'chromium',launchOptions:{args:['--enable-precise-memory-info','--js-flags=--expose-gc']},trace:'retain-on-failure'},
 projects:[{name:'desktop',use:{viewport:{width:1280,height:900}}},{name:'phone',testMatch:['jumpto.spec.ts'],use:{viewport:{width:390,height:844},isMobile:true,hasTouch:true}}],
 webServer:{command:`TEAMUP_MOCK_PORT=${port} node browser-tests/mock-server.mjs`,url:`${origin}/health`,env:{...process.env as Record<string,string>,PAGESCALE_READS_FILE:process.env.PAGEPATHS_OUT?`${process.env.PAGEPATHS_OUT}.requests.jsonl`:''},reuseExistingServer:false,timeout:10000}});
