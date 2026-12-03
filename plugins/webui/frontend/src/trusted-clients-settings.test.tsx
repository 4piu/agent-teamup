import {beforeEach, expect, it, vi} from "vitest";
import {OwnWording} from "./failure";
const hooks=vi.hoisted(()=>({slots:[] as any[],cursor:0,effects:[] as (()=>void)[]}));
vi.mock("react",async importOriginal=>({...await importOriginal<typeof import("react")>(),
 useState:(initial:any)=>{const i=hooks.cursor++;if(!(i in hooks.slots))hooks.slots[i]=typeof initial==="function"?initial():initial;return[hooks.slots[i],(value:any)=>{hooks.slots[i]=typeof value==="function"?value(hooks.slots[i]):value}]},
 useRef:(initial:any)=>{const i=hooks.cursor++;if(!(i in hooks.slots))hooks.slots[i]={current:initial};return hooks.slots[i]},
 useEffect:()=>{},
 useId:()=>"client-name",
 useLayoutEffect:(effect:()=>void)=>{hooks.effects.push(effect)}
}));
import {ClientRow, ExpiryControl} from "./trusted-clients-settings";
import type {TrustedClientsStore} from "./trusted-clients";
import {Button,IconButton,Input,Popover} from "./ui";
const client={id:`wcl_${"a".repeat(32)}`,name:"Current browser",created_at:"2026-10-15T00:00:00Z",last_used_at:"2026-10-15T00:00:00Z",last_activated_at:"2026-10-15T00:00:00Z",state:"active",expire_after_days:"7" as string|null,expires_at:"2026-10-22T00:00:00Z" as string|null};
function nodes(tree:any):any[]{if(!tree)return[];if(Array.isArray(tree))return tree.flatMap(nodes);if(typeof tree!=="object")return[];return[tree,...nodes(tree.props?.children)]}
function fixture(row=client){
 const rename=vi.fn(async()=>{}),revoke=vi.fn(async()=>{}),setExpiry=vi.fn(async(_id:string,_days:string|null)=>{});const store={value:{clients:[row]},rename,revoke,setExpiry} as unknown as TrustedClientsStore;
 const focus=vi.fn();let tree:any;
 const render=()=>{hooks.cursor=0;hooks.effects=[];tree=ClientRow({client:row,current:true,store});for(const node of nodes(tree)){if(node.props?.ref){node.props.ref.current={isConnected:true,focus}}}for(const effect of hooks.effects)effect();return tree};
 const find=(predicate:(n:any)=>boolean)=>{const n=nodes(tree).find(predicate);expect(n).toBeTruthy();return n};
 const has=(predicate:(n:any)=>boolean)=>nodes(tree).some(predicate);
 const type=(value:string)=>{find(n=>n.type===Input).props.onChange({target:{value}});render()};
 const submit=()=>find(n=>n.type==="form").props.onSubmit({preventDefault(){}});
 const button=(label:string)=>find(n=>n.type===Button&&n.props.children===label);
 const icon=(label:string)=>find(n=>n.type===IconButton&&n.props.label===label);
 const startRename=()=>{icon("Rename Current browser").props.onClick();render()};
 render();return{render,find,has,type,submit,button,icon,startRename,store,rename,revoke,setExpiry,focus};
}
beforeEach(()=>{hooks.slots=[];hooks.cursor=0;hooks.effects=[]});
it("U-3 Rename opens the name in place with Save and Cancel; Escape closes it",()=>{
 const f=fixture();
 expect(f.has(n=>n.type===Input)).toBe(false);
 f.startRename();
 expect(f.find(n=>n.type===Input).props.value).toBe("Current browser");
 expect(f.button("Save").props.disabled).toBe(true);
 expect(f.focus).toHaveBeenCalled();
 f.type("Renamed");
 expect(f.button("Save").props.disabled).toBe(false);
 const event={key:"Escape",preventDefault:vi.fn(),stopPropagation:vi.fn()};
 f.find(n=>n.props?.className==="trusted-browser-row").props.onKeyDown(event);f.render();
 expect(event.stopPropagation).toHaveBeenCalled();
 expect(f.has(n=>n.type===Input)).toBe(false);
 expect(f.icon("Rename Current browser")).toBeTruthy();
 expect(f.rename).not.toHaveBeenCalled();
});
it("U-3 Escape keeps a pending rename open until the save completes", async () => {
 const f = fixture();
 let completeSave!: () => void;
 f.rename.mockImplementationOnce(() => new Promise<void>(resolve => { completeSave = resolve; }));
 f.startRename();
 f.type("Renamed");
 f.submit();
 f.render();
 const event = {key: "Escape", preventDefault: vi.fn(), stopPropagation: vi.fn()};
 f.find(n => n.props?.className === "trusted-browser-row").props.onKeyDown(event);
 f.render();
 expect(event.preventDefault).toHaveBeenCalled();
 expect(event.stopPropagation).toHaveBeenCalled();
 expect(f.find(n => n.type === Input).props.value).toBe("Renamed");
 completeSave();
 await vi.waitFor(() => { f.render(); expect(f.has(n => n.type === Input)).toBe(false); });
});
it("a name that normalizes to the saved one skips the PUT and resets the box",()=>{
 const f=fixture();f.startRename();f.type(" Current browser ");f.submit();f.render();
 expect(f.rename).not.toHaveBeenCalled();
 expect(f.has(n=>n.type===Input)).toBe(false);
 expect(f.has(n=>n.type===Button&&n.props.children==="Save")).toBe(false);
});
it("Cancel restores the saved name and clears validation; a stale dismissal cannot clear a newer error",async()=>{
 const f=fixture();f.startRename();f.type("");f.submit();f.render();
 let notice=f.find(n=>n.props?.error?.message);const older=notice.props.error;const dismiss=notice.props.dismiss;expect(f.rename).not.toHaveBeenCalled();
 f.submit();f.render();dismiss(older);f.render();expect(f.find(n=>n.props?.error?.message).props.error).not.toBe(older);
 f.button("Cancel").props.onClick();f.render();
 expect(f.has(n=>n.type===Input)).toBe(false);
 expect(nodes(f.render()).some(n=>n.props?.error)).toBe(false);
});
it("a changed Save retains FEFF and sends the exact name",async()=>{
 const f=fixture();f.startRename();f.type("﻿Name﻿");f.submit();
 await vi.waitFor(()=>expect(f.rename).toHaveBeenCalledWith(client.id,"﻿Name﻿"));
 f.render();expect(f.has(n=>n.type===Input)).toBe(false);
});
it("U-3 Revoke uses the destructive Dialog and returns focus to its trigger",()=>{
 const f=fixture();f.icon("Revoke Current browser").props.onClick();f.render();const dialog=f.find(n=>n.props?.confirmLabel==="Revoke");
 expect(dialog.props.confirmVariant).toBe("destructive");expect(dialog.props.returnTo.current).toBeTruthy();dialog.props.onClose();f.render();expect(f.revoke).not.toHaveBeenCalled();
});
it("Close dismisses row validation without a write, retry or draft reset",()=>{
 const f=fixture();f.startRename();f.type("");f.submit();f.render();
 const notice=f.find(n=>n.props?.error?.message);const rendered=notice.type(notice.props);const alert=nodes(rendered).find(n=>n.props?.title==="Couldn't update browser access");expect(alert).toBeTruthy();alert.props.onDismiss();f.render();
 expect(f.rename).not.toHaveBeenCalled();
 expect(f.find(n=>n.type===Input).props.value).toBe("");
});

const expiryControl=(f:ReturnType<typeof fixture>)=>f.find(n=>n.type===ExpiryControl);
it("W-3 Change opens a popover with the switch and After for that browser, and the row says how it is revoked",()=>{
 const f=fixture();const popover=f.find(n=>n.type===Popover);
 expect(popover.props.label).toBe("Automatic revocation for Current browser");
 expect(popover.props.trigger.props.label).toBe("Automatic revocation for Current browser");
 expect(expiryControl(f).props.days).toBe("7");
 expect(expiryControl(f).props.switchLabel).toBe("Automatically revoke if inactive");
 const facts=f.find(n=>n.props?.className==="trusted-browser-times");
 expect(facts.props.children.props.children.at(-1)).toBe(" · Revoked after 7 days inactive");
 expect(facts.props.children.props.children.join("")).not.toContain("used");
});
it("a browser that is not revoked automatically says so; the control gets its stored value",()=>{
 const never=fixture({...client,expire_after_days:null,expires_at:null});
 expect(never.find(n=>n.props?.className==="trusted-browser-times").props.children.props.children.at(-1)).toBe(" · Not revoked automatically");
 expect(expiryControl(never).props.days).toBeNull();
});
it("W-3 changing the switch or After saves at once for that browser, null when off",async()=>{
 const f=fixture();
 expiryControl(f).props.onSave("30");await vi.waitFor(()=>expect(f.setExpiry).toHaveBeenLastCalledWith(client.id,"30"));await new Promise(done=>setTimeout(done));
 expiryControl(f).props.onSave(null);await vi.waitFor(()=>expect(f.setExpiry).toHaveBeenLastCalledWith(client.id,null));await new Promise(done=>setTimeout(done));
 expect(f.setExpiry).toHaveBeenCalledTimes(2);
});
it("a failed expiry save shows its notice and preserves the stored expiry",async()=>{
 const f=fixture();f.setExpiry.mockRejectedValueOnce(new OwnWording("Trusted browsers changed elsewhere. Review the list and try again."));
 expiryControl(f).props.onSave("90");
 await vi.waitFor(()=>{f.render();expect(f.find(n=>n.props?.error?.message).props.error.message).toBe("Trusted browsers changed elsewhere. Review the list and try again.")});
 expect(f.find(n=>n.props?.className==="trusted-browser-times").props.children.props.children.at(-1)).toBe(" · Revoked after 7 days inactive");
 expect(expiryControl(f).props.days).toBe("7");
});

it("AT-480 the row ends with three icon buttons: Rename, Automatic revocation, Revoke, each named for its browser with the short tooltip",()=>{
 const f=fixture();
 const tip=(b:any)=>[b.props.icon,b.props.label,b.props["data-tooltip"]];
 expect(tip(f.icon("Rename Current browser"))).toEqual(["pencil","Rename Current browser","Rename"]);
 expect(tip(f.find(n=>n.type===Popover).props.trigger)).toEqual(["timer","Automatic revocation for Current browser","Automatic revocation"]);
 expect(tip(f.icon("Revoke Current browser"))).toEqual(["logOut","Revoke Current browser","Revoke"]);
});
it("AT-480 renaming swaps Rename for Save and Cancel; Revoke stays",async()=>{
 const f=fixture();
 f.startRename();
 expect(f.has(n=>n.type===IconButton&&n.props.icon==="pencil")).toBe(false);
 expect(f.button("Save")).toBeTruthy();expect(f.button("Cancel")).toBeTruthy();
 expect(f.icon("Revoke Current browser").props.disabled).toBe(false);
});
