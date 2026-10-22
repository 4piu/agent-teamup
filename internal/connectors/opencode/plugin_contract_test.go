package opencode

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/opencodebootstrap"
)

// The managed attach is the plugin on one side and this bridge on the other. This test takes the bridge's real
// bridge.identity reply and runs the real generated plugin against it, so the two cannot drift apart unnoticed:
// until this test existed the plugin accepted a two-field identity while the bridge replied with three, and every
// managed OpenCode start failed at attach.
func TestPluginAcceptsTheBridgesRealIdentityReply(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is required for the plugin contract test; the gate fails without it")
	}
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 7, NativeSubject: testSessionID})
	responses, _ := runManaged(t, room, []string{request("identity", "bridge.identity", `{}`)}, 0)
	reply := string(responses["identity"].Payload)
	if reply == "" {
		t.Fatal("the bridge sent no identity reply")
	}

	for name, identity := range map[string]string{"real bridge reply": reply, "legacy two-field reply": `{"member_id":"mem_00000000000000000000000004","native_subject":"` + testSessionID + `"}`, "bridge refuses identity": "ERROR", "timeout after the bridge joined": "TIMEOUT", "epoch zero": `{"member_id":"mem_00000000000000000000000004","authority_epoch":0,"native_subject":"` + testSessionID + `"}`, "epoch as a string": `{"member_id":"mem_00000000000000000000000004","authority_epoch":"1","native_subject":"` + testSessionID + `"}`, "epoch negative": `{"member_id":"mem_00000000000000000000000004","authority_epoch":-3,"native_subject":"` + testSessionID + `"}`} {
		t.Run(name, func(t *testing.T) {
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
    else if (frame.method === "bridge.identity") output(` + identityFrame(identity) + `);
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
const sessionID = "` + testSessionID + `";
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
				OK *struct {
					MemberID      string `json:"member_id"`
					NativeSubject string `json:"native_subject"`
				} `json:"ok"`
				Raw   map[string]json.RawMessage `json:"-"`
				Error string                     `json:"error"`
			}
			if err := json.Unmarshal(output, &result); err != nil {
				t.Fatalf("output=%s", output)
			}
			if name == "real bridge reply" {
				// What attach returns to the manager is exactly the two declared keys.
				var keys struct {
					OK map[string]json.RawMessage `json:"ok"`
				}
				if json.Unmarshal(output, &keys) != nil || len(keys.OK) != 2 {
					t.Fatalf("attach must return exactly member_id and native_subject: %s", output)
				}
				if result.OK == nil || result.OK.MemberID != "mem_00000000000000000000000004" || result.OK.NativeSubject != testSessionID || false {
					t.Fatalf("the plugin refused the bridge's real identity reply: %s", output)
				}
			} else {
				// A definite failure is a typed reply, never a thrown error and never an accepted identity.
				var typed struct {
					OK struct {
						MemberID string `json:"member_id"`
						Error    struct {
							Code string `json:"code"`
						} `json:"error"`
					} `json:"ok"`
				}
				want := map[string]string{"legacy two-field reply": "identity_mismatch", "bridge refuses identity": "connect_failed", "timeout after the bridge joined": "connect_failed", "epoch zero": "identity_mismatch", "epoch as a string": "identity_mismatch", "epoch negative": "identity_mismatch"}[name]
				if json.Unmarshal(output, &typed) != nil || result.Error != "" || typed.OK.MemberID != "" || typed.OK.Error.Code != want {
					t.Fatalf("want a typed %s reply, got %s", want, output)
				}
			}
		})
	}
}

func identityFrame(identity string) string {
	if identity == "TIMEOUT" {
		// The bridge is up and joined (it answered hello); its identity request then times out. That is deliberately a
		// definite connect_failed: the failed start stays visible and the owner removes it.
		return `{ version: 1, kind: "response", id: frame.id, error: { code: "request_timeout", message: "the bridge request timed out" } }`
	}
	if identity == "ERROR" {
		return `{ version: 1, kind: "response", id: frame.id, error: { code: "request_failed", message: "bridge could not connect" } }`
	}
	return `{ version: 1, kind: "response", id: frame.id, payload: ` + identity + ` }`
}
