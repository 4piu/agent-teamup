// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {RoomInstructionsSettings} from "./room-instructions-ui";
import {RoomInstructionsStore} from "./room-instructions";
import {HTTPError, TransportResponseLostError, type RoomTransport} from "./transport";
import type {RoomInstructions, RoomSnapshot} from "./types";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
let host: HTMLDivElement, root: Root;
const policy = (revision=1,text="Original"): RoomInstructions => ({room_id:"p",revision,text,author_role:"operator",author_member_id:null,updated_at:"2026-10-29T07:00:00Z"});
beforeEach(()=>{host=document.createElement("div");document.body.append(host);root=createRoot(host);});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.useRealTimers();});
async function edit(value: string) {
  const input=host.querySelector("textarea")!;
  await act(async()=>{Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value")!.set!.call(input,value);input.dispatchEvent(new Event("input",{bubbles:true}));});
}
async function click(text: string) {const button=[...host.querySelectorAll("button")].find(b=>b.textContent===text);expect(button).toBeTruthy();await act(async()=>button!.click());}
async function setup() {
  let current=policy();
  const fetchJSON=vi.fn(async()=>current);
  const store=new RoomInstructionsStore({fetchJSON} as unknown as RoomTransport);
  store.accept(current);
  await act(async()=>root.render(<RoomInstructionsSettings store={store} snapshot={{caller:{role:"operator"}} as RoomSnapshot}/>));
  return {store,fetchJSON,set:(value:RoomInstructions)=>{current=value;}};
}
it("R-5 shows the revision and a delayed save is read-only with Saving, then Saved for 3s", async()=>{
  vi.useFakeTimers();const {fetchJSON,set}=await setup();expect(host.textContent).toContain("Revision 1");
  await edit("Draft");let finish!:(value:RoomInstructions)=>void;
  fetchJSON.mockImplementationOnce(()=>new Promise(resolve=>{finish=resolve;}));
  await click("Save");expect(host.querySelector("textarea")!.readOnly).toBe(true);expect(host.textContent).toContain("Saving…");
  set(policy(2,"Draft"));await act(async()=>finish(policy(2,"Draft")));
  expect(host.textContent).toContain("Saved");await act(async()=>vi.advanceTimersByTime(3000));expect(host.textContent).not.toContain("Saved");
});
it("R-4/R-5 conflict preserves text until its Reload replaces the draft with current text", async()=>{
  const {fetchJSON,set,store}=await setup();await edit("My edit");set(policy(2,"Elsewhere"));
  fetchJSON.mockRejectedValueOnce(new HTTPError(409,{error:{code:"revision_conflict"}}));await click("Save");
  expect(host.querySelector("textarea")!.value).toBe("My edit");expect(host.textContent).toContain("Changed elsewhere. Your edit is kept. Reload to see the new value.");
  expect(host.textContent).not.toContain("Keep mine");expect(host.textContent).not.toContain("Use theirs");
  const count=fetchJSON.mock.calls.length;await click("Reload");expect(fetchJSON.mock.calls.length).toBe(count+1);
  expect(host.querySelector("textarea")!.value).toBe("Elsewhere");expect(store.current().value?.revision).toBe(2);
});

it.each([new TransportResponseLostError(),new HTTPError(500)])("IBF X-2 retries the frozen instruction save without a speculative read: %s",async(cause)=>{
 const {fetchJSON}=await setup();await edit("My edit");
 fetchJSON.mockRejectedValueOnce(cause);await click("Save");
 expect(host.textContent).not.toContain("Save outcome is unknown");
 expect(host.querySelector("textarea")!.value).toBe("My edit");
 const before=fetchJSON.mock.calls.length;
 fetchJSON.mockRejectedValueOnce(new HTTPError(409,{error:{code:"revision_conflict"}}));
 await click("Retry");
 const writes=fetchJSON.mock.calls.slice(before-1).filter(call=>(call as unknown[])[1]);
 expect(writes).toHaveLength(2);expect(writes[0]).toEqual(writes[1]);
 expect(host.textContent).toContain("Changed elsewhere. Your edit is kept. Reload to see the new value.");
});
it("IBF X-2 owner refusal preserves the draft with exact text and no Retry",async()=>{
 const {fetchJSON}=await setup();await edit("My edit");fetchJSON.mockRejectedValueOnce(new HTTPError(403));await click("Save");
 expect(host.textContent).toContain("Only the room's owner can change instructions.");
 expect([...host.querySelectorAll("button")].some(b=>b.textContent==="Retry")).toBe(false);
});

it("IBF X-2 a live confirmation after a lost answer still retries the frozen save until 409",async()=>{
 const {fetchJSON,store}=await setup();await edit("Sent draft");fetchJSON.mockRejectedValueOnce(new TransportResponseLostError());await click("Save");
 await act(async()=>store.accept(policy(2,"Sent draft")));
 expect([...host.querySelectorAll("button")].some(button=>button.textContent==="Retry")).toBe(true);
 fetchJSON.mockRejectedValueOnce(new HTTPError(409,{error:{code:"revision_conflict"}}));await click("Retry");
 expect(host.textContent).toContain("Changed elsewhere. Your edit is kept. Reload to see the new value.");
});

it("IBF F-1 retries the valid frozen request despite an invalid edited draft",async()=>{
 const {fetchJSON}=await setup();await edit("Frozen valid draft");
 fetchJSON.mockRejectedValueOnce(new TransportResponseLostError());await click("Save");
 const original=fetchJSON.mock.calls.at(-1);
 const draft="x".repeat(65_537);await edit(draft);
 const before=fetchJSON.mock.calls.length;
 fetchJSON.mockRejectedValueOnce(new HTTPError(500));await click("Retry");
 expect(fetchJSON.mock.calls).toHaveLength(before+1);
 expect(fetchJSON.mock.calls.at(-1)).toEqual(original);
 expect(JSON.parse(((original as unknown[])[1] as RequestInit).body as string)).toEqual({expected_revision:1,text:"Frozen valid draft"});
 expect(host.querySelector("textarea")!.value).toBe(draft);
 expect([...host.querySelectorAll("button")].some(button=>button.textContent==="Retry")).toBe(true);
});
