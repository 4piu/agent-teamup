//go:build acceptance

package followup

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// I-2/I-4 (system/connector §4.2/§5, p4d-own-cases.md): real installed
// plugin, real user-owned native server, real bridge/core and native inbox.
// The bridge transport proxy only records frames and withholds results;
// it never substitutes a native API or modifies the installed plugin.
type ownOC struct {
	f                                                *fixture
	url, password, session, member, operator, frames string
	cmd                                              *exec.Cmd
}

func (o *ownOC) request(method, path string, input any) (int, json.RawMessage) {
	o.f.t.Helper()
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			o.f.t.Fatal(err)
		}
		body = strings.NewReader(string(raw))
	}
	req, err := http.NewRequest(method, o.url+path, body)
	if err != nil {
		o.f.t.Fatal(err)
	}
	req.SetBasicAuth("opencode", o.password)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return 0, json.RawMessage(fmt.Sprintf("%q", err.Error()))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		o.f.t.Fatal(err)
	}
	return resp.StatusCode, raw
}

// The executable selected at connector install is a transparent transport
// proxy for the exact selected core. The test controls only result loss.
const ownOCProxy = `#!/usr/bin/python3
import sys,os,threading,json,time,pathlib,ctypes,signal
root=pathlib.Path(__file__).parent
core=(root/'core-path').read_text()
if sys.argv[1:] != ['connector','opencode','bridge']:
 os.execv(core,[core,*sys.argv[1:]])
(root/'bridge-pid').write_text(str(os.getpid()))
incoming_read,incoming_write=os.pipe()
outgoing_read,outgoing_write=os.pipe()
error_read,error_write=os.pipe()
worker=os.fork()
if worker:
 (root/'proxy-pid').write_text(str(worker))
 os.dup2(incoming_read,0);os.dup2(outgoing_write,1);os.dup2(error_write,2)
 for fd in [incoming_read,incoming_write,outgoing_read,outgoing_write,error_read,error_write]:os.close(fd)
 # Keep the exact plugin parent/PID identity; the transport helper is a
 # child of this bridge, never an extra parent between plugin and bridge.
 os.execv(core,[core,*sys.argv[1:]])
ctypes.CDLL(None).prctl(1,signal.SIGKILL)
for fd in [incoming_read,outgoing_write,error_write]:os.close(fd)
def stderr():
 for line in os.fdopen(error_read,'rb',buffering=0):
  with (root/'bridge-stderr.log').open('ab') as log:log.write(line)
  sys.stderr.buffer.write(line);sys.stderr.buffer.flush()
threading.Thread(target=stderr,daemon=True).start()
lock=threading.Lock()
def record(direction,line):
 try: frame=json.loads(line)
 except: return None
 with lock:
  with (root/'frames.jsonl').open('a') as log:
   log.write(json.dumps({'time_ns':time.time_ns(),'direction':direction,'frame':frame})+'\n')
 return frame
target=os.fdopen(incoming_write,'wb',buffering=0)
write_lock=threading.Lock()
def status_request():
 # An oracle read on the actual connected Go bridge. Never replace a
 # native API, landing, response or plugin-originated frame.
 source=root/'read-status.json'
 while True:
  if source.exists():
   frame=json.loads(source.read_text());source.unlink()
   if frame.get('method')!='chat.status':raise RuntimeError('oracle permits only status')
   line=(json.dumps(frame)+'\n').encode()
   record('test-tool-to-core',line)
   try:
    with write_lock:target.write(line);target.flush()
   except (BrokenPipeError,ValueError):return
  time.sleep(.01)
threading.Thread(target=status_request,daemon=True).start()
def incoming():
 for line in sys.stdin.buffer:
  frame=record('plugin-to-core',line)
  if frame and frame.get('method')=='mail.land_result':
   if (root/'drop-next').exists():
    (root/'drop-next').unlink()
    (root/'dropped').write_text(line.decode())
    continue
   while (root/'hold-result').exists(): time.sleep(.02)
  try:
   with write_lock:target.write(line);target.flush()
  except BrokenPipeError: return
 try:target.close()
 except:pass
threading.Thread(target=incoming,daemon=True).start()
for line in os.fdopen(outgoing_read,'rb',buffering=0):
 record('core-to-plugin',line)
 sys.stdout.buffer.write(line);sys.stdout.buffer.flush()
`

func newOwnOC(t *testing.T) *ownOC {
	return newOwnOCOptions(t, ownOCOptions{})
}

type ownOCOptions struct {
	env            []string
	model          map[string]string
	normalDelay    string
	privateStorage bool
}

func newOwnOCOptions(t *testing.T, options ownOCOptions) *ownOC {
	t.Helper()
	f := newFixture(t)
	if options.normalDelay == "" {
		options.normalDelay = "5000"
	}
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", options.normalDelay, "fetch_interval_ms", "2000"))
	f.up()
	o := &ownOC{f: f, operator: f.operator(), password: "owned-integration-only", frames: filepath.Join(f.root, "frames.jsonl")}
	for name, content := range map[string]string{"proxy": ownOCProxy, "core-path": f.selectedCore()} {
		if err := os.WriteFile(filepath.Join(f.root, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	before := f.env
	f.env = append(append([]string{}, before...), "TEAMUP_MANAGER_EXECUTABLE="+filepath.Join(f.root, "proxy"))
	f.must("connector", "opencode", "install")
	f.env = before
	// Native apps retain the owner's signed-in HOME/XDG; only the room uses
	// disposable roots. Every inherited live harness/Teamup variable is scrubbed.
	var nativeEnv []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "TEAMUP_") || strings.HasPrefix(key, "OPENCODE") || strings.HasPrefix(key, "CLAUDE_CODE_") || key == "PWD" || key == "TMPDIR" {
			continue
		}
		nativeEnv = append(nativeEnv, kv)
	}
	nativeEnv = append(nativeEnv, "PWD="+f.project, "TMPDIR="+f.root, "OPENCODE_PASSWORD="+o.password, "OPENCODE_DISABLE_AUTOUPDATE=1")
	nativeEnv = append(nativeEnv, options.env...)
	if options.privateStorage {
		// The fault changes user-scope storage: AGENTS §7 therefore requires a
		// disposable native home, rather than the owner's signed-in app data.
		for _, kv := range []string{"HOME=native-home", "XDG_CONFIG_HOME=native-config", "XDG_DATA_HOME=native-data", "XDG_STATE_HOME=native-state", "XDG_CACHE_HOME=native-cache"} {
			key, rel, _ := strings.Cut(kv, "=")
			path := filepath.Join(f.root, rel)
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			nativeEnv = append(nativeEnv, key+"="+path)
		}
	}
	log, err := os.Create(filepath.Join(f.root, "native.log"))
	if err != nil {
		t.Fatal(err)
	}
	o.cmd = exec.Command("/usr/bin/opencode", "serve", "--stdio", "--hostname", "127.0.0.1", "--port", "0")
	if options.privateStorage {
		// Ignore only the signal accompanying RLIMIT_FSIZE; SQLite still gets
		// the real EFBIG/storage error. The in-place exec preserves native PID.
		o.cmd = exec.Command("python3", "-c", "import os,signal,sys;signal.signal(signal.SIGXFSZ,signal.SIG_IGN);os.execv(sys.argv[1],sys.argv[1:])", "/usr/bin/opencode", "serve", "--stdio", "--hostname", "127.0.0.1", "--port", "0")
	}
	o.cmd.Dir, o.cmd.Env, o.cmd.Stderr = f.project, nativeEnv, log
	o.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, err := o.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := o.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := o.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if o.session != "" {
			code, body := o.request(http.MethodDelete, "/api/session/"+o.session, nil)
			if code != 200 && code != 204 && code != 404 {
				t.Errorf("owned native session cleanup: %d %s", code, body)
			}
		}
		_ = stdin.Close()
		_ = syscall.Kill(-o.cmd.Process.Pid, syscall.SIGKILL)
		_ = o.cmd.Wait()
		_ = log.Close()
	})
	ready := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		ready <- line
		_, _ = io.Copy(io.Discard, stdout)
	}()
	select {
	case line := <-ready:
		var v struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal([]byte(line), &v)
		o.url = v.URL
		if o.url == "" {
			t.Fatalf("fixture native startup: %q", line)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("fixture native startup timeout")
	}
	f.waitFor(10*time.Second, func() bool { code, _ := o.request("GET", "/api/info", nil); return code == 200 }, "owned native server ready")
	// Plugin activation is lazy in this native version; the location-specific
	// plugin endpoint is the proven activation trigger, not a timed guess.
	pluginPath := "/api/plugin?" + url.Values{"location[directory]": {f.project}}.Encode()
	f.waitFor(10*time.Second, func() bool {
		code, body := o.request("GET", pluginPath, nil)
		return code == 200 && strings.Contains(string(body), "teamup.opencode")
	}, "actual project plugin activated")
	create := map[string]any{"title": "Owned integration I-2/I-4", "location": map[string]string{"directory": f.project}}
	if options.model != nil {
		create["model"] = options.model
	}
	code, body := o.request("POST", "/api/session", create)
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &created)
	o.session = created.Data.ID
	if code != 200 || o.session == "" {
		t.Fatalf("fixture create native root: %d %s", code, body)
	}
	joined := f.do("POST", "/v1/sessions/agent:join", "", protocolField(map[string]any{"adapter_id": "teamup.opencode", "adapter_version": "1", "subject_namespace": "opencode", "subject_value": o.session, "display_name": "OpenCode integration", "description": "OpenCode persistent project-plugin conversation", "idempotency_key": "own-native-join"}))
	var enrollment struct {
		Member struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	joined.decode(t, &enrollment)
	o.member = enrollment.Member.ID
	if joined.Status != 200 || o.member == "" {
		t.Fatalf("fixture deliberate enrollment: %d %s", joined.Status, joined.Body)
	}
	code, body = o.request("POST", "/api/session/"+o.session+"/prompt", map[string]any{"id": "msg_integration_attach00000000", "text": "Attach this own root without model execution.", "delivery": "queue", "resume": false})
	if code != 200 {
		t.Fatalf("fixture attach native prompt: %d %s", code, body)
	}
	f.waitFor(10*time.Second, func() bool { return f.member(o.operator, o.member).Presence != "offline" }, "actual own bridge attached")
	t.Logf("native session=%s pid=%d endpoint=%s project=%s", o.session, o.cmd.Process.Pid, o.url, f.project)
	return o
}

type ownOCFrame struct {
	Time      int64  `json:"time_ns"`
	Direction string `json:"direction"`
	Frame     struct {
		Method  string `json:"method"`
		Payload struct {
			BatchID  string `json:"batch_id"`
			Prompt   string `json:"prompt"`
			Delivery string `json:"delivery"`
			Outcome  string `json:"outcome"`
			Kind     string `json:"kind"`
		} `json:"payload"`
	} `json:"frame"`
}

func (o *ownOC) observations(method string) []ownOCFrame {
	raw, _ := os.ReadFile(o.frames)
	var out []ownOCFrame
	for _, line := range strings.Split(string(raw), "\n") {
		var f ownOCFrame
		if json.Unmarshal([]byte(line), &f) == nil && f.Frame.Method == method {
			out = append(out, f)
		}
	}
	return out
}

func (o *ownOC) seen(id string) bool {
	o.f.t.Helper()
	var shown struct {
		ReadState []struct {
			Member       string  `json:"member_id"`
			Seen         *string `json:"seen_at"`
			Acknowledged *string `json:"acknowledged_at"`
		} `json:"read_state"`
	}
	r := o.f.do("GET", "/v1/messages/"+id, o.operator, nil)
	r.decode(o.f.t, &shown)
	for _, s := range shown.ReadState {
		if s.Member == o.member {
			if s.Acknowledged != nil {
				o.f.t.Fatal("native handover acknowledged mail")
			}
			return s.Seen != nil
		}
	}
	o.f.t.Fatalf("message read-state lacks recipient: %d %s", r.Status, r.Body)
	return false
}

func (o *ownOC) assertItem(batch, prompt string) {
	o.assertItemDelivery(batch, prompt, "queue")
}

func (o *ownOC) assertItemDelivery(batch, prompt, delivery string) {
	o.f.t.Helper()
	code, body := o.request("GET", "/api/session/"+o.session+"/inbox", nil)
	var inbox struct {
		Data []struct {
			ID       string `json:"id"`
			Session  string `json:"sessionID"`
			Delivery string `json:"delivery"`
			Payload  struct {
				Text string `json:"text"`
			} `json:"payload"`
		} `json:"data"`
	}
	if code != 200 || json.Unmarshal(body, &inbox) != nil {
		o.f.t.Fatalf("native inbox: %d %s", code, body)
	}
	want := "msg_" + strings.TrimPrefix(batch, "bat_")
	count := 0
	for _, item := range inbox.Data {
		if item.ID == want {
			count++
			if item.Session != o.session || item.Payload.Text != prompt || item.Delivery != delivery {
				o.f.t.Errorf("native item differs: %+v", item)
			}
		}
	}
	if count != 1 {
		o.f.t.Fatalf("native inbox contains %d items for %s: %s", count, want, body)
	}
	if err := os.WriteFile(filepath.Join(o.f.root, "inbox-final.json"), body, 0600); err != nil {
		o.f.t.Fatal(err)
	}
}

func TestIntegrationOpenCodeOwnI2NativeInbox(t *testing.T) {
	o := newOwnOC(t)
	assertOwnOCIdleBatch(t, o)
}

func assertOwnOCIdleBatch(t *testing.T, o *ownOC) {
	t.Helper()
	f := o.f
	if err := os.WriteFile(filepath.Join(f.root, "hold-result"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	person, channel := f.sender(), f.channelID(o.operator)
	start := time.Now()
	a := f.post(person, channel, o.member, "i2-first", nil)
	time.Sleep(2 * time.Second)
	b := f.post(person, channel, o.member, "i2-second", nil)
	f.waitFor(8*time.Second, func() bool { return len(o.observations("mail.land_result")) == 1 }, "matching actual native accepting result")
	lands := o.observations("mail.land")
	if len(lands) != 1 {
		t.Fatalf("one idle batch: %+v", lands)
	}
	land := lands[0].Frame.Payload
	elapsed := time.Unix(0, lands[0].Time).Sub(start)
	if elapsed < 4*time.Second || elapsed > 6*time.Second {
		t.Errorf("idle delay=%s want5s±1s", elapsed)
	}
	i, j := strings.Index(land.Prompt, "i2-first"), strings.Index(land.Prompt, "i2-second")
	if i < 0 || j < i || land.Delivery != "queue" {
		t.Fatalf("ordered FMT31 normal batch: %+v", land)
	}
	if o.observations("mail.land_result")[0].Frame.Payload.Outcome != "accepted" {
		t.Fatal("native matching return did not accept")
	}
	o.assertItem(land.BatchID, land.Prompt)
	if o.seen(a.ID) || o.seen(b.ID) {
		t.Fatal("Seen before accepting result reached connector")
	}
	if err := os.Remove(filepath.Join(f.root, "hold-result")); err != nil {
		t.Fatal(err)
	}
	f.waitFor(5*time.Second, func() bool { return o.seen(a.ID) && o.seen(b.ID) }, "Seen after accepting handover")
	time.Sleep(2 * time.Second)
	o.assertItem(land.BatchID, land.Prompt)
	if len(o.observations("mail.land")) != 1 {
		t.Fatal("extra native handover")
	}
	t.Logf("I-2: real own server/plugin/bridge, ordered idle batch delay%s; exact native ID/text/session, one queue item; Seen only after acceptance; no model execution requested", elapsed)
}

func TestIntegrationOpenCodeOwnI4LostResult(t *testing.T) {
	o := newOwnOC(t)
	f := o.f
	if err := os.WriteFile(filepath.Join(f.root, "drop-next"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	m := f.post(f.sender(), f.channelID(o.operator), o.member, "i4-lost-result", nil)
	f.waitFor(10*time.Second, func() bool { _, err := os.Stat(filepath.Join(f.root, "dropped")); return err == nil }, "one matching native acceptance dropped at transport")
	a := o.observations("mail.land")[0]
	o.assertItem(a.Frame.Payload.BatchID, a.Frame.Payload.Prompt)
	if o.seen(m.ID) {
		t.Fatal("lost result prematurely marked Seen")
	}
	f.waitFor(40*time.Second, func() bool { return len(o.observations("mail.land")) >= 2 }, "35-second same-batch retry")
	lands := o.observations("mail.land")
	b := lands[1]
	elapsed := time.Duration(b.Time - a.Time)
	if elapsed < 34*time.Second || elapsed > 38*time.Second {
		t.Errorf("retry after%s want35s (34..38)", elapsed)
	}
	if a.Frame.Payload.BatchID != b.Frame.Payload.BatchID || a.Frame.Payload.Delivery != b.Frame.Payload.Delivery || !strings.Contains(b.Frame.Payload.Prompt, "i4-lost-result") {
		t.Fatal("uncertain retry changed batch identity or delivery")
	}
	f.waitFor(5*time.Second, func() bool { return o.seen(m.ID) }, "retry matching native item accepts and records Seen")
	// Retry re-renders its persisted batch (attempt number can change), but
	// native idempotency returns the original item's exact payload and ID.
	o.assertItem(a.Frame.Payload.BatchID, a.Frame.Payload.Prompt)
	if len(o.observations("mail.land_result")) != 2 {
		t.Fatal("native promise did not resolve on both attempts")
	}
	t.Logf("I-4: real native idempotency after%s same-batch retry; one inbox item, two matching accepted returns, Seen only after forwarded result", elapsed)
}
