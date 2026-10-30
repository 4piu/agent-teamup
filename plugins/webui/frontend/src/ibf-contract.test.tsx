// @vitest-environment jsdom
import {readFileSync} from "node:fs";
import {renderToStaticMarkup} from "react-dom/server";
import {expect, it} from "vitest";
import {AddAgentForm} from "./add-agent";
import {RoomController} from "./state";
import type {RoomTransport} from "./transport";
import {AutocompactFields} from "./worker-ui";
import {ProjectName} from "./project-name";
import {HumanProfile} from "./human-status-ui";
import {MemberCardHeader} from "./member-runtime";
import type {Member} from "./types";
const member = {id:"mem_ibf",kind:"agent",control_mode:"byoc",display_name:"Reviewer",presence:"offline",last_online_at:null,mail_paused:false,activity:null,runtime:null} as Member;
function dom(html: string) {const node=document.createElement("div");node.innerHTML=html;return node;}
it("IBF X-1 reserves the limit input and alert even at the app default",()=>{
 const node=dom(renderToStaticMarkup(<AutocompactFields app="Codex" range={{min:100,max:1000}} value={{selection:"auto",text:"123"}} onChange={()=>{}}/>));
 expect(node.querySelector("input")?.disabled).toBe(true);
 expect(node.querySelector("input")?.value).toBe("");
 expect(node.querySelector('[role="alert"]')?.textContent).toBe("");
});
it("IBF X-7 a missing project name has no heading",()=>{
 expect(dom(renderToStaticMarkup(<ProjectName store={undefined}/>)).querySelector("h1")).toBeNull();
});
it("IBF X-11 the historical card shows presence once and keeps a dot badge",()=>{
 const node=dom(renderToStaticMarkup(<MemberCardHeader member={member}/>));
 expect(node.textContent?.match(/Offline/g)).toHaveLength(1);
 expect(node.querySelector('.person-presence-dot[aria-hidden="true"]')).not.toBeNull();
});
it.each(["reconnecting","disconnected"] as const)("IBF X-13 own profile is Offline during %s",connection=>{
 const node=dom(renderToStaticMarkup(<HumanProfile connection={connection} member={{...member,kind:"human",presence:"online",human_status:{state:"available",automatic:false,updated_at:"2026-10-30T00:00:00Z"}}} choices={{minutes:10,set:()=>{},choose:async()=>{},changing:false}}/>));
 expect(node.querySelector('.profile-label small')?.textContent).toBe("Offline");
 expect(node.querySelector('.declared-status-dot')?.getAttribute('data-status')).toBe("offline");
});
it("IBF X-12 secondary dialog styling cannot override a destructive action",()=>{
 const css=readFileSync("frontend/src/dialog-controls.css","utf8");
 const selector=css.slice(css.indexOf(".ui-dialog"),css.indexOf(" {",css.indexOf(".ui-dialog")));
 const node=dom('<dialog class="ui-dialog"><div class="dialog-actions"><button data-variant="destructive">Remove from room</button></div></dialog>');
 expect(node.querySelector("button")!.matches(selector)).toBe(false);
});

it.each(["create","add_existing"] as const)("IBF X-1 %s lays out Auto-compact and its limit while choices load",mode=>{
 const controller=new RoomController({fetchJSON:async()=>({})} as unknown as RoomTransport);
 const node=dom(renderToStaticMarkup(<AddAgentForm controller={controller} mode={mode} onClose={()=>{}}/>));
 const label=[...node.querySelectorAll("label")].find(label=>label.textContent?.startsWith("Auto-compact"));
 expect(label?.querySelector("select")?.disabled).toBe(true);
 expect(label?.textContent).toContain("Loading…");
 expect([...node.querySelectorAll("label")].find(label=>label.textContent?.startsWith("Limit (tokens)"))?.querySelector("input")?.disabled).toBe(true);
 controller.stop();
});
