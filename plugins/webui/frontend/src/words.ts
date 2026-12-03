import {hasKey, t as plainT, useT} from "./i18n";

/** A translate function: the plain `t`, or the one `useT()` gives a component. */
export type Translate = (key: string, values?: Record<string, unknown>) => string;

/**
 * A text kept as its catalog key and values, not as words (AT-460 L-10): what a store, a notice or an
 * error holds, so it is put into words when it is shown and follows a language switch. A value may be
 * another `Words` or a function, which are resolved when shown too.
 */
export interface Words {readonly key: string; readonly values?: Readonly<Record<string, unknown>>}

/** A text a screen shows: the page's own, as `Words`, or one the room or a person wrote, as a string shown as it is. */
export type Text = string | Words;

export const words = (key: string, values?: Record<string, unknown>): Words => values ? {key, values} : {key};
export const isWords = (text: unknown): text is Words => typeof text === "object" && text !== null && typeof (text as Words).key === "string";

function resolve(value: unknown, tr: Translate): unknown {
  if (isWords(value)) return say(value, tr);
  return typeof value === "function" ? (value as () => unknown)() : value;
}

/** The words of a text now. Components pass the `t` from `useT()` (or call `useSay()`) so they re-render on a language switch. */
export function say(text: Text | undefined, tr: Translate = plainT as unknown as Translate): string {
  if (text === undefined) return "";
  if (!isWords(text)) return text;
  if (!text.values) return tr(text.key);
  const values: Record<string, unknown> = {};
  for (const [name, value] of Object.entries(text.values)) values[name] = resolve(value, tr);
  return tr(text.key, values);
}

/** For a component: a function that puts a stored text into words and re-renders when the language changes. */
export function useSay(): (text: Text | undefined) => string {
  const tr = useT() as unknown as Translate;
  return (text) => say(text, tr);
}

/**
 * A value the room sends that is shown as a word (a state, a kind, a status): its words are the catalog's
 * `<prefix>.<value>`, in English too (L-13); a value the catalog does not know is shown as the room sent it.
 */
export function valueText(prefix: string, value: string, tr: Translate = plainT as unknown as Translate): string {
  const key = `${prefix}.${value}`;
  return hasKey(key) ? tr(key) : value;
}

/** Whether a text is the catalog's sentence with this key: the kind of a stored text, compared as data and never by its words. */
export function isKey(text: Text | undefined, key: string): boolean {
  return isWords(text) && text.key === key;
}
