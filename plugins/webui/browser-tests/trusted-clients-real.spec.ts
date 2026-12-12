import {openSettings as openRoomSettings} from "./phone-controls";
import {beginBrowserRename} from "./trusted-browser-helpers";
import {expect,test,type Page,type BrowserContext}from './csp-test';
import {spawn,execFileSync,type ChildProcess}from "node:child_process";
import {createConnection}from "node:net";
import {cpSync, copyFileSync,existsSync,mkdirSync,mkdtempSync,readFileSync,writeFileSync,appendFileSync}from "node:fs";
import {join,resolve,relative,dirname,isAbsolute}from "node:path";
import {fileURLToPath}from "node:url";
const enabled=process.env.TEAMUP_RUN_TRUSTED_CLIENTS_REAL==="1";
test.skip(!enabled||process.platform!=="linux","opt in with TEAMUP_RUN_TRUSTED_CLIENTS_REAL=1 on Linux: disposable core/WebUI only, no providers/models");
const pluginRoot=resolve(dirname(fileURLToPath(import.meta.url)),".."),repoRoot=resolve(pluginRoot,"../..");
let evidence="",root="",project="",manager="",projectID="",port=0,entry="",output="",corePID=0,coreStart="";
let env:NodeJS.ProcessEnv;
let owned:{child:ChildProcess;pid:number;start:string;group:number;phase:string}|undefined;
let commandNumber=0;
const contexts:BrowserContext[]=[];
function inside(path:string){const local=relative(root,resolve(path));if(local.startsWith("..")||isAbsolute(local))throw new Error("Fixture path escaped its owned root.");}
function identity(pid:number):{start:string;state:string}|null{
 try{const raw=readFileSync(`/proc/${pid}/stat`,"utf8"),fields=raw.slice(raw.lastIndexOf(")")+2).split(" ");return{start:fields[19],state:fields[0]};}catch{return null;}
}
function event(value:unknown){appendFileSync(join(root,"lifecycle.jsonl"),JSON.stringify({utc:new Date().toISOString(),...value as object})+"\n");}
function binding(){inside(project);const current=JSON.parse(readFileSync(join(project,".teamup","project.json"),"utf8"));if(current.project_id!==projectID)throw new Error("Fixture project identity changed.");}
function command(binary:string,args:string[],cwd:string):string{
 if(binary==="go"){if(cwd!==repoRoot&&cwd!==pluginRoot)throw new Error("Unexpected build source.");inside(args[args.indexOf("-o")+1]);}
 else{inside(binary);inside(cwd);if(projectID)binding();}
 const number=++commandNumber;event({command:number,binary,args,cwd});
 try{const value=execFileSync(binary,args,{cwd,env,encoding:"utf8",timeout:90_000,stdio:["ignore","pipe","pipe"]});writeFileSync(join(root,`command-${number}.stdout.log`),value);event({command:number,exit:0});return value;}
 catch(error){const failed=error as {status?:number;stdout?:Buffer;stderr?:Buffer};writeFileSync(join(root,`command-${number}.stdout.log`),failed.stdout??"");writeFileSync(join(root,`command-${number}.stderr.log`),failed.stderr??"");event({command:number,exit:failed.status??null});throw error;}
}
async function until<T>(probe:()=>T|undefined):Promise<T>{const deadline=Date.now()+10_000;while(Date.now()<deadline){const value=probe();if(value!==undefined)return value;await new Promise(done=>setTimeout(done,50));}throw new Error("Owned fixture did not reach its expected state; retained lifecycle log identifies the phase.");}
async function occupied(value:number):Promise<boolean>{return new Promise(done=>{const socket=createConnection({host:"127.0.0.1",port:value});socket.once("connect",()=>{socket.destroy();done(true);});socket.once("error",()=>done(false));});}
function members(group:number){return execFileSync("ps",["-eo","pid=,pgid=,args="],{encoding:"utf8"}).split("\n").map(line=>/^\s*(\d+)\s+(\d+)\s+(.*)$/.exec(line)).filter(match=>match&&Number(match[2])===group).map(match=>({pid:Number(match![1]),group:Number(match![2]),command:match![3],identity:identity(Number(match![1]))}));}
async function start(phase:string,prefix="/"){
 binding();if(port&&await occupied(port))throw new Error("Chosen fixture port is occupied; no other holder will be stopped.");
 output="";const launchFile=join(root,"open-url");writeFileSync(launchFile,"");
 const args=["open","--listen",`127.0.0.1:${port}`];if(prefix!=="/")args.push("--public-url",`http://127.0.0.1:${port}${prefix}`);
 const child=spawn(manager,args,{cwd:project,env,stdio:["ignore","pipe","pipe"],detached:true});if(!child.pid)throw new Error("Fixture launcher did not start.");
 const stamp=await until(()=>identity(child.pid!)?.start);owned={child,pid:child.pid,start:stamp,group:child.pid,phase};event({phase,launcher:owned.pid,start:stamp,group:owned.group,binary:manager,args,cwd:project});
 const pending:Record<string,string>={stdout:"",stderr:""};
 const collect=(stream:string)=>(chunk:Buffer)=>{const text=chunk.toString("utf8");output+=text;pending[stream]+=text;const lines=pending[stream].split("\n");pending[stream]=lines.pop()!;for(const line of lines)appendFileSync(join(root,`${phase}.launcher-redacted.log`),line.replace(/\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b/g,"[pairing-code-redacted]")+"\n");};
 child.stdout?.on("data",collect("stdout"));child.stderr?.on("data",collect("stderr"));
 child.on("exit",(code,signal)=>event({phase,launcher_exit:code,signal}));
 entry=await until(()=>{const value=readFileSync(launchFile,"utf8").trim();return value||undefined;});port=Number(new URL(entry).port);event({phase,entry,port,processes:members(owned.group),diagnostic:"Launcher logs are redacted, not byte-exact stdout."});
}
async function stop(){
 if(!owned)return;binding();const target=owned;event({phase:target.phase,stop_identity:{pid:target.pid,start:target.start,group:target.group},processes:members(target.group)});
 const now=identity(target.pid);if(now&&now.start!==target.start)throw new Error("Owned launcher PID identity changed; refusing to signal.");
 if(now){process.kill(-target.group,"SIGTERM");await until(()=>{const active=members(target.group).filter(member=>member.identity?.state!=="Z");return active.length===0?true:undefined;});}
 const remaining=members(target.group);if(remaining.some(member=>member.identity?.state!=="Z"))throw new Error("Owned launcher group still has active processes.");
 if(await occupied(port))throw new Error("Fixture port still has a listener; no port-based kill is allowed.");event({phase:target.phase,stop_verified:true,remaining_process_records:remaining,listener_absent:true});owned=undefined;
}
async function pair(page:Page,name:string){
 await page.goto(entry);await expect(page.getByRole("textbox",{name:"Enter code",exact:true})).toBeVisible();
 const codes=[...output.matchAll(/\b([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4})\b/g)];if(!codes.length)throw new Error("Fixture launcher did not expose a current code in memory.");
 await page.getByRole("textbox",{name:"Enter code",exact:true}).fill(codes.at(-1)![1]);await page.getByRole("textbox",{name:"Browser name",exact:true}).fill(name);await page.getByRole("button",{name:"Pair",exact:true}).click();await expect(page.locator(".connection")).toHaveAttribute("data-state","connected");
}
async function settings(page:Page){await openRoomSettings(page);await page.getByRole("tab",{name:"Access",exact:true}).click();await expect(page.getByRole("region",{name:"Trusted browsers",exact:true})).toBeVisible();}
test.beforeAll(async()=>{
 test.setTimeout(300_000);
 evidence=process.env.TEAMUP_TRUSTED_EVIDENCE_ROOT??"";if(!isAbsolute(evidence)||!existsSync(evidence))throw new Error("Provide an existing absolute main-disk TEAMUP_TRUSTED_EVIDENCE_ROOT.");root=mkdtempSync(join(evidence,"fixture-"));project=join(root,"project");const bin=join(root,"bin"),bundle=join(root,"webui-bundle");for(const path of[project,bin,bundle,join(root,"config"),join(root,"data"),join(root,"runtime"),join(root,"cache")])mkdirSync(path,{mode:0o700});
 const caches=execFileSync("go",["env","GOMODCACHE","GOCACHE"],{cwd:repoRoot,encoding:"utf8"}).trim().split("\n");
 env=Object.fromEntries(Object.entries(process.env).filter(([key])=>!key.startsWith("TEAMUP_")));Object.assign(env,{GOWORK:"off",GOTOOLCHAIN:"local",GOPROXY:"off",GOSUMDB:"off",GOMODCACHE:caches[0],GOCACHE:caches[1],XDG_CONFIG_HOME:join(root,"config"),XDG_DATA_HOME:join(root,"data"),XDG_RUNTIME_DIR:join(root,"runtime"),XDG_CACHE_HOME:join(root,"cache"),PATH:`${bin}:${process.env.PATH??""}`});
 manager=join(bin,"teamup");const core=join(bin,"teamup-core"),webui=join(bundle,"teamup-webui");
 command("go",["build","-o",manager,"./cmd/teamup"],repoRoot);command("go",["build","-o",core,"./cmd/teamup-core"],repoRoot);command("go",["build","-o",webui,"./cmd/teamup-webui"],pluginRoot);
 copyFileSync(join(pluginRoot,"manifest.json"),join(bundle,"manifest.json"));copyFileSync(join(pluginRoot,"THIRD_PARTY_NOTICES.txt"),join(bundle,"THIRD_PARTY_NOTICES.txt"));
 for(const dir of ["schemas","config-defaults"])cpSync(join(pluginRoot,dir),join(bundle,dir),{recursive:true});
 command(manager,["init",project],project);projectID=JSON.parse(readFileSync(join(project,".teamup","project.json"),"utf8")).project_id;
 writeFileSync(join(root,"ownership.json"),JSON.stringify({root,project,projectID,manager,core,webui,env_isolation:"Inherited TEAMUP_* removed; XDG dirs isolated; existing offline Go caches reused; HOME unchanged; no credentials copied."},null,2));
 command(manager,["install",core],project);command(manager,["install",bundle],project);command(manager,["start"],project);
 const status=JSON.parse(command(manager,["status","--json"],project));corePID=status.pid;coreStart=identity(corePID)?.start??"";event({core_status:status,core_identity:identity(corePID)});
 const escaped=join(root,"open-url").replace(/'/g,"'\\''");writeFileSync(join(bin,"xdg-open"),`#!/bin/sh\nprintf '%s\\n' "$1" > '${escaped}'\n`,{mode:0o700});
 await start("direct-first");
});
test.afterAll(async()=>{
 test.setTimeout(60_000);for(const context of contexts)await context.close();
 const failures:string[]=[];try{await stop();}catch(error){failures.push(String(error));}
 if(projectID){try{binding();event({core_stop_identity:{pid:corePID,start:coreStart},projectID,project});command(manager,["stop","--force"],project);const after=JSON.parse(command(manager,["status","--json"],project));const process=identity(corePID);event({core_after:after,core_process_after:process});if(after.reachable||(process&&process.start===coreStart&&process.state!=="Z"))failures.push("Owned core remains active.");}catch(error){failures.push(String(error));}}
 if(root)writeFileSync(join(root,"cleanup.json"),JSON.stringify({retained:true,failures,listener_absent:port?!await occupied(port):true,owned_launcher:owned?.pid??null},null,2));
 if(failures.length)throw new Error(`Fixture cleanup incomplete; all evidence retained: ${failures.join("; ")}`);
});
test("real pair restart return revoke isolation and prefixed entry assets API SSE",async({browser},info)=>{
 const firstContext=await browser.newContext(),secondContext=await browser.newContext(),thirdContext=await browser.newContext();contexts.push(firstContext,secondContext,thirdContext);const first=await firstContext.newPage(),second=await secondContext.newPage(),third=await thirdContext.newPage();
 await pair(first,"Real first");await pair(second,"Real second");await pair(third,"Real survivor");
 const initialEntry=entry,locator=new URL(first.url()).pathname;await stop();await start("direct-restart");expect(entry).toBe(initialEntry);
 const order:string[]=[];first.on("request",request=>{if(request.url().startsWith(entry))order.push(new URL(request.url()).pathname);});await first.goto(entry);await expect(first.locator(".connection")).toHaveAttribute("data-state","connected");expect(new URL(first.url()).pathname).toBe(locator);expect(order.findIndex(path=>path.endsWith("browser-session:activate"))).toBeLessThan(order.findIndex(path=>path.includes("/api/")));
 await second.goto(entry);await expect(second.locator(".connection")).toHaveAttribute("data-state","connected");await third.goto(entry);await expect(third.locator(".connection")).toHaveAttribute("data-state","connected");await settings(first);
 await (await beginBrowserRename(first,"Real second")).fill("Real renamed");await first.getByRole("button",{name:"Save",exact:true}).click();await expect(first.locator(".trusted-browser-list > li").filter({hasText:"Real renamed"}).getByRole("button",{name:"Revoke Real renamed",exact:true})).toBeVisible();
 await first.locator(".trusted-browser-list > li").filter({hasText:"Real renamed"}).getByRole("button",{name:"Revoke Real renamed",exact:true}).click();await first.getByRole("dialog",{name:"Revoke Real renamed?",exact:true}).getByRole("button",{name:"Revoke",exact:true}).click();await expect(second.getByRole("dialog",{name:"Browser connection",exact:true})).toBeVisible();
 await first.locator(".trusted-browser-list > li").filter({hasText:"Real first"}).getByRole("button",{name:"Revoke Real first",exact:true}).click();await first.getByRole("dialog",{name:"Revoke Real first?",exact:true}).getByRole("button",{name:"Revoke",exact:true}).click();await expect(first.getByRole("link",{name:"Open project address",exact:true})).toBeVisible();await third.reload();await expect(third.locator(".connection")).toHaveAttribute("data-state","connected");
 await stop();await start("prefixed","/project/");const paths:string[]=[];first.on("request",request=>{paths.push(new URL(request.url()).pathname);});await pair(first,"Real prefixed");expect(new URL(first.url()).pathname).toMatch(/^\/project\/c\/[A-Za-z0-9_-]{43}\/$/);
 expect(paths.some(path=>path.endsWith("app.js")&&path.startsWith("/project/"))).toBe(true);expect(paths.some(path=>path.startsWith("/project/c/")&&path.endsWith("/api/v1/snapshot"))).toBe(true);await expect.poll(()=>paths.some(path=>path.startsWith("/project/c/")&&path.includes("/api/v1/events"))).toBe(true);
 const keys=await first.evaluate(()=>Object.keys(localStorage).filter(key=>key.startsWith("teamup:browser-locator:")));expect(keys).toHaveLength(2);await first.goto(entry);await expect(first.locator(".connection")).toHaveAttribute("data-state","connected");
 await info.attach("fixture-result.json",{body:JSON.stringify({root,projectID,entry,port,locator_keys:keys,activation_before_room:true}),contentType:"application/json"});
});
