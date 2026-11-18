import {afterEach, expect, it, vi} from "vitest";
import {WorkerConversation, conversationFailure} from "./worker-conversation";
import {HTTPError} from "./transport";
import type {ConversationPage} from "./types";
const page = (start: number, count = 100): ConversationPage => ({conversation: "c", items: Array.from({length: count}, (_, i) => ({id: String(start + i), kind: "reply", text: `reply ${start + i}`, at: null})), older: start ? `c:${start}` : null, newer: `c:${start + count}`, replaced: false});
const flush = async () => {for(let n = 0; n < 10; n++) await Promise.resolve();};
let store: WorkerConversation;
afterEach(() => {store?.dispose(); vi.useRealTimers();});
it("WV-19 merges overlap and updated tool IDs in place, bounding the window to 500", async () => {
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
it("WV-19 keeps at most 4 MiB of shown text and reloads from the retained page boundary", async () => {
  const text = "é".repeat(4096);
  vi.useFakeTimers(); let start = 0;
  store = new WorkerConversation(async () => {const result = page(start); result.items = result.items.map(item => ({...item,text})); start+=100; return result;});
  store.configure(true, true, true); await flush();
  await vi.advanceTimersByTimeAsync(12000);
  expect(store.current().items).toHaveLength(500);
  expect(store.current().items.reduce((sum,item) => sum + new TextEncoder().encode(item.text).length, 0)).toBeLessThanOrEqual(4*1024*1024);
  expect(store.current().older).toBe("c:200");
});
it("WV-20 has one read in flight, stops hidden/offline polling and makes the final idle read", async () => {
  vi.useFakeTimers(); let resolve!: (page: ConversationPage) => void;
  const read = vi.fn((_query: {before?: string; after?: string}, _signal: AbortSignal) => new Promise<ConversationPage>(accept => {resolve = accept;}));
  store = new WorkerConversation(read); store.configure(true, true, true);
  await vi.advanceTimersByTimeAsync(6000); expect(read).toHaveBeenCalledTimes(1);
  resolve(page(0)); await flush();
  await vi.advanceTimersByTimeAsync(2000); expect(read).toHaveBeenCalledTimes(2);
  expect(read.mock.calls[1]?.[0]).toEqual({after: "c:100"});
  store.configure(false, true, true); resolve(page(100)); await flush();
  expect(read).toHaveBeenCalledTimes(3); resolve(page(200)); await flush();
  await vi.advanceTimersByTimeAsync(10000); expect(read).toHaveBeenCalledTimes(3);
  store.configure(true, true, false); await vi.advanceTimersByTimeAsync(6000); expect(read).toHaveBeenCalledTimes(3);
  store.configure(true, false, true); await vi.advanceTimersByTimeAsync(6000); expect(read).toHaveBeenCalledTimes(3);
  store.configure(true, true, true); expect(read).toHaveBeenCalledTimes(4);
});
it("WV-20 replaces the prior conversation and uses its new cursors", async () => {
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
it("WV-22 keeps items on failure, alerts at three live failures, and retries the failed direction", async () => {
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
it("WV-22 displays only the named room messages; other errors use shared wording", () => {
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
