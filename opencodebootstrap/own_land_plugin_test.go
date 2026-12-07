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

const ownLandConnector = `#!/usr/bin/env node
const fs = require("node:fs");
let buffer = "", sent = false;
function out(frame) { process.stdout.write(JSON.stringify(frame)+"\n"); }
function reply(id, payload) { out({version:1,kind:"response",id,payload}); }
process.stdin.on("data", chunk => {
  buffer += chunk.toString();
  for (;;) {
    const n = buffer.indexOf("\n"); if (n < 0) return;
    const f = JSON.parse(buffer.slice(0,n)); buffer = buffer.slice(n+1);
    fs.appendFileSync(process.env.TEAMUP_TEST_FRAMES, JSON.stringify(f)+"\n");
    if (f.kind === "hello") out({version:1,kind:"event",method:"bridge.ready",payload:{adapter_id:"teamup.opencode",adapter_version:"1",native_subject:f.payload.session_id,chat_enabled:true}});
    else if (f.kind === "goodbye") process.exit(0);
    else if (f.kind === "event") {}
    else if (f.method === "chat.status") {
      reply(f.id,"status");
      if (!sent) { sent=true; setTimeout(() => {
        for (const payload of JSON.parse(process.env.TEAMUP_TEST_LANDS)) out({version:1,kind:"event",method:"mail.land",payload});
      },20); }
    } else if (f.method === "bridge.ping") reply(f.id,{ok:true,chat_enabled:true});
    else if (f.method === "session.signal" || f.method === "session.runtime") reply(f.id,{recorded:true});
    else reply(f.id,{});
  }
});`

func runOwnLandPlugin(t *testing.T, body, lands string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	connector, plugin, driver := filepath.Join(root, "teamup"), filepath.Join(root, "plugin.mjs"), filepath.Join(root, "driver.mjs")
	if err := os.WriteFile(connector, []byte(ownLandConnector), 0o700); err != nil {
		t.Fatal(err)
	}
	source, err := renderPluginBody(connector, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	// Scale only the admission observation window, without changing bridge RPCs.
	source = []byte(strings.ReplaceAll(string(source), "const landObservationTimeout = 30000;", "const landObservationTimeout = 150;"))
	if err := os.WriteFile(plugin, source, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `import fs from "node:fs";
import {pathToFileURL} from "node:url";
const sessionID = "ses_0123456789abcdefghijklmnop", calls = [], events = [], tools = new Map();
const sleep = ms => new Promise(r=>setTimeout(r,ms));
let release, prompt;
function emit(type, data) { events.push({type,data}); release?.(); release=undefined; }
const ctx = {
  location:{project:{canonical:process.env.TEAMUP_TEST_ROOT}},
  session:{get:async ({sessionID:id})=>({id}), hook:async()=>({dispose:async()=>{}}),prompt:async input=>{calls.push(input); return prompt(input);}},
  event:{subscribe:({signal})=>({async *[Symbol.asyncIterator](){while(!signal.aborted){if(events.length){yield events.shift();continue;}await new Promise(r=>{release=r;signal.addEventListener("abort",r,{once:true});});}}})},
  tool:{transform:async f=>{f({namespace:()=>{},add:d=>tools.set(d.name,d)});return {dispose:async()=>{}};}}
};
const frames = () => fs.readFileSync(process.env.TEAMUP_TEST_FRAMES,"utf8").trim().split("\n").filter(Boolean).map(JSON.parse);
const results = () => frames().filter(f=>f.method==="mail.land_result").map(f=>f.payload);
` + body + `
await unload();
console.log(JSON.stringify({calls,results:results(),signals:frames().filter(f=>f.method==="session.signal").map(f=>f.payload)}));
`
	if err := os.WriteFile(driver, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, driver)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_TEST_ROOT="+root, "TEAMUP_TEST_PLUGIN="+plugin, "TEAMUP_TEST_FRAMES="+filepath.Join(root, "frames"), "TEAMUP_TEST_LANDS="+lands)
	var stderr strings.Builder
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("own land plugin: %v\n%s\n%s", err, output, stderr.String())
	}
	var result map[string]any
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("own land result: %v\n%s", err, output)
	}
	return result
}

const ownLandStart = `
const plugin = (await import(pathToFileURL(process.env.TEAMUP_TEST_PLUGIN).href)).default;
const unload = await plugin.setup(ctx);
await tools.get("status").execute({}, {sessionID});
`

func TestOpenCodeOwnPluginAdmissionUsesExactResolvedItem(t *testing.T) {
	const id = "bat_00000000000000000000000004"
	for _, order := range []string{"event first", "resolve first", "no event"} {
		t.Run(order, func(t *testing.T) {
			body := `prompt = async input => {
  emit("session.inbox.enqueued",{sessionID:"ses_foreign0123456789",inboxID:input.id});
  emit("session.inbox.enqueued",{sessionID,inboxID:"msg_00000000000000000000000008"});
`
			if order == "event first" {
				body += `emit("session.inbox.enqueued",{sessionID,inboxID:input.id}); await sleep(40); if(results().length) throw Error("accepted before resolution");`
			} else if order == "resolve first" {
				body += `setTimeout(()=>emit("session.inbox.enqueued",{sessionID,inboxID:input.id}),40);`
			}
			body += `return {id:input.id,sessionID}; };` + ownLandStart + `await sleep(250);`
			got := runOwnLandPlugin(t, body, `[{"batch_id":"`+id+`","prompt":"Formatted private mail","delivery":"steer"}]`)
			calls := got["calls"].([]any)
			results := got["results"].([]any)
			if len(calls) != 1 || len(results) != 1 {
				t.Fatalf("admission = %v", got)
			}
			call := calls[0].(map[string]any)
			if len(call) != 5 || call["sessionID"] != "ses_0123456789abcdefghijklmnop" || call["id"] != "msg_00000000000000000000000004" || call["text"] != "Formatted private mail" || call["delivery"] != "steer" || call["resume"] != false {
				t.Fatalf("native call = %v", call)
			}
			result := results[0].(map[string]any)
			if len(result) != 2 || result["batch_id"] != id || result["outcome"] != "accepted" {
				t.Fatalf("admission result = %v", result)
			}
		})
	}
}

func TestOpenCodeOwnPluginUncertainAndRefused(t *testing.T) {
	for _, mode := range []string{"wrong id", "wrong session", "no resolution", "rejected", "late resolution", "late rejection"} {
		t.Run(mode, func(t *testing.T) {
			body := `prompt = async input => {`
			switch mode {
			case "no resolution":
				body += `emit("session.inbox.enqueued",{sessionID,inboxID:input.id}); await new Promise(()=>{});`
			case "wrong id":
				body += `return {id:"msg_wrong",sessionID};`
			case "wrong session":
				body += `return {id:input.id,sessionID:"ses_other0123456789"};`
			case "rejected":
				body += `throw Error("é".repeat(400));`
			case "late resolution":
				body += `emit("session.inbox.enqueued",{sessionID,inboxID:input.id}); await sleep(200);`
			case "late rejection":
				body += `await sleep(200); throw Error("late refusal");`
			}
			body += `return {id:input.id,sessionID}; };` + ownLandStart + `await sleep(300);`
			got := runOwnLandPlugin(t, body, `[{"batch_id":"bat_00000000000000000000000004","prompt":"mail","delivery":"queue"}]`)
			results := got["results"].([]any)
			if mode == "rejected" {
				if len(results) != 1 {
					t.Fatalf("refused = %v", got)
				}
				result := results[0].(map[string]any)
				if result["outcome"] != "refused" || result["reason"] != strings.Repeat("é", 256) {
					t.Fatalf("refusal text = %v", result)
				}
			} else if len(results) != 0 || len(got["calls"].([]any)) != 1 {
				t.Fatalf("uncertain = %v", got)
			}
		})
	}
}

func TestOwnerLimitOpenCodeNoteUsesPriorityResume(t *testing.T) {
	const note = "Teamup: your usage limit has reset. Carry on with your work."
	body := `prompt = async input => {
  emit("session.inbox.enqueued", {sessionID, inboxID:input.id, item:{type:"user"}});
  emit("session.inbox.delivered", {sessionID, inboxID:input.id});
  return {id:input.id,sessionID};
};` + ownLandStart + `
emit("session.execution.failed", {sessionID,error:{type:"provider.quota",retryAfterMs:60000}});
await sleep(200);
`
	got := runOwnLandPlugin(t, body, `[{"batch_id":"bat_00000000000000000000000004","prompt":"`+note+`","delivery":"steer","resume":true}]`)
	calls := got["calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("native calls = %v", calls)
	}
	call := calls[0].(map[string]any)
	if call["text"] != note || call["delivery"] != "steer" || call["resume"] != true {
		t.Fatalf("native call = %v", call)
	}
	signals := got["signals"].([]any)
	if len(signals) != 1 {
		t.Fatalf("signals = %v, want a quota signal and no person start for the note", signals)
	}
	signal := signals[0].(map[string]any)
	if signal["kind"] != "provider.quota" || signal["retry_after_ms"] != float64(60000) {
		t.Fatalf("signal = %v", signal)
	}
}

func TestOwnerLimitOpenCodeInboxEvidence(t *testing.T) {
	const taken = "msg_00000000000000000000000004"
	const waiting = "msg_00000000000000000000000008"
	const cancelled = "msg_0000000000000000000000000c"
	body := `prompt = async input => {
  emit("session.inbox.enqueued", {sessionID, inboxID:input.id, item:{type:"user"}});
  return {id:input.id,sessionID};
};` + ownLandStart + `
for (let i = 0; i < 30 && calls.length < 3; i++) await sleep(10);
emit("session.inbox.delivered", {sessionID,inboxID:"` + taken + `"});
emit("session.execution.succeeded", {sessionID});
emit("session.inbox.cancelled", {sessionID,inboxID:"` + cancelled + `"});
emit("session.execution.failed", {sessionID,error:{type:"provider.quota"}});
await sleep(150);
`
	got := runOwnLandPlugin(t, body, `[
	  {"batch_id":"bat_00000000000000000000000004","prompt":"first","delivery":"queue"},
	  {"batch_id":"bat_00000000000000000000000008","prompt":"second","delivery":"queue"},
	  {"batch_id":"bat_0000000000000000000000000c","prompt":"third","delivery":"queue"}
	]`)
	signals, err := json.Marshal(got["signals"])
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"kind":"succeeded","taken":["` + taken + `"]},{"kind":"provider.quota","waiting":["` + waiting + `"]}]`
	if string(signals) != want {
		t.Fatalf("signals = %s, want %s", signals, want)
	}
}
