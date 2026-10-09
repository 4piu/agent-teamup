package amp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestGeneratedAmpHostKeepsPinsAcrossChildReplacementAndSubjectSwitch(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node required")
	}
	root := t.TempDir()
	body, err := renderPlugin("/fixture/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(root, "teamup.ts")
	if err := os.WriteFile(plugin, body, 0600); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(root, "driver.mjs")
	source := `import cp from "node:child_process";
import { EventEmitter } from "node:events";
import { syncBuiltinESMExports } from "node:module";
import { pathToFileURL } from "node:url";
const oldPin = { member_id:"mem_00000000000000000000000000", authority_epoch:3 };
const newPin = { member_id:"mem_00000000000000000000000004", authority_epoch:1 };
const children = [];
cp.spawn = () => {
  const child = new EventEmitter(); children.push(child);
  child.stdout = new EventEmitter(); child.stderr = new EventEmitter();
  child.exitCode = null; child.signalCode = null;
  child.output = frame => child.stdout.emit("data", Buffer.from(JSON.stringify(frame)+"\n"));
  child.kill = () => { child.exitCode = 0; child.emit("exit", 0, null); return true; };
  child.membership = (pin, fresh=false) => child.output({kind:"membership", child_generation:child.hello.child_generation, pinned_member:pin, fresh_join:fresh});
  child.stdin = { end() { child.kill(); }, write(line) {
    const frame = JSON.parse(line);
    if (frame.kind === "hello") {
      child.hello = frame;
      queueMicrotask(() => child.output({kind:"ready",native_subject:frame.native_subject}));
    } else if (frame.kind === "tool_request") {
      if (frame.method === "join") child.membership(newPin, frame.input.idempotency_key === "fresh");
      else child.membership(child.hello.pinned_member ?? oldPin);
      if (child.exitCode === null) child.output({kind:"tool_response",id:frame.id,result:{ok:true}});
    }
    return true;
  }};
  return child;
};
syncBuiltinESMExports();
const plugin = (await import(pathToFileURL(process.argv[2]))).default;
const tools = new Map(), events = new Map(), disposers = [];
plugin({registerTool:tool=>tools.set(tool.name,tool),on:(name,fn)=>events.set(name,fn),onDispose:fn=>disposers.push(fn)});
const a = {id:"T-f9941a55-3765-421e-972f-05dc1138c3a3",parentThreadID:async()=>null};
const b = {id:"T-29941a55-3765-421e-972f-05dc1138c3a3",parentThreadID:async()=>null};
const call = (name,thread=a,input={}) => tools.get("teamup_"+name).execute(input,{thread});
const equal = (got,want) => { if (JSON.stringify(got)!==JSON.stringify(want)) throw new Error(JSON.stringify({got,want})); };
await call("status");
const first = children.at(-1); equal(first.hello.pinned_member,undefined); first.kill();
await call("status");
const second = children.at(-1); equal(second.hello.pinned_member,oldPin);
if (second.hello.child_generation !== 2) throw new Error("generation did not advance");
first.membership(newPin,true); // A dead old child cannot change the host owner.
let rejected = false;
try { await call("join",a,{idempotency_key:"replay"}); } catch { rejected = true; }
if (!rejected) throw new Error("replayed join replaced pin");
await call("status"); equal(children.at(-1).hello.pinned_member,oldPin);
await call("status",b); equal(children.at(-1).hello.pinned_member,undefined);
await call("join",a,{idempotency_key:"fresh"});
const currentA = children.findLast(c=>c.hello.native_subject===a.id && c.exitCode===null); currentA.kill();
await call("status",a); equal(children.at(-1).hello.pinned_member,newPin);
second.membership(oldPin,true);
children.at(-1).kill(); await call("status",a); equal(children.at(-1).hello.pinned_member,newPin);
await Promise.all(disposers.map(fn=>fn()));
process.stdout.write("pins verified");
`
	if err := os.WriteFile(driver, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, "--experimental-strip-types", driver, plugin)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("host fixture: %v\n%s", err, output)
	}
}
