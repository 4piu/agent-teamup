import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {MemberRuntimeSummary} from "./member-runtime";

describe("member runtime summary", () => {
  it("marks historical items visibly beside current ones and offers details", () => {
    const at = "2026-10-11T23:00:00Z";
    const markup = renderToStaticMarkup(<MemberRuntimeSummary formatTime={(value) => value} runtime={{
      harness: null, context: null, plan: null, credits: null, session_cost: null, cwd: null, subagents: null, compaction: null, title: null, branch: null,
      model: {id: "gpt-x", effort: null, observed_at: at, source: "codex.rollout.turn_context", historical: false},
      limits: [{bucket_id: "codex", bucket_label: null, slot: "primary", kind: "weekly", window_minutes: 10080, used_percent: 87,
        resets_at: null, observed_at: at, source: "codex.rollout.token_count", historical: true}],
    }} />);
    expect(markup).toContain(">gpt-x</span>");
    expect(markup).toContain("last weekly 87%");
    expect(markup).toContain("last known, not reported by the current session");
    expect(markup).not.toContain("earlier session");
    expect(markup).toContain("<summary>Runtime details</summary>");
  });
  it("renders nothing without runtime items", () => {
    expect(renderToStaticMarkup(<MemberRuntimeSummary formatTime={(value) => value} runtime={null} />)).toBe("");
  });
});
