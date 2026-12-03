import {useEffect, useRef, useState} from "react";
import {Alert, Button, Dialog} from "./ui";
import {openModalSelector} from "./ui/modal";
import {failureShown} from "./failure";
import type {MarkRequest} from "./state";
import type {InboxView} from "./types";
import {t, useT} from "./i18n";
import {say, type Text} from "./words";

/** The channel to open next: the first with unread messages after `fromID` in sidebar order, wrapping to the top; never `fromID` itself (R-11, R-12). */
export function nextUnreadChannel(order: string[], unread: Record<string, number>, fromID: string | undefined): string | undefined {
  const start = fromID === undefined ? -1 : order.indexOf(fromID);
  for (let step = 1; step <= order.length; step++) {
    const id = order[(start + step + order.length) % order.length];
    if (id !== fromID && (unread[id] ?? 0) > 0) return id;
  }
  return undefined;
}

/**
 * R-12: a dialog or menu is open. The menus keep their popups mounted while closed (under a `hidden` positioner, still `role=menu`), so a menu counts
 * only while it is visible.
 */
export function overlayOpen(root: ParentNode = document): boolean {
  if (root.querySelector(openModalSelector)) return true;
  return [...root.querySelectorAll<HTMLElement>("[role='menu']")].some(element => element.hasAttribute("data-open") && !element.closest?.("[hidden]") && (element.checkVisibility?.() ?? true));
}

/** The confirmation heading of R-10. */
export function markEverythingText(total: number, channels: number): string {
  return t("markRead.everything", {messages: t("markRead.messages", {count: total}), channels: t("markRead.channels", {count: channels})});
}

export interface ChannelMarkRead { channelID: string; sending: boolean; reason?: Text }

/**
 * R-9: one channel's mark-as-read action. It captures its request once, when started; Try again resends that request. A new action
 * captures afresh, and a late answer or failure settles only the action it belongs to.
 */
export function useChannelMarkRead(capture: (channelID: string) => MarkRequest, send: (request: MarkRequest) => Promise<void>) {
  const [state, setState] = useState<ChannelMarkRead>();
  type Action = {request: MarkRequest; state: ChannelMarkRead};
  const current = useRef<Action>(undefined);
  const settle = (action: Action | undefined) => { current.current = action; setState(action?.state); };
  const send1 = async (channelID: string, request: MarkRequest) => {
    const action: Action = {request, state: {channelID, sending: true}};
    settle(action);
    try { await send(request); if (current.current === action) settle(undefined); }
    catch (error) { if (current.current === action) settle({request, state: {channelID, sending: false, reason: failureShown(error)}}); }
  };
  return {
    state,
    /** A new action: it captures the current summary and replaces any failed action. */
    start: async (channelID: string) => {
      if (current.current?.state.sending) return;
      let request: MarkRequest;
      try { request = capture(channelID); }
      catch (error) { settle({request: {through: 0, channelID}, state: {channelID, sending: false, reason: failureShown(error)}}); return; }
      await send1(channelID, request);
    },
    /** Try again on the failed action's notice: resends exactly the request it captured. */
    retry: async () => {
      const failed = current.current;
      if (!failed || failed.state.sending || failed.state.reason === undefined) return;
      await send1(failed.state.channelID, failed.request);
    },
    dismiss: () => settle(undefined)
  };
}

export function ChannelMarkReadNotice({state, label, retry, dismiss}: {state: ChannelMarkRead | undefined; label: string; retry: () => void; dismiss: () => void}) {
  const t = useT();
  if (!state || state.sending || state.reason === undefined) return null;
  return <Alert tone="error" title={t("markRead.channelFailed", {label})} detail={say(state.reason)} action={{label: t("markRead.tryAgain"), onClick: retry}} onDismiss={dismiss} dismissLabel={t("markRead.dismiss")} />;
}

/**
 * R-10: the confirmation for marking everything read. Its action captures the request at the first confirm and Try again resends
 * it. A failure keeps the dialog open. A closed dialog's late answer changes nothing here, even if another dialog is open.
 */
export function MarkEverythingDialog({inbox, capture, send, onClose}: {inbox: InboxView | undefined; capture: () => MarkRequest; send: (request: MarkRequest) => Promise<void>; onClose: () => void}) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const [reason, setReason] = useState<Text>();
  const request = useRef<MarkRequest>(undefined);
  const mounted = useRef(true);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  const confirm = async () => {
    if (busy) return;
    setBusy(true); setReason(undefined);
    try {
      request.current ??= capture();
      await send(request.current);
      if (mounted.current) onClose();
    } catch (error) { if (mounted.current) { setReason(failureShown(error)); setBusy(false); } }
  };
  const channels = Object.values(inbox?.byChannel ?? {}).filter(count => count > 0).length;
  return <Dialog title={markEverythingText(inbox?.unreadTotal ?? 0, channels)} onClose={onClose}>
    {reason !== undefined && <Alert tone="error" title={t("markRead.failed")} detail={say(reason)} />}
    <div className="dialog-actions">
      <Button variant="outline" onClick={onClose}>{t("markRead.cancel")}</Button>
      <Button disabled={busy} onClick={() => void confirm()}>{busy ? t("markRead.marking") : reason !== undefined ? t("markRead.tryAgain") : t("markRead.markAll")}</Button>
    </div>
  </Dialog>;
}
