import {tabIndexForKey} from "./inline-direction";
import {usePageDirection} from "./language-runtime";
import {memo, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type RefObject} from "react";
import {say} from "./words";
import {useCopyFailureTooltip, useCopyFeedback} from "./copy-feedback";
import type {RoomController} from "./state";
import type {ConversationItem, Member, WorkerConversationSend} from "./types";
import {renderMarkdown} from "./markdown";
import {RenderedHTML} from "./rendered-markdown";
import {hostOffline, workerActivity, workerBusy} from "./member-row-state";
import {useWorkers} from "./worker-ui";
import {WorkerCardCommands} from "./member-runtime";
import {conversationTurns, type ConversationPart} from "./worker-conversation-turns";
import {WorkerConversation} from "./worker-conversation";
import {WorkerConversationInput} from "./worker-conversation-input";
import {Alert, Button, Dialog, Tab, Tabs, Time} from "./ui";
import {Icon} from "./icons";
import {formattingLocale, i18n, t, useT} from "./i18n";

export function conversationStatus(member: Member, offline: boolean): string {
  const name = member.display_name;
  if (offline) return t("conversation.machineOffline", {name});
  if (workerBusy(member)) return workerActivity(member) ? t("conversation.workingOn", {name, activity: workerActivity(member)}) : t("conversation.working", {name});
  if (member.worker?.state === "running") return t("conversation.idle", {name});
  return t("conversation.notRunning", {name});
}

interface ScrollAnchor {id?: string; group: boolean; top: number; offset: number; bottom: boolean; pressed?: HTMLElement}
type AfterSend = (outcome: WorkerConversationSend["outcome"]) => void;
type PanelProps = {member: Member; controller: RoomController; returnTo: RefObject<HTMLElement | null>; onClose: () => void; initialTab?: "conversation" | "commands"};
/** WV-L1: the floating jump button is opaque in both themes (the outline look's dark fill is 30% see-through); `--surface-raised` is `--popover`. */
export const jumpButtonClass = "worker-conversation-jump bg-popover dark:bg-popover dark:hover:bg-accent";
export function WorkerConversationPanel({member, controller, returnTo, onClose, initialTab="conversation"}: PanelProps) {
  const t=useT();
  const workers=useWorkers(controller);
  const [tabs] = useState(() => [
    ...(controller.current().snapshot?.caller.role === "operator" && member.control_mode === "managed" && member.worker && workers.hostsLoaded && !hostOffline(member,workers.hosts) ? ["conversation" as const] : []),
    ...(controller.current().snapshot?.caller.role === "operator" ? ["commands" as const] : [])
  ]);
  const direction = usePageDirection();
  const [selected,setSelected]=useState(()=>tabs.includes(initialTab)?initialTab:tabs[0]);
  const [visitedConversation, setVisitedConversation] = useState(selected === "conversation");
  if (selected === "conversation" && !visitedConversation) setVisitedConversation(true);
  const online = workers.hostsLoaded && !hostOffline(member, workers.hosts);
  const busy = workerBusy(member);
  const store = useMemo(() => selected === "conversation"
    ? new WorkerConversation((query, signal) => controller.workerConversation(member.id, query, signal))
    : undefined, [selected, controller, member.id]);
  const afterSend = useRef<AfterSend | undefined>(undefined);
  const base=useId(), strip=useRef<HTMLDivElement>(null);
  useEffect(()=>{const frame=requestAnimationFrame(()=>strip.current?.querySelector<HTMLElement>('[aria-selected="true"]')?.focus());return()=>cancelAnimationFrame(frame);},[]);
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
  return <Dialog title={member.display_name} className="worker-conversation-panel" returnTo={returnTo} onClose={onClose} headerFooter={
    <div className="worker-panel-tabs" ref={strip}><Tabs aria-label={t("conversation.views", {name: member.display_name})} onKeyDown={event=>{
      const current=tabs.indexOf(selected);
      const next=tabIndexForKey(event.key,current,tabs.length,direction);
      if(next<0)return;event.preventDefault();setSelected(tabs[next]);strip.current?.querySelector<HTMLElement>(`[data-view="${tabs[next]}"]`)?.focus();
    }}>{tabs.map(tab=><Tab key={tab} data-view={tab} id={`${base}-${tab}`} aria-selected={tab===selected} aria-controls={`${base}-${tab}-panel`} tabIndex={tab===selected?0:-1} onClick={()=>setSelected(tab)}>{tab==="conversation"?t("conversation.tabConversation"):t("conversation.tabActions")}</Tab>)}</Tabs></div>}>
    {tabs.includes("conversation") && <div className="worker-panel-tab" role="tabpanel" hidden={selected !== "conversation"} id={`${base}-conversation-panel`} aria-labelledby={`${base}-conversation`}>
      {store && <WorkerConversationHistory member={member} controller={controller} store={store} online={online} busy={busy} afterSend={afterSend}/>}
      {visitedConversation && <WorkerConversationInput member={member} controller={controller} enabled={online && member.worker?.state === "running"} onSent={outcome => afterSend.current?.(outcome)}/>}
      {visitedConversation && <footer className="worker-conversation-status"><span className="worker-conversation-status-dot" aria-hidden="true" data-state={!online?"warning":busy?"busy":member.worker?.state==="running"?"idle":"warning"}/>{conversationStatus(member, !online)}</footer>}
    </div>}
    {tabs.includes("commands") && <div className="worker-panel-tab" role="tabpanel" hidden={selected !== "commands"} id={`${base}-commands-panel`} aria-labelledby={`${base}-commands`}>
      {selected === "commands" && <WorkerCardCommands member={member} controller={controller}/>}
    </div>}
  </Dialog>;
}
function WorkerConversationHistory({member, controller, store, busy, online, afterSend}: Pick<PanelProps, "member" | "controller"> & {
  store: WorkerConversation;
  busy: boolean;
  online: boolean;
  afterSend: RefObject<AfterSend | undefined>;
}) {
  const t=useT();
  const workers = useWorkers(controller);
  const [visible, setVisible] = useState(document.visibilityState === "visible");
  const [newActivity, setNewActivity] = useState(false);
  const scroller = useRef<HTMLDivElement>(null);
  const anchor = useRef<ScrollAnchor | undefined>(undefined);
  const following = useRef(true);
  const scrollLatest = useCallback(() => {
    if (!scroller.current) return;
    scroller.current.scrollTop = scroller.current.scrollHeight;
    following.current = true;
    store.setAtBottom(true);
    setNewActivity(false);
  }, [store]);
  useLayoutEffect(() => {
    afterSend.current = outcome => {
      scrollLatest();
      void store.sent(outcome);
    };
    return () => {afterSend.current = undefined;};
  }, [afterSend, scrollLatest, store]);
  const lastItems = useRef(store.current().items);
  const capture = (pressed?: HTMLElement) => {
    const element=scroller.current;
    if(!element)return;
    const top=element.getBoundingClientRect().top;
    const first=pressed ?? [...element.querySelectorAll<HTMLElement>("[data-conversation-item]")].find(item=>!item.closest("[hidden]") && item.getBoundingClientRect().bottom>top);
    anchor.current={id:first?.dataset.conversationItem,group:Boolean(first?.dataset.conversationGroup),top:first?first.getBoundingClientRect().top-top:0,offset:element.scrollTop,bottom:pressed?false:following.current,pressed};
  };
  const subscribe = useCallback((notify: () => void) => store.subscribe(() => {
    if (!anchor.current) {
      capture();
    }
    notify();
  }), [store]);
  const view = useSyncExternalStore(subscribe, store.current, store.current);
  const [toggles,setToggles]=useState<{version:number;rows:Record<string,boolean>;groups:Record<string,boolean>}>({version:0,rows:{},groups:{}});
  if(toggles.version!==view.windowVersion)setToggles({version:view.windowVersion,rows:{},groups:{}});
  const oldBusy=useRef(busy);
  if(oldBusy.current!==busy){if(!anchor.current)capture();oldBusy.current=busy;}
  useEffect(()=>{
    const ids=new Set(view.items.map(item=>item.id));
    setToggles(previous=>{
      const rows=Object.fromEntries(Object.entries(previous.rows).filter(([id])=>ids.has(id))),groups=Object.fromEntries(Object.entries(previous.groups).filter(([id])=>ids.has(id)));
      return Object.keys(rows).length===Object.keys(previous.rows).length && Object.keys(groups).length===Object.keys(previous.groups).length?previous:{...previous,rows,groups};
    });
  },[view.items]);
  const toggle=(kind:"rows"|"groups",id:string,current:boolean,button:HTMLElement)=>{capture(button);setToggles(previous=>({...previous,[kind]:{...previous[kind],[id]:!current}}));};
  const prior = useRef({conversation: "", loaded: false, version: -1});
  const command = workers.commands[workers.latest[member.id]];
  const lastCommand = useRef(command ? `${command.command_id}:${command.state}` : "");
  useEffect(() => {
    const key = command ? `${command.command_id}:${command.state}` : "";
    if (key === lastCommand.current) return;
    lastCommand.current = key;
    if (command?.kind === "clear" && command.state === "done") store.cleared();
  }, [command, store]);
  useEffect(() => {const change = () => setVisible(document.visibilityState === "visible"); document.addEventListener("visibilitychange", change); return () => document.removeEventListener("visibilitychange", change);}, []);
  useEffect(() => {store.configure(busy, online, visible);}, [store, busy, online, visible]);
  useEffect(() => () => store.dispose(), [store]);
  useLayoutEffect(() => {
    const element = scroller.current;
    if (!element) return;
    const reset = !prior.current.loaded || prior.current.conversation !== view.conversation || prior.current.version !== view.windowVersion;
    const place = anchor.current;
    const changed = lastItems.current !== view.items;
    if (reset || place?.bottom && view.arrival !== "older") {
      element.scrollTop = element.scrollHeight;
      following.current = true;
      setNewActivity(false);
    } else if (place) {
      const visible = [...element.querySelectorAll<HTMLElement>("[data-conversation-item]")].filter(item => !item.closest("[hidden]"));
      // A group header shares its first tool's ID; retain which kind was captured.
      const row = visible.find(item => !item.dataset.conversationGroup && item.dataset.conversationItem === place.id);
      const group = visible.find(item => item.dataset.conversationGroup?.split(" ").includes(place.id ?? ""));
      const first = place.pressed?.isConnected ? place.pressed : place.group ? group ?? row
        : row ?? (group?.getAttribute("aria-expanded") === "false" ? group : undefined);
      if (first) element.scrollTop += first.getBoundingClientRect().top - element.getBoundingClientRect().top - place.top;
      else element.scrollTop = place.offset;
      following.current = !view.jumped && element.scrollHeight - element.scrollTop - element.clientHeight <= 48;
      if (changed && (view.arrival === "live" || view.arrival === "final") && !following.current) setNewActivity(true);
    }
    anchor.current = undefined;
    store.setAtBottom(following.current);
    lastItems.current = view.items;
    prior.current = {conversation: view.conversation, loaded: view.loaded, version: view.windowVersion};
  });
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
  const turns=conversationTurns(view.items,busy,view.jumped);
  const lastPrompt = view.items.reduce((last,item,index)=>item.kind==="prompt"?index:last,-1);
  return <>
    {view.error && <Alert tone="error" title={say(view.error)} action={{label: t("conversation.tryAgain"), onClick: () => void store.retry()}} />}
    <div className="worker-conversation-content">
      <div ref={scroller} className="worker-conversation-scroller" tabIndex={0} role="region" aria-label={t("conversation.region")} onScroll={scroll}>
        {view.replaced && <p className="worker-conversation-note">{t("conversation.started", {name: member.display_name})}</p>}
        {(view.loading === "older" || view.loading === "latest") ? <p className="worker-conversation-note">{t("conversation.loading")}</p> : view.loaded && view.older === null && <p className="worker-conversation-note">{t("conversation.start")}</p>}
        {view.loadEarlier && <Button variant="outline" size="sm" disabled={Boolean(view.loading)} onClick={() => void store.older()}>{t("conversation.loadEarlier")}</Button>}
        <ol>{turns.map(turn=><li key={turn.id} className="worker-conversation-turn">
          {turn.prompt && <><div className="worker-conversation-divider">{turn.prompt.at && <span><Time value={turn.prompt.at}/></span>}</div><ol><ConversationEntry item={turn.prompt} running={false} expanded={false}/></ol></>}
          <ol>{turn.parts.map(part=>{
            const id=part.items[0].id,group=part.items[0].kind==="tool" && part.items.length>1;
            const expanded=toggles.groups[id]??part.running;
            const rows=part.items.map(item=><ConversationEntry key={item.id} item={item} running={busy && !view.jumped && view.items.indexOf(item)>lastPrompt} expanded={toggles.rows[item.id]??false} onToggle={button=>toggle("rows",item.id,toggles.rows[item.id]??false,button)}/>);
            return <li key={id} className="worker-conversation-part"><ol>{group ? <ToolGroup part={part} expanded={expanded} onToggle={button=>toggle("groups",id,expanded,button)}>{rows}</ToolGroup> : rows}</ol></li>;
          })}</ol>
        </li>)}</ol>
      </div>
      {(view.jumped || newActivity) && <Button className={jumpButtonClass} variant="outline" onClick={() => {
        if (view.jumped) {void store.latest();}
        else scrollLatest();
      }}>{view.jumped ? t("conversation.jumpLatest") : t("conversation.newActivity")}</Button>}
    </div>
  </>;
}
const bytes = new TextEncoder();
const oneDecimal = (value: number): string => new Intl.NumberFormat(formattingLocale(), {minimumFractionDigits: 1, maximumFractionDigits: 1}).format(value);
export const conversationBytes = (size: number): string => size < 1024 ? t("conversation.bytes", {count: size}) : size < 1024 * 1024 ? `${oneDecimal(size / 1024)} KB` : `${oneDecimal(size / (1024 * 1024))} MB`;
function CutNote({text, full}: {text: string; full?: number}) {
  const t=useT();
  const shown = bytes.encode(text).length;
  return full !== undefined && full > shown ? <p className="worker-conversation-note">{t("conversation.shown", {shown: conversationBytes(shown), full: conversationBytes(full)})}</p> : null;
}
function Chevron({expanded}: {expanded:boolean}) {return <span className="worker-conversation-chevron" data-expanded={expanded || undefined} aria-hidden="true"><svg viewBox="0 0 16 16" width="16" height="16" fill="none"><path d="m4 6 4 4 4-4" stroke="currentColor" strokeWidth="1.5"/></svg></span>;}
function ToolGroup({part,expanded,onToggle,children}: {part:ConversationPart;expanded:boolean;onToggle:(button:HTMLElement)=>void;children:React.ReactNode}) {
  const t=useT();
  const id=useId(), list=useRef<HTMLOListElement>(null), group=useRef<HTMLLIElement>(null);
  const manual=useRef<{height:number;top:number;button:HTMLElement} | undefined>(undefined);
  useLayoutEffect(() => {
    const element=list.current, request=manual.current;
    manual.current=undefined;
    if (!element) return;
    element.hidden=!expanded;
    if (!request || document.documentElement.dataset.motion==="off") return;
    // Put the final layout in place before the parent measures the visible tool-row anchor.
    element.hidden=false;
    const height=expanded ? element.scrollHeight : 0;
    element.style.height=`${height}px`;
    element.style.opacity=expanded ? "1" : "0";
    let active=true;
    const finish=(event: TransitionEvent) => {
      if(event.target!==element || event.propertyName!=="height") return;
      element.hidden=!expanded; element.removeAttribute("style"); group.current?.removeAttribute("data-motion");
      const scroller=element.closest<HTMLElement>(".worker-conversation-scroller");
      if(scroller && request.button.isConnected) scroller.scrollTop+=request.button.getBoundingClientRect().top-request.top;
    };
    element.addEventListener("transitionend",finish);
    // Every layout effect (including the parent's final-layout anchor) finishes
    // before the transition starts, in the same frame.
    queueMicrotask(() => {
      if(!active)return;
      element.style.height=`${request.height}px`;
      element.style.opacity=expanded ? "0" : "1";
      element.getBoundingClientRect();
      group.current?.setAttribute("data-motion", "true");
      element.style.height=`${height}px`;
      element.style.opacity=expanded ? "1" : "0";
    });
    return () => {active=false; element.removeEventListener("transitionend",finish); element.removeAttribute("style"); group.current?.removeAttribute("data-motion");};
  }, [expanded, part.running]);
  return <li ref={group} className="worker-conversation-group">
    <Button className="worker-conversation-group-button" variant="ghost" data-conversation-item={part.items[0].id} data-conversation-group={part.items.map(item=>item.id).join(" ")} aria-expanded={expanded} aria-controls={id} onClick={event=>{
      manual.current={height:list.current?.getBoundingClientRect().height ?? 0,top:event.currentTarget.getBoundingClientRect().top,button:event.currentTarget};
      onToggle(event.currentTarget);
    }}>{part.failed ? t("conversation.usedToolsFailed", {count: part.items.length, failed: part.failed}) : t("conversation.usedTools", {count: part.items.length})}<Chevron expanded={expanded}/></Button>
    <ol ref={list} id={id} hidden={!expanded} aria-hidden={!expanded} inert={!expanded}>{children}</ol>
  </li>;
}
function ToolDetail({kind, text}: {kind: "input" | "output"; text: string}) {
  const t=useT();
  const {outcome, copy} = useCopyFeedback(text);
  const copied = outcome === "copied";
  const copyStatus = outcome ? t(copied ? "conversation.copied" : "conversation.copyFailed") : "";
  const copyButton = useCopyFailureTooltip(outcome === "failed" ? copyStatus : "");
  return <div className="worker-tool-detail">
    <div className="worker-tool-caption">{kind === "input" ? t("conversation.input") : t("conversation.output")}</div>
    <div className="worker-tool-box">
      <pre dir={text ? "ltr" : undefined} tabIndex={0} role="group" aria-label={kind === "input" ? t("conversation.input") : t("conversation.output")} data-empty={!text || undefined}>{text || (kind === "input" ? t("conversation.noInput") : t("conversation.noOutput"))}</pre>
      {text !== "" && <>
        <Button ref={copyButton} className="worker-tool-copy" variant="ghost" size="icon-sm" aria-label={kind === "input" ? t("conversation.copyInput") : t("conversation.copyOutput")} data-tooltip={copied ? copyStatus : t("conversation.copy")}
          data-copy-feedback={outcome ? "" : undefined} onClick={() => copy(text)}>
          <Icon name={copied ? "check" : "copy"}/>
        </Button>
        <span className="visually-hidden" role="status">{copyStatus}</span>
      </>}
    </div>
  </div>;
}

const ConversationEntry = memo(function ConversationEntry({item, running, expanded, onToggle}: {item: ConversationItem; running: boolean; expanded:boolean; onToggle?:(button:HTMLElement)=>void}) {
  const t=useT();
  const id=useId(),button=useRef<HTMLButtonElement>(null);
  const html = useMemo(() => item.kind === "reply" ? renderMarkdown(item.text ?? "") : "", [item.kind, item.text, i18n.language]);
  const tool = item.tool;
  const status = tool?.status === "running" && !running ? undefined : tool?.status;
  return <li data-conversation-item={item.id} data-kind={item.kind}>
    {item.kind === "gap" ? <p className="worker-conversation-note">{item.text}</p> : item.kind === "tool" && tool ? <>
      <div className="worker-conversation-tool">
        {status ? <span role="img" aria-label={{running: t("conversation.running"), done: t("conversation.done"), failed: t("conversation.failed")}[status]} className={`worker-conversation-icon ${status}`}><Icon name={{running: "circleDashed", done: "check", failed: "close"}[status] as "circleDashed" | "check" | "close"} /></span> : <span className="worker-conversation-note">{t("conversation.noResult")}</span>}
        <span className="worker-conversation-summary" onClick={()=>button.current && onToggle?.(button.current)}>{tool.summary}</span>
        <Button ref={button} className="worker-tool-details" variant="ghost" size="icon" aria-label={t("conversation.details")} data-tooltip={expanded?t("conversation.hideDetails"):t("conversation.showDetails")} aria-expanded={expanded} aria-controls={id} onClick={event=>onToggle?.(event.currentTarget)}><Chevron expanded={expanded}/></Button>
      </div>
      <div id={id} hidden={!expanded} className="worker-conversation-details">
        <div className="worker-conversation-details-rail">
          <ToolDetail kind="input" text={tool.input}/>
          <CutNote text={tool.input} full={tool.input_bytes}/>
          <ToolDetail kind="output" text={tool.output}/>
        </div>
        <CutNote text={tool.output} full={tool.output_bytes}/>
      </div>
    </> : item.kind==="prompt" ? <div className="worker-conversation-request">
      <p className="worker-conversation-prompt" dir="auto">{item.text}</p><CutNote text={item.text??""} full={item.text_bytes}/>
    </div> : <><div className="markdown"><RenderedHTML html={html}/></div><CutNote text={item.text??""} full={item.text_bytes}/></>}
  </li>;
});
