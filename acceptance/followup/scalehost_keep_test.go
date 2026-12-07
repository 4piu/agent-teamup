//go:build acceptance && managedagents && workerhost

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// native half; the four exact confirmation strings are independently
// exercised in browser-tests/scalehost.spec.ts. Existing native stores are
// Used only through owned conversations in scratch project directories.
func TestClearKeepsOtherAppsConversations(t *testing.T) {
	t.Run("Claude Code", func(t *testing.T) {
		binary, e := exec.LookPath("claude")
		if e != nil {
			t.Fatal(e)
		}
		home, e := os.UserHomeDir()
		if e != nil {
			t.Fatal(e)
		}
		configDir := os.Getenv("CLAUDE_CONFIG_DIR")
		if configDir == "" {
			configDir = filepath.Join(home, ".claude")
		}
		codexRoomHook = func(f *fixture, r *codexRoom, section, templates map[string]any) {
			var env []string
			for _, kv := range f.env {
				if !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "XDG_") && !strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
					env = append(env, kv)
				}
			}
			for _, kv := range os.Environ() {
				if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") {
					env = append(env, kv)
				}
			}
			f.env = append(env, "CLAUDE_CONFIG_DIR="+configDir)
			section["claude_binary"] = binary
			section["codex_binary"] = "/nonexistent/scale-codex"
			section["copilot_binary"] = "/nonexistent/scale-copilot"
			section["opencode_binary"] = "/nonexistent/scale-opencode"
		}
		defer func() { codexRoomHook = nil }()
		r := newManagedCodexRoom(t)
		db := integrationS4DB(t, r.f)
		subject := func(member string) string {
			var value string
			if e := db.QueryRow("SELECT connector_subject_value FROM agent_members WHERE member_id=?", member).Scan(&value); e != nil {
				t.Fatal(e)
			}
			return value
		}
		owned := map[string]bool{}
		member := ""
		t.Cleanup(func() {
			r.f.down()
			if member != "" {
				var current string
				if db.QueryRow("SELECT connector_subject_value FROM agent_members WHERE member_id=?", member).Scan(&current) == nil && copilotSubjectRE.MatchString(current) {
					owned[current] = true
				}
			}
			for id := range owned {
				if !copilotSubjectRE.MatchString(id) {
					t.Errorf("refuse cleanup noncanonical owned id %s", id)
					continue
				}
				files, _ := filepath.Glob(filepath.Join(configDir, "projects", "*", id+".jsonl"))
				for _, p := range files {
					if e := os.Remove(p); e != nil {
						t.Error(e)
					}
				}
			}
		})
		app := r.adapters()["claude-stream-json"]
		if len(app.Models) == 0 {
			t.Fatal("fixture Claude offers no models")
		}
		pick := app.Models[0]
		for _, offered := range app.Models {
			if offered.Model == app.DefaultModel {
				pick = offered
			}
		}
		var effort any
		if len(pick.Efforts) > 0 {
			effort = pick.Efforts[0]
		}
		model := pick.Model
		t.Logf("fixture chooses listed Claude model %q effort=%v (default %q)", model, effort, app.DefaultModel)
		res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "scale-keep-claude", "args": map[string]any{"host": r.hostID, "template": "claude-worker", "folder": r.work, "model": model, "effort": effort, "display_name": "scale-keep-claude", "description": "", "autocompact": "auto"}})
		var c struct {
			MemberID string `json:"member_id"`
			Command  codexCmd `json:"command"`
		}
		res.decode(t, &c)
		member = c.MemberID
		if res.Status != 201 {
			t.Fatalf("create: %d %s", res.Status, res.Body)
		}
		if c := r.waitCmd(member, c.Command.CommandID, 200*time.Second); c.State != "done" {
			t.Fatal(c)
		}
		old := subject(member)
		owned[old] = true
		// A Claude worker's Create runs no turn, so no conversation file exists yet:
		// give the old conversation one real turn, and wait for it to end, so there is
		// something to open after the clear.
		msg := r.f.post(r.f.sender(), r.f.channelID(r.f.operator()), member, "Reply with the single word OK.", nil)
		r.f.waitFor(180*time.Second, func() bool { return landSeen(r.f, msg.ID, member) }, "the worker takes the message into a turn")
		r.f.waitFor(180*time.Second, func() bool {
			matches, _ := filepath.Glob(filepath.Join(configDir, "projects", "*", old+".jsonl"))
			return len(matches) > 0
		}, "the old conversation's transcript on disk")
		r.f.waitFor(180*time.Second, func() bool {
			res := r.f.do(http.MethodGet, "/v1/members/"+member, r.f.operator(), nil)
			var m struct {
				Worker struct {
					Sub *string `json:"sub_state"`
				} `json:"worker"`
			}
			return res.Status == http.StatusOK && json.Unmarshal(res.Body, &m) == nil && m.Worker.Sub != nil && *m.Worker.Sub == "idle"
		}, "the worker idle after its turn")
		if c := r.run(member, "clear", nil, 200*time.Second); c.State != "done" {
			t.Fatal(c)
		}
		fresh := subject(member)
		owned[fresh] = true
		if fresh == old {
			t.Fatal("clear did not create a new conversation")
		}
		helper := filepath.Join(r.f.root, "claude-open")
		r.f.goBuildTagged("plugins/session-manager", helper, "./acceptance/scalehost-claude-open", "acceptance")
		cmd := exec.Command(helper, binary, r.work, old)
		cmd.Dir = r.work
		cmd.Env = r.f.env
		output, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("old owned Claude conversation must still open natively: %v %s", e, output)
		}
		t.Logf("old native Claude opens without a model turn: %s", output)
	})
	t.Run("Copilot", func(t *testing.T) {
		r := newManagedCopilotRoom(t)
		m, old := r.createCP("scale-keep-copilot")
		if c := r.run(m, "clear", nil, 200*time.Second); c.State != "done" {
			t.Fatal(c)
		}
		fresh := r.conversation(m)
		r.owned[fresh] = true
		if fresh == old {
			t.Fatal("clear did not replace native conversation")
		}
		native := r.acpStart(r.work)
		defer native.close()
		if _, e := native.call("session/load", map[string]any{"cwd": r.work, "sessionId": old, "mcpServers": []any{}}, 60*time.Second); e != "" {
			t.Fatalf("old Copilot conversation must still open: %s", e)
		}
	})
	t.Run("OpenCode", func(t *testing.T) {
		r := newManagedOpenCodeRoom(t)
		_, model := r.defaultEffortModels()
		m, old := r.createOCModel("scale-keep-opencode", model)
		if c := r.run(m, "clear", nil, 180*time.Second); c.State != "done" {
			t.Fatal(c)
		}
		fresh := r.session(m)
		r.noteSession(m)
		if fresh == old {
			t.Fatal("clear did not replace native conversation")
		}
		server := r.mustWorkerServer(fresh)
		code, body := server.do(http.MethodGet, "/api/session/"+old, nil)
		if code != 200 {
			t.Fatalf("old OpenCode conversation must still open: %d %s", code, body)
		}
	})
}
