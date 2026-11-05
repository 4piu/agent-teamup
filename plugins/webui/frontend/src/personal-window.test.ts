import {describe, expect, it} from "vitest";
import {readPersonalChanges, mergePersonalWindow, readWhileReading, removeFromWindow} from "./personal-window";
import type {Message, MessagePage} from "./types";

const message = (n:number): Message => ({id:`msg_${n}`,accepted_sequence:n,channel_id:"c",sender_member_id:"s",recipient_member_ids:[],content:{format:"text/plain",text:String(n)},priority:"normal",created_at:"2026-11-04T00:00:00Z"});
const page = (...ns:number[]): MessagePage => ({messages:ns.map(message),has_more:true,next_at_or_before_sequence:Math.min(...ns)-1});
describe("PAGESCALE personal windows",()=>{
  it("stops on a loaded message and keeps older pages when adding a burst",async()=>{
    const base=[40,30,20,10].map(message),calls:number[]=[];
    const pages=[page(40,50),page(20,30)];
    const delta=await readPersonalChanges(async before=>{calls.push(before);return pages.shift()!;},100,base);
    expect(calls).toEqual([100]);
    expect(mergePersonalWindow(base,delta.messages,"new").messages.map(m=>m.accepted_sequence)).toEqual([50,40,30,20,10]);
  });
  it("bounds arrival windows and retains an older reload cursor",()=>{
    const base=Array.from({length:300},(_,i)=>message(300-i));
    const result=mergePersonalWindow(base,[message(301),message(302)],"new");
    expect(result.messages).toHaveLength(300);expect(result.messages.at(-1)?.accepted_sequence).toBe(3);
    expect(result).toMatchObject({hasMore:true,next:2});
    const older=mergePersonalWindow(result.messages,[message(1),message(2)],"older");
    expect(older.messages).toHaveLength(300);expect(older.messages.at(-1)?.accepted_sequence).toBe(1);
  });
});


it("PS-7 stops catch-up after two pages without an overlap",async()=>{
  const calls:number[]=[];
  const result=await readPersonalChanges(async before=>{calls.push(before);return {messages:Array.from({length:20},(_,i)=>message(before-19+i)),has_more:true,next_at_or_before_sequence:before-20};},500,[message(1)]);
  expect(calls).toEqual([500,480]);
  expect(result.messages).toHaveLength(40);
  expect(result).toMatchObject({reachedLoaded:false,next_at_or_before_sequence:460,has_more:true});
});

it("PS-7 second-page overlap preserves the loaded-window merge",async()=>{
  const calls:number[]=[];
  const result=await readPersonalChanges(async before=>{calls.push(before);return {messages:Array.from({length:20},(_,i)=>message(before-19+i)),has_more:true,next_at_or_before_sequence:before-20};},50,[message(12)]);
  expect(calls).toEqual([50,30]);expect(result).toMatchObject({reachedLoaded:true});
});

it("G-2 a new read supersedes an older-page read; otherwise it waits",()=>{
  expect(readWhileReading(undefined,"new")).toBe("start");
  expect(readWhileReading("older","new")).toBe("start");
  expect(readWhileReading("new","new")).toBe("defer");
  expect(readWhileReading("refresh","new")).toBe("defer");
  expect(readWhileReading("new","older")).toBe("skip");
  expect(readWhileReading("older","refresh")).toBe("start");
});

it("G-4 a gone message leaves the window and keeps the older cursor",()=>{
  const result=removeFromWindow({messages:[message(3),message(2)],hasMore:true,next:1},"msg_3");
  expect(result).toEqual({messages:[message(2)],hasMore:true,next:1});
});
