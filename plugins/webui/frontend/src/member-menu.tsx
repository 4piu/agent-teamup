import { useEffect, useRef, useState, type RefObject } from "react";
import { adminBodies, roomPermissions } from "./admin";
import { MemberDetailsForm } from "./admin-ui";
import { IconButton, type IconName } from "./icons";
import { Alert, Dialog, Menu, type MenuItem } from "./ui";
import type { RoomController } from "./state";
import type { Member, RoomView, WorkerHost, WorkerKind } from "./types";
import { failureText } from "./failure";
import { adapterName, AutocompactFields, autocompactChoice, type AutocompactValue, WorkerCommandForm, WorkerModelFields, useWorkers } from "./worker-ui";
import { adapterOffer, archivesOnClear, hostOffline as workerHostOffline, workerActions } from "./member-row-state";
import "./dialog-results.css";
import {WorkerConversationPanel} from "./worker-conversation-panel";
type MenuDialog = {
    kind: "confirm";
    title: string;
    text: string[];
    confirmLabel: string;
    run: () => Promise<unknown>;
} | {
    kind: "worker";
    operation: WorkerKind;
    label: string;
} | {
    kind: "conversation";
} | {
    kind: "details";
} | {
    kind: "model";
} | {
    kind: "autocompact";
} | {
    kind: "explain";
    title: string;
    text: string;
};
interface MenuAction {
    icon: IconName;
    label: string;
    unavailable?: string;
    run: () => void;
}
export interface MenuOrder {
    up: () => void;
    down: () => void;
    upUnavailable?: string;
    downUnavailable?: string;
}
export const orderActions = (order: MenuOrder): MenuAction[] => [{ icon: "up", label: "Move up", unavailable: order.upUnavailable, run: order.up }, { icon: "down", label: "Move down", unavailable: order.downUnavailable, run: order.down }];
export const profileChangeExplanation = (currentlyCoordinator: boolean) => currentlyCoordinator ? "It can no longer manage channels, members, room instructions or workers." : "It can then manage channels, members, room instructions and workers. Plugins remain under the room owner's control.";
/** Offer precisely the W3 D-R21 lifecycle cells, in the existing menu order. */
export function managedActions(member: Member, hosts: WorkerHost[], choose: (operation: WorkerKind, label: string) => void): MenuAction[] {
    const allowed = workerActions(member, workerHostOffline(member, hosts), adapterOffer(member, hosts));
    return ([["play", "Start", "start"], ["stop", "Stop", "stop"], ["stop", "Stop current task", "stop_task"], ["conversation", "Clear conversation", "clear"], ["conversation", "Compact", "compact"], ["model", "Change model", "change_model"], ["model", "Change auto-compact limit", "change_autocompact"]] as const).filter(([, , operation]) => allowed.includes(operation)).map(([icon, label, operation]) => { const shown = operation === "start" && member.worker?.state === "limited" ? "Try now" : label; return { icon, label: shown, run: () => choose(operation, shown) }; });
}
export function MemberMenu({ member, room, controller, onMessage, onRemove, channelName, order }: {
    member: Member;
    room: RoomView;
    controller: RoomController;
    onMessage: (member: Member) => void;
    onRemove: (member: Member, opener: HTMLElement | null) => void;
    channelName?: string;
    preload?: boolean;
    order?: MenuOrder;
}) {
    const [open, setOpen] = useState(false), [dialog, setDialog] = useState<MenuDialog>();
    const opener = useRef<HTMLButtonElement>(null);
    const workers = useWorkers(controller), snapshot = room.snapshot, permissions = snapshot ? roomPermissions(snapshot) : undefined, self = snapshot?.caller.member_id === member.id;
    useEffect(() => { if (open || dialog)
        void controller.workers.refreshHosts(); }, [controller, open, Boolean(dialog)]);
    const chooseWorker = (operation: WorkerKind, label: string) => setDialog(operation === "change_autocompact" ? {kind: "autocompact"} : operation === "change_model" ? { kind: "model" } : { kind: "worker", operation, label });
    const hostOffline = workers.hostsLoaded && member.control_mode === "managed" && Boolean(member.worker) && !workers.hosts.some(host => host.host_id === member.worker!.host_id);
    const actions: MenuAction[] = order && !hostOffline ? orderActions(order) : [];
    if (!self && !hostOffline)
        actions.push({ icon: "message", label: channelName ? `Message ${member.display_name} in # ${channelName}` : `Message ${member.display_name}`, run: () => onMessage(member) });
    if (member.kind === "agent" && snapshot?.caller.role === "operator") {
        const operation = member.mail_paused ? "resume" : "pause", label = member.mail_paused ? "Resume room delivery" : "Pause room delivery";
        actions.push({ icon: member.mail_paused ? "play" : "pause", label, run: () => chooseWorker(operation, label) });
        actions.push(...managedActions(member, workers.hosts, chooseWorker));
        if (member.control_mode === "managed" && member.worker && workers.hostsLoaded && !hostOffline)
            actions.push({icon: "conversation", label: "Conversation", run: () => setDialog({kind: "conversation"})});
    }
    const dismissed = member.membership === "dismissed" || Boolean(member.dismissed_at);
    if (permissions?.roomAdministration && !dismissed) {
        if (!hostOffline)
            actions.push({ icon: "edit", label: "Edit details", run: () => setDialog({ kind: "details" }) });
        if (!hostOffline && permissions.coordinatorAssignment && member.kind === "agent") {
            const coordinator = member.profile === "coordinator";
            actions.push({ icon: "role", label: coordinator ? "Make a worker" : "Make a coordinator", run: () => setDialog({ kind: "confirm", title: coordinator ? `Make ${member.display_name} a worker?` : `Make ${member.display_name} a coordinator?`, confirmLabel: coordinator ? "Make worker" : "Make coordinator", text: [profileChangeExplanation(coordinator)], run: () => controller.updateMemberProfile(member.id, adminBodies.profile(member, coordinator ? "worker" : "coordinator")) }) });
        }
        if (!self)
            actions.push({ icon: "remove", label: "Remove from room", run: () => onRemove(member, opener.current) });
    }
    const choose = (action: MenuAction) => action.unavailable ? setDialog({ kind: "explain", title: `${action.label} is not available`, text: action.unavailable }) : action.run();
    const close = () => setDialog(undefined);
    if (!actions.length)
        return null;
    const items: MenuItem[] = actions.map(action => ({ id: action.label, label: action.label, icon: action.icon, unavailable: Boolean(action.unavailable) }));
    return <div className="member-actions">
  {self && actions.length === 1 ? <IconButton buttonRef={opener} icon={actions[0].icon} label="Edit profile" onClick={() => choose(actions[0])}/> : <Menu className="member-menu" onOpenChange={setOpen} items={items} onSelect={id => { const action = actions.find(item => item.label === id); if (action)
        choose(action); }} trigger={<IconButton buttonRef={opener} icon="more" label={`Actions for ${member.display_name}`}/>}/>}
  {dialog?.kind === "conversation" && <WorkerConversationPanel member={member} controller={controller} returnTo={opener} onClose={close}/>}
  {dialog?.kind === "explain" && <Dialog open actions="footer" returnTo={opener} title={dialog.title} onClose={close}><p>{dialog.text}</p></Dialog>}
  {dialog?.kind === "confirm" && <ConfirmDialog dialog={dialog} returnTo={opener} onClose={close}/>}
  {dialog?.kind === "details" && <Dialog open returnTo={opener} title={`Edit ${member.display_name}`} onClose={close} actions="none"><MemberDetailsForm member={member} controller={controller} onDone={close}/></Dialog>}
  {dialog?.kind === "model" && <Dialog open returnTo={opener} title={`Change ${member.display_name}'s model`} onClose={close} actions="none"><ChangeModelForm member={member} controller={controller} onDone={close}/></Dialog>}
  {dialog?.kind === "autocompact" && <Dialog open returnTo={opener} title={`Change ${member.display_name}'s auto-compact limit`} onClose={close} actions="none"><ChangeAutocompactForm member={member} controller={controller} onDone={close}/></Dialog>}
  {dialog?.kind === "worker" && <Dialog open returnTo={opener} title={dialog.operation === "clear" ? `Clear ${member.display_name}?` : dialog.operation === "compact" ? `Compact ${member.display_name}'s conversation?` : `${dialog.label} for ${member.display_name}?`} onClose={close} actions="none"><WorkerCommandForm memberID={member.id} kind={dialog.operation} args={{}} controller={controller} onDone={close} label={dialog.operation === "clear" ? "Clear" : dialog.label}>
   {dialog.operation === "pause" && <><p>It is not woken for new messages, which stay unread in its mailbox until you resume.</p><p>Work it is already doing is not stopped, and room history is kept.</p></>}
   {dialog.operation === "clear" && <p>{member.display_name} starts a new conversation. The old conversation is {archivesOnClear(member, workers.hosts) ? "archived in" : "kept by"} {adapterName(member.worker!.adapter)}.</p>}
   {dialog.operation === "compact" && <p>{adapterName(member.worker!.adapter)} shortens it to save space.</p>}
   {dialog.operation === "stop_task" && <p>{adapterName(member.worker!.adapter)} stops what it's doing now. The conversation is kept.</p>}
  </WorkerCommandForm></Dialog>}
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
  <p>{whileBusy ? "Applies from its next turn. The task it's working on now finishes on its current model." : "Applies to its next turns; the conversation and its history stay the same."}</p>
  <WorkerModelFields adapter={choices} model={model} effort={effort} onModel={value => { setModel(value); setEffort(""); }} onEffort={setEffort}/>
 </WorkerCommandForm>;
}
function ConfirmDialog({ dialog, returnTo, onClose }: {
    dialog: Extract<MenuDialog, {
        kind: "confirm";
    }>;
    returnTo: RefObject<HTMLElement | null>;
    onClose: () => void;
}) {
    const [busy, setBusy] = useState(false), [error, setError] = useState<string>();
    return <Dialog open actions="footer" returnTo={returnTo} title={dialog.title} confirmLabel={dialog.confirmLabel} confirmBusy={busy} onClose={onClose} onConfirm={() => { setBusy(true); setError(undefined); dialog.run().then(onClose, cause => { setError(failureText(cause)); setBusy(false); }); }}>
  {error && <Alert tone="error" title={error} onDismiss={() => setError(undefined)} dismissLabel="Dismiss error"/>}{dialog.text.map(line => <p key={line}>{line}</p>)}
 </Dialog>;
}
