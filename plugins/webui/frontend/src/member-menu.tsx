import { useEffect, useRef, useState, type RefObject } from "react";
import { roomPermissions } from "./admin";
import { MemberDetailsForm, MemberProfileDialog } from "./admin-ui";
import { IconButton, type IconName } from "./icons";
import { Dialog, Menu, type MenuItem } from "./ui";
import type { RoomController } from "./state";
import type { Member, RoomView, WorkerHost, WorkerKind } from "./types";
import { failureText } from "./failure";
import { adapterName, AutocompactFields, autocompactChoice, type AutocompactValue, WorkerCommandForm, WorkerModelFields, useWorkers } from "./worker-ui";
import { adapterOffer, archivesOnClear, hostOffline as workerHostOffline, workerActions } from "./member-row-state";
import {WorkerConversationPanel} from "./worker-conversation-panel";
import {Presence} from "./presence";
type MenuDialog = {
    kind: "worker";
    operation: WorkerKind;
    label: string;
} | {
    kind: "conversation";
} | {
    kind: "details" | "profile";
} | {
    kind: "explain";
    title: string;
    text: string;
};
interface MenuAction {
    separatorBefore?: boolean;
    icon: IconName;
    label: string;
    unavailable?: string;
    destructive?: boolean;
    run: () => void;
}
export interface MenuOrder {
    up: () => void;
    down: () => void;
    upUnavailable?: string;
    downUnavailable?: string;
}
export const orderActions = (order: MenuOrder): MenuAction[] => [{ icon: "up", label: "Move up", unavailable: order.upUnavailable, run: order.up }, { icon: "down", label: "Move down", unavailable: order.downUnavailable, run: order.down }];
export {profileChangeExplanation} from "./admin";
/** Offer precisely the W3 D-R21 lifecycle cells, in the existing menu order. */
export function managedActions(member: Member, hosts: WorkerHost[], choose: (operation: WorkerKind, label: string) => void): MenuAction[] {
    const allowed = workerActions(member, workerHostOffline(member, hosts), adapterOffer(member, hosts));
    return ([["play", "Start", "start"], ["stop", "Stop current task", "stop_task"], ["stop", "Stop", "stop"], ["conversation", "Clear conversation", "clear"], ["conversation", "Compact", "compact"]] as const).filter(([, , operation]) => allowed.includes(operation)).map(([icon, label, operation]) => { const shown = operation === "start" && member.worker?.state === "limited" ? "Try now" : label; return { icon, label: shown, run: () => choose(operation, shown) }; });
}
export function MemberMenu({ member, room, controller, onMessage, onRemove, channelName, order, rowRef, profileMenu = false }: {
    member: Member;
    room: RoomView;
    controller: RoomController;
    onMessage: (member: Member) => void;
    onRemove: (member: Member, opener: HTMLElement | null) => void;
    channelName?: string;
    preload?: boolean;
    order?: MenuOrder;
    rowRef?: RefObject<HTMLLIElement | null>;
    profileMenu?: boolean;
}) {
    const [open, setOpen] = useState(false), [dialog, setDialog] = useState<MenuDialog>();
    const [focusFirst, setFocusFirst] = useState(false);
    const [point, setPoint] = useState<{x:number; y:number}>();
    const opener = useRef<HTMLButtonElement>(null);
    const workers = useWorkers(controller), snapshot = room.snapshot, permissions = snapshot ? roomPermissions(snapshot) : undefined, self = snapshot?.caller.member_id === member.id;
    useEffect(() => { if (open || dialog)
        void controller.workers.refreshHosts(); }, [controller, open, Boolean(dialog)]);
    const chooseWorker = (operation: WorkerKind, label: string) => setDialog({kind: "worker", operation, label});
    const hostOffline = workers.hostsLoaded && member.control_mode === "managed" && Boolean(member.worker) && !workers.hosts.some(host => host.host_id === member.worker!.host_id);
    const actions: MenuAction[] = [];
    const addGroup = (group: MenuAction[]) => {if (group.length) actions.push(...group.map((item,index) => ({...item,separatorBefore: index === 0 && actions.length > 0})));};
    const operator = snapshot?.caller.role === "operator";
    const dismissed = member.membership === "dismissed" || Boolean(member.dismissed_at);
    const opens: MenuAction[] = [];
    if (!profileMenu && !self && operator && member.control_mode === "managed" && member.worker && workers.hostsLoaded && !hostOffline)
      opens.push({icon:"conversation",label:"Open conversation",run:()=>setDialog({kind:"conversation"})});
    if (!self && !hostOffline) opens.push({icon:"message",label:channelName ? `Message ${member.display_name} in # ${channelName}` : `Message ${member.display_name}`,run:()=>onMessage(member)});
    addGroup(opens);
    if (!self && operator && member.kind === "agent") addGroup(managedActions(member,workers.hosts,chooseWorker));
    const roomActions: MenuAction[] = [];
    if (permissions?.roomAdministration && !dismissed && !hostOffline && (!self || profileMenu)) roomActions.push({icon:"edit",label:"Edit details",run:()=>setDialog({kind:"details"})});
    if (!self && permissions?.coordinatorAssignment && member.kind === "agent" && !dismissed) roomActions.push({icon:"role",label:member.profile === "coordinator" ? "Make a worker" : "Make a coordinator",run:()=>setDialog({kind:"profile"})});
    if (!self && operator && member.kind === "agent") {
      const operation = member.mail_paused ? "resume" : "pause", label = member.mail_paused ? "Resume room delivery" : "Pause room delivery";
      roomActions.push({icon:member.mail_paused?"play":"pause",label,run:()=>chooseWorker(operation,label)});
    }
    if (order && !hostOffline) roomActions.push(...orderActions(order));
    addGroup(roomActions);
    if (permissions?.roomAdministration && !dismissed) {
      if (!self) addGroup([{icon:"remove",label:"Remove from room",destructive:true,run:()=>onRemove(member,opener.current)}]);
    }
    useEffect(() => {
      const row = rowRef?.current;
      if (!row || !actions.length) return;
      let press: {x:number;y:number;timer:ReturnType<typeof setTimeout>} | undefined;
      let suppressClick = false, touch = false;
      const cancel = () => {if (press) clearTimeout(press.timer);press=undefined;};
      const show = (at?: {x:number;y:number}) => {setFocusFirst(!at);row.dispatchEvent(new Event("member-card-close"));setPoint(at);setOpen(true);};
      const context = (event: MouseEvent) => {
        if (touch && (event.target as Element).closest(".member-avatar-button")) {event.preventDefault();suppressClick=true;return;}
        event.preventDefault(); cancel(); show({x:event.clientX,y:event.clientY});
      };
      const key = (event: KeyboardEvent) => {
        if ((event.key === "ContextMenu" || event.key === "F10" && event.shiftKey) && (event.target as Element).closest(".member-avatar-button, .member-actions")) {event.preventDefault();show();}
      };
      const down = (event: PointerEvent) => {
        touch=event.pointerType === "touch";
        suppressClick=false;
        if (!touch || (event.target as Element).closest(".member-avatar-button, .member-actions")) return;
        cancel();suppressClick=false;
        const x=event.clientX,y=event.clientY;
        press={x,y,timer:setTimeout(()=>{suppressClick=true;press=undefined;show({x,y});},500)};
      };
      const move = (event: PointerEvent) => {if(press && Math.hypot(event.clientX-press.x,event.clientY-press.y)>=10)cancel();};
      const click = (event: MouseEvent) => {if(suppressClick){event.preventDefault();event.stopPropagation();suppressClick=false;}};
      row.addEventListener("contextmenu",context);row.addEventListener("keydown",key);row.addEventListener("pointerdown",down);row.addEventListener("pointermove",move);row.addEventListener("pointerup",cancel);row.addEventListener("pointercancel",cancel);row.addEventListener("click",click,true);
      return()=>{cancel();row.removeEventListener("contextmenu",context);row.removeEventListener("keydown",key);row.removeEventListener("pointerdown",down);row.removeEventListener("pointermove",move);row.removeEventListener("pointerup",cancel);row.removeEventListener("pointercancel",cancel);row.removeEventListener("click",click,true);};
    }, [rowRef, actions.length]);
    const choose = (action: MenuAction) => action.unavailable ? setDialog({ kind: "explain", title: `${action.label} is not available`, text: action.unavailable }) : action.run();
    // Async completions may outlive their dialog and must not close a newer one.
    const close = () => setDialog(current => current === dialog ? undefined : current);
    if (!actions.length)
        return null;
    const items: MenuItem[] = actions.map(action => ({ id: action.label, label: action.label, icon: action.icon, unavailable: Boolean(action.unavailable), separatorBefore: action.separatorBefore, destructive: action.destructive }));
    return <div className="member-actions">
  {profileMenu && self && actions.length === 1 ? <IconButton buttonRef={opener} icon={actions[0].icon} label="Edit profile" onClick={() => choose(actions[0])}/> : <Menu className="member-menu" open={open} point={point} focusFirst={focusFirst} finalFocus={() => rowRef?.current?.querySelector<HTMLElement>(".member-actions button") ?? opener.current ?? rowRef?.current?.querySelector<HTMLElement>(".member-avatar-button") ?? null} onOpenChange={next=>{setOpen(next);if(next) rowRef?.current?.dispatchEvent(new Event("member-card-close"));else {setPoint(undefined);setFocusFirst(false);}}} items={items} onSelect={id => { const action = actions.find(item => item.label === id); if (action)
        choose(action); }} trigger={<IconButton buttonRef={opener} icon="more" label={`Actions for ${member.display_name}`}/>}/>}
  <Presence>{dialog?.kind === "conversation" && <WorkerConversationPanel member={member} controller={controller} returnTo={opener} onClose={close}/>}</Presence>
  <Presence>{dialog?.kind === "explain" && <Dialog open actions="footer" returnTo={opener} title={dialog.title} onClose={close}><p>{dialog.text}</p></Dialog>}</Presence>
  <Presence>{dialog?.kind === "profile" && <MemberProfileDialog member={member} controller={controller} returnTo={opener} onClose={close}/>}</Presence>
  <Presence>{dialog?.kind === "details" && <Dialog open returnTo={opener} title={`Edit ${member.display_name}`} onClose={close} actions="none"><MemberDetailsForm member={member} controller={controller} onDone={close}/></Dialog>}</Presence>
  <Presence>{dialog?.kind === "worker" && <Dialog open returnTo={opener} title={dialog.operation === "clear" ? `Clear ${member.display_name}?` : dialog.operation === "compact" ? `Compact ${member.display_name}'s conversation?` : `${dialog.label} for ${member.display_name}?`} onClose={close} actions="none"><WorkerCommandForm memberID={member.id} kind={dialog.operation} args={{}} controller={controller} onDone={close} label={dialog.operation === "clear" ? "Clear" : dialog.label}>
   {dialog.operation === "pause" && <><p>It is not woken for new messages, which stay unread in its mailbox until you resume.</p><p>Work it is already doing is not stopped, and room history is kept.</p></>}
   {dialog.operation === "clear" && <p>{member.display_name} starts a new conversation. The old conversation is {archivesOnClear(member, workers.hosts) ? "archived in" : "kept by"} {adapterName(member.worker!.adapter)}.</p>}
   {dialog.operation === "compact" && <p>{adapterName(member.worker!.adapter)} shortens it to save space.</p>}
   {dialog.operation === "stop_task" && <p>{adapterName(member.worker!.adapter)} stops what it's doing now. The conversation is kept.</p>}
  </WorkerCommandForm></Dialog>}</Presence>
 </div>;
}
export function ChangeAutocompactForm({member, controller, onDone}: {member: Member; controller: RoomController; onDone: () => void}) {
    const workers = useWorkers(controller), worker = member.worker;
    const [range] = useState(() => workers.hosts.find(host => host.host_id === worker?.host_id)?.report?.adapters.find(adapter => adapter.adapter === worker?.adapter)?.autocompact);
    const [value, setValue] = useState<AutocompactValue>(() => ({selection: worker?.autocompact === null ? "" : worker?.autocompact === "auto" ? "auto" : "limit", text: typeof worker?.autocompact === "number" ? String(worker.autocompact) : ""}));
    if (!range || !worker) return <p role="status">Host offline</p>;
    const choice = autocompactChoice(value.selection, value.text, range);
    return <WorkerCommandForm memberID={member.id} kind="change_autocompact" args={"value" in choice ? {autocompact: choice.value} : {}} controller={controller} onDone={onDone} label="Change limit" disabled={!("value" in choice)}>
        <p>Applies when the worker next starts.</p>
        <AutocompactFields app={adapterName(worker.adapter)} range={range} value={value} onChange={setValue}/>
    </WorkerCommandForm>;
}
export function ChangeModelForm({ member, controller, onDone }: {
    member: Member;
    controller: RoomController;
    onDone: () => void;
}) {
    const workers = useWorkers(controller), worker = member.worker, adapter = workers.hosts.find(host => host.host_id === worker?.host_id)?.report?.adapters.find(adapter => adapter.adapter === worker?.adapter);
    const retained = useRef(adapter);
    if (adapter)
        retained.current = adapter;
    const choices = adapter ?? retained.current;
    const whileBusy = worker?.state === "running" && worker.sub_state === "busy";
    const [model, setModel] = useState(worker?.model ?? ""), [effort, setEffort] = useState(worker?.effort ?? "");
    if (!choices)
        return <p role="status">Host offline</p>;
    const choice = choices.models.find(item => item.model === model), valid = Boolean(choice && (!choice.efforts.length || choice.efforts.includes(effort)));
    return <WorkerCommandForm memberID={member.id} kind="change_model" args={{ model, effort: choice?.efforts.length ? effort : null }} controller={controller} onDone={onDone} label="Change model" disabled={!valid} closeOnAdmission={whileBusy}>
  <p>{worker?.state === "stopped" || worker?.state === "needs_you" ? "Applies when it next starts." : whileBusy ? "Applies from its next turn. The task it's working on now finishes on its current model." : "Applies to its next turns; the conversation and its history stay the same."}</p>
  <WorkerModelFields adapter={choices} model={model} effort={effort} onModel={value => { setModel(value); setEffort(""); }} onEffort={setEffort}/>
 </WorkerCommandForm>;
}
