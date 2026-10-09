package opencodebootstrap

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestGeneratedOpenCodeHostKeepsPinAcrossEnsureBridgeReplacement(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node required")
	}
	root := t.TempDir()
	body, err := renderPlugin("/fixture/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	plugin, driver := filepath.Join(root, "plugin.mjs"), filepath.Join(root, "driver.mjs")
	if err := os.WriteFile(plugin, body, 0600); err != nil {
		t.Fatal(err)
	}
	source := `import cp from "node:child_process";
import { EventEmitter } from "node:events";
import { syncBuiltinESMExports } from "node:module";
import { pathToFileURL } from "node:url";
const oldPin={member_id:"mem_00000000000000000000000000",authority_epoch:3};
const newPin={member_id:"mem_00000000000000000000000004",authority_epoch:1};
const children=[];
cp.spawn=()=>{
  const c=new EventEmitter(); children.push(c); c.stdout=new EventEmitter();c.stderr=new EventEmitter();c.stdin=new EventEmitter();
  c.exitCode=null;c.signalCode=null;c.stdin.destroyed=false;c.stdin.writable=true;
  c.output=f=>c.stdout.emit("data",Buffer.from(JSON.stringify(f)+"\n"));
  c.kill=()=>{if(c.exitCode!==null)return; c.exitCode=0;c.emit("exit",0,null);};
  c.membership=(pin,fresh=false)=>c.output({version:1,kind:"event",method:"bridge.membership",payload:{child_generation:c.hello.child_generation,pinned_member:pin,fresh_join:fresh}});
  c.stdin.end=line=>{if(line)c.stdin.write(line);else c.kill();};
  c.stdin.write=line=>{
    const f=JSON.parse(line);
    if(f.kind==="hello") {c.hello=f.payload;queueMicrotask(()=>c.output({version:1,kind:"event",method:"bridge.ready",payload:{adapter_id:"teamup.opencode",adapter_version:"1",native_subject:c.hello.session_id,chat_enabled:true}}));}
    else if(f.kind==="goodbye")c.kill();
    else if(f.kind==="request") {
      if(f.method==="chat.join")c.membership(newPin,f.payload.idempotency_key==="fresh");
      else if(f.method==="chat.status")c.membership(c.hello.pinned_member??oldPin);
      if(c.exitCode===null)c.output({version:1,kind:"response",id:f.id,payload:f.method==="delivery.claim"?{input:null}:{ok:true}});
    }
    return true;
  };return c;
};
syncBuiltinESMExports();
const plugin=(await import(pathToFileURL(process.argv[2]))).default;
const tools=new Map();
const ctx={location:{project:{canonical:process.cwd()}},
 session:{get:async({sessionID})=>({id:sessionID}),hook:async()=>({dispose:async()=>{}})},
 tool:{transform:async fn=>{fn({namespace(){},add:d=>tools.set(d.name,d)});return {dispose:async()=>{}};}},
 event:{subscribe:({signal})=>({async *[Symbol.asyncIterator](){await new Promise(r=>signal.addEventListener("abort",r,{once:true}));}})}
};
const cleanup=await plugin.setup(ctx);
const a="ses_0123456789abcdefghijklmnop", b="ses_1123456789abcdefghijklmnop";
const call=(name,sessionID=a,input={})=>tools.get(name).execute(input,{sessionID,signal:new AbortController().signal});
const eq=(a,b)=>{if(JSON.stringify(a)!==JSON.stringify(b))throw new Error(JSON.stringify({got:a,want:b}));};
try {
 await call("status");const first=children.at(-1);eq(first.hello.pinned_member,undefined);first.kill();
 await call("status");const second=children.at(-1);eq(second.hello.pinned_member,oldPin);
 if(second.hello.child_generation!==2)throw new Error("generation not advanced");
 first.membership(newPin,true);
 let refused=false;try{await call("join",a,{idempotency_key:"replay"});}catch{refused=true;}
 if(!refused)throw new Error("replay replaced pin");
 await call("status");eq(children.at(-1).hello.pinned_member,oldPin);
 await call("status",b);eq(children.at(-1).hello.pinned_member,undefined);
 await call("join",a,{idempotency_key:"fresh"});
 children.findLast(c=>c.hello.session_id===a&&c.exitCode===null).kill();
 await call("status");eq(children.at(-1).hello.pinned_member,newPin);
 second.membership(oldPin,true);children.at(-1).kill();
 await call("status");eq(children.at(-1).hello.pinned_member,newPin);
} finally {await cleanup();}
process.stdout.write("pins verified");
`
	if err := os.WriteFile(driver, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, driver, plugin)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("host fixture: %v\n%s", err, output)
	}
}
