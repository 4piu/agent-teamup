package opencodebootstrap

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// wakeFakeConnector stands in for `teamup connector opencode bridge`. After
// the join it pushes the wake-ups named by TEAMUP_TEST_WAKES; it answers the
// remaining private methods the plugin may call and fails anything else.
const wakeFakeConnector = `#!/usr/bin/env node
const fs = require("node:fs");
let buffer = "";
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
    else if (frame.method === "bridge.ping") reply(frame.id, { ok: true, chat_enabled: true });
    else if (frame.method === "chat.onboard") reply(frame.id, { attached: true, hint: "onboard hint", attachment: { member_id: "mem_open", authority_epoch: 1 } });
    else if (frame.method === "chat.instruction_updates") reply(frame.id, { changed: false });
    else if (frame.method === "chat.join") {
      reply(frame.id, { outcome: "joined_ready", member_id: "mem_open", authority_epoch: 1, enrollment_revision: 1, replayed: false, access: "push", presence_scope: "extension_instance" });
      setTimeout(() => { for (const wake of JSON.parse(process.env.TEAMUP_TEST_WAKES)) output({ version: 1, kind: "event", method: "mailbox.wake", payload: wake }); }, 25);
    }
    else if (frame.method === "chat.status") reply(frame.id, "Teamup status <rendered> & \"verbatim\"");
    else if (frame.method === "chat.inbox") reply(frame.id, "Teamup inbox: 1 unread [msg_one]");
    else if (frame.method === "chat.send") reply(frame.id, { message_id: "msg_sent" });
    else if (frame.method === "session.signal") reply(frame.id, { recorded: true });
    else if (frame.method === "session.runtime") reply(frame.id, { recorded: true });
    else output({ version: 1, kind: "response", id: frame.id, error: { code: "request_failed", message: "unexpected fixture method" } });
  }
});
`

const wakeDriver = `import { pathToFileURL } from "node:url";
const sessionID = "ses_0123456789abcdefghijklmnop";
const plugin = (await import(pathToFileURL(process.env.TEAMUP_TEST_PLUGIN).href)).default;
const tools = new Map();
const nativeCalls = [];
const nativeEvents = [];
let releaseEvent;
const ctx = {
  location: { directory: process.env.TEAMUP_TEST_ROOT, project: { canonical: process.env.TEAMUP_TEST_ROOT } },
  session: {
    get: async ({ sessionID: id }) => ({ id, location: { directory: process.env.TEAMUP_TEST_ROOT } }),
    hook: async () => ({ dispose: async () => {} }),
    prompt: async (input) => {
      nativeCalls.push(input);
      if (process.env.TEAMUP_TEST_NATIVE_FAILS === "yes") throw new Error("native prompt rejected");
      return { id: "msg_native", sessionID: input.sessionID, type: "user", delivery: input.delivery };
    },
  },
  event: { subscribe: ({ signal }) => ({ async *[Symbol.asyncIterator]() { for (;;) { if (nativeEvents.length) { yield nativeEvents.shift(); continue; } await new Promise((resolve) => { releaseEvent = resolve; signal.addEventListener("abort", resolve, { once: true }); }); if (signal.aborted) return; } } }) },
  tool: { transform: async (callback) => { callback({ namespace: () => {}, add: (definition) => tools.set(definition.name, definition) }); return { dispose: async () => {} }; } },
};
const unload = await plugin.setup(ctx);
const emit = (event) => { nativeEvents.push(event); if (releaseEvent) { const release = releaseEvent; releaseEvent = undefined; release(); } };
const call = async (name, args = {}) => (await tools.get(name).execute(args, { sessionID, signal: new AbortController().signal })).content;
const joined = JSON.parse(await call("join", { idempotency_key: "join-1" }));
if (process.env.TEAMUP_TEST_IDLE === "yes") emit({ type: "session.execution.succeeded", data: { sessionID } });
const want = Number(process.env.TEAMUP_TEST_EXPECTED_CALLS);
const deadline = Date.now() + 3000;
while (nativeCalls.length < want && Date.now() < deadline) await new Promise((resolve) => setTimeout(resolve, 10));
// Let any unexpected extra submission or stop land before observing.
await new Promise((resolve) => setTimeout(resolve, 100));
let status, inbox, sent, toolError = "";
try {
  status = await call("status");
  inbox = await call("inbox", {});
  sent = await call("send", { idempotency_key: "s1", channel_id: "chn_global", recipient_member_ids: ["mem_peer"], text: "hi" });
} catch (error) { toolError = error.message; }
await unload();
const schemas = Object.fromEntries([...tools].map(([name, definition]) => [name, definition.input]));
process.stdout.write(JSON.stringify({ joined: joined.outcome, nativeCalls, status, inbox, sent, toolError, schemas }));
`

type wakeFixtureResult struct {
	Joined      string           `json:"joined"`
	NativeCalls []map[string]any `json:"nativeCalls"`
	Status      string           `json:"status"`
	Inbox       string           `json:"inbox"`
	Sent        string           `json:"sent"`
	ToolError   string           `json:"toolError"`
	Schemas     map[string]any   `json:"schemas"`
	Methods     []string
	Hellos      int
}

func runWakeFixture(t *testing.T, wakes string, expectedCalls int, env ...string) wakeFixtureResult {
	return runWakeSourceFixture(t, wakeFakeConnector, wakeDriver, wakes, expectedCalls, env...)
}

// The managed host still uses the predecessor wake route until P6-3. These
// fixtures deliberately attach through its managed RPC rather than own join.
func managedWakeSources(connector, driver string) (string, string) {
	connector = strings.Replace(connector, `else if (frame.method === "chat.join") {`, `else if (frame.method === "bridge.identity") {`, 1)
	connector = strings.Replace(connector, `reply(frame.id, { outcome: "joined_ready", member_id: "mem_open", authority_epoch: 1, enrollment_revision: 1, replayed: false, access: "push", presence_scope: "extension_instance" });`, `reply(frame.id, { member_id: "mem_open", authority_epoch: 1, native_subject: "ses_0123456789abcdefghijklmnop" });`, 1)
	driver = strings.Replace(driver, `let releaseEvent;`, `let releaseEvent, rpc;`, 1)
	driver = strings.Replace(driver, `  event: { subscribe:`, `  rpc: { register: async (_, handlers) => { rpc = handlers; return {dispose:async()=>{}}; } },
  event: { subscribe:`, 1)
	driver = strings.Replace(driver, `const joined = JSON.parse(await call("join", { idempotency_key: "join-1" }));`, `
const managed = { subject_namespace: "opencode", subject_value: sessionID, session_handle: "test-handle", owner: { control_mode: "managed", service_id: "manager", enablement_revision: 1, binding_id: "binding", acquisition_id: "acquisition", revision: 1 } };
const identity = await rpc.attach({session_id:sessionID,managed_context:managed});
if(identity.native_subject!==sessionID) throw Error("managed attachment failed");
const joined = {outcome:"managed_attached"};`, 1)
	return connector, driver
}

func runManagedWakeFixture(t *testing.T, wakes string, expectedCalls int, env ...string) wakeFixtureResult {
	t.Helper()
	connector, driver := managedWakeSources(wakeFakeConnector, wakeDriver)
	return runWakeSourceFixture(t, connector, driver, wakes, expectedCalls, append(env, "TEAMUP_OPENCODE_MANAGED=1")...)
}

func runWakeSourceFixture(t *testing.T, connectorSource, driverSource, wakes string, expectedCalls int, env ...string) wakeFixtureResult {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	frames := filepath.Join(root, "frames.ndjson")
	fakeTeamup := filepath.Join(root, "teamup")
	if err := os.WriteFile(fakeTeamup, []byte(connectorSource), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := renderPluginBody(fakeTeamup, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	plugin, driver := filepath.Join(root, "teamup.mjs"), filepath.Join(root, "driver.mjs")
	if err := os.WriteFile(plugin, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(driver, []byte(driverSource), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, driver)
	command.Dir = root
	command.Env = append(os.Environ(), append([]string{"TEAMUP_TEST_ROOT=" + root, "TEAMUP_TEST_PLUGIN=" + plugin, "TEAMUP_TEST_FRAMES=" + frames,
		"TEAMUP_TEST_WAKES=" + wakes, "TEAMUP_TEST_EXPECTED_CALLS=" + strconv.Itoa(expectedCalls)}, env...)...)
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("generated wake fixture: %v\n%s\n%s", err, output, stderr.String())
	}
	var result wakeFixtureResult
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode wake fixture: %v\n%s", err, output)
	}
	data, err := os.ReadFile(frames)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var frame struct {
			Kind   string `json:"kind"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Kind == "request" {
			result.Methods = append(result.Methods, frame.Method)
		}
		if frame.Kind == "hello" {
			result.Hellos++
		}
	}
	return result
}

// A wake-up becomes exactly one native prompt carrying only the unread
// summary: priority steers, normal queues, both resume. The plugin reports
// nothing back to Teamup and keeps no native message identity.
func TestGeneratedManagedPluginRoutesWakesBySteerAndQueue(t *testing.T) {
	const normal, priority = "Teamup: 1 unread message from Alice. Read your inbox.", "Teamup: 1 unread priority message from Bob. Read your inbox."
	wakes, _ := json.Marshal([]map[string]string{{"prompt": normal, "content": "private normal body [msg_normal]", "kind": "normal"}, {"prompt": priority, "content": "private priority body [msg_priority]", "kind": "priority"}})
	result := runManagedWakeFixture(t, string(wakes), 2, "TEAMUP_TEST_IDLE=yes")
	if result.Joined != "managed_attached" || len(result.NativeCalls) != 2 || result.Hellos != 1 {
		t.Fatalf("wake fixture = %+v", result)
	}
	for index, want := range []struct{ text, delivery string }{{normal, "queue"}, {priority, "steer"}} {
		call := result.NativeCalls[index]
		if len(call) != 4 || call["sessionID"] != "ses_0123456789abcdefghijklmnop" || call["text"] != want.text || call["delivery"] != want.delivery || call["resume"] != true {
			t.Fatalf("native call %d = %#v", index, call)
		}
	}
	for _, method := range result.Methods {
		switch method {
		case "bridge.identity", "chat.status", "chat.inbox", "chat.send", "chat.onboard", "chat.instruction_updates", "bridge.ping", "session.signal", "session.runtime":
		default:
			t.Fatalf("plugin sent private method %q; a wake-up reports nothing back", method)
		}
	}
	// Rendered text is presented verbatim; a structured result is JSON.
	if result.Status != "Teamup status <rendered> & \"verbatim\"" || result.Inbox != "Teamup inbox: 1 unread [msg_one]" || result.Sent != `{"message_id":"msg_sent"}` {
		t.Fatalf("tool results: status=%q inbox=%q sent=%q error=%q", result.Status, result.Inbox, result.Sent, result.ToolError)
	}
}

// A failed native submission is not retried and does not stop the bridge.
func TestGeneratedManagedPluginNeverRetriesAFailedWake(t *testing.T) {
	wakes, _ := json.Marshal([]map[string]string{{"prompt": "Teamup: 1 unread message.", "kind": "normal"}})
	result := runManagedWakeFixture(t, string(wakes), 1, "TEAMUP_TEST_NATIVE_FAILS=yes")
	if len(result.NativeCalls) != 1 || result.ToolError != "" || result.Status == "" || result.Hellos != 1 {
		t.Fatalf("failed wake: calls=%d toolError=%q status=%q", len(result.NativeCalls), result.ToolError, result.Status)
	}
}

// A malformed wake-up stops the bridge without any native submission; the
// next tool call starts a fresh one.
func TestGeneratedManagedPluginRejectsAMalformedWake(t *testing.T) {
	for name, wake := range map[string]string{
		"unknown kind":  `[{"prompt":"Teamup: 1 unread message.","kind":"interrupt"}]`,
		"empty prompt":  `[{"prompt":"","kind":"normal"}]`,
		"extra field":   `[{"prompt":"Teamup: 1 unread message.","kind":"normal","input_id":"inp_x"}]`,
		"missing kind":  `[{"prompt":"Teamup: 1 unread message."}]`,
		"not an object": `["Teamup: 1 unread message."]`,
	} {
		t.Run(name, func(t *testing.T) {
			result := runManagedWakeFixture(t, wake, 0)
			if len(result.NativeCalls) != 0 || result.Hellos != 2 || result.ToolError != "" {
				t.Fatalf("malformed wake: calls=%v hellos=%d toolError=%q", result.NativeCalls, result.Hellos, result.ToolError)
			}
		})
	}
}

func TestP4dOwnPluginRejectsLegacyWake(t *testing.T) {
	for _, method := range []string{"mailbox.wake", "room.instructions.changed"} {
		t.Run(method, func(t *testing.T) {
			connector := strings.Replace(wakeFakeConnector, `method: "mailbox.wake"`, `method: "`+method+`"`, 1)
			payload := `[{"prompt":"legacy summary","kind":"normal"}]`
			if method == "room.instructions.changed" {
				payload = `[{"prompt":"legacy policy"}]`
			}
			result := runWakeSourceFixture(t, connector, wakeDriver, payload, 0, "TEAMUP_TEST_IDLE=yes")
			if len(result.NativeCalls) != 0 || result.Hellos != 2 || result.ToolError != "" {
				t.Fatalf("own session accepted %s: calls=%v hellos=%d error=%s", method, result.NativeCalls, result.Hellos, result.ToolError)
			}
		})
	}
}

// The model-facing schemas are the mailbox surface: forward-only inbox,
// message by ID, acknowledgment of explicit IDs, cursor-paged snapshot and
// instructions, bounded recipients.
func TestGeneratedPluginExposesTheMailboxToolSurface(t *testing.T) {
	result := runWakeFixture(t, `[]`, 0)
	property := func(tool string, path ...string) any {
		var value any = result.Schemas[tool]
		for _, key := range path {
			object, _ := value.(map[string]any)
			value = object[key]
		}
		return value
	}
	keys := func(tool string) string {
		properties, _ := property(tool, "properties").(map[string]any)
		names := make([]string, 0, len(properties))
		for name := range properties {
			names = append(names, name)
		}
		sort.Strings(names)
		return strings.Join(names, ",")
	}
	for tool, want := range map[string]string{
		"inbox": "after_sequence,channel_id,limit", "message": "id", "acknowledge": "ids", "room_snapshot": "cursor",
		"read_instructions": "after_channel_id,channel_id,revision,room", "status": "",
		"history": "after_sequence,at_or_before_sequence,channel_id,limit,priority,query,recipient_member_id,reply_to_message_id,sender_member_id",
		"send":    "acknowledge_ids,attachment_paths,channel_id,format,idempotency_key,mentions,priority,question_batch,recipient_member_ids,reply_by,reply_to_message_id,reply_within_ms,text", "join": "idempotency_key,session_id",
		"leave":                   "idempotency_key",
		"create_channel":          "description,idempotency_key,name",
		"update_channel":          "channel_id,description,expected_revision,name",
		"set_instruction":         "channel_id,expected_revision,text",
		"set_room_instructions":   "expected_revision,text",
		"set_channel_agents":      "channel_id,expected_revision,member_ids",
		"archive_channel":         "channel_id,expected_revision",
		"worker_conversation":     "binding_id,cursor,item_id,limit,turn_key,view",
		"worker_message":          "action,binding_id,idempotency_key,text,turn_id",
		"worker_add":              "description,display_name,harness_id,idempotency_key,model,native_conversation_id,profile_id,reasoning_effort",
		"worker_remove":           "binding_id,confirm,confirm_upgrade,conversation,expected_revision,idempotency_key",
		"worker_clear":            "binding_id,expected_revision,idempotency_key",
		"worker_compact":          "binding_id,expected_revision,idempotency_key",
		"react_add":               "emoji,idempotency_key,message_id",
		"react_remove":            "emoji,idempotency_key,message_id",
		"reactions":               "cursor,emoji,message_id",
		"question_batch_submit":   "answers,idempotency_key,message_id",
		"question_batch_withdraw": "idempotency_key,message_id",
		"question_batches":        "after_sequence,limit,state",
	} {
		if got := keys(tool); got != want {
			t.Errorf("%s properties = %s, want %s", tool, got, want)
		}
		if property(tool, "additionalProperties") != false {
			t.Errorf("%s accepts unknown properties", tool)
		}
	}
	sendSchema, _ := json.Marshal(result.Schemas["send"])
	if !strings.Contains(string(sendSchema), `"reply_by":{"type":["string","null"]}`) || !strings.Contains(string(sendSchema), `"reply_within_ms":{"minimum":1,"type":["integer","null"]}`) || property("send", "properties", "reply_within_ms", "minimum") != float64(1) {
		t.Fatal("send reply deadline schema is not string/positive integer")
	}
	if len(result.Schemas) != 28 {
		t.Errorf("tools = %d, want 28", len(result.Schemas))
	}
	if property("set_instruction", "properties", "expected_revision", "minimum") != float64(0) || property("archive_channel", "properties", "expected_revision", "minimum") != float64(1) || property("set_channel_agents", "properties", "member_ids", "minItems") != nil {
		t.Fatal("room administration must allow absent instructions and empty cohorts, with positive channel revisions")
	}
	if property("acknowledge", "properties", "ids", "minItems") != float64(1) || property("acknowledge", "properties", "ids", "maxItems") != float64(100) ||
		property("send", "properties", "recipient_member_ids", "maxItems") != float64(128) ||
		strings.Join(anyStrings(property("room_snapshot", "properties", "cursor", "required")), ",") != "kind,after_id,through_sequence" ||
		strings.Join(anyStrings(property("message", "required")), ",") != "id" {
		t.Fatalf("mailbox schema bounds = %#v", result.Schemas)
	}
}

func anyStrings(value any) []string {
	values, _ := value.([]any)
	out := make([]string, 0, len(values))
	for _, value := range values {
		text, _ := value.(string)
		out = append(out, text)
	}
	return out
}
