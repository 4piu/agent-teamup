//go:build p4down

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

// Normative inputs: dev-notes f3b3b42 system/connector.md §4.2/§5 and
// interfaces/p4d-own.yaml. This executes the actual generated plugin with
// a scripted bridge peer and model-free OpenCode Session/event services.
// Native 30s bounds are real wall clock; no production timer is replaced.
const p4dPeer = `#!/usr/bin/env node
const fs=require("node:fs");let buffer="",sent=0;let timer;
const out=f=>process.stdout.write(JSON.stringify(f)+"\n");
const reply=(id,payload)=>out({version:1,kind:"response",id,payload});
process.stdin.on("data",chunk=>{buffer+=chunk;for(;;){let n=buffer.indexOf("\n");if(n<0)return;const f=JSON.parse(buffer.slice(0,n));buffer=buffer.slice(n+1);fs.appendFileSync(process.env.P4D_FRAMES,JSON.stringify(f)+"\n");
if(f.kind==="hello")out({version:1,kind:"event",method:"bridge.ready",payload:{adapter_id:"teamup.opencode",adapter_version:"1",native_subject:f.payload.session_id,chat_enabled:true}});
else if(f.kind==="goodbye")process.exit(0);
else if(f.kind==="request"){
 if(f.method==="chat.join"){reply(f.id,{outcome:"joined_ready",member_id:"mem_00000000000000000000000000",authority_epoch:1,enrollment_revision:1});if(!timer)timer=setInterval(()=>{const rows=fs.readFileSync(process.env.P4D_COMMANDS,"utf8").trim().split("\n").filter(Boolean);while(sent<rows.length)out(JSON.parse(rows[sent++]));},5);}
 else if(f.method==="bridge.ping")reply(f.id,{ok:true,chat_enabled:true});
 else if(f.method==="chat.onboard")reply(f.id,{attached:true,hint:"",attachment:{member_id:"mem_00000000000000000000000000",authority_epoch:1}});
 else if(f.method==="chat.instruction_updates")reply(f.id,{changed:false});
 else if(f.method==="chat.status")reply(f.id,"Teamup status");
 else if(f.method==="session.signal"||f.method==="session.runtime")reply(f.id,{recorded:true});
 else out({version:1,kind:"response",id:f.id,error:{code:"request_failed",message:"unexpected fixture method "+f.method}});
}}});
`
const p4dDriver = `import fs from "node:fs";import {pathToFileURL} from "node:url";
const scenario=process.env.P4D_SCENARIO,sessionID="ses_p4down0123456789abcdefghijkl";
const batch_id="bat_0123456789abcdefghijklmnop",id="msg_0123456789abcdefghijklmnop";
const delivery=scenario==="steer"?"steer":"queue";
const prompt="Teamup mail: 1 message · batch "+batch_id+"\n[msg_fixture] exact full body Ω";
const calls=[],items=new Map(),tools=new Map(),events=[];let wake=()=>{},release=()=>{};
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
const emit=(inboxID=id,root=sessionID)=>{events.push({type:"session.inbox.enqueued",data:{sessionID:root,inboxID}});wake();};
const frames=()=>fs.readFileSync(process.env.P4D_FRAMES,"utf8").trim().split("\n").filter(Boolean).map(JSON.parse);
const results=()=>frames().filter(f=>f.method==="mail.land_result");
const until=async(fn,ms=2000)=>{let end=Date.now()+ms;while(!fn()&&Date.now()<end)await sleep(10);return Boolean(fn());};
const ctx={location:{directory:process.env.P4D_ROOT,project:{canonical:process.env.P4D_ROOT}},session:{
 get:async({sessionID:id})=>({id,location:{directory:process.env.P4D_ROOT}}),hook:async()=>({dispose:async()=>{}}),
 prompt:async input=>{calls.push(input);if(!items.has(input.id))items.set(input.id,{id:input.id,sessionID:input.sessionID});
  if(scenario==="reject")throw new Error("native fixture refused");
  if(scenario==="reject512")throw new Error("x".repeat(600));
  if(scenario==="event-first"){emit(input.id);await new Promise(r=>{release=r;});}
  else if(scenario==="resolve-first"||scenario==="replay"||scenario==="steer"){}
  else if(scenario==="wrong-id"){emit("msg_zzzzzzzzzzzzzzzzzzzzzzzzzz");}
  else if(scenario==="wrong-session"){emit(input.id,"ses_foreign0123456789abcdef");}
  else if(scenario==="duplicates"){emit(input.id);emit(input.id);await new Promise(r=>{release=r;});}
  else if(scenario==="unresolved"){emit(input.id);await new Promise(r=>{release=r;});}
  return items.get(input.id);
 }},event:{subscribe:({signal})=>({async *[Symbol.asyncIterator](){while(!signal.aborted){if(events.length){yield events.shift();continue;}await new Promise(r=>{wake=r;signal.addEventListener("abort",r,{once:true});});}}})},
 tool:{transform:async callback=>{callback({namespace:()=>{},add:d=>tools.set(d.name,d)});return{dispose:async()=>{}};}}};
const plugin=(await import(pathToFileURL(process.env.P4D_PLUGIN).href)).default;
const unload=await plugin.setup(ctx);const call=async name=>(await tools.get(name).execute(name==="join"?{idempotency_key:"p4d-join"}:{},{sessionID,signal:new AbortController().signal})).content;
await call("join");
const command=(method,payload)=>fs.appendFileSync(process.env.P4D_COMMANDS,JSON.stringify({version:1,kind:"event",method,payload})+"\n");
command(scenario==="old-wake"?"mailbox.wake":"mail.land",scenario==="old-wake"?{prompt:"Teamup: 1 unread. Read inbox.",kind:"normal"}:{batch_id,prompt,delivery});
let early=[],late=[],second=[],status="",elapsed=0;
if(scenario==="old-wake"){await sleep(250);try{status=await call("status");}catch(e){status="error: "+e.message;}}
else if(await until(()=>calls.length>0)){
 await sleep(30);early=results();
 if(scenario==="event-first"||scenario==="duplicates")release();
 if(scenario==="resolve-first"||scenario==="replay"||scenario==="steer")emit();
 if(scenario==="wrong-id"||scenario==="wrong-session")emit();
 if(["no-event","unresolved","duplicates"].includes(scenario)){const start=Date.now();await sleep(31000);elapsed=Date.now()-start;late=results();release();}
 else {await until(()=>results().length>0);late=results();}
 if(scenario==="replay"){command("mail.land",{batch_id,prompt,delivery});await until(()=>results().length>=2);second=results();}
}
await unload();process.stdout.write(JSON.stringify({scenario,calls,items:items.size,early,late,second,status,elapsed,prompt,id,batch_id,frames:frames()}));
`

func p4dPluginFixture(t *testing.T, scenario string) map[string]any {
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
	for p, b := range map[string][]byte{peer: []byte(p4dPeer), plugin: body, driver: []byte(p4dDriver), frames: nil, commands: nil} {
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
	cmd.Env = append(os.Environ(), "HOME="+root, "XDG_CONFIG_HOME="+filepath.Join(root, "config"), "P4D_ROOT="+root, "P4D_PLUGIN="+plugin, "P4D_FRAMES="+frames, "P4D_COMMANDS="+commands, "P4D_SCENARIO="+scenario, "TEAMUP_OPENCODE_MANAGED=0")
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
func p4dArray(r map[string]any, key string) []any { v, _ := r[key].([]any); return v }
func TestP4dOwnPluginNativeOutcome(t *testing.T) {
	for _, scenario := range []string{"resolve-first", "steer", "event-first", "wrong-id", "no-event", "unresolved", "duplicates", "reject", "reject512", "replay"} {
		t.Run(scenario, func(t *testing.T) {
			r := p4dPluginFixture(t, scenario)
			calls := p4dArray(r, "calls")
			if len(calls) == 0 {
				t.Fatal("mail.land produced no native call")
			}
			for _, c := range calls {
				m := c.(map[string]any)
				if len(m) != 5 || m["sessionID"] != "ses_p4down0123456789abcdefghijkl" || m["id"] != r["id"] || m["text"] != r["prompt"] || m["delivery"] != func() string {
					if scenario == "steer" {
						return "steer"
					}
					return "queue"
				}() || m["resume"] != false {
					t.Errorf("native call violates interface: %#v", m)
				}
			}
			early, late := p4dArray(r, "early"), p4dArray(r, "late")
			switch scenario {
			case "no-event", "unresolved", "duplicates":
				if len(late) != 0 {
					t.Errorf("accepted without exactly one matched event AND resolution within30s: %v", late)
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
				if len(early) != 0 {
					t.Errorf("result before both matching enqueued event and resolution: %v", early)
				}
				if len(late) != 1 {
					t.Fatalf("accepted results=%v", late)
				}
				p := late[0].(map[string]any)["payload"].(map[string]any)
				if len(p) != 2 || p["batch_id"] != r["batch_id"] || p["outcome"] != "accepted" {
					t.Errorf("accepted violates interface: %#v", p)
				}
			}
			if scenario == "replay" && (r["items"] != float64(1) || len(p4dArray(r, "second")) != 2) {
				t.Errorf("same nativeID replay did not resolve to one item: items=%v results=%v", r["items"], r["second"])
			}
		})
	}
}
func TestP4dOwnRemovedWakeAndDrain(t *testing.T) {
	r := p4dPluginFixture(t, "old-wake")
	if len(p4dArray(r, "calls")) != 0 {
		t.Error("removed mailbox.wake still submits a native prompt")
	}
	if r["status"] != "Teamup status" {
		t.Errorf("obsolete wake broke own session: %v", r["status"])
	}
	body, err := renderPluginBody("/tmp/p4d-peer", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"drainingSessions", "submitWake", "mailbox.wake"} {
		if strings.Contains(string(body), removed) {
			t.Errorf("§4.2 removed mechanism remains in generated plugin: %s", removed)
		}
	}
}
