import {useEffect, useState} from "react";
import {attachmentBytes} from "./bytes";
import {t} from "./i18n";
import {cpuText} from "./resource-format";
import {storagePartNames, type ResourceDiagnostics, type ResourceGroup, type StorageDiagnostics} from "./runtime";
import {say, type Text} from "./words";
import {Alert, Time} from "./ui";
import type {Member, PluginStatus} from "./types";

/** "Measured <time>" in the page's language, the time in the shared format with its full date as the title. */
function MeasuredAt({value}: {value: string}) {
  const [before, after] = t("resources.measuredAt", {time: "\u0001"}).split("\u0001");
  return <>{before}<Time value={value}/>{after}</>;
}
const agentManagerID = "teamup.session-manager";
const partKeys = {database: "resources.disk.database", attachments: "resources.disk.attachments", logs: "resources.disk.logs", programs: "resources.disk.programs", other: "resources.disk.other"} as const;

function DiskTable({storage}: {storage: StorageDiagnostics}) {
  let total = 0n, complete = true;
  const rows = storagePartNames.map(name => {
    const part = storage.parts[name];
    if ("bytes" in part) total += BigInt(part.bytes); else complete = false;
    return <tr key={name}><th scope="row">{t(partKeys[name])}</th>{"bytes" in part ? <td className="resources-number">{attachmentBytes(part.bytes)}</td> : <td className="resources-number" title={part.error}>{t("resources.cantMeasure")}</td>}</tr>;
  });
  return <table className="resources-table resources-disk" aria-label={t("resources.disk")}><tbody>{rows}
    <tr className="resources-total"><th scope="row">{t("resources.disk.total")}</th><td className="resources-number">{complete ? attachmentBytes(total.toString()) : t("resources.cantMeasure")}</td></tr></tbody></table>;
}

/** The room, then each plugin, with the managed workers right after Agent manager's row (last when it has none). */
function processRows(groups: ResourceGroup[], plugins: PluginStatus[], members: Member[], pluginName: (plugin: Pick<PluginStatus, "plugin_id" | "display_name">) => string) {
  const row = (group: ResourceGroup, name: string, indent: boolean, key: string) => {
    const cells = group.state === "measured" ? [cpuText(group.cpu_percent ?? 0), attachmentBytes(group.memory_bytes ?? 0)]
      : group.state === "not_running" ? [t("resources.notRunning"), t("resources.notRunning")] : [t("resources.cantMeasure"), t("resources.cantMeasure")];
    return <tr key={key} className={indent ? "resources-worker" : undefined} title={group.state === "unavailable" ? group.reason : undefined}>
      <th scope="row"><bdi dir="auto">{name}</bdi></th><td className="resources-number">{cells[0]}</td><td className="resources-number">{cells[1]}</td></tr>;
  };
  const workers = groups.filter(group => group.kind === "worker").map(group => row(group, members.find(member => member.id === group.member_id)?.display_name ?? group.member_id ?? "", true, `worker:${group.member_id}`));
  const rows = [];
  let placed = false;
  for (const group of groups) {
    if (group.kind === "worker") continue;
    if (group.kind === "room") { rows.push(row(group, t("resources.roomServer"), false, "room")); continue; }
    const plugin = plugins.find(item => item.plugin_id === group.plugin_id);
    rows.push(row(group, pluginName(plugin ?? {plugin_id: group.plugin_id ?? "", display_name: ""}), false, `plugin:${group.plugin_id}`));
    if (group.plugin_id === agentManagerID) { rows.push(...workers); placed = true; }
  }
  if (!placed) rows.push(...workers);
  return rows;
}

/** Diagnostics' Resources section: what the room's files take on disk, and what its processes use now. */
export function ResourcesSection({storage, resources, error, plugins, members, pluginName}: {storage?: StorageDiagnostics; resources?: ResourceDiagnostics; error?: Text; plugins: PluginStatus[]; members: Member[];
  pluginName: (plugin: Pick<PluginStatus, "plugin_id" | "display_name">) => string}) {
  return <section className="diagnostics-resources" aria-labelledby="resources-heading">
    <h3 id="resources-heading">{t("resources.title")}</h3>
    {storage && <><h4>{t("resources.disk")}</h4><DiskTable storage={storage}/></>}
    <h4>{t("resources.processes")}</h4>
    {error ? <Alert tone="error" title={say(error)}/> : resources && <table className="resources-table resources-processes" aria-label={t("resources.processes")}>
      <thead><tr><th scope="col">{t("resources.name")}</th><th scope="col" className="resources-number">{t("resources.cpuColumn")}</th><th scope="col" className="resources-number">{t("resources.memoryColumn")}</th></tr></thead>
      <tbody>{processRows(resources.groups, plugins, members, pluginName)}</tbody></table>}
    <p className="resources-note">{t("resources.notIncluded")}</p>
    {resources && !error && <p className="resources-note"><MeasuredAt value={resources.measured_at}/></p>}
  </section>;
}

/** The measured worker group for one member, read while the caller is mounted; undefined hides the fact. */
export function useWorkerResources(runtime: {watchResources(onRead: (value: ResourceDiagnostics | undefined) => void): () => void}, memberID: string, active: boolean): ResourceGroup | undefined {
  const [group, setGroup] = useState<ResourceGroup>();
  useEffect(() => {
    if (!active) { setGroup(undefined); return; }
    return runtime.watchResources(value => {
      const found = value?.groups.find(item => item.kind === "worker" && item.member_id === memberID && item.state === "measured");
      setGroup(previous => previous && found && previous.cpu_percent === found.cpu_percent && previous.memory_bytes === found.memory_bytes ? previous : found);
    });
  }, [runtime, memberID, active]);
  return group;
}
