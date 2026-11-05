import {expect,it} from "vitest";
import {RoomController} from "./state";
import {channelA,PathsRoom,range,settle,at} from "./paths-fixture";
for(const reset of [false,true])for(const order of ["read-first","snapshot-first"])it(`${reset?"reset":"refresh"}: join then dismissal during read, ${order}`,async()=>{
 const room=new PathsRoom({[channelA]:range(1,5)});const original=room.snapshot.bind(room);room.snapshot=()=>structuredClone(original());
 const controller=new RoomController(room);await controller.start();room.emit("live.snapshot",{members:[...room.members],runtime:{state:"ready"}});await settle();
 const old=room.snapshot();let releaseS!:()=>void,releaseM!:()=>void;const sg=new Promise<void>(r=>releaseS=r),mg=new Promise<void>(r=>releaseM=r);
 room.extra.set("/api/v1/snapshot",async()=>{await sg;return old});let refresh:Promise<void>|undefined;
 if(reset)room.emit("live.snapshot",{members:[...room.members],runtime:{state:"ready"},cursor_reset:true,cursor:5});else refresh=controller.refreshAfterActivation();await settle();
 const created={...room.members[0],id:"mem_join",revision:1,presence:"online"};
 room.extra.set("/api/v1/members/mem_join",async()=>created);room.durable(6,"member.created","member","mem_join");await settle(60);
 expect(controller.current().snapshot?.members.some(m=>m.id===created.id)).toBe(true);
 const dismissed={...created,revision:2,membership:"dismissed",dismissed_at:at,presence:"offline"};
 room.extra.set("/api/v1/members/mem_join",async()=>{await mg;return dismissed});room.durable(7,"member.dismissed","member","mem_join");await settle();room.emit("live.member",dismissed);await settle();
 const active=()=> (controller.current().snapshot?.members??[]).map(m=>controller.current().live?.members.find(l=>l.id===m.id)??m).filter(m=>m.membership!=="dismissed"&&!m.dismissed_at).map(m=>m.id);
 expect(active()).not.toContain(created.id);
 try{if(order==="read-first"){releaseM();await settle(60);releaseS();await refresh;await settle(80)}else{releaseS();await refresh;await settle(80);releaseM();await settle(60)}
 expect(active()).not.toContain(created.id);
 }finally{releaseS();releaseM();controller.stop()}
});
