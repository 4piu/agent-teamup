import type {ProjectEntry} from "./browser-entry";

export const tabLimitHeading = "Too many Teamup tabs";
export const tabLimitMessage = "This browser already has 4 Teamup tabs open for this project. This tab connects by itself when one of them is closed.";

/** Web Locks are scoped to the browser origin; the key adds the project and public prefix. */
export async function acquireBrowserTabSlot(entry: ProjectEntry, waiting: () => void, signal: AbortSignal, locks: LockManager | undefined = navigator.locks): Promise<() => void> {
  if (signal.aborted) throw signal.reason;
  if (!locks) return () => {};
  const names = Array.from({length: 4}, (_, index) => `teamup:tab-slot:${JSON.stringify([entry.projectID, entry.publicPrefix, index])}`);
  let release!: () => void;
  const held = new Promise<void>(resolve => {release = resolve;});
  // Probe first so an admitted tab never flashes the waiting frame.
  for (const name of names) {
    const admitted = await new Promise<boolean>((resolve, reject) => {
      void locks.request(name, {ifAvailable: true}, lock => {
        if (signal.aborted) {reject(signal.reason);return;}
        resolve(!!lock);
        if (lock) return held;
      }).catch(reject);
    });
    if (admitted) return release;
  }
  waiting();
  // Queue on every slot: waiting for an arbitrary single slot can stall even
  // when a different tab closes. The first grant cancels the losing requests.
  const pending = new AbortController();
  const abort = () => pending.abort(signal.reason);
  signal.addEventListener("abort", abort, {once: true});
  if (signal.aborted) abort();
  try {
    return await new Promise<() => void>((resolve, reject) => {
      let claimed = false;
      for (const name of names) {
        void locks.request(name, {signal: pending.signal}, lock => {
          if (!lock || claimed || signal.aborted) return;
          claimed = true;
          resolve(release);
          pending.abort();
          return held;
        }).catch(error => {if (!claimed) reject(error);});
      }
    });
  } finally {signal.removeEventListener("abort", abort);}
}
