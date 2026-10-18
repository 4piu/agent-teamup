import {forwardRef, memo, useCallback, useLayoutEffect, useMemo, useRef, useState} from "react";
import {createPortal} from "react-dom";
import type {Channel, Member, Mention, Message} from "./types";
import type {RoomController} from "./state";
import {renderMarkdown} from "./markdown";
import {MemberCardPopover} from "./member-card";

export interface DraftMention {start:number;length:number;kind:"member"|"channel";id:string}
export const pointLength = (text:string) => Array.from(text).length;
export function pointToUTF16(text:string, point:number):number { return Array.from(text).slice(0, point).join("").length; }
export function utf16ToPoint(text:string, index:number):number { return Array.from(text.slice(0,index)).length; }
export function mentionTrigger(text:string, caretUTF16:number): {start:number;kind:"member"|"channel";query:string}|undefined {
  const before=text.slice(0,caretUTF16), match=/(^|[\s([{])([@#])([^\s@#()[\]{}]*)$/u.exec(before);
  if(!match)return; const trigger=before.length-(match[2]+match[3]).length;
  return {start:utf16ToPoint(text,trigger),kind:match[2]==="@"?"member":"channel",query:match[3]};
}
const fold=(value:string)=>value.normalize("NFD").replace(/\p{M}/gu,"").toLocaleLowerCase();
export function filterMentions<T extends {name:string}>(items:T[], query:string):T[]{const q=fold(query);return items.filter(x=>fold(x.name).includes(q));}
export function insertMention(text:string, trigger:{start:number;kind:"member"|"channel";query:string}, item:{id:string;name:string}):{text:string;caret:number;mention:DraftMention}{
  const points=Array.from(text), inserted=`${trigger.kind==="member"?"@":"#"}${item.name}`;
  const end=trigger.start+1+pointLength(trigger.query), next=[...points.slice(0,trigger.start),...Array.from(inserted+" "),...points.slice(end)].join("");
  return {text:next,caret:pointToUTF16(next,trigger.start+pointLength(inserted)+1),mention:{start:trigger.start,length:pointLength(inserted),kind:trigger.kind,id:item.id}};
}
export function mentionsAfterEdit(oldText:string,nextText:string,oldStartUTF16:number,oldEndUTF16:number,inserted:string,mentions:DraftMention[]):DraftMention[]{
  const start=utf16ToPoint(oldText,oldStartUTF16), end=utf16ToPoint(oldText,oldEndUTF16), delta=pointLength(inserted)-(end-start);
  return mentions.flatMap(m=>{const mEnd=m.start+m.length;if(end<=m.start)return [{...m,start:m.start+delta}];if(start>=mEnd)return [m];return [];});
}
export function reconcileMentions(oldText:string,nextText:string,mentions:DraftMention[]):DraftMention[]{let start=0;while(start<oldText.length&&start<nextText.length&&oldText[start]===nextText[start])start++;let oldEnd=oldText.length,nextEnd=nextText.length;while(oldEnd>start&&nextEnd>start&&oldText[oldEnd-1]===nextText[nextEnd-1]){oldEnd--;nextEnd--;}return mentionsAfterEdit(oldText,nextText,start,oldEnd,nextText.slice(start,nextEnd),mentions);}
export function sortedMentions(text:string, mentions:DraftMention[]):DraftMention[]{return mentions.filter(m=>{const span=Array.from(text).slice(m.start,m.start+m.length).join("");return span.startsWith(m.kind==="member"?"@":"#");}).sort((a,b)=>a.start-b.start);}
export function mergeMentionMessage(old:Message|undefined,next:Message):Message{return old?.mentions?.length&&!next.mentions?.length?{...next,mentions:old.mentions}:next;}

export function MentionText({message,members,channels,selfID,controller,onChannel}:{message:Message;members:Map<string,Member>;channels:Channel[];selfID?:string;controller?:RoomController;onChannel?:(id:string)=>void}){
  const spans=useMemo(()=>validSpans(message),[message]); if(!spans.length)return <>{message.content.text}</>;
  const points=Array.from(message.content.text), out:React.ReactNode[]=[];let at=0;
  for(const mention of spans){out.push(points.slice(at,mention.start).join(""));out.push(<MentionChip key={`${mention.start}-${mention.id}`} mention={mention} stored={points.slice(mention.start,mention.start+mention.length).join("")} members={members} channels={channels} selfID={selfID} controller={controller} onChannel={onChannel}/>);at=mention.start+mention.length;}
  out.push(points.slice(at).join(""));return <>{out}</>;
}
export function validSpans(message:Message):Mention[]{const size=pointLength(message.content.text);let end=0;return [...(message.mentions??[])].sort((a,b)=>a.start-b.start).filter(m=>Number.isInteger(m.start)&&Number.isInteger(m.length)&&m.start>=end&&m.length>0&&m.start+m.length<=size&&(end=m.start+m.length)>0);}
function MentionChip({mention,stored,members,channels,selfID,controller,onChannel}:{mention:Mention;stored:string;members:Map<string,Member>;channels:Channel[];selfID?:string;controller?:RoomController;onChannel?:(id:string)=>void}){
  const [card,setCard]=useState<Member|"loading"|"failed">();const [open,setOpen]=useState(false);const request=useRef<Promise<Member>|undefined>(undefined);const anchor=useRef<HTMLButtonElement>(null);const member=members.get(mention.id),channel=channels.find(c=>c.id===mention.id);
  if(mention.kind==="channel"&&mention.state==="deleted")return <>{stored}</>;
  const label=mention.kind==="member"?`@${member?.display_name??mention.name??stored.replace(/^@/,"")}`:`#${channel?.name??mention.name??stored.replace(/^#/,"")}`;
  const state=mention.kind==="member"?(member?.membership??mention.state):(channel?.status??mention.state);const inactive=state!=="active";
  const activate=async()=>{if(mention.kind==="channel"){onChannel?.(mention.id);return;}if(member){setCard(member);setOpen(true);return;}if(typeof card==="object"){setOpen(true);return;}if(mention.state==="dismissed"&&controller){if(request.current)return;setCard("loading");const reading=controller.member(mention.id);request.current=reading;try{const loaded=await reading;setCard(loaded);setOpen(true);}catch{setCard("failed");setOpen(true);}finally{request.current=undefined;}}};
  const retry=()=>{setCard(undefined);setOpen(false);queueMicrotask(()=>void activate());};
  const closeCard=useCallback(()=>setOpen(false),[]);
  const accessible=mention.kind==="member"?`Member ${label.slice(1)}`:`Channel ${label}`;
  return <span className="mention-anchor"><button ref={anchor} type="button" className="mention-chip" data-self={mention.kind==="member"&&mention.id===selfID||undefined} data-inactive={inactive||undefined} aria-label={`${accessible}${inactive?`, ${state}`:""}`} aria-haspopup={mention.kind==="member"||undefined} aria-expanded={mention.kind==="member"?open:undefined} onClick={()=>void activate()}>{label}</button>
    {typeof card==="object"&&controller&&<MemberCardPopover member={card} controller={controller} anchor={anchor} open={open} onClose={closeCard}/>}
    {open&&(card==="loading"||card==="failed")&&<span className="mention-card" role="status">{card==="loading"?"Loading…":<><strong>{mention.name??"Former member"}</strong><small>Former member</small><span>Couldn’t load member.</span><button type="button" onClick={retry}>Retry</button></>}</span>}
  </span>;
}

export interface MentionContext {members:Map<string,Member>;channels:Channel[];selfID?:string;controller?:RoomController;onChannel?:(id:string)=>void}

export function mentionMarkdownPlan(message:Message):{html:string;spans:Mention[];stored:string[]}{const spans=validSpans(message),points=Array.from(message.content.text);let at=0,source="";const marks:string[]=[];for(const [index,mention] of spans.entries()){let mark=`\uE000teamupmention${index}\uE001`;while(message.content.text.includes(mark))mark=`\uE000${mark}\uE001`;marks.push(mark);source+=points.slice(at,mention.start).join("")+mark;at=mention.start+mention.length;}source+=points.slice(at).join("");let html=renderMarkdown(source);marks.forEach((mark,index)=>{html=html.split(mark).join(`<span data-mention-slot="${index}"></span>`);});return{html,spans,stored:spans.map(m=>points.slice(m.start,m.start+m.length).join(""))};}

const MarkdownIsland=memo(forwardRef<HTMLDivElement,{html:string;className:string;onClick:(event:React.MouseEvent<HTMLDivElement>)=>void}>(function MarkdownIsland({html,className,onClick},ref){return <div ref={ref} className={className} onClick={onClick} dangerouslySetInnerHTML={{__html:html}}/>;}));

/** Full Markdown with opaque annotated spans replaced by live React chips. */
export function MentionMarkdown({message,className="markdown-body",...context}:{message:Message;className?:string}&MentionContext){
  const plan=useMemo(()=>mentionMarkdownPlan(message),[message]);const spans=plan.spans;
  const root=useRef<HTMLDivElement>(null);const [slots,setSlots]=useState<Element[]>([]);
  useLayoutEffect(()=>setSlots(root.current?[...root.current.querySelectorAll("[data-mention-slot]")]:[]),[plan.html]);
  const copyCode=useCallback(async(event:React.MouseEvent<HTMLDivElement>)=>{const button=(event.target as Element).closest<HTMLButtonElement>("button.code-copy");if(!button)return;const snippet=button.closest(".code-snippet"),code=snippet?.querySelector("pre > code"),status=snippet?.querySelector(".code-copy-status");if(!code||!status)return;try{await navigator.clipboard.writeText(code.textContent??"");status.textContent="Code copied.";}catch{status.textContent="Copy failed.";}},[]);
  return <><MarkdownIsland ref={root} className={className} onClick={copyCode} html={plan.html}/>{slots.map((slot,index)=>createPortal(<MentionChip key={index} mention={spans[index]} stored={plan.stored[index]} {...context}/>,slot))}</>;
}

/** Compact body projection used by cross-channel rows and reply quotes. */
export function MentionPreview({message,limit=200,...context}:{message:Message;limit?:number}&MentionContext){const points=Array.from(message.content.text),cut=Math.min(points.length,limit),text=points.slice(0,cut).join("")+(points.length>cut?"…":""),mentions=validSpans(message).filter(m=>m.start+m.length<=cut);return <MentionText message={{...message,content:{...message.content,text},mentions}} {...context}/>;}
