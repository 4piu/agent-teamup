import type {RoomInstructions} from "./types";
import {HTTPError, type RoomTransport} from "./transport";
import {failureShown, OwnWording} from "./failure";
import {t} from "./i18n";
import {words, type Text} from "./words";

export function instructionSaveFailure(cause: unknown): Text {
  return cause instanceof HTTPError && cause.status === 403 ? words("roomInstructions.ownerOnly") : failureShown(cause);
}

export const roomInstructionBytes = 65_536;
export function instructionError(text: string): string | undefined {
  // TextEncoder replaces lone surrogates; refuse them so validation measures
  // the text the person entered, not a silently repaired replacement.
  if (/[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/u.test(text)) return t("roomInstructions.invalidUnicode");
  if (new TextEncoder().encode(text).length > roomInstructionBytes) return t("roomInstructions.tooLarge");
  if (text && /^\p{White_Space}+$/u.test(text)) return t("roomInstructions.whitespace");
}
export function validRoomInstructions(value: unknown): value is RoomInstructions {
  if (!value || typeof value !== "object") return false;
  const v = value as RoomInstructions;
  return typeof v.room_id === "string" && Boolean(v.room_id) && typeof v.text === "string" && !instructionError(v.text) &&
    Number.isSafeInteger(v.revision) && v.revision >= 0 &&
    (v.revision === 0 ? v.text === "" && v.author_role === null && v.author_member_id === null && v.updated_at === null :
      ["system", "operator", "agent"].includes(v.author_role ?? "") && (v.author_member_id === null || typeof v.author_member_id === "string") && typeof v.updated_at === "string");
}
interface View {value?: RoomInstructions; error?: Text}
/** Decision: separate current policy from the editor's frozen draft/revision.
 * Serves: explicit CAS review without refresh-driven draft loss. Evidence: the
 * envelope event and 409 contract. Alternative: bind the textarea to snapshot.
 * Cost: one revision-monotonic store shared by reads, snapshots and saves. */
export class RoomInstructionsStore {
  private view: View = {};
  private readonly listeners = new Set<() => void>();
  private read = 0;
  constructor(private readonly transport: RoomTransport) {}
  current = (): View => this.view;
  subscribe = (listener: () => void): (() => void) => { this.listeners.add(listener); return () => this.listeners.delete(listener); };
  private publish(view: View): void { this.view = view; for (const listener of this.listeners) listener(); }
  accept(value: unknown): void {
    if (!validRoomInstructions(value)) throw new OwnWording(words("roomInstructions.unreadable"));
    const prior = this.view.value;
    if (prior && value.room_id !== prior.room_id) throw new Error(t("roomInstructions.otherRoom"));
    if (!prior || value.revision >= prior.revision) this.publish({value});
  }
  async load(): Promise<void> {
    const read = ++this.read;
    try { this.accept(await this.transport.fetchJSON<RoomInstructions>("/api/v1/room/instructions")); }
    catch { if (read === this.read) this.publish({...this.view, error: words("roomInstructions.refreshFailed")}); }
  }
  async save(expected_revision: number, text: string): Promise<RoomInstructions> {
    const error = instructionError(text); if (error) throw new Error(error);
    try {
      const value = await this.transport.fetchJSON<RoomInstructions>("/api/v1/room/instructions", {method: "PUT", headers: {"Content-Type": "application/json"}, body: JSON.stringify({expected_revision, text})});
      this.accept(value); return value;
    } catch (error) {
      // A conflict carries no policy body. Read the authoritative record, but
      // never repeat the write or silently adopt its revision for the editor.
      if (error instanceof HTTPError && error.status === 409) await this.load();
      throw error;
    }
  }
}
