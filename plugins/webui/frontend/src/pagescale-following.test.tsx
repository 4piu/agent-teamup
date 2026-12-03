// @vitest-environment jsdom
import {answerBatch} from "./batch-fake";
import {act, useEffect, useState} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {useConversationScroll, type ConversationScroll} from "./conversation-scroll";
import {RoomController, type RoomTransport} from "./state";
import type {Message, RoomView} from "./types";

let host:HTMLDivElement, root:Root, height:number, client:number, scroll:ConversationScroll;
const message=(n:number):Message=>({id:`m${n}`,accepted_sequence:n,channel_id:"global",sender_member_id:"agent",recipient_member_ids:[],content:{format:"text/plain",text:String(n)},priority:"normal",created_at:"2026-11-04T00:00:00Z"});
beforeEach(()=>{
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",true);
  vi.stubGlobal("requestAnimationFrame",vi.fn());
  height=5093;client=643;
  vi.spyOn(HTMLElement.prototype,"scrollHeight","get").mockImplementation(()=>height);
  vi.spyOn(HTMLElement.prototype,"clientHeight","get").mockImplementation(()=>client);
  const positions=new WeakMap<HTMLElement,number>();
  Object.defineProperty(HTMLElement.prototype,"scrollTop",{configurable:true,get(){return positions.get(this)??0;},set(value:number){positions.set(this,Math.max(0,Math.min(value,height-client)));}});
  host=document.createElement("div");document.body.append(host);root=createRoot(host);
});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.restoreAllMocks();vi.unstubAllGlobals();delete (HTMLElement.prototype as unknown as {scrollTop?:number}).scrollTop;});

async function mount(){
  const controller=new RoomController({fetchJSON:async(path:string)=>await answerBatch(path,(id)=>message(Number(id.split("m").at(-1))))??message(Number(path.split("/m").at(-1))),later:vi.fn(),cancelLater:vi.fn(),now:()=>0} as unknown as RoomTransport);
  Object.assign(controller,{state:{connection:"connected",selectedChannelID:"global",messages:Array.from({length:40},(_,i)=>message(i+1)),hasMore:true,loadingOlder:false,snapshot:{caller:{member_id:"self"}}} as RoomView});
  function View(){
    const [room,setRoom]=useState(controller.current());useEffect(()=>controller.subscribe(setRoom),[]);
    scroll=useConversationScroll(room.messages,room.messageChange,"global","global","self");
    return <section ref={scroll.scrollerRef} onScroll={()=>{scroll.onScroll();const el=scroll.scrollerRef.current!;controller.setFollowingLatest(el.scrollHeight-el.scrollTop-el.clientHeight<=48);}}><ol>{room.messages.map(m=><li key={m.id} data-message-id={m.id}><article>{m.id}</article></li>)}</ol></section>;
  }
  await act(async()=>root.render(<View/>));
  return {controller,element:host.querySelector("section")!};
}

it("A-2 keeps following through a no-input layout displacement and the 300-row boundary",async()=>{
  const {controller,element}=await mount();expect(element.scrollTop).toBe(4450);
  height=5407;client=628;element.scrollTop=4711;
  await act(async()=>element.dispatchEvent(new Event("scroll")));
  expect(element.scrollHeight-element.scrollTop-element.clientHeight).toBe(0);
  const accepted=controller as unknown as {applyAccepted(generation:number,ids:string[]):Promise<void>};
  for(let n=41;n<=361;n++)await act(async()=>accepted.applyAccepted(0,[`m${n}`]));
  expect(controller.current().messages).toHaveLength(300);
  expect(controller.current().messages.at(-1)?.id).toBe("m361");
  expect(controller.current().hasNewer).toBe(false);
});

it.each([false,true])("preserves browsing when the person scrolls up (simultaneous resize=%s)",async resize=>{
  const {element}=await mount();
  if(resize){element.dispatchEvent(new WheelEvent("wheel",{deltaY:-100}));height+=314;client-=15;}
  element.scrollTop=4000;
  await act(async()=>element.dispatchEvent(new Event("scroll")));
  expect(element.scrollTop).toBe(4000);expect(scroll.atBottom).toBe(false);
});

it("keeps programmatic browsing with unchanged geometry and does not jump on a later resize",async()=>{
  const {element}=await mount();element.scrollTop=3000;
  await act(async()=>element.dispatchEvent(new Event("scroll")));
  height+=314;client-=15;
  await act(async()=>element.dispatchEvent(new Event("scroll")));
  expect(element.scrollTop).toBe(3000);expect(scroll.atBottom).toBe(false);
});

it.each(["keyboard","touch","scrollbar"] as const)("honors %s browsing while rows resize",async kind=>{
  const {element}=await mount();
  Object.defineProperty(element,"clientWidth",{value:640});
  if(kind==="keyboard")element.dispatchEvent(new KeyboardEvent("keydown",{key:"PageUp"}));
  else if(kind==="touch")element.dispatchEvent(new Event("touchmove"));
  else element.dispatchEvent(new PointerEvent("pointerdown",{button:0,clientX:650}));
  height+=314;element.scrollTop=4000;
  await act(async()=>element.dispatchEvent(new Event("scroll")));
  expect(element.scrollTop).toBe(4000);expect(scroll.atBottom).toBe(false);
});

it("retires a completed gesture before a later layout displacement",async()=>{
  const {element}=await mount();
  element.dispatchEvent(new WheelEvent("wheel",{deltaY:50}));
  element.dispatchEvent(new Event("scrollend"));
  height=5407;client=628;element.scrollTop=4711;
  await act(async()=>element.dispatchEvent(new Event("scroll")));
  expect(element.scrollTop).toBe(height-client);expect(scroll.atBottom).toBe(true);
});
