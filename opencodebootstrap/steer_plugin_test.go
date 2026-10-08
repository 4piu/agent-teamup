package opencodebootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// steerFixtureDeadlineMs replaces the production steer ceiling only in the
// rendered fixture copy; production has no caller-controlled override.
const steerFixtureDeadlineMs = 300

// steerFakeConnector stands in for `teamup connector opencode bridge`. It
// offers one claimed input (shared across connector processes through a
// file, as core would not offer it twice), then optionally one queued input,
// and fails the first FINISH_FAILURES delivery.finish requests.
const steerFakeConnector = `#!/usr/bin/env node
const fs = require("node:fs");
const state = process.env.TEAMUP_TEST_STATE;
let buffer = "";
function output(frame) { process.stdout.write(JSON.stringify(frame) + "\n"); }
function reply(id, payload) { output({ version: 1, kind: "response", id, payload }); }
function fail(id, message) { output({ version: 1, kind: "response", id, error: { code: "request_failed", message } }); }
function counter(name) { const file = state + "." + name; const value = fs.existsSync(file) ? Number(fs.readFileSync(file, "utf8")) : 0; fs.writeFileSync(file, String(value + 1)); return value; }
process.stdin.on("data", (chunk) => {
  buffer += chunk.toString("utf8");
  for (;;) {
    const newline = buffer.indexOf("\n");
    if (newline < 0) return;
    const frame = JSON.parse(buffer.slice(0, newline)); buffer = buffer.slice(newline + 1);
    fs.appendFileSync(process.env.TEAMUP_TEST_FRAMES, JSON.stringify({ pid: process.pid, ...frame }) + "\n");
    if (frame.kind === "hello") output({ version: 1, kind: "event", method: "bridge.ready", payload: { adapter_id: "teamup.opencode", adapter_version: "1", native_subject: frame.payload.session_id, chat_enabled: true } });
    else if (frame.kind === "goodbye") process.exit(0);
    else if (frame.method === "bridge.ping") reply(frame.id, { ok: true, chat_enabled: true });
    else if (frame.method === "bridge.identity") reply(frame.id, { member_id: "mem_open", native_subject: "ses_0123456789abcdefghijklmnop" });
    else if (frame.method === "chat.onboard") reply(frame.id, { attached: true, hint: "", attachment: { member_id: "mem_open", native_subject: frame.id, channel_ids: [], instructions: [] } });
    else if (frame.method === "chat.instruction_updates") reply(frame.id, { changed: false });
    else if (frame.method === "chat.status") reply(frame.id, { attached: true });
    else if (frame.method === "delivery.claim") {
      const claim = counter("claims");
      if (claim === 0) reply(frame.id, { input: { generation: "gen-1", input_id: "inp_priority", prompt: "priority instruction", native_message_id: "msg_teamup_priority", delivery: "steer", operation: process.env.TEAMUP_TEST_OPERATION } });
      else if (claim === 1 && process.env.TEAMUP_TEST_SECOND === "yes") reply(frame.id, { input: { generation: "gen-1", input_id: "inp_next", prompt: "next instruction", native_message_id: "msg_teamup_next", delivery: "queue", operation: "queue" } });
      else reply(frame.id, { input: null });
    }
    else if (frame.method === "delivery.effect_started") reply(frame.id, { accepted: true });
    else if (frame.method === "delivery.finish") {
      if (counter("finishes") < Number(process.env.TEAMUP_TEST_FINISH_FAILURES || "0")) fail(frame.id, "core finish unavailable");
      else reply(frame.id, { recorded: true });
    }
    else if (frame.method === "session.signal") reply(frame.id, { recorded: true });
    else fail(frame.id, "unexpected fixture method");
  }
});
`

// steerDriver loads the generated plugin with a fake OpenCode host and runs
// one scenario. Every wait is bounded; held native promises are released
// before teardown.
const steerDriver = `import fs from "node:fs";
import { pathToFileURL } from "node:url";
const sessionID = "ses_0123456789abcdefghijklmnop";
const scenario = process.env.TEAMUP_TEST_SCENARIO;
const managed = process.env.TEAMUP_OPENCODE_MANAGER_TOKEN !== undefined;
const deadline = Number(process.env.TEAMUP_TEST_DEADLINE_MS);
// The fixture's clock only: the plugin's shortened steer deadline is the one
// timer with this exact delay, so every arm, fire and clear of it is tracked.
// The driver itself uses the untracked originals.
const realSetTimeout = globalThis.setTimeout, realClearTimeout = globalThis.clearTimeout;
const deadlineTimers = { armed: 0, fired: 0, cleared: 0, active: new Set() };
globalThis.setTimeout = (callback, ms, ...args) => {
  if (ms !== deadline) return realSetTimeout(callback, ms, ...args);
  const handle = realSetTimeout(() => { deadlineTimers.active.delete(handle); deadlineTimers.fired++; callback(...args); }, ms);
  deadlineTimers.armed++;
  deadlineTimers.active.add(handle);
  return handle;
};
globalThis.clearTimeout = (handle) => {
  if (deadlineTimers.active.delete(handle)) deadlineTimers.cleared++;
  return realClearTimeout(handle);
};
const clock = () => ({ armed: deadlineTimers.armed, fired: deadlineTimers.fired, cleared: deadlineTimers.cleared, active: deadlineTimers.active.size });
const plugin = (await import(pathToFileURL(process.env.TEAMUP_TEST_PLUGIN).href)).default;
const sleep = (ms) => new Promise((resolve) => realSetTimeout(resolve, ms));
async function within(ms, promise, what) {
  let timer;
  const expired = new Promise((_, reject) => { timer = realSetTimeout(() => reject(new Error("timed out waiting for " + what)), ms); });
  try { return await Promise.race([promise, expired]); } finally { realClearTimeout(timer); }
}
const frames = () => fs.existsSync(process.env.TEAMUP_TEST_FRAMES) ? fs.readFileSync(process.env.TEAMUP_TEST_FRAMES, "utf8").trim().split("\n").filter(Boolean).map(JSON.parse) : [];
const finishes = () => frames().filter((frame) => frame.method === "delivery.finish").map((frame) => frame.payload);
async function until(predicate, ms, what) { const end = Date.now() + ms; while (!predicate()) { if (Date.now() > end) throw new Error("timed out waiting for " + what); await sleep(10); } }

const warnings = [];
console.warn = (message) => warnings.push(String(message));
const events = [];
let wake;
function emit(type, data) { events.push({ type, data: { sessionID, ...data } }); wake?.(); }
let hook, rpc;
const tools = new Map();
const native = { prompts: [], interrupts: 0 };
let holdPrompt, releasePrompt, holdInterrupt, releaseInterrupt;
if (scenario === "held-prompt") holdPrompt = new Promise((resolve) => { releasePrompt = resolve; });
if (scenario === "held-interrupt-drain") holdInterrupt = new Promise((resolve) => { releaseInterrupt = resolve; });
const ctx = {
  location: { directory: process.env.TEAMUP_TEST_ROOT, project: { canonical: process.env.TEAMUP_TEST_ROOT } },
  session: {
    get: async ({ sessionID: id }) => ({ id, location: { directory: process.env.TEAMUP_TEST_ROOT } }),
    hook: async (name, callback) => { if (name === "prompt") hook = callback; return { dispose: async () => {} }; },
    prompt: async (input) => {
      native.prompts.push(input.id);
      if (holdPrompt) await holdPrompt;
      if (scenario === "delivered-early" && input.delivery === "steer") {
        // The promotion is observed before the prompt receipt returns.
        emit("session.inbox.delivered", { inboxID: input.id });
        const end = Date.now() + 2000;
        while (events.length && Date.now() < end) await sleep(5);
        await sleep(20);
      }
      if (scenario === "delivered-late" && input.delivery === "steer") realSetTimeout(() => emit("session.inbox.delivered", { inboxID: input.id }), deadline / 3);
      const id = scenario === "mismatched-receipt" && input.delivery === "steer" ? "msg_teamup_other" : input.id;
      return { id, sessionID: input.sessionID, type: "user", delivery: input.delivery };
    },
    interrupt: async () => {
      native.interrupts++;
      if (holdInterrupt) await holdInterrupt;
      return { interrupted: process.env.TEAMUP_TEST_INTERRUPTED === "yes" };
    },
  },
  event: { subscribe: ({ signal }) => ({ async *[Symbol.asyncIterator]() {
    for (;;) {
      while (events.length) yield events.shift();
      if (signal.aborted) return;
      await new Promise((resolve) => { wake = resolve; signal.addEventListener("abort", resolve, { once: true }); });
    }
  } }) },
  rpc: { register: async (_, handlers) => { rpc = handlers; return { dispose: async () => {} }; } },
  tool: { transform: async (callback) => { callback({ namespace: () => {}, add: (definition) => tools.set(definition.name, definition) }); return { dispose: async () => {} }; } },
};
const unload = await plugin.setup(ctx);
if (managed) {
  const context = { subject_namespace: "opencode", subject_value: sessionID, session_handle: "test-handle", owner: { control_mode: "managed", service_id: "manager", enablement_revision: 1, binding_id: "binding", acquisition_id: "acquisition", revision: 1 } };
  await within(5000, rpc.attach({ token: process.env.TEAMUP_OPENCODE_MANAGER_TOKEN, session_id: sessionID, managed_context: context }), "managed attach");
} else {
  await within(5000, tools.get("status").execute({}, { sessionID }), "BYOC attach");
}
const result = { scenario, managed, warnings };
const priorityFinish = () => finishes().find((finish) => finish.input_id === "inp_priority");

if (scenario === "deadline" || scenario === "interrupt") {
  await until(() => priorityFinish(), deadline + 3000, "the unconfirmed steer finish");
  result.atSettlement = clock();
  await until(() => finishes().some((finish) => finish.input_id === "inp_next"), 3000, "the next input");
} else if (scenario === "delivered-early" || scenario === "delivered-late") {
  await until(() => priorityFinish(), 3000, "the success finish");
  result.atSettlement = clock();
  await sleep(deadline * 2);
} else if (scenario === "race") {
  await until(() => native.prompts.length === 1, 3000, "the steer prompt");
  realSetTimeout(() => emit("session.inbox.delivered", { inboxID: "msg_teamup_priority" }), deadline);
  await sleep(deadline * 3);
} else if (scenario === "late-event") {
  await until(() => priorityFinish(), deadline + 3000, "the unconfirmed steer finish");
  emit("session.inbox.delivered", { inboxID: "msg_teamup_priority" });
  emit("session.inbox.delivered", { inboxID: "msg_teamup_priority" });
  await until(() => finishes().some((finish) => finish.input_id === "inp_next"), 3000, "the next input");
  await sleep(100);
} else if (scenario === "mismatched-receipt") {
  await until(() => priorityFinish(), 3000, "the no-receipt finish");
  await until(() => finishes().some((finish) => finish.input_id === "inp_next"), 3000, "the next input");
} else if (scenario === "proof-retry" || scenario === "proof-fence") {
  await until(() => finishes().length >= 2, deadline + 3000, "the proof retry");
  await sleep(500);
} else if (scenario === "stop-armed") {
  await until(() => clock().active === 1, 3000, "the armed deadline");
  emit("session.deleted", {});
  await sleep(deadline / 6);
  result.atSettlement = clock();
  await sleep(deadline * 3);
} else if (scenario === "held-prompt") {
  await until(() => native.prompts.length === 1, 3000, "the held prompt");
  emit("session.deleted", {});
  await sleep(100);
  // A replacement bridge for the same session really starts, and the
  // connector offers it a distinct next input; the held old task must
  // still admit no claim, native call or finish.
  result.replacement = await within(5000, tools.get("status").execute({}, { sessionID }).then(() => "attached", (error) => "rejected: " + error.message), "the replacement attempt");
  await sleep(deadline * 2);
  result.heldHellos = frames().filter((frame) => frame.kind === "hello").length;
  result.heldClaims = frames().filter((frame) => frame.method === "delivery.claim").length;
  result.heldPrompts = native.prompts.length;
  result.heldFinishes = finishes().length;
  releasePrompt();
  await until(() => finishes().some((finish) => finish.input_id === "inp_next"), 3000, "the distinct next input after release");
} else if (scenario === "held-interrupt-drain") {
  await until(() => native.interrupts === 1, 3000, "the held interrupt");
  let drained = false;
  const drain = rpc.drain({ token: process.env.TEAMUP_OPENCODE_MANAGER_TOKEN, session_id: sessionID }).then((value) => { drained = true; return value; });
  await sleep(deadline * 2);
  result.drainedWhileHeld = drained;
  result.heldFinishes = finishes().length;
  releaseInterrupt();
  result.drain = await within(deadline + 3000, drain, "the drain after release");
}
result.clock = clock();
result.prompts = native.prompts;
result.interrupts = native.interrupts;
result.finishes = finishes();
result.claims = frames().filter((frame) => frame.method === "delivery.claim").length;
result.hellos = frames().filter((frame) => frame.kind === "hello").length;
result.goodbyes = frames().filter((frame) => frame.kind === "goodbye").length;
await within(5000, unload(), "plugin unload");
process.stdout.write(JSON.stringify(result));
`

type steerFixtureResult struct {
	Scenario         string
	Managed          bool
	Warnings         []string
	Prompts          []string
	Interrupts       int
	Claims           int
	Hellos           int
	Goodbyes         int
	HeldPrompts      int
	HeldFinishes     int
	HeldHellos       int
	HeldClaims       int
	Replacement      string
	AtSettlement     *steerClock
	Clock            steerClock
	DrainedWhileHeld bool
	Drain            *struct{ Drained bool }
	Finishes         []struct {
		InputID         string `json:"input_id"`
		Outcome         string `json:"outcome"`
		NativeMessageID string `json:"native_message_id"`
		Delivery        string `json:"delivery"`
		Interrupted     *bool  `json:"interrupted"`
	}
}

// steerClock counts the fixture's shortened deadline timers.
type steerClock struct{ Armed, Fired, Cleared, Active int }

func runSteerFixture(t *testing.T, scenario string, managed bool, extra ...string) steerFixtureResult {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	connector := filepath.Join(root, "teamup")
	if err := os.WriteFile(connector, []byte(steerFakeConnector), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := renderPluginBody(connector, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	production := []byte("const steerDeliveryTimeoutMs = 600000;")
	if bytes.Count(body, production) != 1 {
		t.Fatal("the generated plugin no longer has exactly one production steer ceiling")
	}
	body = bytes.Replace(body, production, []byte("const steerDeliveryTimeoutMs = 300;"), 1)
	plugin := filepath.Join(root, "teamup.mjs")
	driver := filepath.Join(root, "driver.mjs")
	if err := os.WriteFile(plugin, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(driver, []byte(steerDriver), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, driver)
	command.WaitDelay = 2 * time.Second
	environment := []string{"TEAMUP_TEST_ROOT=" + root, "TEAMUP_TEST_PLUGIN=" + plugin, "TEAMUP_TEST_FRAMES=" + filepath.Join(root, "frames.ndjson"),
		"TEAMUP_TEST_STATE=" + filepath.Join(root, "state"), "TEAMUP_TEST_SCENARIO=" + scenario, "TEAMUP_TEST_DEADLINE_MS=300", "TEAMUP_TEST_OPERATION=steer"}
	if managed {
		environment = append(environment, "TEAMUP_OPENCODE_MANAGER_TOKEN=private-test-token")
	}
	command.Env = append(append(os.Environ(), environment...), extra...)
	output, err := command.Output()
	if err != nil {
		stderr := ""
		var exit *exec.ExitError
		if ok := asExitError(err, &exit); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("steer fixture %s failed: %v\nstdout=%s\nstderr=%s", scenario, err, output, stderr)
	}
	var result steerFixtureResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("steer fixture output=%s err=%v", output, err)
	}
	return result
}

func asExitError(err error, target **exec.ExitError) bool {
	exit, ok := err.(*exec.ExitError)
	if ok {
		*target = exit
	}
	return ok
}

func modes() map[string]bool { return map[string]bool{"byoc": false, "managed": true} }

func TestPluginSteerDeadlineSettlesUnconfirmedAndReleasesTheNextInput(t *testing.T) {
	for name, managed := range modes() {
		t.Run(name, func(t *testing.T) {
			result := runSteerFixture(t, "deadline", managed, "TEAMUP_TEST_SECOND=yes")
			if len(result.Finishes) != 2 {
				t.Fatalf("finishes=%+v", result.Finishes)
			}
			first, next := result.Finishes[0], result.Finishes[1]
			if first.InputID != "inp_priority" || first.Outcome != "steer_unconfirmed" || first.NativeMessageID != "msg_teamup_priority" || first.Delivery != "steer" || first.Interrupted != nil {
				t.Fatalf("unconfirmed steer=%+v", first)
			}
			if next.InputID != "inp_next" || next.Outcome != "succeeded" || len(result.Prompts) != 2 {
				t.Fatalf("next input=%+v prompts=%v", next, result.Prompts)
			}
			// The deadline fired once and left no handle at settlement.
			if at := result.AtSettlement; at == nil || at.Armed != 1 || at.Fired != 1 || at.Active != 0 {
				t.Fatalf("deadline clock at settlement=%+v", at)
			}
		})
	}
}

func TestPluginSteerDeadlineKeepsBothInterruptReceipts(t *testing.T) {
	for _, interrupted := range []string{"yes", "no"} {
		for name, managed := range modes() {
			t.Run(name+"/interrupted-"+interrupted, func(t *testing.T) {
				result := runSteerFixture(t, "interrupt", managed, "TEAMUP_TEST_OPERATION=interrupt_and_steer", "TEAMUP_TEST_INTERRUPTED="+interrupted, "TEAMUP_TEST_SECOND=yes")
				first := result.Finishes[0]
				if first.Outcome != "steer_unconfirmed" || first.Interrupted == nil || *first.Interrupted != (interrupted == "yes") || result.Interrupts != 1 {
					t.Fatalf("finish=%+v interrupts=%d", first, result.Interrupts)
				}
			})
		}
	}
}

func TestPluginSteerDeliveredBeforeValidationNeverArmsTheDeadline(t *testing.T) {
	result := runSteerFixture(t, "delivered-early", false)
	if len(result.Finishes) != 1 || result.Finishes[0].Outcome != "succeeded" || len(result.Prompts) != 1 {
		t.Fatalf("finishes=%+v prompts=%v", result.Finishes, result.Prompts)
	}
	if at := result.AtSettlement; at == nil || at.Armed != 0 || result.Clock.Armed != 0 {
		t.Fatalf("an already delivered steer armed the deadline: at settlement=%+v end=%+v", at, result.Clock)
	}
}

// A delivery after the receipt settles as success and clears the armed
// deadline at once, rather than leaving it to fire.
func TestPluginSteerDeliveredAfterArmingClearsTheDeadline(t *testing.T) {
	result := runSteerFixture(t, "delivered-late", false)
	if len(result.Finishes) != 1 || result.Finishes[0].Outcome != "succeeded" {
		t.Fatalf("finishes=%+v", result.Finishes)
	}
	if at := result.AtSettlement; at == nil || at.Armed != 1 || at.Cleared != 1 || at.Fired != 0 || at.Active != 0 || result.Clock.Fired != 0 {
		t.Fatalf("deadline clock at settlement=%+v end=%+v", at, result.Clock)
	}
}

func TestPluginSteerDeliveredAndDeadlineRaceSettlesOnce(t *testing.T) {
	result := runSteerFixture(t, "race", false)
	if len(result.Finishes) != 1 || (result.Finishes[0].Outcome != "succeeded" && result.Finishes[0].Outcome != "steer_unconfirmed") {
		t.Fatalf("finishes=%+v", result.Finishes)
	}
}

func TestPluginSteerLateEventOnlyDiagnosesTheOldID(t *testing.T) {
	result := runSteerFixture(t, "late-event", false, "TEAMUP_TEST_SECOND=yes")
	if len(result.Finishes) != 2 || result.Finishes[0].Outcome != "steer_unconfirmed" || result.Finishes[1].InputID != "inp_next" || result.Finishes[1].Outcome != "succeeded" {
		t.Fatalf("finishes=%+v", result.Finishes)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "msg_teamup_priority") {
		t.Fatalf("late diagnostics=%q", result.Warnings)
	}
}

func TestPluginSteerMismatchedReceiptKeepsTheNoReceiptUnknown(t *testing.T) {
	result := runSteerFixture(t, "mismatched-receipt", false, "TEAMUP_TEST_SECOND=yes")
	if len(result.Finishes) != 2 {
		t.Fatalf("finishes=%+v", result.Finishes)
	}
	first := result.Finishes[0]
	if first.Outcome != "outcome_unknown" || first.NativeMessageID != "" || first.Delivery != "" || result.Finishes[1].InputID != "inp_next" {
		t.Fatalf("mismatched receipt=%+v", result.Finishes)
	}
}

func TestPluginSteerProofRecordingRetriesTheSameProofOrFences(t *testing.T) {
	for name, managed := range modes() {
		t.Run(name+"/retry-succeeds", func(t *testing.T) {
			result := runSteerFixture(t, "proof-retry", managed, "TEAMUP_TEST_FINISH_FAILURES=1", "TEAMUP_TEST_SECOND=yes")
			if len(result.Finishes) != 3 || result.Finishes[0] != result.Finishes[1] || result.Finishes[1].Outcome != "steer_unconfirmed" ||
				result.Finishes[2].InputID != "inp_next" || len(result.Prompts) != 2 {
				t.Fatalf("finishes=%+v prompts=%v", result.Finishes, result.Prompts)
			}
		})
		t.Run(name+"/unresolved-fences", func(t *testing.T) {
			result := runSteerFixture(t, "proof-fence", managed, "TEAMUP_TEST_FINISH_FAILURES=2", "TEAMUP_TEST_SECOND=yes")
			if len(result.Finishes) != 2 || result.Finishes[0] != result.Finishes[1] || result.Finishes[0].Outcome != "steer_unconfirmed" ||
				len(result.Prompts) != 1 || result.Claims != 1 || result.Goodbyes < 1 {
				t.Fatalf("finishes=%+v prompts=%v claims=%d goodbyes=%d", result.Finishes, result.Prompts, result.Claims, result.Goodbyes)
			}
		})
	}
}

func TestPluginSteerStopWhileArmedNeverFinishesFromTheDeadline(t *testing.T) {
	result := runSteerFixture(t, "stop-armed", false)
	if at := result.AtSettlement; at == nil || at.Armed != 1 || at.Cleared != 1 || at.Active != 0 || result.Clock.Fired != 0 {
		t.Fatalf("stop did not clear the armed deadline promptly: at stop=%+v end=%+v", at, result.Clock)
	}
	for _, finish := range result.Finishes {
		if finish.Outcome == "steer_unconfirmed" || finish.Outcome == "succeeded" {
			t.Fatalf("a stopped bridge settled from its deadline: %+v", result.Finishes)
		}
	}
}

func TestPluginHeldPromptSurvivesStopAndReplacement(t *testing.T) {
	result := runSteerFixture(t, "held-prompt", false, "TEAMUP_TEST_SECOND=yes")
	// While held: a replacement bridge exists, and a distinct input is on
	// offer, yet the old task admits no claim, native call or finish.
	if result.Replacement != "attached" || result.HeldHellos != 2 || result.HeldClaims != 1 || result.HeldPrompts != 1 || result.HeldFinishes != 0 {
		t.Fatalf("while held: replacement=%q hellos=%d claims=%d prompts=%d finishes=%d", result.Replacement, result.HeldHellos, result.HeldClaims, result.HeldPrompts, result.HeldFinishes)
	}
	// After release the distinct input proceeds, and the old priority was
	// invoked exactly once and reported no native result from its stopped bridge.
	priorityCalls := 0
	for _, prompt := range result.Prompts {
		if prompt == "msg_teamup_priority" {
			priorityCalls++
		}
	}
	if priorityCalls != 1 || len(result.Prompts) != 2 || result.Prompts[1] != "msg_teamup_next" {
		t.Fatalf("prompts after release=%v", result.Prompts)
	}
	for _, finish := range result.Finishes {
		if finish.InputID == "inp_priority" && (finish.Outcome == "succeeded" || finish.Outcome == "steer_unconfirmed") {
			t.Fatalf("a stopped bridge reported a native result: %+v", result.Finishes)
		}
	}
}

func TestPluginHeldInterruptBlocksManagedDrainUntilSettled(t *testing.T) {
	result := runSteerFixture(t, "held-interrupt-drain", true, "TEAMUP_TEST_OPERATION=interrupt_and_steer", "TEAMUP_TEST_INTERRUPTED=yes")
	if result.DrainedWhileHeld || result.HeldFinishes != 0 {
		t.Fatalf("drain acknowledged while the interrupt was held: %+v", result)
	}
	if result.Drain == nil || !result.Drain.Drained || len(result.Finishes) != 1 || result.Finishes[0].Outcome != "steer_unconfirmed" ||
		result.Finishes[0].Interrupted == nil || !*result.Finishes[0].Interrupted {
		t.Fatalf("after release: drain=%+v finishes=%+v", result.Drain, result.Finishes)
	}
}
