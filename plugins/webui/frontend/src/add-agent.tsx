import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import type { RoomController } from "./state";
import type { AddExistingWorkerArgs, CreateWorkerArgs, HostAdapter, WorkerCommand, WorkerHost } from "./types";
import { TransportResponseLostError } from "./transport";
import { Alert, Button, Dialog, Input, Select } from "./ui";
import { adapterName, useWorkerCommand, useWorkers, workerFailure, WorkerCommandStatus, WorkerModelFields } from "./worker-ui";
import "./dialog-results.css";
const byteLength = (value: string) => new TextEncoder().encode(value).length;
export const memberNameProblem = (name: string) => name.trim() && byteLength(name) > 128 ? "The name is over 128 bytes." : undefined;
export const memberDescriptionProblem = (description: string) => byteLength(description) > 4096 ? "The description is over 4,096 bytes." : undefined;
export const memberDetailsProblem = (name: string, description: string) => memberNameProblem(name) || memberDescriptionProblem(description);
export interface WorkerTemplate {
    adapter: HostAdapter["adapter"];
    model?: string;
    reasoning_effort?: string;
}
/** Config key order is the template order; availability is the selected host's report. */
export function availableTemplates(templates: unknown, host: WorkerHost): Array<{
    key: string;
    value: WorkerTemplate;
}> {
    if (!templates || typeof templates !== "object" || Array.isArray(templates))
        return [];
    return Object.entries(templates).filter((entry): entry is [
        string,
        WorkerTemplate
    ] => Boolean(entry[1] && typeof entry[1] === "object" && host.report?.adapters.some(adapter => adapter.adapter === (entry[1] as WorkerTemplate).adapter))).map(([key, value]) => ({ key, value }));
}
export function initialModel(template: WorkerTemplate, adapter: HostAdapter) { const model = adapter.models.find(item => item.model === template.model); return { model: model?.model ?? "", effort: model?.efforts.includes(template.reasoning_effort ?? "") ? template.reasoning_effort! : "" }; }
export function AddAgentDialog({ controller, onClose }: {
    controller: RoomController;
    names?: Map<string, string>;
    onClose: () => void;
}) {
    return <Dialog open className="add-agent" title="Add agent" onClose={onClose} actions="none"><AddAgentForm controller={controller} onClose={onClose}/></Dialog>;
}
export function AddAgentForm({ controller, onClose }: {
    controller: RoomController;
    onClose: () => void;
}) {
    const workers = useWorkers(controller), config = useSyncExternalStore(controller.configSettings.subscribe, controller.configSettings.current, controller.configSettings.current);
    const [chosen, setChosen] = useState<WorkerHost>(), [ready, setReady] = useState(false);
    useEffect(() => { let current = true; void Promise.all([controller.workers.refreshHosts(), controller.configSettings.load()]).then(() => { if (current)
        setReady(true); }); return () => { current = false; }; }, [controller]);
    useEffect(() => { if (ready && !chosen && workers.hostsLoaded && workers.hosts.length === 1)
        setChosen(workers.hosts[0]); }, [ready, chosen, workers.hostsLoaded, workers.hosts]);
    if (!chosen && (workers.error || config.error))
        return <p role="alert">{workers.error ?? config.error}</p>;
    if (!ready || !workers.hostsLoaded || !config.document)
        return <p role={workers.error || config.error ? "alert" : "status"}>{workers.error ?? config.error ?? "Loading…"}</p>;
    if (!chosen && workers.hosts.length === 0)
        return <p role="status">Managed agents are starting or not running. Check them in Settings.</p>;
    if (!chosen && workers.hosts.length > 1)
        return <p role="alert">More than one machine can run agents. Teamup can't choose between them yet.</p>;
    if (!chosen) return <p role="status">Loading…</p>;
    // The entry keeps the host report read when it opened. Later host hints must not replace an admitted form.
    const host = chosen, templates = availableTemplates(config.document.templates, host);
    return <AddOnHost key={host.host_id} host={host} templates={templates} controller={controller} onClose={onClose}/>;
}
function AddOnHost({ host, templates, controller, onClose }: {
    host: WorkerHost;
    templates: Array<{
        key: string;
        value: WorkerTemplate;
    }>;
    controller: RoomController;
    onClose: () => void;
}) {
    const [locked, setLocked] = useState(false);
    const [template, setTemplate] = useState(templates[0]?.key ?? ""), [mode, setMode] = useState<"create" | "add_existing">("create");
    const selected = templates.find(item => item.key === template), adapter = host.report?.adapters.find(item => item.adapter === selected?.value.adapter);
    return <div className="compact-form"><label>Template<Select disabled={locked} value={template} onChange={event => setTemplate(event.target.value)}>{templates.map(item => <option key={item.key} value={item.key}>{item.key}</option>)}</Select></label>
  {selected && <p>App: {adapterName(selected.value.adapter)}</p>}
  <label>Add<Select disabled={locked} value={mode} onChange={event => setMode(event.target.value as typeof mode)}><option value="create">Start new</option><option value="add_existing">Add existing</option></Select></label>
  {selected && adapter ? <AddEntry key={`${template}:${mode}`} template={selected} adapter={adapter} host={host} mode={mode} controller={controller} onDone={onClose} onLock={setLocked}/> : <div className="dialog-actions"><Button variant="outline" type="button" onClick={onClose}>Cancel</Button><Button disabled>{mode === "create" ? "Create" : "Add"}</Button></div>}
 </div>;
}
function AddEntry({ template, adapter, host, mode, controller, onDone, onLock }: {
    template: {
        key: string;
        value: WorkerTemplate;
    };
    adapter: HostAdapter;
    host: WorkerHost;
    mode: "create" | "add_existing";
    controller: RoomController;
    onDone: () => void;
    onLock: (locked: boolean) => void;
}) {
    const defaults = initialModel(template.value, adapter), [model, setModel] = useState(defaults.model), [effort, setEffort] = useState(defaults.effort), [folder, setFolder] = useState(host.report!.default_folder), [conversation, setConversation] = useState(""), [name, setName] = useState(""), [description, setDescription] = useState("");
    const [submitted, setSubmitted] = useState<WorkerCommand>(), command = useWorkerCommand(controller, submitted), [busy, setBusy] = useState(false), [uncertain, setUncertain] = useState(false), [error, setError] = useState<string>();
    const request = useRef<{
        kind: typeof mode;
        args: CreateWorkerArgs | AddExistingWorkerArgs;
        key: string;
    } | undefined>(undefined), alive = useRef(true);
    useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
    useEffect(() => { if (command?.state === "done")
        onDone(); }, [command?.state, onDone]);
    const terminal = command?.state === "failed" || command?.state === "refused", locked = busy || uncertain || Boolean(command && !terminal);
    useEffect(() => { onLock(locked); return () => onLock(false); }, [locked, onLock]);
    const chosen = adapter.models.find(item => item.model === model), problem = memberDetailsProblem(name, description);
    const valid = Boolean(name.trim() && !problem && (mode === "create" ? folder.trim() && chosen && (!chosen.efforts.length || chosen.efforts.includes(effort)) : adapter.candidates.some(item => item.conversation === conversation)));
    async function submit() {
        if (busy || command && !terminal)
            return;
        if (!uncertain) {
            const common = { host: host.host_id, template: template.key, display_name: name.trim(), description };
            request.current = { kind: mode, key: crypto.randomUUID(), args: mode === "create" ? { ...common, folder, model, effort: chosen?.efforts.length ? effort : null } : { ...common, adapter: template.value.adapter, conversation } };
        }
        const sent = request.current!;
        setBusy(true);
        setError(undefined);
        try {
            const result = sent.kind === "create" ? await controller.workers.create("create", sent.args as CreateWorkerArgs, sent.key) : await controller.workers.create("add_existing", sent.args as AddExistingWorkerArgs, sent.key);
            if (alive.current) {
                setSubmitted(result.command);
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
    return <form className="compact-form" onSubmit={event => { event.preventDefault(); if (valid || uncertain)
        void submit(); }}><fieldset className="add-agent-entry" disabled={locked}>
  {mode === "create" ? <><WorkerModelFields adapter={adapter} model={model} effort={effort} onModel={value => { setModel(value); setEffort(""); }} onEffort={setEffort}/><label>Folder<Input required value={folder} onChange={event => setFolder(event.target.value)}/></label></> : <label>Conversation<Select value={conversation} onChange={event => setConversation(event.target.value)}><option value="" disabled>Choose a conversation</option>{adapter.candidates.map(item => <option key={item.conversation} value={item.conversation}>{item.title} · {item.folder}</option>)}</Select></label>}
  <label>Name<Input required value={name} onChange={event => setName(event.target.value)}/></label><label>Description<Input value={description} onChange={event => setDescription(event.target.value)}/></label>
 </fieldset>{problem && <p role="alert">{problem}</p>}{error && <Alert tone="error" title={error}/>}{command && <WorkerCommandStatus command={command} creating={mode === "create" ? name.trim() : undefined}/>}
 <div className="dialog-actions"><Button type="button" variant="outline" onClick={onDone}>Cancel</Button><Button type="submit" disabled={busy || !uncertain && (!valid || Boolean(command && !terminal))}>{uncertain ? "Retry the same change" : mode === "create" ? "Create" : "Add"}</Button></div></form>;
}
