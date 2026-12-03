import {describe, expect, it} from "vitest";
import {say, words} from "./words";
import {effectiveOrder, moveAnnouncement, moveTo, refreshOnFocus, SidebarOrderStore, type SidebarOrder} from "./sidebar-order";
import {HTTPError, TransportResponseLostError, type RoomRequestInit, type RoomTransport} from "./transport";

const item = (id: string) => ({id, name: id});
const ids = (list: {id: string}[]) => list.map((entry) => entry.id);

describe("the effective order", () => {
  const today = ["a", "b", "c", "d"].map(item);
  it("is today's order when nothing is saved", () => { expect(ids(effectiveOrder(today, []))).toEqual(["a", "b", "c", "d"]); });
  it("puts saved IDs first, in saved order", () => { expect(ids(effectiveOrder(today, ["c", "a"]))).toEqual(["c", "a", "b", "d"]); });
  it("appends new items at the end, in today's order", () => { expect(ids(effectiveOrder(today, ["b", "a", "c"]))).toEqual(["b", "a", "c", "d"]); });
  it("skips saved IDs that no longer exist, deleted or archived", () => { expect(ids(effectiveOrder(today, ["gone", "d", "also_gone", "a"]))).toEqual(["d", "a", "b", "c"]); });
  it("shows an ID listed twice once", () => { expect(ids(effectiveOrder(today, ["b", "b", "a"]))).toEqual(["b", "a", "c", "d"]); });
  it("keeps positions when the list is filtered or an item is renamed", () => {
    const saved = ["d", "b", "a", "c"];
    const full = effectiveOrder(today, saved);
    const filtered = full.filter((entry) => entry.id !== "b");
    expect(ids(filtered)).toEqual(["d", "a", "c"]);
    expect(ids(effectiveOrder(today.map((entry) => entry.id === "a" ? {...entry, name: "Renamed"} : entry), saved))).toEqual(ids(full));
  });
});

describe("moving", () => {
  it("moves up, down and to a position, and stays put at an edge", () => {
    expect(moveTo(["a", "b", "c"], "b", 0)).toEqual(["b", "a", "c"]);
    expect(moveTo(["a", "b", "c"], "b", 2)).toEqual(["a", "c", "b"]);
    expect(moveTo(["a", "b", "c"], "a", 2)).toEqual(["b", "c", "a"]);
    expect(moveTo(["a", "b", "c"], "c", 0)).toEqual(["c", "a", "b"]);
    const same = ["a", "b", "c"];
    expect(moveTo(same, "a", -1)).toBe(same);
    expect(moveTo(same, "c", 5)).toBe(same);
    expect(moveTo(same, "x", 1)).toBe(same);
  });
  it("announces the neighbour it now sits above, or below at the end", () => {
    const name = (id: string) => `#${id}`;
    expect(say(moveAnnouncement(["core", "webui", "ops"], "core", name))).toBe("Moved #core above #webui");
    expect(say(moveAnnouncement(["webui", "core"], "core", name))).toBe("Moved #core below #webui");
    expect(say(moveAnnouncement(["core"], "core", name))).toBe("Moved #core");
  });
});

class FakeTransport implements RoomTransport {
  server: SidebarOrder = {revision: 0, channels: [], members: []};
  puts: unknown[] = [];
  gets = 0;
  failNext?: unknown;
  gate?: Promise<void>;
  async fetchJSON<T>(path: string, init?: RoomRequestInit): Promise<T> {
    expect(path).toBe("/sidebar-order");
    if (init?.method === "PUT") {
      this.puts.push(JSON.parse(String(init.body)));
      if (this.gate) await this.gate;
      if (this.failNext) { const error = this.failNext; this.failNext = undefined; throw error; }
      const body = JSON.parse(String(init.body));
      this.server = {revision: this.server.revision + 1, channels: body.channels, members: body.members};
      return structuredClone(this.server) as T;
    }
    this.gets++;
    return structuredClone(this.server) as T;
  }
  events(): never { throw new Error("not used"); }
  later(): number { return 0; }
  cancelLater(): void {}
}

describe("the order store", () => {
  it("reads the saved order on load", async () => {
    const transport = new FakeTransport();
    transport.server = {revision: 4, channels: ["c2", "c1"], members: ["m1"]};
    const store = new SidebarOrderStore(transport);
    expect(store.current()).toEqual({revision: 0, channels: [], members: []});
    await store.load();
    expect(store.current()).toEqual({revision: 4, channels: ["c2", "c1"], members: ["m1"]});
    expect(transport.gets).toBe(1);
  });

  it("shows a move at once, then confirms it from its own response", async () => {
    const transport = new FakeTransport();
    let release!: () => void;
    transport.gate = new Promise<void>((resolve) => { release = resolve; });
    const store = new SidebarOrderStore(transport);
    const saved = store.save("channels", ["c2", "c1"], "Moved #two above #one");
    // Optimistic: the new order shows before the server answers, and controls are held.
    expect(store.current().channels).toEqual(["c2", "c1"]);
    expect(store.busy()).toBe(true);
    release();
    await saved;
    expect(store.busy()).toBe(false);
    expect(store.current()).toEqual({revision: 1, channels: ["c2", "c1"], members: []});
    expect(say(store.announcement())).toBe("Moved #two above #one");
    expect(transport.puts).toEqual([{expected_revision: 0, channels: ["c2", "c1"], members: []}]);
    expect(transport.gets).toBe(0);
  });

  it("sends the other list as saved, and the expected revision of the last response", async () => {
    const transport = new FakeTransport();
    const store = new SidebarOrderStore(transport);
    await store.save("channels", ["c1"], "x");
    await store.save("members", ["m2", "m1"], "y");
    expect(transport.puts[1]).toEqual({expected_revision: 1, channels: ["c1"], members: ["m2", "m1"]});
  });

  it("rolls back to the previous order with a plain sentence, never the server's text, on a failure", async () => {
    const transport = new FakeTransport();
    const store = new SidebarOrderStore(transport);
    await store.save("channels", ["c1", "c2"], "ok");
    transport.failNext = new HTTPError(413, {error: {code: "order_too_large", message: "The order list is larger than the 256 KiB limit; the saved order is unchanged.", details: {limit_bytes: 262144}}});
    await store.save("channels", ["c2", "c1"], "no");
    expect(store.current().channels).toEqual(["c1", "c2"]);
    expect({...store.notice(), text: say(store.notice()?.text)}).toEqual({kind: "channels", text: "This is over the 256 KB limit."});
    expect(store.announcement()).toBeUndefined();
    expect(store.busy()).toBe(false);
  });

  it("applies the current order on a conflict, with its notice, and does not retry by itself", async () => {
    const transport = new FakeTransport();
    const store = new SidebarOrderStore(transport);
    transport.failNext = new HTTPError(409, {error: {code: "revision_conflict", message: "changed"}, current: {revision: 7, channels: ["x", "y"], members: ["z"]}});
    await store.save("members", ["m2", "m1"], "moved");
    expect(store.current()).toEqual({revision: 7, channels: ["x", "y"], members: ["z"]});
    expect(store.notice()).toEqual({kind: "members", text: words("sidebar.conflict")});
    expect(transport.puts).toHaveLength(1);
    // The repeated move then goes out against the new revision.
    await store.save("members", ["m1", "z"], "moved again");
    expect(transport.puts[1]).toMatchObject({expected_revision: 7});
  });

  it("re-reads after a lost response, since the result is unknown, and says so", async () => {
    const transport = new FakeTransport();
    transport.server = {revision: 2, channels: ["a"], members: []};
    const store = new SidebarOrderStore(transport);
    transport.failNext = new TransportResponseLostError();
    await store.save("channels", ["b", "a"], "moved");
    expect(transport.gets).toBe(1);
    expect(store.current().channels).toEqual(["a"]);
    expect(say(store.notice()?.text)).toMatch(/could not be confirmed/);
  });

  it("holds a second move while one is in flight", async () => {
    const transport = new FakeTransport();
    let release!: () => void;
    transport.gate = new Promise<void>((resolve) => { release = resolve; });
    const store = new SidebarOrderStore(transport);
    const first = store.save("channels", ["c2", "c1"], "first");
    await store.save("channels", ["c1", "c2"], "second");
    release();
    await first;
    expect(transport.puts).toHaveLength(1);
    expect(store.current().channels).toEqual(["c2", "c1"]);
  });

  it("applies documents forward only, and a refresh never interrupts a save", async () => {
    const transport = new FakeTransport();
    const store = new SidebarOrderStore(transport);
    transport.server = {revision: 5, channels: ["new"], members: []};
    await store.load();
    transport.server = {revision: 3, channels: ["stale"], members: []};
    await store.load();
    expect(store.current().channels).toEqual(["new"]);
    let release!: () => void;
    transport.gate = new Promise<void>((resolve) => { release = resolve; });
    const saving = store.save("channels", ["a"], "x");
    const before = transport.gets;
    await store.load();
    expect(transport.gets).toBe(before);
    release();
    await saving;
  });

  it("keeps what it shows when a read fails, and notifies on every change", async () => {
    const transport = new FakeTransport();
    const store = new SidebarOrderStore(transport);
    let calls = 0;
    store.subscribe(() => { calls++; });
    transport.fetchJSON = async () => { throw new Error("offline"); };
    await store.load();
    expect(store.current().revision).toBe(0);
    expect(calls).toBe(0);
    store.dismissNotice();
    store.clearAnnouncement();
    expect(calls).toBe(0);
  });
});

describe("refreshing", () => {
  it("loads on initial load and again each time the window gains focus, until stopped", async () => {
    const transport = new FakeTransport();
    const store = new SidebarOrderStore(transport);
    const listeners = new Map<string, () => void>();
    const target = {addEventListener: (name: string, listener: () => void) => { listeners.set(name, listener); }, removeEventListener: (name: string) => { listeners.delete(name); }};
    await store.load();
    expect(transport.gets).toBe(1);
    const stop = refreshOnFocus(store, target as never);
    transport.server = {revision: 3, channels: ["x"], members: []};
    listeners.get("focus")!();
    await Promise.resolve(); await Promise.resolve();
    expect(transport.gets).toBe(2);
    expect(store.current().channels).toEqual(["x"]);
    stop();
    expect(listeners.has("focus")).toBe(false);
  });
});
