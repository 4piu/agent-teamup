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
/** W3 D-R21: actions use only the reported lifecycle state and host presence. */
export function workerActions(member: Member, hostOffline: boolean): Array<"start" | "stop" | "clear" | "change_model"> {
    if (!isManaged(member) || !member.worker || hostOffline) return [];
    switch (member.worker.state) {
        case "starting": case "recovering": return ["stop"];
        case "running": return member.worker.sub_state === "busy" ? ["stop"] : ["stop", "clear", "change_model"];
        case "stopped": return ["start"];
        case "needs_you": return ["start", "stop", "clear"];
    }
}
/** Managed state comes only from the host's member report; mail pause does not stop the app. */
export function memberBadge(member: Member, pending?: Pick<WorkerCommand, "kind" | "state">): RowBadge {
    if (member.kind === "human")
        return member.presence !== "online" ? { label: "Offline", tone: "outline" } : humanBadges[member.human_status?.state as keyof typeof humanBadges] ?? { label: "Online", tone: "success" };
    if (isManaged(member)) {
        const worker = member.worker;
        const badge: RowBadge = !worker ? (pending?.state === "pending" && (pending.kind === "create" || pending.kind === "add_existing") ? { label: "Creating…", tone: "neutral", busy: true } : { label: "Not reported yet", tone: "outline" }) : worker.state === "starting" ? { label: "Starting", tone: "neutral", busy: true } : worker.state === "recovering" ? { label: "Recovering", tone: "warning", busy: true } : worker.state === "stopped" ? { label: "Stopped", tone: "outline" } : worker.state === "needs_you" ? { label: "Needs you", tone: "warning" } : worker.sub_state === "busy" ? { label: "Working", tone: "accent" } : { label: "Idle", tone: "neutral" };
        return { ...badge, label: badge.label + (member.mail_paused ? " · mail paused" : "") };
    }
    if (member.presence !== "online")
        return { label: member.mail_paused ? "Offline · mail paused" : "Offline", tone: "outline" };
    const activity = member.activity;
    if (!activity || activity.historical)
        return { label: member.mail_paused ? "Unknown · mail paused" : "Unknown", tone: "outline" };
    const badge = ({ busy: { label: "Working", tone: "accent" }, waiting: { label: "Waiting", tone: "warning" }, idle: { label: "Idle", tone: "neutral" }, unavailable: { label: "Unavailable", tone: "warning" }, unknown: { label: "Unknown", tone: "outline" } } as const)[activity.status] ?? { label: "Unknown", tone: "outline" };
    return {...badge, label: badge.label + (member.mail_paused ? " · mail paused" : "")};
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
} { const badge = memberBadge(member, pending); return { badge, fact: badge.label.startsWith("Working") && member.runtime?.title?.text ? { kind: "task", text: member.runtime.title.text, warn: false } : undefined }; }
export const cardChipText = (member: Pick<Member, "control_mode">, app: string | undefined) => [isManaged(member) ? "Managed" : "BYOC", app].filter(Boolean).join(" · ");
