import {expect, it} from "vitest";
import {adoptProblem, startProblem} from "./add-agent";
import type {SpawnHarnessOption} from "./runtime-ui";

const entry = (fields: Partial<SpawnHarnessOption>): SpawnHarnessOption => ({harness_id: "opencode", availability_code: "ready", reason: null,
  model_selection: "catalog", default_model: null, default_reasoning_effort: null, models: [{model: "opencode/big-pickle", reasoning_efforts: []}], ...fields});

// Codex's review of 3671e409: an unavailable app without a reason must stay
// refused in both modes, not become choosable for want of a message.
it("an unavailable app is refused with or without a reason", () => {
  const unavailable = entry({model_selection: "unavailable", availability_code: "setup_required", models: []});
  expect(adoptProblem(unavailable)).toBe("OpenCode cannot adopt here.");
  expect(startProblem(unavailable)).toBe("OpenCode cannot start here.");
  expect(adoptProblem({...unavailable, reason: "OpenCode is not installed"})).toBe("OpenCode is not installed");
});

it("an empty catalog blocks Start but not Adopt", () => {
  const empty = entry({models: [], availability_code: "provider_unavailable", reason: "OpenCode returned no enabled models"});
  expect(startProblem(empty)).toBe("OpenCode returned no enabled models");
  expect(adoptProblem(empty)).toBeUndefined();
  expect(startProblem({...empty, reason: null})).toBe("OpenCode has no models to choose.");
  expect(startProblem(entry({}))).toBeUndefined();
});
