import {HTTPError} from "./transport";

/** The IDs of a `GET /api/v1/messages:batch-get` path (AT-469), or undefined for any other path. */
export function batchIDs(path: string): string[] | undefined {
  const match = /^\/api\/v1\/messages:batch-get\?message_ids=(.*)$/.exec(path);
  return match ? match[1].split(",").map(decodeURIComponent) : undefined;
}

/**
 * Answers a batch read the way the room does, from a reader of one message: a 404 makes the ID missing; any other failure fails the
 * whole request. Undefined for any other path.
 */
export async function answerBatch(path: string, read: (id: string) => unknown | Promise<unknown>): Promise<{messages: unknown[]; missing_message_ids: string[]} | undefined> {
  const ids = batchIDs(path);
  if (!ids) return undefined;
  const messages: unknown[] = [], missing: string[] = [];
  for (const id of ids) {
    try { messages.push(await read(id)); } catch (error) { if (error instanceof HTTPError && error.status === 404) missing.push(id); else throw error; }
  }
  return {messages, missing_message_ids: missing};
}

/** Test seam: announces the messages to the controller's owed ledger and reads them now, as the collection time would (OL-2, OL-3). */
export async function deliverArrivals(controller: unknown, ids: string[]): Promise<void> {
  const inner = controller as {generation: number; owed: {raise(id: string, kind: "arrival"): void; startRead(): string[] | undefined}; readOwed(generation: number, ids: string[]): Promise<void>};
  for (const id of ids) inner.owed.raise(id, "arrival");
  const sent = inner.owed.startRead();
  if (sent) await inner.readOwed(inner.generation, sent);
}
