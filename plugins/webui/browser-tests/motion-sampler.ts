import {expect, type Page, type TestInfo} from "@playwright/test";

// Observe before the action. The initial ResizeObserver sample runs after
// layout/placement; rAF then samples each animation frame. Keep disappearing
// nodes in the record; closing must retain the original live element.
export async function armMotion(page:Page, selector:string) {
  await page.evaluate(selector => {
    const w=window as any;
    const frames:any[]=[], motions:any[]=[], seen=new WeakSet<Animation>();
    const originals=new Set(document.querySelectorAll(selector));
    let stopped=false, frame=0;
    const snapshot=(phase:string)=>{
      const parts=[...document.querySelectorAll<HTMLElement>(selector)].filter(el=>{
        const s=getComputedStyle(el);return s.display!=="none"&&s.visibility!=="hidden"&&el.getBoundingClientRect().width>0;
      });
      const now=performance.now();
      frames.push({at:now,phase,parts:parts.map(el=>{
        const css=getComputedStyle(el),r=el.getBoundingClientRect(),m=new DOMMatrixReadOnly(css.transform),o=css.transformOrigin.split(" ").map(parseFloat);
        for(const a of el.getAnimations().filter(a=>(a.effect as KeyframeEffect)?.target===el)) {
          if(!seen.has(a)){seen.add(a);const effect=a.effect as KeyframeEffect;
            if(Number(effect.getComputedTiming().duration)===0)continue;
            motions.push({at:now,duration:effect.getComputedTiming().duration,keys:effect.getKeyframes()});}
        }
        return {original:originals.has(el),copy:!!el.closest("[data-ui-exit],[data-ui-exit-copy]"),opacity:Number(css.opacity),pointer:css.pointerEvents,inert:!!el.closest("[inert]"),
          x:r.x-m.e-(o[0]||0)*(1-m.a),y:r.y-m.f-(o[1]||0)*(1-m.d),width:el.offsetWidth,height:el.offsetHeight,
          rows:el.querySelectorAll('[role="option"]').length,
          side:el.getAttribute("data-side")??el.parentElement?.getAttribute("data-side"),
          align:el.getAttribute("data-align")??el.parentElement?.getAttribute("data-align"),transform:css.transform,
          scrolls:[...el.querySelectorAll<HTMLElement>(".worker-conversation-scroller")].map(e=>e.scrollTop),
          active:el.getAnimations().some(a=>a.playState==="running"||a.pending)};
      }),neighbours:[".messages-region",".composer"].map(s=>{
        const r=document.querySelector(s)?.getBoundingClientRect();return r?{x:r.x,y:r.y,width:r.width,height:r.height}:null;
      })});
    };
    const ro=new ResizeObserver(()=>snapshot("layout"));
    const add=()=>document.querySelectorAll(selector).forEach(el=>ro.observe(el));
    const mo=new MutationObserver(add);mo.observe(document.body,{childList:true,subtree:true});add();
    const tick=()=>{if(stopped)return;snapshot("frame");frame=requestAnimationFrame(tick);};frame=requestAnimationFrame(tick);
    w.__popoverMotion={stop:()=>{stopped=true;cancelAnimationFrame(frame);mo.disconnect();ro.disconnect();return {frames,motions};}};
  },selector);
}
export async function takeMotion(page:Page, info:TestInfo, label:string) {
  // Wait for actual animation completion, bounded independently of the oracle.
  await page.waitForTimeout(420);
  const result=await page.evaluate(()=>(window as any).__popoverMotion.stop());
  await info.attach(label,{body:Buffer.from(JSON.stringify(result,null,2)),contentType:"application/json"});
  return result as {frames:any[];motions:{duration:number;keys:Record<string,unknown>[]}[]};
}
export function checkMotion(record:Awaited<ReturnType<typeof takeMotion>>, ms:number, closing:boolean, geometry:"fixed"|"bottom-anchored"="fixed") {
  const times=record.frames.filter(f=>f.phase==="frame").map(f=>f.at as number);
  const intervals=times.slice(1).map((t,i)=>t-times[i]).filter(x=>x>0).sort((a,b)=>a-b);
  const frame=intervals[Math.floor(intervals.length/2)]??16.7;
  expect(record.motions.length,"surface has a real open/close animation").toBeGreaterThan(0);
  for(const motion of record.motions) {
    expect(Math.abs(motion.duration-ms),"duration within one measured frame").toBeLessThanOrEqual(frame);
    for(const key of motion.keys) expect(Object.keys(key).filter(p=>!["offset","computedOffset","easing","composite","opacity","transform"].includes(p)),"only opacity/transform animate").toEqual([]);
  }
  const painted=record.frames.filter(f=>f.parts.length);
  expect(painted.filter(f=>f.parts.some((p:any)=>p.active)).length,"motion survives more than one frame").toBeGreaterThan(1);
  const parts=painted.map(f=>f.parts[0]);
  const placed=parts.filter(p=>p.opacity>0);
  if(geometry==="bottom-anchored") {
    for(const [edge,value] of [["left",(p:any)=>p.x],["right",(p:any)=>p.x+p.width],["bottom",(p:any)=>p.y+p.height]] as const) {
      const values=placed.map(value);
      expect(Math.max(...values)-Math.min(...values),`stable ${edge} edge nearest/parallel to the message box`).toBeLessThanOrEqual(1);
    }
    for(const rows of new Set(placed.map(p=>p.rows))) {
      const tops=placed.filter(p=>p.rows===rows).map(p=>p.y);
      expect(Math.max(...tops)-Math.min(...tops),`top changes only when the ${rows}-row list changes height`).toBeLessThanOrEqual(1);
    }
  } else {
    for(const key of ["x","y","width","height"] as const) {
      const values=placed.map(p=>p[key]);
      expect(Math.max(...values)-Math.min(...values),`stable untransformed ${key}`).toBeLessThanOrEqual(.5);
    }
  }
  for(const key of ["side","align"]) expect(new Set(placed.map(p=>p[key]).filter(Boolean)).size,`placement ${key} never flips`).toBeLessThanOrEqual(1);
  for(let i=0;i<2;i++)for(const key of ["x","y","width","height"]) {
    const values=record.frames.map(f=>f.neighbours[i]?.[key]).filter(v=>typeof v==="number");
    if(values.length)expect(Math.max(...values)-Math.min(...values),`neighbour ${i} ${key}`).toBeLessThanOrEqual(.5);
  }
  if(closing){
    expect(painted.every(f=>f.parts.every((p:any)=>p.original&&!p.copy)),"close paints the original live element, never a copy").toBe(true);
    expect(record.frames.at(-1).parts,"surface leaves after closing").toHaveLength(0);
  }
}

export function checkMirrored(opened:Awaited<ReturnType<typeof takeMotion>>, closed:Awaited<ReturnType<typeof takeMotion>>) {
  const endpoints=(record:typeof opened)=>{
    const values:Record<string,[unknown,unknown]>={};
    for(const motion of record.motions)for(const property of ["opacity","transform"]) {
      const keys=motion.keys.filter(k=>k[property]!==undefined);
      if(keys.length)values[property]=[keys[0][property],keys.at(-1)![property]];
    }
    return values;
  };
  const start=endpoints(opened),end=endpoints(closed);
  expect(Object.keys(end).sort(),"close reverses the same animated properties").toEqual(Object.keys(start).sort());
  for(const property of Object.keys(start))expect(end[property],`reverse ${property} endpoints`).toEqual([...start[property]].reverse());
}
