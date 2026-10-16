package opencodebootstrap

import (
	"strings"
	"testing"
)

func TestGeneratedOpenCodePolicyHintsUseIdleQueueOnlyWithoutRetry(t *testing.T) {
	connector := strings.Replace(wakeFakeConnector, `else if (frame.method === "chat.status") reply(frame.id, "Teamup status <rendered> & \"verbatim\"");`, `else if (frame.method === "chat.status") {
 output({version:1,kind:"event",method:"room.instructions.changed",payload:{prompt:'Room instructions changed; call read_instructions {"room":true}.'}});
 reply(frame.id, "Teamup status <rendered> & \"verbatim\"");
 }`, 1)
	driver := strings.Replace(wakeDriver, `const nativeCalls = [];`, `const nativeCalls = [];
const events=[]; let notify;
const emit=async(type)=>{events.push({type,data:{sessionID}});notify?.(); await new Promise(r=>setTimeout(r,15));};`, 1)
	driver = strings.Replace(driver, `event: { subscribe: ({ signal }) => ({ async *[Symbol.asyncIterator]() { await new Promise((resolve) => signal.addEventListener("abort", resolve, { once: true })); } }) },`, `event: { subscribe: ({signal}) => ({async *[Symbol.asyncIterator](){
 while(!signal.aborted){if(events.length){yield events.shift();continue;}await new Promise(r=>{notify=r;signal.addEventListener("abort",r,{once:true});});}
 }}) },`, 1)
	driver = strings.Replace(driver, `const want = Number(process.env.TEAMUP_TEST_EXPECTED_CALLS);`, `
await call("status"); await new Promise(r=>setTimeout(r,20));
if(nativeCalls.length) throw new Error("unknown activity policy hint submitted");
await emit("session.execution.succeeded");
await call("status"); await new Promise(r=>setTimeout(r,30));
if(nativeCalls.length!==1||nativeCalls[0].delivery!=="queue"||!nativeCalls[0].text.includes('"room":true')) throw new Error("idle policy did not use content-free queue");
await emit("session.execution.started");
await call("status"); await new Promise(r=>setTimeout(r,30));
if(nativeCalls.length!==1) throw new Error("busy policy interrupted the turn");
const want = Number(process.env.TEAMUP_TEST_EXPECTED_CALLS);`, 1)
	if connector == wakeFakeConnector || driver == wakeDriver {
		t.Fatal("fixture substitutions failed")
	}
	for _, env := range [][]string{nil, {"TEAMUP_TEST_NATIVE_FAILS=yes"}} {
		got := runWakeSourceFixture(t, connector, driver, `[]`, 1, env...)
		if len(got.NativeCalls) != 1 {
			t.Fatalf("policy hints retried: %+v", got.NativeCalls)
		}
	}
}
