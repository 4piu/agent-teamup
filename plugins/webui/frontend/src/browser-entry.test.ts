import {describe, it, expect, vi} from "vitest";
import {locatorKey, validLocator, readLocator, resolveEntry, proveLocator, pairBrowser, uncertainPairingKey, type ProjectEntry} from "./browser-entry";
const namespace = "n".repeat(43), prefix = `/projects/c/${namespace}/`;
const entry: ProjectEntry = {projectID: "prj_test", publicPrefix: prefix};
const id = `wcl_${"a".repeat(32)}`;
const response = (value: unknown, status = 200) => new Response(JSON.stringify(value), {status});
describe("metadata-first entry", () => {
  it("recognizes a legal public prefix ending in c/namespace and its nested actual A", async () => {
    const fetcher = vi.fn<typeof fetch>().mockResolvedValueOnce(response({project_id: entry.projectID, public_prefix: prefix}));
    expect(await resolveEntry(prefix, fetcher)).toEqual({entry});expect(fetcher).toHaveBeenCalledTimes(1);
    const path = `${prefix}c/${namespace}/`;
    fetcher.mockResolvedValueOnce(response({}, 404)).mockResolvedValueOnce(response({project_id: entry.projectID, public_prefix: prefix}));
    expect(await resolveEntry(path, fetcher)).toEqual({entry, authenticatedPath: path});
    expect(fetcher.mock.calls.map(call => call[0])).toEqual([`${prefix}entry`, `${path}entry`, `${prefix}entry`]);
  });
  it("never walks ancestors or reinterprets network/5xx/malformed metadata", async () => {
    for (const value of [response(null), response({}, 500), response({public_prefix: "/wrong/", project_id: "p"})]) {
      const fetcher = vi.fn<typeof fetch>().mockResolvedValue(value);await expect(resolveEntry(prefix, fetcher)).rejects.toThrow();expect(fetcher).toHaveBeenCalledTimes(1);
    }
    const fetcher = vi.fn<typeof fetch>().mockRejectedValue(new TypeError("offline"));await expect(resolveEntry(prefix, fetcher)).rejects.toThrow();expect(fetcher).toHaveBeenCalledTimes(1);
  });
  it("isolates locator keys and rejects foreign, dot, encoded, query and fragment paths", () => {
    expect(locatorKey(entry)).not.toBe(locatorKey({...entry, projectID: "other"}));expect(locatorKey(entry)).not.toBe(locatorKey({...entry, publicPrefix: "/other/"}));
    for (const value of [`https://other.test${prefix}c/${namespace}/`, `${prefix}c/${namespace}/?x=1`,`${prefix}c/${namespace}/#x`,`${prefix}../c/${namespace}/`,`${prefix}c/%2f/`,`//other/c/${namespace}/`,`/other/c/${namespace}/`]) expect(validLocator(value, entry)).toBe(false);
    expect(validLocator(`${prefix}c/${namespace}/`, entry)).toBe(true);
    expect(() => readLocator({getItem: () => {throw new Error("blocked");}} as unknown as Storage, entry)).toThrow("Browser storage is unavailable");
  });
  it("passively proves project identity even though activation_required is always true", async () => {
    const fetcher = vi.fn<typeof fetch>().mockResolvedValueOnce(response({project_id: "wrong", client_id: id, activation_required: true})).mockResolvedValueOnce(response({project_id: entry.projectID, client_id: id, activation_required: true}));
    await expect(proveLocator(`${prefix}c/${namespace}/`,entry,fetcher)).rejects.toThrow("Pair this browser again with the current code.");
    await expect(proveLocator(`${prefix}c/${namespace}/`,entry,fetcher)).resolves.toBeUndefined();
    expect(fetcher.mock.calls.every(call => String(call[0]).endsWith("browser-session"))).toBe(true);
  });
  it("an uncertain pair has exact repair text and exactly one submission", async () => {
    const fetcher = vi.fn<typeof fetch>().mockRejectedValue(new TypeError("lost"));await expect(pairBrowser(entry,"Laptop","ABCD-EFGH",fetcher)).rejects.toThrow("Pairing may have worked. Go back to the project, or enter the new code.");expect(fetcher).toHaveBeenCalledTimes(1);
    expect(JSON.parse(String(fetcher.mock.calls[0][1]?.body))).toEqual({name:"Laptop",code:"ABCD-EFGH"});
  });
});

it("auth errors keep safe launcher reasons without status suffixes or invented network denial",async()=>{
 const {authMessage}=await import("./browser-entry");const {HTTPError,TransportResponseLostError}=await import("./transport");
 expect(authMessage(new HTTPError(401,{error:{message:"Pair this browser again."}}),"Could not connect.")).toBe("Pair this browser again.");expect(authMessage(new HTTPError(500),"Could not connect.")).toBe("Could not connect.");expect(authMessage(new TransportResponseLostError(),"Could not connect.")).toBe("Could not connect.");
});
it("a definitive pre-commit pairing failure is not mislabeled as an uncertain success",async()=>{
 const {HTTPError}=await import("./transport");
 for(const [code,status] of [["trust_unwritable",500],["pairing_unavailable",500],["stopping",503]] as const){const fetcher=vi.fn<typeof fetch>().mockResolvedValue(response({error:{code,message:"This browser was not paired."}},status));await expect(pairBrowser(entry,"Laptop","ABCD-EFGH",fetcher)).rejects.toBeInstanceOf(HTTPError);expect(fetcher).toHaveBeenCalledTimes(1);}
 const uncertain=vi.fn<typeof fetch>().mockResolvedValue(response({error:{code:"unknown_proxy_failure"}},502));await expect(pairBrowser(entry,"Laptop","ABCD-EFGH",uncertain)).rejects.toMatchObject({text:{key:uncertainPairingKey}});expect(uncertain).toHaveBeenCalledTimes(1);
});

it("malformed pairing success has the frozen uncertainty repair, never a property exception",async()=>{
 for(const body of [null,{},[]]){const fetcher=vi.fn<typeof fetch>().mockResolvedValue(response(body));await expect(pairBrowser(entry,"Laptop","ABCD-EFGH",fetcher)).rejects.toMatchObject({text:{key:uncertainPairingKey}});expect(fetcher).toHaveBeenCalledTimes(1);}
});

it("PLAINWORDS P-7 entry failures carry safe repair sentences",async()=>{
 await expect(resolveEntry("/not-a-project/",vi.fn<typeof fetch>().mockResolvedValue(response({},404)))).rejects.toThrow("This isn't a Teamup project address. Open the address Teamup printed when it started.");
 await expect(resolveEntry(prefix,vi.fn<typeof fetch>().mockResolvedValue(response({})))).rejects.toThrow("Could not connect. Try the project address again.");
 await expect(proveLocator(`${prefix}c/${namespace}/`,entry,vi.fn<typeof fetch>().mockResolvedValue(response({project_id:"other",client_id:id,activation_required:true})))).rejects.toThrow("Pair this browser again with the current code.");
});
