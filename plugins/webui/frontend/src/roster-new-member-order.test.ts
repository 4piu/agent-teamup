import {expect,it} from "vitest";
import {RoomController} from "./state";
import {channelA,PathsRoom,range,settle,at} from "./paths-fixture";
for(const held of [false,true])for(const order of ["live-first","read-first"])it(`${held?"existing":"new"} member preserves newer live worker: ${order}`,async()=>{
 const room=new PathsRoom({[channelA]:range(1,5)});
 const stale={...room.members[0],id:"mem_new",kind:"agent",control_mode:"managed",mail_paused:false,display_name:"New worker",revision:1,presence:"offline",worker:null};
 const worker={activity:null,state:"running",sub_state:"busy",reason:null,reason_detail:null,model:"claude",effort:null,context:null,host_id:"svc_host",adapter:"claude-stream-json",reported_at:at,resumes_at:null,limits:[]};
 const fresh={...stale,revision:2,presence:"online",worker};
 if(held)room.members.push(stale as any);
 const controller=new RoomController(room);await controller.start();room.emit("live.snapshot",{members:held?[stale]:[],runtime:{state:"ready"}});await settle();
 let release!:()=>void;const gate=new Promise<void>(resolve=>release=resolve);room.extra.set("/api/v1/members/mem_new",async()=>{await gate;return stale});
 try{room.durable(room.through()+1,"member.created","member","mem_new");await settle();
 if(order==="live-first"){room.emit("live.member",fresh);await settle();release();await settle(60)}else{release();await settle(60);room.emit("live.member",fresh);await settle()}
 expect(controller.current().snapshot?.members.some(member=>member.id==="mem_new")).toBe(true);
 expect(controller.current().live?.members.find(member=>member.id==="mem_new")?.worker).toEqual(worker);
 expect(controller.current().live?.members.find(member=>member.id==="mem_new")?.presence).toBe("online");
 }finally{release();controller.stop()}
});
