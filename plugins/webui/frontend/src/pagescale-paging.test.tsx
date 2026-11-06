// @vitest-environment jsdom
import {act,useRef} from "react";
import {createRoot,type Root} from "react-dom/client";
import {afterEach,beforeEach,expect,it,vi} from "vitest";
import {usePersonalWindow} from "./personal-window";
import {useHistoryAutoload} from "./history-autoload";
import type {RoomController} from "./state";
import type {Message,MessagePage,RoomSnapshot} from "./types";
let host:HTMLDivElement,root:Root;
beforeEach(()=>{vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",true);host=document.createElement("div");document.body.append(host);root=createRoot(host);});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.useRealTimers();vi.unstubAllGlobals();});
const message=(n:number):Message=>({id:`m${n}`,accepted_sequence:n,channel_id:"c",sender_member_id:"s",recipient_member_ids:[],content:{format:"text/plain",text:String(n)},priority:"normal",created_at:"2026-11-04T00:00:00Z"});
const page=(before:number):MessagePage=>({messages:Array.from({length:Math.min(before,20)},(_,i)=>message(Math.max(1,before-19)+i)),has_more:before>20,next_at_or_before_sequence:Math.max(0,before-20)});

it.each(["involving","mentions"] as const)("PAGESCALE %s keeps older pages and serves a one-second burst with only the newest page",async kind=>{
  vi.useFakeTimers();
  const snapshot={through_sequence:60,caller:{member_id:"self"}} as RoomSnapshot;
  const read=vi.fn(async(_id:string,before:number)=>page(before));
  const controller={involvingMessages:read,mentionedMessages:read,retainMessageWindow:vi.fn(),releaseMessageWindow:vi.fn()} as unknown as RoomController;
  function View({feed,head}:{feed:number;head:number}){
    const {results,run}=usePersonalWindow(snapshot,feed,head,controller,kind);
    return <><button onClick={()=>void run(true)}>Older</button><ol>{results?.messages.map(m=><li key={m.id}>{m.id}</li>)}</ol></>;
  }
  const render=(feed:number,head:number)=>act(async()=>root.render(<View feed={feed} head={head}/>));
  await render(0,60);await act(async()=>host.querySelector("button")!.click());await act(async()=>host.querySelector("button")!.click());
  expect(host.querySelectorAll("li")).toHaveLength(60);expect(read.mock.calls.map(c=>c[1])).toEqual([60,40,20]);
  await render(1,61);await render(2,62);
  await act(async()=>{vi.advanceTimersByTime(999);});expect(read).toHaveBeenCalledTimes(3);
  await act(async()=>{vi.advanceTimersByTime(1);});
  expect(read.mock.calls.map(c=>c[1])).toEqual([60,40,20,62]);expect(host.querySelectorAll("li")).toHaveLength(62);
  expect(host.querySelector("li")!.textContent).toBe("m62");expect(host.querySelector("li:last-child")!.textContent).toBe("m1");
});

it("READSCROLL R-8 a person's scroll within one scroller height of an end loads that end; a programmatic scroll never does",async()=>{
  const loadNewer=vi.fn(),loadOlder=vi.fn();
  const controller={current:()=>({selectedChannelID:"c"}),loadNewer,loadOlder} as unknown as RoomController;
  function View(){const ref=useRef<HTMLElement|null>(null),auto=useHistoryAutoload(ref,controller,true,"c");return <section ref={ref} onScroll={auto.onScroll}/>;}
  await act(async()=>root.render(<View/>));
  const element=host.querySelector("section")!;
  Object.defineProperties(element,{scrollHeight:{value:2000},clientHeight:{value:400}});
  const scroll=async(top:number)=>act(async()=>{element.scrollTop=top;element.dispatchEvent(new Event("scroll"));});
  await scroll(1000);
  // No gesture: a programmatic scroll into range loads nothing.
  await scroll(1500);expect(loadNewer).not.toHaveBeenCalled();
  await scroll(1000);
  // Out of range: 600 px from the end is beyond one scroller height.
  element.dispatchEvent(new WheelEvent("wheel",{deltaY:50}));await scroll(1050);expect(loadNewer).not.toHaveBeenCalled();
  // Within 400 px of the end: one page, and a further scroll toward it may ask for the next.
  await scroll(1300);expect(loadNewer).toHaveBeenCalledOnce();
  await scroll(1350);expect(loadNewer).toHaveBeenCalledTimes(2);
  element.dispatchEvent(new Event("scrollend"));await scroll(1500);expect(loadNewer).toHaveBeenCalledTimes(2);
  // The older end is loaded the same way, within one height of the top.
  await scroll(800);
  element.dispatchEvent(new WheelEvent("wheel",{deltaY:-50}));await scroll(700);expect(loadOlder).not.toHaveBeenCalled();
  await scroll(350);expect(loadOlder).toHaveBeenCalledOnce();
});


it.each(["involving","mentions"] as const)("PS-7 %s reconnect catches up in two pages and replaces an unbridged gap",async kind=>{
  const snapshot={through_sequence:160,caller:{member_id:"self"}} as RoomSnapshot;
  const read=vi.fn(async(_id:string,before:number)=>page(before));
  const controller={involvingMessages:read,mentionedMessages:read,retainMessageWindow:vi.fn(),releaseMessageWindow:vi.fn()} as unknown as RoomController;
  function View({refresh,head}:{refresh:number;head:number}){
    const {results,run}=usePersonalWindow(snapshot,0,head,controller,kind,refresh);
    return <><button onClick={()=>void run(true)}>Older</button><ol>{results?.messages.map(m=><li key={m.id}>{m.id}</li>)}</ol></>;
  }
  await act(async()=>root.render(<View refresh={1} head={160}/>));
  for(let i=0;i<3;i++)await act(async()=>host.querySelector("button")!.click());
  expect(host.querySelectorAll("li")).toHaveLength(80);read.mockClear();
  await act(async()=>root.render(<View refresh={2} head={400}/>));
  expect(read.mock.calls.map(call=>call[1])).toEqual([400,380]);
  expect(host.querySelectorAll("li")).toHaveLength(40);
  expect(host.querySelector("li:last-child")!.textContent).toBe("m361");
  await act(async()=>host.querySelector("button")!.click());
  expect(read.mock.calls.at(-1)?.[1]).toBe(360);
  expect(host.querySelectorAll("li")).toHaveLength(60);
});
