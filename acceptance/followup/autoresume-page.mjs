import fs from 'node:fs';
const {chromium,expect}=await import(process.env.USAGE_PAGE_PLAYWRIGHT);
const request=JSON.parse(fs.readFileSync(process.argv[2],'utf8'));
const browser=await chromium.launch({headless:true});const failures=[];let storage;
try{
 for(const [project,width,height] of [['desktop',1280,900],['phone',320,568]]){
  const context=await browser.newContext({viewport:{width,height},isMobile:project==='phone',hasTouch:project==='phone',storageState:storage});const page=await context.newPage();
  page.setDefaultTimeout(5000);console.log(JSON.stringify({phase:"page setup",project}));
  try{
   await page.goto(request.url);if(!storage){await page.getByRole('textbox',{name:'Enter code',exact:true}).fill(process.env.USAGE_PAGE_PAIRING_CODE);await page.getByRole('button',{name:'Pair browser',exact:true}).click();await page.getByRole('textbox',{name:'Browser name',exact:true}).fill('Usage-window '+project);await page.getByRole('button',{name:'Save and continue',exact:true}).click();}await page.locator('.connection[data-state="connected"]').waitFor();storage=await context.storageState();
   const channels=page.getByRole('button',{name:'Members',exact:true});if(await channels.isVisible()&&await channels.getAttribute('aria-expanded')!=='true')await channels.click();
   for(const name of ['A8Frames','A8Unreported']){
    try{
     const row=page.locator('#roster-panel .person').filter({has:page.locator('.person-name',{hasText:name})});const trigger=row.locator('.member-avatar-button');if(width<640)await trigger.click();else{await page.mouse.move(0,0);await trigger.hover();}
     const card=page.locator('.member-card,.member-sheet');await expect(card).toBeVisible();
     if(name==='A8Frames'){
      const five=card.getByRole('meter',{name:'5-hour limit',exact:true}),weekly=card.getByRole('meter',{name:'Weekly limit',exact:true});await expect(five).toHaveAttribute('aria-valuenow','6');await expect(weekly).toHaveAttribute('aria-valuenow','17');
      for(const [meter,percent,reset] of [[five,6,request.reset],[weekly,17,request.weeklyReset]]){const text=await meter.getAttribute('aria-valuetext');if(!new RegExp(`^${percent}% used, resets .+`).test(text??''))throw Error('missing reset text: '+text);const title=await meter.locator('..').locator('[title]').getAttribute('title');const expectedTitle=await page.evaluate(epoch=>new Intl.DateTimeFormat(undefined,{dateStyle:'full',timeStyle:'short'}).format(epoch*1000),reset);if(title!==expectedTitle)throw Error('reset title mismatch: '+JSON.stringify({title,expectedTitle}));console.log(JSON.stringify({project,name,percent,text,title,expectedReset:reset}));}
     }else{await expect(card).toContainText('Limits');await expect(card).toContainText('not reported by Claude Code');await expect(card.getByRole('meter',{name:/limit/i})).toHaveCount(0);}
    }catch(error){const failure={project,name,error:String(error)};failures.push(failure);console.log(JSON.stringify(failure));}finally{await page.keyboard.press('Escape');}
   }
  }finally{await context.close();}
 }
}finally{await browser.close();}
console.log(JSON.stringify({case:'Usage-window page',failures}));if(failures.length)process.exitCode=1;
