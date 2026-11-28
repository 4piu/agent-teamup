// AT-334 A-1: real shipping page and room. No mocked response or model call.
import fs from 'node:fs';
import {chromium, expect} from '@playwright/test';
import {installFonts} from './container-fonts.mjs';
const input=JSON.parse(fs.readFileSync(process.argv[2],'utf8'));
process.env.XDG_DATA_HOME='/tmp/at334-browser-data';
installFonts(`${process.env.XDG_DATA_HOME}/fonts`);
const browser=await chromium.launch();
const context=await browser.newContext({viewport:{width:1440,height:900}});
await context.tracing.start({screenshots:true,snapshots:true});
const page=await context.newPage();
try {
 await page.goto(input.url);
 const code=page.getByRole('textbox',{name:'Enter code',exact:true});
 if(await code.isVisible()) {
  await code.fill(input.code);
  await page.getByRole('button',{name:'Pair browser',exact:true}).click();
  await page.getByRole('textbox',{name:'Browser name',exact:true}).fill('AT-334 scratch browser');
  await page.getByRole('button',{name:'Save and continue',exact:true}).click();
 }
 await expect(page.locator('.connection')).toHaveAttribute('data-state','connected');
 const row=page.locator('#roster-panel .person').filter({has:page.locator('.person-name',{hasText:input.name})});
 await page.mouse.move(0,0);await row.locator('.member-avatar-button').hover();
 const card=page.locator('.member-card, .member-sheet');
 await expect(card).toContainText('OpenCode no longer offers the model opencode-go/glm-5.3. Change the model, then press Start.');
 await card.getByRole('button',{name:/^Model: /}).click();
 const dialog=page.getByRole('dialog',{name:`Change ${input.name}'s model`,exact:true});
 await expect(dialog).toContainText('Applies when it next starts.');
 await dialog.getByRole('combobox',{name:'Model',exact:true}).selectOption(input.model);
 await dialog.getByRole('button',{name:'Change model',exact:true}).click();
 await expect(dialog).toHaveCount(0,{timeout:30000});
 await page.screenshot({path:`${input.output}/repaired-model-page.png`});
} finally {
 await context.tracing.stop({path:`${input.output}/page-trace.zip`});
 await browser.close();
}
