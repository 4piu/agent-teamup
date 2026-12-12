import {describe,expect,it} from "vitest";
import {pluginStateText,restartImpact} from "./runtime-ui";
import type {Member,PluginStatus} from "./types";

const member=(name:string,extra:Partial<Member>):Member=>({id:`mem_${name}`,kind:"agent",display_name:name,avatar_seed: null, membership:"active",presence:"online",activity:{status:"idle",reason:null,observed_at:"2026-10-18T00:00:00Z",historical:false},runtime:null,mail_paused:false,worker:null,control_mode:"managed",revision:1,authority_epoch:1,created_at:"",updated_at:"",last_online_at:null,...extra});
describe("session manager restart impact",()=>{
 it("classifies only fresh online activity and excludes dismissed members",()=>{const impact=restartImpact([
  member("Busy",{activity:{status:"busy",reason:null,observed_at:"",historical:false}}),member("Waiting",{activity:{status:"waiting",reason:null,observed_at:"",historical:false}}),member("Null",{activity:null}),member("Unknown",{activity:{status:"unknown",reason:null,observed_at:"",historical:false}}),member("Unavailable",{activity:{status:"unavailable",reason:null,observed_at:"",historical:false}}),member("Historical",{activity:{status:"busy",reason:null,observed_at:"",historical:true}}),member("NewStatus",{activity:{status:"future" as never,reason:null,observed_at:"",historical:false}}),member("Idle",{}),member("OfflineBusy",{presence:"offline",activity:{status:"busy",reason:null,observed_at:"",historical:false}}),member("Dismissed",{avatar_seed: null, membership:"dismissed",activity:{status:"busy",reason:null,observed_at:"",historical:false}})]);
  expect(impact).toEqual({loaded:true,working:["Busy","Waiting"],unknown:["Null","Unknown","Unavailable","Historical","NewStatus"],idle:1,offline:1,managed:9});
 });
 it("never guesses when members are not loaded and reports a known empty set",()=>{expect(restartImpact(undefined).loaded).toBe(false);expect(restartImpact([])).toEqual({loaded:true,working:[],unknown:[],idle:0,offline:0,managed:0});});
});
describe("plugin runtime reason copy",()=>{const plugin={plugin_id:"x",enabled:true,restart_needed:false,managed_adapters:[],state:"active",component_kind:"service",runtime_state:"exited"} as PluginStatus;
 it("explains stop_unconfirmed and preserves an unknown reason",()=>{expect(pluginStateText({...plugin,runtime_reason:"stop_unconfirmed"})).toContain("old process isn't confirmed gone");expect(pluginStateText({...plugin,runtime_reason:"future_reason"})).toBe("Enabled · Stopped — future_reason");});
 it.each([
  ["awaiting_health", "Enabled · Running, starting"],
  ["not_ready", "Enabled · Running, not ready"],
  ["offline", "Enabled · Running, offline"],
  ["stale", "Enabled · Running, not answering"],
  ["future_state", "Enabled · Running, status unknown"],
  ["ready", "Enabled · Running"],
  [undefined, "Enabled · Running"],
 ])("describes service availability %s in plain words", (availability, expected) => {
  expect(pluginStateText({...plugin, runtime_state: "running", service_availability: availability})).toBe(expected);
 });
});
