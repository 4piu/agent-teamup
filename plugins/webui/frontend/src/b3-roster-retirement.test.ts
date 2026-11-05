import {expect,it} from "vitest";
import {RoomController} from "./state";
import {channelA,PathsRoom,range,settle} from "./paths-fixture";
it("cursor_reset authoritative active roster does not resurrect a dismissed member",async()=>{
 const room=new PathsRoom({[channelA]:range(1,5)});const victim={...room.members[0],id:"mem_dismissed",display_name:"Former member"};room.members.push(victim);
 const originalSnapshot=room.snapshot.bind(room);room.snapshot=()=>structuredClone(originalSnapshot());
 const controller=new RoomController(room);await controller.start();room.emit("live.snapshot",{members:[...room.members],runtime:{state:"ready"}});await settle();
 expect(controller.current().snapshot?.members.some(member=>member.id===victim.id)).toBe(true);
 // The dismissal event fell below the replay floor. Core snapshots/live snapshots exclude the inactive member.
 room.members.splice(room.members.findIndex(member=>member.id===victim.id),1);const current=room.snapshot.bind(room);room.snapshot=()=>({...current(),through_sequence:100});
 try{room.emit("live.snapshot",{members:[...room.members],runtime:{state:"ready"},cursor_reset:true,cursor:100});await settle(100);
 expect(controller.current().live?.members.some(member=>member.id===victim.id)).toBe(false);
 const effective=(controller.current().snapshot?.members??[]).map(member=>controller.current().live?.members.find(live=>live.id===member.id)??member).filter(member=>member.membership!=="dismissed"&&!member.dismissed_at);
 expect(effective.map(member=>member.id)).not.toContain(victim.id);
 }finally{controller.stop()}
});
