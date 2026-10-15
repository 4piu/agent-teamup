import {describe,it,expect,vi} from "vitest";
import {exactTrustJSON,wholeDays,TrustedClientsStore} from "./trusted-clients";
import {HTTPError,type RoomTransport} from "./transport";
const id=`wcl_${"a".repeat(32)}`,client={id,name:"Laptop",created_at:"2026-10-15T00:00:00Z",last_used_at:"2026-10-15T00:00:00Z",last_activated_at:"2026-10-15T00:00:00Z",state:"active"};
const initial={revision:"9007199254740993",inactivity_days:null,current_client_id:id,clients:[client]};
describe("trusted browser settings",()=>{
 it("retains full signed-int64 policy/revision without altering numeric text in names",()=>{
  expect(exactTrustJSON('{"revision":9007199254740993,"inactivity_days":9223372036854775807,"name":"123 \\\"revision\\\":42"}')).toEqual({revision:"9007199254740993",inactivity_days:"9223372036854775807",name:'123 "revision":42'});
  expect(wholeDays("9223372036854775807")).toBe("9223372036854775807");for(const value of ["0","-1","1.5","1e3","9223372036854775808"])expect(()=>wholeDays(value)).toThrow();
 });
 it("encodes exact policy/revision numeric literals and exposes revision conflicts without retry",async()=>{
  const fetchJSON=vi.fn().mockResolvedValueOnce(initial).mockResolvedValueOnce({revision:"9007199254740994",inactivity_days:"9223372036854775807"}).mockRejectedValueOnce(new HTTPError(409,{error:{code:"revision_conflict"},current:{...initial,revision:"9007199254740995",clients:[{...client,name:"Changed elsewhere"}]}}));const store=new TrustedClientsStore({fetchJSON}as unknown as RoomTransport,()=>{});await store.load();await store.policy("9223372036854775807");expect(fetchJSON.mock.calls[1][1].body).toBe('{"expected_revision":9007199254740993,"inactivity_days":9223372036854775807}');await expect(store.rename(id,"Mine")).rejects.toThrow("changed elsewhere");expect(fetchJSON).toHaveBeenCalledTimes(3);expect(store.value?.clients[0].name).toBe("Changed elsewhere");
 });
 it("self-revoke retires only after a successful receipt",async()=>{
  const self=vi.fn(),fetchJSON=vi.fn().mockResolvedValueOnce(initial).mockRejectedValueOnce(new TypeError("network")).mockResolvedValueOnce({revision:"9007199254740994"});const store=new TrustedClientsStore({fetchJSON}as unknown as RoomTransport,self);await store.load();await expect(store.revoke(id)).rejects.toThrow();expect(self).not.toHaveBeenCalled();await store.revoke(id);expect(self).toHaveBeenCalledOnce();expect(store.value?.clients).toEqual([]);
 });
});

it("browser names use the server Unicode whitespace/code-point rule, including allowed FEFF",async()=>{
 const {normalizedBrowserName}=await import("./trusted-clients");expect(normalizedBrowserName("\u00a0Laptop\u2003")).toBe("Laptop");expect(normalizedBrowserName("\ufeffLaptop\ufeff")).toBe("\ufeffLaptop\ufeff");expect(normalizedBrowserName("🙂".repeat(128))).toBe("🙂".repeat(128));expect(()=>normalizedBrowserName("🙂".repeat(129))).toThrow();expect(()=>normalizedBrowserName("a\u0000b")).toThrow();
});
