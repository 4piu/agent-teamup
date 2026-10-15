import {beforeEach, expect, it, vi} from "vitest";
const hooks=vi.hoisted(()=>({slots:[] as any[],cursor:0,effects:[] as (()=>void)[]}));
vi.mock("react",async importOriginal=>({...await importOriginal<typeof import("react")>(),
 useState:(initial:any)=>{const i=hooks.cursor++;if(!(i in hooks.slots))hooks.slots[i]=typeof initial==="function"?initial():initial;return[hooks.slots[i],(value:any)=>{hooks.slots[i]=typeof value==="function"?value(hooks.slots[i]):value}];},
 useRef:(initial:any)=>{const i=hooks.cursor++;if(!(i in hooks.slots))hooks.slots[i]={current:initial};return hooks.slots[i]},
 useLayoutEffect:(effect:()=>void)=>{hooks.effects.push(effect)}
}));
import {ClientRow} from "./trusted-clients-settings";
import type {TrustedClientsStore} from "./trusted-clients";
const client={id:`wcl_${"a".repeat(32)}`,name:"Current browser",created_at:"2026-10-15T00:00:00Z",last_used_at:"2026-10-15T00:00:00Z",last_activated_at:"2026-10-15T00:00:00Z",state:"active"};
function nodes(tree:any):any[]{if(!tree)return[];if(Array.isArray(tree))return tree.flatMap(nodes);if(typeof tree!=="object")return[];return[tree,...nodes(tree.props?.children)]}
function fixture(){
 const rename=vi.fn(async()=>{}),revoke=vi.fn(async()=>{});const store={value:{clients:[client]},rename,revoke} as unknown as TrustedClientsStore;
 const focus={rename:vi.fn(),revoke:vi.fn()};let tree:any;
 const render=()=>{hooks.cursor=0;hooks.effects=[];tree=ClientRow({client,current:true,store});for(const node of nodes(tree)){if(node.props?.buttonRef){node.props.buttonRef.current={isConnected:true,focus:node.props.label.startsWith("Rename")?focus.rename:focus.revoke}}}for(const effect of hooks.effects)effect();return tree};
 const find=(predicate:(n:any)=>boolean)=>{const n=nodes(tree).find(predicate);expect(n).toBeTruthy();return n};
 const trigger=(prefix:string)=>find(n=>n.props?.label?.startsWith(prefix)).props.onClick();
 const cancel=()=>find(n=>n.type==="button"&&n.props.children==="Cancel").props.onClick();
 const submit=()=>find(n=>n.type==="form").props.onSubmit({preventDefault(){}});
 render();return{render,find,trigger,cancel,submit,store,rename,revoke,focus};
}
beforeEach(()=>{hooks.slots=[];hooks.cursor=0;hooks.effects=[]});
it("normalized unchanged Save skips PUT and restores the Rename action after commit",async()=>{
 const f=fixture();f.trigger("Rename");f.render();f.find(n=>n.type==="input").props.onChange({target:{value:"\u2003Current browser\u2003"}});f.render();f.submit();f.render();expect(f.rename).not.toHaveBeenCalled();expect(f.focus.rename).toHaveBeenCalledOnce();
});
it("Cancel clears validation and restores Rename; stale dismissal cannot clear a newer error",async()=>{
 const f=fixture();f.trigger("Rename");f.render();f.find(n=>n.type==="input").props.onChange({target:{value:""}});f.render();f.submit();f.render();let notice=f.find(n=>n.props?.error?.message);const older=notice.props.error;const dismiss=notice.props.dismiss;expect(f.rename).not.toHaveBeenCalled();
 f.submit();f.render();dismiss(older);f.render();expect(f.find(n=>n.props?.error?.message).props.error).not.toBe(older);
 f.cancel();f.render();expect(f.focus.rename).toHaveBeenCalledOnce();expect(nodes(f.render()).some(n=>n.props?.error)).toBe(false);
});
it("changed Save retains FEFF and restores Rename only while the row survives",async()=>{
 const f=fixture();f.trigger("Rename");f.render();f.find(n=>n.type==="input").props.onChange({target:{value:"\ufeffName\ufeff"}});f.render();f.submit();await vi.waitFor(()=>expect(f.rename).toHaveBeenCalledWith(client.id,"\ufeffName\ufeff"));await Promise.resolve();f.render();expect(f.focus.rename).toHaveBeenCalledOnce();
});
it("Revoke Cancel returns to Revoke but removed rows never receive focus",()=>{
 const f=fixture();f.trigger("Revoke");f.render();f.cancel();f.render();expect(f.focus.revoke).toHaveBeenCalledOnce();
 f.trigger("Rename");f.render();f.store.value!.clients=[];f.cancel();f.render();expect(f.focus.rename).not.toHaveBeenCalled();expect(f.revoke).not.toHaveBeenCalled();
});
it("Close dismisses row validation without a write, retry or draft reset",()=>{
 const f=fixture();f.trigger("Rename");f.render();f.find(n=>n.type==="input").props.onChange({target:{value:""}});f.render();f.submit();f.render();
 const notice=f.find(n=>n.props?.error?.message);const rendered=notice.type(notice.props);const close=nodes(rendered).find(n=>n.props?.label==="Dismiss error");expect(close).toBeTruthy();close.props.onClick();f.render();expect(nodes(f.render()).some(n=>n.props?.error)).toBe(false);expect(f.find(n=>n.type==="input").props.value).toBe("");expect(f.rename).not.toHaveBeenCalled();expect(f.revoke).not.toHaveBeenCalled();
});
