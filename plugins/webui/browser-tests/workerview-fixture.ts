import {expect, type Page, type Locator} from "@playwright/test";
import {copyFileSync, cpSync, mkdirSync, readFileSync, readdirSync, writeFileSync, appendFileSync} from "node:fs";
import {join, resolve} from "node:path";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {personRow} from "./member-card-helpers";

export type WVWorker = {member: string; name: string; conversation: string; history: string};
export const prompt = (n: number, extra="") => ({type:"user",uuid:`wv-p-${n}`,timestamp:"2026-11-18T00:00:00Z",message:{role:"user",content:`WORKERVIEW item ${String(n).padStart(5,"0")} ${extra}`}});
export const panel = (page: Page,name: string) => page.getByRole("dialog",{name,exact:true});
export async function scroller(view: Locator) {
  const all=view.locator("*");
  for(let i=0;i<await all.count();i++) {
    const e=all.nth(i);
    if(await e.evaluate(el=>/auto|scroll/.test(getComputedStyle(el).overflowY)&&el.clientHeight>0)) return e;
  }
  throw new Error("no item scroller inside the conversation panel");
}
export async function edge(view: Locator,where:"top"|"bottom") {
  const list=await scroller(view);
  await list.evaluate((el,where)=>{el.scrollTop=where==="top"?0:el.scrollHeight;el.dispatchEvent(new Event("scroll",{bubbles:true}));},where);
}

// The real session manager and its real Claude adapter run the shared fake app.
// Other apps are /bin/false so no native app or model account can be invoked.
export class WorkerviewRoom extends RealBrowserRoom {
  operator="";hostID="";serial=0;records="";
  async setup(plugin:string) {
    await this.start(plugin);
    const op=await this.coreCall<any>("POST","/v1/sessions/operator",{connector_protocol:1,attach_human:true});
    expect(op.status).toBe(201);this.operator=op.body.session_handle;
    const repo=resolve(plugin,"../.."),bundle=join(this.root,"manager-bundle"),fake=join(this.root,"bin","claude");
    mkdirSync(bundle);cpSync(join(repo,"plugins/session-manager/schemas"),join(bundle,"schemas"),{recursive:true});
    for(const file of ["manifest.json","THIRD_PARTY_NOTICES.txt"])copyFileSync(join(repo,"plugins/session-manager",file),join(bundle,file));
    cpSync(join(repo,"plugins/session-manager/config-defaults"),join(bundle,"config-defaults"),{recursive:true});
    copyFileSync(process.env.WORKERVIEW_HOST_BIN!,join(bundle,"teamup-session-manager"));
    copyFileSync(process.env.WORKERVIEW_FAKE_CLAUDE!,fake);this.records=join(this.root,"bin","records");
    mkdirSync(join(this.project,".teamup/config"),{recursive:true,mode:0o700});
    writeFileSync(join(this.project,".teamup/config/plugin.session-manager.json"),JSON.stringify({claude_binary:fake,codex_binary:"/bin/false",copilot_binary:"/bin/false",opencode_binary:"/bin/false",teamup_binary:this.manager}),{mode:0o600});
    writeFileSync(join(this.project,".teamup/config/templates.json"),JSON.stringify({wv:{adapter:"claude-stream-json",model:"sonnet",reasoning_effort:"medium"}}),{mode:0o600});
    this.teamup("install",bundle);this.teamup("config","reload");this.teamup("plugin","enable","teamup.session-manager","--json");
    await expect.poll(async()=>{
      const r=await this.coreCall<any>("GET","/v1/hosts",undefined,this.operator);
      this.hostID=r.body.hosts?.find((h:any)=>h.report?.adapters?.some((a:any)=>a.adapter==="claude-stream-json"&&a.available))?.host_id??"";
      return this.hostID;
    },{timeout:60000}).not.toBe("");
    const config=await this.coreCall<any>("GET","/v1/config",undefined,this.operator);
    expect((await this.coreCall("PUT","/v1/config/settings",{expected_revision:config.body.revision,values:{normal_delay_ms:0}},this.operator)).status).toBe(200);
  }
  async member(id:string) {const r=await this.coreCall<any>("GET",`/v1/members/${id}`,undefined,this.operator);expect(r.status).toBe(200);return r.body;}
  async waitState(id:string,state:string,sub?:string) {
    await expect.poll(async()=>{const w=(await this.member(id)).worker;return {state:w?.state,...(sub?{sub:w?.sub_state}:{})};},{timeout:60000}).toEqual({state,...(sub?{sub}:{})});
  }
  async command(id:string,kind:string,expectedState="done") {
    const r=await this.coreCall<any>("POST",`/v1/workers/${id}/commands`,{kind,args:{},idempotency_key:`wv-${++this.serial}`},this.operator);expect(r.status,JSON.stringify(r.body)).toBe(201);
    let result:any;
    await expect.poll(async()=>{const h=await this.coreCall<any>("GET",`/v1/workers/${id}/commands?limit=20`,undefined,this.operator);const values=h.body.commands??h.body.items??[];result=values.find((c:any)=>c.command_id===r.body.command_id);return result?.state;},{timeout:60000}).toBe(expectedState);
    return result;
  }
  async create(name:string):Promise<WVWorker> {
    const r=await this.coreCall<any>("POST","/v1/workers",{kind:"create",args:{host:this.hostID,template:"wv",folder:this.project,model:"sonnet",effort:"medium",autocompact:"auto",display_name:name,description:"WORKERVIEW tester-owned fixture"},idempotency_key:`wv-create-${++this.serial}`},this.operator);
    expect(r.status,JSON.stringify(r.body)).toBe(201);const member=r.body.member_id;
    await this.waitState(member,"running","idle");
    const launch=await this.until(()=>{
      for(const f of readdirSync(this.records).filter(n=>n.startsWith("launch-"))) {
        const data=JSON.parse(readFileSync(join(this.records,f),"utf8"));
        if(data.env.TEAMUP_MANAGED_MEMBER===member)return data;
      }
      return undefined;
    });
    const subject=launch.env.TEAMUP_MANAGED_SUBJECT as string,conversation=subject.slice(subject.indexOf(":")+1);
    const slug=this.project.replace(/[^A-Za-z0-9]/g,"-");
    return {member,name,conversation,history:join(this.profile,"home/.claude/projects",slug,conversation+".jsonl")};
  }
  seed(w:WVWorker,start:number,count:number,extra="",append=false) {
    const raw=Array.from({length:count},(_,i)=>JSON.stringify(prompt(start+i,extra))).join("\n")+"\n";
    if(append)appendFileSync(w.history,raw);else writeFileSync(w.history,raw,{mode:0o600});
  }
  release(w:WVWorker,stage:"edit"|"finish") {writeFileSync(join(this.records,`workerview-${w.member}-${stage}`),"");}
  async say(w:WVWorker) {
    const snapshot=await this.coreCall<any>("GET","/v1/snapshot",undefined,this.operator);
    const channel=snapshot.body.channels.find((c:any)=>c.name==="global")?.id??snapshot.body.channels.find((c:any)=>c.kind==="global")?.id;
    expect(channel).toBeTruthy();
    const r=await this.coreCall<any>("POST","/v1/messages",{channel_id:channel,recipient_member_ids:[w.member],priority:"normal",content:{format:"text/plain",text:"(WORKERVIEW) scripted shell and edit"}},this.operator,{"Idempotency-Key":`wv-say-${++this.serial}`});
    expect(r.status,JSON.stringify(r.body)).toBe(201);
  }
  async load(page:Page) {
    await page.goto(this.launchURL);
    const code=page.getByRole("textbox",{name:"Enter code",exact:true});
    await expect(code.or(page.locator(".connection"))).toBeVisible();
    if(await code.isVisible()) {
      const codes=[...this.browserOutput.matchAll(/\b([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4})\b/g)];
      expect(codes.length).toBeGreaterThan(0);await code.fill(codes.at(-1)![1]);
      await page.getByRole("button",{name:"Pair browser",exact:true}).click();
      await page.getByRole("textbox",{name:"Browser name",exact:true}).fill("WORKERVIEW disposable browser");
      await page.getByRole("button",{name:"Save and continue",exact:true}).click();
    }
    await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");await this.showMembers(page);
  }
  async showMembers(page:Page) {if(!await page.locator("#roster-panel").isVisible())await page.getByRole("button",{name:"Members",exact:true}).click();}
  async open(page:Page,w:WVWorker) {
    await this.showMembers(page);await personRow(page,w.name).hover();await personRow(page,w.name).getByRole("button",{name:`Actions for ${w.name}`,exact:true}).click();
    await page.getByRole("menuitem",{name:"Open conversation",exact:true}).click();await expect(panel(page,w.name)).toBeVisible();return panel(page,w.name);
  }
}
