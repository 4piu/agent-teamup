import {localAnswer, type RoomTransport} from "./transport";
import {failureText, OwnWording} from "./failure";
/** expire_after_days: null is Never; expires_at is the last activation plus those days, null for Never or an unrepresentable duration. */
export interface TrustedClient {id: string; name: string; created_at: string; last_used_at: string; last_activated_at: string; state: string; expire_after_days: string | null; expires_at: string | null}
/** default_expire_after_days is only what a newly paired browser copies. */
export interface TrustedClients {revision: string; default_expire_after_days: string | null; current_client_id: string; clients: TrustedClient[]}
/** window_ms and remaining_ms are computed by the server when it answers, so a browser counts down without comparing clocks. */
export interface PairingCode {code: string | null; expires_at: string; reset_at: string; window_ms: number; remaining_ms: number; failed_attempts: number; attempts_remaining: number; locked: boolean}
const largestDayCount = 9223372036854775807n;
export function wholeDays(value: string): string {
  if (!/^\d+$/.test(value) || BigInt(value) < 1n || BigInt(value) > largestDayCount) throw new OwnWording("Enter whole days from 1 to 9223372036854775807.");
  return BigInt(value).toString();
}
// Decision: retain launcher int64 values as exact decimal strings in JS.
// Serves: full policy/revision wire range; evidence: Go decodes int64 while
// Number loses digits above 2^53. Alternative: a smaller UI cap changes policy.
// Cost: a local JSON number tokenizer and numeric-literal request encoding.
export function exactTrustJSON(text: string): unknown {
  let output = "", index = 0;
  while (index < text.length) {
    if (text[index] === '"') {
      const start = index++;
      while (index < text.length) {if (text[index] === "\\") index += 2;else if (text[index++] === '"') break;}
      output += text.slice(start, index);
    } else if (text[index] === "-" || /\d/.test(text[index])) {
      const number = /^-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/.exec(text.slice(index));
      if (!number) throw new Error("Invalid trusted browser response.");
      output += JSON.stringify(number[0]);index += number[0].length;
    } else output += text[index++];
  }
  return JSON.parse(output);
}
function projection(value: unknown): TrustedClients {
  try {
  const view = value as TrustedClients;
  if (!view || !/^\d+$/.test(view.revision) || BigInt(view.revision) > largestDayCount ||
      (view.default_expire_after_days !== null && wholeDays(view.default_expire_after_days) !== view.default_expire_after_days) ||
      typeof view.current_client_id !== "string" || !Array.isArray(view.clients) || view.clients.some(client => !/^wcl_[0-9a-f]{32}$/.test(client.id) || typeof client.name !== "string" || typeof client.created_at !== "string" || typeof client.last_used_at !== "string" ||
        (client.expire_after_days !== null && (typeof client.expire_after_days !== "string" || wholeDays(client.expire_after_days) !== client.expire_after_days)) || (client.expires_at !== null && typeof client.expires_at !== "string"))) throw new Error("The trusted browser list is invalid.");
  return view;
  } catch {
    // A parseable response with the wrong shape is still an unreadable room reply.
    throw new SyntaxError("The trusted browser list is invalid.");
  }
}
export function normalizedBrowserName(name: string): string {
  // Match Go strings.TrimSpace / project-alias semantics; ECMAScript trim
  // additionally removes FEFF, which is an allowed non-control name character.
  name = name.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
  if (!name || [...name].length > 128 || /\p{Cc}/u.test(name)) throw new OwnWording("Browser name must be 1–128 characters without control characters.");
  return name;
}
export type TrustRead = "list" | "code";
export type TrustReadError = {origin: TrustRead; message: string};
export class TrustedClientsStore {
  value?: TrustedClients;
  code?: PairingCode;
  /** When the current code view arrived, on the monotonic clock: its countdown runs from here. */
  codeReceivedAt = 0;
  readonly errors: Partial<Record<TrustRead, TrustReadError>> = {};
  private reads = {list: 0, code: 0};
  dismissError(error: TrustReadError): void {
    if (this.errors[error.origin] === error) {delete this.errors[error.origin];this.publish();}
  }
  private listeners = new Set<() => void>();
  constructor(private readonly transport: RoomTransport, private readonly selfRevoked: () => void, private readonly monotonic: () => number = () => performance.now()) {}
  subscribe = (listener: () => void) => {this.listeners.add(listener);return () => {this.listeners.delete(listener);};};
  private publish() {for (const listener of this.listeners) listener();}
  private apply(value: TrustedClients) {if (!this.value || BigInt(value.revision) >= BigInt(this.value.revision)) this.value = value;}
  // Decision: read errors retain origin and attempt identity.
  // Serves: dismiss/recovery cannot erase unrelated or newer failures (rule23).
  // Evidence: shared string cleared code errors on list success. Alternative:
  // component shadow loses origin. Cost: two counters and identity notices.
  async load(): Promise<void> {
    const attempt = ++this.reads.list;
    try {this.apply(projection(await this.transport.fetchJSON("/trusted-clients", {decodeJSON: exactTrustJSON})));if (attempt === this.reads.list) delete this.errors.list;}
    catch (reason) {if (attempt === this.reads.list) this.errors.list = {origin: "list", message: failureText(reason)};}
    this.publish();
  }
  async loadCode(): Promise<void> {
    const attempt = ++this.reads.code;
    try {const code = await this.transport.fetchJSON<PairingCode>("/pairing-code");if (attempt === this.reads.code) {this.code = code;this.codeReceivedAt = this.monotonic();delete this.errors.code;}}
    catch (reason) {if (attempt === this.reads.code) this.errors.code = {origin: "code", message: failureText(reason)};}
    this.publish();
  }
  private async write<T>(path: string, method: string, fields: string): Promise<T> {
    if (!this.value) throw new OwnWording("Read the trusted browser list first.");
    try {
      return await this.transport.fetchJSON<T>(path, {method, headers: {"Content-Type": "application/json"}, body: `{"expected_revision":${this.value.revision}${fields}}`, decodeJSON: exactTrustJSON});
    } catch (error) {
      const answer = localAnswer(error);
      if (answer?.status === 409) {
        const current = (answer.document as {current?: unknown})?.current;
        if (current) this.apply(projection(current));
        this.publish();throw new OwnWording("Trusted browsers changed elsewhere. Review the list and try again.");
      }
      throw error;
    }
  }
  private async update(id: string, fields: string): Promise<void> {
    const result = await this.write<{revision: string; client: TrustedClient}>(`/trusted-clients/${encodeURIComponent(id)}`, "PUT", fields);
    this.apply({...this.value!, revision: result.revision, clients: this.value!.clients.map(client => client.id === id ? result.client : client)});this.publish();
  }
  async rename(id: string, name: string): Promise<void> {
    await this.update(id, `,"name":${JSON.stringify(normalizedBrowserName(name))}`);
  }
  /** Sets one browser's expiry: null is Never, otherwise whole days. */
  async setExpiry(id: string, days: string | null): Promise<void> {
    await this.update(id, `,"expire_after_days":${days === null ? "null" : wholeDays(days)}`);
  }
  async revoke(id: string): Promise<void> {
    const self = this.value?.current_client_id === id;
    const result = await this.write<{revision: string}>(`/trusted-clients/${encodeURIComponent(id)}:revoke`, "POST", "");
    this.apply({...this.value!, revision: result.revision, clients: this.value!.clients.filter(client => client.id !== id)});this.publish();
    if (self) this.selfRevoked();
  }
  /** Sets only the default for browsers paired from now on; existing browsers keep theirs. */
  async policy(days: string | null): Promise<void> {
    const exact = days === null ? null : wholeDays(days);
    const result = await this.write<{revision: string; default_expire_after_days: string | null}>("/trusted-clients/policy", "PUT", `,"default_expire_after_days":${exact ?? "null"}`);
    this.apply({...this.value!, ...result});this.publish();
  }
}
