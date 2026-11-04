import {useEffect, useRef, useState} from "react";
import {failureText} from "./failure";
import {messageWindowLimit, readBound, type RoomController} from "./state";
import type {Message, MessagePage, RoomSnapshot} from "./types";

export interface PersonalWindow {messages:Message[];next?:number;hasMore:boolean}

/** Incremental invalidation stops at the first overlap, irrespective of how many older pages are open. */
export async function readPersonalChanges(read:(before:number)=>Promise<MessagePage>, before:number, loaded:Message[]):Promise<MessagePage> {
  const known = new Set(loaded.map(m=>m.id));
  const messages:Message[]=[];
  let cursor=before;
  for (;;) {
    const page=await read(cursor);
    messages.push(...page.messages);
    if (!page.has_more || page.messages.some(m=>known.has(m.id)) || messages.length>=messageWindowLimit) return {...page,messages};
    const next=page.next_at_or_before_sequence;
    if (next == null || next>=cursor) throw new Error("Teamup returned an invalid message cursor.");
    cursor=next;
  }
}

/** New arrivals evict the oldest; deliberate older paging keeps the page the reader requested. */
export function mergePersonalWindow(base:Message[], found:Message[], direction:"new"|"older"|"replace"):PersonalWindow {
  const byID=new Map((direction === "replace" ? [] : base).map(m=>[m.id,m]));
  for (const message of found) byID.set(message.id,message);
  const all=[...byID.values()].sort((a,b)=>b.accepted_sequence-a.accepted_sequence);
  const messages=direction === "older" ? all.slice(-messageWindowLimit) : all.slice(0,messageWindowLimit);
  return {messages,hasMore:all.length>messages.length && direction!=="older",next:messages.at(-1) ? messages.at(-1)!.accepted_sequence-1 : undefined};
}

export async function readInvolvingRange(read:(before:number)=>Promise<MessagePage>,before:number,floor?:number):Promise<MessagePage> {
  let page=await read(before);
  const messages=[...page.messages];
  let oldest=page.messages[0]?.accepted_sequence;
  while (floor!==undefined && page.has_more && page.next_at_or_before_sequence!=null && oldest!==undefined && oldest>floor && messages.length<messageWindowLimit) {
    const cursor=page.next_at_or_before_sequence;
    if (cursor>=oldest) throw new Error("Teamup returned an invalid message cursor.");
    page=await read(cursor);messages.push(...page.messages);oldest=page.messages[0]?.accepted_sequence;
  }
  const kept=floor===undefined?messages:messages.filter(m=>m.accepted_sequence>=floor);
  return kept.length===messages.length ? {...page,messages:kept} : {messages:kept,has_more:true,next_at_or_before_sequence:floor!-1};
}

/** One lifecycle for both personal lists: immediate snapshot refresh, one-second announcement coalescing, bounded ownership. */
export function usePersonalWindow(snapshot:RoomSnapshot,feed:number|undefined,head:number|undefined,controller:RoomController,kind:"involving"|"mentions") {
  const [results,setResults]=useState<PersonalWindow>(),[busy,setBusy]=useState(false),[error,setError]=useState<string>();
  const current=useRef<PersonalWindow>(undefined),serial=useRef(0),reading=useRef(false),dirty=useRef(false);
  const latest=useRef({snapshot,head});latest.current={snapshot,head};
  const scope=useRef(Symbol(kind));
  const runRef=useRef<(mode:"new"|"older"|"replace")=>Promise<void>>(undefined);
  const run=async(mode:"new"|"older"|"replace")=>{
    const member=latest.current.snapshot.caller.member_id;if(!member)return;
    if(reading.current && mode!=="replace"){if(mode==="new")dirty.current=true;return;}
    const base=current.current;
    if(mode==="older"&&(!base?.hasMore||base.next===undefined))return;
    const request=++serial.current;reading.current=true;setBusy(true);setError(undefined);
    try {
      const read=(before:number)=>{
        if(request!==serial.current)throw new Error("Message refresh was superseded.");
        return kind==="involving"?controller.involvingMessages(member,before):controller.mentionedMessages(member,before);
      };
      const bound=readBound(latest.current.snapshot,latest.current.head);
      const page=mode==="new"&&base ? await readPersonalChanges(read,bound,base.messages)
        : await readInvolvingRange(read,mode==="older"?base!.next!:bound,mode==="replace"?base?.messages.at(-1)?.accepted_sequence:undefined);
      if(request!==serial.current)return;
      const next=mergePersonalWindow(base?.messages??[],page.messages,mode);
      // An incremental page's cursor belongs to the overlap, not to the retained oldest page.
      const retainedCursor=mode==="new"&&base;
      const result={...next,hasMore:next.hasMore || (retainedCursor?base.hasMore:page.has_more),
        next:next.hasMore?next.next:retainedCursor?base.next:page.next_at_or_before_sequence??undefined};
      current.current=result;setResults(result);
      controller.retainMessageWindow(scope.current,result.messages);
    } catch(cause){if(request===serial.current)setError(failureText(cause));}
    finally {if(request===serial.current){reading.current=false;setBusy(false);if(dirty.current){dirty.current=false;void runRef.current?.("new");}}}
  };
  runRef.current=run;
  const previousFeed=useRef(feed),timer=useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(()=>{
    previousFeed.current=feed;dirty.current=false;
    if(timer.current!==undefined){clearTimeout(timer.current);timer.current=undefined;}
    void runRef.current?.("replace");
    return()=>{serial.current++;reading.current=false;};
  },[snapshot,controller,kind,snapshot.caller.member_id]);
  useEffect(()=>{
    if(previousFeed.current===feed)return;
    previousFeed.current=feed;
    if(timer.current===undefined)timer.current=setTimeout(()=>{timer.current=undefined;void runRef.current?.("new");},1000);
  },[feed]);
  useEffect(()=>()=>{if(timer.current!==undefined)clearTimeout(timer.current);serial.current++;controller.releaseMessageWindow(scope.current);},[controller]);
  return {results,busy,error,run:(older:boolean)=>run(older?"older":"replace")};
}
