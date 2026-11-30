import {setChoiceByHit} from "./choice-hit";
import {openSettings as openRoomSettings} from "./phone-controls";
import {test,expect,openRoom} from './s1s2-fixture';
import type {Page,TestInfo} from '@playwright/test';

// Probe markup is copied from the committed, real gallery. Theme changes use
// the real Settings controls; the probes add no styles or product behavior.
async function setup(page:Page,room:any){
 await openRoom(page,room);const gallery=await page.context().newPage();
 try{const url=new URL(page.url());await gallery.addInitScript(()=>history.replaceState(null,'',location.pathname+'?ui-primitives=1'));await gallery.goto(url.toString());await expect(gallery.getByRole('heading',{name:'Web UI primitives',exact:true})).toBeVisible();const markup=await gallery.locator('.ui-button[data-variant]').evaluateAll(nodes=>{const seen=new Set<string>();return nodes.filter(node=>{const key=node.getAttribute('data-variant')!;if(seen.has(key))return false;seen.add(key);return true;}).map(node=>node.outerHTML);});expect(markup).toHaveLength(6);
 await openRoomSettings(page);await page.getByRole('dialog',{name:'Settings',exact:true}).evaluate((dialog,values)=>{const region=document.createElement('section');region.id='themesnap-probes';region.setAttribute('aria-label','Theme test probes');region.innerHTML=values.join('');for(const node of region.children){node.removeAttribute('id');node.setAttribute('data-themesnap-probe','');}dialog.append(region);},markup);
 }finally{await gallery.close();}
 await page.mouse.move(0,0);await page.waitForTimeout(200);
}
async function arm(page:Page,kind:'attribute'|'scheme'){
 await page.evaluate(kind=>{const state=window as any;state.__themesnap=null;
  const sample=()=>{state.__themesnap={time:performance.now(),values:[...document.querySelectorAll<HTMLElement>('[data-themesnap-probe]')].map(node=>{const css=getComputedStyle(node);return {variant:node.dataset.variant,color:css.color,background:css.backgroundColor};})};};
  if(kind==='attribute'){const observer=new MutationObserver(records=>{if(records.some(record=>['data-theme','data-accent'].includes(record.attributeName!))){observer.disconnect();requestAnimationFrame(sample);}});observer.observe(document.documentElement,{attributes:true});}
  else matchMedia('(prefers-color-scheme: dark)').addEventListener('change',()=>requestAnimationFrame(sample),{once:true});
 },kind);
}
async function read(page:Page,info:TestInfo,label:string){
 await expect.poll(()=>page.evaluate(()=>(window as any).__themesnap!==null)).toBe(true);
 const first=await page.evaluate(()=>(window as any).__themesnap);await page.waitForTimeout(200);
 const settled=await page.locator('[data-themesnap-probe]').evaluateAll(nodes=>nodes.map(node=>{const css=getComputedStyle(node);return {variant:(node as HTMLElement).dataset.variant,color:css.color,background:css.backgroundColor};}));
 await info.attach(label+'.json',{body:Buffer.from(JSON.stringify({first,settled},null,2)),contentType:'application/json'});
 expect.soft(first.values,label+': first frame equals settled new-theme colors').toEqual(settled);
}

test('THEMESNAP A-1 real Theme and System scheme changes paint all button variants at once',async({page,room},info)=>{
 await setup(page,room);const dialog=page.getByRole('dialog',{name:'Settings',exact:true});await setChoiceByHit(dialog.getByRole('radio',{name:'Light',exact:true}));await page.waitForTimeout(200);
 for(const theme of ['Dark','Light']){await arm(page,'attribute');await setChoiceByHit(dialog.getByRole('radio',{name:theme,exact:true}));await read(page,info,'theme-'+theme);}
 await page.emulateMedia({colorScheme:'light'});await setChoiceByHit(dialog.getByRole('radiogroup',{name:'Theme',exact:true}).getByRole('radio',{name:'System',exact:true}));await page.waitForTimeout(200);
 for(const colorScheme of ['dark','light'] as const){await arm(page,'scheme');await page.emulateMedia({colorScheme});await read(page,info,'system-'+colorScheme);}
});

test('THEMESNAP A-2 real Accent changes paint all button variants at once',async({page,room},info)=>{
 await setup(page,room);const dialog=page.getByRole('dialog',{name:'Settings',exact:true});
 for(const theme of ['Light','Dark']){await setChoiceByHit(dialog.getByRole('radio',{name:theme,exact:true}));await setChoiceByHit(dialog.getByRole('radio',{name:'Teal',exact:true}));await page.waitForTimeout(200);for(const accent of ['Rose','Blue','Teal']){await arm(page,'attribute');await setChoiceByHit(dialog.getByRole('radio',{name:accent,exact:true}));await read(page,info,theme+'-'+accent);}}
});

test('THEMESNAP A-3 hover and press keep the 120 ms color transitions in both themes',async({page,room},info)=>{
 await setup(page,room);const dialog=page.getByRole('dialog',{name:'Settings',exact:true});const button=page.locator('[data-themesnap-probe][data-variant="outline"]');
 for(const theme of ['Light','Dark']){await setChoiceByHit(dialog.getByRole('radio',{name:theme,exact:true}));await page.waitForTimeout(200);await button.hover();const box=(await button.boundingBox())!;await page.mouse.move(box.x+box.width/2,box.y+box.height/2);
  for(const state of ['hover','press']){if(state==='press')await page.mouse.down();try{const transition=await button.evaluate(node=>{const style=getComputedStyle(node);const properties=style.transitionProperty.split(',').map(v=>v.trim());const durations=style.transitionDuration.split(',').map(v=>parseFloat(v)*1000);const duration=(property:string)=>{const index=properties.findIndex(v=>v===property||v==='all'||property==='background-color'&&v==='background');return index<0?0:durations[index%durations.length];};return {background:duration('background-color'),color:duration('color'),token:getComputedStyle(node).getPropertyValue('--duration-fast').trim()};});await info.attach(theme+'-'+state+'.json',{body:Buffer.from(JSON.stringify(transition)),contentType:'application/json'});expect(transition.background).toBe(120);expect(transition.color).toBe(120);}finally{if(state==='press')await page.mouse.up();}}
 }
});
