import {expect, it, vi} from "vitest";
import {RoomController, type RoomTransport} from "./state";

it("P6 pause uses a room worker command without reading a delivery fence", async()=>{
  const fetchJSON=vi.fn(async(path:string)=>path.endsWith("delivery-fence")?{fence:{revision:1}}:path.endsWith("/commands")?{command_id:"cmd_pause",member_id:"mem_agent",kind:"pause",args:{},sender:{kind:"operator",member_id:null},state:"done",result_text:null,created_at:"2026-10-29T14:00:00Z",finished_at:"2026-10-29T14:00:00Z"}:{});
  const controller=new RoomController({fetchJSON,later:()=>1,cancelLater:()=>{}} as unknown as RoomTransport);
  Object.assign(controller.current(),{snapshot:{caller:{role:"operator"},members:[{id:"mem_agent",control_mode:"byoc"}]}});
  try {
    await controller.setBYOCPause("mem_agent",true);
    expect(fetchJSON.mock.calls[0][0]).toBe("/api/v1/workers/mem_agent/commands");
    expect(fetchJSON.mock.calls.some(([path])=>/delivery-fence|fence-deliveries|release-deliveries/.test(path))).toBe(false);
  } finally {controller.stop();}
});
