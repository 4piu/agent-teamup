import {useCallback, useState} from "react";

/** Who a new draft is addressed to: everyone in the channel, or the last recipients used there. */
export type RecipientDefault = "everyone" | "last";
const defaultKey = "teamup.webui.recipient-default";
const lastKey = "teamup.webui.last-recipients";
const receiptsKey = "teamup.webui.show-read-receipts";
const ownReceiptsKey = "teamup.webui.hide-own-receipts";
const sendKey = "teamup.webui.send-key";
const historyScrollKey = "teamup.webui.history-on-scroll";
export type SendKey = "modifier-enter" | "enter";

export function useHistoryOnScroll(): {enabled: boolean; set: (enabled: boolean) => void} {
  const [enabled, setEnabled] = useState(() => typeof window === "undefined" || read(historyScrollKey) !== "false");
  const set = useCallback((value: boolean) => { setEnabled(value); write(historyScrollKey, String(value)); }, []);
  return {enabled, set};
}

// Decision: a browser-local two-choice shortcut, retaining the existing
// default. Serves: the owner's send-key preference. Evidence: Ctrl/⌘+Enter
// was hard-coded. Alternative: arbitrary key capture adds conflicts and
// discoverability cost. Cost: one preference and two keyboard paths; no API.
export function useSendKey(): {choice: SendKey; set: (choice: SendKey) => void} {
  const [choice, setChoice] = useState<SendKey>(() => typeof window !== "undefined" && read(sendKey) === "enter" ? "enter" : "modifier-enter");
  const set = useCallback((value: SendKey) => { setChoice(value); write(sendKey, value); }, []);
  return {choice, set};
}

export function sendKeyAction(event: {key: string; ctrlKey: boolean; metaKey: boolean; shiftKey: boolean; altKey: boolean; isComposing?: boolean}, choice: SendKey): "send" | "newline" | undefined {
  if (event.key !== "Enter" || event.isComposing || event.altKey) return;
  if (event.shiftKey) return "newline";
  const modifier = event.ctrlKey || event.metaKey;
  return (choice === "enter" ? !modifier : modifier) ? "send" : "newline";
}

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
export function useReadReceiptDisplay(): {show: boolean; set: (show: boolean) => void; hideOwn: boolean; setHideOwn: (hide: boolean) => void} {
  const [show, setShow] = useState(() => typeof window === "undefined" || read(receiptsKey) !== "false");
  const [hideOwn, setOwn] = useState(() => typeof window !== "undefined" && read(ownReceiptsKey) === "true");
  const set = useCallback((value: boolean) => { setShow(value); write(receiptsKey, String(value)); }, []);
  const setHideOwn = useCallback((value: boolean) => { setOwn(value); write(ownReceiptsKey, String(value)); }, []);
  return {show, set, hideOwn, setHideOwn};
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
