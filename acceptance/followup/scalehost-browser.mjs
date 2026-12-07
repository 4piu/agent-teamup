import fs from 'node:fs';
import assert from 'node:assert/strict';
const {chromium}=await import(process.env.SCALE_PLAYWRIGHT);
const [requestPath]=process.argv.slice(2),r=JSON.parse(fs.readFileSync(requestPath,'utf8'));
const browser=await chromium.launch({headless:true});
try{
 const context=await browser.newContext({viewport:{width:1280,height:900}}),page=await context.newPage();
 await page.goto(r.url);
 const code=page.getByRole('textbox',{name:'Enter code',exact:true});
 if(await code.isVisible()){
  await code.fill(process.env.SCALE_CODE);
  await page.getByRole('button',{name:'Pair browser',exact:true}).click();
  await page.getByRole('textbox',{name:'Browser name',exact:true}).fill('SCALEHOST scratch browser');
  await page.getByRole('button',{name:'Save and continue',exact:true}).click();
 }
 await page.locator('.connection[data-state="connected"]').waitFor();
 fs.writeFileSync(r.ready,'ready',{mode:0o600});
 const until=Date.now()+60_000;while(!fs.existsSync(r.trigger)){if(Date.now()>until)throw new Error('fixture trigger absent');await new Promise(done=>setTimeout(done,10));}
 const {thread,created_at_ms}=JSON.parse(fs.readFileSync(r.trigger,'utf8'));
 await page.getByRole('button',{name:'Add agent',exact:true}).click();
 const response=page.waitForResponse(res=>res.request().method()==='POST'&&/\/hosts\/[^/]+\/candidates:refresh$/.test(new URL(res.url()).pathname),{timeout:20_000});
 const opened=Date.now();
 await page.getByRole('menuitem',{name:'Add existing conversation',exact:true}).click();
 assert.ok(opened-created_at_ms>=5000,'five-second creation/open separation');
 const dialog=page.getByRole('dialog');
 const template=dialog.getByRole('combobox',{name:'Template',exact:true});
 assert.equal(await template.count(),1,'fixture precondition: required Template selector');
 await template.selectOption('codex-worker');
 assert.equal(await template.inputValue(),'codex-worker','fixture precondition: Codex template selected');
 assert.equal(await dialog.locator('.agent-app').innerText(),'App: Codex','fixture precondition: dialog shows App: Codex');
 console.log(JSON.stringify({precondition:'Codex template and App: Codex established',at_ms:Date.now()}));
 const result=await response;assert.equal(result.status(),204,'refresh route status');
 const options=dialog.getByRole('combobox',{name:'Conversation',exact:true}).locator('option');
 while(Date.now()-opened<=20_000){if((await options.evaluateAll((els,id)=>els.some(e=>e.value===id),thread)))break;await new Promise(done=>setTimeout(done,25));}
 assert.ok(await options.evaluateAll((els,id)=>els.some(e=>e.value===id),thread),'new actual Codex conversation appears within 20s without dialog close');
 assert.ok(Date.now()-opened<=20_000,'20s deadline');
 console.log(JSON.stringify({case:'worker-card-availability',status:204,created_at_ms,opened_at_ms:opened,choice_at_ms:Date.now(),verdict:'PASS'}));
}finally{await browser.close()}
