//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// OCOFFLINE A-1..A-3: dev-notes 300c2b6, B-1..B-3. A real installed
// OpenCode, real session-manager and core; only network isolation is injected.
// Run explicitly; A-2 makes one minimal real model turn after recovery.
type offlineRoom struct {
	f                                        *fixture
	owner, host, member, subject, nativeHome string
}

func newOfflineRoom(t *testing.T, private bool) *offlineRoom {
	t.Helper()
	f := newFixture(t)
	r := &offlineRoom{f: f, nativeHome: "/home/foo"}
	if private {
		r.nativeHome = filepath.Join(f.root, "native-home")
		// This arm changes credential state, so it uses a private SQLite backup.
		// Only its copy is changed; no sign-in/out of the owner's app occurs.
		cmd := exec.Command("python3", "-c", `import sqlite3,pathlib,sys
p=pathlib.Path(sys.argv[1])/'.local/share/opencode';p.mkdir(parents=True,mode=0o700)
s=sqlite3.connect('file:/home/foo/.local/share/opencode/opencode.db?mode=ro',uri=True)
d=sqlite3.connect(p/'opencode.db');s.backup(d);d.close();s.close()`, r.nativeHome)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("private native backup: %v %s", err, out)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(r.nativeHome); err != nil {
				t.Error(err)
			}
		})
	}
	data, err := os.ReadFile(filepath.Join("..", "ocoffline", "native.py"))
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(f.root, "opencode-relay")
	if err := os.WriteFile(wrapper, data, 0700); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]string{"home": r.nativeHome})
	if err := os.WriteFile(filepath.Join(f.root, "native-config.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"opencode_binary": wrapper, "claude_binary": "/bin/false", "codex_binary": "/bin/false", "copilot_binary": "/bin/false", "recovery_warning_ms": 5000, "restart_policy": map[string]string{"default": "off"}})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	f.writeCfg("templates.json", `{"offline-worker":{"adapter":"opencode-service","model":"opencode-go/glm-5.3","reasoning_effort":"high","approval_policy":"never","sandbox":"danger-full-access"}}`)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "0"))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	r.owner = f.operator()
	f.waitFor(90*time.Second, func() bool {
		var doc struct {
			Hosts []struct {
				ID     string          `json:"host_id"`
				Report json.RawMessage `json:"report"`
			} `json:"hosts"`
		}
		resp := f.do("GET", "/v1/hosts", r.owner, nil)
		if json.Unmarshal(resp.Body, &doc) != nil || len(doc.Hosts) != 1 || len(doc.Hosts[0].Report) == 0 || string(doc.Hosts[0].Report) == "null" {
			return false
		}
		r.host = doc.Hosts[0].ID
		return true
	}, "real host capability report")
	body := map[string]any{"kind": "create", "idempotency_key": "ocoffline-create", "args": map[string]any{"host": r.host, "template": "offline-worker", "folder": f.project, "model": "opencode-go/glm-5.3", "effort": "high", "display_name": "OCOFFLINE owned worker", "description": "Bounded offline acceptance", "autocompact": "auto"}}
	res := f.do("POST", "/v1/workers", r.owner, body)
	var created struct {
		Member string `json:"member_id"`
	}
	res.decode(t, &created)
	if res.Status != 201 || created.Member == "" {
		t.Fatalf("fixture create: %d %s", res.Status, res.Body)
	}
	r.member = created.Member
	t.Cleanup(func() {
		_ = os.Remove(filepath.Join(f.root, "offline"))
		f.must("worker", "stop", r.member, "--json")
		r.wait(t, 45*time.Second, func(w map[string]any) bool { return w["state"] == "stopped" }, "cleanup stopped")
		f.must("worker", "remove", r.member, "--yes", "--conversation", "delete", "--json")
		// Removal retains the room member's last worker projection. Wait for
		// the actual host worker and our native subject to be deleted instead.
		f.waitFor(60*time.Second, func() bool {
			cmd := exec.Command("python3", "-c", `import sqlite3,glob,sys
p=glob.glob(sys.argv[1]+'/.teamup/data/host/*.sqlite3');assert len(p)==1
h=sqlite3.connect('file:'+p[0]+'?mode=ro',uri=True)
n=sqlite3.connect('file:'+sys.argv[2]+'/.local/share/opencode/opencode.db?mode=ro',uri=True)
assert h.execute('select count(*) from workers where member_id=?',(sys.argv[3],)).fetchone()[0]==0
assert n.execute('select count(*) from session_v2 where id=?',(sys.argv[4],)).fetchone()[0]==0`, f.project, r.nativeHome, r.member, r.subject)
			return cmd.Run() == nil
		}, "owned host worker/native conversation deleted")
	})
	r.wait(t, 90*time.Second, func(w map[string]any) bool { return w["state"] == "running" }, "signed-in online worker")
	// The native subject is immutable across the offline/recovery path.
	cmd := exec.Command("python3", "-c", `import sqlite3,glob,sys
p=glob.glob(sys.argv[1]+'/.teamup/data/host/*.sqlite3');assert len(p)==1
c=sqlite3.connect('file:'+p[0]+'?mode=ro',uri=True)
print(c.execute('select subject_value from workers where member_id=?',(sys.argv[2],)).fetchone()[0])`, f.project, r.member)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("read owned subject: %v %s", err, out)
	}
	r.subject = strings.TrimSpace(string(out))
	f.must("worker", "stop", r.member, "--json")
	r.wait(t, 45*time.Second, func(w map[string]any) bool { return w["state"] == "stopped" }, "precondition stopped worker")
	t.Logf("owned member=%s subject=%s fixture=%s", r.member, r.subject, f.root)
	return r
}

func (r *offlineRoom) worker(t *testing.T) map[string]any {
	t.Helper()
	res := r.f.do("GET", "/v1/members/"+r.member, r.owner, nil)
	var doc struct {
		Worker map[string]any `json:"worker"`
	}
	if res.Status != 200 || json.Unmarshal(res.Body, &doc) != nil {
		t.Fatalf("worker observable: %d %s", res.Status, res.Body)
	}
	data, _ := json.Marshal(map[string]any{"at": time.Now().UTC(), "worker": doc.Worker})
	f, err := os.OpenFile(filepath.Join(r.f.root, "worker-observations.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintln(f, string(data))
	_ = f.Close()
	return doc.Worker
}

func (r *offlineRoom) wait(t *testing.T, within time.Duration, oracle func(map[string]any) bool, what string) map[string]any {
	t.Helper()
	var w map[string]any
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		w = r.worker(t)
		if oracle(w) {
			return w
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s within %s: last=%v", what, within, w)
	return nil
}

func TestIntegrationOCOfflineSignedRecovery(t *testing.T) {
	r := newOfflineRoom(t, false)
	if err := os.WriteFile(filepath.Join(r.f.root, "offline"), []byte("netns\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r.f.must("worker", "start", r.member, "--json")
	t.Run("A1RecoveringAndWarning", func(t *testing.T) {
		deadline := time.Now().Add(15 * time.Second)
		var last map[string]any
		for time.Now().Before(deadline) {
			last = r.worker(t)
			if last["state"] == "needs_you" {
				t.Fatalf("B-1 signed-in offline worker must never need sign-in: %v", last)
			}
			if last["state"] == "recovering" && last["reason"] == "Can't reach OpenCode. Still trying." {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("B-1 warning after configured recovery_warning_ms=5000: %v", last)
	})
	t.Run("A2AutomaticRecoveryAndOneMail", func(t *testing.T) {
		if err := os.Remove(filepath.Join(r.f.root, "offline")); err != nil {
			t.Fatal(err)
		}
		r.wait(t, 30*time.Second, func(w map[string]any) bool { return w["state"] == "running" && w["sub_state"] == "idle" }, "B-3 network restored, running/idle without Start")
		marker := "OCOFFLINE_A2_ONE_MESSAGE"
		m := r.f.post(r.f.sender(), r.f.channelID(r.owner), r.member, marker+": Reply only OK. Do not call tools or send messages. End this one turn.", nil)
		o := &ownOC{f: r.f, operator: r.owner, member: r.member}
		r.f.waitFor(45*time.Second, func() bool { return o.seen(m.ID) }, "normal addressed mail Seen")
		r.wait(t, 90*time.Second, func(w map[string]any) bool { return w["state"] == "running" && w["sub_state"] == "idle" }, "one normal message completes")
		cmd := exec.Command("/usr/bin/opencode", "session", "export", "--standalone", r.subject)
		cmd.Dir = r.f.project
		cmd.Env = append(append([]string{}, r.f.env...), "HOME="+r.nativeHome, "XDG_DATA_HOME="+filepath.Join(r.nativeHome, ".local/share"), "XDG_CONFIG_HOME="+filepath.Join(r.nativeHome, ".config"), "XDG_STATE_HOME="+filepath.Join(r.nativeHome, ".local/state"))
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var history struct {
			Info struct {
				ID string `json:"id"`
			} `json:"info"`
			Messages []map[string]any `json:"messages"`
		}
		if json.Unmarshal(out, &history) != nil || history.Info.ID != r.subject {
			t.Fatal("owned native history/subject invalid")
		}
		count := 0
		for _, m := range history.Messages {
			raw, _ := json.Marshal(m)
			if m["type"] == "user" && strings.Contains(string(raw), marker) {
				count++
			}
		}
		// Count our unique marker before sanitization: --sanitize redacts
		// transcript text. Retain only identities/counts, never raw contents.
		evidence := map[string]any{"subject": history.Info.ID, "marker_user_copies": count, "message_count": len(history.Messages)}
		primary, _ := json.MarshalIndent(evidence, "", "  ")
		if err := os.WriteFile(filepath.Join(r.f.root, "owned-history.json"), primary, 0600); err != nil {
			t.Fatal(err)
		}
		safeCmd := exec.Command("/usr/bin/opencode", "session", "export", "--standalone", "--sanitize", r.subject)
		safeCmd.Dir, safeCmd.Env = cmd.Dir, cmd.Env
		sanitized, sanitizeErr := safeCmd.Output()
		var safeHistory struct {
			Messages []map[string]any `json:"messages"`
		}
		if sanitizeErr != nil || json.Unmarshal(sanitized, &safeHistory) != nil {
			t.Fatal("sanitized evidence comparison failed")
		}
		safeCount := 0
		for _, m := range safeHistory.Messages {
			raw, _ := json.Marshal(m)
			if m["type"] == "user" && strings.Contains(string(raw), marker) {
				safeCount++
			}
		}
		evidence["sanitized_marker_user_copies"] = safeCount
		proof, _ := json.MarshalIndent(evidence, "", "  ")
		if err := os.WriteFile(filepath.Join(r.f.root, "owned-history.json"), proof, 0600); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("B-3 normal message lands once: native user copies=%d", count)
		}
	})
}

func TestIntegrationOCOfflineNoCredentials(t *testing.T) {
	r := newOfflineRoom(t, true)
	// Only the stopped disposable app's credentials are removed. Native API
	// reads in the relay confirm absence; a free provider is not the oracle.
	cmd := exec.Command("python3", "-c", `import sqlite3,sys
c=sqlite3.connect(sys.argv[1]+'/.local/share/opencode/opencode.db');c.execute('delete from credential');c.commit();assert c.execute('select count(*) from credential').fetchone()[0]==0;c.close()`, r.nativeHome)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("empty credential fixture: %v %s", err, out)
	}
	r.f.must("worker", "start", r.member, "--json")
	w := r.wait(t, 45*time.Second, func(w map[string]any) bool { return w["state"] == "needs_you" }, "A-3 credential-only provider requires sign-in")
	if w["reason"] != "Sign in to OpenCode on this machine, then press Start." {
		t.Fatalf("B-1 exact sign-in text: %v", w)
	}
	t.Log("A-3 behavior oracle passed: Needs you and exact sign-in reason; cleanup follows")
}
