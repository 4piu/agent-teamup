import {forwardRef, memo, useCallback, useLayoutEffect, useMemo, useRef, useState} from "react";
import {copyText} from "./copy-text";
import {excerptLead, shownExcerpt} from "./search-excerpt";
import {createPortal} from "react-dom";
import type {Channel, Member, Mention, Message} from "./types";
import type {RoomController} from "./state";
import {plainMarkdownExcerpt, renderMarkdown} from "./markdown";
import {MemberCardPopover} from "./member-card";
import {Button, usePhone} from "./ui";
import {i18n, t, useT} from "./i18n";
import {valueText} from "./words";

export interface DraftMention {start:number;length:number;kind:"member"|"channel";id:string}
export const pointLength = (text:string) => Array.from(text).length;
export function pointToUTF16(text:string, point:number):number { return Array.from(text).slice(0, point).join("").length; }
export function utf16ToPoint(text:string, index:number):number { return Array.from(text.slice(0,index)).length; }
export function mentionTrigger(text:string, caretUTF16:number): {start:number;kind:"member"|"channel";query:string}|undefined {
  const before=text.slice(0,caretUTF16), match=/(^|[\s([{])([@#])([^\s@#()[\]{}]*)$/u.exec(before);
  if(!match)return; const trigger=before.length-(match[2]+match[3]).length;
  return {start:utf16ToPoint(text,trigger),kind:match[2]==="@"?"member":"channel",query:match[3]};
}
/**
 * The chosen row after a select event. A select event also follows a key press that leaves the caret where it was, so the
 * chosen row is kept while the token being typed is the same one, and starts at the first row for a different token.
 */
export function mentionIndexAfterSelect(view:{open:boolean;token:{start:number;kind:string;query:string}|undefined;index:number}, token:{start:number;kind:string;query:string}|undefined):number{
  return view.open&&view.token&&token&&view.token.start===token.start&&view.token.kind===token.kind&&view.token.query===token.query?view.index:0;
}
/**
 * Escape closes the mention list and it stays closed until typing, or a caret move: the select event that follows Escape
 * keeps the same caret, so it must not reopen the list. Returns whether the list may open, and the caret it stays closed at.
 */
export function mentionSelect(closedAt:number|null, caret:number): {reopen:boolean; closedAt:number|null} {
  return closedAt===caret?{reopen:false,closedAt}:{reopen:true,closedAt:null};
}
const fold=(value:string)=>value.normalize("NFD").replace(/\p{M}/gu,"").toLocaleLowerCase();
export function filterMentions<T extends {name:string}>(items:T[], query:string):T[]{const q=fold(query);return items.filter(x=>fold(x.name).includes(q));}
export function insertMention(text:string, trigger:{start:number;kind:"member"|"channel";query:string}, item:{id:string;name:string}):{text:string;caret:number;mention:DraftMention}{
  const points=Array.from(text), inserted=`${trigger.kind==="member"?"@":"#"}${item.name}`;
  const end=trigger.start+1+pointLength(trigger.query), next=[...points.slice(0,trigger.start),...Array.from(inserted+" "),...points.slice(end)].join("");
  return {text:next,caret:pointToUTF16(next,trigger.start+pointLength(inserted)+1),mention:{start:trigger.start,length:pointLength(inserted),kind:trigger.kind,id:item.id}};
}
/**
 * The draft's mentions after a suggestion replaces the sign and query at `trigger` with `chosen`: a recorded mention that overlaps the
 * replaced text is dropped, ones after it move by the change in length, and the new one is recorded.
 */
export function mentionsAfterInsert(mentions:DraftMention[], trigger:{start:number;query:string}, chosen:DraftMention):DraftMention[]{
  const start=trigger.start, end=start+1+pointLength(trigger.query), delta=chosen.length+1-(end-start);
  const kept=mentions.flatMap(m=>m.start>=end?[{...m,start:m.start+delta}]:m.start+m.length<=start?[m]:[]);
  return [...kept,chosen];
}
export function mentionsAfterEdit(oldText:string,nextText:string,oldStartUTF16:number,oldEndUTF16:number,inserted:string,mentions:DraftMention[]):DraftMention[]{
  const start=utf16ToPoint(oldText,oldStartUTF16), end=utf16ToPoint(oldText,oldEndUTF16), delta=pointLength(inserted)-(end-start);
  return mentions.flatMap(m=>{const mEnd=m.start+m.length;if(end<=m.start)return [{...m,start:m.start+delta}];if(start>=mEnd)return [m];return [];});
}
export function reconcileMentions(oldText:string,nextText:string,mentions:DraftMention[]):DraftMention[]{let start=0;while(start<oldText.length&&start<nextText.length&&oldText[start]===nextText[start])start++;let oldEnd=oldText.length,nextEnd=nextText.length;while(oldEnd>start&&nextEnd>start&&oldText[oldEnd-1]===nextText[nextEnd-1]){oldEnd--;nextEnd--;}return mentionsAfterEdit(oldText,nextText,start,oldEnd,nextText.slice(start,nextEnd),mentions);}
export function sortedMentions(text:string, mentions:DraftMention[]):DraftMention[]{return mentions.filter(m=>{const span=Array.from(text).slice(m.start,m.start+m.length).join("");return span.startsWith(m.kind==="member"?"@":"#");}).sort((a,b)=>a.start-b.start);}
export function mergeMentionMessage(old:Message|undefined,next:Message):Message{return old?.mentions?.length&&!next.mentions?.length?{...next,mentions:old.mentions}:next;}

export function MentionText({message,members,channels,selfID,controller,onChannel,interactive=true}:{message:Message;members:Map<string,Member>;channels:Channel[];selfID?:string;controller?:RoomController;onChannel?:(id:string)=>void;interactive?:boolean}){
  const spans=useMemo(()=>validSpans(message),[message]); if(!spans.length)return <>{message.content.text}</>;
  const points=Array.from(message.content.text), out:React.ReactNode[]=[];let at=0;
  for(const mention of spans){const stored=points.slice(mention.start,mention.start+mention.length).join("");out.push(points.slice(at,mention.start).join(""));out.push(interactive?<MentionChip key={`${mention.start}-${mention.id}`} mention={mention} stored={stored} members={members} channels={channels} selfID={selfID} controller={controller} onChannel={onChannel}/>:<StaticMention key={`${mention.start}-${mention.id}`} mention={mention} stored={stored} members={members} channels={channels} selfID={selfID}/>);at=mention.start+mention.length;}
  out.push(points.slice(at).join(""));return <>{out}</>;
}
function StaticMention({mention,stored,members,channels,selfID}:{mention:Mention;stored:string;members:Map<string,Member>;channels:Channel[];selfID?:string}){const member=members.get(mention.id),channel=channels.find(c=>c.id===mention.id);const label=mention.kind==="member"?`@${member?.display_name??mention.name??stored.replace(/^@/,"")}`:`#${channel?.name??mention.name??stored.replace(/^#/,"")}`;const state=mention.kind==="member"?(member?.membership??mention.state):(channel?.status??mention.state),inactive=state!=="active";return <span className="mention-chip" dir="auto" data-self={mention.kind==="member"&&mention.id===selfID||undefined} data-inactive={inactive||undefined}>{label}</span>;}
export function validSpans(message:Message):Mention[]{const size=pointLength(message.content.text);let end=0;return [...(message.mentions??[])].sort((a,b)=>a.start-b.start).filter(m=>Number.isInteger(m.start)&&Number.isInteger(m.length)&&m.start>=end&&m.length>0&&m.start+m.length<=size&&(end=m.start+m.length)>0);}
export class MentionMemberLoader {
  state:Member|"loading"|"failed"|undefined; private inflight?:Promise<Member|undefined>;
  constructor(private readonly read:()=>Promise<Member>,private readonly publish:(state:MentionMemberLoader["state"])=>void=()=>undefined){}
  open(projected?:Member):Promise<Member|undefined>{if(projected){this.state=projected;this.publish(projected);return Promise.resolve(projected);}if(typeof this.state==="object")return Promise.resolve(this.state);if(this.state==="failed")return Promise.resolve(undefined);if(this.inflight)return this.inflight;this.state="loading";this.publish(this.state);const request=this.read().then(member=>{this.state=member;this.publish(member);return member;},()=>{this.state="failed";this.publish(this.state);return undefined;}).finally(()=>{this.inflight=undefined;});this.inflight=request;return request;}
  retry():Promise<Member|undefined>{this.state=undefined;return this.open();}
}
export function MentionChip({mention,stored,members,channels,selfID,controller,onChannel}:{mention:Mention;stored:string;members:Map<string,Member>;channels:Channel[];selfID?:string;controller?:RoomController;onChannel?:(id:string)=>void}){
  const t=useT();const [card,setCard]=useState<Member|"loading"|"failed">();const [open,setOpen]=useState(false);const anchor=useRef<HTMLButtonElement>(null);const member=members.get(mention.id),channel=channels.find(c=>c.id===mention.id);
  const loader=useRef<MentionMemberLoader|undefined>(undefined);if(!loader.current&&controller)loader.current=new MentionMemberLoader(()=>controller.member(mention.id),setCard);
  if(mention.kind==="channel"&&mention.state==="deleted")return <>{stored}</>;
  const label=mention.kind==="member"?`@${member?.display_name??mention.name??stored.replace(/^@/,"")}`:`#${channel?.name??mention.name??stored.replace(/^#/,"")}`;
  const state=mention.kind==="member"?(member?.membership??mention.state):(channel?.status??mention.state);const inactive=state!=="active";
  const activate=()=>{if(mention.kind==="channel"){onChannel?.(mention.id);return;}const latest=members.get(mention.id);if(latest){void loader.current?.open(latest);setOpen(true);return;}if(typeof card==="object"){setOpen(true);return;}if(mention.state==="dismissed"&&loader.current){setOpen(true);void loader.current.open();}};
  const retry=()=>{setOpen(true);void loader.current?.retry();};
  const closeCard=useCallback(()=>setOpen(false),[]);
  const accessible=mention.kind==="member"?t("mention.member",{name:label.slice(1)}):t("mention.channel",{name:label});
  return <span className="mention-anchor"><Button variant="link" ref={anchor} type="button" className="mention-chip" dir="auto" data-self={mention.kind==="member"&&mention.id===selfID||undefined} data-inactive={inactive||undefined} aria-label={inactive?t("mention.withStatus",{name:accessible,status:valueText("mention.status",String(state))}):accessible} aria-haspopup={mention.kind==="member"||undefined} aria-expanded={mention.kind==="member"?open:undefined} onClick={()=>void activate()}>{label}</Button>
    {typeof card==="object"&&controller&&<MemberCardPopover member={card} controller={controller} anchor={anchor} open={open} onClose={closeCard}/>}
    {open&&(card==="loading"||card==="failed")&&<span className="mention-card" role="status">{card==="loading"?t("mention.loading"):<><strong>{mention.name??t("mention.former")}</strong><small>{t("mention.former")}</small><span>{t("mention.loadFailed")}</span><Button variant="ghost" type="button" onClick={retry}>{t("mention.retry")}</Button></>}</span>}
  </span>;
}

export interface MentionContext {members:Map<string,Member>;channels:Channel[];selfID?:string;controller?:RoomController;onChannel?:(id:string)=>void}

export function mentionSearchProjection(message:Message,markdown:boolean):{text:string;ranges:Array<[number,number]>;mentions:Mention[]}|undefined{
  const excerpt=message.search_excerpt;if(!excerpt)return;
  const raw=Array.from(excerpt.text),start=excerpt.text_start,end=start+raw.length;
  const source=validSpans(message).flatMap((mention,index)=>{const from=Math.max(mention.start,start),to=Math.min(mention.start+mention.length,end);return from<to?[{mention:{...mention,start:from-start,length:to-from},marker:String.fromCodePoint(0xF0000+index),stored:raw.slice(from-start,to-start).join("")}]:[];});
  const masked=[...raw];for(const item of source)for(let at=item.mention.start;at<item.mention.start+item.mention.length;at++)masked[at]=item.marker;
  const flattened=markdown?plainMarkdownExcerpt(masked.join(""),excerpt.ranges):{text:masked.join(""),ranges:excerpt.ranges};
  const points=Array.from(flattened.text),mentions:Mention[]=[];let text="",at=0;
  while(at<points.length){const item=source.find(candidate=>candidate.marker===points[at]);if(!item){text+=points[at++];continue;}const projectedStart=pointLength(text);while(points[at]===item.marker)at++;text+=item.stored;mentions.push({...item.mention,start:projectedStart,length:pointLength(item.stored)});}
  return{text,ranges:flattened.ranges,mentions};
}

/** The server-selected search excerpt with matches and intersecting mention spans projected together. */
export function MentionSearchExcerpt({message,markdown,interactive=true,...context}:{message:Message;markdown:boolean;interactive?:boolean}&MentionContext){const t=useT(),phone=usePhone(),base=mentionSearchProjection(message,markdown);if(!base)return <span className="search-excerpt field-note">{t("mention.noExcerpt")}</span>;const shown=shownExcerpt(base,base.mentions.map((item):[number,number]=>[item.start,item.start+item.length]),excerptLead(phone)),projected={text:shown.text,ranges:shown.ranges,mentions:base.mentions.map(item=>({...item,start:item.start-shown.start})).filter(item=>item.start>=0)};const points=Array.from(projected.text),out:React.ReactNode[]=[];let at=0,key=0;while(at<points.length){const mention=projected.mentions.find(item=>item.start===at);if(mention){const stored=points.slice(at,at+mention.length).join("");const chip=interactive?<MentionChip mention={mention} stored={stored} {...context}/>:<StaticMention mention={mention} stored={stored} members={context.members} channels={context.channels} selfID={context.selfID}/>;out.push(projected.ranges.some(([from,to])=>from<at+mention.length&&to>at)?<mark key={key++}>{chip}</mark>:<span key={key++}>{chip}</span>);at+=mention.length;continue;}const range=projected.ranges.find(([from,to])=>from<=at&&to>at);const boundaries=[points.length,...projected.mentions.map(item=>item.start).filter(value=>value>at),...projected.ranges.flat().filter(value=>value>at)];const next=Math.min(...boundaries),text=points.slice(at,next).join("");out.push(range?<mark key={key++}>{text}</mark>:text);at=next;}const excerpt=message.search_excerpt!;return <span className="search-excerpt" dir="auto">{(excerpt.cut_before||shown.start>0)&&"…"}{out}{excerpt.cut_after&&"…"}</span>;}

export function mentionMarkdownPlan(message:Message):{html:string;spans:Mention[];stored:string[]}{const spans=validSpans(message),points=Array.from(message.content.text);let at=0,source="";const marks:string[]=[];for(const [index,mention] of spans.entries()){let mark=`\uE000teamupmention${index}\uE001`;while(message.content.text.includes(mark))mark=`\uE000${mark}\uE001`;marks.push(mark);source+=points.slice(at,mention.start).join("")+mark;at=mention.start+mention.length;}source+=points.slice(at).join("");let html=renderMarkdown(source);marks.forEach((mark,index)=>{html=html.split(mark).join(`<span data-mention-slot="${index}"></span>`);});return{html,spans,stored:spans.map(m=>points.slice(m.start,m.start+m.length).join(""))};}

const MarkdownIsland=memo(forwardRef<HTMLDivElement,{html:string;className:string;onClick:(event:React.MouseEvent<HTMLDivElement>)=>void}>(function MarkdownIsland({html,className,onClick},ref){return <div ref={ref} className={className} onClick={onClick} dangerouslySetInnerHTML={{__html:html}}/>;}));

/** Full Markdown with opaque annotated spans replaced by live React chips. */
export function MentionMarkdown({message,className="markdown-body",...context}:{message:Message;className?:string}&MentionContext){
  useT();
  const spanKey=JSON.stringify(message.mentions);
  const plan=useMemo(()=>mentionMarkdownPlan(message),[message.content.text,spanKey,i18n.language]);const spans=plan.spans;
  const root=useRef<HTMLDivElement>(null);const [slots,setSlots]=useState<Element[]>([]);
  useLayoutEffect(()=>setSlots(root.current?[...root.current.querySelectorAll("[data-mention-slot]")]:[]),[plan.html]);
  const attempts=useRef(new WeakMap<Element,symbol>());
  const copyCode=useCallback(async(event:React.MouseEvent<HTMLDivElement>)=>{const button=(event.target as Element).closest<HTMLButtonElement>("button.code-copy");if(!button)return;const snippet=button.closest(".code-snippet"),code=snippet?.querySelector("pre > code"),status=snippet?.querySelector(".code-copy-status");if(!code||!status)return;const attempt=Symbol();attempts.current.set(status,attempt);status.textContent="";const publish=(text:string)=>{if(status.isConnected&&attempts.current.get(status)===attempt)status.textContent=text;};try{await copyText(code.textContent??"");publish(t("mention.copied"));}catch{publish(t("mention.copyFailed"));}},[]);
  return <><MarkdownIsland ref={root} className={className} onClick={copyCode} html={plan.html}/>{slots.map((slot,index)=>createPortal(<MentionChip key={index} mention={spans[index]} stored={plan.stored[index]} {...context}/>,slot))}</>;
}

/** Compact body projection used by cross-channel rows and reply quotes. */
export function MentionPreview({message,limit=200,interactive=true,...context}:{message:Message;limit?:number;interactive?:boolean}&MentionContext){const points=Array.from(message.content.text),cut=Math.min(points.length,limit),text=points.slice(0,cut).join("")+(points.length>cut?"…":""),mentions=validSpans(message).filter(m=>m.start+m.length<=cut);return <MentionText message={{...message,content:{...message.content,text},mentions}} interactive={interactive} {...context}/>;}
