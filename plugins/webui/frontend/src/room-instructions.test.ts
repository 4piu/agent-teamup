import {describe,it,expect} from "vitest";
import {RoomInstructionsStore,instructionError,validRoomInstructions} from "./room-instructions";
import {HTTPError,TransportResponseLostError,type RoomTransport} from "./transport";
import type {RoomInstructions} from "./types";
const policy=(revision=1,text="Current"):RoomInstructions=>({room_id:"prj_test",revision,text,author_role:revision?"operator":null,author_member_id:null,updated_at:revision?"2026-10-16T07:30:00Z":null});
function fixture() {
 const calls:{path:string;init?:RequestInit}[]=[];const answers:unknown[]=[];
 const transport={fetchJSON:async(path:string,init?:RequestInit)=>{calls.push({path,init});const answer=answers.shift();if(answer instanceof Error)throw answer;return await answer;}} as RoomTransport;
 return {calls,answers,store:new RoomInstructionsStore(transport)};
}
describe("room instructions",()=>{
 it("measures UTF8 bytes without trimming/truncation or repairing Unicode",()=>{
  for(const text of ["","\uFEFF"," x\n ","界".repeat(21845),"🚀".repeat(16384),"\0".repeat(65536)])expect(instructionError(text)).toBeUndefined();
  for(const text of [" \t\n","\u0085","界".repeat(21846),"🚀".repeat(16385),"\uD800","\uDC00"])expect(instructionError(text)).toBeTruthy();
 });
 it("accepts explicit revision zero and rejects missing or malformed records",()=>{
  expect(validRoomInstructions(policy(0,""))).toBe(true);
  expect(validRoomInstructions({...policy(),author_role:"agent",author_member_id:"mem_coordinator"})).toBe(true);
  for(const v of [undefined,{},policy(0,"fallback"),{...policy(),author_member_id:undefined},{...policy(),revision:-1}])expect(validRoomInstructions(v)).toBe(false);
 });
 it("refuses a late stale read after a newer mutation and preserves complete text",async()=>{
  const f=fixture();let finish!:(v:RoomInstructions)=>void;f.answers.push(new Promise<RoomInstructions>(r=>finish=r));const load=f.store.load();
  const text="\0".repeat(65536);f.answers.push(policy(3,text));await f.store.save(2,text);finish(policy(2));await load;
  expect(f.store.current().value).toEqual(policy(3,text));expect(JSON.parse(String(f.calls[1].init?.body))).toEqual({expected_revision:2,text});
 });
 it("conflict refetches current once without repeating PUT; clear remains explicit",async()=>{
  const f=fixture();f.store.accept(policy());f.answers.push(new HTTPError(409),policy(2,"Remote"));
  await expect(f.store.save(1,"Draft")).rejects.toMatchObject({status:409});expect(f.store.current().value?.text).toBe("Remote");
  expect(f.calls.map(c=>c.init?.method??"GET")).toEqual(["PUT","GET"]);
  f.answers.push(policy(3,""));await f.store.save(2,"");expect(f.store.current().value?.text).toBe("");
 });
 it("invalid draft never writes; denied/unknown writes never repeat or fake success",async()=>{
  const f=fixture();f.store.accept(policy());await expect(f.store.save(1," ")).rejects.toThrow();expect(f.calls).toHaveLength(0);
  for(const error of [new HTTPError(403),new TransportResponseLostError()]) {f.answers.push(error);await expect(f.store.save(1,"Draft")).rejects.toBe(error);}
  expect(f.calls).toHaveLength(2);expect(f.store.current().value).toEqual(policy());
 });
 it("read failure retains current policy and exposes refresh error",async()=>{
  const f=fixture();f.store.accept(policy());f.answers.push(new Error("offline"));await f.store.load();expect(f.store.current()).toMatchObject({value:policy(),error:expect.any(String)});
 });
});
