import {describe,it,expect,vi} from "vitest";
import {exactTrustJSON,wholeDays,TrustedClientsStore} from "./trusted-clients";
import {HTTPError,type RoomTransport} from "./transport";
const id=`wcl_${"a".repeat(32)}`,client={id,name:"Laptop",created_at:"2026-10-15T00:00:00Z",last_used_at:"2026-10-15T00:00:00Z",last_activated_at:"2026-10-15T00:00:00Z",state:"active",expire_after_days:null,expires_at:null};
const initial={revision:"9007199254740993",default_expire_after_days:null,current_client_id:id,clients:[client]};
describe("trusted browser settings",()=>{
 it("retains full signed-int64 policy/revision without altering numeric text in names",()=>{
  expect(exactTrustJSON('{"revision":9007199254740993,"default_expire_after_days":9223372036854775807,"name":"123 \\\"revision\\\":42"}')).toEqual({revision:"9007199254740993",default_expire_after_days:"9223372036854775807",name:'123 "revision":42'});
  expect(wholeDays("9223372036854775807")).toBe("9223372036854775807");for(const value of ["0","-1","1.5","1e3","9223372036854775808"])expect(()=>wholeDays(value)).toThrow();
 });
 it("encodes exact policy/revision numeric literals and exposes revision conflicts without retry",async()=>{
  const fetchJSON=vi.fn().mockResolvedValueOnce(initial).mockResolvedValueOnce({revision:"9007199254740994",default_expire_after_days:"9223372036854775807"}).mockRejectedValueOnce(new HTTPError(409,{error:{code:"revision_conflict"},current:{...initial,revision:"9007199254740995",clients:[{...client,name:"Changed elsewhere"}]}}));const store=new TrustedClientsStore({fetchJSON}as unknown as RoomTransport,()=>{});await store.load();await store.policy("9223372036854775807");expect(fetchJSON.mock.calls[1][1].body).toBe('{"expected_revision":9007199254740993,"default_expire_after_days":9223372036854775807}');expect(store.value?.default_expire_after_days).toBe("9223372036854775807");await expect(store.rename(id,"Mine")).rejects.toThrow("changed elsewhere");expect(fetchJSON).toHaveBeenCalledTimes(3);expect(store.value?.clients[0].name).toBe("Changed elsewhere");
 });
 it("self-revoke retires only after a successful receipt",async()=>{
  const self=vi.fn(),fetchJSON=vi.fn().mockResolvedValueOnce(initial).mockRejectedValueOnce(new TypeError("network")).mockResolvedValueOnce({revision:"9007199254740994"});const store=new TrustedClientsStore({fetchJSON}as unknown as RoomTransport,self);await store.load();await expect(store.revoke(id)).rejects.toThrow();expect(self).not.toHaveBeenCalled();await store.revoke(id);expect(self).toHaveBeenCalledOnce();expect(store.value?.clients).toEqual([]);
 });
});

it("browser names use the server Unicode whitespace/code-point rule, including allowed FEFF",async()=>{
 const {normalizedBrowserName}=await import("./trusted-clients");expect(normalizedBrowserName("\u00a0Laptop\u2003")).toBe("Laptop");expect(normalizedBrowserName("\ufeffLaptop\ufeff")).toBe("\ufeffLaptop\ufeff");expect(normalizedBrowserName("🙂".repeat(128))).toBe("🙂".repeat(128));expect(()=>normalizedBrowserName("🙂".repeat(129))).toThrow();expect(()=>normalizedBrowserName("a\u0000b")).toThrow();
});

it("read errors clear only their own origin and dismiss only the exact notice",async()=>{
 const fetchJSON=vi.fn().mockRejectedValueOnce(new Error("code failed")).mockResolvedValueOnce(initial).mockResolvedValueOnce({code:"123456"}).mockRejectedValueOnce(new Error("list failed"));
 const store=new TrustedClientsStore({fetchJSON}as unknown as RoomTransport,()=>{});await store.loadCode();const codeError=store.errors.code!;await store.load();expect(store.errors.code).toBe(codeError);await store.loadCode();expect(store.errors.code).toBeUndefined();await store.load();const listError=store.errors.list!;store.dismissError(codeError);expect(store.errors.list).toBe(listError);store.dismissError(listError);expect(store.errors.list).toBeUndefined();expect(fetchJSON).toHaveBeenCalledTimes(4);expect(store.value).toEqual(initial);
});
it("late older reads cannot clear or replace a newer same-origin failure",async()=>{
 let release!:(value:unknown)=>void;const older=new Promise(done=>release=done);const fetchJSON=vi.fn().mockReturnValueOnce(older).mockRejectedValueOnce(new Error("new failure")).mockRejectedValueOnce(new Error("newer failure"));const store=new TrustedClientsStore({fetchJSON}as unknown as RoomTransport,()=>{});
 const first=store.loadCode();await store.loadCode();const prior=store.errors.code!;release({code:"older"});await first;expect(store.errors.code).toBe(prior);await store.loadCode();const latest=store.errors.code!;store.dismissError(prior);expect(store.errors.code).toBe(latest);store.dismissError(latest);expect(store.errors.code).toBeUndefined();
});

it("sets one browser's expiry with exact numeric literals, null for Never, and keeps the server's row",async()=>{
 const stored={...client,expire_after_days:"9223372036854775807",expires_at:null};
 const fetchJSON=vi.fn().mockResolvedValueOnce(initial).mockResolvedValueOnce({revision:"9007199254740994",client:stored}).mockResolvedValueOnce({revision:"9007199254740995",client:{...client,expire_after_days:null}});
 const store=new TrustedClientsStore({fetchJSON}as unknown as RoomTransport,()=>{});await store.load();
 await store.setExpiry(id,"9223372036854775807");
 expect(fetchJSON.mock.calls[1][0]).toBe(`/trusted-clients/${id}`);expect(fetchJSON.mock.calls[1][1].method).toBe("PUT");
 expect(fetchJSON.mock.calls[1][1].body).toBe('{"expected_revision":9007199254740993,"expire_after_days":9223372036854775807}');
 expect(store.value?.clients[0]).toEqual(stored);expect(store.value?.default_expire_after_days).toBeNull();
 await store.setExpiry(id,null);expect(fetchJSON.mock.calls[2][1].body).toBe('{"expected_revision":9007199254740994,"expire_after_days":null}');
 await expect(store.setExpiry(id,"0")).rejects.toThrow();expect(fetchJSON).toHaveBeenCalledTimes(3);
});
it("a rename sends only the name and an expiry change only the expiry",async()=>{
 const fetchJSON=vi.fn().mockResolvedValueOnce(initial).mockResolvedValue({revision:"9007199254740994",client});
 const store=new TrustedClientsStore({fetchJSON}as unknown as RoomTransport,()=>{});await store.load();await store.rename(id,"Mine");
 expect(fetchJSON.mock.calls[1][1].body).toBe('{"expected_revision":9007199254740993,"name":"Mine"}');
});
it("refuses a view whose expiry is not whole days or whose default is old-shaped",()=>{
 const bad=async(view:unknown)=>{const store=new TrustedClientsStore({fetchJSON:async()=>view}as unknown as RoomTransport,()=>{});await store.load();return store.errors.list?.message};
 return Promise.all([bad({...initial,clients:[{...client,expire_after_days:"0"}]}),bad({...initial,clients:[{...client,expire_after_days:7}]}),bad({...initial,default_expire_after_days:"x"}),bad({...initial,default_expire_after_days:undefined})]).then(messages=>{for(const message of messages)expect(message).toBeTruthy()});
});
it("a code view's countdown starts at the monotonic time it arrived",async()=>{
 let now=1234;const view={code:"ABCD-1234",expires_at:"2026-10-17T12:00:00Z",reset_at:"2026-10-17T12:00:00Z",window_ms:600000,remaining_ms:1000,failed_attempts:0,attempts_remaining:10,locked:false};
 const store=new TrustedClientsStore({fetchJSON:async()=>view}as unknown as RoomTransport,()=>{},()=>now);await store.loadCode();expect(store.codeReceivedAt).toBe(1234);now=9999;await store.loadCode();expect(store.codeReceivedAt).toBe(9999);
});

it.each([{},null,{...initial,clients:[null]},{...initial,default_expire_after_days:"invalid"}])("IBF M-103 wrong-shaped list is an unreadable room reply: %j",async(answer)=>{
 const fetchJSON=vi.fn().mockResolvedValueOnce(initial).mockResolvedValueOnce(answer).mockResolvedValueOnce(initial);
 const store=new TrustedClientsStore({fetchJSON} as unknown as RoomTransport,()=>{});
 await store.load();const prior=store.value;await store.load();
 expect(store.value).toBe(prior);
 expect(store.errors.list?.message).toBe("The room had a problem with this. Try again; if it keeps happening, restart the room.");
 expect(store.errors.list?.message).not.toContain("Reload it.");
 await store.load();expect(store.errors.list).toBeUndefined();
});
