//go:build opencode_own_delivery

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

// The generated plugin runs with a scripted bridge peer and model-free
// OpenCode session and event services.

const ownDeliveryPeerScript = `#!/usr/bin/env node
const fs=require("node:fs");let buffer="",sent=0;let timer;
const out=f=>process.stdout.write(JSON.stringify(f)+"\n");
const reply=(id,payload)=>out({version:1,kind:"response",id,payload});
process.stdin.on("data",chunk=>{buffer+=chunk;for(;;){let n=buffer.indexOf("\n");if(n<0)return;const f=JSON.parse(buffer.slice(0,n));buffer=buffer.slice(n+1);fs.appendFileSync(process.env.OPENCODE_FIXTURE_FRAMES,JSON.stringify(f)+"\n");
if(f.kind==="hello")out({version:1,kind:"event",method:"bridge.ready",payload:{adapter_id:"teamup.opencode",adapter_version:"1",native_subject:f.payload.session_id,chat_enabled:true}});
else if(f.kind==="goodbye")process.exit(0);
else if(f.kind==="request"){
 if(f.method==="chat.join"){reply(f.id,{outcome:"joined_ready",member_id:"mem_00000000000000000000000000",authority_epoch:1,enrollment_revision:1});if(!timer)timer=setInterval(()=>{const rows=fs.readFileSync(process.env.OPENCODE_FIXTURE_COMMANDS,"utf8").trim().split("\n").filter(Boolean);while(sent<rows.length)out(JSON.parse(rows[sent++]));},5);}
 else if(f.method==="bridge.ping")reply(f.id,{ok:true,chat_enabled:true});
 else if(f.method==="chat.onboard")reply(f.id,{attached:true,hint:"",attachment:{member_id:"mem_00000000000000000000000000",authority_epoch:1}});
 else if(f.method==="chat.instruction_updates")reply(f.id,{changed:false});
 else if(f.method==="chat.status")reply(f.id,"Teamup status");
 else if(f.method==="session.signal"||f.method==="session.runtime")reply(f.id,{recorded:true});
 else out({version:1,kind:"response",id:f.id,error:{code:"request_failed",message:"unexpected fixture method "+f.method}});
}}});
`
const ownDeliveryDriverScript = `import fs from "node:fs";import {pathToFileURL} from "node:url";
const scenario=process.env.OPENCODE_FIXTURE_SCENARIO,sessionID="ses_ownapp0123456789abcdefghijkl";
const batch_id="bat_00000000000000000000000004",id="msg_00000000000000000000000004";
const delivery=scenario==="steer"?"steer":"queue";
const prompt="Teamup mail: 1 message · batch "+batch_id+"\n[msg_fixture] exact full body Ω";
const calls=[],items=new Map(),tools=new Map(),events=[];let wake=()=>{},release=()=>{};
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
const emit=(inboxID=id,root=sessionID)=>{events.push({type:"session.inbox.enqueued",data:{sessionID:root,inboxID}});wake();};
const frames=()=>fs.readFileSync(process.env.OPENCODE_FIXTURE_FRAMES,"utf8").trim().split("\n").filter(Boolean).map(JSON.parse);
const results=()=>frames().filter(f=>f.method==="mail.land_result");
const until=async(fn,ms=2000)=>{let end=Date.now()+ms;while(!fn()&&Date.now()<end)await sleep(10);return Boolean(fn());};
const ctx={location:{directory:process.env.OPENCODE_FIXTURE_ROOT,project:{canonical:process.env.OPENCODE_FIXTURE_ROOT}},session:{
 get:async({sessionID:id})=>({id,location:{directory:process.env.OPENCODE_FIXTURE_ROOT}}),hook:async()=>({dispose:async()=>{}}),
 prompt:async input=>{calls.push(input);const fresh=!items.has(input.id);if(fresh)items.set(input.id,{id:input.id,sessionID:input.sessionID});
  if(scenario==="reject")throw new Error("native fixture refused");
  if(scenario==="reject512")throw new Error("x".repeat(600));
  if(scenario==="event-first"){emit(input.id);await new Promise(r=>{release=r;});}
  if(scenario==="wrong-event-id")emit("msg_zzzzzzzzzzzzzzzzzzzzzzzzzz");
  if(scenario==="replay"&&fresh)emit(input.id);
  if(scenario==="unresolved"){emit(input.id);await new Promise(r=>{release=r;});}
  if(scenario==="wrong-return-id")return {id:"msg_zzzzzzzzzzzzzzzzzzzzzzzzzz",sessionID};
  if(scenario==="wrong-return-session")return {id:input.id,sessionID:"ses_foreign0123456789abcdef"};
  return items.get(input.id);
 }},event:{subscribe:({signal})=>({async *[Symbol.asyncIterator](){while(!signal.aborted){if(events.length){yield events.shift();continue;}await new Promise(r=>{wake=r;signal.addEventListener("abort",r,{once:true});});}}})},
 tool:{transform:async callback=>{callback({namespace:()=>{},add:d=>tools.set(d.name,d)});return{dispose:async()=>{}};}}};
const plugin=(await import(pathToFileURL(process.env.OPENCODE_FIXTURE_PLUGIN).href)).default;
const unload=await plugin.setup(ctx);const call=async name=>(await tools.get(name).execute(name==="join"?{idempotency_key:"opencode-join"}:{},{sessionID,signal:new AbortController().signal})).content;
await call("join");
const command=(method,payload)=>fs.appendFileSync(process.env.OPENCODE_FIXTURE_COMMANDS,JSON.stringify({version:1,kind:"event",method,payload})+"\n");
command(scenario==="old-wake"?"mailbox.wake":"mail.land",scenario==="old-wake"?{prompt:"Teamup: 1 unread. Read inbox.",kind:"normal"}:{batch_id,prompt,delivery});
let early=[],late=[],second=[],status="",elapsed=0;
if(scenario==="old-wake"){await sleep(250);try{status=await call("status");}catch(e){status="error: "+e.message;}}
else if(await until(()=>calls.length>0)){
 await sleep(30);early=results();
 if(scenario==="event-first")release();
 if(["wrong-return-id","wrong-return-session","unresolved"].includes(scenario)){const start=Date.now();await sleep(31000);elapsed=Date.now()-start;release();await sleep(100);late=results();}
 else {await until(()=>results().length>0);late=results();}
 if(scenario==="replay"){command("mail.land",{batch_id,prompt,delivery});await until(()=>results().length>=2);second=results();}

}
await unload();process.stdout.write(JSON.stringify({scenario,calls,items:items.size,early,late,second,status,elapsed,prompt,id,batch_id,frames:frames()}));
`

func runOwnDeliveryFixture(t *testing.T, scenario string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("setup: node required")
	}
	root := t.TempDir()
	peer := filepath.Join(root, "peer")
	plugin := filepath.Join(root, "plugin.mjs")
	driver := filepath.Join(root, "driver.mjs")
	frames := filepath.Join(root, "frames")
	commands := filepath.Join(root, "commands")
	body, err := renderPluginBody(peer, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	for p, b := range map[string][]byte{peer: []byte(ownDeliveryPeerScript), plugin: body, driver: []byte(ownDeliveryDriverScript), frames: nil, commands: nil} {
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(peer, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, driver)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "HOME="+root, "XDG_CONFIG_HOME="+filepath.Join(root, "config"), "OPENCODE_FIXTURE_ROOT="+root, "OPENCODE_FIXTURE_PLUGIN="+plugin, "OPENCODE_FIXTURE_FRAMES="+frames, "OPENCODE_FIXTURE_COMMANDS="+commands, "OPENCODE_FIXTURE_SCENARIO="+scenario)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture failed before verdict: %v\n%s\n%s", err, out, stderr.String())
	}
	var result map[string]any
	if json.Unmarshal(out, &result) != nil {
		t.Fatalf("fixture output: %s", out)
	}
	t.Logf("scenario=%s output=%s", scenario, out)
	return result
}
func ownDeliveryResultArray(r map[string]any, key string) []any { v, _ := r[key].([]any); return v }
func TestOpenCodeOwnPluginNativeOutcome(t *testing.T) {
	for _, scenario := range []string{"resolve-no-event", "steer", "event-first", "wrong-event-id", "wrong-return-id", "wrong-return-session", "unresolved", "reject", "reject512", "replay"} {
		t.Run(scenario, func(t *testing.T) {
			r := runOwnDeliveryFixture(t, scenario)
			calls := ownDeliveryResultArray(r, "calls")
			if len(calls) == 0 {
				t.Fatal("mail.land produced no native call")
			}
			for _, c := range calls {
				m := c.(map[string]any)
				if len(m) != 5 || m["sessionID"] != "ses_ownapp0123456789abcdefghijkl" || m["id"] != r["id"] || m["text"] != r["prompt"] || m["delivery"] != func() string {
					if scenario == "steer" {
						return "steer"
					}
					return "queue"
				}() || m["resume"] != false {
					t.Errorf("native call violates interface: %#v", m)
				}
			}
			early, late := ownDeliveryResultArray(r, "early"), ownDeliveryResultArray(r, "late")
			switch scenario {
			case "wrong-return-id", "wrong-return-session", "unresolved":
				if len(late) != 0 {
					t.Errorf("accepted without exact native inbox id+session resolution within30s: %v", late)
				}
				if r["elapsed"].(float64) < 30000 {
					t.Error("missing real30s observation")
				}
			case "reject", "reject512":
				if len(late) != 1 {
					t.Fatalf("refused results=%v", late)
				}
				p := late[0].(map[string]any)["payload"].(map[string]any)
				reason := "native fixture refused"
				if scenario == "reject512" {
					reason = strings.Repeat("x", 512)
				}
				if len(p) != 3 || p["batch_id"] != r["batch_id"] || p["outcome"] != "refused" || p["reason"] != reason {
					t.Errorf("refusal violates interface: %#v", p)
				}
			default:
				if scenario == "event-first" && len(early) != 0 {
					t.Errorf("enqueue event alone produced a result before native resolution: %v", early)
				}
				if len(late) != 1 {
					t.Fatalf("accepted results=%v", late)
				}
				p := late[0].(map[string]any)["payload"].(map[string]any)
				if len(p) != 2 || p["batch_id"] != r["batch_id"] || p["outcome"] != "accepted" {
					t.Errorf("accepted violates interface: %#v", p)
				}
			}
			if scenario == "replay" && (r["items"] != float64(1) || len(ownDeliveryResultArray(r, "second")) != 2) {
				t.Errorf("same nativeID replay did not resolve to one item: items=%v results=%v", r["items"], r["second"])
			}
		})
	}
}
func TestOpenCodeOwnDeliveryRemovedWakeAndDrain(t *testing.T) {
	r := runOwnDeliveryFixture(t, "old-wake")
	if len(ownDeliveryResultArray(r, "calls")) != 0 {
		t.Error("removed mailbox.wake still submits a native prompt")
	}
	if r["status"] != "Teamup status" {
		t.Errorf("obsolete wake broke own session: %v", r["status"])
	}
	body, err := renderPluginBody("/tmp/opencode-peer", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	_ = body // The generated plugin remains valid in both modes.
}
