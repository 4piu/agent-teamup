import {useRef, useState} from "react";
import {Alert, Button, Dialog} from "./ui";
import {failureText} from "./failure";
import type {InboxView} from "./types";

/** The channel to open next: the first with unread messages after `fromID` in sidebar order, wrapping to the top; never `fromID` itself (R-11, R-12). */
export function nextUnreadChannel(order: string[], unread: Record<string, number>, fromID: string | undefined): string | undefined {
  const start = fromID === undefined ? -1 : order.indexOf(fromID);
  for (let step = 1; step <= order.length; step++) {
    const id = order[(start + step + order.length) % order.length];
    if (id !== fromID && (unread[id] ?? 0) > 0) return id;
  }
  return undefined;
}

const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`;

/** The dialog body of R-10. */
export function markEverythingText(total: number, channels: number): string {
  return `${plural(total, "unread message", "unread messages")} in ${plural(channels, "channel", "channels")} will be marked as read. Messages that arrive later stay unread.`;
}

export interface ChannelMarkRead { channelID: string; sending: boolean; reason?: string }

/** R-9: one channel's mark-as-read, with the retained failure that Try again resends. The same request is idempotent. */
export function useChannelMarkRead(send: (channelID: string) => Promise<void>, forget?: (channelID: string) => void) {
  const [state, setState] = useState<ChannelMarkRead>();
  const latest = useRef(state);
  const run = async (channelID: string) => {
    if (latest.current?.sending) return;
    latest.current = {channelID, sending: true}; setState(latest.current);
    try { await send(channelID); latest.current = undefined; }
    catch (error) { latest.current = {channelID, sending: false, reason: failureText(error)}; }
    setState(latest.current);
  };
  return {state, run, dismiss: () => { if (latest.current) forget?.(latest.current.channelID); latest.current = undefined; setState(undefined); }};
}

export function ChannelMarkReadNotice({state, label, retry, dismiss}: {state: ChannelMarkRead | undefined; label: string; retry: () => void; dismiss: () => void}) {
  if (!state || state.sending || state.reason === undefined) return null;
  return <Alert tone="error" title={`Couldn't mark ${label} as read.`} detail={state.reason} action={{label: "Try again", onClick: retry}} onDismiss={dismiss} dismissLabel="Dismiss mark-as-read error" />;
}

/** R-10: the confirmation for marking everything read. A failure keeps it open with its error and Try again. */
export function MarkEverythingDialog({inbox, send, onClose}: {inbox: InboxView | undefined; send: () => Promise<void>; onClose: () => void}) {
  const [busy, setBusy] = useState(false);
  const [reason, setReason] = useState<string>();
  const confirm = async () => {
    if (busy) return;
    setBusy(true); setReason(undefined);
    try { await send(); onClose(); }
    catch (error) { setReason(failureText(error)); setBusy(false); }
  };
  const channels = Object.values(inbox?.byChannel ?? {}).filter(count => count > 0).length;
  return <Dialog title="Mark all as read?" onClose={onClose}>
    <p>{markEverythingText(inbox?.unreadTotal ?? 0, channels)}</p>
    {reason !== undefined && <Alert tone="error" title="Couldn't mark messages as read." detail={reason} />}
    <div className="dialog-actions">
      <Button variant="outline" onClick={onClose}>Cancel</Button>
      <Button disabled={busy} onClick={() => void confirm()}>{busy ? "Marking…" : reason !== undefined ? "Try again" : "Mark all as read"}</Button>
    </div>
  </Dialog>;
}
