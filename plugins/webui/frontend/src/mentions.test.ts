import {describe,expect,it} from "vitest";
import {filterMentions,insertMention,mentionTrigger,mentionsAfterEdit,pointToUTF16,reconcileMentions,sortedMentions,utf16ToPoint} from "./mentions";
import {mergeMessages} from "./state";
import type {Message} from "./types";
describe("mention draft logic",()=>{
 it("converts code-point and UTF-16 offsets around astral characters",()=>{const text="A😀𠮷Z";expect(pointToUTF16(text,3)).toBe(5);expect(utf16ToPoint(text,5)).toBe(3);});
 it("opens only at token boundaries",()=>{expect(mentionTrigger("@ho",3)?.query).toBe("ho");expect(mentionTrigger("hi (@",5)?.kind).toBe("member");expect(mentionTrigger("a@b",3)).toBeUndefined();expect(mentionTrigger("x #co",5)?.kind).toBe("channel");});
 it("filters accent-insensitively without changing order",()=>{expect(filterMentions([{name:"Zoë"},{name:"José"},{name:"Other"}],"o").map(x=>x.name)).toEqual(["Zoë","José","Other"]);});
 it("inserts a labelled span and a following space",()=>{expect(insertMention("Hi @ho!",{start:3,kind:"member",query:"ho"},{id:"h",name:"Hooman"})).toEqual({text:"Hi @Hooman !",caret:11,mention:{start:3,length:7,kind:"member",id:"h"}});});
 it("shifts edits before, keeps after, and drops touched/across spans",()=>{const m=[{start:3,length:4,kind:"member" as const,id:"h"}];expect(mentionsAfterEdit("xx @Joe yy","!xx @Joe yy",0,0,"!",m)[0].start).toBe(4);expect(mentionsAfterEdit("xx @Joe yy","xx @Joe yy!",10,10,"!",m)).toEqual(m);expect(reconcileMentions("xx @Joe yy","xx @Jae yy",m)).toEqual([]);expect(reconcileMentions("xx @Joe yy","xx yy",m)).toEqual([]);});
 it("sorts send spans and drops stale text",()=>{expect(sortedMentions("@A #b",[{start:3,length:2,kind:"channel",id:"c"},{start:0,length:2,kind:"member",id:"m"}]).map(x=>x.id)).toEqual(["m","c"]);expect(sortedMentions("plain",[{start:0,length:2,kind:"member",id:"m"}])).toEqual([]);});
 it("does not erase cached annotations with a late empty read",()=>{const base={id:"m",accepted_sequence:1,sender_member_id:"s",channel_id:"c",recipient_member_ids:[],content:{format:"text/plain",text:"@A"},priority:"normal",reply_to_message_id:null,created_at:"2026-01-01T00:00:00Z"} as Message;const annotated={...base,mentions:[{start:0,length:2,kind:"member" as const,id:"a",name:"A",state:"active",source:"explicit"}]};expect(mergeMessages([annotated],[{...base,mentions:[]}])[0].mentions).toEqual(annotated.mentions);});
});
