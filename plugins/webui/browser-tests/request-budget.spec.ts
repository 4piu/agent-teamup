import {expect,test,type Page} from "@playwright/test";
import {openPaired} from "./auth-helpers";

const port=process.env.TEAMUP_MOCK_PORT??"4179",mock=`http://127.0.0.1:${port}`;
test.setTimeout(90_000);
test.beforeEach(({},info)=>test.skip(info.project.name==="phone","the CDP heap budget is a desktop Chromium gate"));
async function run(page:Page,request:any){
 await request.post(`${mock}/test/seed-command-budget`);await openPaired(page);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
 const session=await page.context().newCDPSession(page);await session.send("HeapProfiler.collectGarbage");
 let heap10=0;for(let second=1;second<=60;second++){await request.post(`${mock}/test/budget-event`);await page.waitForTimeout(1000);await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");if(second===10){await session.send("HeapProfiler.collectGarbage");heap10=(await session.send("Runtime.getHeapUsage")).usedSize;}}
 await session.send("HeapProfiler.collectGarbage");const heap60=(await session.send("Runtime.getHeapUsage")).usedSize;const {count}=await (await request.get(`${mock}/test/command-request-count`)).json();
 expect(heap60-heap10).toBeLessThanOrEqual(5*1024*1024);await expect(page.getByText("Lost the live connection. Reconnecting…",{exact:true})).toHaveCount(0);
 console.log(JSON.stringify({requests:count,requests_per_minute:count,heap_delta_bytes:heap60-heap10}));
}
test("20,000 commands and six workers stay connected within the heap budget",async({page,request})=>run(page,request));
