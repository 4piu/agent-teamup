import {memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type RefObject} from "react";
import type {RoomController} from "./state";
import type {ConversationItem, Member} from "./types";
import {renderMarkdown} from "./markdown";
import {RenderedHTML} from "./message-row";
import {hostOffline, workerActivity, workerBusy} from "./member-row-state";
import {useWorkers} from "./worker-ui";
import {WorkerConversation} from "./worker-conversation";
import {Alert, Button, Dialog} from "./ui";
import "./worker-conversation.css";

export function conversationStatus(member: Member, offline: boolean): string {
  const name = member.display_name;
  if (offline) return `${name}'s machine isn't connected.`;
  if (workerBusy(member)) return `${name} is working${workerActivity(member) ? ` · ${workerActivity(member)}` : ""}`;
  if (member.worker?.state === "running") return `${name} is idle`;
  return `${name} isn't running. This is its saved conversation.`;
}

interface ScrollAnchor {id?: string; top: number; offset: number; bottom: boolean}
export function WorkerConversationPanel({member, controller, returnTo, onClose}: {member: Member; controller: RoomController; returnTo: RefObject<HTMLElement | null>; onClose: () => void}) {
  const workers = useWorkers(controller);
  const online = workers.hostsLoaded && !hostOffline(member, workers.hosts);
  const busy = workerBusy(member);
  const [visible, setVisible] = useState(document.visibilityState === "visible");
  const [newActivity, setNewActivity] = useState(false);
  const store = useMemo(() => new WorkerConversation((query, signal) => controller.workerConversation(member.id, query, signal)), [controller, member.id]);
  const scroller = useRef<HTMLDivElement>(null);
  const anchor = useRef<ScrollAnchor | undefined>(undefined);
  const following = useRef(true);
  const lastItems = useRef(store.current().items);
  const subscribe = useCallback((notify: () => void) => store.subscribe(() => {
    if (lastItems.current !== store.current().items && !anchor.current) {
      const element = scroller.current;
      if (element) {
        const top = element.getBoundingClientRect().top;
        const first = [...element.querySelectorAll<HTMLElement>("[data-conversation-item]")].find(item => item.getBoundingClientRect().bottom > top);
        anchor.current = {id: first?.dataset.conversationItem, top: first ? first.getBoundingClientRect().top - top : 0, offset: element.scrollTop, bottom: following.current};
      }
    }
    notify();
  }), [store]);
  const view = useSyncExternalStore(subscribe, store.current, store.current);
  const prior = useRef({conversation: "", loaded: false});
  const command = workers.commands[workers.latest[member.id]];
  const lastCommand = useRef(command ? `${command.command_id}:${command.state}` : "");
  useEffect(() => {
    const key = command ? `${command.command_id}:${command.state}` : "";
    if (key === lastCommand.current) return;
    lastCommand.current = key;
    if (command?.kind === "clear" && command.state === "done") store.cleared();
  }, [command, store]);
  useEffect(() => {
    const removed = () => {
      const room = controller.current();
      const members = room.live?.members ?? room.snapshot?.members;
      return members !== undefined && !members.some(item => item.id === member.id && item.membership !== "dismissed" && !item.dismissed_at);
    };
    const focusRoster = () => {
      const heading = document.getElementById("roster-heading");
      if (heading) {heading.tabIndex = -1; heading.focus({preventScroll: true});}
    };
    const unsubscribe = controller.subscribe(() => {if (removed()) {onClose(); queueMicrotask(focusRoster);}});
    return () => {unsubscribe(); if (removed()) queueMicrotask(focusRoster);};
  }, [controller, member.id, onClose]);
  useEffect(() => {const change = () => setVisible(document.visibilityState === "visible"); document.addEventListener("visibilitychange", change); return () => document.removeEventListener("visibilitychange", change);}, []);
  useEffect(() => {store.configure(busy, online, visible);}, [store, busy, online, visible]);
  useEffect(() => () => store.dispose(), [store]);
  useLayoutEffect(() => {
    const element = scroller.current;
    if (!element) return;
    const reset = !prior.current.loaded || prior.current.conversation !== view.conversation || view.arrival === "latest";
    const place = anchor.current;
    const changed = lastItems.current !== view.items;
    if (reset || place?.bottom && view.arrival !== "older") {
      element.scrollTop = element.scrollHeight;
      following.current = true;
      setNewActivity(false);
    } else if (place && changed) {
      const first = [...element.querySelectorAll<HTMLElement>("[data-conversation-item]")].find(item => item.dataset.conversationItem === place.id);
      if (first) element.scrollTop += first.getBoundingClientRect().top - element.getBoundingClientRect().top - place.top;
      else element.scrollTop = place.offset;
      following.current = !view.jumped && element.scrollHeight - element.scrollTop - element.clientHeight <= 48;
      if ((view.arrival === "live" || view.arrival === "final") && !following.current) setNewActivity(true);
    }
    anchor.current = undefined;
    store.setAtBottom(following.current);
    lastItems.current = view.items;
    prior.current = {conversation: view.conversation, loaded: view.loaded};
  }, [view.items, view.conversation, view.loaded]);
  useLayoutEffect(() => {
    const element = scroller.current;
    if (element && element.clientHeight > 0 && element.scrollHeight <= element.clientHeight && !view.loading) void store.fillOlder();
  }, [store, view.items, view.older, view.loading, view.loaded, view.loadEarlier]);
  useEffect(() => {
    const element = scroller.current;
    const content = element?.querySelector("ol");
    if (!element || !content || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => {
      if (following.current) element.scrollTop = element.scrollHeight;
      if (element.clientHeight > 0 && element.scrollHeight <= element.clientHeight) void store.fillOlder();
    });
    observer.observe(content);
    return () => observer.disconnect();
  }, [store]);
  const scroll = () => {
    const element = scroller.current;
    if (!element) return;
    following.current = element.scrollHeight - element.scrollTop - element.clientHeight <= 48;
    store.setAtBottom(following.current);
    if (following.current) setNewActivity(false);
    if (element.scrollTop <= element.clientHeight && view.older && !view.loading && !view.error && !view.loadEarlier) {
      if (element.scrollHeight <= element.clientHeight) void store.fillOlder();
      else void store.older();
    }
  };
  const lastPrompt = view.items.reduce((last, item, index) => item.kind === "prompt" ? index : last, -1);
  return <Dialog title={`${member.display_name} · Conversation`} className="worker-conversation-panel" returnTo={returnTo} onClose={onClose}>
    {view.error && <Alert tone="error" title={view.error} action={{label: "Try again", onClick: () => void store.retry()}} />}
    <div className="worker-conversation-content">
      <div ref={scroller} className="worker-conversation-scroller" tabIndex={0} role="region" aria-label="Conversation" onScroll={scroll}>
        {view.replaced && <p className="worker-conversation-note">{member.display_name} started a new conversation.</p>}
        {(view.loading === "older" || view.loading === "latest") ? <p className="worker-conversation-note">Loading…</p> : view.loaded && view.older === null && <p className="worker-conversation-note">Start of the conversation</p>}
        {view.loadEarlier && <Button variant="outline" size="sm" disabled={Boolean(view.loading)} onClick={() => void store.older()}>Load earlier</Button>}
        <ol>{view.items.map((item, index) => <ConversationEntry key={item.id} item={item} name={member.display_name} running={busy && index > lastPrompt}/>)}</ol>
      </div>
      {(view.jumped || newActivity) && <Button className="worker-conversation-jump" variant="outline" onClick={() => {
        if (view.jumped) {void store.latest();}
        else if (scroller.current) {scroller.current.scrollTop = scroller.current.scrollHeight; following.current = true; store.setAtBottom(true); setNewActivity(false);}
      }}>{view.jumped ? "Jump to latest" : "New activity"}</Button>}
    </div>
    <footer className="worker-conversation-status">{conversationStatus(member, !online)}</footer>
  </Dialog>;
}
const bytes = new TextEncoder();
export const conversationBytes = (size: number): string => size < 1024 ? `${size} bytes` : size < 1024 * 1024 ? `${(size / 1024).toFixed(1)} KB` : `${(size / (1024 * 1024)).toFixed(1)} MB`;
function CutNote({text, full}: {text: string; full?: number}) {
  const shown = bytes.encode(text).length;
  return full !== undefined && full > shown ? <p className="worker-conversation-note">Shown {conversationBytes(shown)} of {conversationBytes(full)}.</p> : null;
}
const ConversationEntry = memo(function ConversationEntry({item, name, running}: {item: ConversationItem; name: string; running: boolean}) {
  const [expanded, setExpanded] = useState(false);
  const html = useMemo(() => item.kind === "reply" ? renderMarkdown(item.text ?? "") : "", [item.kind, item.text]);
  const tool = item.tool;
  const status = tool?.status === "running" && !running ? undefined : tool?.status;
  return <li data-conversation-item={item.id} data-kind={item.kind}>
    {item.kind === "gap" ? <p className="worker-conversation-note">{item.text}</p> : item.kind === "tool" && tool ? <>
      <div className="worker-conversation-tool">
        {status ? <span role="img" aria-label={{running: "Running", done: "Done", failed: "Failed"}[status]} className={`worker-conversation-icon ${status}`}><span aria-hidden="true">{{running: "◌", done: "✓", failed: "×"}[status]}</span></span> : <span className="worker-conversation-note">No result shown</span>}
        <span className="worker-conversation-summary">{tool.summary}</span>
        <Button variant="ghost" size="sm" aria-expanded={expanded} onClick={() => setExpanded(value => !value)}>Details</Button>
      </div>
      {expanded && <div className="worker-conversation-details"><strong>Input</strong><pre tabIndex={0}>{tool.input}</pre><CutNote text={tool.input} full={tool.input_bytes}/><strong>Output</strong><pre tabIndex={0}>{tool.output}</pre><CutNote text={tool.output} full={tool.output_bytes}/></div>}
    </> : <>
      <strong className="worker-conversation-label">{item.kind === "prompt" ? "Asked" : name}</strong>
      {item.kind === "reply" ? <div className="markdown"><RenderedHTML html={html}/></div> : <p className="worker-conversation-prompt">{item.text}</p>}
      <CutNote text={item.text ?? ""} full={item.text_bytes}/>
    </>}
  </li>;
});
