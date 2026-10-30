import {expect, it} from "vitest";
import {memberCondition} from "./composition";
import {memberBadge, rowStatus} from "./member-row-state";
import {memberFacts} from "./member-runtime";
import type {Member} from "./types";

it("human displays accept null agent-only fields and never read mail_paused",()=>{
 const human={id:"mem_h",kind:"human",display_name:"Human",presence:"online",activity:null,runtime:null,control_mode:null,worker:null} as Member;
 expect(memberCondition(human)).toBe("online");
 expect(memberBadge(human).label).toBe("Online");
 expect(rowStatus(human).fact).toBeUndefined();
 expect(memberFacts(human,String).some(fact=>fact.label==="Delivery")).toBe(false);
 // The validator rejects a human carrying the field. Display helpers must not read it either.
 Object.defineProperty(human,"mail_paused",{get(){throw new Error("human mail_paused read");}});
 expect(()=>memberCondition(human)).not.toThrow();
 expect(()=>memberBadge(human)).not.toThrow();
 expect(()=>memberFacts(human,String)).not.toThrow();
});
