import {describe, expect, it, vi} from "vitest";
import {RetainedMembers} from "./retained-members";
import type {Member, RoomSnapshot} from "./types";
const member = (id:string) => ({id,display_name:id,membership:"dismissed"}) as Member;
const snapshot = (members:Member[] = []) => ({members,live:{members:[],runtime:{state:"ready"}}}) as unknown as RoomSnapshot;
const tick = async () => {for(let i=0;i<8;i++)await Promise.resolve();};
describe("R-14 retained member request ownership",()=>{
  it("requests missing receipt IDs once, with at most four in flight and subscriptions removable",async()=>{
    let current=snapshot([member("active")]);
    const completions: Array<()=>void>=[];let active=0,maximum=0;
    const load=vi.fn((id:string)=>new Promise<Member>(resolve=>{active++;maximum=Math.max(maximum,active);completions.push(()=>{active--;resolve(member(id));});}));
    const cache=new RetainedMembers(load,()=>current),notify=vi.fn(),unsubscribe=cache.subscribe(notify);
    cache.ensure(["active","a","b","c","d","e","f","a"]);
    expect(load.mock.calls.map(([id])=>id)).toEqual(["a","b","c","d"]);
    completions.shift()!();await tick();expect(load.mock.calls.map(([id])=>id)).toEqual(["a","b","c","d","e"]);
    while(completions.length){completions.shift()!();await tick();}
    expect(maximum).toBe(4);expect(notify).toHaveBeenCalledTimes(6);expect(cache.get("a")).toEqual(member("a"));
    unsubscribe();current=snapshot();cache.ensure(["a","f"]);await tick();expect(load).toHaveBeenCalledTimes(6);
    cache.ensure(["g"]);completions.shift()!();await tick();expect(notify).toHaveBeenCalledTimes(6);
  });
  it("retries a failed read on the next snapshot, then keeps the successful answer",async()=>{
    let current=snapshot();const failure=new Error("offline"),log=vi.spyOn(console,"error").mockImplementation(()=>undefined);
    try {
      const load=vi.fn().mockRejectedValueOnce(failure).mockResolvedValue(member("a"));
      const cache=new RetainedMembers(load,()=>current);cache.ensure(["a"]);await tick();
      expect(cache.get("a")).toBeUndefined();cache.ensure(["a"]);await tick();expect(load).toHaveBeenCalledTimes(1);
      current=snapshot();cache.ensure(["a"]);await tick();expect(cache.get("a")).toEqual(member("a"));
      current=snapshot();cache.ensure(["a"]);await tick();expect(load).toHaveBeenCalledTimes(2);
    } finally {log.mockRestore();}
  });
  it("W5-1 reports a lookup as finished only once it has answered or failed, and keeps that while a retry runs",async()=>{
    let current=snapshot();const log=vi.spyOn(console,"error").mockImplementation(()=>undefined);
    try {
      const answers:Array<(value:Member|Error)=>void>=[];
      const load=vi.fn(()=>new Promise<Member>((resolve,reject)=>{answers.push(value=>value instanceof Error?reject(value):resolve(value));}));
      const cache=new RetainedMembers(load,()=>current);
      expect(cache.finished("a")).toBe(false);
      cache.ensure(["a"]);expect(cache.finished("a")).toBe(false);
      answers.shift()!(new Error("offline"));await tick();
      expect(cache.get("a")).toBeUndefined();expect(cache.finished("a")).toBe(true);
      current=snapshot();cache.ensure(["a"]);expect(load).toHaveBeenCalledTimes(2);
      expect(cache.finished("a")).toBe(true);
      answers.shift()!(member("a"));await tick();
      expect(cache.get("a")).toEqual(member("a"));expect(cache.finished("a")).toBe(true);
    } finally { log.mockRestore(); }
  });
});
