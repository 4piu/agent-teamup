import {expect,test} from "@playwright/test";
import {compileSchema,draft2020,type JsonSchema} from "json-schema-library";
import {readFileSync,writeFileSync} from "node:fs";
import {dirname,join,resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {request as httpRequest} from "node:http";
import {WorkerBrowserRoom} from "./worker-card-states-real-fixture";

const plugin=resolve(dirname(fileURLToPath(import.meta.url)),"..");
let room:WorkerBrowserRoom;
const spec=()=>JSON.parse(readFileSync(process.env.WORKERVIEW_INTERFACE!,"utf8"));
function validate(schema:unknown,value:unknown) {
  const v=compileSchema({...spec(),...schema as object} as JsonSchema,{drafts:[draft2020],draft:"https://json-schema.org/draft/2020-12/schema",formatAssertion:true,throwOnInvalidSchema:true,throwOnInvalidRef:true});
  const result=v.validate(value);expect(result.errors.map(e=>e.message)).toEqual([]);expect(result.valid).toBe(true);
}
const component=(name:string,value:unknown)=>validate({$ref:`#/components/schemas/${name}`},value);
const bodySchema=(path:string,verb:string,status?:string)=>status?spec().paths[path][verb].responses[status].content["application/json"].schema:spec().paths[path][verb].requestBody.content["application/json"].schema;

test.beforeEach(async({},info)=>{room=new WorkerBrowserRoom(`workerview-conformance-${info.testId.replace(/\W/g,"").slice(-12)}`,plugin);await room.setup(plugin);});
test.afterEach(async({},info)=>{if(room){writeFileSync(join(room.evidence,"case.json"),JSON.stringify({title:info.title,status:info.status,errors:info.errors.map(e=>e.message)},null,2));await room.cleanup();}});

test("four real routes and live.member worker.activity conform to frozen OpenAPI schemas",async()=>{
  const worker=await room.create("WORKERVIEW wire worker");await room.report(worker.member_id,{state:"running",sub_state:"busy"});
  const hostHandle=readFileSync(join(room.hostState,"session_handle"),"utf8");
  // Read the independent live stream; GET /members also verifies the projected
  // document. No in-process room seam is used by this conformance
  let raw="";const live:any[]=[];let ready!:()=>void;const connected=new Promise<void>(done=>{ready=done;});
  const stream=httpRequest({socketPath:`\0teamup-v1-u${process.getuid?.()}-${room.roomID}`,method:"GET",path:"/v1/events",headers:{Authorization:`TeamupSession ${room.operator}`,Accept:"text/event-stream"}},response=>{
    expect(response.statusCode).toBe(200);response.on("data",data=>{raw+=data.toString();let cut;while((cut=raw.indexOf("\n\n"))>=0){const frame=raw.slice(0,cut);raw=raw.slice(cut+2);const event=frame.split("\n").find(l=>l.startsWith("event:"))?.slice(6).trim();const text=frame.split("\n").filter(l=>l.startsWith("data:")).map(l=>l.slice(5).trimStart()).join("\n");if(text){live.push({event,data:JSON.parse(text)});if(event==="live.snapshot")ready();}}});
  });stream.end();
  try {
    await connected;
    const activity={text:"Running go test ./..."};validate(bodySchema("/v1/hosts/self/workers/{member_id}/activity","put"),activity);
    const put=await room.coreCall("PUT",`/v1/hosts/self/workers/${worker.member_id}/activity`,activity,hostHandle);expect(put.status).toBe(204);
    const member=await room.coreCall<any>("GET",`/v1/members/${worker.member_id}`,undefined,room.operator);expect(member.status).toBe(200);
    component("WorkerActivity",member.body.worker.activity);expect(member.body.worker.activity.text).toBe(activity.text);
    await expect.poll(()=>live.find(f=>f.event==="live.member"&&f.data.id===worker.member_id&&f.data.worker?.activity?.text===activity.text)).toBeTruthy();
    const frame=live.find(f=>f.event==="live.member"&&f.data.worker?.activity?.text===activity.text);component("WorkerActivity",frame.data.worker.activity);
    const before="wire-conversation:123";
    const reading=room.coreCall<any>("GET",`/v1/workers/${worker.member_id}/conversation?before=${encodeURIComponent(before)}`,undefined,room.operator);
    const poll=await room.coreCall<any>("GET","/v1/hosts/self/conversation-reads",undefined,hostHandle);
    expect(poll.status).toBe(200);validate(bodySchema("/v1/hosts/self/conversation-reads","get","200"),poll.body);
    expect(poll.body.reads).toHaveLength(1);const read=poll.body.reads[0];component("ConversationRead",read);expect(read).toMatchObject({member_id:worker.member_id,before});
    const page={conversation:"wire-conversation",older:null,newer:"wire-conversation:123",replaced:false,items:[
      {id:"prompt",kind:"prompt",text:"Asked exactly\nsecond line",text_bytes:25,at:"2026-11-18T00:00:00Z"},
      {id:"reply",kind:"reply",text:"**Reply**",text_bytes:9,at:null},
      {id:"tool",kind:"tool",at:null,tool:{name:"Bash",summary:"go test ./...",status:"done",input:"go test ./...",input_bytes:13,output:"PASS",output_bytes:4}},
      {id:"gap",kind:"gap",text:"Part of the conversation was too large to show (9.0 MB).",text_bytes:54,at:null}]};
    const answer={page};component("ConversationAnswer",answer);validate(bodySchema("/v1/hosts/self/conversation-reads/{read_id}","post"),answer);
    expect((await room.coreCall("POST",`/v1/hosts/self/conversation-reads/${read.read_id}`,answer,hostHandle)).status).toBe(204);
    const result=await reading;expect(result.status).toBe(200);validate(bodySchema("/v1/workers/{member_id}/conversation","get","200"),result.body);expect(result.body).toEqual(page);
    // Error branch exercises the answer's oneOf on the same real relay.
    const errorRead=room.coreCall<any>("GET",`/v1/workers/${worker.member_id}/conversation`,undefined,room.operator);
    const next=await room.coreCall<any>("GET","/v1/hosts/self/conversation-reads",undefined,hostHandle);expect(next.status).toBe(200);expect(next.body.reads).toHaveLength(1);
    const error={error:{code:"conversation_unreadable",text:"Claude Code's history couldn't be read."}};component("ConversationAnswer",error);
    expect((await room.coreCall("POST",`/v1/hosts/self/conversation-reads/${next.body.reads[0].read_id}`,error,hostHandle)).status).toBe(204);
    expect(await errorRead).toMatchObject({status:422,body:{error:{code:"conversation_unreadable",message:error.error.text}}});
    expect((await room.coreCall("PUT",`/v1/hosts/self/workers/${worker.member_id}/activity`,{text:null},hostHandle)).status).toBe(204);
    const cleared=await room.coreCall<any>("GET",`/v1/members/${worker.member_id}`,undefined,room.operator);component("WorkerActivity",cleared.body.worker.activity);expect(cleared.body.worker.activity).toBeNull();
    writeFileSync(join(room.evidence,"wire.json"),JSON.stringify({put_status:put.status,activity:member.body.worker.activity,live_frame:frame,read,poll:poll.body,page:result.body,error_answer:error,cleared:cleared.body.worker.activity},null,2));
  } finally {stream.destroy();}
});

test("agent conversation read is forbidden even for a nonexistent worker",async()=>{
  const identity={connector_protocol:1,adapter_id:"fixture.local",adapter_version:"1",subject_namespace:"fixture",subject_value:"wv-agent",display_name:"WORKERVIEW agent"};
  expect((await room.coreCall("POST","/v1/sessions/agent:join",{...identity,idempotency_key:"wv-agent"})).status).toBe(200);
  const attached=await room.coreCall<any>("POST","/v1/sessions/agent",identity);expect(attached.status).toBe(201);
  try {expect(await room.coreCall("GET","/v1/workers/missing/conversation",undefined,attached.body.session_handle)).toMatchObject({status:403,body:{error:{code:"forbidden",message:"Only the room operator can read a worker's conversation."}}});}
  finally {expect((await room.coreCall("DELETE","/v1/session",undefined,attached.body.session_handle)).status).toBe(204);}
});
