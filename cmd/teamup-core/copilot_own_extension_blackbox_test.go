//go:build linux && copilot_own_delivery

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/copilot"
)

// Execute the shipped, generated extension against scripted protocol/native
// peers. The native peer is model-free. All values below are interface fields
// taken from independent fixtures.
func TestCopilotOwnDeliveryExtensionOutcomes(t *testing.T) {
	for _, scenario := range []string{"resolve-unreadable-return", "reject", "reject512", "reject-no-message", "reject-empty-reason", "missing-send", "uncertain-late-resolution", "arrival-order"} {
		t.Run(scenario, func(t *testing.T) {
			node, err := exec.LookPath("node")
			if err != nil {
				t.Fatal("fixture requires node")
			}
			root := t.TempDir()
			bridgeFile := filepath.Join(root, "bridge.json")
			sdkFile := filepath.Join(root, "sdk.json")
			fake := filepath.Join(root, "teamup")
			bridge := `#!NODE
const fs=require('node:fs'),rl=require('node:readline').createInterface({input:process.stdin});
const frames=[]; const save=()=>fs.writeFileSync(process.env.COPILOT_FIXTURE_BRIDGE,JSON.stringify(frames));
const event=(method,payload)=>process.stdout.write(JSON.stringify({version:2,kind:'event',method,payload})+'\n');
const batch='bat_00000000000000000000000001';
let finished=false;const finish=()=>{if(finished)return;finished=true;save();process.stdout.end();rl.close();setTimeout(()=>process.exit(0),100);};
rl.on('line',line=>{const f=JSON.parse(line);frames.push(f);save();
 if(f.kind==='hello') {
  event('bridge.ready',{adapter_id:'teamup.copilot',adapter_version:'1',native_subject:f.payload.session_id,chat_enabled:true});
  event('mail.land',{batch_id:batch,prompt:'mail fixture first — exact bytes'});
  if(process.env.COPILOT_FIXTURE_SCENARIO==='arrival-order')event('mail.land',{batch_id:'bat_00000000000000000000000002',prompt:'mail fixture second'});
  setTimeout(finish,process.env.COPILOT_FIXTURE_SCENARIO==='uncertain-late-resolution'?32500:3000);
 } else if(f.kind==='request') {
  process.stdout.write(JSON.stringify({version:2,kind:'response',id:f.id,payload:f.method==='bridge.ping'?{ok:true,chat_enabled:true}:{}})+'\n');
 } else if(f.method==='mail.land_result') {
  const count=frames.filter(x=>x.method==='mail.land_result').length;
  if(process.env.COPILOT_FIXTURE_SCENARIO!=='uncertain-late-resolution'&&count===(process.env.COPILOT_FIXTURE_SCENARIO==='arrival-order'?2:1))setTimeout(finish,50);
 } else if(f.kind==='goodbye') finish();
});
`
			bridge = strings.Replace(bridge, "NODE", node, 1)
			if err := os.WriteFile(fake, []byte(bridge), 0700); err != nil {
				t.Fatal(err)
			}
			module := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
			if err := os.MkdirAll(module, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(module, "package.json"), []byte(`{"type":"module","exports":{"./extension":"./extension.mjs"}}`), 0644); err != nil {
				t.Fatal(err)
			}
			sdk := `import fs from 'node:fs';
export async function joinSession(){
 const scenario=process.env.COPILOT_FIXTURE_SCENARIO,calls=[];let active=0,overlap=false;
 const save=()=>fs.writeFileSync(process.env.COPILOT_FIXTURE_SDK,JSON.stringify({calls,overlap}));save();
 const session={sessionId:'44444444-4444-4444-8444-444444444444',log:async()=>{},on:()=>()=>{}};
 if(scenario!=='missing-send')session.send=async(input)=>{
   active++;if(active>1)overlap=true;calls.push(input);save();
   try{
    if(scenario==='arrival-order')await new Promise(r=>setTimeout(r,150));
    if(scenario==='uncertain-late-resolution')await new Promise(r=>setTimeout(r,31000));
    if(scenario==='reject')throw new Error('fixture refused');
    if(scenario==='reject512')throw new Error('x'.repeat(600));
    if(scenario==='reject-no-message')throw 'fixture string rejection';
    // A blank message and a blank String(error): the connector uses the fallback reason.
    if(scenario==='reject-empty-reason')throw {message:'   ',toString(){return ' \t '}};
    // A property read on this resolved value must never happen.
    return new Proxy({}, {get(_target,key){if(key==='then')return undefined;throw new Error('return value was read')}});
   }finally{active--;save();}
 };
 return session;
}
`
			if err := os.WriteFile(filepath.Join(module, "extension.mjs"), []byte(sdk), 0644); err != nil {
				t.Fatal(err)
			}
			plan, err := copilot.PlanBootstrap(root, fake, "prj_00000000000000000000000000")
			if err != nil {
				t.Fatal(err)
			}
			if err := copilot.ApplyBootstrap(root, plan); err != nil {
				t.Fatal(err)
			}
			timeout := 8 * time.Second
			if scenario == "uncertain-late-resolution" {
				timeout = 37 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, node, filepath.Join(root, ".github", "extensions", "teamup", "extension.mjs"))
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "COPILOT_FIXTURE_BRIDGE="+bridgeFile, "COPILOT_FIXTURE_SDK="+sdkFile, "COPILOT_FIXTURE_SCENARIO="+scenario)
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			err = cmd.Run()
			if ctx.Err() != nil {
				t.Fatalf("extension did not stop: %s", out.String())
			}
			// Protocol shutdown may be nonzero; inspect recorded boundary evidence.
			var frames []copilotBridgeFrame
			b, readErr := os.ReadFile(bridgeFile)
			if readErr != nil || json.Unmarshal(b, &frames) != nil {
				t.Fatalf("bridge evidence missing: %v output=%s", readErr, out.String())
			}
			var native struct {
				Calls   []map[string]any `json:"calls"`
				Overlap bool             `json:"overlap"`
			}
			b, readErr = os.ReadFile(sdkFile)
			if readErr != nil || json.Unmarshal(b, &native) != nil {
				t.Fatalf("SDK evidence missing: %v", readErr)
			}
			wantCalls := 1
			if scenario == "missing-send" {
				wantCalls = 0
			}
			if scenario == "arrival-order" {
				wantCalls = 2
			}
			if len(native.Calls) != wantCalls {
				t.Fatalf("session.send calls=%d want%d; frames=%+v output=%s", len(native.Calls), wantCalls, frames, out.String())
			}
			for i, input := range native.Calls {
				prompt := "mail fixture first — exact bytes"
				if i == 1 {
					prompt = "mail fixture second"
				}
				want := map[string]any{"prompt": prompt, "source": "agent-teamup", "mode": "enqueue"}
				if !reflect.DeepEqual(input, want) {
					t.Errorf("native call=%v want%v", input, want)
				}
			}
			if native.Overlap {
				t.Error("session.send calls overlapped; expected arrival-order serialization")
			}
			if len(frames) == 0 || frames[0].Kind != "hello" || frames[0].Version != 2 {
				t.Errorf("extension hello is not protocol2: %+v", frames)
			}
			var results []copilotBridgeFrame
			for _, f := range frames {
				if f.Method == "mail.land_result" {
					results = append(results, f)
				}
			}
			wantResults := wantCalls
			if scenario == "missing-send" {
				wantResults = 1
			}
			if scenario == "uncertain-late-resolution" {
				wantResults = 0
			}
			if len(results) != wantResults {
				t.Fatalf("land_result count=%d want%d; frames=%+v", len(results), wantResults, frames)
			}
			for i, f := range results {
				var p map[string]string
				if json.Unmarshal(f.Payload, &p) != nil {
					t.Fatalf("invalid result %s", f.Payload)
				}
				batch := "bat_00000000000000000000000001"
				if i == 1 {
					batch = "bat_00000000000000000000000002"
				}
				want := map[string]string{"batch_id": batch, "outcome": "accepted"}
				reason := ""
				switch scenario {
				case "reject":
					reason = "fixture refused"
				case "reject512":
					reason = strings.Repeat("x", 512)
				case "reject-no-message":
					reason = "fixture string rejection"
				case "reject-empty-reason":
					reason = "Copilot gave no reason"
				case "missing-send":
					reason = "session.send is unavailable"
				}
				if reason != "" {
					want["outcome"] = "refused"
					want["reason"] = reason
				}
				if f.Version != 2 || f.Kind != "event" || f.ID != "" || f.Error != nil || !reflect.DeepEqual(p, want) {
					t.Errorf("result=%+v payload=%s want%v", f, f.Payload, want)
				}
			}
		})
	}
}
