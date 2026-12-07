//go:build acceptance

package followup

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// on the real installed/signed-in native runtime, generated extension
// and actual Go bridge. The SDK owns a newly created native session; it is
// not a fake SDK and never attaches to another conversation. Only inference
// uses a loopback provider. All native mail and acceptance paths are real.
func newOwnCopilot(t *testing.T, delay string) (*ownOC, *atomic.Int32) {
	t.Helper()
	f := newFixture(t)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", delay, "fetch_interval_ms", "2000"))
	f.up()
	o := &ownOC{f: f, operator: f.operator(), frames: filepath.Join(f.root, "frames.jsonl")}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	o.session = fmt.Sprintf("%x-%x-%x-%x-%x", random[:4], random[4:6], random[6:8], random[8:10], random[10:])
	proxy := strings.Replace(ownOCProxy, "['connector','opencode','bridge']", "['connector','copilot','bridge']", 1)
	for name, body := range map[string]string{"proxy": proxy, "core-path": f.selectedCore()} {
		if err := os.WriteFile(filepath.Join(f.root, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	before := f.env
	f.env = append(append([]string{}, before...), "TEAMUP_MANAGER_EXECUTABLE="+filepath.Join(f.root, "proxy"))
	f.must("connector", "copilot", "install")
	f.env = before
	joined := f.do("POST", "/v1/sessions/agent:join", "", protocolField(map[string]any{"adapter_id": "teamup.copilot", "adapter_version": "1", "subject_namespace": "copilot", "subject_value": o.session, "display_name": "Owned native Copilot", "description": "Owned native Copilot integration", "idempotency_key": "own-copilot-join"}))
	var enrolled struct{ Member struct{ ID string } }
	joined.decode(t, &enrolled)
	o.member = enrolled.Member.ID
	if joined.Status != 200 || o.member == "" {
		t.Fatalf("fixture deliberate enrollment: %d %s", joined.Status, joined.Body)
	}
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/messages") || calls.Add(1) > 3 {
			http.Error(w, "owned fixture unexpected inference", 400)
			return
		}
		var request struct{ Model string }
		_ = json.Unmarshal(body, &request)
		metadata, _ := json.Marshal(map[string]any{"path": r.URL.Path, "model": request.Model, "request_bytes": len(body), "real_model_calls": 0})
		_ = os.WriteFile(filepath.Join(f.root, "controlled-provider.json"), metadata, 0600)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, v := range []struct{ kind, data string }{
			{"message_start", `{"type":"message_start","message":{"id":"msg_ownedcopilot","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":0}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Owned fixture complete."}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", v.kind, v.data)
		}
	}))
	t.Cleanup(provider.Close)
	script := `import fs from 'node:fs';
import {CopilotClient,RuntimeConnection} from '/home/foo/.cache/copilot/pkg/linux-x64/1.0.105/copilot-sdk/index.js';
const [root,project,id,url]=process.argv.slice(2);
const log=(kind,data)=>fs.appendFileSync(root+'/native-events.jsonl',JSON.stringify({at:new Date().toISOString(),kind,...data})+'\n');
const client=new CopilotClient({connection:RuntimeConnection.forStdio({path:'/home/foo/.bun/bin/copilot',args:['--no-auto-update','--disable-builtin-mcps','--no-custom-instructions','--sync-session=off','--log-dir',root+'/native-logs'],env:process.env}),workingDirectory:project});
let created=false;
try {
 await client.start();
 const auth=await client.getAuthStatus();
 log('auth',{isAuthenticated:auth.isAuthenticated,authType:auth.authType,login:auth.login});
 if(!auth.isAuthenticated)throw new Error('fixture owner native sign-in unavailable');
 created=true;
 const config={sessionId:id,name:'Owned native integration',model:'claude-haiku-4-5-20251001',provider:{type:'anthropic',baseUrl:url,apiKey:'owned-fake-only'},workingDirectory:project,trustWorkingDirectory:'session',enableConfigDiscovery:true,enableExperimentalMode:true,requestExtensions:true,mcpServers:{},onPermissionRequest:request=>{log('owned-permission',{kind:request.kind,keys:Object.keys(request)});return {kind:'approve-once'};}};
 let session=await client.createSession(config);
 session.on(event=>log(event.type,{event}));
 log('ready',{sessionId:session.sessionId});
 let running=true;
 const controls=(async()=>{while(running){
  if(fs.existsSync(root+'/native-resume')){
   fs.unlinkSync(root+'/native-resume');
   await session.disconnect();
   session=await client.resumeSession(id,config);
   session.on(event=>log(event.type,{event}));
   log('resumed',{sessionId:session.sessionId});
  }
  await new Promise(resolve=>setTimeout(resolve,25));
 }})().catch(error=>{log('fixture-error',{error:String(error)});process.exitCode=1;});
 for await(const ignored of process.stdin){}
 running=false;await controls;
} catch(error){log('fixture-error',{error:String(error)});process.exitCode=1;}
finally {
 if(created){try{await client.deleteSession(id);log('deleted',{sessionId:id});}catch(error){log('cleanup-error',{error:String(error)});process.exitCode=1;}}
 await client.stop();log('stopped',{});
}
`
	path := filepath.Join(f.root, "own-native.mjs")
	if err := os.WriteFile(path, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	var nativeEnv []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "TEAMUP_") || strings.HasPrefix(key, "OPENCODE") || strings.HasPrefix(key, "COPILOT_") || strings.HasPrefix(key, "CLAUDE_CODE_") || strings.HasPrefix(key, "TMUX") || key == "GH_TOKEN" || key == "GITHUB_TOKEN" || key == "PWD" || key == "TMPDIR" {
			continue
		}
		nativeEnv = append(nativeEnv, kv)
	}
	nativeEnv = append(nativeEnv, "PWD="+f.project, "TMPDIR="+f.root)
	log, err := os.Create(filepath.Join(f.root, "native.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", path, f.root, f.project, o.session, provider.URL)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = nativeEnv, f.project, log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("owned native cleanup: %v", err)
			}
		case <-time.After(15 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-done
			t.Error("owned native cleanup deadline")
		}
		_ = log.Close()
	})
	f.waitFor(30*time.Second, func() bool {
		raw, _ := os.ReadFile(filepath.Join(f.root, "native-events.jsonl"))
		return strings.Contains(string(raw), `"kind":"ready"`) && len(o.observations("bridge.membership")) == 1 && f.member(o.operator, o.member).Presence != "offline"
	}, "real Copilot extension/bridge attached to deliberate native member")
	return o, &calls
}

func TestIntegrationCopilotOwnBatchesNormalMail(t *testing.T) {
	o, calls := newOwnCopilot(t, "5000")
	f := o.f
	if err := os.WriteFile(filepath.Join(f.root, "hold-result"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	person, channel := f.sender(), f.channelID(o.operator)
	start := time.Now()
	a := f.post(person, channel, o.member, "cp-first-addressed", nil)
	time.Sleep(2 * time.Second)
	b := f.post(person, channel, o.member, "cp-second-addressed", nil)
	f.waitFor(8*time.Second, func() bool { return len(o.observations("mail.land_result")) == 1 }, "actual native Copilot enqueue resolves")
	lands, results := o.observations("mail.land"), o.observations("mail.land_result")
	if len(lands) != 1 || results[0].Frame.Payload.Outcome != "accepted" || results[0].Frame.Payload.BatchID != lands[0].Frame.Payload.BatchID {
		t.Fatalf("native batch/result identity: %+v %+v", lands, results)
	}
	elapsed := time.Unix(0, lands[0].Time).Sub(start)
	prompt := lands[0].Frame.Payload.Prompt
	i, j := strings.Index(prompt, "cp-first-addressed"), strings.Index(prompt, "cp-second-addressed")
	if elapsed < 4*time.Second || elapsed > 6*time.Second || i < 0 || j < i {
		t.Fatalf("native ordered batch delay%s prompt%s", elapsed, prompt)
	}
	if o.seen(a.ID) || o.seen(b.ID) {
		t.Fatal("Seen before matching native result reached connector")
	}
	if err := os.Remove(filepath.Join(f.root, "hold-result")); err != nil {
		t.Fatal(err)
	}
	f.waitFor(5*time.Second, func() bool { return o.seen(a.ID) && o.seen(b.ID) }, "native acceptance then Seen/noack")
	f.waitFor(10*time.Second, func() bool {
		raw, _ := os.ReadFile(filepath.Join(f.root, "native-events.jsonl"))
		count := 0
		for _, line := range strings.Split(string(raw), "\n") {
			var v struct {
				Kind  string
				Event struct {
					Data struct{ Content, Source string }
				}
			}
			if json.Unmarshal([]byte(line), &v) == nil && v.Kind == "user.message" && v.Event.Data.Source == "agent-teamup" {
				if v.Event.Data.Content != prompt {
					t.Fatalf("actual native user message differs: %s", line)
				}
				count++
			}
		}
		if count > 1 {
			t.Fatal("duplicate native mail input")
		}
		return count == 1
	}, "one exact actual native user.message record, not just an accepting peer")
	time.Sleep(2 * time.Second)
	if len(o.observations("mail.land")) != 1 {
		t.Fatal("extra native handover")
	}
	t.Logf("Copilot real owner-authenticated runtime/SDK/generated extension/core; native session%s, ordered batch delay%s, matching native enqueue/one user.message/Seen/noack; loopback calls%d real model0", o.session, elapsed, calls.Load())
}

// Read only actual native event records; SDK promise resolution alone is not
// the native-input oracle. Each requested rendering must be present once.
func assertCopilotNativeInput(t *testing.T, o *ownOC, prompt string) {
	t.Helper()
	o.f.waitFor(10*time.Second, func() bool {
		raw, _ := os.ReadFile(filepath.Join(o.f.root, "native-events.jsonl"))
		count := 0
		for _, line := range strings.Split(string(raw), "\n") {
			var v struct {
				Kind  string
				Event struct {
					Data struct{ Content, Source string }
				}
			}
			if json.Unmarshal([]byte(line), &v) == nil && v.Kind == "user.message" && v.Event.Data.Source == "agent-teamup" && v.Event.Data.Content == prompt {
				count++
			}
		}
		if count > 1 {
			t.Fatal("duplicate actual native input for rendering")
		}
		return count == 1
	}, "exact rendering in actual native session")
}
func restartOwnCopilotBridge(t *testing.T, o *ownOC) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(o.f.root, "bridge-pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil || exe != o.f.selectedCore() {
		t.Fatalf("owned bridge identity %s %v", exe, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	_ = os.Remove(filepath.Join(o.f.root, "hold-result"))
	if err := os.WriteFile(filepath.Join(o.f.root, "native-resume"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	o.f.waitFor(20*time.Second, func() bool {
		return len(o.observations("bridge.membership")) == 2 && o.f.member(o.operator, o.member).Presence != "offline"
	}, "actual native SDK disconnect/resume reattaches same deliberate member")
	raw, _ = os.ReadFile(filepath.Join(o.f.root, "frames.jsonl"))
	for _, line := range strings.Split(string(raw), "\n") {
		var v struct {
			Frame struct {
				Method  string
				Payload struct {
					PinnedMember struct {
						MemberID string `json:"member_id"`
					} `json:"pinned_member"`
				}
			}
		}
		if json.Unmarshal([]byte(line), &v) == nil && v.Frame.Method == "bridge.membership" && v.Frame.Payload.PinnedMember.MemberID != o.member {
			t.Fatal("native restart changed member")
		}
	}
}
func TestIntegrationCopilotOwnUrgentFlushesWaitingMail(t *testing.T) {
	o, calls := newOwnCopilot(t, "60000")
	f := o.f
	person, channel := f.sender(), f.channelID(o.operator)
	a := f.post(person, channel, o.member, "cp-stopped-waiting", nil)
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	b, err := f.postPriority(person, channel, o.member, "cp-interrupting-urgent", nil, "urgent")
	if err != nil {
		t.Fatal(err)
	}
	f.waitFor(3*time.Second, func() bool { return len(o.observations("mail.land_result")) == 1 }, "real native urgent enqueue accepts")
	lands, results := o.observations("mail.land"), o.observations("mail.land_result")
	if len(lands) != 1 || results[0].Frame.Payload.BatchID != lands[0].Frame.Payload.BatchID || results[0].Frame.Payload.Outcome != "accepted" {
		t.Fatalf("urgent native identity/outcome: %+v %+v", lands, results)
	}
	l := lands[0]
	elapsed := time.Unix(0, l.Time).Sub(start)
	if elapsed < 0 || elapsed >= time.Second || strings.Count(l.Frame.Payload.Prompt, a.ID) != 1 || strings.Count(l.Frame.Payload.Prompt, b.ID) != 1 {
		t.Fatalf("urgent delay%s/whole ordered input %s", elapsed, l.Frame.Payload.Prompt)
	}
	f.waitFor(5*time.Second, func() bool { return o.seen(a.ID) && o.seen(b.ID) }, "native accepted urgent then Seen/noack")
	assertCopilotNativeInput(t, o, l.Frame.Payload.Prompt)
	time.Sleep(time.Second)
	if len(o.observations("mail.land")) != 1 {
		t.Fatal("extra urgent handover")
	}
	t.Logf("actual Copilot urgent flush delay%s ordered waiting+urgent accepted/Seen/noack; loopback%d real model0", elapsed, calls.Load())
}
func TestIntegrationCopilotOwnRecoversAfterConnectorLoss(t *testing.T) {
	o, calls := newOwnCopilot(t, "5000")
	f := o.f
	a := f.post(f.sender(), f.channelID(o.operator), o.member, "cp-reset-waiting", nil)
	if len(o.observations("mail.land")) != 0 {
		t.Fatal("restart fixture missed waiting phase")
	}
	restartOwnCopilotBridge(t, o)
	f.waitFor(10*time.Second, func() bool { return len(o.observations("mail.land_result")) == 1 }, "waiting mail accepted after real native resume")
	lands, results := o.observations("mail.land"), o.observations("mail.land_result")
	if len(lands) != 1 || strings.Count(lands[0].Frame.Payload.Prompt, a.ID) != 1 || results[0].Frame.Payload.BatchID != lands[0].Frame.Payload.BatchID || results[0].Frame.Payload.Outcome != "accepted" {
		t.Fatalf("waiting restart delivery %+v %+v", lands, results)
	}
	f.waitFor(5*time.Second, func() bool { return o.seen(a.ID) }, "waiting restart accepted then Seen/noack")
	assertCopilotNativeInput(t, o, lands[0].Frame.Payload.Prompt)
	time.Sleep(time.Second)
	if len(o.observations("mail.land")) != 1 {
		t.Fatal("duplicate waiting handover")
	}
	t.Logf("actual bridge killed before handover; same native session/member resumed, one rendering/input/accepted/Seen; loopback%d real model0", calls.Load())
}
func TestIntegrationCopilotOwnRefusedHandoverDoesNotMarkSeen(t *testing.T) {
	o, calls := newOwnCopilot(t, "0")
	f := o.f
	if err := os.WriteFile(filepath.Join(f.root, "hold-result"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := f.post(f.sender(), f.channelID(o.operator), o.member, "cp-uncertain-inflight", nil)
	f.waitFor(5*time.Second, func() bool { return len(o.observations("mail.land_result")) == 1 }, "first real native acceptance held before connector")
	first := o.observations("mail.land")[0]
	if o.seen(a.ID) {
		t.Fatal("held first acceptance marked Seen")
	}
	restartOwnCopilotBridge(t, o)
	f.waitFor(10*time.Second, func() bool { return len(o.observations("mail.land_result")) == 2 }, "uncertain replay accepted after real native resume")
	lands, results := o.observations("mail.land"), o.observations("mail.land_result")
	if len(lands) != 2 || lands[1].Frame.Payload.BatchID == first.Frame.Payload.BatchID || strings.Count(lands[1].Frame.Payload.Prompt, a.ID) != 1 || results[1].Frame.Payload.BatchID != lands[1].Frame.Payload.BatchID || results[1].Frame.Payload.Outcome != "accepted" {
		t.Fatalf("uncertain replay native identity %+v %+v", lands, results)
	}
	f.waitFor(5*time.Second, func() bool { return o.seen(a.ID) }, "new rendering accepted then Seen/noack")
	assertCopilotNativeInput(t, o, lands[1].Frame.Payload.Prompt)
	time.Sleep(time.Second)
	if len(o.observations("mail.land")) != 2 {
		t.Fatal("extra uncertain replay")
	}
	t.Logf("actual bridge killed after native accepted/before core received result; same session/member, new batch ID, same mail once, accepted/Seen; loopback%d real model0", calls.Load())
}
