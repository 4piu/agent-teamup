import type { BadgeTone } from "./ui";
import { t } from "./i18n";
import type { Member, WorkerHost, WorkerCommand } from "./types";
export interface RowBadge {
    label: string;
    tone: BadgeTone;
    busy?: boolean;
    /** Which plain state the label shows (for code that must not compare translated text); absent for any other label. */
    kind?: "online" | "offline" | "busy" | "idle";
    /** The label is Busy, with or without "messages paused" (code must not read the words). */
    showsBusy?: boolean;
}
/** A row badge with "messages paused" added in the catalog's own word order. */
function withPaused(badge: RowBadge, paused: boolean): RowBadge {
    if (!paused) return badge;
    return {...badge, label: t("memberRow.labelPaused", {label: badge.label}), kind: undefined, showsBusy: badge.kind === "busy"};
}
const humanBadges = () => ({ available: { label: t("memberRow.available"), tone: "success" }, busy: { label: t("memberRow.busy"), tone: "danger", kind: "busy" }, away: { label: t("memberRow.away"), tone: "warning" } } as const);
export const isManaged = (member: Pick<Member, "control_mode">) => member.control_mode === "managed";
export const ownerLimitHold = (member: Member) => member.kind === "agent" && member.control_mode === "byoc" &&
    member.membership === "active" && member.presence === "online" && !member.activity?.historical ? member.activity?.limit_hold : undefined;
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
        const declared = member.human_status && humanBadges()[member.human_status.state];
        if (member.presence !== "online") return declared ? { label: declared.label, tone: "outline", kind: "kind" in declared ? declared.kind : undefined } : { label: t("memberRow.offline"), tone: "outline", kind: "offline" };
        return declared ?? { label: t("memberRow.online"), tone: "success", kind: "online" };
    }
    if (isManaged(member)) {
        const worker = member.worker;
        const badge: RowBadge = !worker ? (pending?.state === "pending" && (pending.kind === "create" || pending.kind === "add_existing") ? { label: t("memberRow.creating"), tone: "neutral", busy: true } : { label: t("memberRow.notReported"), tone: "outline" }) : worker.state === "starting" ? { label: t("memberRow.starting"), tone: "neutral", busy: true } : worker.state === "recovering" ? { label: t("memberRow.recovering"), tone: "warning", busy: true } : worker.state === "limited" ? { label: t("memberRow.limitReached"), tone: "warning" } : worker.state === "stopped" ? { label: t("memberRow.stopped"), tone: "outline" } : worker.state === "needs_you" ? { label: t("memberRow.needsYou"), tone: "warning" } : worker.state !== "running" ? { label: worker.state, tone: "outline" } : worker.sub_state === "busy" ? { label: t("memberRow.busy"), tone: "accent", kind: "busy" } : { label: t("memberRow.idle"), tone: "neutral", kind: "idle" };
        return withPaused(badge, Boolean(member.mail_paused));
    }
    if (ownerLimitHold(member)) return {label: t("memberRow.limitReached"), tone: "warning"};
    if (member.presence !== "online")
        return { label: member.mail_paused ? t("memberRow.messagesPaused") : t("memberRow.offline"), tone: "outline", kind: member.mail_paused ? undefined : "offline" };
    const activity = member.activity;
    if (!activity || activity.historical)
        return { label: member.mail_paused ? t("memberRow.unknownPaused") : t("memberRow.unknown"), tone: "outline" };
    const badge = ({ busy: { label: t("memberRow.busy"), tone: "accent", kind: "busy" }, waiting: { label: t("memberRow.waiting"), tone: "warning" }, idle: { label: t("memberRow.idle"), tone: "neutral", kind: "idle" }, unavailable: { label: t("memberRow.unavailable"), tone: "warning" }, unknown: { label: t("memberRow.unknown"), tone: "outline" } } as const)[activity.status] ?? { label: t("memberRow.unknown"), tone: "outline" };
    return withPaused({...badge, kind: "kind" in badge ? badge.kind : undefined}, Boolean(member.mail_paused));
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
    const text = workerActivity(member) ?? (badge.kind === "busy" || badge.showsBusy ? member.runtime?.title?.text : undefined);
    return {badge, fact: text ? {kind: "task", text, warn: false} : undefined};
}
export const workerBusy = (member: Member): boolean => isManaged(member) && member.worker?.state === "running" && member.worker.sub_state === "busy";
export const workerActivity = (member: Member): string | undefined => workerBusy(member) ? member.worker?.activity?.text : undefined;
export const cardChipText = (member: Pick<Member, "control_mode">, app: string | undefined) => isManaged(member) ? app : app ? t("memberRow.unmanagedApp", {app}) : t("memberRow.unmanaged");

/** Whether a click is on the row itself: inside it in the page, and not on one of its controls. A click inside a card the row opened (drawn in a portal) bubbles to the row through React and is neither. */
export function isRowBodyClick(row: Element, target: EventTarget | null): boolean {
  if (!(target instanceof Element) || !row.contains(target)) return false;
  return !target.closest("button, a, [role=button], [role=menu], .member-actions");
}
