import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {MemberRuntimeSummary, nextTurnSetting} from "./member-runtime";

describe("member runtime summary", () => {
  const runtime = (model: string | null, effort: string | null = null, observed_at = "2026-10-16T12:00:00Z") => model === null ? null : ({
    harness: null, context: null, plan: null, credits: null, session_cost: null, cwd: null, subagents: null, compaction: null, title: null, branch: null, limits: [],
    model: {id: model, effort, observed_at, source: "test", historical: false},
  });
  it("separates a newer applied next-turn setting from the observed turn model", () => {
    const applied = {model: "gpt-next", reasoning_effort: "high", observed_at: "2026-10-16T12:01:00Z"};
    expect(nextTurnSetting(runtime("gpt-old"), applied)).toBe("gpt-next · high");
    const markup = renderToStaticMarkup(<MemberRuntimeSummary runtime={runtime("gpt-old")} effective={applied} />);
    expect(markup).toContain('gpt-old <span aria-label="next turn">›</span> gpt-next · high');
    expect(markup).not.toContain("Next turn:");
    expect(nextTurnSetting(runtime("gpt-next", "high", "2026-10-16T12:02:00Z"), applied)).toBeUndefined();
    expect(nextTurnSetting(runtime("gpt-old", null, "2026-10-16T12:02:00Z"), applied)).toBeUndefined();
    expect(nextTurnSetting(runtime("gpt-old"), undefined)).toBeUndefined();
  });
  it("shows a durable applied setting when no runtime model has been observed", () => {
    const applied = {model: "gpt-next", reasoning_effort: null, observed_at: "2026-10-16T12:01:00Z"};
    expect(renderToStaticMarkup(<MemberRuntimeSummary runtime={null} effective={applied} />)).toContain('<span aria-label="next turn">›</span> gpt-next');
  });
  it("keeps historical qualifiers in tooltips and offers details without repeated labels", () => {
    const at = "2026-10-11T23:00:00Z";
    const markup = renderToStaticMarkup(<MemberRuntimeSummary runtime={{
      harness: null, context: null, plan: null, credits: null, session_cost: null, cwd: null, subagents: null, compaction: null, title: null, branch: null,
      model: {id: "gpt-x", effort: null, observed_at: at, source: "codex.rollout.turn_context", historical: false},
      limits: [{bucket_id: "codex", bucket_label: null, slot: "primary", kind: "weekly", window_minutes: 10080, used_percent: 87,
        resets_at: null, observed_at: at, source: "codex.rollout.token_count", historical: true}],
    }} />);
    // The current model is not called old; the earlier session's limit is
    // not raised as a current warning in the glance.
    expect(markup).toContain('data-historical="false">gpt-x</span>');
    expect(markup).not.toContain('data-warning="true"');
    // The distinction stays available without a repeated visible qualifier.
    expect(markup).toContain("<summary>More</summary>");
    expect(markup).toContain('title="Last observation from an earlier session."');
    expect(markup).not.toContain("(last known)");
    // No observation sources or times: those belong to diagnostics.
    expect(markup).not.toContain("codex.rollout");
    expect(markup).not.toContain("observed");
  });
  it("preserves each historical glance part without inline labels", () => {
    const at = "2026-10-11T23:00:00Z";
    const markup = renderToStaticMarkup(<MemberRuntimeSummary runtime={{
      harness: null, context: null, plan: null, credits: null, session_cost: null, cwd: null, subagents: null, compaction: null, title: null, branch: null, limits: [],
      model: {id: "old-model", effort: null, observed_at: at, source: "test", historical: true},
    }} />);
    expect(markup).toContain('data-historical="true" title="Last observation from an earlier session.">old-model</span>');
    expect(markup).not.toContain("(last known)");
  });
  it("renders nothing without runtime items", () => {
    expect(renderToStaticMarkup(<MemberRuntimeSummary runtime={null} />)).toBe("");
  });
});

describe("runtime card limit labels", () => {
  it("names bucket and slot only when windows of one kind would share a label", () => {
    const at = "2026-10-11T23:00:00Z";
    const window = (bucket: string, slot: string, kind: "weekly" | "five_hour") => ({bucket_id: bucket, bucket_label: null, slot, kind,
      window_minutes: kind === "weekly" ? 10080 : 300, used_percent: 50, resets_at: null, observed_at: at, source: "test", historical: false});
    const markup = renderToStaticMarkup(<MemberRuntimeSummary runtime={{
      harness: null, context: null, plan: null, credits: null, session_cost: null, cwd: null, subagents: null, compaction: null, title: null, branch: null, model: null,
      limits: [window("codex", "primary", "weekly"), window("spark", "secondary", "weekly"), window("codex", "primary", "five_hour")],
    }} />);
    expect(markup).toContain("Weekly limit (codex primary)");
    expect(markup).toContain("Weekly limit (spark secondary)");
    expect(markup).toContain("<dt>5-hour limit</dt>");
  });
});
