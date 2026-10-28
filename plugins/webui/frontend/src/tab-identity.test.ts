import {it,expect,vi} from "vitest";
import {BrowserAccess} from "./browser-session";
import {browserURL} from "./transport";
it("ordinary reload and copied sessionStorage retain tab, while each load is fresh and replaced Reload clears only this project",()=>{
 const data=new Map<string,string>();const storage={getItem:(k:string)=>data.get(k)??null,setItem:(k:string,v:string)=>{data.set(k,v);},removeItem:(k:string)=>{data.delete(k);}};
 vi.stubGlobal("sessionStorage",storage);
 const entry={projectID:"test-project",publicPrefix:"/p/"};
 const first=new BrowserAccess(entry,"/p/c/n/",fetch);const duplicate=new BrowserAccess(entry,"/p/c/n/",fetch);
 expect(duplicate.tabID).toBe(first.tabID);expect(duplicate.loadID).not.toBe(first.loadID);expect(first.loadID).toMatch(/^[a-f0-9]{32}$/);
 expect([...data.values()]).not.toContain(first.loadID);
 const other=new BrowserAccess({...entry,projectID:"other"},"/p/c/n/",fetch);first.forgetTabID();
 expect(new BrowserAccess(entry,"/p/c/n/",fetch).tabID).not.toBe(first.tabID);
 expect(new BrowserAccess({...entry,projectID:"other"},"/p/c/n/",fetch).tabID).toBe(other.tabID);
 first.dispose();duplicate.dispose();other.dispose();vi.unstubAllGlobals();
});
it("every API resource has one tab/load, retaining ordinary query values",()=>{
 const tab="a".repeat(32),load="b".repeat(32);
 expect(browserURL("/api/v1/messages?limit=3","/c/n/",tab,load)).toBe(`/c/n/api/v1/messages?limit=3&tab=${tab}&load=${load}`);
 expect(browserURL("/api/v1/attachments/a/content?tab=old&load=old","/c/n/",tab,load)).toBe(`/c/n/api/v1/attachments/a/content?tab=${tab}&load=${load}`);
});
