package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These are developer unit tests of the generated extension with a fake SDK.
// Native capacity and app behaviour remain the recorded probes/acceptance.
func TestOwnExtensionLandingOutcomes(t *testing.T) {
	for _, mode := range []string{"accepted", "rejected", "string_error", "long_error", "missing", "timeout", "late", "serial", "content", "old_wake", "policy_hint"} {
		t.Run(mode, func(t *testing.T) { runOwnExtensionOutcome(t, mode) })
	}
}

func runOwnExtensionOutcome(t *testing.T, mode string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	root := t.TempDir()
	bridgeResult, sdkResult := filepath.Join(root, "receipts.json"), filepath.Join(root, "calls.json")
	bridge := filepath.Join(root, "teamup")
	bridgeSource := `#!NODE
const fs = require("node:fs");
const rl = require("node:readline").createInterface({input:process.stdin});
const receipts = [];
const event = (method,payload) => process.stdout.write(JSON.stringify({version:2,kind:"event",method,payload})+"\n");
rl.on("line", line => {
 const frame = JSON.parse(line);
 if (frame.kind === "hello") {
  event("bridge.ready",{adapter_id:"teamup.copilot",adapter_version:"1",native_subject:frame.payload.session_id,chat_enabled:true});
  const first = {batch_id:"bat_first",prompt:"FMT-31 exact body é"};
  if (process.env.P4E_MODE === "content") first.content = "removed field";
  if (process.env.P4E_MODE === "old_wake") event("mailbox.wake",{prompt:"obsolete"});
  else if (process.env.P4E_MODE === "policy_hint") event("room.instructions.changed",{prompt:"obsolete"});
  else event("mail.land",first);
  if (process.env.P4E_MODE === "serial") event("mail.land",{batch_id:"bat_second",prompt:"second body"});
  if (process.env.P4E_MODE !== "serial") setTimeout(()=>event("mail.land",{}),150);
 } else if (frame.kind === "event" && frame.method === "mail.land_result") {
  receipts.push(frame.payload);
  // Serialization finishes on evidence, never an elapsed-time guess.
  if (process.env.P4E_MODE === "serial" && receipts.length === 2) event("mail.land",{});
 }
 else if (frame.kind === "request") process.stdout.write(JSON.stringify({version:2,kind:"response",id:frame.id,payload:{}})+"\n");
 else if (frame.kind === "goodbye") { fs.writeFileSync(process.env.P4E_RECEIPTS,JSON.stringify(receipts)); process.exit(0); }
});
`
	bridgeSource = strings.Replace(bridgeSource, "NODE", node, 1)
	if err := os.WriteFile(bridge, []byte(bridgeSource), 0700); err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(module, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "package.json"), []byte(`{"type":"module","exports":{"./extension":"./extension.mjs"}}`), 0644); err != nil {
		t.Fatal(err)
	}
	sdk := `import fs from "node:fs";
export async function joinSession() {
 const calls = []; let active=0;
 fs.writeFileSync(process.env.P4E_CALLS,JSON.stringify({calls,overlap:false}));
 const session = {sessionId:"SESSION",log:async()=>{},on:()=>()=>{}};
 if(process.env.P4E_MODE !== "missing") session.send = async (input) => {
  const overlap = active++ > 0;
  calls.push(input);
  fs.writeFileSync(process.env.P4E_CALLS,JSON.stringify({calls,overlap}));
  const mode = process.env.P4E_MODE;
  if (mode === "rejected") throw new Error("native rejected");
  if (mode === "string_error") throw "plain rejection";
  if (mode === "long_error") throw new Error("é".repeat(400));
  if (mode === "timeout") return new Promise(()=>{});
  if (mode === "serial") await new Promise(resolve=>setImmediate(resolve));
  else await new Promise(resolve=>setTimeout(resolve,mode === "late" ? 70 : 10));
  active--;
  return {get messageId(){throw new Error("native return must not be read");}};
 };
 return session;
}
`
	sdk = strings.Replace(sdk, "SESSION", testCopilotSession, 1)
	if err := os.WriteFile(filepath.Join(module, "extension.mjs"), []byte(sdk), 0644); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, bridge, "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	// Serialization keeps the production deadline and shuts down after both
	// receipts. Other outcome cases retain their accelerated native timer.
	source, err := os.ReadFile(plan.Changes[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(source, []byte("setTimeout(() => resolve(expired), 30000)")) {
		t.Fatal("native timeout not frozen at 30000 ms")
	}
	if mode != "serial" {
		source = bytes.Replace(source, []byte("setTimeout(() => resolve(expired), 30000)"), []byte("setTimeout(() => resolve(expired), 25)"), 1)
		if err := os.WriteFile(plan.Changes[0].Path, source, 0644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "P4E_MODE="+mode, "P4E_RECEIPTS="+bridgeResult, "P4E_CALLS="+sdkResult)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("extension: %v\n%s", err, output)
	}
	raw, err := os.ReadFile(bridgeResult)
	if err != nil {
		t.Fatal(err)
	}
	var receipts []map[string]any
	if err := json.Unmarshal(raw, &receipts); err != nil {
		t.Fatal(err)
	}
	rawCalls, err := os.ReadFile(sdkResult)
	if err != nil {
		t.Fatal(err)
	}
	var observed struct {
		Calls   []map[string]any
		Overlap bool
	}
	if err := json.Unmarshal(rawCalls, &observed); err != nil {
		t.Fatal(err)
	}
	if observed.Overlap {
		t.Fatalf("native calls overlapped: %s", rawCalls)
	}
	noCalls := mode == "missing" || mode == "content" || mode == "old_wake" || mode == "policy_hint"
	wantCalls := 1
	if noCalls {
		wantCalls = 0
	}
	if mode == "serial" {
		wantCalls = 2
	}
	if len(observed.Calls) != wantCalls {
		t.Fatalf("calls=%s", rawCalls)
	}
	for i, call := range observed.Calls {
		prompt := "FMT-31 exact body é"
		if i == 1 {
			prompt = "second body"
		}
		if len(call) != 3 || call["prompt"] != prompt || call["source"] != "agent-teamup" || call["mode"] != "enqueue" {
			t.Fatalf("native argument=%s", rawCalls)
		}
	}
	wantReceipts := 1
	if mode == "timeout" || mode == "late" || mode == "content" || mode == "old_wake" || mode == "policy_hint" {
		wantReceipts = 0
	}
	if mode == "serial" {
		wantReceipts = 2
	}
	if len(receipts) != wantReceipts {
		t.Fatalf("receipts=%s", raw)
	}
	for i, receipt := range receipts {
		id := "bat_first"
		if i == 1 {
			id = "bat_second"
		}
		if receipt["batch_id"] != id {
			t.Fatalf("wrong receipt correlation: %s", raw)
		}
		reason := ""
		switch mode {
		case "rejected":
			reason = "native rejected"
		case "string_error":
			reason = "plain rejection"
		case "long_error":
			reason = strings.Repeat("é", 256)
		case "missing":
			reason = "session.send is unavailable"
		}
		if reason != "" {
			if len(receipt) != 3 || receipt["outcome"] != "refused" || receipt["reason"] != reason {
				t.Fatalf("refusal=%s", raw)
			}
		} else if len(receipt) != 2 || receipt["outcome"] != "accepted" {
			t.Fatalf("acceptance=%s", raw)
		}
	}
}
