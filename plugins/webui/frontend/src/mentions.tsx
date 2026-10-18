import {useMemo, useState} from "react";
import type {Channel, Member, Mention, Message} from "./types";
import type {RoomController} from "./state";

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
function validSpans(message:Message):Mention[]{const size=pointLength(message.content.text);let end=0;return [...(message.mentions??[])].sort((a,b)=>a.start-b.start).filter(m=>Number.isInteger(m.start)&&Number.isInteger(m.length)&&m.start>=end&&m.length>0&&m.start+m.length<=size&&(end=m.start+m.length)>0);}
function MentionChip({mention,stored,members,channels,selfID,controller,onChannel}:{mention:Mention;stored:string;members:Map<string,Member>;channels:Channel[];selfID?:string;controller?:RoomController;onChannel?:(id:string)=>void}){
  const [card,setCard]=useState<Member|"loading"|"failed">();const member=members.get(mention.id),channel=channels.find(c=>c.id===mention.id);
  if(mention.kind==="channel"&&mention.state==="deleted")return <>{stored}</>;
  const label=mention.kind==="member"?`@${member?.display_name??mention.name??stored.replace(/^@/,"")}`:`#${channel?.name??mention.name??stored.replace(/^#/,"")}`;
  const state=mention.kind==="member"?(member?.membership??mention.state):(channel?.status??mention.state);const inactive=state!=="active";
  const activate=async()=>{if(mention.kind==="channel"){onChannel?.(mention.id);return;}if(member){setCard(member);return;}if(typeof card==="object")return;if(mention.state==="dismissed"&&controller){setCard("loading");try{setCard(await controller.member(mention.id));}catch{setCard("failed");}}};
  return <span className="mention-anchor"><button type="button" className="mention-chip" data-self={mention.kind==="member"&&mention.id===selfID||undefined} data-inactive={inactive||undefined} aria-label={`${mention.kind==="member"?"Member":"Channel"} ${label}${inactive?`, ${state}`:""}`} onClick={()=>void activate()}>{label}</button>{card&&<span className="mention-card" role="status">{card==="loading"?"Loading…":card==="failed"?<>{mention.name??"Former member"}<small>Former member</small><span>Couldn’t load member.</span><button onClick={()=>void activate()}>Retry</button></>:<><strong>{card.display_name}</strong>{card.membership==="dismissed"&&<small>Former member</small>}</>}</span>}</span>;
}
