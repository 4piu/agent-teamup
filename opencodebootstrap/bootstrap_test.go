package opencodebootstrap

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
		[]byte(`"mailbox.wake"`), []byte(`ctx.session.prompt({ sessionID, text: prompt, delivery, resume: true })`),
		[]byte(`return async () =>`),
	} {
		if !bytes.Contains(installed, expected) {
			t.Fatalf("plugin missing %s", expected)
		}
	}
	// The receipt-era native input machinery is gone: no interrupt, no
	// private delivery reports, no native message identity.
	for _, retired := range [][]byte{[]byte(`ctx.session.interrupt`), []byte(`"delivery.`), []byte(`session.inbox.delivered`), []byte(`teamup_input_id`)} {
		if bytes.Contains(installed, retired) {
			t.Fatalf("plugin still contains %s", retired)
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
				!bytes.Contains(installed, []byte("TEAMUP_OPENCODE_MANAGED")) {
				t.Fatal("shared plugin lost BYOC pin or managed-mode branch")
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
	fakeTeamup := filepath.Join(root, ".teamup", "programs", "core", "teamup-core")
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
      response(frame.id, { member_id: "mem_open", authority_epoch: 1, native_subject: "ses_0123456789abcdefghijklmnop" });
    } else if (frame.method === "chat.onboard") {
      response(frame.id, { attached: true, hint: "managed onboard hint", room_instructions: {room_id:"prj_00000000000000000000000000",text:"room policy first",revision:2,author_role:"operator",author_member_id:null,updated_at:"2026-10-16T00:00:00Z"}, guidance:"replace saved room memory", attachment: { member_id: "mem_open", authority_epoch: 1 } });
    } else if (frame.method === "chat.instruction_updates") {
      response(frame.id, { changed: false });
    } else if (frame.method === "chat.status") {
      response(frame.id, "Teamup status: mem_open");
    } else if (frame.method === "chat.send") {
      response(frame.id, frame.payload);
    } else if (frame.method === "session.signal") {
      response(frame.id, { recorded: true });
    } else if (frame.method === "session.runtime") {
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
const managed = { subject_namespace: "opencode", subject_value: rootID, session_handle: "test-managed-handle", owner: { control_mode: "managed", service_id: "test-service", enablement_revision: 1, binding_id: "test-binding", acquisition_id: "test-acquisition", revision: 1 } };
const attached = await rpcHandlers.attach({ session_id: rootID, managed_context: managed });
await rpcHandlers.attach({ session_id: rootID, managed_context: { ...managed, session_handle: "refreshed-service-handle", owner: { revision: 1, acquisition_id: "test-acquisition", binding_id: "test-binding", enablement_revision: 1, service_id: "test-service", control_mode: "managed" } } });
let changedOwnerRejected = false;
try { await rpcHandlers.attach({ session_id: rootID, managed_context: { ...managed, owner: { ...managed.owner, acquisition_id: "different-acquisition" } } }); } catch { changedOwnerRejected = true; }
if (!changedOwnerRejected) throw new Error("changed acquisition was accepted");
const event = { sessionID: rootID, messageID: "msg_user", prompt: { text: "hello" }, delivery: "steer" };
await promptHook(event);
const status = await tools.get("status").execute({}, { sessionID: rootID, signal: new AbortController().signal });
const expectedTools = [
  "status", "read_instructions", "room_snapshot", "history", "inbox", "message", "send", "acknowledge", "leave",
  "create_channel", "update_channel", "set_instruction", "set_room_instructions", "set_channel_agents", "archive_channel",
  "worker_conversation", "worker_message", "worker_add", "worker_remove", "worker_clear", "worker_compact",
  "react_add", "react_remove", "reactions", "question_batch_submit", "question_batch_withdraw", "question_batches",
].sort();
if (tools.size !== 27 || tools.has("reply") || tools.has("join") || JSON.stringify([...tools.keys()].sort()) !== JSON.stringify(expectedTools)) throw new Error("unexpected tool surface: " + [...tools.keys()].sort().join(","));
const instructions = tools.get("read_instructions").input;
if (instructions.not.properties.room.const !== true || instructions.not.anyOf.map(item => item.required[0]).sort().join(",") !== "after_channel_id,channel_id,revision") throw new Error("room selector exclusions missing");
const send = tools.get("send");
if (!send.input.properties.reply_to_message_id || send.input.required.includes("reply_to_message_id")) throw new Error("optional reply target missing");
if (send.input.properties.reply_by.type.join(",") !== "string,null" || send.input.properties.reply_within_ms.type.join(",") !== "integer,null" || send.input.properties.reply_within_ms.minimum !== 1 || send.input.required.includes("reply_by") || send.input.required.includes("reply_within_ms")) throw new Error("optional reply deadline fields missing");
if (send.input.properties.priority.type !== "string" || "enum" in send.input.properties.priority || tools.get("history").input.properties.priority.type !== "string" || "enum" in tools.get("history").input.properties.priority) throw new Error("priority is validated locally");
const sendTargets = [];
for (const target of ["", "msg_parent"]) {
  const sent = await send.execute({ idempotency_key: "send-" + target, channel_id: "chn_global", recipient_member_ids: ["mem_peer"], text: "hello", ...(target ? { reply_to_message_id: target } : {}) }, { sessionID: rootID, signal: new AbortController().signal });
  sendTargets.push(JSON.parse(sent.content).reply_to_message_id ?? "");
}
let childRejected = false;
try { await tools.get("status").execute({}, { sessionID: childID, signal: new AbortController().signal }); } catch { childRejected = true; }
await cleanup();
process.stdout.write(JSON.stringify({ prompt: event.prompt.text, status: status.content, childRejected, attached, rpcID: rpcDefinition.id, sendTargets }));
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
		"TEAMUP_OPENCODE_MANAGED=1",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("generated plugin runtime: %v\n%s", err, output)
	}
	var result struct {
		Prompt        string         `json:"prompt"`
		Status        string         `json:"status"`
		ChildRejected bool           `json:"childRejected"`
		Attached      map[string]any `json:"attached"`
		RPCID         string         `json:"rpcID"`
		SendTargets   []string       `json:"sendTargets"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode plugin result: %v\n%s", err, output)
	}
	if !strings.HasPrefix(result.Prompt, "managed onboard hint\n\n") || !strings.Contains(result.Prompt, "room policy first") || !strings.Contains(result.Prompt, "replace saved room memory") || !strings.HasSuffix(result.Prompt, "\n\nhello") || result.Status != "Teamup status: mem_open" || !result.ChildRejected ||
		result.RPCID != "teamup" || result.Attached["member_id"] != "mem_open" || result.Attached["native_subject"] != testSessionID {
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
	selected := filepath.Join(root, ".teamup", "programs", "core", "teamup-core")
	plan, err := PlanManagedBootstrap(root, selected)
	if err != nil || !bytes.Contains(plan.Changes[0].After, []byte(`const teamupExecutable = "./.teamup/programs/core/teamup-core";`)) || bytes.Contains(plan.Changes[0].After, []byte(root)) {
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

// A managed start refreshes an existing owned plugin to the bundle's source while keeping the copy's own executable and
// room pin, and leaves a current copy untouched (no write).
func TestRefreshPlanRewritesAStaleOwnedPluginKeepingItsPins(t *testing.T) {
	root := t.TempDir()
	const pinned = "prj_00000000000000000000000000"
	const executable = "/opt/teamup/bin/teamup"
	current, err := renderPlugin(executable, pinned)
	if err != nil {
		t.Fatal(err)
	}
	// An older bundle: the same envelope around a different source.
	staleBody, err := renderPluginBody(executable, pinned)
	if err != nil {
		t.Fatal(err)
	}
	staleBody = append(staleBody, []byte("\n// an older bundle\n")...)
	digest := sha256.Sum256(staleBody)
	stale := append(append(append([]byte(envelopePrefix), []byte(fmt.Sprintf("%x", digest))...), envelopeSuffix...), staleBody...)
	path := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, stale, 0o644); err != nil {
		t.Fatal(err)
	}
	if managed, mErr := PlanManagedBootstrap(root, managedCoreExecutable); mErr != nil || !bytes.Equal(managed.Changes[0].After, stale) {
		t.Fatalf("a managed start must never rewrite an existing copy: %v", mErr)
	}
	if ok, err := PluginCurrent(root); err != nil || ok {
		t.Fatalf("a stale copy reads as current: %v %v", ok, err)
	}
	plan, ok, err := PlanRefresh(root)
	if err != nil || !ok || !bytes.Equal(plan.Changes[0].After, current) {
		t.Fatalf("a stale copy was not refreshed with its own pins: ok=%v err=%v", ok, err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(path)
	if !bytes.Equal(written, current) {
		t.Fatal("the refreshed plugin was not written")
	}
	info1, _ := os.Stat(path)
	again, _, err := PlanRefresh(root)
	if err != nil || !bytes.Equal(again.Changes[0].After, again.Changes[0].Before) {
		t.Fatalf("a current copy would be rewritten: %v", err)
	}
	if err := ApplyBootstrap(root, again); err != nil {
		t.Fatal(err)
	}
	info2, _ := os.Stat(path)
	if !info2.ModTime().Equal(info1.ModTime()) {
		t.Fatal("a current plugin was rewritten")
	}
}

func TestRefreshPlanNeverWritesAnUnbootstrappedProject(t *testing.T) {
	root := t.TempDir()
	if _, ok, err := PlanRefresh(root); err != nil || ok {
		t.Fatalf("a project with no plugin was planned: ok=%v err=%v", ok, err)
	}
	if ok, err := PluginCurrent(root); err != nil || !ok {
		t.Fatalf("an unbootstrapped project is not stale: %v %v", ok, err)
	}
	path := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("// the owner's own plugin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := PlanRefresh(root); err != nil || ok {
		t.Fatalf("a non-Teamup plugin was planned for rewrite: ok=%v err=%v", ok, err)
	}
}
