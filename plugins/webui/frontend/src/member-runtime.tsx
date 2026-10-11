import {runtimeDetails, runtimeParts} from "./composition";
import type {Member} from "./types";

const historicalNote = "last known, not reported by the current session";

/**
 * MemberRuntimeSummary renders an agent's runtime: one compact line, and a
 * details list of every retained item with its time and source. Historical
 * items are marked visibly, not only by style.
 */
export function MemberRuntimeSummary({runtime, formatTime}: {runtime: Member["runtime"]; formatTime: (value: string) => string}) {
  const parts = runtimeParts(runtime);
  const details = runtimeDetails(runtime);
  if (details.length === 0) return null;
  return <>
    {parts.length > 0 && <span className="runtime">{parts.map((part, index) =>
      <span key={index} data-historical={part.historical}
        title={`Observed ${formatTime(part.observed_at)} from ${part.source}${part.historical ? `; ${historicalNote}` : ""}`}>
        {index > 0 ? " · " : ""}{part.text}{part.resets_at ? `, resets ${formatTime(part.resets_at)}` : ""}</span>)}</span>}
    <details className="runtime-details"><summary>Runtime details</summary>
      <ul>{details.map((row, index) => <li key={index} data-historical={row.historical}>
        <strong>{row.label}</strong> {row.value}
        <small> · observed {formatTime(row.observed_at)} from {row.source}{row.historical ? ` · ${historicalNote}` : ""}</small>
      </li>)}</ul>
    </details>
  </>;
}
