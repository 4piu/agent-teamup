import {beforeEach, expect, it, vi} from "vitest";
const hooks=vi.hoisted(()=>({slots:[] as any[],cursor:0,effects:[] as (()=>void)[]}));
vi.mock("react",async importOriginal=>({...await importOriginal<typeof import("react")>(),
 useState:(initial:any)=>{const i=hooks.cursor++;if(!(i in hooks.slots))hooks.slots[i]=typeof initial==="function"?initial():initial;return[hooks.slots[i],(value:any)=>{hooks.slots[i]=typeof value==="function"?value(hooks.slots[i]):value}]},
 useRef:(initial:any)=>{const i=hooks.cursor++;if(!(i in hooks.slots))hooks.slots[i]={current:initial};return hooks.slots[i]},
 useEffect:()=>{},
 useLayoutEffect:(effect:()=>void)=>{hooks.effects.push(effect)}
}));
import {ClientRow} from "./trusted-clients-settings";
import type {TrustedClientsStore} from "./trusted-clients";
import {formatTime} from "./time-format";
import {Button,Input,Select} from "./ui";
const client={id:`wcl_${"a".repeat(32)}`,name:"Current browser",created_at:"2026-10-15T00:00:00Z",last_used_at:"2026-10-15T00:00:00Z",last_activated_at:"2026-10-15T00:00:00Z",state:"active",expire_after_days:"7" as string|null,expires_at:"2026-10-22T00:00:00Z" as string|null};
function nodes(tree:any):any[]{if(!tree)return[];if(Array.isArray(tree))return tree.flatMap(nodes);if(typeof tree!=="object")return[];return[tree,...nodes(tree.props?.children)]}
function fixture(row=client){
 const rename=vi.fn(async()=>{}),revoke=vi.fn(async()=>{}),setExpiry=vi.fn(async(_id:string,_days:string|null)=>{});const store={value:{clients:[row]},rename,revoke,setExpiry} as unknown as TrustedClientsStore;
 const focus=vi.fn();let tree:any;
 const render=()=>{hooks.cursor=0;hooks.effects=[];tree=ClientRow({client:row,current:true,store});for(const node of nodes(tree)){if(node.props?.buttonRef){node.props.buttonRef.current={isConnected:true,focus}}}for(const effect of hooks.effects)effect();return tree};
 const find=(predicate:(n:any)=>boolean)=>{const n=nodes(tree).find(predicate);expect(n).toBeTruthy();return n};
 const has=(predicate:(n:any)=>boolean)=>nodes(tree).some(predicate);
 const type=(value:string)=>{find(n=>n.type===Input).props.onChange({target:{value}});render()};
 const submit=()=>find(n=>n.type==="form").props.onSubmit({preventDefault(){}});
 const button=(label:string)=>find(n=>n.type===Button&&n.props.children===label);
 const revokeIcon=()=>find(n=>n.props?.label?.startsWith("Revoke"));
 render();return{render,find,has,type,submit,button,revokeIcon,store,rename,revoke,setExpiry,focus};
}
beforeEach(()=>{hooks.slots=[];hooks.cursor=0;hooks.effects=[]});
it("the name is always in a text box, and Save and Cancel appear only once it differs",()=>{
 const f=fixture();
 expect(f.find(n=>n.type===Input).props.value).toBe("Current browser");
 expect(f.has(n=>n.type===Button&&n.props.children==="Save")).toBe(false);
 expect(f.has(n=>n.type===Button&&n.props.children==="Cancel")).toBe(false);
 expect(f.has(n=>n.props?.label?.startsWith("Rename"))).toBe(false);
 f.type("Renamed");
 expect(f.has(n=>n.type===Button&&n.props.children==="Save")).toBe(true);
 expect(f.has(n=>n.type===Button&&n.props.children==="Cancel")).toBe(true);
 f.type("Current browser");
 expect(f.has(n=>n.type===Button&&n.props.children==="Save")).toBe(false);
});
it("a name that normalizes to the saved one skips the PUT and resets the box",()=>{
 const f=fixture();f.type(" Current browser ");f.submit();f.render();
 expect(f.rename).not.toHaveBeenCalled();
 expect(f.find(n=>n.type===Input).props.value).toBe("Current browser");
 expect(f.has(n=>n.type===Button&&n.props.children==="Save")).toBe(false);
});
it("Cancel restores the saved name and clears validation; a stale dismissal cannot clear a newer error",async()=>{
 const f=fixture();f.type("");f.submit();f.render();
 let notice=f.find(n=>n.props?.error?.message);const older=notice.props.error;const dismiss=notice.props.dismiss;expect(f.rename).not.toHaveBeenCalled();
 f.submit();f.render();dismiss(older);f.render();expect(f.find(n=>n.props?.error?.message).props.error).not.toBe(older);
 f.button("Cancel").props.onClick();f.render();
 expect(f.find(n=>n.type===Input).props.value).toBe("Current browser");
 expect(nodes(f.render()).some(n=>n.props?.error)).toBe(false);
});
it("a changed Save retains FEFF and sends the exact name",async()=>{
 const f=fixture();f.type("﻿Name﻿");f.submit();
 await vi.waitFor(()=>expect(f.rename).toHaveBeenCalledWith(client.id,"﻿Name﻿"));
});
it("Revoke uses the destructive Dialog and returns focus to its trigger",()=>{
 const f=fixture();f.revokeIcon().props.onClick();f.render();const dialog=f.find(n=>n.props?.confirmLabel==="Revoke");
 expect(dialog.props.confirmVariant).toBe("destructive");expect(dialog.props.returnTo.current).toBeTruthy();dialog.props.onClose();f.render();expect(f.revoke).not.toHaveBeenCalled();
});
it("Close dismisses row validation without a write, retry or draft reset",()=>{
 const f=fixture();f.type("");f.submit();f.render();
 const notice=f.find(n=>n.props?.error?.message);const rendered=notice.type(notice.props);const alert=nodes(rendered).find(n=>n.props?.title==="Couldn't update browser access");expect(alert).toBeTruthy();alert.props.onDismiss();f.render();
 expect(f.rename).not.toHaveBeenCalled();
 expect(f.find(n=>n.type===Input).props.value).toBe("");
});

const expireSelect=(f:ReturnType<typeof fixture>)=>f.find(n=>n.type===Select&&n.props["aria-label"]==="Expire Current browser");
const labels=(select:any)=>nodes(select).filter(n=>n.type==="option").map(n=>n.props.children);
it("each row has an Expire select with Never and the day presets, showing the stored value and its expiry",()=>{
 const f=fixture();const select=expireSelect(f);
 expect(select.props.value).toBe("7");
 expect(labels(select)).toEqual(["Never","After 1 day","After 7 days","After 30 days","After 90 days"]);
 // One line of facts: Added · used · expiry, with the rule for counting it as the line's title (artboard 3).
 const facts=f.find(n=>n.props?.className==="trusted-browser-times");
 expect(facts.props.children.at(-1)).toBe(`Expires ${formatTime(client.expires_at!)}`);
 expect(facts.props.title).toBe("Counts from when this browser last opened the Web UI");
});
it("a browser set to Never says it never expires; another stored value is a current option",()=>{
 const never=fixture({...client,expire_after_days:null,expires_at:null});
 expect(expireSelect(never).props.value).toBe("never");
 expect(never.find(n=>n.props?.className==="trusted-browser-times").props.children.at(-1)).toBe("Never expires");
 const odd=fixture({...client,expire_after_days:"14"});
 expect(expireSelect(odd).props.value).toBe("current");expect(labels(expireSelect(odd)).at(-1)).toBe("14 days (current)");
});
it("choosing an expiry saves it at once for that browser, Never as null, and the current value does nothing",async()=>{
 const f=fixture();
 expireSelect(f).props.onChange({target:{value:"30"}});await vi.waitFor(()=>expect(f.setExpiry).toHaveBeenLastCalledWith(client.id,"30"));await new Promise(done=>setTimeout(done));
 expireSelect(f).props.onChange({target:{value:"never"}});await vi.waitFor(()=>expect(f.setExpiry).toHaveBeenLastCalledWith(client.id,null));await new Promise(done=>setTimeout(done));
 expireSelect(f).props.onChange({target:{value:"current"}});await Promise.resolve();expect(f.setExpiry).toHaveBeenCalledTimes(2);
});
it("a failed expiry save shows its notice and the stored value stays selected",async()=>{
 const f=fixture();f.setExpiry.mockRejectedValueOnce(new Error("Trusted browsers changed elsewhere. Review the list and try again."));
 expireSelect(f).props.onChange({target:{value:"90"}});
 await vi.waitFor(()=>{f.render();expect(f.find(n=>n.props?.error?.message).props.error.message).toBe("Trusted browsers changed elsewhere. Review the list and try again.")});
 expect(expireSelect(f).props.value).toBe("7");
});
