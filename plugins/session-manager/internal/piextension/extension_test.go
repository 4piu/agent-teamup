package piextension

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMaterializeExactIdempotentSource(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	first, err := Materialize(directory)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Materialize(directory)
	if err != nil || first != second || filepath.Base(first) != Filename {
		t.Fatalf("first=%q second=%q err=%v", first, second, err)
	}
	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"getSessionId()", "connector\", \"pi\", \"hold", "pi/start-wake", "pi/follow-up", "pi/steer-queued", "session_shutdown"} {
		if !strings.Contains(string(data), required) {
			t.Fatalf("embedded extension omits %q", required)
		}
	}
	if SourceSHA256() == "" {
		t.Fatal("extension digest is empty")
	}
	if err = os.WriteFile(first, []byte("drift"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = Materialize(directory); err == nil {
		t.Fatal("drifted extension was silently replaced")
	}
}

func TestMaterializedMailboxToolsAndReplyTargets(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Pi extension fixture")
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun is required to run the embedded Pi TypeScript fixture")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	extension, err := Materialize(root)
	if err != nil {
		t.Fatal(err)
	}
	// Only the harness registration API and schema builder are stubbed. The
	// embedded extension's connection, framing and tool forwarding run unchanged.
	modules := map[string]string{
		"pi-ai": `const optional = Symbol("optional");
export const Type = {
  Boolean: (options = {}) => ({ type: "boolean", ...options }),
  String: (options = {}) => ({ type: "string", ...options }),
  Integer: (options = {}) => ({ type: "integer", ...options }),
  Literal: (value) => ({ const: value }),
  Union: (values) => ({ anyOf: values }),
  Array: (items, options = {}) => ({ type: "array", items, ...options }),
  Optional: (value) => ({ ...value, [optional]: true }),
  Object: (properties, options = {}) => ({ type: "object", properties, required: Object.keys(properties).filter(key => !properties[key][optional]), ...options }),
};`,
		"pi-coding-agent": `export const defineTool = tool => tool;`,
	}
	for name, source := range modules {
		directory := filepath.Join(root, "node_modules", "@earendil-works", name)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "package.json"), []byte(`{"type":"module","exports":"./index.js"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "index.js"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fake := filepath.Join(root, "teamup-fixture")
	bridge := "#!" + node + `
const readline = require("node:readline");
const fs = require("node:fs");
const sessionID = process.argv[6];
const pendingTools = [];
let wakeResponses = 0;
const respond = frame => {
  const result = frame.method === "message" ? '[msg_full] Sender → you\n"whole" content <&>\n[oversized]' : frame.input;
  process.stdout.write(JSON.stringify({ kind: "tool_response", id: frame.id, result }) + "\n");
};
process.stdout.write(JSON.stringify({ kind: "ready", member_id: "mem_pi", native_subject: sessionID }) + "\n");
readline.createInterface({ input: process.stdin }).on("line", line => {
  const frame = JSON.parse(line);
	if (frame.kind === "hello") {
	  fs.appendFileSync(process.env.TEAMUP_TEST_HELLOS, JSON.stringify(frame)+"\n");
	  process.stdout.write(JSON.stringify({kind:"membership",child_generation:frame.child_generation,pinned_member:frame.pinned_member??{member_id:"mem_00000000000000000000000000",authority_epoch:3}})+"\n");
	}
  else if (frame.kind === "tool_request") {
    // A response is a positive barrier that all three native callbacks have
    // replied; shutting down after it cannot race the fixture's log writes.
    if (wakeResponses === 3) respond(frame);
    else pendingTools.push(frame);
  }
  else if (frame.kind === "delivery_enable") {
    for (const [index, method] of ["pi/start-wake", "pi/follow-up", "pi/steer-queued"].entries()) {
      process.stdout.write(JSON.stringify({kind:"delivery_request",id:index+1,input_id:"inp_wake_"+index,method,text:"Teamup: "+(index+1)+" unread messages. Read your inbox."})+"\n");
    }
  }
  else if (frame.kind === "native_status" || frame.kind === "delivery_response") {
    fs.appendFileSync(process.env.TEAMUP_TEST_NATIVE_FRAMES, JSON.stringify(frame)+"\n");
    if (frame.kind === "delivery_response" && ++wakeResponses === 3) {
      for (const pending of pendingTools.splice(0)) respond(pending);
    }
  }
  else if (frame.kind !== "hello") process.exit(2);
});
`
	if err := os.WriteFile(fake, []byte(bridge), 0o700); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(root, "driver.mjs")
	source := `import { pathToFileURL } from "node:url";
import fs from "node:fs";
const extension = (await import(pathToFileURL(process.argv[2]))).default;
const tools = new Map();
const events = new Map();
const nativeWakes = [];
const backgroundErrors = [];
process.on("unhandledRejection", error => backgroundErrors.push(error));
let closeOperation;
let firstWakeResolve;
const firstWake = new Promise(resolve => { firstWakeResolve = resolve; });
const pi = {
  registerTool: tool => tools.set(tool.name, tool), on: (name, handler) => events.set(name, handler),
  sendUserMessage: (text, options) => {
    nativeWakes.push({text, options});
    if (process.env.TEAMUP_TEST_CLOSE_DURING_WAKE === "1" && !closeOperation) {
      closeOperation = events.get("session_shutdown")();
      firstWakeResolve();
    }
  },
};
extension(pi);
if (tools.size !== 10 || tools.has("reply") || !tools.has("join")) throw new Error("unexpected tool surface");
for (const name of ["status", "read_instructions", "room_snapshot", "history", "inbox", "message", "send", "acknowledge", "leave"]) if (!tools.has(name)) throw new Error("missing common tool " + name);
const fields = name => Object.keys(tools.get(name).parameters.properties).sort().join(",");
for (const [name, expected] of [
  ["inbox", "after_sequence,channel_id,limit"],
  ["acknowledge", "ids"],
  ["message", "id"],
  ["room_snapshot", "cursor"],
  ["read_instructions", "after_channel_id,channel_id,revision,room"],
]) {
  if (fields(name) !== expected || tools.get(name).parameters.additionalProperties !== false) throw new Error("wrong mailbox schema: " + name + " " + fields(name));
}
const cursor = tools.get("room_snapshot").parameters.properties.cursor;
if (Object.keys(cursor.properties).sort().join(",") !== "after_cohort_member_id,after_id,kind,through_sequence" || cursor.additionalProperties !== false) throw new Error("missing cohort continuation");
if (!tools.get("history").parameters.properties.at_or_before_sequence || !tools.get("history").parameters.properties.priority) throw new Error("history lost its backward cursor or priority filter");
if (tools.get("acknowledge").parameters.properties.ids.minItems !== 1 || tools.get("acknowledge").parameters.properties.ids.maxItems !== 100) throw new Error("wrong acknowledgment batch bound");
const send = tools.get("send");
if (!send.parameters.properties.reply_to_message_id || send.parameters.required.includes("reply_to_message_id")) throw new Error("optional reply target missing");
if (!JSON.stringify(send.parameters.properties.reply_by).includes('"string"') || !JSON.stringify(send.parameters.properties.reply_by).includes('"const":null') || !JSON.stringify(send.parameters.properties.reply_within_ms).includes('"minimum":1') || !JSON.stringify(send.parameters.properties.reply_within_ms).includes('"const":null') || send.parameters.required.includes("reply_by") || send.parameters.required.includes("reply_within_ms")) throw new Error("optional reply deadline fields missing");
for (const priority of [send.parameters.properties.priority, tools.get("history").parameters.properties.priority]) if (priority.type !== "string" || "enum" in priority || "anyOf" in priority) throw new Error("priority is validated locally");
if (!tools.get("inbox").description.includes("complete:true") || !send.description.includes("urgent requests") || !send.description.includes("low waits")) throw new Error("stale mailbox descriptions");
if (send.parameters.properties.recipient_member_ids.maxItems !== 128) throw new Error("send differs from the server recipient maximum");
await events.get("session_start")({}, { cwd: process.cwd(), isIdle: () => true, sessionManager: { getSessionId: () => "123e4567-e89b-12d3-a456-426614174000" } });
if (process.env.TEAMUP_TEST_CLOSE_DURING_WAKE === "1") {
  // The first callback closes the attachment synchronously. Later callbacks
  // are already queued, but must neither enter native nor write to its child.
  await firstWake;
  await closeOperation;
  // Yield one event-loop boundary so rejected background callbacks are
  // observed, rather than hiding them behind process.exit.
  await new Promise(resolve => setImmediate(resolve));
  if (backgroundErrors.length) throw new Error("retired callback failed: " + backgroundErrors.join("; "));
  if (nativeWakes.length !== 1) throw new Error("retired attachment submitted another wake");
  process.stdout.write("retired wake callbacks joined");
  process.exit(0);
}
try {
  for (const target of ["", "msg_parent"]) {
    const result = await send.execute("call-" + target, { idempotency_key: "send-" + target, channel_id: "chn_global", recipient_member_ids: ["mem_peer"], text: "hello", ...(target ? { reply_to_message_id: target } : {}) });
    if ((result.details.reply_to_message_id ?? "") !== target) throw new Error("reply target not forwarded");
  }
  // Only the harness API is stubbed: the shipped connection and tool path
  // must preserve every new continuation and the explicit acknowledgment IDs.
  for (const [name, input] of [
    ["inbox", { after_sequence: 42, channel_id: "chn_work", limit: 3 }],
    ["acknowledge", { ids: ["msg_handled", "ntc_handled"] }],
    ["read_instructions", { channel_id: "chn_work", revision: 7 }],
    ["read_instructions", { after_channel_id: "chn_work" }],
    ["read_instructions", { room: true }],
    ["room_snapshot", { cursor: { kind: "channel", after_id: "chn_work", through_sequence: 42, after_cohort_member_id: "mem_peer" } }],
  ]) {
    const result = await tools.get(name).execute("call-" + name, input);
    if (JSON.stringify(result.details) !== JSON.stringify(input) || result.content.length !== 1 || result.content[0].text !== JSON.stringify(input)) throw new Error("mailbox request was changed: " + name);
  }
  const whole = await tools.get("message").execute("full-read", { id: "msg_full" });
  const expected = '[msg_full] Sender → you\n"whole" content <&>\n[oversized]';
  if (whole.content.length !== 1 || whole.content[0].type !== "text" || whole.content[0].text !== expected || whole.details !== expected) throw new Error("rendered text was JSON quoted, duplicated or truncated");
  await events.get("agent_start")();
  await events.get("agent_end")();
} finally { await events.get("session_shutdown")(); }
// The same extension owner survives session shutdown/start and A -> B -> A.
const start = id => events.get("session_start")({}, {cwd:process.cwd(),isIdle:()=>true,sessionManager:{getSessionId:()=>id}});
const a="123e4567-e89b-12d3-a456-426614174000", b="123e4567-e89b-12d3-a456-426614174004";
await start(b); await tools.get("status").execute("status-b",{}); await events.get("session_shutdown")();
await start(a); await tools.get("status").execute("status-a",{}); await events.get("session_shutdown")();
const hellos=fs.readFileSync(process.env.TEAMUP_TEST_HELLOS,"utf8").trim().split("\n").map(JSON.parse);
if(hellos.length!==3 || hellos[0].pinned_member!==undefined || hellos[1].pinned_member!==undefined ||
   hellos[2].pinned_member.member_id!=="mem_00000000000000000000000000" || hellos[2].pinned_member.authority_epoch!==3 ||
   hellos[2].child_generation!==2) throw new Error("Pi host lost pin across replacement or subject switch: "+JSON.stringify(hellos));
if (nativeWakes.length !== 9) throw new Error("wake not submitted exactly once per native request: "+JSON.stringify(nativeWakes));
for (const [index, wake] of nativeWakes.entries()) {
  if (wake.text !== "Teamup: "+(index%3+1)+" unread messages. Read your inbox." ||
      wake.options.deliverAs !== (index%3 === 2 ? "steer" : "followUp") || wake.options.expandPromptTemplates !== false) throw new Error("wrong content-free wake submission: "+JSON.stringify(wake));
}
const frames=fs.readFileSync(process.env.TEAMUP_TEST_NATIVE_FRAMES,"utf8").trim().split("\n").map(JSON.parse);
const states=frames.filter(frame=>frame.kind==="native_status");
if (states.map(frame=>frame.status).join(",") !== "idle,busy,idle,idle,idle" || states.some(frame=>!Number.isFinite(Date.parse(frame.observed_at)))) throw new Error("native activity not published: "+JSON.stringify(states));
const responses=frames.filter(frame=>frame.kind==="delivery_response");
if (responses.length!==9 || responses.some(frame=>frame.outcome!=="succeeded" || frame.code!=="native_message_queued")) throw new Error("missing native stream responses: "+JSON.stringify(responses));
process.stdout.write("forwarded both targets");
`
	if err := os.WriteFile(driver, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, closeDuringWake := range []bool{false, true} {
		command := exec.CommandContext(ctx, bun, driver, extension)
		command.Dir = root
		command.Env = append(os.Environ(), "TEAMUP_PI_TEAMUP_BINARY="+fake, "TEAMUP_TEST_HELLOS="+filepath.Join(root, "hellos.jsonl"), "TEAMUP_TEST_NATIVE_FRAMES="+filepath.Join(root, "native.jsonl"))
		want := "forwarded both targets"
		if closeDuringWake {
			command.Env = append(command.Env, "TEAMUP_TEST_CLOSE_DURING_WAKE=1")
			want = "retired wake callbacks joined"
		}
		if output, err := command.CombinedOutput(); err != nil || !strings.Contains(string(output), want) {
			t.Fatalf("Pi fixture (close during wake=%t): %v\n%s", closeDuringWake, err, output)
		}
	}
}

func TestMaterializeRejectsUnsafeDirectory(t *testing.T) {
	if _, err := Materialize("relative"); err == nil {
		t.Fatal("relative extension directory was accepted")
	}
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Materialize(directory); err == nil {
		t.Fatal("non-private extension directory was accepted")
	}
}

// The server owns the set of priorities: the extension's tool schemas carry
// no literal union for it.
func TestExtensionSchemaDoesNotValidatePriority(t *testing.T) {
	if bytes.Contains(source, []byte(`Type.Literal("urgent")`)) || bytes.Count(source, []byte(`priority: Type.Optional(Type.String())`)) != 2 {
		t.Fatal("the Pi extension validates priority locally")
	}
}
