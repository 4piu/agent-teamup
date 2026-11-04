// PAGEPATHS/JUMPTO volume fixture. No app algorithm is mocked: these are room
// records, documented room replies, and payload-free stream invalidations.
export function pagepathsRoom(room, jumpOnly = false) {
  const snapshot = structuredClone(room.snapshot);
  const human = snapshot.members.find(m => m.id === 'human_self');
  const proto = snapshot.members.find(m => m.kind === 'agent' && m.worker);
  const agents = Array.from({length:30}, (_,i) => ({...proto,id:`mem_path_${i}`,display_name:`Path agent ${i}`,presence:'offline',worker:structuredClone(proto.worker),activity:{status:'idle',reason:null,observed_at:null,historical:false}}));
  snapshot.members = [human, ...agents];
  snapshot.live.members = structuredClone(snapshot.members);
  const channel = snapshot.channels.find(c => c.id === 'chn_global');
  snapshot.channels = Array.from({length:10}, (_,i) => ({...channel,id:i ? `chn_path_${i}` : 'chn_global',name:i ? `path-${i}` : 'global',global:i === 0}));
  snapshot.cohorts = snapshot.channels.filter(c=>!c.global).map(c=>({channel_id:c.id,member_ids:['human_self']}));
  const history = [], attachments = []; let sequence = 100;
  const message = (id, channel_id, text) => ({id,channel_id,accepted_sequence:++sequence,sender_member_id:agents[0].id,recipient_member_ids:[],content:{format:'text/plain',text},priority:'normal',reply_to_message_id:null,created_at:new Date(1700000000000+sequence).toISOString(),read_state:[],attachments:[]});
  for(let c=0;c<(jumpOnly?1:10);c++) for(let n=1;n<=(jumpOnly?6500:c===0?100000:10000);n++) {
    const m=message(`msg_path_${c}_${n}`,snapshot.channels[c].id,`Path ${c} message ${n}`);
    // Place unread in another channel so opening the latest doesn't change the
    // summary before the initial badge/first-target oracle is observed.
    if(!jumpOnly && c>=1 && c<=5) {m.recipient_member_ids=['human_self'];m.read_state=[{member_id:'human_self',seen_at:null,reply_state:null,replied_at:null}];}
    if(c===0 && (!jumpOnly?n<=10000:[1,4500,6420,6500].includes(n))) {
      const a={id:`att_path_${n}`,file_name:`path-${n}.log`,media_type:'text/plain',size_bytes:10001-n,sha256:'a'.repeat(64),removed:false,message_id:m.id,channel_id:m.channel_id,sender_member_id:m.sender_member_id,created_at:m.created_at,accepted_sequence:m.accepted_sequence,base64:Buffer.from('path log').toString('base64')};
      attachments.push(a);m.attachments=[{...a}];
    }
    if(!jumpOnly && c===9 && n<=5000) m.question_batch={sequence:m.accepted_sequence,answerer_member_id:'human_self',state:'answered',questions:[{id:'q1',prompt:`Question ${n}`,multi_select:false,choices:[]}],answers:[{question_id:'q1',choice_ids:[],text:'Done'}],closed_by_member_id:'human_self',closed_at:m.created_at,reply_status:'sent',reply_message_id:null};
    history.push(m);
  }
  snapshot.through_sequence=sequence;
  return {snapshot,history,attachments,agents:agents.map(m=>m.id)};
}
export function unreadSummary(history, through_sequence) {
  const channels=new Map();let total=0,urgent=0;
  for(const m of history) if(m.read_state?.some(r=>r.member_id==='human_self' && r.seen_at===null)) {
    total++;if(m.priority==='urgent')urgent++;
    let c=channels.get(m.channel_id);
    if(!c)channels.set(m.channel_id,c={channel_id:m.channel_id,unread:0,first_unread_message_id:m.id,first_unread_sequence:m.accepted_sequence});
    c.unread++;if(m.accepted_sequence<c.first_unread_sequence){c.first_unread_sequence=m.accepted_sequence;c.first_unread_message_id=m.id;}
  }
  return {through_sequence,total,urgent,channels:[...channels.values()].sort((a,b)=>a.channel_id.localeCompare(b.channel_id))};
}
