// @vitest-environment jsdom
// Revised PS-7: status snapshots do not invalidate personal histories.
import {act,useState} from "react";
import {createRoot} from "react-dom/client";
import {expect,it,vi} from "vitest";
import {AutoAway,type AwayClock} from "./human-status";
import {BrowserPreferenceStore} from "./browser-storage";
import {usePersonalWindow} from "./personal-window";
import type {RoomController} from "./state";
import type {HumanStatus,Message,RoomSnapshot} from "./types";

it.each(["involving","mentions"] as const)("A-7 default auto-away snapshot reads no retained %s pages",async kind=>{
  vi.useFakeTimers();vi.setSystemTime(0);vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT",true);
  const host=document.createElement("div");document.body.append(host);const root=createRoot(host);
  const initial={through_sequence:160,caller:{member_id:"self"}} as RoomSnapshot;
  let replace!:(snapshot:RoomSnapshot)=>void;
  const reads:number[]=[],sends:string[]=[];
  const read=async(_member:string,before:number)=>{
    reads.push(before);const top=Math.min(before,160),low=Math.max(1,top-19);
    return {messages:Array.from({length:top-low+1},(_,i)=>({id:`m${low+i}`,accepted_sequence:low+i} as Message)),has_more:low>1,next_at_or_before_sequence:low-1};
  };
  const controller={involvingMessages:read,mentionedMessages:read,retainMessageWindow(){},releaseMessageWindow(){}} as unknown as RoomController;
  function View(){const [snapshot,setSnapshot]=useState(initial);replace=setSnapshot;const {results,run}=usePersonalWindow(snapshot,0,160,controller,kind);return <><button onClick={()=>void run(true)}>Older</button><output>{results?.messages.length}</output></>;}
  const clock:AwayClock={report:async()=>{},now:Date.now,later:(fn,ms)=>setTimeout(fn,ms) as unknown as number,cancel:id=>clearTimeout(id),readActivity:()=>0,writeActivity(){}};
  const machine=new AutoAway(clock,async(state)=>{
    sends.push(state);
    // The real mock publishes a new snapshot on this PUT; this probe supplies
    // that explicit boundary rather than claiming to recreate original SSE.
    replace({...initial,through_sequence:161});
    return {state,automatic:true,updated_at:"2026-11-04T00:10:00Z"} as HumanStatus;
  });
  try {
    await act(async()=>root.render(<View/>));
    for(let i=0;i<3;i++)await act(async()=>host.querySelector("button")!.click());
    expect(host.querySelector("output")!.textContent).toBe("80");
    reads.length=0;
    const store=new BrowserPreferenceStore({projectID:"a7-probe",publicPrefix:"/a7-probe/"},()=>({getItem:()=>null,setItem(){}} as unknown as Storage));
    expect(store.read("auto-away-minutes")).toBe(10);
    machine.observe({state:"available",automatic:false,updated_at:"2026-11-04T00:00:00Z"});
    machine.configure(store.read("auto-away-minutes"));
    await act(async()=>{vi.advanceTimersByTime(599999);});expect(reads).toEqual([]);
    await act(async()=>{vi.advanceTimersByTime(1);});
    expect(sends).toEqual(["away"]);expect(reads).toEqual([]);
    expect(host.querySelector("output")!.textContent).toBe("80");
  } finally {machine.stop();await act(async()=>root.unmount());host.remove();vi.useRealTimers();vi.unstubAllGlobals();}
});
