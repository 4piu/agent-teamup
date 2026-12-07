import {expect, test} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {personRow} from "./member-card-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
type Frame = {time:number; phase:"mount"|"frame"; visible:boolean; align:string|null; side:string|null; x:number; width:number; transform:string; opacity:string};
declare global {
  interface Window {memberCardPosition: {samples:Frame[]; done:Promise<void>}}
}

test.use({reducedMotion:"no-preference"});
test("managed roster card keeps start alignment from its first frame without a horizontal jump", async ({page,request}, info) => {
  test.skip(info.project.name !== "desktop", "Pointer popover at the assigned 1440x900 viewport");
  expect((await request.post(`${mock}/test/reset`)).ok()).toBe(true);
  expect((await request.post(`${mock}/test/seed-demo`)).ok()).toBe(true);
  await page.setViewportSize({width:1440,height:900});
  await openPaired(page); await expectPageConnected(page);
  const trigger=personRow(page,"Claude 98d7fe32").locator(".member-avatar-button");
  await expect(trigger).toBeVisible();
  await page.mouse.move(0,0);
  // Arm before pointer entry: waiting for a visible card would lose the first frames.
  await page.evaluate(() => {
    const samples:Frame[]=[];
    let firstMount=0, mounted:Element|null=null, raf=0, resolve!:()=>void;
    const done=new Promise<void>(r=>{resolve=r;});
    const sample=(phase:"mount"|"frame") => {
      const card=document.querySelector(".member-card");
      if(!card)return;
      if(!firstMount)firstMount=performance.now();
      const positioner=card.closest(".ui-positioner");
      const b=card.getBoundingClientRect(),s=getComputedStyle(card);
      const p=positioner ? getComputedStyle(positioner) : null;
      samples.push({time:performance.now(),phase,
        visible:b.width>0 && b.height>0 && s.visibility!=="hidden" && s.display!=="none" && Number(s.opacity)>0 && p?.visibility!=="hidden",
        align:positioner?.getAttribute("data-align")??card.getAttribute("data-align"),
        side:positioner?.getAttribute("data-side")??card.getAttribute("data-side"),
        x:b.x,width:b.width,transform:s.transform,opacity:s.opacity});
    };
    const observer=new MutationObserver(()=>{
      const card=document.querySelector(".member-card");
      if(card && card!==mounted){mounted=card;sample("mount");}
    });
    observer.observe(document.body,{subtree:true,childList:true});
    let stopped=false;
    const stop=()=>{if(stopped)return;stopped=true;cancelAnimationFrame(raf);observer.disconnect();clearTimeout(deadline);resolve();};
    const tick=()=>{sample("frame");if(firstMount && performance.now()-firstMount>=1000)stop();else raf=requestAnimationFrame(tick);};
    const deadline=setTimeout(stop,5000);
    window.memberCardPosition={samples,done};raf=requestAnimationFrame(tick);
  });
  await trigger.hover();
  const samples=await page.evaluate(async()=>{await window.memberCardPosition.done;return window.memberCardPosition.samples;});
  await info.attach("mount-and-frame-positions",{body:JSON.stringify({viewport:{width:1440,height:900},samples},null,2),contentType:"application/json"});
  const frames=samples.filter(s=>s.phase==="frame" && s.visible);
  expect(samples.some(s=>s.phase==="mount"),"observer saw the initial card mount").toBe(true);
  expect(frames.length,"captured multiple visible frames, including the opening animation").toBeGreaterThanOrEqual(3);
  expect(frames.at(-1)!.time-frames[0].time,"observation spans opening and settled frames").toBeGreaterThanOrEqual(500);
  expect.soft(frames.map(s=>s.align),"every visible frame keeps data-align=start").toEqual(frames.map(()=>"start"));
  const first=frames[0].x,last=frames.at(-1)!.x;
  expect.soft(Math.abs(last-first),"first-to-last movement is at most the 10px scale-in drift").toBeLessThanOrEqual(10);
  expect.soft(Math.max(...frames.map(s=>Math.abs(s.x-first))),"no intermediate frame jumps horizontally").toBeLessThanOrEqual(10);
  await page.keyboard.press("Escape");
});
