import {runtimeDetails, runtimeParts} from "./composition";
import type {Member, MemberRuntime} from "./types";

const historicalNote = "last known, not reported by the current session";

/**
 * MemberRuntimeSummary renders an agent's runtime as separate labelled facts
 * rather than one sentence: a row of chips for the compact view, and a
 * "Runtime details" card with a labelled grid (context and limit windows as
 * meters with their numbers) followed by every retained item with its time
 * and source. Historical items are marked visibly, not only by style.
 */
export function MemberRuntimeSummary({runtime, formatTime, facts = []}: {runtime: Member["runtime"]; formatTime: (value: string) => string;
  /** Membership facts (kind, control, observation times) shown in the card's grid. */
  facts?: Array<[string, string, string?]>}) {
  const parts = runtimeParts(runtime);
  const details = runtimeDetails(runtime);
  if (details.length === 0 && facts.length === 0) return null;
  return <>
    {parts.length > 0 && <span className="runtime">{parts.map((part, index) =>
      <span key={index} className="runtime-chip" data-historical={part.historical}
        title={`Observed ${formatTime(part.observed_at)} from ${part.source}${part.historical ? `; ${historicalNote}` : ""}`}>
        {part.text}{part.resets_at ? `, resets ${formatTime(part.resets_at)}` : ""}</span>)}</span>}
    <details className="runtime-details"><summary>Runtime details</summary>
      <dl className="fact-grid">
        {facts.map(([label, value, explanation]) => <Fact key={label} label={label} explanation={explanation}>{value}</Fact>)}
        {runtime && <RuntimeFacts runtime={runtime} formatTime={formatTime} />}
      </dl>
      {details.length > 0 && <>
        <p className="fact-note">Every retained item, with when and where it was observed:</p>
        <ul>{details.map((row, index) => <li key={index} data-historical={row.historical}>
          <strong>{row.label}</strong> {row.value}
          <small> · observed {formatTime(row.observed_at)} from {row.source}{row.historical ? ` · ${historicalNote}` : ""}</small>
        </li>)}</ul>
      </>}
    </details>
  </>;
}

function Fact({label, children, historical, explanation}: {label: string; children: React.ReactNode; historical?: boolean; explanation?: string}) {
  return <div className="fact" data-historical={historical}><dt title={explanation}>{label}</dt><dd>{children}{historical ? <span className="fact-note"> (last known)</span> : null}</dd></div>;
}

/** A labelled meter that always states its numbers in text as well. */
function Meter({label, value, max, text}: {label: string; value: number; max: number; text: string}) {
  return <span className="meter-row"><meter min={0} max={max} value={value} aria-label={label} /><span>{text}</span></span>;
}

function RuntimeFacts({runtime, formatTime}: {runtime: MemberRuntime; formatTime: (value: string) => string}) {
  const tokens = (count: number) => count >= 1_000_000 ? `${Math.round(count / 100_000) / 10}M`
    : count >= 1000 ? `${Math.round(count / 100) / 10}k` : String(count);
  return <>
    {runtime.model && <Fact label="Model" historical={runtime.model.historical}>{[runtime.model.id, runtime.model.effort].filter(Boolean).join(" · ")}</Fact>}
    {runtime.context && <Fact label="Context" historical={runtime.context.historical}>{runtime.context.window_tokens
      ? <Meter label="Context used" value={runtime.context.used_tokens} max={runtime.context.window_tokens}
        text={`${tokens(runtime.context.used_tokens)} of ${tokens(runtime.context.window_tokens)} tokens (${Math.round(runtime.context.used_tokens / runtime.context.window_tokens * 100)}%)`} />
      : `${tokens(runtime.context.used_tokens)} tokens`}</Fact>}
    {runtime.limits.map((window, index) => {
      const kindLabel = window.kind === "five_hour" ? "5-hour limit" : window.kind === "weekly" ? "Weekly limit" : `${window.window_minutes}-minute limit`;
      // Several windows of one kind are told apart by their bucket and slot.
      const shared = runtime.limits.filter((other) => other.kind === window.kind && other.window_minutes === window.window_minutes).length > 1;
      const label = shared ? `${kindLabel} (${window.bucket_label ?? window.bucket_id} ${window.slot})` : kindLabel;
      return <Fact key={index} label={label} historical={window.historical}>
        <Meter label={`${label} used`} value={window.used_percent} max={100}
          text={`${Math.round(window.used_percent)}% used${window.resets_at ? ` · resets ${formatTime(window.resets_at)}` : ""}`} /></Fact>;
    })}
    {runtime.subagents && <Fact label="Subagents" historical={runtime.subagents.historical}>{runtime.subagents.running} running</Fact>}
    {runtime.compaction && <Fact label="Compaction" historical={runtime.compaction.historical}>{runtime.compaction.in_progress === null ? "state unknown"
      : runtime.compaction.in_progress ? "in progress" : runtime.compaction.last_finished_at ? `last finished ${formatTime(runtime.compaction.last_finished_at)}` : "not in progress"}</Fact>}
    {runtime.branch && <Fact label="Branch" historical={runtime.branch.historical}>{runtime.branch.name}</Fact>}
    {runtime.cwd && <Fact label="Directory" historical={runtime.cwd.historical}><code>{runtime.cwd.path}</code></Fact>}
    {runtime.harness && <Fact label="Harness" historical={runtime.harness.historical}>{[runtime.harness.id, runtime.harness.version].filter(Boolean).join(" ")}</Fact>}
  </>;
}
