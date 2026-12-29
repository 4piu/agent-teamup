import {expect, type Page} from "@playwright/test";
import {copyFileSync, mkdirSync, readFileSync, renameSync, writeFileSync, existsSync} from "node:fs";
import {join, resolve} from "node:path";
import {RealBrowserRoom} from "./room-connection-real-fixture";
import {pairFromTerminalLaunch} from "./settings-and-pairing-helpers";
import {openMemberCard, personRow} from "./member-card-helpers";

// Shared real-core/launcher harness, with the existing model-free protocol host.
// Every success path below uses the real route and the core's own durable hint.
export class WorkerBrowserRoom extends RealBrowserRoom {
  operator = ""; hostID = ""; hostState = ""; serial = 0;
  readonly model = "claude-sonnet-5-5";
  offers: Array<Record<string, any>> = [];
  templates(codexOnly=false) {
    const entries = {w3codex:{adapter:"codex-app-server",model:"gpt-5.6",reasoning_effort:"medium"},
      ...(!codexOnly ? {w3:{adapter:"claude-stream-json",model:this.model,reasoning_effort:"medium"}} : {})};
    writeFileSync(join(this.project,".teamup/config/templates.json"),JSON.stringify(entries),{mode:0o600});
    this.teamup("config","reload");
  }
  async setOffers(offers=this.offers) {
    this.offers=offers;
    const response=await this.host("PUT","/v1/hosts/self",{default_folder:this.project,adapters:offers});
    expect(response.status,JSON.stringify(response.body)).toBe(204);
  }
  async resetOffers() {
    this.templates();
    await this.setOffers(["claude-stream-json","codex-app-server"].map(adapter=>({adapter,available:true,
      capabilities:{compact:adapter==="codex-app-server",stop_task:adapter==="codex-app-server",change_model:true},
      autocompact:{min:100000,max:1000000},default_model:adapter==="codex-app-server"?"gpt-5.6":this.model,default_effort:"medium",
      models:[{model:adapter==="codex-app-server"?"gpt-5.6":this.model,efforts:["medium","high"]},{model:"next-model",efforts:["low"]}],
      remove_options:["keep"],candidates:[{conversation:`existing-${adapter}`,title:`Previous ${adapter}`,folder:this.project}]})));
  }
  async setup(plugin: string) {
    await this.start(plugin);
    const op = await this.coreCall<any>("POST", "/v1/sessions/operator", {connector_protocol:1, attach_human:false});
    expect(op.status).toBe(201); this.operator = op.body.session_handle;
    const bundle = join(this.root,"host-bundle"); this.hostState = join(this.root,"host-state");
    for (const dir of [bundle,this.hostState,join(bundle,"schemas"),join(bundle,"config-defaults")]) mkdirSync(dir,{recursive:true,mode:0o700});
    copyFileSync(process.env.TEAMUP_BROWSER_HOST_BIN!,join(bundle,"teamup-fu-fixture-service"));
    const repo = resolve(plugin,"../..");
    const manifest = JSON.parse(readFileSync(join(repo,"acceptance/followup/fixture-service/manifest.json"),"utf8"));
    Object.assign(manifest,{plugin_id:"fu.host",display_name:"protocol host",managed_adapters:[{adapter_id:"claude-stream-json",adapter_version:"1",subject_namespace:"claude-code-session-v1"},{adapter_id:"codex-app-server",adapter_version:"1",subject_namespace:"codex-thread-v1"}],config_schemas:{"templates.json":"schemas/templates.schema.json"}});
    manifest.entrypoint.arguments=[this.hostState];
    writeFileSync(join(bundle,"manifest.json"),JSON.stringify(manifest));
    writeFileSync(join(bundle,"THIRD_PARTY_NOTICES.txt"),"Tester fixture; no third party dependencies.\n");
    writeFileSync(join(bundle,"config-defaults/settings.json"),JSON.stringify({state_dir:this.hostState}),{mode:0o600});
    copyFileSync(join(repo,"plugins/session-manager/schemas/templates.schema.json"),join(bundle,"schemas/templates.schema.json"));
    this.teamup("install",bundle); this.teamup("plugin","enable","fu.host","--json");
    await this.until(()=>existsSync(join(this.hostState,"ready"))?true:undefined);
    this.hostID=readFileSync(join(this.hostState,"service_id"),"utf8");
    await this.resetOffers();
  }
  async host(method: string,path: string,body?: unknown) {
    const name=`w3-${++this.serial}`, file=join(this.hostState,"cmd",name);
    writeFileSync(file+".tmp",JSON.stringify({name,kind:"http",method,path,...(body===undefined?{}:{body})}));
    renameSync(file+".tmp",file+".json");
    const reply=await this.until(()=>existsSync(join(this.hostState,"out",name+".json"))?JSON.parse(readFileSync(join(this.hostState,"out",name+".json"),"utf8")):undefined);
    if(reply.error) throw new Error(reply.error);
    return {status:reply.status as number,body:reply.body?JSON.parse(reply.body):null};
  }
  async create(name: string, pending=false, adapter="claude-stream-json") {
    const result=await this.coreCall<any>("POST","/v1/workers",{kind:"create",args:{host:this.hostID,template:adapter==="codex-app-server"?"w3codex":"w3",folder:this.project,model:adapter==="codex-app-server"?"gpt-5.6":this.model,effort:"medium",autocompact:"auto",display_name:name,description:"real core fixture"},idempotency_key:`create-${++this.serial}`},this.operator);
    expect(result.status,JSON.stringify(result.body)).toBe(201);
    if(!pending) await this.finish(result.body.command.command_id);
    return result.body as {member_id:string;command:any};
  }
  async report(member: string, patch: Record<string,unknown>={}) {
    expect((await this.host("PUT",`/v1/hosts/self/workers/${member}`,{adapter:"claude-stream-json",state:"running",sub_state:"idle",reason:null,model:this.model,effort:"medium",autocompact:"auto",context:null,resumes_at:null, limits:[],recovering_since:null,app_process:null,reason_detail:null,background_tasks:0,...patch})).status).toBe(204);
    return (await this.coreCall<any>("GET",`/v1/members/${member}`,undefined,this.operator)).body;
  }
  async command(member: string,kind="start",args: Record<string,unknown>={},handle=this.operator) {
    const response=await this.coreCall<any>("POST",`/v1/workers/${member}/commands`,{kind,args,idempotency_key:`command-${++this.serial}`},handle);
    expect(response.status,JSON.stringify(response.body)).toBe(201); return response.body;
  }
  async finish(id: string,outcome="done",text="",result?: unknown) {
    expect((await this.host("POST",`/v1/hosts/self/commands/${id}:result`,{outcome,text,...(result===undefined?{}:{result})})).status).toBe(204);
  }
  async history(member: string,limit=20,before?: string) {
    const response=await this.coreCall<any>("GET",`/v1/workers/${member}/commands?limit=${limit}${before?`&before=${before}`:""}`,undefined,this.operator);
    expect(response.status).toBe(200);return response.body;
  }
  async removedSender(member: string) {
    const identity={connector_protocol:1,adapter_id:"fixture.local",adapter_version:"1",subject_namespace:"fixture",subject_value:`sender-${++this.serial}`,display_name:"Former sender"};
    expect((await this.coreCall<any>("POST","/v1/sessions/agent:join",{...identity,idempotency_key:`join-${this.serial}`})).status).toBe(200);
    const attached=await this.coreCall<any>("POST","/v1/sessions/agent",identity);expect(attached.status).toBe(201);
    const sender=attached.body.member;
    expect((await this.coreCall("PUT",`/v1/members/${sender.id}/profile`,{expected_revision:sender.revision,profile:"coordinator"},this.operator)).status).toBe(200);
    const command=await this.command(member,"start",{},attached.body.session_handle); await this.finish(command.command_id);
    this.teamup("dismiss",sender.id,"--yes");
    expect(command.sender).toEqual({kind:"member",member_id:sender.id});return command;
  }
  async load(page: Page) {
    await pairFromTerminalLaunch(page,this.launchURL,()=>this.browserOutput);
    await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
    if(page.viewportSize()!.width<640)await page.getByRole("button",{name:"Members",exact:true}).click();
  }
  async card(page: Page,name: string) {return openMemberCard(page,personRow(page,name));}
}
