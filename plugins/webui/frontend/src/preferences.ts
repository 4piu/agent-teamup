import {useCallback, useState} from "react";

/** Who a new draft is addressed to: everyone in the channel, or the last recipients used there. */
export type RecipientDefault = "everyone" | "last";
const defaultKey = "teamup.webui.recipient-default";
const lastKey = "teamup.webui.last-recipients";
const receiptsKey = "teamup.webui.show-read-receipts";

function read(key: string): string | null {
  try { return window.localStorage.getItem(key); } catch { return null; }
}
function write(key: string, value: string): void {
  try { window.localStorage.setItem(key, value); } catch { /* the choice lasts for this tab */ }
}

/**
 * This browser's choice of default recipients (owner, 2026-10-13: "default
 * to everyone in the channel, or last used, configurable in settings"), and
 * the last recipients sent to in each channel.
 */
export function useRecipientDefault(): {choice: RecipientDefault; set: (choice: RecipientDefault) => void} {
  const [choice, setChoice] = useState<RecipientDefault>(() => typeof window !== "undefined" && read(defaultKey) === "last" ? "last" : "everyone");
  const set = useCallback((value: RecipientDefault) => { setChoice(value); write(defaultKey, value); }, []);
  return {choice, set};
}

// Decision: one browser-local display flag, on by default. Serves: the
// owner's UI-only receipts choice (2026-10-13). Evidence: read/seen indicators
// are rendered separately from acknowledgment. Alternative: server privacy
// settings would change semantics. Cost: one stored boolean; no server write.
export function useReadReceiptDisplay(): {show: boolean; set: (show: boolean) => void} {
  const [show, setShow] = useState(() => typeof window === "undefined" || read(receiptsKey) !== "false");
  const set = useCallback((value: boolean) => { setShow(value); write(receiptsKey, String(value)); }, []);
  return {show, set};
}

export function lastRecipients(channelID: string): string[] | undefined {
  try {
    const value = JSON.parse(read(lastKey) ?? "{}") as Record<string, unknown>;
    const list = value[channelID];
    return Array.isArray(list) && list.every((item) => typeof item === "string") ? list as string[] : undefined;
  } catch { return undefined; }
}

export function rememberRecipients(channelID: string, recipients: string[]): void {
  let value: Record<string, string[]> = {};
  try { value = JSON.parse(read(lastKey) ?? "{}") as Record<string, string[]>; } catch { /* start over */ }
  write(lastKey, JSON.stringify({...value, [channelID]: recipients}));
}
