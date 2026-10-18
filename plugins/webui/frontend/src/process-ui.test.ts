import {describe,expect,it} from "vitest";
import {duration,processFact} from "./process-ui";
import type {WorkerBindingSummary} from "./types";

const binding=(extra:Partial<WorkerBindingSummary>={}):WorkerBindingSummary=>({binding_id:"bnd_1",origin_command_id:"cmd_1",revision:1,binding_state:"managed",pause_state:"none",profile_id:"worker",member_id:"mem_1",conversation_state:"available",controller_state:"ready",turn_state:"idle",attachment_state:"online",availability_code:"ready",availability_observed_at:null,created_at:"",updated_at:"",last_acquired_at:null,last_released_at:null,last_online_at:null,last_failure_at:null,process_summary:{processes:1,unclassified:0,helpers:2,scanned_at:"2026-10-18T00:00:00Z",scan_age_seconds:12,stale_after_seconds:90,oldest_non_helper:{argv0:"go",elapsed_seconds:245}},...extra});

describe("process facts",()=>{
 it("shows the manager-selected oldest command and additional count",()=>{expect(processFact(binding({process_summary:{...binding().process_summary!,processes:3}}))).toEqual({text:"Idle · 3 processes still running (go, 4 min) · +2 more · checked 12 sec ago",stale:false});});
 it("uses the configured non-default stale threshold",()=>{expect(processFact(binding({controller_state:"none",process_summary:{...binding().process_summary!,scan_age_seconds:61,stale_after_seconds:60}}))).toEqual({text:"Stopped · 1 process still running · escaped · last seen 1 min ago",stale:true});expect(processFact(binding({controller_state:"none",process_summary:{...binding().process_summary!,scan_age_seconds:61,stale_after_seconds:90}}))?.stale).toBe(false);});
 it("never fabricates a headline while preview is absent",()=>{expect(processFact(binding({process_summary:{...binding().process_summary!,oldest_non_helper:undefined}}))).toBeUndefined();expect(processFact(binding({process_summary:{...binding().process_summary!,processes:0,unclassified:0}}))).toBeUndefined();expect(duration(7200)).toBe("2 hr");});
});
