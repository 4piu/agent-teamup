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
const client={id:`wcl_${"a".repeat(32)}`,name:"Current browser",created_at:"2026-10-15T00:00:00Z",last_used_at:"2026-10-15T00:00:00Z",last_activated_at:"2026-10-15T00:00:00Z",state:"active"};
function nodes(tree:any):any[]{if(!tree)return[];if(Array.isArray(tree))return tree.flatMap(nodes);if(typeof tree!=="object")return[];return[tree,...nodes(tree.props?.children)]}
function fixture(){
 const rename=vi.fn(async()=>{}),revoke=vi.fn(async()=>{});const store={value:{clients:[client]},rename,revoke} as unknown as TrustedClientsStore;
 const focus=vi.fn();let tree:any;
 const render=()=>{hooks.cursor=0;hooks.effects=[];tree=ClientRow({client,current:true,store});for(const node of nodes(tree)){if(node.props?.buttonRef){node.props.buttonRef.current={isConnected:true,focus}}}for(const effect of hooks.effects)effect();return tree};
 const find=(predicate:(n:any)=>boolean)=>{const n=nodes(tree).find(predicate);expect(n).toBeTruthy();return n};
 const has=(predicate:(n:any)=>boolean)=>nodes(tree).some(predicate);
 const type=(value:string)=>{find(n=>n.type==="input").props.onChange({target:{value}});render()};
 const submit=()=>find(n=>n.type==="form").props.onSubmit({preventDefault(){}});
 const button=(label:string)=>find(n=>n.type==="button"&&n.props.children===label);
 const revokeIcon=()=>find(n=>n.props?.label?.startsWith("Revoke"));
 render();return{render,find,has,type,submit,button,revokeIcon,store,rename,revoke,focus};
}
beforeEach(()=>{hooks.slots=[];hooks.cursor=0;hooks.effects=[]});
it("the name is always in a text box, and Save and Cancel appear only once it differs",()=>{
 const f=fixture();
 expect(f.find(n=>n.type==="input").props.value).toBe("Current browser");
 expect(f.has(n=>n.type==="button"&&n.props.children==="Save")).toBe(false);
 expect(f.has(n=>n.type==="button"&&n.props.children==="Cancel")).toBe(false);
 expect(f.has(n=>n.props?.label?.startsWith("Rename"))).toBe(false);
 f.type("Renamed");
 expect(f.has(n=>n.type==="button"&&n.props.children==="Save")).toBe(true);
 expect(f.has(n=>n.type==="button"&&n.props.children==="Cancel")).toBe(true);
 f.type("Current browser");
 expect(f.has(n=>n.type==="button"&&n.props.children==="Save")).toBe(false);
});
it("a name that normalizes to the saved one skips the PUT and resets the box",()=>{
 const f=fixture();f.type(" Current browser ");f.submit();f.render();
 expect(f.rename).not.toHaveBeenCalled();
 expect(f.find(n=>n.type==="input").props.value).toBe("Current browser");
 expect(f.has(n=>n.type==="button"&&n.props.children==="Save")).toBe(false);
});
it("Cancel restores the saved name and clears validation; a stale dismissal cannot clear a newer error",async()=>{
 const f=fixture();f.type("");f.submit();f.render();
 let notice=f.find(n=>n.props?.error?.message);const older=notice.props.error;const dismiss=notice.props.dismiss;expect(f.rename).not.toHaveBeenCalled();
 f.submit();f.render();dismiss(older);f.render();expect(f.find(n=>n.props?.error?.message).props.error).not.toBe(older);
 f.button("Cancel").props.onClick();f.render();
 expect(f.find(n=>n.type==="input").props.value).toBe("Current browser");
 expect(nodes(f.render()).some(n=>n.props?.error)).toBe(false);
});
it("a changed Save retains FEFF and sends the exact name",async()=>{
 const f=fixture();f.type("﻿Name﻿");f.submit();
 await vi.waitFor(()=>expect(f.rename).toHaveBeenCalledWith(client.id,"﻿Name﻿"));
});
it("Revoke Cancel returns to Revoke, but a removed row never receives focus",()=>{
 const f=fixture();f.revokeIcon().props.onClick();f.render();f.button("Cancel").props.onClick();f.render();expect(f.focus).toHaveBeenCalledOnce();
 f.focus.mockClear();f.revokeIcon().props.onClick();f.render();f.store.value!.clients=[];f.button("Cancel").props.onClick();f.render();expect(f.focus).not.toHaveBeenCalled();expect(f.revoke).not.toHaveBeenCalled();
});
it("Close dismisses row validation without a write, retry or draft reset",()=>{
 const f=fixture();f.type("");f.submit();f.render();
 const notice=f.find(n=>n.props?.error?.message);const rendered=notice.type(notice.props);const close=nodes(rendered).find(n=>n.props?.label==="Dismiss error");expect(close).toBeTruthy();close.props.onClick();f.render();
 expect(f.rename).not.toHaveBeenCalled();
 expect(f.find(n=>n.type==="input").props.value).toBe("");
});
