import type { BadgeTone } from "./ui";
import type { Member, WorkerHost, WorkerCommand } from "./types";
export interface RowBadge {
    label: string;
    tone: BadgeTone;
    busy?: boolean;
}
const humanBadges = { available: { label: "Available", tone: "success" }, busy: { label: "Busy", tone: "danger" }, away: { label: "Away", tone: "warning" } } as const;
export const isManaged = (member: Pick<Member, "control_mode">) => member.control_mode === "managed";
export const hostOffline = (member: Member, hosts: WorkerHost[]) => isManaged(member) && Boolean(member.worker) && !hosts.some(host => host.host_id === member.worker!.host_id);
export interface AdapterOffer {compact: boolean; stop_task: boolean; change_model: boolean; autocompact: boolean}
/** Capabilities are static even when the adapter is temporarily unavailable. */
export function adapterOffer(member: Member, hosts: WorkerHost[]): AdapterOffer {
    const worker = member.worker;
    const adapter = hosts.find(host => host.host_id === worker?.host_id)?.report?.adapters.find(adapter => adapter.adapter === worker?.adapter);
    return {compact: adapter?.capabilities.compact ?? false, stop_task: adapter?.capabilities.stop_task ?? false, change_model: adapter?.capabilities.change_model ?? false, autocompact: Boolean(adapter?.autocompact)};
}
/** Whether Clear archives the old conversation in the worker's app (SCALEHOST R-10): the adapter offer lists `archive`. */
export const archivesOnClear = (member: Member, hosts: WorkerHost[]): boolean => hosts.find(host => host.host_id === member.worker?.host_id)?.report?.adapters.find(adapter => adapter.adapter === member.worker?.adapter)?.remove_options.includes("archive") ?? false;
/** W3b D-R21: lifecycle cells gated by the matching adapter's offer. */
export function workerActions(member: Member, hostOffline: boolean, offer: AdapterOffer): Array<"start" | "stop" | "stop_task" | "clear" | "compact"> {
    if (!isManaged(member) || !member.worker || hostOffline) return [];
    let actions: ReturnType<typeof workerActions>;
    switch (member.worker.state) {
        case "starting": case "recovering": actions = ["stop"]; break;
        case "running": actions = member.worker.sub_state === "busy" ? [...(offer.stop_task ? ["stop_task" as const] : []), "stop"] : ["stop", "clear", ...(offer.compact ? ["compact" as const] : [])]; break;
        case "limited": actions = ["start", "stop"]; break;
        case "stopped": actions = ["start"]; break;
        case "needs_you": actions = ["start", "stop", "clear"]; break;
        default: actions = []; break;
    }
    return actions;
}
/** Managed state comes only from the host's member report; mail pause does not stop the app. */
export function memberBadge(member: Member, pending?: Pick<WorkerCommand, "kind" | "state">): RowBadge {
    if (member.kind === "human") {
        const declared = member.human_status && humanBadges[member.human_status.state];
        if (member.presence !== "online") return { label: declared?.label ?? "Offline", tone: "outline" };
        return declared ?? { label: "Online", tone: "success" };
    }
    if (isManaged(member)) {
        const worker = member.worker;
        const badge: RowBadge = !worker ? (pending?.state === "pending" && (pending.kind === "create" || pending.kind === "add_existing") ? { label: "Creating…", tone: "neutral", busy: true } : { label: "Not reported yet", tone: "outline" }) : worker.state === "starting" ? { label: "Starting", tone: "neutral", busy: true } : worker.state === "recovering" ? { label: "Recovering", tone: "warning", busy: true } : worker.state === "limited" ? { label: "Limit reached", tone: "warning" } : worker.state === "stopped" ? { label: "Stopped", tone: "outline" } : worker.state === "needs_you" ? { label: "Needs you", tone: "warning" } : worker.state !== "running" ? { label: worker.state, tone: "outline" } : worker.sub_state === "busy" ? { label: "Busy", tone: "accent" } : { label: "Idle", tone: "neutral" };
        return { ...badge, label: badge.label + (member.mail_paused ? " · messages paused" : "") };
    }
    if (member.presence !== "online")
        return { label: member.mail_paused ? "Messages paused" : "Offline", tone: "outline" };
    const activity = member.activity;
    if (!activity || activity.historical)
        return { label: member.mail_paused ? "Unknown · messages paused" : "Unknown", tone: "outline" };
    const badge = ({ busy: { label: "Busy", tone: "accent" }, waiting: { label: "Waiting", tone: "warning" }, idle: { label: "Idle", tone: "neutral" }, unavailable: { label: "Unavailable", tone: "warning" }, unknown: { label: "Unknown", tone: "outline" } } as const)[activity.status] ?? { label: "Unknown", tone: "outline" };
    return {...badge, label: badge.label + (member.mail_paused ? " · messages paused" : "")};
}
export interface RowFact {
    kind: "task";
    text: string;
    warn: boolean;
    at?: string;
    stale?: boolean;
}
export function rowStatus(member: Member, pending?: Pick<WorkerCommand, "kind" | "state">): {
    badge: RowBadge;
    fact: RowFact | undefined;
} {
    const badge = memberBadge(member, pending);
    const text = workerActivity(member) ?? (badge.label.startsWith("Busy") ? member.runtime?.title?.text : undefined);
    return {badge, fact: text ? {kind: "task", text, warn: false} : undefined};
}
export const workerBusy = (member: Member): boolean => isManaged(member) && member.worker?.state === "running" && member.worker.sub_state === "busy";
export const workerActivity = (member: Member): string | undefined => workerBusy(member) ? member.worker?.activity?.text : undefined;
export const cardChipText = (member: Pick<Member, "control_mode">, app: string | undefined) => isManaged(member) ? app : ["Unmanaged", app].filter(Boolean).join(" · ");

/** Whether a click is on the row itself: inside it in the page, and not on one of its controls. A click inside a card the row opened (drawn in a portal) bubbles to the row through React and is neither. */
export function isRowBodyClick(row: Element, target: EventTarget | null): boolean {
  if (!(target instanceof Element) || !row.contains(target)) return false;
  return !target.closest("button, a, [role=button], [role=menu], .member-actions");
}
