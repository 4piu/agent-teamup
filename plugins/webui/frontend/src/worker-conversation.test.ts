import {afterEach, expect, it, vi} from "vitest";
import {WorkerConversation, conversationFailure} from "./worker-conversation";
import {HTTPError} from "./transport";
import type {ConversationPage} from "./types";
const page = (start: number, count = 100): ConversationPage => ({conversation: "c", items: Array.from({length: count}, (_, i) => ({id: String(start + i), kind: "reply", text: `reply ${start + i}`, at: null})), older: start ? `c:${start}` : null, newer: `c:${start + count}`, replaced: false});
const flush = async () => {for(let n = 0; n < 10; n++) await Promise.resolve();};
let store: WorkerConversation;
afterEach(() => {store?.dispose(); vi.useRealTimers();});
it("merges overlap and updated tool IDs in place, bounding the window to 500", async () => {
  let answer = page(500);
  const read = vi.fn(async (_query: {before?: string; after?: string}) => answer);
  store = new WorkerConversation(read); store.configure(false, true, true); await flush();
  for(let start = 400; start >= 0; start -= 100) {answer = page(start); await store.older();}
  expect(store.current().items).toHaveLength(500);
  expect(store.current().items[0].id).toBe("0");
  expect(store.current().items.at(-1)?.id).toBe("499");
  expect(store.current().jumped).toBe(true);
  answer = page(1000); await store.latest();
  expect(store.current().items[0].id).toBe("1000"); expect(store.current().jumped).toBe(false);
});
it("drops whole pages at the item cap and retains their exact older boundary", async () => {
  const text = "é".repeat(4096);
  vi.useFakeTimers(); let start = 0;
  store = new WorkerConversation(async () => {const result = page(start,23); result.items = result.items.map(item => ({...item,text})); start+=23; return result;});
  store.configure(true, true, true); await flush();
  await vi.advanceTimersByTimeAsync(44000);
  expect(store.current().items).toHaveLength(483);
  expect(store.current().items.reduce((sum,item) => sum + new TextEncoder().encode(item.text).length, 0)).toBeLessThanOrEqual(4*1024*1024);
  expect(store.current().older).toBe("c:46");
});
it("has one read in flight, stops hidden/offline polling and makes the final idle read", async () => {
  vi.useFakeTimers(); let resolve!: (page: ConversationPage) => void;
  const read = vi.fn((_query: {before?: string; after?: string}, _signal: AbortSignal) => new Promise<ConversationPage>(accept => {resolve = accept;}));
  store = new WorkerConversation(read); store.configure(true, true, true);
  await vi.advanceTimersByTimeAsync(6000); expect(read).toHaveBeenCalledTimes(1);
  resolve(page(0)); await flush();
  await vi.advanceTimersByTimeAsync(2000); expect(read).toHaveBeenCalledTimes(2);
  expect(read.mock.calls[1]?.[0]).toEqual({after: "c:100"});
  store.configure(false, true, true); resolve(page(100,99)); await flush();
  expect(read).toHaveBeenCalledTimes(3); resolve(page(200,99)); await flush();
  await vi.advanceTimersByTimeAsync(10000); expect(read).toHaveBeenCalledTimes(3);
  store.configure(true, true, false); await vi.advanceTimersByTimeAsync(6000); expect(read).toHaveBeenCalledTimes(3);
  store.configure(true, false, true); await vi.advanceTimersByTimeAsync(6000); expect(read).toHaveBeenCalledTimes(3);
  store.configure(true, true, true); expect(read).toHaveBeenCalledTimes(4);
});
it("replaces the prior conversation and uses its new cursors", async () => {
  vi.useFakeTimers(); let answer = page(0);
  const read = vi.fn(async (_query: {before?: string; after?: string}) => answer);
  store = new WorkerConversation(read); store.configure(true, true, true); await flush();
  answer = {...page(900, 1), conversation: "new", replaced: true, newer: "new:1", older: null};
  await vi.advanceTimersByTimeAsync(2000);
  expect(store.current().items.map(item => item.id)).toEqual(["900"]);
  expect(store.current().replaced).toBe(true);
  answer = {...answer, items: [{...answer.items[0], text: "updated"}], replaced: false};
  await vi.advanceTimersByTimeAsync(2000);
  expect(store.current().items).toHaveLength(1); expect(store.current().items[0].text).toBe("updated");
  expect(read.mock.calls.at(-1)?.[0]).toEqual({after: "new:1"});
});
it("keeps items on failure, alerts at three live failures, and retries the failed direction", async () => {
  vi.useFakeTimers(); let answer: ConversationPage | Error = page(100);
  const read = vi.fn(async (_query: {before?: string; after?: string}) => {if(answer instanceof Error) throw answer; return answer;});
  store = new WorkerConversation(read); store.configure(true, true, true); await flush();
  answer = new HTTPError(504,{error:{code:"host_no_answer",message:"Ada's machine didn't answer in time. Try again."}});
  await vi.advanceTimersByTimeAsync(4000); expect(store.current().error).toBeUndefined();
  await vi.advanceTimersByTimeAsync(2000); expect(store.current().error).toBe("Ada's machine didn't answer in time. Try again.");
  expect(store.current().items).toHaveLength(100);
  store.configure(false,true,true); await flush();
  answer = new HTTPError(422,{error:{code:"conversation_unreadable",message:"Codex's history couldn't be read."}});
  await store.older(); expect(store.current().error).toBe("Codex's history couldn't be read.");
  answer = page(0); await store.retry();
  expect(read.mock.calls.at(-1)?.[0]).toEqual({before:"c:100"});
  expect(store.current().error).toBeUndefined(); expect(store.current().items).toHaveLength(200);
});
it("displays only the named room messages; other errors use shared wording", () => {
  expect(conversationFailure(new HTTPError(409,{error:{code:"host_not_connected",message:"Ada's machine isn't connected."}}))).toBe("Ada's machine isn't connected.");
  expect(conversationFailure(new HTTPError(403,{error:{code:"forbidden",message:"internal information"}}))).not.toContain("internal information");
});
it("closed panels abort their read and discard late answers", async () => {
  let complete!: (page: ConversationPage) => void; let signal!: AbortSignal;
  store = new WorkerConversation((_query, requestSignal) => {signal=requestSignal; return new Promise(accept => {complete=accept;});});
  const listener = vi.fn(); store.subscribe(listener); store.configure(true,true,true); store.dispose(); listener.mockClear();
  expect(signal.aborted).toBe(true); complete(page(0)); await flush(); expect(listener).not.toHaveBeenCalled();
});
it("unchanged live pages leave the shown items stable, while results replace an existing tool", async () => {
  vi.useFakeTimers(); let answer = page(0,1);
  answer.items=[{id:"tool",kind:"tool",at:null,tool:{name:"shell",summary:"go test",status:"running",input:"",output:"",input_bytes:0,output_bytes:0}}];
  store=new WorkerConversation(async()=>answer);store.configure(true,true,true);await flush();
  const original=store.current().items;
  answer=structuredClone(answer);await vi.advanceTimersByTimeAsync(2000);expect(store.current().items).toBe(original);
  answer={...answer,items:[]};await vi.advanceTimersByTimeAsync(2000);expect(store.current().items).toBe(original);
  answer={...answer,items:[{...original[0],tool:{...original[0].tool!,status:"done",output:"PASS",output_bytes:4}}]};
  await vi.advanceTimersByTimeAsync(2000);expect(store.current().items).toHaveLength(1);expect(store.current().items[0].tool?.output).toBe("PASS");
});
it("a failed final read shows its error, because an idle worker has no automatic retry tick", async () => {
  let fail=false;
  store=new WorkerConversation(async()=>{if(fail)throw new HTTPError(504,{error:{code:"host_no_answer",message:"Ada's machine didn't answer in time. Try again."}});return page(0);});
  store.configure(true,true,true);await flush();fail=true;store.configure(false,true,true);await flush();
  expect(store.current().error).toBe("Ada's machine didn't answer in time. Try again.");expect(store.current().items).toHaveLength(100);
});
it("holds unmatched results in the bound and merges only result fields into calls",async()=>{
  const result={id:"tool",kind:"tool" as const,at:null,tool:{name:"",summary:"",input:"",input_bytes:0,status:"done" as const,output:"PASS",output_bytes:4}};
  let answer:ConversationPage={...page(100,0),items:[result]};
  store=new WorkerConversation(async()=>answer);store.configure(false,true,true);await flush();
  expect(store.current().items).toEqual([]);
  answer={...page(0,0),items:[{...result,tool:{...result.tool,name:"shell",summary:"go test",input:"go test",input_bytes:7,status:"running",output:"",output_bytes:0}}]};
  await store.older();expect(store.current().items).toHaveLength(1);expect(store.current().items[0].tool).toMatchObject({name:"shell",summary:"go test",input:"go test",status:"done",output:"PASS"});
});
it("pauses live reads while Jump is shown, then resumes from the newest page",async()=>{
  vi.useFakeTimers();let answer=page(500);const read=vi.fn(async()=>answer);
  store=new WorkerConversation(read);store.configure(true,true,true);await flush();
  for(let start=400;start>=0;start-=100){answer=page(start);await store.older();}
  const count=read.mock.calls.length;await vi.advanceTimersByTimeAsync(6000);expect(read).toHaveBeenCalledTimes(count);
  store.configure(true,false,false);store.configure(true,true,false);store.configure(true,true,true);await flush();expect(read).toHaveBeenCalledTimes(count);
  answer=page(1000,2);await store.latest();await vi.advanceTimersByTimeAsync(2000);expect(read.mock.calls.length).toBe(count+2);
});
it("a rejected before cursor reads newest and shows the replacement notice",async()=>{
  let fail=false;const read=vi.fn(async(query:{before?:string;after?:string})=>{if(fail&&query.before)throw new HTTPError(400,{error:{code:"input_invalid",message:"cursor is invalid"}});return fail?{...page(900,1),conversation:"new"}:page(100);});
  store=new WorkerConversation(read);store.configure(false,true,true);await flush();fail=true;await store.older();await flush();
  expect(read.mock.calls.at(-1)?.[0]).toEqual({});expect(store.current().items[0].id).toBe("900");expect(store.current().replaced).toBe(true);expect(store.current().error).toBeUndefined();
});
it("clear discards a pending old read and reloads the newest conversation",async()=>{
  vi.useFakeTimers(); let calls=0; let answer=page(0,1); let finish!: (page:ConversationPage)=>void; let pendingSignal!:AbortSignal;
  store=new WorkerConversation(async(_query,signal)=>{if(++calls===2){pendingSignal=signal;return new Promise(resolve=>{finish=resolve;});}return answer;});
  store.configure(true,true,true);await flush();await vi.advanceTimersByTimeAsync(2000);
  answer={...page(900,1),conversation:"new"};store.cleared();await flush();expect(pendingSignal.aborted).toBe(true);
  expect(store.current().items[0].id).toBe("900");expect(store.current().replaced).toBe(true);
  finish(page(200,1));await flush();expect(store.current().items[0].id).toBe("900");
});
it("automatic filling stops at ten before reads until Load earlier is chosen",async()=>{
  let position=100;const read=vi.fn(async()=>page(position--,0));store=new WorkerConversation(read);store.configure(false,true,true);await flush();
  for(let i=0;i<15;i++)await store.fillOlder();
  expect(read).toHaveBeenCalledTimes(11);expect(store.current().loadEarlier).toBe(true);
  await store.older();expect(read).toHaveBeenCalledTimes(12);expect(store.current().loadEarlier).toBe(false);
});
it.each([true,false])("full after page atBottom=%s reloads newest or offers Jump",async(bottom)=>{
  vi.useFakeTimers();let answer=page(0,1);const read=vi.fn(async()=>answer);store=new WorkerConversation(read);store.setAtBottom(bottom);store.configure(true,true,true);await flush();
  answer=page(100);await vi.advanceTimersByTimeAsync(2000);
  if(bottom){expect(read).toHaveBeenCalledTimes(3);expect(store.current().items[0].id).toBe("100");}
  else{expect(read).toHaveBeenCalledTimes(2);expect(store.current().items[0].id).toBe("0");expect(store.current().jumped).toBe(true);}
});
it("holds at most 100 results outside pages, oldest first, across Jump", async () => {
  const call = (id: string) => ({id, kind: "tool" as const, at: null, tool: {name: "shell", summary: "run", status: "running" as const, input: "run", input_bytes: 3, output: "", output_bytes: 0}});
  const results = (start: number): ConversationPage => ({...page(start), items: page(start).items.map(item => ({...call(item.id), tool: {name: "", summary: "", status: "done", input: "", input_bytes: 0, output: "ok", output_bytes: 2}}))});
  let answer = results(500); store = new WorkerConversation(async () => answer); store.configure(false, true, true); await flush();
  for (let start = 400; start >= 0; start -= 100) {answer = results(start); await store.older();}
  expect(store.current().retainedCount).toBe(0); expect(store.current().items).toHaveLength(0); expect(store.current().jumped).toBe(false);
  answer = {...page(0), items: page(0).items.map(item => call(item.id))}; await store.latest();
  expect(store.current().items.filter(item => item.tool?.status === "done")).toHaveLength(100);
  answer = {...page(100, 1), items: [call("100")]}; await store.latest();
  expect(store.current().items[0].tool?.status).toBe("running");
});
it("result-only arrivals keep call input while a later full item replaces the item",async()=>{
  vi.useFakeTimers();const call={id:"tool",kind:"tool" as const,at:null,tool:{name:"shell",summary:"go test",status:"running" as const,input:"go test",input_bytes:7,output:"",output_bytes:0}};
  let answer:ConversationPage={...page(100,0),items:[call]};store=new WorkerConversation(async()=>answer);store.configure(true,true,true);await flush();
  answer={...page(200,0),items:[{...call,tool:{name:"",summary:"",input:"",input_bytes:0,status:"done",output:"PASS",output_bytes:4}}]};await vi.advanceTimersByTimeAsync(2000);
  expect(store.current().items[0].tool).toMatchObject({name:"shell",input:"go test",status:"done",output:"PASS"});
  answer={...page(0,0),items:[call]};await store.older();expect(store.current().items[0].tool?.status).toBe("running");expect(store.current().items).toHaveLength(1);
});

it("older navigation recovers the partially evicted page without a missing range", async () => {
  vi.useFakeTimers();
  const read = vi.fn(async (query: {before?: string; after?: string}) => {
    if (query.before) return page(Number(query.before.split(":")[1]) - 100);
    if (query.after) return page(Number(query.after.split(":")[1]), 99);
    return page(400);
  });
  store = new WorkerConversation(read); store.configure(true, true, true); await flush();
  await vi.advanceTimersByTimeAsync(10000);
  expect(store.current().items[0].id).toBe("500");
  expect(store.current().items).toHaveLength(495);
  await store.older();
  const ids = store.current().items.map(item => Number(item.id));
  expect(ids.slice(1).flatMap((id, index) => id === ids[index] + 1 ? [] : [[ids[index], id]])).toEqual([]);
});
it("idle reconnect while hidden is deferred until visible exactly once", async () => {
  const read = vi.fn(async (_query: {before?: string; after?: string}) => page(0, 1));
  store = new WorkerConversation(read); store.configure(false, true, true); await flush();
  store.configure(false, true, false);
  store.configure(false, false, false);
  store.configure(false, true, false); await flush();
  expect(read).toHaveBeenCalledTimes(1);
  store.configure(false, true, true); await flush();
  expect(read).toHaveBeenCalledTimes(2);
  expect(read.mock.calls.at(-1)?.[0]).toEqual({after: "c:1"});
  store.configure(false, true, true); await flush();
  expect(read).toHaveBeenCalledTimes(2);
});

it("the byte cap acts independently below 500 items on legal pages", async () => {
  let start = 1000;
  const text = "é".repeat(8192);
  store = new WorkerConversation(async () => {
    const answer = page(start, 10); start -= 10;
    answer.items = answer.items.map(item => ({...item, text}));
    expect(new TextEncoder().encode(JSON.stringify(answer.items)).length).toBeLessThan(192 * 1024);
    return answer;
  });
  store.configure(false, true, true); await flush();
  for (let n = 0; n < 26; n++) await store.older();
  expect(store.current().retainedCount).toBeLessThan(500);
  const retainedBytes = store.current().items.reduce((sum, item) => sum + new TextEncoder().encode(item.text).length, 0);
  expect(retainedBytes).toBeLessThanOrEqual(4 * 1024 * 1024);
  expect(retainedBytes).toBeGreaterThan(3.75 * 1024 * 1024);
});

it("overlapping OpenCode after pages retain contiguous history through eviction and before", async () => {
  vi.useFakeTimers();
  const overlapping = (start: number, count: number): ConversationPage => ({...page(start, count), newer: `c:${start + count - 1}`});
  const read = vi.fn(async (query: {before?: string; after?: string}) => {
    if (query.before) return overlapping(Number(query.before.split(":")[1]) - 100, 100);
    if (query.after) return overlapping(Number(query.after.split(":")[1]), 99);
    return overlapping(400, 100);
  });
  store = new WorkerConversation(read); store.configure(true, true, true); await flush();
  await vi.advanceTimersByTimeAsync(10000);
  expect(store.current().retainedCount).toBeLessThanOrEqual(500);
  expect(store.current().items[0].id).toBe("499");
  expect(store.current().items.at(-1)?.id).toBe("989");
  expect(store.current().older).toBe("c:499");
  await store.older();
  expect(store.current().items[0].id).toBe("399");
  expect(store.current().items.at(-1)?.id).toBe("891");
  const ids = store.current().items.map(item => Number(item.id));
  expect(ids.slice(1).flatMap((id, index) => id === ids[index] + 1 ? [] : [[ids[index], id]])).toEqual([]);
  expect(new Set(ids).size).toBe(ids.length);
});

it("dropping newest pages preserves their items shared with retained older pages", async () => {
  const read = async (query: {before?: string; after?: string}) => query.before ? page(Number(query.before.split(":")[1]) - 98, 99) : page(1000);
  store = new WorkerConversation(read); store.configure(false, true, true); await flush();
  for (let n = 0; n < 5; n++) await store.older();
  expect(store.current().jumped).toBe(true);
  expect(store.current().items.at(-1)?.id).toBe("1000");
  await store.older();
  expect(store.current().items.at(-1)?.id).toBe("902");
  const ids = store.current().items.map(item => Number(item.id));
  expect(ids.slice(1).flatMap((id, index) => id === ids[index] + 1 ? [] : [[ids[index], id]])).toEqual([]);
});

it("late results cannot pin a call across its evicted history range", async () => {
  vi.useFakeTimers(); let reads = 0;
  const call = {id: "400", kind: "tool" as const, at: null, tool: {name: "shell", summary: "long command", status: "running" as const, input: "long command", input_bytes: 12, output: "", output_bytes: 0}};
  store = new WorkerConversation(async query => {
    if (query.before || reads++ === 0) {const initial = page(400); initial.items[0] = call; return initial;}
    if (reads <= 5) return page(500 + (reads - 2) * 99, 99);
    const final = page(896, 98);
    final.items.unshift({...call, tool: {...call.tool, name: "", summary: "", input: "", input_bytes: 0, status: "done", output: "done", output_bytes: 4}});
    return final;
  });
  store.configure(true, true, true); await flush();
  await vi.advanceTimersByTimeAsync(10000);
  expect(store.current().retainedCount).toBeLessThanOrEqual(500);
  expect(store.current().items.some(item => item.id === "400")).toBe(false);
  expect(store.current().items[0].id).toBe("500");
  expect(store.current().items.at(-1)?.id).toBe("993");
  const ids = store.current().items.map(item => Number(item.id));
  expect(ids.slice(1).flatMap((id, index) => id === ids[index] + 1 ? [] : [[ids[index], id]])).toEqual([]);
  await store.older();
  expect(store.current().items.find(item => item.id === "400")?.tool).toMatchObject({name: "shell", input: "long command", status: "done", output: "done"});
});

it.each([false, true])("preserves a null start cursor after a live page, append=%s", async append => {
  vi.useFakeTimers(); let reads = 0;
  const read = vi.fn(async (): Promise<ConversationPage> => reads++ === 0 ? page(0, 1) : {...page(1, append ? 1 : 0), older: "c:1"});
  store = new WorkerConversation(read); store.configure(true, true, true); await flush();
  expect(store.current().older).toBeNull();
  await vi.advanceTimersByTimeAsync(2000);
  expect(store.current().items[0].id).toBe("0");
  expect(store.current().older).toBeNull();
  await store.fillOlder(); await store.older();
  expect(read).toHaveBeenCalledTimes(2);
});
it("the 101st held result evicts exactly the oldest result", async () => {
  const result = (n: number) => ({id: `call-${n}`, kind: "tool" as const, at: null, tool: {name: "", summary: "", status: "done" as const, input: "", input_bytes: 0, output: "done", output_bytes: 4}});
  let answer: ConversationPage = {...page(100), items: Array.from({length: 100}, (_, n) => result(n))};
  store = new WorkerConversation(async () => answer); store.configure(false, true, true); await flush();
  answer = {...page(0, 1), items: [result(100)]}; await store.older();
  const call = (n: number) => ({...result(n), tool: {name: "shell", summary: "run", status: "running" as const, input: "run", input_bytes: 3, output: "", output_bytes: 0}});
  answer = {...page(0, 2), items: [call(0), call(1)]}; await store.latest();
  expect(store.current().items[0].tool?.status).toBe("running");
  expect(store.current().items[1].tool?.status).toBe("done");
});

it("reads after the settled cursor when a send completes during a live read", async () => {
  vi.useFakeTimers();
  let finishLive!: (value: ConversationPage) => void;
  const read = vi.fn(async (_query: {before?: string; after?: string}) => page(0))
    .mockImplementationOnce(async () => page(0))
    .mockImplementationOnce(() => new Promise(resolve => {finishLive = resolve;}))
    .mockImplementationOnce(async () => page(101, 1));
  store = new WorkerConversation(read);
  store.configure(true, true, true);
  await flush();
  await vi.advanceTimersByTimeAsync(2000);
  await store.sent("sent");
  expect(read.mock.calls.map(([query]) => query)).toEqual([{}, {after: "c:100"}]);
  finishLive(page(100, 1));
  await flush();
  expect(read.mock.calls.at(-1)?.[0]).toEqual({after: "c:101"});
  expect(store.current().items.at(-1)?.id).toBe("101");
});

it("returns to the newest page on send from an older window", async () => {
  vi.useFakeTimers();
  const read = vi.fn(async (_query: {before?: string; after?: string}) => page(200))
    .mockImplementationOnce(async () => page(0))
    .mockImplementationOnce(async () => page(100))
    .mockImplementationOnce(async () => page(200));
  store = new WorkerConversation(read);
  store.configure(true, true, true);
  await flush();
  store.setAtBottom(false);
  await vi.advanceTimersByTimeAsync(2000);
  expect(store.current().jumped).toBe(true);
  await store.sent("sent");
  expect(read.mock.calls.at(-1)?.[0]).toEqual({});
  expect(store.current().jumped).toBe(false);
  expect(store.current().items[0].id).toBe("200");
});

it.each(["sent", "done"] as const)("reads latest when a %s outcome arrives during an older read", async outcome => {
  let finishOlder!: (value: ConversationPage) => void;
  const read = vi.fn(async (_query: {before?: string; after?: string}, _signal: AbortSignal) => page(1100))
    .mockResolvedValueOnce(page(500))
    .mockResolvedValueOnce(page(400))
    .mockResolvedValueOnce(page(300))
    .mockResolvedValueOnce(page(200))
    .mockResolvedValueOnce(page(100))
    .mockImplementationOnce(() => new Promise(resolve => {finishOlder = resolve;}));
  store = new WorkerConversation(read);
  store.configure(false, true, true);
  await flush();
  for (let i = 0; i < 4; i++) await store.older();
  expect(store.current().items).toHaveLength(500);
  expect(store.current().jumped).toBe(false);
  const older = store.older();
  const [query, signal] = read.mock.calls.at(-1)!;
  expect(query).toEqual({before: "c:100"});

  await store.sent(outcome);
  finishOlder(page(0));
  await older;

  expect(read.mock.calls.at(-1)?.[0]).toEqual({});
  expect(signal.aborted).toBe(true);
  expect(store.current().jumped).toBe(false);
  expect(store.current().items.map(item => item.id)).toEqual(page(1100).items.map(item => item.id));
});
