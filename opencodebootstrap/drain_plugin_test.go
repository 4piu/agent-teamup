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

func TestGeneratedManagedPluginDrainJoinsInputAndPreventsHookRecreation(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	for _, exitDuringInput := range []string{"no", "yes"} {
		t.Run("connector-exit-"+exitDuringInput, func(t *testing.T) {
			root := t.TempDir()
			frames := filepath.Join(root, "frames.ndjson")
			flag := filepath.Join(root, "exit-connector")
			fakeTeamup := filepath.Join(root, "teamup")
			fixture := `#!/usr/bin/env node
const fs = require("node:fs");
let buffer = "", claimed = false;
function output(frame) { process.stdout.write(JSON.stringify(frame) + "\n"); }
function reply(id, payload) { output({ version: 1, kind: "response", id, payload }); }
process.stdin.on("data", (chunk) => {
  buffer += chunk.toString("utf8");
  for (;;) {
    const newline = buffer.indexOf("\n");
    if (newline < 0) return;
    const frame = JSON.parse(buffer.slice(0, newline)); buffer = buffer.slice(newline + 1);
    fs.appendFileSync(process.env.TEAMUP_TEST_FRAMES, JSON.stringify(frame) + "\n");
    if (frame.kind === "hello") output({ version: 1, kind: "event", method: "bridge.ready", payload: { adapter_id: "teamup.opencode", adapter_version: "1", native_subject: frame.payload.session_id, chat_enabled: true } });
    else if (frame.kind === "goodbye") process.exit(0);
    else if (frame.method === "bridge.identity") reply(frame.id, { member_id: "mem_open", native_subject: "ses_0123456789abcdefghijklmnop" });
    else if (frame.method === "bridge.ping") reply(frame.id, { ok: true, chat_enabled: true });
    else if (frame.method === "chat.onboard") reply(frame.id, { attached: true, hint: "join hint", attachment: { member_id: "mem_open", native_subject: "ses_0123456789abcdefghijklmnop", channel_ids: ["chn_global"], instructions: [] } });
    else if (frame.method === "chat.instruction_updates") reply(frame.id, { changed: false });
    else if (frame.method === "chat.status") { reply(frame.id, { attached: true }); if (fs.existsSync(process.env.TEAMUP_TEST_EXIT_FLAG)) setTimeout(() => process.exit(0), 5); }
    else if (frame.method === "delivery.claim") {
      reply(frame.id, { input: claimed ? null : { generation: "gen-1", input_id: "inp_one", prompt: "one queued instruction", native_message_id: "msg_teamup_one", delivery: "queue", operation: "queue" } });
      claimed = true;
    }
    else if (frame.method === "delivery.effect_started") reply(frame.id, { accepted: true });
    else if (frame.method === "delivery.finish") reply(frame.id, { recorded: true });
    else if (frame.method === "session.signal") reply(frame.id, { recorded: true });
    else output({ version: 1, kind: "response", id: frame.id, error: { code: "request_failed", message: "unexpected fixture method" } });
  }
});
`
			if err := os.WriteFile(fakeTeamup, []byte(fixture), 0o700); err != nil {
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
const sessionID = "ses_0123456789abcdefghijklmnop";
const plugin = (await import(pathToFileURL(process.env.TEAMUP_TEST_PLUGIN).href)).default;
const tools = new Map();
let rpc, hook, releaseNative, nativeStarted, nativeCalls = 0;
const started = new Promise((resolve) => { nativeStarted = resolve; });
const released = new Promise((resolve) => { releaseNative = resolve; });
const ctx = {
  location: { directory: process.env.TEAMUP_TEST_ROOT, project: { canonical: process.env.TEAMUP_TEST_ROOT } },
  session: {
    get: async ({ sessionID: id }) => ({ id, location: { directory: process.env.TEAMUP_TEST_ROOT } }),
    hook: async (name, callback) => { if (name === "prompt") hook = callback; return { dispose: async () => {} }; },
    prompt: async (input) => {
      await hook({ sessionID: input.sessionID, prompt: { text: input.text } });
      nativeCalls++; nativeStarted();
      await released;
      return { id: input.id, sessionID: input.sessionID, type: "user", delivery: input.delivery };
    },
  },
  event: { subscribe: ({ signal }) => ({ async *[Symbol.asyncIterator]() { await new Promise((resolve) => signal.addEventListener("abort", resolve, { once: true })); } }) },
  rpc: { register: async (_, handlers) => { rpc = handlers; return { dispose: async () => {} }; } },
  tool: { transform: async (callback) => { callback({ namespace: () => {}, add: (definition) => tools.set(definition.name, definition) }); return { dispose: async () => {} }; } },
};
const unload = await plugin.setup(ctx);
const managed = { subject_namespace: "opencode", subject_value: sessionID, session_handle: "test-handle", owner: { control_mode: "managed", service_id: "manager", enablement_revision: 1, binding_id: "binding", acquisition_id: "acquisition", revision: 1 } };
await rpc.attach({ token: process.env.TEAMUP_OPENCODE_MANAGER_TOKEN, session_id: sessionID, managed_context: managed });
let invalidToken = false, foreignSession = false;
try { await rpc.drain({ token: "wrong", session_id: sessionID }); } catch { invalidToken = true; }
try { await rpc.drain({ token: process.env.TEAMUP_OPENCODE_MANAGER_TOKEN, session_id: "ses_foreign0123456789" }); } catch { foreignSession = true; }
await started;
let finished = false;
const input = { token: process.env.TEAMUP_OPENCODE_MANAGER_TOKEN, session_id: sessionID };
const drain = rpc.drain(input).then((value) => { finished = true; return value; });
const duplicateDrain = rpc.drain(input);
await new Promise((resolve) => setTimeout(resolve, 30));
if (finished) throw new Error("drain acknowledged while admitted input was executing");
if (process.env.TEAMUP_TEST_EXIT_DURING_INPUT === "yes") {
  fs.writeFileSync(process.env.TEAMUP_TEST_EXIT_FLAG, "exit");
  await tools.get("status").execute({}, { sessionID });
  await new Promise((resolve) => setTimeout(resolve, 40));
  await hook({ sessionID, prompt: { text: "external prompt while draining" } });
  let rejected = false;
  try { await tools.get("status").execute({}, { sessionID }); } catch { rejected = true; }
  if (!rejected) throw new Error("drain allowed a stopped bridge to be recreated");
  if (finished) throw new Error("old connector exit lost the admitted native operation");
}
releaseNative();
const [first, second] = await Promise.all([drain, duplicateDrain]);
await new Promise((resolve) => setTimeout(resolve, 300));
await unload();
const frames = fs.readFileSync(process.env.TEAMUP_TEST_FRAMES, "utf8").trim().split("\n").map(JSON.parse);
process.stdout.write(JSON.stringify({ invalidToken, foreignSession, nativeCalls, first, second, hello: frames.filter((frame) => frame.kind === "hello").length, claims: frames.filter((frame) => frame.method === "delivery.claim").length, finishes: frames.filter((frame) => frame.method === "delivery.finish").length }));
`
			if err := os.WriteFile(driver, []byte(driverSource), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, node, driver)
			command.Env = append(os.Environ(), "TEAMUP_TEST_ROOT="+root, "TEAMUP_TEST_PLUGIN="+plugin, "TEAMUP_TEST_FRAMES="+frames, "TEAMUP_TEST_EXIT_FLAG="+flag, "TEAMUP_TEST_EXIT_DURING_INPUT="+exitDuringInput, "TEAMUP_OPENCODE_MANAGER_TOKEN=private-test-token")
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("generated drain fixture failed: %v\n%s", err, output)
			}
			var result struct {
				InvalidToken            bool `json:"invalidToken"`
				ForeignSession          bool `json:"foreignSession"`
				NativeCalls             int  `json:"nativeCalls"`
				Hello, Claims, Finishes int
				First, Second           struct {
					Drained       bool
					NativeSubject string `json:"native_subject"`
				}
			}
			if err := json.Unmarshal(output, &result); err != nil {
				t.Fatalf("output=%s err=%v", output, err)
			}
			if !result.InvalidToken || !result.ForeignSession || result.NativeCalls != 1 || result.Hello != 1 || result.Claims != 1 || !result.First.Drained || !result.Second.Drained || result.First.NativeSubject != "ses_0123456789abcdefghijklmnop" || result.Second.NativeSubject != result.First.NativeSubject {
				t.Fatalf("drain evidence=%+v", result)
			}
			if exitDuringInput == "no" && result.Finishes != 1 {
				t.Fatalf("drain lost existing receipt path: %+v", result)
			}
			data, err := os.ReadFile(frames)
			if err != nil || strings.Count(string(data), `"kind":"hello"`) != 1 {
				t.Fatalf("connector recreation: %s %v", data, err)
			}
		})
	}
}
