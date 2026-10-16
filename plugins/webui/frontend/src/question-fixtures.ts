import type {QuestionBatch} from "./types";
import type {StorageLike} from "./question-batch";

/** Shared test fixtures for the Q&A modules. */
export const batch = (patch: Partial<QuestionBatch> = {}): QuestionBatch => ({answerer_member_id: "mem_human", state: "open", sequence: 10,
  questions: [
    {id: "q1", prompt: "Which default?", multi_select: false, choices: [{id: "a", label: "last_state", recommended: true}, {id: "b", label: "off", recommended: false}]},
    {id: "q2", prompt: "Which platforms?", multi_select: true, choices: [{id: "x", label: "Linux", recommended: false}, {id: "y", label: "Linux", recommended: false}, {id: "z", label: "macOS", recommended: false}]},
    {id: "q3", prompt: "Anything else?", multi_select: false, choices: []}
  ], answers: null, closed_by_member_id: null, closed_at: null, reply_status: null, reply_message_id: null, ...patch});

/** localStorage's shape over a Map, shared by several "tabs"; it can be told to refuse writes. */
export class MemoryStorage implements StorageLike {
  readonly items = new Map<string, string>();
  refuseWrites = false;
  get length(): number { return this.items.size; }
  key(index: number): string | null { return [...this.items.keys()][index] ?? null; }
  getItem(key: string): string | null { return this.items.get(key) ?? null; }
  setItem(key: string, value: string): void { if (this.refuseWrites) throw new DOMException("quota", "QuotaExceededError"); this.items.set(key, value); }
  removeItem(key: string): void { this.items.delete(key); }
}
