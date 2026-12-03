import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import {newRequestKey} from "./request-key";
import type { RoomController } from "./state";
import type { HostAdapter, Member, OpenCommand, WorkerCommand, WorkerKind } from "./types";
import { HTTPError, TransportResponseLostError } from "./transport";
import { failureShown, roomErrorText } from "./failure";
import { say, type Text } from "./words";
import { Alert, Button, Input, Select } from "./ui";
import { formattingLocale, t, useT } from "./i18n";
export type AutocompactValue = {selection: "" | "auto" | "limit"; text: string};
type AutocompactRange = NonNullable<HostAdapter["autocompact"]>;
export function autocompactChoice(selection: string, text: string, range: AutocompactRange): {value: "auto" | number} | {problem: string} {
    if (selection === "auto") return {value: "auto"};
    const value = Number(text);
    return selection === "limit" && /^[0-9]+$/.test(text) && value >= range.min && value <= range.max
        ? {value} : {problem: t("worker.enterRange", {min: range.min.toLocaleString(formattingLocale()), max: range.max.toLocaleString(formattingLocale())})};
}
export function AutocompactFields({app, range, value, onChange, placeholder}: {app: string; range?: AutocompactRange; value: AutocompactValue; onChange: (value: AutocompactValue) => void; placeholder?: string}) {
    const t = useT();
    const limited = Boolean(range && !placeholder && value.selection === "limit");
    const choice = range ? autocompactChoice(value.selection, value.text, range) : undefined;
    const problem = limited && choice && "problem" in choice ? choice.problem : undefined;
    return <><label>{t("worker.autocompact")}<Select disabled={!range || Boolean(placeholder)} value={range && !placeholder ? value.selection : ""} onChange={event => onChange({...value, selection: event.target.value as AutocompactValue["selection"]})}>
        {placeholder || !range ? <option value="">{placeholder ?? t("worker.notOfferedBy", {app})}</option> : <>
        {value.selection === "" && <option value="" disabled>{t("worker.choose")}</option>}
        <option value="auto">{t("worker.atDefault", {app})}</option><option value="limit">{t("worker.atLimit")}</option></>}
    </Select></label>
    <label>{t("worker.compactAt")}<Input className="ui-input" type="text" inputMode="numeric" disabled={!limited} value={limited ? value.text : ""} aria-invalid={Boolean(problem)} onChange={event => onChange({...value, text: event.target.value})}/></label>
    <p className="agent-choice-status" role="alert">{problem}</p></>;
}
export const adapterName = (adapter: string) => ({ "claude-stream-json": "Claude Code", "codex-app-server": "Codex", "copilot-acp": "Copilot", "opencode-service": "OpenCode", "antigravity-acp": "Antigravity" }[adapter] ?? adapter);
const workerRefusalCodes = new Set(["forbidden", "no_host", "host_not_connected", "host_offline", "name_taken", "unknown_value", "input_invalid", "adapter_unavailable", "conversation_in_room", "byoc_worker", "not_found", "member_removed"]);
export function workerFailure(error: unknown): Text {
    const refusal = error instanceof HTTPError ? (error.document as {error?: {code?: string; message?: unknown}})?.error : undefined;
    if (refusal?.code && workerRefusalCodes.has(refusal.code) && typeof refusal.message === "string") return roomErrorText(refusal.code, refusal.message);
    return failureShown(error);
}
export const useWorkers = (controller: RoomController) => useSyncExternalStore(controller.workers.subscribe, controller.workers.current, controller.workers.current);
/** Hold an exact command while a dialog is open, independently of a newer command for the same member. */
export function useWorkerCommand(controller: RoomController, submitted: WorkerCommand | undefined) {
    const view = useWorkers(controller);
    useEffect(() => submitted ? controller.workers.watch(submitted.member_id, submitted.command_id) : undefined, [controller, submitted?.member_id, submitted?.command_id]);
    return submitted ? (view.commands[submitted.command_id] ?? submitted) : undefined;
}
export const commandAge = (created: string, now = Date.now()) => { const seconds = Math.max(0, Math.floor((now - Date.parse(created)) / 1000)); return seconds < 60 ? `${seconds}s` : seconds < 3600 ? `${Math.floor(seconds / 60)}m` : `${Math.floor(seconds / 3600)}h`; };
export const newestPendingCommand = (items: OpenCommand[], member: string) => items.find(item => item.command.member_id === member && item.command.state === "pending");
/** The words of a pending command's status, one entry per line (R-22); the card shows them as lines and a member row joins them. */
const pendingWords = ({command, member_name}: OpenCommand, busy: boolean): string[] => {
    if (command.kind === "change_model" && busy) {
        const {model, effort} = command.args as {model?: string; effort?: string | null};
        return [effort ? t("worker.modelChangesEffort", {model, effort}) : t("worker.modelChanges", {model})];
    }
    const kindLine = command.kind === "create" || command.kind === "add_existing" ? t("worker.creating", {name: member_name}) : command.kind === "change_model" ? t("worker.changingModel") : undefined;
    return [...(kindLine ? [kindLine] : []), t("worker.waiting", {age: commandAge(command.created_at)})];
};
const useSecondTick = () => {
    const [, tick] = useState(0);
    useEffect(() => { const timer = window.setInterval(() => tick(value => value + 1), 1000); return () => window.clearInterval(timer); }, []);
};
/** A page projection of the room's open set, independent of a dialog admission. */
export function PendingWorkerStatus({item, busy = false}: {item: OpenCommand; busy?: boolean}) {
    useT();
    useSecondTick();
    return <div className="worker-command-status" role="status">{pendingWords(item, busy).map(line => <p key={line}>{line}</p>)}</div>;
}
/** The same words as one line of text, for a member row's second line (AT-335). */
export function PendingLineText({item, busy = false}: {item: OpenCommand; busy?: boolean}) {
    useT();
    useSecondTick();
    return <>{pendingWords(item, busy).join(" · ")}</>;
}
export function WorkerRemovalArea({controller, members}: {controller: RoomController; members: Member[]}) {
    const workers = useWorkers(controller), active = new Set(members.filter(member => member.membership !== "dismissed" && !member.dismissed_at).map(member => member.id));
    const removals = workers.openCommands.filter(item => item.command.kind === "remove" && !active.has(item.command.member_id));
    if (!removals.length) return null;
    return <div className="worker-removals">{removals.map(({command, member_name}) => <WorkerCommandStatus key={command.command_id} command={command} removing={member_name}/>)}</div>;
}
export function WorkerCommandStatus({ command, removing, creating }: {
    command: WorkerCommand;
    removing?: string;
    creating?: string;
}) {
    const t = useT();
    const [, tick] = useState(0);
    useEffect(() => { if (command.state !== "pending" && !(removing && command.state === "unknown"))
        return; const timer = window.setInterval(() => tick(n => n + 1), 1000); return () => window.clearInterval(timer); }, [command.state, removing]);
    if (command.state === "done")
        return removing ? <p role="status">{t("worker.removedStopped")}</p> : null;
    if (command.state === "refused" || command.state === "failed")
        return <Alert tone="error" title={removing ? t("worker.removingFailed", {name: removing, text: command.result_text ?? ""}) : command.result_text ?? ""}/>;
    if (command.state === "unknown")
        return <p className="dialog-result result-unknown" role="alert">{command.result_text}</p>;
    return <p role="status">{removing && <>{t("worker.removing", {name: removing})} </>}{creating && <>{t("worker.creating", {name: creating})} </>}{command.kind === "change_model" && <>{t("worker.changingModel")} </>}{t("worker.waiting", {age: commandAge(command.created_at)})}</p>;
}
/** One admission per deliberate action. A lost admission retries its identical frozen args and key. */
export function WorkerCommandForm({ memberID, kind, args, controller, onDone, label, disabled, children, removing, closeOnAdmission }: {
    memberID: string;
    kind: WorkerKind;
    args: Record<string, unknown>;
    controller: RoomController;
    onDone: () => void;
    label: string;
    disabled?: boolean;
    children?: ReactNode;
    removing?: string;
    /** Close as soon as the room admits the command, instead of when it is done. */
    closeOnAdmission?: boolean;
}) {
    const t = useT();
    const [submitted, setSubmitted] = useState<WorkerCommand>();
    const command = useWorkerCommand(controller, submitted);
    const [busy, setBusy] = useState(false), [error, setError] = useState<Text>(), [uncertain, setUncertain] = useState(false);
    const request = useRef<{
        key: string;
        args: Record<string, unknown>;
    } | undefined>(undefined);
    const alive = useRef(true);
    useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
    const closeAtSubmit = useRef(false);
    useEffect(() => { if (command?.state === "done" || closeAtSubmit.current && command?.state === "pending")
        onDone(); }, [command?.state, onDone]);
    const terminal = kind !== "remove" && (command?.state === "refused" || command?.state === "failed");
    async function submit() {
        if (busy || command && !terminal || disabled && !uncertain)
            return;
        if (!uncertain)
            request.current = { key: newRequestKey(), args: structuredClone(args) };
        const sent = request.current!;
        closeAtSubmit.current = Boolean(closeOnAdmission);
        setBusy(true);
        setError(undefined);
        try {
            const result = await controller.workers.submit(memberID, kind, sent.args, sent.key);
            if (alive.current) {
                setSubmitted(result);
                setUncertain(false);
            }
        }
        catch (cause) {
            if (alive.current) {
                setError(workerFailure(cause));
                setUncertain(cause instanceof TransportResponseLostError);
            }
        }
        finally {
            if (alive.current)
                setBusy(false);
        }
    }
    const locked = busy || uncertain || Boolean(command && !terminal);
    // showModal needs the native attribute: React's autoFocus runs while the dialog is still closed.
    return <form className="compact-form" onSubmit={event => { event.preventDefault(); void submit(); }}><fieldset className="add-agent-entry" disabled={locked}>{children}</fieldset>
  {command && <WorkerCommandStatus command={command} removing={removing}/>}
  {error && <Alert tone="error" title={say(error)}/>}
  <div className="dialog-actions"><Button variant="outline" type="button" autoFocus={kind === "remove"}
    ref={kind === "remove" ? (button) => { if (button) button.autofocus = true; } : undefined} onClick={onDone}>{t("worker.cancel")}</Button>
   <Button variant={kind === "remove" ? "destructive" : "default"} type="submit" disabled={busy || (!uncertain && (disabled || Boolean(command && !terminal)))}>{uncertain ? t("worker.retrySame") : label}</Button></div></form>;
}
export function WorkerModelFields({ adapter, model, effort, onModel, onEffort }: {
    adapter: HostAdapter;
    model: string;
    effort: string;
    onModel: (value: string) => void;
    onEffort: (value: string) => void;
}) {
    const t = useT();
    const efforts = adapter.models.find(item => item.model === model)?.efforts ?? [];
    return <><label>{t("worker.model")}<Select value={model} onChange={event => onModel(event.target.value)}><option value="" disabled>{t("worker.chooseModel")}</option>{adapter.models.map(item => <option key={item.model} value={item.model}>{item.model}</option>)}</Select></label>
 {efforts.length > 0 && <label>{t("worker.effort")}<Select value={effort} onChange={event => onEffort(event.target.value)}><option value="" disabled>{t("worker.chooseEffort")}</option>{efforts.map(value => <option key={value} value={value}>{value}</option>)}</Select></label>}</>;
}
