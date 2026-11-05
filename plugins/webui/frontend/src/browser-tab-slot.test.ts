import {afterEach, expect, it, vi} from "vitest";
import {acquireBrowserTabSlot} from "./browser-tab-slot";

// A lock stays held until its callback settles, just like the browser API.
function lockManager(): LockManager {
  const held = new Set<string>();
  const queues = new Map<string, (() => void)[]>();
  const manager = {
    request(name: string, options: LockOptions, callback: (lock: Lock | null) => unknown) {
      if (options.ifAvailable && options.signal) return Promise.reject(new DOMException("ifAvailable cannot use signal", "NotSupportedError"));
      return new Promise<void>((resolve, reject) => {
        const abort = () => {const queue = queues.get(name);if (queue) queues.set(name, queue.filter(item => item !== run));reject(options.signal?.reason);};
        const run = () => {
          options.signal?.removeEventListener("abort", abort);
          if (options.signal?.aborted) {reject(options.signal.reason);return;}
          held.add(name);
          Promise.resolve(callback({name, mode: "exclusive"})).then(() => {
            held.delete(name);resolve();queues.get(name)?.shift()?.();
          }, reject);
        };
        if (options.signal?.aborted) {reject(options.signal.reason);return;}
        if (!held.has(name)) run();
        else if (options.ifAvailable) {Promise.resolve(callback(null)).then(() => resolve(), reject);}
        else {queues.set(name, [...(queues.get(name) ?? []), run]);options.signal?.addEventListener("abort", abort, {once: true});}
      });
    }
  };
  return manager as unknown as LockManager;
}
const entry = {projectID: "p", publicPrefix: "/project/"};
afterEach(() => vi.unstubAllGlobals());

it("admits four tabs and admits the fifth when any slot closes, without starting it while waiting", async () => {
  const locks = lockManager(), signal = new AbortController().signal, waiting = vi.fn();
  const releases = [];
  for (let index = 0; index < 4; index++) releases.push(await acquireBrowserTabSlot(entry, waiting, signal, locks));
  expect(waiting).not.toHaveBeenCalled();
  let connected = false;
  const fifth = acquireBrowserTabSlot(entry, waiting, signal, locks).then(release => {connected = true;return release;});
  await vi.waitFor(() => expect(waiting).toHaveBeenCalledOnce());
  expect(connected).toBe(false);
  releases[2]();
  const releaseFifth = await fifth;
  expect(connected).toBe(true);
  releases.forEach(release => release());releaseFifth();
  for (let index = 0; index < 4; index++) releases[index] = await acquireBrowserTabSlot(entry, waiting, signal, locks);
  expect(waiting).toHaveBeenCalledOnce();
  releases.forEach(release => release());
});

it("keeps projects independent and releases cancelled waiters", async () => {
  const locks = lockManager(), lifetime = new AbortController(), waiting = vi.fn(), releases = [];
  for (let index = 0; index < 4; index++) releases.push(await acquireBrowserTabSlot(entry, waiting, lifetime.signal, locks));
  const other = await acquireBrowserTabSlot({...entry, projectID: "other"}, waiting, lifetime.signal, locks);
  expect(waiting).not.toHaveBeenCalled();
  const pending = new AbortController();
  const fifth = acquireBrowserTabSlot(entry, waiting, pending.signal, locks);
  const refused = expect(fifth).rejects.toThrow();
  await vi.waitFor(() => expect(waiting).toHaveBeenCalledOnce());
  pending.abort();await refused;
  releases.forEach(release => release());other();
  const release = await acquireBrowserTabSlot(entry, waiting, lifetime.signal, locks);
  expect(waiting).toHaveBeenCalledOnce();release();
});

it("allows every tab when Web Locks are unavailable", async () => {
  vi.stubGlobal("navigator", {});
  const waiting = vi.fn();
  for (let index = 0; index < 5; index++) (await acquireBrowserTabSlot(entry, waiting, new AbortController().signal))();
  expect(waiting).not.toHaveBeenCalled();
});
