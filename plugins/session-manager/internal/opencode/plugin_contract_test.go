package opencode

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/opencodebootstrap"
)

const contractSessionID = "ses_0123456789abcdefghijklmnop"

// The second hop of the managed attach: what the real generated plugin returns from attach must decode into the
// manager's Attachment and pass AttachManaged's checks. The plugin is fed the bridge's identity reply as the real bridge
// sends it (member_id, native_subject, authority_epoch); the root module's contract test pins that reply against the real
// bridge. A missing node fails the gate.
func TestPluginAttachReplyDecodesIntoTheManagersAttachment(t *testing.T) {
	for name, reply := range map[string]string{
		"valid":             `{"member_id":"mem_00000000000000000000000004","authority_epoch":7,"native_subject":"` + contractSessionID + `"}`,
		"epoch zero":        `{"member_id":"mem_00000000000000000000000004","authority_epoch":0,"native_subject":"` + contractSessionID + `"}`,
		"epoch as a string": `{"member_id":"mem_00000000000000000000000004","authority_epoch":"1","native_subject":"` + contractSessionID + `"}`,
	} {
		t.Run(name, func(t *testing.T) { runPluginAttachContract(t, name, reply) })
	}
}

func runPluginAttachContract(t *testing.T, name, realReply string) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is required for the plugin contract test; the gate fails without it")
	}
	root := t.TempDir()
	fake := filepath.Join(root, "teamup")
	fixture := `#!/usr/bin/env node
let buffer = "";
function output(frame) { process.stdout.write(JSON.stringify(frame) + "\n"); }
process.stdin.on("data", (chunk) => {
  buffer += chunk.toString("utf8");
  for (;;) {
    const newline = buffer.indexOf("\n");
    if (newline < 0) return;
    const frame = JSON.parse(buffer.slice(0, newline)); buffer = buffer.slice(newline + 1);
    if (frame.kind === "hello") output({ version: 1, kind: "event", method: "bridge.ready", payload: { adapter_id: "teamup.opencode", adapter_version: "1", native_subject: frame.payload.session_id, chat_enabled: true } });
    else if (frame.kind === "goodbye") process.exit(0);
    else if (frame.method === "bridge.identity") output({ version: 1, kind: "response", id: frame.id, payload: ` + realReply + ` });
    else if (frame.method === "bridge.ping") output({ version: 1, kind: "response", id: frame.id, payload: { ok: true, chat_enabled: true } });
    else output({ version: 1, kind: "response", id: frame.id, payload: { recorded: true, changed: false } });
  }
});
`
	if err := os.WriteFile(fake, []byte(fixture), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, err := opencodebootstrap.PlanManagedBootstrap(root, fake)
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("plan: %v", err)
	}
	plugin := filepath.Join(root, "teamup.mjs")
	if err := os.WriteFile(plugin, plan.Changes[0].After, 0o600); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(root, "driver.mjs")
	source := `import { pathToFileURL } from "node:url";
const sessionID = "` + contractSessionID + `";
const plugin = (await import(pathToFileURL(process.env.TEAMUP_TEST_PLUGIN).href)).default;
let rpc;
const ctx = {
  location: { directory: process.env.TEAMUP_TEST_ROOT, project: { canonical: process.env.TEAMUP_TEST_ROOT } },
  session: { get: async ({ sessionID: id }) => ({ id, location: { directory: process.env.TEAMUP_TEST_ROOT } }), hook: async () => ({ dispose: async () => {} }), prompt: async () => ({}) },
  event: { subscribe: ({ signal }) => ({ async *[Symbol.asyncIterator]() { await new Promise((resolve) => signal.addEventListener("abort", resolve, { once: true })); } }) },
  rpc: { register: async (_, handlers) => { rpc = handlers; return { dispose: async () => {} }; } },
  tool: { transform: async (callback) => { callback({ namespace: () => {}, add: () => {} }); return { dispose: async () => {} }; } },
};
const unload = await plugin.setup(ctx);
const managed = { subject_namespace: "opencode", subject_value: sessionID, session_handle: "test-handle", owner: { control_mode: "managed", service_id: "manager", enablement_revision: 1, binding_id: "binding", acquisition_id: "acquisition", revision: 1 } };
let out = {};
try { out = { ok: await rpc.attach({ session_id: sessionID, managed_context: managed }) }; } catch (error) { out = { error: String(error && error.message || error) }; }
await unload();
process.stdout.write(JSON.stringify(out));
`
	if err := os.WriteFile(driver, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, driver)
	command.Env = append(os.Environ(), "TEAMUP_TEST_ROOT="+root, "TEAMUP_TEST_PLUGIN="+plugin, "TEAMUP_OPENCODE_MANAGED=1")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, output)
	}
	var result struct {
		OK    json.RawMessage `json:"ok"`
		Error string          `json:"error"`
	}
	if err := json.Unmarshal(output, &result); err != nil || result.Error != "" || len(result.OK) == 0 {
		t.Fatalf("the plugin threw instead of replying: %s", output)
	}
	if name != "valid" {
		// A bridge epoch that is not a positive integer is a typed identity_mismatch reply, which the manager's
		// AttachManaged turns into a definite failure (the strict shapes are pinned in controller_test.go).
		var typed struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
			MemberID string `json:"member_id"`
		}
		if json.Unmarshal(result.OK, &typed) != nil || typed.Error.Code != "identity_mismatch" || typed.MemberID != "" {
			t.Fatalf("a malformed epoch was not refused as identity_mismatch: %s", result.OK)
		}
		return
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(result.OK, &keys); err != nil || len(keys) != 2 {
		t.Fatalf("attach must return exactly member_id and native_subject: %s", result.OK)
	}
	var attachment Attachment
	if err := json.Unmarshal(result.OK, &attachment); err != nil || attachment.MemberID != "mem_00000000000000000000000004" || attachment.NativeSubject != contractSessionID {
		t.Fatalf("attach reply does not decode into the manager's Attachment: %+v err=%v", attachment, err)
	}
}
