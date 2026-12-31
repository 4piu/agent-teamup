import {useEffect, useState} from "react";
import {attachmentBytes} from "./bytes";
import {t, useT} from "./i18n";
import {cpuText, workerResourcesText} from "./resource-format";
import {storagePartNames, type ResourceDiagnostics, type ResourceGroup, type StorageDiagnostics} from "./runtime";
import {say, type Text} from "./words";
import {Alert, Time} from "./ui";
import {Icon} from "./icons";
import type {Member, PluginStatus} from "./types";

/** "Measured <time>" in the page's language, the time in the shared format with its full date as the title. */
function MeasuredAt({value}: {value: string}) {
  const [before, after] = t("resources.measuredAt", {time: "\u0001"}).split("\u0001");
  return <>{before}<Time value={value}/>{after}</>;
}
const agentManagerID = "teamup.session-manager";
const partKeys = {database: "resources.disk.database", attachments: "resources.disk.attachments", logs: "resources.disk.logs", programs: "resources.disk.programs", other: "resources.disk.other"} as const;

function diskTotal(storage: StorageDiagnostics): string {
  let total = 0n;
  for (const part of Object.values(storage.parts)) {
    if ("error" in part) return t("resources.cantMeasure");
    total += BigInt(part.bytes);
  }
  return attachmentBytes(total.toString());
}

function DiskTable({storage, total}: {storage: StorageDiagnostics; total: string}) {
  const rows = storagePartNames.map(name => {
    const part = storage.parts[name];
    return <tr key={name}><th scope="row">{t(partKeys[name])}</th>{"bytes" in part ? <td className="resources-number">{attachmentBytes(part.bytes)}</td> : <td className="resources-number resources-unmeasured" title={part.error}>{t("resources.cantMeasure")}</td>}</tr>;
  });
  return <table className="resources-table resources-disk" aria-label={t("resources.disk")}><tbody>{rows}
    <tr className="resources-total"><th scope="row">{t("resources.disk.total")}</th><td className="resources-number">{total}</td></tr></tbody></table>;
}

/** The room, then each plugin, with the managed workers right after Agent manager's row (last when it has none). */
function processRows(groups: ResourceGroup[], plugins: PluginStatus[], members: Member[], pluginName: (plugin: Pick<PluginStatus, "plugin_id" | "display_name">) => string) {
  const row = (group: ResourceGroup, name: string, indent: boolean, key: string) => {
    return <tr key={key} className={indent ? "resources-worker" : undefined}>
      <th scope="row" title={group.state === "unavailable" ? group.reason : undefined}><bdi dir="auto">{name}</bdi></th>
      {group.state === "measured" ? <>
        <td className="resources-number">{cpuText(group.cpu_percent ?? 0)}</td>
        <td className="resources-number">{attachmentBytes(group.memory_bytes ?? 0)}</td>
      </> : <td className="resources-number resources-unmeasured" colSpan={2}>{t(group.state === "not_running" ? "resources.notRunning" : "resources.cantMeasure")}</td>}
    </tr>;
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

function resourceSummary(total: string, resources: ResourceDiagnostics | undefined, error: Text | undefined): string {
  if (!resources && !error) return t("resources.measuring");
  let cpu = 0, memory = 0n, unavailable = 0;
  for (const group of resources?.groups ?? []) {
    if (group.state === "measured") {
      cpu += group.cpu_percent ?? 0;
      memory += BigInt(group.memory_bytes ?? 0);
    } else if (group.state === "unavailable") unavailable++;
  }
  const cantMeasure = t("resources.cantMeasure");
  const summary = t("resources.summary", {
    disk: total,
    cpu: error ? cantMeasure : cpuText(cpu),
    memory: error ? cantMeasure : attachmentBytes(memory.toString()),
  });
  return unavailable ? `${summary} · ${t("resources.unavailableCount", {count: unavailable})}` : summary;
}

/** Diagnostics' last runtime card, with compact lists behind the summary. */
export function ResourcesCard({storage, storageError, resources, error, plugins, members, pluginName}: {
  storage?: StorageDiagnostics; storageError?: Text; resources?: ResourceDiagnostics; error?: Text;
  plugins: PluginStatus[]; members: Member[]; pluginName: (plugin: Pick<PluginStatus, "plugin_id" | "display_name">) => string;
}) {
  const t = useT();
  const total = storage ? diskTotal(storage) : t(storageError ? "resources.cantMeasure" : "resources.measuring");
  const summary = resourceSummary(total, resources, error);
  return <details className="runtime-card diagnostics-resources">
    <summary className="ui-details-summary">
      <Icon name="caret-down"/><strong>{t("resources.title")}</strong>
      <span className="resources-summary" title={summary}>{summary}</span>
    </summary>
    <div className="resources-body">
      {storage && <div className="resources-disk-list">
        <h4>{t("resources.disk")}</h4><DiskTable storage={storage} total={total}/>
      </div>}
      <div className="resources-process-list">
        <h4>{t("resources.processes")}</h4>
        {error ? <Alert tone="error" title={say(error)}/> : resources && <table className="resources-table resources-processes" aria-label={t("resources.processes")}>
          <thead><tr><th scope="col">{t("resources.name")}</th><th scope="col" className="resources-number">{t("resources.cpuColumn")}</th><th scope="col" className="resources-number">{t("resources.memoryColumn")}</th></tr></thead>
          <tbody>{processRows(resources.groups, plugins, members, pluginName)}</tbody>
        </table>}
      </div>
      <div className="resources-note">
        <span>{t("resources.notIncluded")}</span>
        {resources && !error && <span><MeasuredAt value={resources.measured_at}/></span>}
      </div>
    </div>
  </details>;
}

export type WorkerResourceFact = {value: string; muted?: boolean; title?: string};

/** Keep pending and answered measurements distinct for the card's current opening. */
export function useWorkerResources(runtime: {watchResources(onRead: (value: ResourceDiagnostics | undefined, error?: Text) => void): () => void}, memberID: string, active: boolean): WorkerResourceFact {
  const [answer, setAnswer] = useState<{runtime: typeof runtime; memberID: string; group?: ResourceGroup; error?: Text}>();
  useEffect(() => {
    if (!active) { setAnswer(undefined); return; }
    return runtime.watchResources((value, error) => {
      const group = value?.groups.find(item => item.kind === "worker" && item.member_id === memberID);
      setAnswer({runtime, memberID, group, error});
    });
  }, [runtime, memberID, active]);
  if (!answer || answer.runtime !== runtime || answer.memberID !== memberID || answer.group?.state === "not_running") return {value: t("resources.measuring"), muted: true};
  const {group, error} = answer;
  if (group?.state === "measured" && group.cpu_percent !== undefined && group.memory_bytes !== undefined) {
    return {value: workerResourcesText(group.cpu_percent, group.memory_bytes)};
  }
  return {value: t("resources.cantMeasure"), muted: true, title: group?.reason || (error ? say(error) : t("failure.server"))};
}
