import {expect,it} from "vitest";
import {RoomController} from "./state";
import {channelA,PathsRoom,range,settle} from "./paths-fixture";
for(const reset of [false,true])for(const order of ["snapshot-first","member-first"])it(`${reset?"reset":"refresh"}: new join during snapshot, ${order}`,async()=>{
 const room=new PathsRoom({[channelA]:range(1,5)});
 const original=room.snapshot.bind(room);room.snapshot=()=>structuredClone(original());
 const controller=new RoomController(room);await controller.start();room.emit("live.snapshot",{members:[...room.members],runtime:{state:"ready"}});await settle();
 const old=room.snapshot();let releaseS!:()=>void,releaseM!:()=>void;
 const sg=new Promise<void>(r=>releaseS=r),mg=new Promise<void>(r=>releaseM=r);
 room.extra.set("/api/v1/snapshot",async()=>{await sg;return old});
 let refresh:Promise<void>|undefined;
 if(reset)room.emit("live.snapshot",{members:[...room.members],runtime:{state:"ready"},cursor_reset:true,cursor:5});else refresh=controller.refreshAfterActivation();
 await settle();
 const created={...room.members[0],id:"mem_join",revision:1,presence:"offline"};
 room.extra.set("/api/v1/members/mem_join",async()=>{await mg;return created});
 room.durable(6,"member.created","member","mem_join");await settle();
 const latest={...created,revision:2,presence:"online"};room.emit("live.member",latest);await settle();
 try{
 if(order==="snapshot-first"){releaseS();await refresh;await settle(80);releaseM();await settle(80)}else{releaseM();await settle(80);releaseS();await refresh;await settle(80)}
 expect(controller.current().snapshot?.members.filter(m=>m.id===created.id)).toHaveLength(1);
 expect(controller.current().live?.members.find(m=>m.id===created.id)).toEqual(latest);
 }finally{releaseS();releaseM();controller.stop()}
});
