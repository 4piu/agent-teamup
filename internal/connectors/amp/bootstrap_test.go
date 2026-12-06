package amp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestBootstrapInstallIdempotentAndUninstall(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	executable := filepath.Join(root, "teamup")
	plan, err := PlanBootstrap(root, executable, "prj_00000000000000000000000000")
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	if err = ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	if InspectBootstrap(root) != InstallInstalled {
		t.Fatal("installed plugin was not recognized")
	}
	installed, err := os.ReadFile(plan.Changes[0].Path)
	escaped, _ := json.Marshal(executable)
	if err != nil || !bytes.Contains(installed, escaped) || !bytes.Contains(installed, []byte("appendUserMessage")) {
		t.Fatalf("installed plugin incomplete: %v", err)
	}
	again, err := PlanBootstrap(root, executable, "prj_00000000000000000000000000")
	if err != nil || !bytes.Equal(again.Changes[0].Before, again.Changes[0].After) {
		t.Fatalf("idempotent plan=%+v err=%v", again, err)
	}
	remove, err := PlanUnbootstrap(root)
	if err != nil || !remove.Changes[0].Remove {
		t.Fatalf("remove=%+v err=%v", remove, err)
	}
	if err = ApplyBootstrap(root, remove); err != nil {
		t.Fatal(err)
	}
	if InspectBootstrap(root) != InstallNotInstalled {
		t.Fatal("uninstalled plugin remains")
	}
}

func TestBootstrapRejectsForeignAndStaleFiles(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, ".amp", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
	if err := os.WriteFile(target, []byte("foreign"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(root, filepath.Join(root, "teamup"), "prj_00000000000000000000000000"); err == nil {
		t.Fatal("foreign plugin was replaceable")
	}
	if _, err := PlanUnbootstrap(root); err == nil {
		t.Fatal("foreign plugin was removable")
	}
}

func TestRunHoldRejectsInvalidThreadBeforeAttachment(t *testing.T) {
	if err := RunHold(context.Background(), bytes.NewReader(nil), &bytes.Buffer{}, "not-a-thread", "prj_00000000000000000000000000"); err == nil {
		t.Fatal("invalid Amp thread was accepted")
	}
}

func TestPinnedThreadIdentity(t *testing.T) {
	if !ValidThreadID("T-f9941a55-3765-421e-972f-05dc1138c3a3") || ValidThreadID("f9941a55-3765-421e-972f-05dc1138c3a3") {
		t.Fatal("Amp thread validation drifted")
	}
}

func TestGeneratedPluginRootToolsAndQueuedSteer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the generated Amp plugin fixture")
	}
	root := filepath.Clean(t.TempDir())
	fake := filepath.Join(root, "teamup-fixture")
	script := `#!/bin/sh
set -eu
test "$1" = connector
test "$2" = amp
test "$3" = hold
test "$4" = --thread-id
thread_id="$5"
test "$6" = --expected-room-id
test "$7" = prj_00000000000000000000000000
printf '{"kind":"ready","native_subject":"%s"}\n' "$thread_id"
while IFS= read -r frame; do
  case "$frame" in
    *'"kind":"hello"'*) ;;
    *'"kind":"delivery_enable"'*)
	  printf '{"kind":"delivery_request","id":40,"method":"amp/append-message","input_id":"inp_append","text":"append fixture"}\n'
      printf '{"kind":"delivery_request","id":41,"method":"amp/steer-queued","input_id":"inp_fixture","text":"steer fixture"}\n'
      printf '{"kind":"delivery_request","id":42,"method":"amp/append-message","input_id":"inp_append","text":"append fixture"}\n'
      ;;
    *'"kind":"delivery_response"'*) ;;
    *'"kind":"tool_request"'*)
      printf '%s\n' "$frame" >> "$TEAMUP_TEST_TOOL_FRAMES"
      id=$(printf '%s' "$frame" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      case "$frame" in
        *'"method":"inbox"'*) printf '{"kind":"tool_response","id":%s,"result":"Members: Owner = mem_owner\\n[msg_a] \\"hi\\""}\n' "$id" ;;
        *) printf '{"kind":"tool_response","id":%s,"result":{"attached":true,"native_subject":"%s"}}\n' "$id" "$thread_id" ;;
      esac
      ;;
    *) exit 9 ;;
  esac
done
`
	if err = os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, fake, "prj_00000000000000000000000000")
	if err != nil || ApplyBootstrap(root, plan) != nil {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	runner := filepath.Join(root, "runner.mjs")
	runnerSource := `
import { pathToFileURL } from "node:url"
const plugin = await import(pathToFileURL(process.argv[2]).href)
const handlers = new Map()
const tools = new Map()
const disposers = []
const amp = {
  logger: { log() {} },
  registerTool(tool) { tools.set(tool.name, tool); return { unsubscribe() {} } },
  on(name, handler) { handlers.set(name, handler); return { unsubscribe() {} } },
  onDispose(handler) { disposers.push(handler); return { unsubscribe() {} } },
}
await plugin.default(amp)
const appended = []
const thread = {
  id: "T-f9941a55-3765-421e-972f-05dc1138c3a3",
  async parentThreadID() { return null },
  async appendUserMessage(message, options) { appended.push({ message, options }) },
}
await handlers.get("session.start")({ thread: { id: thread.id } }, { thread })
const notRoot = { id: "T-29941a55-3765-421e-972f-05dc1138c3a3", async parentThreadID() { return thread.id } }
await handlers.get("session.start")({ thread: { id: notRoot.id } }, { thread: notRoot }) // never throws
const joined = await tools.get("teamup_join").execute({ idempotency_key: "join-1" }, { thread })
if (!JSON.parse(joined).attached) throw new Error("join result was not passed through")
const status = await tools.get("teamup_status").execute({}, { thread })
const inbox = await tools.get("teamup_inbox").execute({}, { thread })
if (inbox !== "Members: Owner = mem_owner\n[msg_a] \"hi\"") throw new Error("rendered inbox text was not shown verbatim: " + inbox)
if (tools.size !== 10 || tools.has("teamup_reply") || tools.get("teamup_join").inputSchema.required.join() !== "idempotency_key") throw new Error("unexpected tool surface")
if (tools.get("teamup_acknowledge").inputSchema.required.join() !== "ids") throw new Error("acknowledge does not take explicit IDs")
if (tools.get("teamup_read_instructions").inputSchema.properties.room.type !== "boolean" || tools.get("teamup_read_instructions").inputSchema.required.includes("room")) throw new Error("room policy selector missing or required")
for (const name of ["status", "room_snapshot", "history", "inbox", "message", "send", "acknowledge", "leave"]) if (!tools.has("teamup_" + name)) throw new Error("missing common tool " + name)
const send = tools.get("teamup_send")
if (!send.inputSchema.properties.reply_to_message_id || send.inputSchema.required.includes("reply_to_message_id")) throw new Error("optional reply target missing")
if (send.inputSchema.properties.reply_by.type.join(",") !== "string,null" || send.inputSchema.properties.reply_within_ms.type.join(",") !== "integer,null" || send.inputSchema.properties.reply_within_ms.minimum !== 1 || send.inputSchema.required.includes("reply_by") || send.inputSchema.required.includes("reply_within_ms")) throw new Error("optional reply deadline fields missing")
for (const target of ["", "msg_parent"]) {
  await send.execute({ idempotency_key: "send-" + target, channel_id: "chn_global", recipient_member_ids: ["mem_peer"], text: "hello", ...(target ? { reply_to_message_id: target } : {}) }, { thread })
}
const child = { id: "T-19941a55-3765-421e-972f-05dc1138c3a3", async parentThreadID() { return thread.id } }
let childRejected = false
try { await tools.get("teamup_status").execute({}, { thread: child }) } catch { childRejected = true }
for (let index = 0; index < 100 && appended.length < 2; index++) await new Promise(resolve => setTimeout(resolve, 10))
await Promise.all(disposers.map(dispose => dispose()))
process.stdout.write(JSON.stringify({ status: JSON.parse(status), appended, childRejected }))
`
	if err = os.WriteFile(runner, []byte(runnerSource), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, "--experimental-strip-types", runner, plan.Changes[0].Path)
	command.Dir = root
	framesPath := filepath.Join(root, "tool-frames.jsonl")
	command.Env = append(os.Environ(), "TEAMUP_TEST_TOOL_FRAMES="+framesPath)
	output, err := command.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("plugin fixture: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("plugin fixture: %v", err)
	}
	var result struct {
		Status struct {
			Attached      bool   `json:"attached"`
			NativeSubject string `json:"native_subject"`
		} `json:"status"`
		Appended []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			Options struct {
				Steer bool `json:"steer"`
			} `json:"options"`
		} `json:"appended"`
		ChildRejected bool `json:"childRejected"`
	}
	if json.Unmarshal(output, &result) != nil || !result.Status.Attached || result.Status.NativeSubject != "T-f9941a55-3765-421e-972f-05dc1138c3a3" || !result.ChildRejected || len(result.Appended) != 2 || result.Appended[0].Message.Content != "append fixture" || result.Appended[0].Options.Steer || result.Appended[1].Message.Content != "steer fixture" || !result.Appended[1].Options.Steer {
		t.Fatalf("fixture result=%s", output)
	}
	frames, err := os.ReadFile(framesPath)
	if err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, line := range bytes.Split(bytes.TrimSpace(frames), []byte{'\n'}) {
		var frame struct {
			Method string `json:"method"`
			Input  struct {
				ReplyToMessageID string `json:"reply_to_message_id"`
			} `json:"input"`
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Method == "send" {
			targets = append(targets, frame.Input.ReplyToMessageID)
		}
	}
	if len(targets) != 2 || targets[0] != "" || targets[1] != "msg_parent" {
		t.Fatalf("reply targets not forwarded: %s", frames)
	}
}

// The server owns the set of priorities: the plugin's tool schema carries no
// enum for it.
func TestPluginSchemaDoesNotValidatePriority(t *testing.T) {
	if !bytes.Contains(pluginSource, []byte(`priority: { type: "string" }`)) || bytes.Contains(pluginSource, []byte(`"urgent", "normal", "low"`)) {
		t.Fatal("the Amp plugin validates priority locally")
	}
}
