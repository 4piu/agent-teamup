import {afterEach, beforeEach, expect, it, vi} from "vitest";
import {BrowserAccess} from "./browser-session";
import {createBrowserTransport} from "./transport";
import {TrustedClientsStore} from "./trusted-clients";
import {say} from "./words";

const id = `wcl_${"a".repeat(32)}`;
const selfText = "This browser is no longer trusted. Pair it again.";
const externalText = "This browser is not trusted for this project. Pair it again from the project address.";
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), {status});
const accesses: BrowserAccess[] = [];
beforeEach(() => {
  const storage = new Map<string, string>();
  vi.stubGlobal("sessionStorage", {getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value), removeItem: (key: string) => storage.delete(key)});
  vi.spyOn(console, "warn").mockImplementation(() => {});
});
afterEach(() => {for (const access of accesses) access.dispose(); accesses.length = 0; vi.unstubAllGlobals(); vi.restoreAllMocks();});

async function fixture() {
  let revoked = false;
  let receipt!: (response: Response) => void;
  let loseReceipt!: (reason: unknown) => void;
  const pendingReceipt = new Promise<Response>((resolve, reject) => {receipt = resolve; loseReceipt = reject;});
  const fetcher = vi.fn<typeof fetch>(async input => {
    const url = String(input);
    if (url.endsWith("browser-session:alive")) return json({renew_after_ms: 30_000});
    if (url.endsWith("browser-session:activate")) return revoked
      ? json({error: {code: "unauthenticated"}}, 401)
      : json({project_id: "p", client_id: id, csrf_token: "csrf"});
    if (url.endsWith("pairing-code")) return json({error: {code: "unauthenticated"}}, 401);
    if (url.endsWith(":revoke")) {revoked = true; return pendingReceipt;}
    if (url.endsWith("trusted-clients")) return json({revision: 1, current_client_id: id,
      default_expire_after_days: null, clients: [{id, name: "Laptop", state: "active",
        created_at: "2026-11-05T00:00:00Z", last_used_at: "2026-11-05T00:00:00Z",
        last_activated_at: "2026-11-05T00:00:00Z", expire_after_days: null, expires_at: null}]});
    throw new Error(`Unexpected request: ${url}`);
  });
  vi.stubGlobal("fetch", fetcher);
  const access = new BrowserAccess({projectID: "p", publicPrefix: "/p/"}, `/p/c/${"n".repeat(43)}/`, fetcher);
  accesses.push(access);
  await access.start();
  const store = new TrustedClientsStore(createBrowserTransport(access, access.path), () => access.deny());
  await store.load();
  expect(store.value?.current_client_id).toBe(id);
  return {access, store, fetcher, receipt: (status = 200) => receipt(json(status === 200 ? {revision: 2} : {error: {code: "trust_unwritable"}}, status)), loseReceipt: () => loseReceipt(new TypeError("response lost")), external: () => {revoked = true;}};
}

it("P-2 self-revoke keeps its sentence when the stream closes before its successful receipt", async () => {
  const f = await fixture();
  const revoke = f.store.revoke(id);
  await vi.waitFor(() => expect(f.fetcher.mock.calls.some(([url]) => String(url).endsWith(":revoke"))).toBe(true));
  // revokeClient cancels registered streams before it writes this request's receipt.
  // sessionEvents.onerror invokes this exact check on the closed stream.
  await f.access.checkStream();
  await vi.waitFor(() => expect(f.access.state).toBe("denied"));
  expect(say(f.access.error)).toBe(externalText);
  f.receipt();
  await revoke;
  expect(say(f.access.error)).toBe(selfText);
});

it("P-2 receipt-first self-revoke control keeps its sentence", async () => {
  const f = await fixture();
  const revoke = f.store.revoke(id);
  f.receipt();
  await revoke;
  await f.access.checkStream();
  expect(f.access.state).toBe("denied");
  expect(say(f.access.error)).toBe(selfText);
});

it("P-2 external-revoke control keeps the unauthenticated sentence", async () => {
  const f = await fixture();
  f.external();
  await f.access.checkStream();
  await vi.waitFor(() => expect(f.access.state).toBe("denied"));
  expect(say(f.access.error)).toBe(externalText);
});

it.each(["refused", "lost"])("P-2 %s self-revoke receipt cannot claim confirmed self-revocation", async outcome => {
  const f = await fixture();
  const revoke = f.store.revoke(id);
  const rejected = expect(revoke).rejects.toThrow();
  await vi.waitFor(() => expect(f.fetcher.mock.calls.some(([url]) => String(url).endsWith(":revoke"))).toBe(true));
  await f.access.checkStream();
  await vi.waitFor(() => expect(f.access.state).toBe("denied"));
  if (outcome === "refused") f.receipt(500); else f.loseReceipt();
  await rejected;
  expect(say(f.access.error)).toBe(externalText);
});
