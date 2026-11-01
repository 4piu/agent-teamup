import {messageSenderName} from "./composition";
import {useEffect,useRef,useState} from "react";
import {Avatar} from "./avatar";
import {unreadFor} from "./composition";
import {MentionPreview} from "./mentions";
import type {Member,Message,RoomSnapshot} from "./types";
import {readBound, type RoomController} from "./state";
import {Alert,Badge,Button,ListRow,Time,TruncatedText} from "./ui";
import {failureText} from "./failure";

export function MentionsView({snapshot,feed,head,controller,memberByID,open,onChannel}:{snapshot:RoomSnapshot;feed?:number;head?:number;controller:RoomController;memberByID:Map<string,Member>;open:(m:Message)=>Promise<boolean|undefined>;onChannel:(id:string)=>void}){
 const [messages,setMessages]=useState<Message[]>(),[next,setNext]=useState<number>(),[more,setMore]=useState(false),[busy,setBusy]=useState(false),[error,setError]=useState<string>(),[notice,setNotice]=useState<string>();const current=useRef<Message[]>([]),id=snapshot.caller.member_id;
 const load=async(older=false)=>{if(!id||busy)return;setBusy(true);setError(undefined);try{const page=await controller.mentionedMessages(id,older?next:readBound(snapshot,head));const found=[...page.messages].sort((a,b)=>b.accepted_sequence-a.accepted_sequence),all=older?[...current.current,...found]:found;current.current=all;setMessages(all);setNext(page.next_at_or_before_sequence??undefined);setMore(page.has_more);}catch(e){setError(failureText(e));}finally{setBusy(false);}};
 const activate=async(message:Message)=>{setNotice(undefined);try{if(await open(message)===false)setNotice("This message isn't available.");}catch(cause){setNotice(failureText(cause));}};
 useEffect(()=>{void load(false);return()=>{current.current=[];}},[snapshot,feed,controller,id]);
 return <section className="for-you mentions-view messages-region" aria-label="Mentions" tabIndex={0} aria-busy={busy}>
  <header className="list-page-header"><div><h2>Mentions</h2><p>Messages where someone mentioned you directly.</p></div></header>
  <p role="status" className="field-note">{busy?"Loading…":messages?.length===0?"No one has mentioned you yet.":"Newest first"}</p>
  {error&&<Alert tone="error" title="Couldn’t load mentions" detail={error} action={{label:"Retry",onClick:()=>void load(false)}}/>}
  {notice&&<p className="notice warning" role="alert">{notice}</p>}
  <ol className="search-results ui-list">{messages?.map(message=>{const sender=messageSenderName(message, memberByID);const channel=snapshot.channels.find(c=>c.id===message.channel_id)?.name??"deleted channel";return <ListRow key={message.id} className="search-result" media={<Avatar memberID={message.sender_member_id} size={24}/>} title={sender}
    meta={<><TruncatedText text={`# ${channel}`}/>{message.priority==="urgent"&&<Badge tone="danger">Urgent</Badge>}{message.priority==="low"&&<Badge tone="neutral">Low</Badge>}</>}
    time={<Time value={message.created_at}/>} unread={unreadFor(message,id)} summary={message.content.text} onActivate={()=>void activate(message)}
    footer={message.reply_to_message_id?"Reply to a message":undefined} body={<MentionPreview interactive={false} message={message} members={memberByID} channels={snapshot.channels} selfID={id} controller={controller} onChannel={onChannel}/>}/>})}</ol>
  {more&&<Button variant="ghost" className="load-older" disabled={busy} onClick={()=>void load(true)}>Load older mentions</Button>}
 </section>;
}
