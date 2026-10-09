package opencodebootstrap

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testSessionID = "ses_0123456789abcdefghijklmnop"

func TestBootstrapInstallUpdateIdempotentAndUninstall(t *testing.T) {
	root := t.TempDir()
	sibling := filepath.Join(root, ".opencode", "plugins", "keep.js")
	if err := os.MkdirAll(filepath.Dir(sibling), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("// keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range [][]byte{
		[]byte(`const teamupExecutable = "/opt/teamup/bin/teamup";`),
		[]byte(`ctx.tool.transform`), []byte(`ctx.session.hook("prompt"`), []byte(`ctx.event.subscribe`),
		[]byte(`context.sessionID`), []byte(`["connector", "opencode", "bridge"]`),
		[]byte(`delivery: claimed.delivery`), []byte(`ctx.session.interrupt`), []byte(`session.inbox.delivered`),
		[]byte(`return async () =>`),
	} {
		if !bytes.Contains(installed, expected) {
			t.Fatalf("plugin missing %s", expected)
		}
	}
	if bytes.Contains(installed, []byte("@opencode/plugin")) {
		t.Fatal("plugin unexpectedly requires @opencode/plugin")
	}
	if InspectBootstrap(root) != InstallInstalled {
		t.Fatalf("state = %s", InspectBootstrap(root))
	}
	repeat, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil || !bytes.Equal(repeat.Changes[0].Before, repeat.Changes[0].After) {
		t.Fatalf("repeat plan = %#v, %v", repeat, err)
	}
	updated, err := PlanBootstrap(root, "/new/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, updated); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if bytes.Contains(data, []byte("/opt/teamup")) || !bytes.Contains(data, []byte("/new/teamup")) {
		t.Fatalf("updated plugin = %s", data)
	}
	uninstall, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, uninstall); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("plugin remains: %v", err)
	}
	if kept, err := os.ReadFile(sibling); err != nil || string(kept) != "// keep\n" {
		t.Fatalf("sibling = %q, %v", kept, err)
	}
}

func TestManagedAndBYOCOpenCodeInstallOrdersPreserveRoomPin(t *testing.T) {
	roomID := "prj_00000000000000000000000000"
	for _, order := range []string{"byoc-first", "managed-first"} {
		t.Run(order, func(t *testing.T) {
			root := t.TempDir()
			var plan BootstrapPlan
			var err error
			if order == "byoc-first" {
				plan, err = PlanBootstrap(root, "teamup", roomID)
			} else {
				plan, err = PlanManagedBootstrap(root, "/opt/teamup-core")
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := ApplyBootstrap(root, plan); err != nil {
				t.Fatal(err)
			}
			if order == "byoc-first" {
				plan, err = PlanManagedBootstrap(root, "/opt/teamup-core")
			} else {
				plan, err = PlanBootstrap(root, "teamup", roomID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := ApplyBootstrap(root, plan); err != nil {
				t.Fatal(err)
			}
			installed, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(pluginRelativePath)))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(installed, []byte(`const expectedTeamupRoomID = "`+roomID+`";`)) ||
				!bytes.Contains(installed, []byte("TEAMUP_OPENCODE_MANAGER_TOKEN")) {
				t.Fatal("shared plugin lost BYOC pin or manager-token branch")
			}
			uninstall, err := PlanUnbootstrap(root)
			if err != nil || ApplyBootstrap(root, uninstall) != nil {
				t.Fatalf("BYOC uninstall: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(pluginRelativePath))); !os.IsNotExist(err) {
				t.Fatalf("uninstall did not remove owned shared plugin: %v", err)
			}
			reinstalled, err := PlanManagedBootstrap(root, "/opt/teamup-core")
			if err != nil || ApplyBootstrap(root, reinstalled) != nil {
				t.Fatalf("managed re-Prepare: %v", err)
			}
			if InspectBootstrap(root) != InstallInstalled {
				t.Fatal("managed re-Prepare did not restore shared plugin")
			}
		})
	}
}

func TestBootstrapRejectsForeignUnsafeAndStaleFiles(t *testing.T) {
	t.Run("foreign", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("export default {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000"); err == nil || !strings.Contains(err.Error(), "non-Teamup") {
			t.Fatalf("foreign plugin accepted: %v", err)
		}
		if InspectBootstrap(root) != InstallInvalid {
			t.Fatalf("state = %s", InspectBootstrap(root))
		}
	})
	t.Run("symlink parent", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink(t.TempDir(), filepath.Join(root, ".opencode")); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000"); err == nil {
			t.Fatal("unsafe parent accepted")
		}
	})
	t.Run("stale", func(t *testing.T) {
		root := t.TempDir()
		plan, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000")
		if err != nil {
			t.Fatal(err)
		}
		path := plan.Changes[0].Path
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("raced\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ApplyBootstrap(root, plan); err == nil || !strings.Contains(err.Error(), "changed after") {
			t.Fatalf("stale plan accepted: %v", err)
		}
	})
}

func TestOwnedPluginRejectsModification(t *testing.T) {
	generated, err := renderPlugin(`/path/with "quote"/teamup`, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	executable, owned := ownedPluginExecutable(generated)
	if !owned || executable != `/path/with "quote"/teamup` {
		t.Fatalf("owned=%t executable=%q", owned, executable)
	}
	modified := append(append([]byte(nil), generated...), []byte("// changed\n")...)
	if _, owned := ownedPluginExecutable(modified); owned {
		t.Fatal("modified plugin retained ownership")
	}
}

func TestGeneratedPluginHasValidJavaScriptSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	body, err := renderPluginBody("/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "teamup.mjs")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(node, "--check", path).CombinedOutput(); err != nil {
		t.Fatalf("generated plugin syntax: %v\n%s", err, output)
	}
}

func TestGeneratedPluginKeepsOneRootBridgeAndRejectsSubagents(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	base := t.TempDir()
	root := filepath.Join(base, "original")
	frames := filepath.Join(root, "frames.ndjson")
	fakeTeamup := filepath.Join(root, ".teamup", "bin", "teamup-core")
	if err := os.MkdirAll(filepath.Dir(fakeTeamup), 0o700); err != nil {
		t.Fatal(err)
	}
	bridgeScript := `#!/usr/bin/env node
const fs = require("node:fs");
const frames = process.env.TEAMUP_TEST_FRAMES;
fs.appendFileSync(frames, JSON.stringify({ cwd: process.cwd() }) + "\n");
let input = "";
function write(frame) { process.stdout.write(JSON.stringify(frame) + "\n"); }
function response(id, payload) { write({ version: 1, kind: "response", id, payload }); }
process.stdin.on("data", (chunk) => {
  input += chunk.toString("utf8");
  for (;;) {
    const newline = input.indexOf("\n");
    if (newline < 0) return;
    const line = input.slice(0, newline);
    input = input.slice(newline + 1);
    if (!line) continue;
    const frame = JSON.parse(line);
    fs.appendFileSync(frames, JSON.stringify(frame) + "\n");
    if (frame.kind === "hello") {
      write({ version: 1, kind: "event", method: "bridge.ready", payload: { adapter_id: "teamup.opencode", adapter_version: "1", native_subject: frame.payload.session_id, chat_enabled: true } });
    } else if (frame.kind === "goodbye") {
      process.exit(0);
    } else if (frame.method === "bridge.ping") {
      response(frame.id, { ok: true, chat_enabled: true });
    } else if (frame.method === "bridge.identity") {
      response(frame.id, { member_id: "mem_open", native_subject: "ses_0123456789abcdefghijklmnop" });
    } else if (frame.method === "chat.onboard") {
      response(frame.id, { attached: true, hint: "join hint", attachment: { member_id: "mem_open", native_subject: "ses_0123456789abcdefghijklmnop", channel_ids: ["chn_global"], instructions: [{ channel_id: "chn_global", text: "coordinate", revision: 1 }] } });
    } else if (frame.method === "chat.instruction_updates") {
      response(frame.id, { changed: false });
    } else if (frame.method === "chat.status") {
      response(frame.id, { attached: true, member_id: "mem_open" });
    } else if (frame.method === "chat.send_budget") {
      response(frame.id, { send_wait_timeout_ms: 1000 });
    } else if (frame.method === "chat.send") {
      response(frame.id, frame.payload);
    } else if (frame.method === "delivery.claim") {
      response(frame.id, { input: null });
    } else if (frame.method === "session.signal") {
      response(frame.id, { recorded: true });
    } else {
      write({ version: 1, kind: "response", id: frame.id, error: { code: "request_failed", message: "unexpected method" } });
    }
  }
});
`
	if err := os.WriteFile(fakeTeamup, []byte(bridgeScript), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanManagedBootstrap(root, fakeTeamup)
	if err != nil {
		t.Fatal(err)
	}
	body := plan.Changes[0].After
	plugin := filepath.Join(root, "teamup.mjs")
	if err := os.WriteFile(plugin, body, 0o600); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(root, "driver.mjs")
	driverSource := `import { pathToFileURL } from "node:url";
const root = process.env.TEAMUP_TEST_ROOT;
const rootID = "ses_0123456789abcdefghijklmnop";
const childID = "ses_child0123456789abcdefghijkl";
const plugin = (await import(pathToFileURL(process.env.TEAMUP_TEST_PLUGIN).href)).default;
const tools = new Map();
let promptHook;
let rpcDefinition;
let rpcHandlers;
const dormantEvents = (signal) => ({ async *[Symbol.asyncIterator]() { await new Promise((resolve) => signal.addEventListener("abort", resolve, { once: true })); } });
const ctx = {
  location: { directory: root, project: { canonical: root } },
  session: {
    get: async ({ sessionID }) => ({ id: sessionID, parentID: sessionID === childID ? rootID : undefined, location: { directory: root } }),
    prompt: async () => { throw new Error("unexpected native prompt"); },
    hook: async (name, callback) => { if (name === "prompt") promptHook = callback; return { dispose: async () => {} }; },
  },
  event: { subscribe: ({ signal }) => dormantEvents(signal) },
  rpc: { register: async (definition, handlers) => { rpcDefinition = definition; rpcHandlers = handlers; return { dispose: async () => {} }; } },
  tool: { transform: async (callback) => {
    callback({ namespace: () => {}, add: (definition) => tools.set(definition.name, definition) });
    return { dispose: async () => {} };
  } },
};
const cleanup = await plugin.setup(ctx);
let invalidTokenRejected = false;
try { await rpcHandlers.attach({ token: "wrong", session_id: rootID }); } catch { invalidTokenRejected = true; }
const managed = { subject_namespace: "opencode", subject_value: rootID, session_handle: "test-managed-handle", owner: { control_mode: "managed", service_id: "test-service", enablement_revision: 1, binding_id: "test-binding", acquisition_id: "test-acquisition", revision: 1 } };
const attached = await rpcHandlers.attach({ token: process.env.TEAMUP_OPENCODE_MANAGER_TOKEN, session_id: rootID, managed_context: managed });
await rpcHandlers.attach({ token: process.env.TEAMUP_OPENCODE_MANAGER_TOKEN, session_id: rootID, managed_context: { ...managed, session_handle: "refreshed-service-handle", owner: { revision: 1, acquisition_id: "test-acquisition", binding_id: "test-binding", enablement_revision: 1, service_id: "test-service", control_mode: "managed" } } });
let changedOwnerRejected = false;
try { await rpcHandlers.attach({ token: process.env.TEAMUP_OPENCODE_MANAGER_TOKEN, session_id: rootID, managed_context: { ...managed, owner: { ...managed.owner, acquisition_id: "different-acquisition" } } }); } catch { changedOwnerRejected = true; }
if (!changedOwnerRejected) throw new Error("changed acquisition was accepted");
const event = { sessionID: rootID, messageID: "msg_user", prompt: { text: "hello" }, delivery: "steer" };
await promptHook(event);
const status = await tools.get("status").execute({}, { sessionID: rootID, signal: new AbortController().signal });
if (tools.size !== 8 || tools.has("reply")) throw new Error("unexpected tool surface");
for (const name of ["status", "room_snapshot", "history", "inbox", "send", "acknowledge", "leave"]) if (!tools.has(name)) throw new Error("missing common tool " + name);
const send = tools.get("send");
if (!send.input.properties.reply_to_message_id || send.input.required.includes("reply_to_message_id")) throw new Error("optional reply target missing");
const sendTargets = [];
for (const target of ["", "msg_parent"]) {
  const sent = await send.execute({ idempotency_key: "send-" + target, channel_id: "chn_global", recipient_member_ids: ["mem_peer"], text: "hello", ...(target ? { reply_to_message_id: target } : {}) }, { sessionID: rootID, signal: new AbortController().signal });
  sendTargets.push(JSON.parse(sent.content).reply_to_message_id ?? "");
}
let childRejected = false;
try { await tools.get("status").execute({}, { sessionID: childID, signal: new AbortController().signal }); } catch { childRejected = true; }
await cleanup();
process.stdout.write(JSON.stringify({ prompt: event.prompt.text, status: JSON.parse(status.content), childRejected, invalidTokenRejected, attached, rpcID: rpcDefinition.id, sendTargets }));
`
	if err := os.WriteFile(driver, []byte(driverSource), 0o600); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "relocated")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	root = moved
	plugin, driver, frames = filepath.Join(root, "teamup.mjs"), filepath.Join(root, "driver.mjs"), filepath.Join(root, "frames.ndjson")
	command := exec.Command(node, driver)
	// The harness/launch process is elsewhere; the bridge must use the
	// native project's canonical directory, including after a room move.
	command.Dir = t.TempDir()
	command.Env = append(os.Environ(),
		"TEAMUP_TEST_ROOT="+root,
		"TEAMUP_TEST_PLUGIN="+plugin,
		"TEAMUP_TEST_FRAMES="+frames,
		"TEAMUP_OPENCODE_MANAGER_TOKEN=manager-secret",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("generated plugin runtime: %v\n%s", err, output)
	}
	var result struct {
		Prompt               string         `json:"prompt"`
		Status               map[string]any `json:"status"`
		ChildRejected        bool           `json:"childRejected"`
		InvalidTokenRejected bool           `json:"invalidTokenRejected"`
		Attached             map[string]any `json:"attached"`
		RPCID                string         `json:"rpcID"`
		SendTargets          []string       `json:"sendTargets"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode plugin result: %v\n%s", err, output)
	}
	if !strings.Contains(result.Prompt, "Current pinned channel instructions") || result.Status["member_id"] != "mem_open" || !result.ChildRejected ||
		!result.InvalidTokenRejected || result.RPCID != "teamup" || result.Attached["member_id"] != "mem_open" || result.Attached["native_subject"] != testSessionID {
		t.Fatalf("plugin result = %#v", result)
	}
	if len(result.SendTargets) != 2 || result.SendTargets[0] != "" || result.SendTargets[1] != "msg_parent" {
		t.Fatalf("send reply targets not forwarded: %#v", result)
	}
	data, err := os.ReadFile(frames)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), `"kind":"hello"`) != 1 || !strings.Contains(string(data), `"kind":"goodbye"`) {
		t.Fatalf("bridge frames = %s", data)
	}
	first, _, _ := strings.Cut(string(data), "\n")
	var location struct {
		CWD string `json:"cwd"`
	}
	if err := json.Unmarshal([]byte(first), &location); err != nil || location.CWD != root {
		t.Fatalf("bridge used wrong cwd after relocation: %s, %v", first, err)
	}
}

func TestManagedSelectedCoreBootstrapOwnershipRoundTrip(t *testing.T) {
	root := t.TempDir()
	selected := filepath.Join(root, ".teamup", "bin", "teamup-core")
	plan, err := PlanManagedBootstrap(root, selected)
	if err != nil || !bytes.Contains(plan.Changes[0].After, []byte(`const teamupExecutable = "./.teamup/bin/teamup-core";`)) || bytes.Contains(plan.Changes[0].After, []byte(root)) {
		t.Fatalf("selected core was not portable: %v", err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	if InspectBootstrap(root) != InstallInstalled {
		t.Fatal("managed variant not recognized as owned")
	}
	uninstall, err := PlanUnbootstrap(root)
	if err != nil || ApplyBootstrap(root, uninstall) != nil {
		t.Fatalf("managed variant could not be uninstalled: %v", err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	byoc, err := PlanBootstrap(root, "/opt/explicit/teamup", "prj_00000000000000000000000000")
	if err != nil || ApplyBootstrap(root, byoc) != nil {
		t.Fatalf("managed variant could not be replaced by BYOC install: %v", err)
	}
	managed, err := PlanManagedBootstrap(root, selected)
	if err != nil || !bytes.Equal(managed.Changes[0].Before, managed.Changes[0].After) {
		t.Fatalf("managed planning changed BYOC file: %v", err)
	}
	for _, invalid := range []string{selected, managedCoreExecutable} {
		if _, err := PlanBootstrap(root, invalid, "prj_00000000000000000000000000"); err == nil {
			t.Fatal("BYOC installed the project-local core rather than the manager")
		}
	}
}

func TestGeneratedPluginExecutesQueueSteerAndInterruptComposite(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	frames := filepath.Join(root, "frames.ndjson")
	fakeTeamup := filepath.Join(root, "teamup")
	bridgeScript := `#!/usr/bin/env node
const fs = require("node:fs");
const frames = process.env.TEAMUP_TEST_FRAMES;
const claims = [
  { generation: "gen-1", input_id: "inp_queue", prompt: "queue work " + "x".repeat(300000) + " complete input end", native_message_id: "msg_teamup_queue", delivery: "queue", operation: "queue" },
  { generation: "gen-1", input_id: "inp_queue", prompt: "queue work " + "x".repeat(300000) + " complete input end", native_message_id: "msg_teamup_queue", delivery: "queue", operation: "queue" },
  { generation: "gen-1", input_id: "inp_steer", prompt: "steer work", native_message_id: "msg_teamup_steer", delivery: "steer", operation: "steer" },
  { generation: "gen-1", input_id: "inp_interrupt", prompt: "interrupt work", native_message_id: "msg_teamup_interrupt", delivery: "steer", operation: "interrupt_and_steer" },
];
let claim = 0;
let lostFinish = false;
let input = "";
function write(frame) { process.stdout.write(JSON.stringify(frame) + "\n"); }
function response(id, payload) { write({ version: 1, kind: "response", id, payload }); }
process.stdin.on("data", (chunk) => {
  input += chunk.toString("utf8");
  for (;;) {
    const newline = input.indexOf("\n");
    if (newline < 0) return;
    const line = input.slice(0, newline);
    input = input.slice(newline + 1);
    if (!line) continue;
    const frame = JSON.parse(line);
    fs.appendFileSync(frames, JSON.stringify(frame) + "\n");
    if (frame.kind === "hello") write({ version: 1, kind: "event", method: "bridge.ready", payload: { adapter_id: "teamup.opencode", adapter_version: "1", native_subject: frame.payload.session_id, chat_enabled: true } });
    else if (frame.kind === "goodbye") process.exit(0);
    else if (frame.method === "bridge.ping") response(frame.id, { ok: true, chat_enabled: true });
    else if (frame.method === "chat.onboard") response(frame.id, { attached: true, hint: "join hint", attachment: { member_id: "mem_open", native_subject: "ses_0123456789abcdefghijklmnop", channel_ids: ["chn_global"], instructions: [] } });
    else if (frame.method === "chat.instruction_updates") response(frame.id, { changed: false });
    else if (frame.method === "chat.status") response(frame.id, { attached: true, member_id: "mem_open" });
    else if (frame.method === "chat.join") response(frame.id, { outcome: "joined_ready", member_id: "mem_open", enrollment_revision: 1, replayed: false, access: "push", presence_scope: "extension_instance" });
    else if (frame.method === "chat.send_budget") response(frame.id, { send_wait_timeout_ms: 1000 });
    else if (frame.method === "chat.send") response(frame.id, { message_id: "msg_sent" });
    else if (frame.method === "delivery.claim") response(frame.id, { input: claims[claim++] ?? null });
    else if (frame.method === "delivery.effect_started") response(frame.id, { accepted: true });
    else if (frame.method === "delivery.finish" && !lostFinish) { lostFinish = true; write({ version: 1, kind: "response", id: frame.id, error: { code: "request_failed", message: "lost completion acknowledgement" } }); }
    else if (frame.method === "delivery.finish") response(frame.id, { recorded: true });
    else if (frame.method === "session.signal") response(frame.id, { recorded: true });
    else write({ version: 1, kind: "response", id: frame.id, error: { code: "request_failed", message: "unexpected method" } });
  }
});
`
	if err := os.WriteFile(fakeTeamup, []byte(bridgeScript), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := renderPluginBody(fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(root, "teamup.mjs")
	if err := os.WriteFile(plugin, body, 0o600); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(root, "driver.mjs")
	driverSource := `import fs from "node:fs";
import { pathToFileURL } from "node:url";
const root = process.env.TEAMUP_TEST_ROOT;
const frames = process.env.TEAMUP_TEST_FRAMES;
const sessionID = "ses_0123456789abcdefghijklmnop";
const plugin = (await import(pathToFileURL(process.env.TEAMUP_TEST_PLUGIN).href)).default;
const tools = new Map();
const queuedEvents = [];
let eventWake;
let promptHook;
const nativeCalls = [];
const interruptCalls = [];
let deferredSteer;
function publish(event) { queuedEvents.push(event); if (eventWake) { const wake = eventWake; eventWake = undefined; wake(); } }
function eventStream(signal) { return { async *[Symbol.asyncIterator]() {
  while (!signal.aborted) {
    if (queuedEvents.length > 0) { yield queuedEvents.shift(); continue; }
    await new Promise((resolve) => { eventWake = resolve; signal.addEventListener("abort", resolve, { once: true }); });
  }
} }; }
const ctx = {
  location: { directory: root, project: { canonical: root } },
  session: {
    get: async ({ sessionID: id }) => { if (id === "ses_lookupfails0123456789ab") throw new Error("lookup failed"); return { id, location: { directory: root } }; },
    hook: async (name, callback) => { if (name === "prompt") promptHook = callback; return { dispose: async () => {} }; },
    prompt: async (input) => {
      const event = { sessionID: input.sessionID, messageID: input.id, prompt: { text: input.text }, metadata: input.metadata, delivery: input.delivery };
      await promptHook(event);
      nativeCalls.push({ ...input, effectiveText: event.prompt.text });
      if (input.delivery === "steer" && input.resume) publish({ type: "session.inbox.delivered", data: { sessionID: input.sessionID, inboxID: input.id } });
      if (input.delivery === "steer" && !input.resume) deferredSteer = input.id;
      return { id: input.id, sessionID: input.sessionID, type: "user", delivery: input.delivery, payload: { text: event.prompt.text } };
    },
    interrupt: async (input) => {
      interruptCalls.push(input);
      publish({ type: "session.inbox.delivered", data: { sessionID: input.sessionID, inboxID: deferredSteer } });
      deferredSteer = undefined;
      return { interrupted: true };
    },
  },
  event: { subscribe: ({ signal }) => eventStream(signal) },
  tool: { transform: async (callback) => { callback({ namespace: () => {}, add: (definition) => tools.set(definition.name, definition) }); return { dispose: async () => {} }; } },
};
const cleanup = await plugin.setup(ctx);
if (!tools.has("join") || tools.get("join").input.required.join() !== "idempotency_key") throw new Error("BYOC join tool missing");
const failing = { sessionID: "ses_lookupfails0123456789ab", prompt: { text: "keep" } };
await promptHook(failing); // a Teamup failure never fails the user's prompt
if (failing.prompt.text !== "keep") throw new Error("failed Teamup context altered the prompt");
const joined = JSON.parse((await tools.get("join").execute({ idempotency_key: "join-1" }, { sessionID, signal: new AbortController().signal })).content);
if (joined.outcome !== "joined_ready") throw new Error("join result was not passed through");
await tools.get("send").execute({ idempotency_key: "s1", channel_id: "chn_global", recipient_member_ids: ["mem_peer"], text: "hi" }, { sessionID, signal: new AbortController().signal });
await tools.get("status").execute({}, { sessionID, signal: new AbortController().signal });
const deadline = Date.now() + 4000;
while (Date.now() < deadline) {
  const data = fs.existsSync(frames) ? fs.readFileSync(frames, "utf8") : "";
  if ((data.match(/\"method\":\"delivery.finish\"/g) ?? []).length >= 5) break;
  await new Promise((resolve) => setTimeout(resolve, 25));
}
await cleanup();
process.stdout.write(JSON.stringify({ nativeCalls, interruptCalls }));
`
	if err := os.WriteFile(driver, []byte(driverSource), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(node, driver)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_TEST_ROOT="+root, "TEAMUP_TEST_PLUGIN="+plugin, "TEAMUP_TEST_FRAMES="+frames)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("generated delivery runtime: %v\n%s", err, output)
	}
	var result struct {
		NativeCalls []struct {
			ID       string `json:"id"`
			Text     string `json:"text"`
			Delivery string `json:"delivery"`
			Resume   bool   `json:"resume"`
		} `json:"nativeCalls"`
		InterruptCalls []struct {
			SessionID string `json:"sessionID"`
			Resume    bool   `json:"resume"`
		} `json:"interruptCalls"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode delivery result: %v\n%s", err, output)
	}
	if len(result.NativeCalls) != 3 || result.NativeCalls[0].ID != "msg_teamup_queue" || result.NativeCalls[0].Delivery != "queue" || !result.NativeCalls[0].Resume ||
		result.NativeCalls[1].ID != "msg_teamup_steer" || result.NativeCalls[1].Delivery != "steer" || !result.NativeCalls[1].Resume ||
		result.NativeCalls[2].ID != "msg_teamup_interrupt" || result.NativeCalls[2].Delivery != "steer" || result.NativeCalls[2].Resume {
		t.Fatalf("native calls = %#v", result.NativeCalls)
	}
	if len(result.NativeCalls[0].Text) < 300000 || !strings.HasSuffix(result.NativeCalls[0].Text, " complete input end") {
		t.Fatal("native bridge truncated its complete input")
	}
	if len(result.InterruptCalls) != 1 || result.InterruptCalls[0].SessionID != "ses_0123456789abcdefghijklmnop" || !result.InterruptCalls[0].Resume {
		t.Fatalf("interrupt calls = %#v", result.InterruptCalls)
	}
	data, err := os.ReadFile(frames)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"outcome":"succeeded","native_message_id":"msg_teamup_queue","delivery":"queue"`) ||
		!strings.Contains(string(data), `"outcome":"succeeded","native_message_id":"msg_teamup_steer","delivery":"steer"`) ||
		!strings.Contains(string(data), `"outcome":"succeeded","native_message_id":"msg_teamup_interrupt","delivery":"steer","interrupted":true`) {
		t.Fatalf("delivery frames = %s", data)
	}
	frameText := string(data)
	budgetAt, sendAt := strings.Index(frameText, `"method":"chat.send_budget"`), strings.Index(frameText, `"method":"chat.send"`)
	if !strings.Contains(frameText, `"method":"chat.join","payload":{"idempotency_key":"join-1"}`) || budgetAt < 0 || sendAt < budgetAt || strings.Contains(frameText, `"method":"chat.snapshot"`) {
		t.Fatalf("join/send frames = %s", frameText)
	}
}
