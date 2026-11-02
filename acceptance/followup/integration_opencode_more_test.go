//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// I-1 uses the actual person-run terminal client attached to the owned root;
// I-2 separately covers the user-owned serve process without a terminal client.
// No terminal input or model execution is requested.
func TestIntegrationOpenCodeOwnI1Terminal(t *testing.T) {
	o := newOwnOC(t)
	path := filepath.Join(o.f.root, "terminal.log")
	log, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	// A PTY preserves the real terminal entry point without a terminal library
	// or a user's existing tabs. Every child stays in this owned process group.
	script := `import os,pty,subprocess,sys,fcntl,termios,struct
master,slave=pty.openpty()
fcntl.ioctl(slave,termios.TIOCSWINSZ,struct.pack('HHHH',40,120,0,0))
child=subprocess.Popen(sys.argv[1:],stdin=slave,stdout=slave,stderr=slave)
os.close(slave)
try:
 while True:
  try: data=os.read(master,65536)
  except OSError: break
  if not data: break
  sys.stdout.buffer.write(data);sys.stdout.buffer.flush()
finally:
 child.terminate();child.wait();os.close(master)
sys.exit(child.returncode)
`
	cmd := exec.Command("python3", "-c", script, "/usr/bin/opencode", "--server", o.url, "--session", o.session, o.f.project)
	cmd.Dir, cmd.Env = o.f.project, append(append([]string{}, o.cmd.Env...), "TERM=xterm-256color")
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = log, log, &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait(); _ = log.Close() })
	o.f.waitFor(20*time.Second, func() bool {
		b, _ := os.ReadFile(path)
		return strings.Contains(string(b), "Owned integration I-2/I-4")
	}, "actual terminal renders the exact owned root title")
	t.Logf("I-1 terminal root=%s terminal-group=%d server=%d", o.session, cmd.Process.Pid, o.cmd.Process.Pid)
	assertOwnOCIdleBatch(t, o)
}

// I-4 reconnect arm. Kill only the exact owned bridge; the real native server,
// plugin, root conversation and persisted member pin survive. A new native
// observation must restore that same member and accept subsequent mail.
func TestIntegrationOpenCodeOwnI4Reconnect(t *testing.T) {
	o := newOwnOC(t)
	f := o.f
	raw, err := os.ReadFile(filepath.Join(f.root, "bridge-pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("owned bridge pid: %q %v", raw, err)
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil || exe != f.selectedCore() {
		t.Fatalf("bridge ownership: pid%d exe%s want%s err%v", pid, exe, f.selectedCore(), err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	f.waitFor(5*time.Second, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH }, "native plugin reaps the killed owned bridge")
	code, body := o.request("POST", "/api/session/"+o.session+"/prompt", map[string]any{"id": "msg_integration_reconnect0000", "text": "Observe the existing own root again without model execution.", "delivery": "queue", "resume": false})
	if code != 200 {
		t.Fatalf("native root observation: %d %s", code, body)
	}
	f.waitFor(10*time.Second, func() bool {
		return len(o.observations("bridge.membership")) == 2 && f.member(o.operator, o.member).Presence != "offline"
	}, "new child actually reattaches the same own member")
	data, err := os.ReadFile(o.frames)
	if err != nil {
		t.Fatal(err)
	}
	var generations []float64
	for _, line := range strings.Split(string(data), "\n") {
		var r struct {
			Frame struct {
				Method  string `json:"method"`
				Payload struct {
					Generation float64        `json:"child_generation"`
					Pin        map[string]any `json:"pinned_member"`
				} `json:"payload"`
			} `json:"frame"`
		}
		if json.Unmarshal([]byte(line), &r) == nil && r.Frame.Method == "bridge.membership" {
			if len(r.Frame.Payload.Pin) != 1 || r.Frame.Payload.Pin["member_id"] != o.member {
				t.Fatalf("reconnect changed identity-only pin: %+v", r)
			}
			generations = append(generations, r.Frame.Payload.Generation)
		}
	}
	if len(generations) != 2 || generations[0] != 1 || generations[1] != 2 {
		t.Fatalf("actual plugin replacement generations: %v", generations)
	}
	m := f.post(f.sender(), f.channelID(o.operator), o.member, "i4-after-native-bridge-reconnect", nil)
	f.waitFor(10*time.Second, func() bool { return len(o.observations("mail.land_result")) == 1 }, "new child accepts subsequent real native mail")
	lands := o.observations("mail.land")
	if len(lands) != 1 || !strings.Contains(lands[0].Frame.Payload.Prompt, "i4-after-native-bridge-reconnect") {
		t.Fatalf("reconnect native landing: %+v", lands)
	}
	o.assertItem(lands[0].Frame.Payload.BatchID, lands[0].Frame.Payload.Prompt)
	f.waitFor(5*time.Second, func() bool { return o.seen(m.ID) }, "post-reconnect acceptance records Seen")
	agents := 0
	for _, member := range f.members(o.operator) {
		if member.Kind == "agent" {
			agents++
			if member.ID != o.member {
				t.Fatalf("reconnect enrolled another member: %+v", member)
			}
		}
	}
	if agents != 1 {
		t.Fatalf("reconnect member count=%d", agents)
	}
	t.Logf("I-4 reconnect: native root%s/server%d unchanged, generations%v, same member%s, one accepted subsequent inbox item and Seen", o.session, o.cmd.Process.Pid, generations, o.member)
}
