package copilot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// The subprocess uses the production Go encoder and pin serializer, not a
// JavaScript imitation of the connector. The fake SDK exercises the generated
// extension's actual pre-tool hook, chat.join request and native enqueue.
func TestOwnPinBoundary(t *testing.T) {
	testOwnPinModes(t, []string{"join_land", "same_pin", "changed_fresh", "changed_stale", "extra_epoch", "bad_generation", "invalid_id", "missing_fresh", "wrong_fresh", "stop_stderr", "stop_empty", "stop_late_stderr"})
}

func TestOwnSignalStopBoundary(t *testing.T) {
	testOwnPinModes(t, []string{"stop_signal_term", "stop_signal_empty", "stop_signal_int", "stop_signal_async", "stop_signal_hunglog"})
}

func TestOwnReasonBoundary(t *testing.T) {
	testOwnPinModes(t, []string{"refuse_blank_message", "refuse_unicode", "refuse_cut_space"})
}

func TestOwnStopTextBoundary(t *testing.T) {
	testOwnPinModes(t, []string{"stop_text_history", "stop_text_never_ready", "stop_text_chunked", "stop_text_partial", "stop_text_ready_empty"})
}

func TestOwnMembershipStopBoundary(t *testing.T) {
	testOwnPinModes(t, []string{"stop_membership_reset", "stop_membership_repeat"})
}

func testOwnPinModes(t *testing.T, modes []string) {
	if runtime.GOOS == "windows" {
		t.Skip("the Node bridge fixture launches an executable POSIX shell script and sends POSIX signals")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			trace := filepath.Join(root, "bridge.json")
			result := filepath.Join(root, "sdk.json")
			bridge := filepath.Join(root, "teamup")
			// os.Executable is a fixture-owned Go test binary; shell quoting preserves
			// spaces and other path bytes without interpreting them as shell code.
			shellQuote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
			if err := os.WriteFile(bridge, []byte("#!/bin/sh\nexec "+shellQuote(binary)+" -test.run '^TestOwnPinBridgeProcess$'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			module := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
			if err := os.MkdirAll(module, 0755); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(module, "package.json"), []byte(`{"type":"module","exports":{"./extension":"./extension.mjs"}}`), 0600)
			sdk := `import fs from "node:fs";
const state={calls:[],logs:[]};
const save=()=>fs.writeFileSync(process.env.COPILOT_PIN_FIXTURE_RESULT,JSON.stringify(state)); save();
export async function joinSession(options){
 const id="SESSION";
 const session={sessionId:id,on:()=>()=>{},log:async(text,options)=>{if(process.env.COPILOT_PIN_FIXTURE_MODE==="stop_signal_async")await new Promise(r=>setTimeout(r,40));state.logs.push({text,...options});save();if(process.env.COPILOT_PIN_FIXTURE_MODE==="stop_signal_hunglog")await new Promise(()=>{});},send:async(input)=>{state.calls.push(input);save();const mode=process.env.COPILOT_PIN_FIXTURE_MODE;if(mode==="refuse_blank_message")throw {message:"  ",toString:()=>"  fallback reason  "};if(mode==="refuse_unicode")throw new Error(" "+"a".repeat(511)+"😀 tail ");if(mode==="refuse_cut_space")throw new Error(" "+"a".repeat(510)+" 😀 tail ");}};
 if(process.env.COPILOT_PIN_FIXTURE_MODE.startsWith("stop_signal_"))setTimeout(()=>process.kill(process.pid,process.env.COPILOT_PIN_FIXTURE_MODE==="stop_signal_int"?"SIGINT":"SIGTERM"),100);
 if(!process.env.COPILOT_PIN_FIXTURE_MODE.startsWith("stop_")) setTimeout(async()=>{
  try{
   let permission;
   for(let i=0;i<200;i++){
    permission=await options.hooks.onPreToolUse({toolName:"teamup_join",sessionId:id},{sessionId:id});
    if(permission?.permissionDecision==="allow")break;
    await new Promise(r=>setTimeout(r,5));
   }
   if(permission?.permissionDecision!=="allow")throw new Error("join not authorized");
   const tool=options.tools.find(t=>t.name==="teamup_join");
   state.join=await tool.handler({idempotency_key:"pin-boundary"},{sessionId:id,toolName:"teamup_join",toolCallId:"join-1"});save();
  }catch(error){state.joinError=String(error);save();}
 },10);
 return session;
}
`
			sdk = strings.ReplaceAll(sdk, "SESSION", testCopilotSession)
			if err := os.WriteFile(filepath.Join(module, "extension.mjs"), []byte(sdk), 0600); err != nil {
				t.Fatal(err)
			}
			plan, err := PlanBootstrap(root, bridge, "prj_00000000000000000000000000")
			if err != nil {
				t.Fatal(err)
			}
			if err := ApplyBootstrap(root, plan); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, node, plan.Changes[0].Path)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "COPILOT_PIN_FIXTURE_CHILD=1", "COPILOT_PIN_FIXTURE_MODE="+mode, "COPILOT_PIN_FIXTURE_TRACE="+trace, "COPILOT_PIN_FIXTURE_RESULT="+result)
			started := time.Now()
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("extension=%v %s", err, output)
			}
			if strings.HasPrefix(mode, "stop_signal_") && time.Since(started) > 3*time.Second {
				t.Fatal("signal-driven shutdown exceeded bounded termination allowance")
			}
			raw, err := os.ReadFile(result)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Calls     []map[string]any
				Logs      []struct{ Text, Level string }
				Join      json.RawMessage
				JoinError string
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			containsLog := func(text string) bool {
				for _, log := range got.Logs {
					if log.Text == text && log.Level == "error" {
						return true
					}
				}
				return false
			}
			success := mode == "join_land" || mode == "same_pin" || mode == "changed_fresh"
			if success || strings.HasPrefix(mode, "refuse_") {
				if len(got.Calls) != 1 || len(got.Join) == 0 || got.JoinError != "" {
					t.Fatalf("join→membership→land failed: %s", raw)
				}
				call := got.Calls[0]
				if len(call) != 3 || call["prompt"] != "pin boundary whole body" || call["source"] != "agent-teamup" || call["mode"] != "enqueue" {
					t.Fatalf("native call=%s", raw)
				}
				b, err := os.ReadFile(trace)
				if err != nil {
					t.Fatal(err)
				}
				var wire struct {
					Joined  bool
					Receipt landResult
					Hello   json.RawMessage
					Pin     json.RawMessage
				}
				if err := json.Unmarshal(b, &wire); err != nil {
					t.Fatal(err)
				}
				expectedOutcome := "accepted"
				if strings.HasPrefix(mode, "refuse_") {
					expectedOutcome = "refused"
				}
				if !wire.Joined || wire.Receipt.BatchID != "bat_pin" || wire.Receipt.Outcome != expectedOutcome {
					t.Fatalf("wire=%s", b)
				}
				if expectedOutcome == "refused" {
					want := map[string]string{"refuse_blank_message": "fallback reason", "refuse_unicode": strings.Repeat("a", 511), "refuse_cut_space": strings.Repeat("a", 510)}[mode]
					if wire.Receipt.Reason == nil || *wire.Receipt.Reason != want {
						t.Fatalf("refusal=%s want=%q", b, want)
					}
				}
				var pin map[string]any
				json.Unmarshal(wire.Pin, &pin)
				if len(pin) != 1 || pin["member_id"] != "mem_00000000000000000000000000" {
					t.Fatalf("pin=%s", wire.Pin)
				}
				if strings.Contains(string(wire.Hello), "authority_epoch") {
					t.Fatalf("epoch in hello: %s", wire.Hello)
				}
			} else if len(got.Calls) != 0 {
				t.Fatalf("invalid/stopped bridge delivered: %s", raw)
			}
			switch mode {
			case "stop_text_history", "stop_text_never_ready", "stop_text_chunked", "stop_text_partial":
				if !containsLog("Teamup connector stopped: teamup: run Copilot connector: terminal error é") {
					t.Fatalf("last-line stop log=%s", raw)
				}
			case "changed_stale":
				if !containsLog("membership changed without a fresh explicit join") {
					t.Fatalf("continuity log=%s", raw)
				}
			case "extra_epoch", "bad_generation", "invalid_id", "missing_fresh", "wrong_fresh":
				if !containsLog("Teamup connector sent an invalid frame") {
					t.Fatalf("invalid frame log=%s", raw)
				}
			case "stop_empty", "stop_signal_empty", "stop_text_ready_empty", "stop_membership_reset", "stop_membership_repeat":
				if !containsLog("Teamup connector output closed unexpectedly") {
					t.Fatalf("empty stop log=%s", raw)
				}
			default:
				if success || strings.HasPrefix(mode, "stop_") {
					if !containsLog("Teamup connector stopped: pin boundary diagnostic") {
						t.Fatalf("stderr stop log=%s", raw)
					}
				}
			}
		})
	}
}

func TestOwnPinBridgeProcess(t *testing.T) {
	if os.Getenv("COPILOT_PIN_FIXTURE_CHILD") != "1" {
		return
	}
	// Never allow the Go test runner to print PASS into the wire stream.
	code := ownPinBridgeProcess()
	os.Exit(code)
}
func ownPinBridgeProcess() int {
	timer := time.AfterFunc(4*time.Second, func() { os.Exit(3) })
	defer timer.Stop()
	mode := os.Getenv("COPILOT_PIN_FIXTURE_MODE")
	encoder, decoder := NewEncoder(os.Stdout), NewDecoder(os.Stdin)
	var hello Frame
	if err := decoder.Decode(&hello); err != nil {
		return 2
	}
	event := func(method string, payload any) error {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		return encoder.Encode(Frame{Version: BridgeProtocolVersion, Kind: "event", Method: method, Payload: b})
	}
	if mode == "stop_text_history" || mode == "stop_text_ready_empty" {
		fmt.Fprintln(os.Stderr, "2026-10-30T03:00:00Z stale pre-join diagnostic")
		// Let the extension observe the pre-ready line before ready on the
		// separate stdout pipe. This is setup separation, not a receipt deadline.
		time.Sleep(40 * time.Millisecond)
	}
	final := "2026-10-30T03:00:01.123+00:00 teamup: run Copilot connector: terminal error é"
	if mode == "stop_text_never_ready" {
		fmt.Fprintln(os.Stderr, "stale before startup")
		fmt.Fprintln(os.Stderr, final)
		return 1
	}
	if err := event("bridge.ready", map[string]any{"adapter_id": AdapterID, "adapter_version": AdapterVersion, "native_subject": testCopilotSession, "chat_enabled": true}); err != nil {
		return 2
	}
	if strings.HasPrefix(mode, "stop_membership_") {
		membership := map[string]any{"child_generation": 1, "pinned_member": connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 9}, "fresh_join": true}
		if mode == "stop_membership_repeat" {
			if err := event("bridge.membership", membership); err != nil {
				return 2
			}
			membership["fresh_join"] = false
		}
		// The room-identity fragment invokes the existing early diagnostic log.
		// Its fake-SDK record acknowledges consumption of the stderr line, so
		// the following membership reset is ordered without a fixed delay.
		fmt.Fprintln(os.Stderr, "this conversation has not joined the Teamup room; expected_room_id is invalid")
		consumed := false
		for until := time.Now().Add(2 * time.Second); time.Now().Before(until); {
			b, _ := os.ReadFile(os.Getenv("COPILOT_PIN_FIXTURE_RESULT"))
			var state struct{ Logs []struct{ Text string } }
			if json.Unmarshal(b, &state) == nil && len(state.Logs) > 0 {
				consumed = true
				break
			}
			time.Sleep(time.Millisecond)
		}
		if !consumed {
			return 2
		}
		if err := event("bridge.membership", membership); err != nil {
			return 2
		}
		return 1
	}
	if strings.HasPrefix(mode, "stop_") {
		if strings.HasPrefix(mode, "stop_signal_") {
			var goodbye Frame
			if err := decoder.Decode(&goodbye); err != nil || goodbye.Kind != "goodbye" {
				return 2
			}
		}
		if strings.HasPrefix(mode, "stop_text_") {
			switch mode {
			case "stop_text_history":
				fmt.Fprintln(os.Stderr, "earlier post-ready error")
				fmt.Fprintln(os.Stderr, final)
				fmt.Fprintln(os.Stderr, "  ")
			case "stop_text_chunked":
				b := []byte(final + "\n")
				os.Stderr.Write(b[:len(b)-2])
				time.Sleep(10 * time.Millisecond)
				os.Stderr.Write(b[len(b)-2:])
			case "stop_text_partial":
				fmt.Fprint(os.Stderr, final)
			}
			return 1
		}
		if mode == "stop_late_stderr" {
			os.Stdout.Close()
			time.Sleep(20 * time.Millisecond)
		}
		if mode != "stop_empty" && mode != "stop_signal_empty" {
			fmt.Fprintln(os.Stderr, "pin boundary diagnostic")
		}
		return 1
	}
	pin := connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 9}
	pinWire, _ := json.Marshal(pin)
	trace := struct {
		Joined  bool
		Receipt landResult
		Hello   json.RawMessage
		Pin     json.RawMessage
	}{Hello: hello.Payload, Pin: pinWire}
	save := func() { b, _ := json.Marshal(trace); _ = os.WriteFile(os.Getenv("COPILOT_PIN_FIXTURE_TRACE"), b, 0600) }
	for {
		var frame Frame
		if err := decoder.Decode(&frame); err != nil {
			if err != io.EOF {
				fmt.Fprintln(os.Stderr, err)
			}
			save()
			return 0
		}
		if frame.Kind == "goodbye" {
			save()
			return 0
		}
		if frame.Kind == "event" && frame.Method == "mail.land_result" {
			json.Unmarshal(frame.Payload, &trace.Receipt)
			save()
			fmt.Fprintln(os.Stderr, "pin boundary diagnostic")
			return 0
		}
		if frame.Kind != "request" {
			continue
		}
		if frame.Method == "chat.join" {
			trace.Joined = true
			membership := map[string]any{"child_generation": 1, "pinned_member": pin, "fresh_join": true}
			switch mode {
			case "extra_epoch":
				membership["pinned_member"] = map[string]any{"member_id": pin.MemberID, "authority_epoch": 9}
			case "bad_generation":
				membership["child_generation"] = 2
			case "invalid_id":
				membership["pinned_member"] = map[string]any{"member_id": "wrong"}
			case "missing_fresh":
				delete(membership, "fresh_join")
			case "wrong_fresh":
				membership["fresh_join"] = "true"
			}
			if err := event("bridge.membership", membership); err != nil {
				return 2
			}
			if mode == "same_pin" || mode == "changed_stale" || mode == "changed_fresh" {
				if mode != "same_pin" {
					membership["pinned_member"] = connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000004"}
				}
				membership["fresh_join"] = mode == "changed_fresh"
				if err := event("bridge.membership", membership); err != nil {
					return 2
				}
			}
		}
		if err := encoder.Encode(Frame{Version: BridgeProtocolVersion, Kind: "response", ID: frame.ID, Payload: json.RawMessage(`{}`)}); err != nil {
			return 2
		}
		if frame.Method == "chat.join" {
			if err := encoder.land(landPayload{ctx: context.Background(), BatchID: "bat_pin", Prompt: "pin boundary whole body"}); err != nil {
				return 2
			}
		}
	}
}
