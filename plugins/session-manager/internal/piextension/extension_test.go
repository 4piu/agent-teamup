package piextension

import (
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
	for _, required := range []string{"getSessionId()", "connector\", \"pi\", \"hold", "pi/follow-up", "pi/steer-queued", "session_shutdown"} {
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

func TestMaterializedToolsForwardOptionalReplyTarget(t *testing.T) {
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
process.stdout.write(JSON.stringify({ kind: "ready", member_id: "mem_pi", native_subject: sessionID }) + "\n");
readline.createInterface({ input: process.stdin }).on("line", line => {
  const frame = JSON.parse(line);
	if (frame.kind === "hello") {
	  fs.appendFileSync(process.env.TEAMUP_TEST_HELLOS, JSON.stringify(frame)+"\n");
	  process.stdout.write(JSON.stringify({kind:"membership",child_generation:frame.child_generation,pinned_member:frame.pinned_member??{member_id:"mem_00000000000000000000000000",authority_epoch:3}})+"\n");
	}
  else if (frame.kind === "tool_request") process.stdout.write(JSON.stringify({ kind: "tool_response", id: frame.id, result: frame.input }) + "\n");
  else if (frame.kind !== "delivery_enable" && frame.kind !== "hello") process.exit(2);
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
const pi = { registerTool: tool => tools.set(tool.name, tool), on: (name, handler) => events.set(name, handler) };
extension(pi);
if (tools.size !== 9 || tools.has("reply") || !tools.has("join")) throw new Error("unexpected tool surface");
for (const name of ["status", "room_snapshot", "history", "inbox", "send", "acknowledge", "leave"]) if (!tools.has(name)) throw new Error("missing common tool " + name);
const send = tools.get("send");
if (!send.parameters.properties.reply_to_message_id || send.parameters.required.includes("reply_to_message_id")) throw new Error("optional reply target missing");
await events.get("session_start")({}, { cwd: process.cwd(), sessionManager: { getSessionId: () => "123e4567-e89b-12d3-a456-426614174000" } });
try {
  for (const target of ["", "msg_parent"]) {
    const result = await send.execute("call-" + target, { idempotency_key: "send-" + target, channel_id: "chn_global", recipient_member_ids: ["mem_peer"], text: "hello", ...(target ? { reply_to_message_id: target } : {}) });
    if ((result.details.reply_to_message_id ?? "") !== target) throw new Error("reply target not forwarded");
  }
} finally { await events.get("session_shutdown")(); }
// The same extension owner survives session shutdown/start and A -> B -> A.
const start = id => events.get("session_start")({}, {cwd:process.cwd(),sessionManager:{getSessionId:()=>id}});
const a="123e4567-e89b-12d3-a456-426614174000", b="123e4567-e89b-12d3-a456-426614174004";
await start(b); await tools.get("status").execute("status-b",{}); await events.get("session_shutdown")();
await start(a); await tools.get("status").execute("status-a",{}); await events.get("session_shutdown")();
const hellos=fs.readFileSync(process.env.TEAMUP_TEST_HELLOS,"utf8").trim().split("\n").map(JSON.parse);
if(hellos.length!==3 || hellos[0].pinned_member!==undefined || hellos[1].pinned_member!==undefined ||
   hellos[2].pinned_member.member_id!=="mem_00000000000000000000000000" || hellos[2].pinned_member.authority_epoch!==3 ||
   hellos[2].child_generation!==2) throw new Error("Pi host lost pin across replacement or subject switch: "+JSON.stringify(hellos));
process.stdout.write("forwarded both targets");
`
	if err := os.WriteFile(driver, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, bun, driver, extension)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_PI_TEAMUP_BINARY="+fake, "TEAMUP_TEST_HELLOS="+filepath.Join(root, "hellos.jsonl"))
	if output, err := command.CombinedOutput(); err != nil || !strings.Contains(string(output), "forwarded both targets") {
		t.Fatalf("Pi fixture: %v\n%s", err, output)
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
