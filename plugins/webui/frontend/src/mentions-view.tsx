import {messageSenderName} from "./composition";
import {useRef, useState} from "react";
import {Avatar} from "./avatar";
import {unreadFor} from "./composition";
import {MentionPreview} from "./mentions";
import type {Member,Message,RoomSnapshot} from "./types";
import {RowChannel,RowFacts} from "./for-you";
import {type RoomController} from "./state";
import {Alert,Badge,Button,ListRow,Time} from "./ui";
import {usePersonalWindow} from "./personal-window";
import {openFailureText} from "./open-failure";
import {useT} from "./i18n";
import {say} from "./words";

export function MentionsView({snapshot,feed,head,refresh,controller,memberByID,open,onChannel}:{snapshot:RoomSnapshot;feed?:number;head?:number;refresh?:number;controller:RoomController;memberByID:Map<string,Member>;open:(m:Message)=>Promise<boolean|undefined>;onChannel:(id:string)=>void}){
 const t=useT();
 const {results,busy,error,run:load,remove}=usePersonalWindow(snapshot,feed,head,controller,"mentions",refresh);
 const messages=results?.messages,more=results?.hasMore,id=snapshot.caller.member_id;
 const [rowNote,setRowNote]=useState<{id:string;gone:boolean}>();
 const [goneNotice,setGoneNotice]=useState(false);
 const attempt=useRef(0);
 const activate=async(message:Message)=>{const mine=++attempt.current;setRowNote(undefined);setGoneNotice(false);try{if(await open(message)===false&&mine===attempt.current){remove(message.id);setGoneNotice(true);}}catch{if(mine===attempt.current)setRowNote({id:message.id,gone:false});}};
 return <section className="for-you mentions-view messages-region" aria-label={t("mentionsView.label")} tabIndex={0} aria-busy={busy}>
  <p role="status" className="field-note">{busy?t("mentionsView.loading"):messages?.length===0?t("mentionsView.none"):""}</p>
  {goneNotice&&<p role="alert" className="field-note">{t("mentionsView.gone")}</p>}
  {error&&<Alert tone="error" title={t("mentionsView.loadFailed")} detail={say(error)} action={{label:t("mentionsView.retry"),onClick:()=>void load(false)}}/>}
  <ol className="search-results ui-list">{messages?.map(message=>{const sender=messageSenderName(message, memberByID);const channel=snapshot.channels.find(c=>c.id===message.channel_id)?.name??t("mentionsView.deletedChannel");return <ListRow key={message.id} className="search-result" media={<Avatar memberID={message.sender_member_id} size={24}/>} title={sender}
    meta={<><RowChannel name={channel}/>{message.priority==="urgent"&&<Badge tone="danger">{t("mentionsView.urgent")}</Badge>}{message.priority==="low"&&<Badge tone="neutral">{t("mentionsView.low")}</Badge>}<RowFacts message={message}/></>}
    time={<Time value={message.created_at}/>} unread={unreadFor(message,id)} summary={message.content.text} onActivate={()=>void activate(message)}
    footer={rowNote?.id===message.id?<><span role="alert">{openFailureText}</span> <Button variant="outline" size="sm" type="button" className="open-failure-retry" onClick={()=>void activate(message)}>{t("mentionsView.retry")}</Button></>:undefined} body={<MentionPreview interactive={false} message={message} members={memberByID} channels={snapshot.channels} selfID={id} controller={controller} onChannel={onChannel}/>}/>})}</ol>
  {more&&<Button variant="outline" className="load-older" disabled={busy} onClick={()=>void load(true)}>{t("mentionsView.older")}</Button>}
 </section>;
}
