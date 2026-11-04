package opencodebootstrap

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runtimeFakeConnector stands in for the Teamup bridge. It logs every frame
// with its child generation and scripts session.runtime and chat.join:
//
//	TEAMUP_TEST_RUNTIME  ok | refuse | late-ok | late-error | late-malformed |
//	                     never | stray (applies to the first runtime request;
//	                     later ones are answered ok)
//	TEAMUP_TEST_JOIN     ready | offline | refused; the membership event is
//	                     sent at once and the reply after TEAMUP_TEST_JOIN_DELAY ms
//	TEAMUP_TEST_ATTACHED false makes chat.onboard answer attached:false
//	TEAMUP_TEST_EXIT     1 makes the connector exit after a chat.status reply
const runtimeFakeConnector = `#!/usr/bin/env node
const fs = require("node:fs");
let buffer = "", generation = 0, runtimeRequests = 0;
const delay = Number(process.env.TEAMUP_TEST_RUNTIME_DELAY ?? "300");
function output(frame) { process.stdout.write(JSON.stringify(frame) + "\n"); }
function reply(id, payload) { output({ version: 1, kind: "response", id, payload }); }
function fail(id, message) { output({ version: 1, kind: "response", id, error: { code: "request_failed", message } }); }
process.stdin.on("data", (chunk) => {
  buffer += chunk.toString("utf8");
  for (;;) {
    const newline = buffer.indexOf("\n");
    if (newline < 0) return;
    const frame = JSON.parse(buffer.slice(0, newline)); buffer = buffer.slice(newline + 1);
    if (frame.kind === "hello") generation = frame.payload.child_generation;
    fs.appendFileSync(process.env.TEAMUP_TEST_FRAMES, JSON.stringify({ generation, ...frame }) + "\n");
    if (frame.kind === "hello") output({ version: 1, kind: "event", method: "bridge.ready", payload: { adapter_id: "teamup.opencode", adapter_version: "1", native_subject: frame.payload.session_id, chat_enabled: true } });
    else if (frame.kind === "goodbye") process.exit(0);
    else if (frame.method === "bridge.ping") reply(frame.id, { ok: true, chat_enabled: true });
    else if (frame.method === "chat.onboard") reply(frame.id, { attached: process.env.TEAMUP_TEST_ATTACHED !== "false", hint: "hint", attachment: { member_id: "mem_00000000000000000000000000", authority_epoch: 1 } });
    else if (frame.method === "chat.instruction_updates") reply(frame.id, { changed: false });
    else if (frame.method === "session.signal") reply(frame.id, { recorded: true });
    else if (frame.method === "chat.status") { reply(frame.id, "Teamup status"); if (process.env.TEAMUP_TEST_EXIT === "1") setTimeout(() => process.exit(0), 20); }
    else if (frame.method === "chat.join") {
      const mode = process.env.TEAMUP_TEST_JOIN ?? "ready";
      if (mode !== "refused") output({ version: 1, kind: "event", method: "bridge.membership", payload: { child_generation: generation, pinned_member: { member_id: "mem_00000000000000000000000000" }, fresh_join: true } });
      setTimeout(() => {
        if (mode === "refused") fail(frame.id, "join refused");
        else reply(frame.id, { outcome: mode === "ready" ? "joined_ready" : "joined_offline", member_id: "mem_00000000000000000000000000", authority_epoch: 1, enrollment_revision: 1, replayed: false });
      }, Number(process.env.TEAMUP_TEST_JOIN_DELAY ?? "0"));
    }
    else if (frame.method === "session.runtime") {
      const mode = ++runtimeRequests === 1 ? (process.env.TEAMUP_TEST_RUNTIME ?? "ok") : "ok";
      if (mode === "ok") reply(frame.id, { recorded: true });
      else if (mode === "refuse") fail(frame.id, "invalid OpenCode session runtime");
      else if (mode === "late-ok") setTimeout(() => reply(frame.id, { recorded: true }), delay);
      else if (mode === "late-error") setTimeout(() => fail(frame.id, "late refusal"), delay);
      else if (mode === "late-malformed") setTimeout(() => output({ version: 1, kind: "response", id: frame.id, payload: {}, error: { code: "x", message: "both" } }), delay);
      else if (mode === "stray") reply("request-99999", { recorded: true });
    }
    else fail(frame.id, "unexpected fixture method");
  }
});
`

// runtimeDriverPrelude loads the plugin with the telemetry 10 s bounds run
// at 100 ms, a session.get that the body can hold, reject or reshape
// (shapeNext) for one call, captured
// warnings and a scriptable event stream. The body ends by printing JSON.
const runtimeDriverPrelude = `import { pathToFileURL } from "node:url";
import fs from "node:fs";
const realSetTimeout = globalThis.setTimeout;
globalThis.setTimeout = (callback, ms, ...rest) => realSetTimeout(callback, ms === 10000 ? 100 : ms, ...rest);
const sessionID = "ses_0123456789abcdefghijklmnop";
const plugin = (await import(pathToFileURL(process.env.TEAMUP_TEST_PLUGIN).href)).default;
const tools = new Map();
const warnings = [];
console.warn = (message) => warnings.push(String(message));
const info = { id: sessionID, location: { directory: process.env.TEAMUP_TEST_ROOT },
  model: { providerID: "anthropic", id: "claude-haiku-4-5-20251001", variant: "default" }, cost: 0.0144714 };
let holdNext = 0, rejectNext = 0, shapeNext = null;
const hooks = {};
const held = [];
const ctx = {
  location: { directory: process.env.TEAMUP_TEST_ROOT, project: { canonical: process.env.TEAMUP_TEST_ROOT } },
  session: {
    get: ({ sessionID: id }) => {
      if (rejectNext > 0) { rejectNext--; return Promise.reject(new Error("session read failed")); }
      if (shapeNext) { const shape = shapeNext; shapeNext = null; return Promise.resolve(shape({ ...info, id })); }
      if (holdNext > 0) { holdNext--; return new Promise((resolve) => held.push(() => resolve({ ...info, id }))); }
      return Promise.resolve({ ...info, id });
    },
    hook: async (name, callback) => { hooks[name] = callback; return { dispose: async () => {} }; },
    prompt: async () => ({}),
  },
  event: { subscribe: ({ signal }) => ({ async *[Symbol.asyncIterator]() {
    while (!signal.aborted) {
      if (events.length > 0) { yield events.shift(); continue; }
      await new Promise((resolve) => { wake = resolve; signal.addEventListener("abort", resolve, { once: true }); });
    }
  } }) },
  tool: { transform: async (callback) => { callback({ namespace: () => {}, add: (definition) => tools.set(definition.name, definition) }); return { dispose: async () => {} }; } },
};
const events = [];
let wake = () => {};
const emit = (type, id = sessionID) => { events.push({ type, data: { sessionID: id } }); wake(); };
const sleep = (ms) => new Promise((resolve) => realSetTimeout(resolve, ms));
const release = () => { while (held.length > 0) held.shift()(); };
const frames = () => fs.readFileSync(process.env.TEAMUP_TEST_FRAMES, "utf8").trim().split("\n").filter(Boolean).map((line) => JSON.parse(line));
const runtimes = (generation) => frames().filter((frame) => frame.method === "session.runtime" && (generation === undefined || frame.generation === generation));
const count = (method) => frames().filter((frame) => frame.method === method).length;
const hellos = () => frames().filter((frame) => frame.kind === "hello");
const goodbyes = () => frames().filter((frame) => frame.kind === "goodbye");
const unload = await plugin.setup(ctx);
const call = async (name, args = {}) => (await tools.get(name).execute(args, { sessionID, signal: new AbortController().signal })).content;
const tryCall = async (name, args = {}) => { try { return await call(name, args); } catch (error) { return "error: " + error.message; } };
const sessionNamed = (n) => "ses_" + String(n).padStart(16, "0");
const prompt = async (id, text = "hello") => { const event = { sessionID: id, prompt: { text } }; await hooks.prompt(event); return event.prompt.text; };
const joinAs = (id) => tools.get("join").execute({ idempotency_key: "j-" + id }, { sessionID: id, signal: new AbortController().signal });
const finish = async (result) => { await unload(); process.stdout.write(JSON.stringify({ ...result, warnings })); };
`

func runRuntimeFixture(t *testing.T, body string, env ...string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	frames := filepath.Join(root, "frames.ndjson")
	fakeTeamup := filepath.Join(root, "teamup")
	if err := os.WriteFile(fakeTeamup, []byte(runtimeFakeConnector), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(frames, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	plugin, err := renderPluginBody(fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	pluginPath, driver := filepath.Join(root, "teamup.mjs"), filepath.Join(root, "driver.mjs")
	if err := os.WriteFile(pluginPath, plugin, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(driver, []byte(runtimeDriverPrelude+body), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, driver)
	command.Dir = root
	command.Env = append(os.Environ(), append([]string{"TEAMUP_TEST_ROOT=" + root, "TEAMUP_TEST_PLUGIN=" + pluginPath, "TEAMUP_TEST_FRAMES=" + frames}, env...)...)
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("runtime fixture: %v\n%s\n%s", err, output, stderr.String())
	}
	var result map[string]any
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode runtime fixture: %v\n%s", err, output)
	}
	return result
}

func number(t *testing.T, result map[string]any, key string) int {
	t.Helper()
	value, ok := result[key].(float64)
	if !ok {
		t.Fatalf("%s missing in %v", key, result)
	}
	return int(value)
}

// sendWarnings are the warnings about sending, apart from a held read's own
// session.get warning (the tests hold reads past the scaled 10 s bound).
func sendWarnings(result map[string]any) []string {
	var sends []string
	for _, warning := range warningsOf(result) {
		if !strings.Contains(warning, "runtime session.get failed: no answer") {
			sends = append(sends, warning)
		}
	}
	return sends
}

func warningsOf(result map[string]any) []string {
	var warnings []string
	for _, value := range result["warnings"].([]any) {
		warnings = append(warnings, value.(string))
	}
	return warnings
}

// A joined_ready join reads once; execution boundaries during a read
// coalesce into one follow-up, while ordinary signals still go out.
func TestPluginRuntimeReadsAfterJoinAndCoalesces(t *testing.T) {
	result := runRuntimeFixture(t, `
await call("join", { idempotency_key: "j1" });
await sleep(150);
const afterJoin = runtimes().length;
const payload = runtimes()[0]?.payload;
holdNext = 1;
for (const type of ["session.execution.started", "session.execution.succeeded", "session.execution.started", "session.execution.succeeded"]) emit(type);
await sleep(150);
const signalsWhileHeld = count("session.signal"), runtimesWhileHeld = runtimes().length;
release();
await sleep(200);
await finish({ afterJoin, payload, signalsWhileHeld, runtimesWhileHeld, total: runtimes().length });
`)
	payload, _ := result["payload"].(map[string]any)
	if number(t, result, "afterJoin") != 1 || payload["model_id"] != "anthropic/claude-haiku-4-5-20251001" || payload["variant"] != "default" ||
		payload["cost_usd"] != 0.0144714 || payload["observed_at"] == nil || len(payload) != 4 {
		t.Fatalf("after join: %v", result)
	}
	if number(t, result, "signalsWhileHeld") != 4 || number(t, result, "runtimesWhileHeld") != 1 {
		t.Fatalf("signals were held behind a read: %v", result)
	}
	// The held read and exactly one follow-up for the four boundaries.
	if number(t, result, "total") != 3 || len(sendWarnings(result)) != 0 {
		t.Fatalf("coalescing: %v", result)
	}
}

// A read that outlives its bridge is dropped silently. The deleted session's
// state goes with it, so a replacement bridge is not a joined one and reads
// nothing for itself.
func TestPluginRuntimeDropsAReadThatOutlivedItsBridge(t *testing.T) {
	result := runRuntimeFixture(t, `
await call("join", { idempotency_key: "j1" });
await sleep(150);
holdNext = 1;
emit("session.execution.started");
await sleep(100);
emit("session.deleted");
await sleep(150);
const status = await tryCall("status");
await sleep(150);
release();
await sleep(200);
await finish({ status, first: runtimes(1).length, second: runtimes(2).length, hellos: hellos().length });
`)
	if result["status"] != "Teamup status" || number(t, result, "hellos") != 2 {
		t.Fatalf("replacement: %v", result)
	}
	if number(t, result, "first") != 1 || number(t, result, "second") != 0 || len(sendWarnings(result)) != 0 {
		t.Fatalf("a stale read was sent or warned: %v", result)
	}
}

// A telemetry timeout warns once and never stops the bridge; the late reply,
// success or error, is discarded and frees the slot; a reply that never
// comes holds only this bridge's telemetry.
func TestPluginRuntimeTimeoutLeavesTheBridgeUsable(t *testing.T) {
	for _, mode := range []string{"late-ok", "late-error"} {
		t.Run(mode, func(t *testing.T) {
			result := runRuntimeFixture(t, `
await call("join", { idempotency_key: "j1" });
await sleep(200);
const during = await tryCall("status");
await sleep(400);
emit("session.execution.started");
await sleep(150);
const after = await tryCall("status");
await finish({ during, after, total: runtimes().length, hellos: hellos().length, goodbyes: goodbyes().length });
`, "TEAMUP_TEST_RUNTIME="+mode, "TEAMUP_TEST_RUNTIME_DELAY=300")
			warnings := warningsOf(result)
			if result["during"] != "Teamup status" || result["after"] != "Teamup status" || number(t, result, "hellos") != 1 || number(t, result, "goodbyes") != 0 {
				t.Fatalf("the bridge was not usable: %v", result)
			}
			if number(t, result, "total") != 2 || len(warnings) != 1 || !strings.Contains(warnings[0], "session.runtime failed: no answer") {
				t.Fatalf("slot or warnings: %v", result)
			}
		})
	}
	t.Run("never", func(t *testing.T) {
		result := runRuntimeFixture(t, `
await call("join", { idempotency_key: "j1" });
await sleep(200);
emit("session.execution.started");
emit("session.execution.succeeded");
await sleep(150);
const status = await tryCall("status");
await finish({ status, total: runtimes().length, hellos: hellos().length });
`, "TEAMUP_TEST_RUNTIME=never")
		if result["status"] != "Teamup status" || number(t, result, "total") != 1 || number(t, result, "hellos") != 1 || len(warningsOf(result)) != 1 {
			t.Fatalf("an unanswered send: %v", result)
		}
	})
}

// A malformed late reply for the expired request still stops the bridge, as
// does a reply for an ID that was never sent.
func TestPluginRuntimeMalformedOrUnknownRepliesStillStop(t *testing.T) {
	for _, mode := range []string{"late-malformed", "stray"} {
		t.Run(mode, func(t *testing.T) {
			result := runRuntimeFixture(t, `
await call("join", { idempotency_key: "j1" });
await sleep(500);
await finish({ goodbyes: goodbyes().length });
`, "TEAMUP_TEST_RUNTIME="+mode, "TEAMUP_TEST_RUNTIME_DELAY=300")
			if number(t, result, "goodbyes") != 1 {
				t.Fatalf("the bridge kept running: %v", result)
			}
		})
	}
}

// The membership event alone reads nothing (the attachment may not exist
// yet); exactly one read follows a joined_ready join, none an offline or
// refused one.
func TestPluginRuntimeJoinOrdering(t *testing.T) {
	for _, test := range []struct {
		join  string
		after int
	}{{"ready", 1}, {"offline", 0}, {"refused", 0}} {
		t.Run(test.join, func(t *testing.T) {
			result := runRuntimeFixture(t, `
const joining = tryCall("join", { idempotency_key: "j1" });
await sleep(150);
const beforeReply = runtimes().length;
await joining;
await sleep(150);
await finish({ beforeReply, after: runtimes().length });
`, "TEAMUP_TEST_JOIN="+test.join, "TEAMUP_TEST_JOIN_DELAY=300")
			if number(t, result, "beforeReply") != 0 || number(t, result, "after") != test.after {
				t.Fatalf("join %s: %v", test.join, result)
			}
		})
	}
}

// A read rejection and a send refusal each warn once, bounded, naming the
// session and the step but never the observation.
func TestPluginRuntimeWarnsWithoutThePayload(t *testing.T) {
	result := runRuntimeFixture(t, `
await call("join", { idempotency_key: "j1" });
await sleep(150);
rejectNext = 1;
emit("session.execution.started");
await sleep(150);
await finish({ total: runtimes().length });
`, "TEAMUP_TEST_RUNTIME=refuse")
	warnings := warningsOf(result)
	if len(warnings) != 2 || !strings.Contains(warnings[0], "runtime session.runtime failed: invalid OpenCode session runtime") ||
		!strings.Contains(warnings[1], "runtime session.get failed: session read failed") {
		t.Fatalf("warnings = %q", warnings)
	}
	for _, warning := range warnings {
		if !strings.Contains(warning, "ses_0123456789abcdefghijklmnop") || strings.Contains(warning, "claude-haiku") || strings.Contains(warning, "0.0144714") || len(warning) > 1024 {
			t.Fatalf("warning %q", warning)
		}
	}
}

// Telemetry never creates a bridge: events for a session without one, or
// before any join, start nothing.
func TestPluginRuntimeCreatesNoBridge(t *testing.T) {
	result := runRuntimeFixture(t, `
emit("session.execution.started");
emit("session.execution.started", "ses_zzzzzzzzzzzzzzzzzzzzzzzzzz");
await sleep(200);
await finish({ hellos: hellos().length, total: runtimes().length });
`)
	if number(t, result, "hellos") != 0 || number(t, result, "total") != 0 {
		t.Fatalf("telemetry created a bridge: %v", result)
	}
}

// A read answering with another session, a child session or no ID is
// dropped with one warning: no session.runtime is sent, the bridge and its
// signals carry on, and the next good read sends as usual.
func TestPluginRuntimeReportsOnlyTheExactRootSession(t *testing.T) {
	for name, shape := range map[string]string{
		"another session": `(s) => ({ ...s, id: "ses_zzzzzzzzzzzzzzzzzzzzzzzzzz" })`,
		"child session":   `(s) => ({ ...s, parentID: "ses_zzzzzzzzzzzzzzzzzzzzzzzzzz" })`,
		"missing id":      `(s) => { const { id, ...rest } = s; return rest; }`,
	} {
		t.Run(name, func(t *testing.T) {
			result := runRuntimeFixture(t, `
await call("join", { idempotency_key: "j1" });
await sleep(150);
const before = runtimes().length;
shapeNext = `+shape+`;
emit("session.execution.started");
await sleep(150);
const afterBad = runtimes().length, signals = count("session.signal");
emit("session.execution.succeeded");
await sleep(150);
const status = await tryCall("status");
await finish({ before, afterBad, signals, total: runtimes().length, status, goodbyes: goodbyes().length });
`)
			if number(t, result, "before") != 1 || number(t, result, "afterBad") != 1 || number(t, result, "total") != 2 {
				t.Fatalf("a mismatched read was sent, or the next read was not: %v", result)
			}
			if number(t, result, "signals") != 1 || result["status"] != "Teamup status" || number(t, result, "goodbyes") != 0 {
				t.Fatalf("the bridge or its activity changed: %v", result)
			}
			warnings := warningsOf(result)
			if len(warnings) != 1 || !strings.Contains(warnings[0], "runtime session.get failed: OpenCode returned another or a child session") {
				t.Fatalf("warnings = %q", warnings)
			}
		})
	}
}

// A bridge starts for a joined session, or once per session for its
// onboarding text; one that did not join stops after its onboarding (R-3).
func TestPluginStartsBridgesOnlyForJoinedSessions(t *testing.T) {
	result := runRuntimeFixture(t, `
for (const n of [1, 2, 3]) await joinAs(sessionNamed(n));
const texts = [];
for (let n = 1; n <= 40; n++) texts.push(await prompt(sessionNamed(n)));
await sleep(1500);
const afterFirst = { hellos: hellos().length, goodbyes: goodbyes().length };
for (let n = 1; n <= 40; n++) texts.push(await prompt(sessionNamed(n)));
await sleep(500);
await finish({ afterFirst, hellos: hellos().length, onboards: count("chat.onboard"), updates: count("chat.instruction_updates"), firstTexts: texts.slice(0, 40).filter((t) => t.startsWith("hint")).length, secondTexts: texts.slice(40).filter((t) => t.startsWith("hint")).length });
`, "TEAMUP_TEST_ATTACHED=false")
	afterFirst := result["afterFirst"].(map[string]any)
	if afterFirst["hellos"].(float64) != 40 || afterFirst["goodbyes"].(float64) != 37 {
		t.Fatalf("after the first prompts: %v", result)
	}
	// 40 onboardings, then only the 3 joined sessions' bridges answer again.
	if number(t, result, "hellos") != 40 || number(t, result, "onboards") != 40 || number(t, result, "updates") != 3 ||
		number(t, result, "firstTexts") != 40 || number(t, result, "secondTexts") != 0 {
		t.Fatalf("repeat prompts: %v", result)
	}
}

// A joined session whose bridge ended (the connector stops itself when idle)
// gets a new one, carrying its membership, at its next prompt, and is not
// onboarded again.
func TestPluginRestartsAJoinedSessionsBridgeAtItsNextPrompt(t *testing.T) {
	result := runRuntimeFixture(t, `
await call("join", { idempotency_key: "j1" });
const first = await prompt(sessionID);
await call("status");
await sleep(300);
const second = await prompt(sessionID);
await sleep(100);
const all = hellos();
await finish({ hellos: all.length, pinned: all[1]?.payload?.pinned_member?.member_id ?? "", generation: all[1]?.payload?.child_generation ?? 0, firstHint: first.startsWith("hint"), secondHint: second.startsWith("hint"), onboards: count("chat.onboard") });
`, "TEAMUP_TEST_EXIT=1")
	if number(t, result, "hellos") != 2 || result["pinned"] != "mem_00000000000000000000000000" || number(t, result, "generation") != 2 ||
		result["firstHint"] != true || result["secondHint"] != false || number(t, result, "onboards") != 1 {
		t.Fatalf("restart: %v", result)
	}
}
