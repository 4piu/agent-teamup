import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import {say, type Text} from "./words";
import {newRequestKey} from "./request-key";
import type { RoomController } from "./state";
import type { AddExistingWorkerArgs, CreateWorkerArgs, HostAdapter, WorkerCommand, WorkerHost } from "./types";
import { TransportResponseLostError } from "./transport";
import { Alert, Button, Dialog, Input, Select } from "./ui";
import { t, useT } from "./i18n";
import { adapterName, AutocompactFields, autocompactChoice, type AutocompactValue, useWorkerCommand, useWorkers, workerFailure, WorkerCommandStatus } from "./worker-ui";
export const memberNameProblem = (name: string) => name.trim() && (Array.from(name.trim()).length > 64 || /\p{Cc}/u.test(name.trim())) ? "Names must be 1–64 characters with no control characters." : undefined;
export const memberDescriptionProblem = (description: string) => Array.from(description).length > 4096 ? "Descriptions can be at most 4096 characters." : undefined;
export const memberDetailsProblem = (name: string, description: string) => memberNameProblem(name) || memberDescriptionProblem(description);
export interface WorkerTemplate {
    adapter: HostAdapter["adapter"];
    model?: string;
    reasoning_effort?: string;
}
function isTemplateMap(templates: unknown): templates is Record<string, unknown> {
    return templates !== null && typeof templates === "object" && !Array.isArray(templates);
}
/** Config key order is the template order; availability is the selected host's report. */
export function availableTemplates(templates: unknown, host: WorkerHost): Array<{
    key: string;
    value: WorkerTemplate;
}> {
    if (!isTemplateMap(templates))
        return [];
    return Object.entries(templates).filter((entry): entry is [
        string,
        WorkerTemplate
    ] => Boolean(entry[1] && typeof entry[1] === "object" && host.report?.adapters.some(adapter => adapter.available === true && adapter.adapter === (entry[1] as WorkerTemplate).adapter))).map(([key, value]) => ({ key, value }));
}
export function initialModel(template: WorkerTemplate, adapter: HostAdapter) { const model = adapter.models.find(item => item.model === template.model); return { model: model?.model ?? "", effort: model?.efforts.includes(template.reasoning_effort ?? "") ? template.reasoning_effort! : "" }; }
export function unavailableApps(templates: unknown, host: WorkerHost): string {
    if (!isTemplateMap(templates)) return "";
    const seen = new Set<string>(), messages: string[] = [];
    for (const template of Object.values(templates)) {
        if (!template || typeof template !== "object" || !("adapter" in template) || typeof template.adapter !== "string" || seen.has(template.adapter)) continue;
        seen.add(template.adapter);
        const offer = host.report?.adapters.find(item => item.adapter === template.adapter);
        if (offer?.available === false) messages.push(t("addAgent.unavailableTrying", {reason: offer.unavailable_reason}));
    }
    return messages.join(" ");
}
export function AddAgentDialog({ controller, onClose, mode }: {
    controller: RoomController;
    mode: "create" | "add_existing";
    onClose: () => void;
}) {
    const t = useT();
    return <Dialog open className="add-agent" title={mode === "create" ? t("addAgent.createTitle") : t("addAgent.addExistingTitle")} onClose={onClose} actions="close-button"><AddAgentForm controller={controller} mode={mode} onClose={onClose}/></Dialog>;
}
export function AddAgentForm({ controller, onClose, mode }: {
    controller: RoomController;
    mode: "create" | "add_existing";
    onClose: () => void;
}) {
    const t = useT();
    const workers = useWorkers(controller), config = useSyncExternalStore(controller.configSettings.subscribe, controller.configSettings.current, controller.configSettings.current);
    const [answered, setAnswered] = useState(false), [readRound, setReadRound] = useState(0), alive = useRef(true);
    const load = useCallback(async () => {
        await Promise.all([controller.workers.refreshHosts(), controller.configSettings.load()]);
        if (alive.current) { setAnswered(true); setReadRound(round => round + 1); }
    }, [controller]);
    useEffect(() => { alive.current = true; void load(); return () => { alive.current = false; }; }, [load]);
    const [admitted, setAdmitted] = useState<{host: WorkerHost; templates: ReturnType<typeof availableTemplates>}>();
    // Once submitted, host hints cannot replace the operation's report or its entry.
    const currentHost = workers.hosts.length === 1 ? workers.hosts[0] : undefined;
    const host = admitted?.host ?? currentHost;
    const appliedTemplates = config.document?.templates;
    const templates = admitted?.templates ?? (host ? availableTemplates(appliedTemplates, host) : []);
    const noAppliedTemplates = !isTemplateMap(appliedTemplates) || Object.keys(appliedTemplates).length === 0;
    const state = admitted ? "ready" : !answered ? "loading" : workers.hostsError || config.error ? "failed"
        : workers.hosts.length === 0 ? "no_host" : workers.hosts.length > 1 ? "many_hosts"
        : noAppliedTemplates ? "no_app" : templates.length === 0 ? "no_template" : "ready";
    const ready = state === "ready";
    // Add existing asks the host for a fresh conversation list once per opening.
    const [listStale, setListStale] = useState(false), asked = useRef(false);
    useEffect(() => {
        if (mode !== "add_existing" || !currentHost || asked.current) return;
        asked.current = true;
        void controller.workers.requestCandidates(currentHost.host_id).then(ok => { if (alive.current && !ok) setListStale(true); });
    }, [mode, currentHost, controller]);
    const [template, setTemplate] = useState(templates[0]?.key ?? "");
    const selected = ready ? templates.find(item => item.key === template) ?? templates[0] : undefined;
    const adapter = host?.report?.adapters.find(item => item.adapter === selected?.value.adapter);
    const [autocompact, setAutocompact] = useState<AutocompactValue>({selection: "auto", text: ""});
    const compactChoice = adapter?.autocompact ? autocompactChoice(autocompact.selection, autocompact.text, adapter.autocompact) : {value: "auto" as const};
    const [model, setModel] = useState(""), [effort, setEffort] = useState(""), [folder, setFolder] = useState(""), [conversation, setConversation] = useState(""), [name, setName] = useState(""), [description, setDescription] = useState("");
    // A chosen conversation that a fresh list no longer holds is unchosen; one still listed stays chosen.
    useEffect(() => {
        if (mode === "add_existing" && ready && !admitted && conversation && adapter && !adapter.candidates.some(item => item.conversation === conversation)) setConversation("");
    }, [mode, ready, admitted, adapter, conversation]);
    const configured = useRef(""), folderHost = useRef("");
    useEffect(() => {
        if (!ready || !host || !selected || !adapter) return;
        const key = `${host.host_id}:${selected.key}`;
        if (configured.current !== key) {
            configured.current = key;
            const defaults = initialModel(selected.value, adapter);
            setModel(defaults.model); setEffort(defaults.effort); setConversation("");
            setAutocompact({selection: "auto", text: ""});
        }
        if (folderHost.current !== host.host_id) { folderHost.current = host.host_id; setFolder(host.report!.default_folder); }
    }, [ready, host, selected, adapter]);
    const [submitted, setSubmitted] = useState<WorkerCommand>(), command = useWorkerCommand(controller, submitted), [busy, setBusy] = useState(false), [uncertain, setUncertain] = useState(false), [error, setError] = useState<Text>();
    const request = useRef<{
        kind: typeof mode;
        args: CreateWorkerArgs | AddExistingWorkerArgs;
        key: string;
    } | undefined>(undefined);
    useEffect(() => { if (command?.state === "done")
        onClose(); }, [command?.state, onClose]);
    const terminal = command?.state === "failed" || command?.state === "refused", locked = busy || uncertain || Boolean(command && !terminal);
    useEffect(() => {
        if (locked || state !== "failed" && state !== "no_host") return;
        const timer = setTimeout(() => { void load(); }, 5000);
        return () => clearTimeout(timer);
    }, [state, readRound, locked, load]);
    const chosen = adapter?.models.find(item => item.model === model), efforts = chosen?.efforts ?? [], nameProblem = memberNameProblem(name), descriptionProblem = memberDescriptionProblem(description), problem = nameProblem || descriptionProblem;
    const valid = Boolean(ready && name.trim() && !problem && "value" in compactChoice && (mode === "create" ? folder.trim() && chosen && (!efforts.length || efforts.includes(effort)) : adapter?.candidates.some(item => item.conversation === conversation)));
    const placeholder = state === "loading" ? t("addAgent.loading") : t("addAgent.unavailable");
    const unavailable = host ? unavailableApps(appliedTemplates, host) : "";
    const blockingStatus = state === "no_app" || (state === "no_template" && Boolean(unavailable));
    const status = state === "failed" ? t("addAgent.statusFailed")
        : state === "no_host" ? t("addAgent.statusNoHost")
        : state === "many_hosts" ? t("addAgent.statusManyHosts")
        : state === "no_app" ? t("addAgent.statusNoApp")
        : state === "no_template" ? unavailable || t("addAgent.statusNoTemplate")
        : ready ? [unavailable, mode === "add_existing" && listStale ? t("addAgent.listStale") : ""].filter(Boolean).join(" ") : "";
    const statusLine = <p key="status" className="agent-choice-status" role="status" data-wrap={blockingStatus || undefined} title={status}>{status}</p>;
    async function submit() {
        if (busy || command && !terminal)
            return;
        if (!uncertain) {
            if (!host || !selected || !adapter || !("value" in compactChoice)) return;
            setAdmitted({host, templates});
            const common = { autocompact: compactChoice.value, host: host.host_id, template: selected.key, display_name: name.trim(), description };
            request.current = { kind: mode, key: newRequestKey(), args: mode === "create" ? { ...common, folder, model, effort: efforts.length ? effort : null } : { ...common, adapter: selected.value.adapter, conversation } };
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
        void submit(); }}><div className="add-agent-content" role="region" aria-label={t("addAgent.choices")} tabIndex={0}>{blockingStatus && statusLine}<fieldset className="add-agent-entry" disabled={locked}>
  <label>{t("addAgent.template")}<Select disabled={locked || !ready} value={selected?.key ?? ""} onChange={event => setTemplate(event.target.value)}>{ready ? templates.map(item => <option key={item.key} value={item.key}>{item.key}</option>) : <option value="">{placeholder}</option>}</Select></label>
  <p className="agent-app">{t("addAgent.app", {app: selected ? adapterName(selected.value.adapter) : placeholder})}</p>
  {mode === "create" ? <>
   <label>{t("addAgent.model")}<Select disabled={!ready} value={ready ? model : ""} onChange={event => {setModel(event.target.value);setEffort("");}}>{ready ? <><option value="" disabled>{t("addAgent.chooseModel")}</option>{adapter?.models.map(item => <option key={item.model} value={item.model}>{item.model}</option>)}</> : <option value="">{placeholder}</option>}</Select></label>
   <label>{t("addAgent.effort")}<Select disabled={!ready || !efforts.length} value={ready && efforts.length ? effort : ""} onChange={event => setEffort(event.target.value)}>{!ready ? <option value="">{placeholder}</option> : efforts.length ? <><option value="" disabled>{t("addAgent.chooseEffort")}</option>{efforts.map(value => <option key={value} value={value}>{value}</option>)}</> : <option value="">{t("addAgent.noEffort")}</option>}</Select></label>
   <AutocompactFields app={adapter ? adapterName(adapter.adapter) : t("addAgent.thisApp")} range={adapter?.autocompact} placeholder={!ready ? placeholder : undefined} value={autocompact} onChange={setAutocompact}/>
   <label>{t("addAgent.folder")}<Input className="ui-input" required disabled={!ready} value={ready ? folder : ""} onChange={event => setFolder(event.target.value)}/></label>
  </> : <label>{t("addAgent.conversation")}<Select disabled={!ready || !adapter?.candidates.length} value={ready ? conversation : ""} onChange={event => setConversation(event.target.value)}>{!ready ? <option value="">{placeholder}</option> : adapter?.candidates.length ? <><option value="" disabled>{t("addAgent.chooseConversation")}</option>{adapter.candidates.map(item => <option key={item.conversation} value={item.conversation}>{item.title} · {item.folder}</option>)}</> : <option value="">{t("addAgent.noConversations")}</option>}</Select></label>}
  {mode === "add_existing" && <AutocompactFields app={adapter ? adapterName(adapter.adapter) : t("addAgent.thisApp")} range={adapter?.autocompact} placeholder={!ready ? placeholder : undefined} value={autocompact} onChange={setAutocompact}/>}
  <div className="add-agent-input"><label>{t("addAgent.name")}<Input className="ui-input" required value={name} aria-invalid={nameProblem ? true : undefined} title={nameProblem || undefined} onChange={event => setName(event.target.value)}/></label><p className="agent-choice-status" role="alert" title={nameProblem || undefined}>{nameProblem}</p></div>
  <div className="add-agent-input"><label>{t("addAgent.description")}<Input className="ui-input" value={description} aria-invalid={descriptionProblem ? true : undefined} title={descriptionProblem || undefined} onChange={event => setDescription(event.target.value)}/></label><p className="agent-choice-status" role="alert" title={descriptionProblem || undefined}>{descriptionProblem}</p></div>
 </fieldset>{!blockingStatus && statusLine}</div>
 {(error || command) && <div className="add-agent-result">{error && <Alert tone="error" title={say(error)}/>}{command && <WorkerCommandStatus command={command} creating={name.trim()}/>}</div>}
 <div className="dialog-actions"><Button type="button" variant="outline" onClick={onClose}>{t("addAgent.cancel")}</Button><span className="disabled-reason" title={problem || undefined}><Button type="submit" disabled={busy || !uncertain && (!valid || Boolean(command && !terminal))}>{uncertain ? t("addAgent.retrySame") : mode === "create" ? t("addAgent.create") : t("addAgent.add")}</Button></span></div></form>;
}
