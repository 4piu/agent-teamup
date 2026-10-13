import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {MemberRuntimeSummary} from "./member-runtime";

describe("member runtime summary", () => {
  it("marks historical items visibly beside current ones and offers details", () => {
    const at = "2026-10-11T23:00:00Z";
    const markup = renderToStaticMarkup(<MemberRuntimeSummary runtime={{
      harness: null, context: null, plan: null, credits: null, session_cost: null, cwd: null, subagents: null, compaction: null, title: null, branch: null,
      model: {id: "gpt-x", effort: null, observed_at: at, source: "codex.rollout.turn_context", historical: false},
      limits: [{bucket_id: "codex", bucket_label: null, slot: "primary", kind: "weekly", window_minutes: 10080, used_percent: 87,
        resets_at: null, observed_at: at, source: "codex.rollout.token_count", historical: true}],
    }} />);
    // The glance shows the model, and the nearly used-up limit as a warning.
    expect(markup).toContain(">gpt-x</span>");
    expect(markup).toContain('data-warning="true">Weekly limit 87%</span>');
    // A value from an earlier session is marked in words, in More.
    expect(markup).toContain("<summary>More</summary>");
    expect(markup).toContain("(last known)");
    // No observation sources or times: those belong to diagnostics.
    expect(markup).not.toContain("codex.rollout");
    expect(markup).not.toContain("observed");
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
