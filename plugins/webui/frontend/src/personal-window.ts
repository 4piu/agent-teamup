import {useEffect, useRef, useState} from "react";
import {failureText} from "./failure";
import {messageWindowLimit, readBound, type RoomController} from "./state";
import type {Message, MessagePage, RoomSnapshot} from "./types";

export interface PersonalWindow {messages:Message[];next?:number;hasMore:boolean}

/** PS-7: stop at an overlap or two pages; an unbridged gap replaces the view. */
export async function readPersonalChanges(read:(before:number)=>Promise<MessagePage>, before:number, loaded:Message[]):Promise<MessagePage & {reachedLoaded:boolean}> {
  const known = new Set(loaded.map(m=>m.id));
  const messages:Message[]=[];
  let cursor=before;
  let pages=0;
  for (;;) {
    const page=await read(cursor);
    pages++;
    messages.push(...page.messages);
    const reachedLoaded=page.messages.some(m=>known.has(m.id));
    const next=page.next_at_or_before_sequence;
    if (page.has_more && (next == null || next>=cursor || page.messages.some(m=>m.accepted_sequence<=next))) throw new Error("Teamup returned an invalid message cursor.");
    if (!page.has_more || reachedLoaded || pages===2) return {...page,messages,reachedLoaded};
    cursor=next!;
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

/** Ordinary snapshots update metadata only; stream recovery explicitly invalidates the list. */
export function usePersonalWindow(snapshot:RoomSnapshot,feed:number|undefined,head:number|undefined,controller:RoomController,kind:"involving"|"mentions",refresh?:number) {
  const [results,setResults]=useState<PersonalWindow>(),[busy,setBusy]=useState(false),[error,setError]=useState<string>();
  const current=useRef<PersonalWindow>(undefined),serial=useRef(0),reading=useRef(false),dirty=useRef(false);
  const latest=useRef({snapshot,head});latest.current={snapshot,head};
  const scope=useRef(Symbol(kind));
  const runRef=useRef<(mode:"new"|"older"|"refresh")=>Promise<void>>(undefined);
  const run=async(mode:"new"|"older"|"refresh")=>{
    const member=latest.current.snapshot.caller.member_id;if(!member)return;
    if(reading.current && mode!=="refresh"){if(mode==="new")dirty.current=true;return;}
    const base=current.current;
    if(mode==="older"&&(!base?.hasMore||base.next===undefined))return;
    const request=++serial.current;reading.current=true;setBusy(true);setError(undefined);
    try {
      const read=(before:number)=>{
        if(request!==serial.current)throw new Error("Message refresh was superseded.");
        return kind==="involving"?controller.involvingMessages(member,before):controller.mentionedMessages(member,before);
      };
      const bound=readBound(latest.current.snapshot,latest.current.head);
      const delta=mode!=="older"&&base ? await readPersonalChanges(read,bound,base.messages) : undefined;
      const page=delta??await read(mode==="older"?base!.next!:bound);
      if(request!==serial.current)return;
      const direction=mode==="older"?"older":delta?.reachedLoaded?"new":"replace";
      const next=mergePersonalWindow(base?.messages??[],page.messages,direction);
      // An incremental page's cursor belongs to the overlap, not to the retained oldest page.
      const retainedCursor=direction==="new"&&base;
      const result={...next,hasMore:next.hasMore || (retainedCursor?base.hasMore:page.has_more),
        next:next.hasMore?next.next:retainedCursor?base.next:page.next_at_or_before_sequence??undefined};
      current.current=result;setResults(result);
      controller.retainMessageWindow(scope.current,result.messages);
    } catch(cause){if(request===serial.current)setError(failureText(cause));}
    finally {if(request===serial.current){reading.current=false;setBusy(false);if(dirty.current){dirty.current=false;void runRef.current?.("new");}}}
  };
  runRef.current=run;
  const previousFeed=useRef(feed),timer=useRef<ReturnType<typeof setTimeout>>(undefined);
  const previousRefresh=useRef(refresh);
  useEffect(()=>{
    previousFeed.current=feed;previousRefresh.current=refresh;dirty.current=false;
    if(timer.current!==undefined){clearTimeout(timer.current);timer.current=undefined;}
    current.current=undefined;setResults(undefined);
    void runRef.current?.("refresh");
    return()=>{serial.current++;reading.current=false;};
  },[controller,kind,snapshot.caller.member_id]);
  useEffect(()=>{
    if(previousRefresh.current===refresh)return;
    previousRefresh.current=refresh;previousFeed.current=feed;dirty.current=false;
    if(timer.current!==undefined){clearTimeout(timer.current);timer.current=undefined;}
    void runRef.current?.("refresh");
  },[refresh]);
  useEffect(()=>{
    if(previousFeed.current===feed)return;
    previousFeed.current=feed;
    if(timer.current===undefined)timer.current=setTimeout(()=>{timer.current=undefined;void runRef.current?.("new");},1000);
  },[feed]);
  useEffect(()=>()=>{if(timer.current!==undefined)clearTimeout(timer.current);serial.current++;controller.releaseMessageWindow(scope.current);},[controller]);
  return {results,busy,error,run:(older:boolean)=>run(older?"older":"refresh")};
}
