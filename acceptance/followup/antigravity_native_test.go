//go:build acceptance && workerhost

package followup

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Four model tasks only: reply, cancellable task, reply and reply.
// The native wrapper records protocol method names but never prompt/tool bodies.
func TestNativeLifecycle(t *testing.T) { runAntigravityNativeLifecycle(t, false) }

func TestNativeStopReceipt(t *testing.T) { runAntigravityNativeLifecycle(t, true) }

func runAntigravityNativeLifecycle(t *testing.T, onlyStop bool) {
	grant := "four-tasks"
	if onlyStop {
		grant = "one-a3-task"
	}
	if os.Getenv("ANTIGRAVITY_NATIVE_AUTHORIZED") != grant {
		t.Fatal("native model budget must be explicitly enabled")
	}
	f := newFixture(t)
	evidence := os.Getenv("ANTIGRAVITY_EVIDENCE")
	if evidence == "" {
		t.Fatal("external evidence required")
	}
	for _, p := range []string{"/home/foo/.local/bin/agy"} {
		if _, e := os.Stat(p); e != nil {
			t.Fatal(e)
		}
	}
	// Restore the owner's signed-in app environment, while keeping all room state
	// under f.project. This keeps the real app inside the scratch project.
	var env []string
	for _, v := range f.env {
		if !strings.HasPrefix(v, "HOME=") && !strings.HasPrefix(v, "XDG_") {
			env = append(env, v)
		}
	}
	for _, v := range os.Environ() {
		if strings.HasPrefix(v, "HOME=") || strings.HasPrefix(v, "XDG_") {
			env = append(env, v)
		}
	}
	f.env = env
	dir := filepath.Join(f.root, "native-agy")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance/antigravity/native-agy.py"))
	if e != nil {
		t.Fatal(e)
	}
	wrapper := filepath.Join(dir, "agy")
	if e = os.WriteFile(wrapper, raw, 0700); e != nil {
		t.Fatal(e)
	}
	owned := map[string]bool{}
	// Stop the scratch room before deleting only the native IDs created here.
	t.Cleanup(func() {
		_, _, _ = f.run("stop", "--force")
		for id := range owned {
			c := exec.Command("/home/foo/.local/bin/agy", "conversations", "clean", "--yes", id)
			c.Dir = f.project
			c.Env = f.env
			out, err := c.CombinedOutput()
			t.Logf("owned session cleanup %s: %v %s", id, err, out)
		}
		for name, src := range map[string]string{"native-events.jsonl": filepath.Join(dir, "native-events.jsonl"), "native-server.log": filepath.Join(f.teamup(), "logs/server.log"), "native-host.log": filepath.Join(f.teamup(), "logs/plugins/teamup.session-manager.stderr.log"), "native-trace": filepath.Join(f.teamup(), "logs/plugins/teamup.session-manager.trace")} {
			if b, e := os.ReadFile(src); e == nil {
				_ = os.WriteFile(filepath.Join(evidence, name), b, 0600)
			}
		}
	})
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"antigravity_binary": wrapper, "claude_binary": "/bin/false", "codex_binary": "/bin/false", "copilot_binary": "/bin/false", "opencode_binary": "/bin/false"})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	tpl, _ := json.Marshal(map[string]any{"antigravity": map[string]any{"adapter": "antigravity-acp", "sandbox": "danger-full-access", "model": "gemini-3.8-flash-low"}})
	f.writeCfg("templates.json", string(tpl))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	owner := f.operator()
	h := &managedRealHost{f: f, owner: owner}
	f.waitFor(45*time.Second, func() bool {
		var d struct {
			Hosts []struct {
				ID     string `json:"host_id"`
				Report struct {
					Adapters []struct {
						Adapter   string `json:"adapter"`
						Available bool   `json:"available"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}
		f.do(http.MethodGet, "/v1/hosts", owner, nil).decode(t, &d)
		for _, host := range d.Hosts {
			for _, a := range host.Report.Adapters {
				if a.Adapter == "antigravity-acp" && a.Available {
					h.hostID = host.ID
					return true
				}
			}
		}
		return false
	}, "native Antigravity capability report")
	var cfg struct {
		Revision string `json:"revision"`
	}
	f.do(http.MethodGet, "/v1/config", owner, nil).decode(t, &cfg)
	if r := f.do(http.MethodPut, "/v1/config/settings", owner, map[string]any{"expected_revision": cfg.Revision, "values": map[string]any{"normal_delay_ms": 0}}); r.Status != 200 {
		t.Fatalf("delay: %d %s", r.Status, r.Body)
	}
	r := f.do(http.MethodPost, "/v1/workers", owner, map[string]any{"kind": "create", "idempotency_key": "antigravity-native-create", "args": map[string]any{"host": h.hostID, "template": "antigravity", "folder": f.project, "model": "gemini-3.8-flash-low", "effort": nil, "autocompact": "auto", "display_name": "antigravity native acceptance", "description": "owned scratch worker"}})
	if r.Status != 201 {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	var c managedCreated
	r.decode(t, &c)
	readSession := func() string {
		db, e := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(f.teamup(), "data/room.sqlite3"), RawQuery: "mode=ro"}).String())
		if e != nil {
			t.Fatal(e)
		}
		defer db.Close()
		var ns, id string
		if e = db.QueryRow("SELECT connector_namespace, connector_subject_value FROM agent_members WHERE member_id = ?", c.MemberID).Scan(&ns, &id); e != nil {
			t.Fatal(e)
		}
		if ns != "antigravity" || id == "" {
			t.Fatalf("native identity: %q %q", ns, id)
		}
		owned[id] = true
		return id
	}
	cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 150*time.Second)
	if cmd.State != "done" {
		if cmd.ResultText != nil {
			t.Log(*cmd.ResultText)
		}
		t.Fatalf("create state: %s", cmd.State)
	}
	id := readSession()
	t.Logf("owned worker=%s session=%s scratch=%s", c.MemberID, id, f.project)
	worker := func() map[string]json.RawMessage {
		var d struct {
			Worker map[string]json.RawMessage `json:"worker"`
		}
		f.do(http.MethodGet, "/v1/members/"+c.MemberID, owner, nil).decode(t, &d)
		return d.Worker
	}
	state := func() (string, string) {
		w := worker()
		var a, b string
		_ = json.Unmarshal(w["state"], &a)
		_ = json.Unmarshal(w["sub_state"], &b)
		return a, b
	}
	idle := func() {
		f.waitFor(45*time.Second, func() bool { a, b := state(); return a == "running" && b == "idle" }, "native worker running idle")
	}
	command := func(kind string, args map[string]any) managedCommand {
		r := f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", owner, map[string]any{"kind": kind, "args": args, "idempotency_key": fmt.Sprintf("antigravity-%s-%d", kind, time.Now().UnixNano())})
		if r.Status != 201 && r.Status != 202 {
			t.Fatalf("%s admission: %d %s", kind, r.Status, r.Body)
		}
		var d managedCommand
		r.decode(t, &d)
		d = h.waitCommand(c.MemberID, d.CommandID, 150*time.Second)
		if d.State != "done" {
			if d.ResultText != nil {
				t.Log(*d.ResultText)
			}
			t.Fatalf("%s state: %s", kind, d.State)
		}
		return d
	}
	idle()
	channel := f.channelID(owner)
	person := ""
	for _, m := range f.members(owner) {
		if m.Kind == "human" {
			person = m.ID
		}
	}
	if person == "" {
		t.Fatal("scratch person required")
	}
	turn := func(marker string) {
		f.post(f.sender(), channel, c.MemberID, fmt.Sprintf("Use Teamup send to send exactly %s to member %s in channel %s, then end your turn. Do not use any other tools except Teamup.", marker, person, channel), nil)
		active := false
		f.waitFor(240*time.Second, func() bool {
			a, b := state()
			if a == "running" && b != "idle" {
				active = true
			}
			var p struct {
				Messages []struct {
					Sender  string `json:"sender_member_id"`
					Content struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"messages"`
			}
			f.do(http.MethodGet, "/v1/messages?sender_member_id="+c.MemberID+"&limit=100", owner, nil).decode(t, &p)
			for _, m := range p.Messages {
				if m.Sender == c.MemberID && m.Content.Text == marker {
					return true
				}
			}
			return false
		}, "actual native tool reply "+marker)
		idle()
		if !active {
			t.Error("no active state observed during " + marker)
		}
	}
	if !onlyStop {
		t.Run("reply-context-quota", func(t *testing.T) {
			turn("ANTIGRAVITY_NATIVE_REPLY")
			f.waitFor(30*time.Second, func() bool {
				w := worker()
				b, _ := json.Marshal(w)
				_ = os.WriteFile(filepath.Join(evidence, "agent-record.json"), b, 0600)
				var limits []struct {
					Label string `json:"bucket_label"`
				}
				_ = json.Unmarshal(w["limits"], &limits)
				labelled := len(limits) > 0
				for _, limit := range limits {
					labelled = labelled && limit.Label != ""
				}
				return string(w["context"]) != "null" && len(w["context"]) > 0 && labelled
			}, "native context and labelled usage windows")
			b, _ := json.Marshal(worker())
			_ = os.WriteFile(filepath.Join(evidence, "agent-record.json"), b, 0600)
		})
		if t.Failed() {
			return
		}
	}
	t.Run("stop-current-task", func(t *testing.T) {
		before, _ := os.ReadFile(filepath.Join(dir, "native-events.jsonl"))
		mail := f.post(f.sender(), channel, c.MemberID, "ANTIGRAVITY_CANCELLABLE: Use your terminal tool to run sleep 90. Do not send any message. Wait for it before ending the turn.", nil)
		f.waitFor(30*time.Second, func() bool {
			b, _ := os.ReadFile(filepath.Join(dir, "native-events.jsonl"))
			fresh := string(b[len(before):])
			return strings.Contains(fresh, `"method": "session/prompt"`) && strings.Contains(fresh, `"kind": "tool_call"`)
		}, "native cancellable task dispatched")
		command("stop_task", map[string]any{})
		idle()
		b, _ := os.ReadFile(filepath.Join(dir, "native-events.jsonl"))
		if !strings.Contains(string(b), `"stop_reason": "cancelled"`) {
			t.Error("no native cancelled stopReason")
		}
		f.waitFor(10*time.Second, func() bool { return landSeen(f, mail.ID, c.MemberID) }, "actual native cancelled task mail is delivered and Seen")
		proof := f.do(http.MethodGet, "/v1/messages/"+mail.ID, owner, nil)
		if proof.Status != 200 {
			t.Fatalf("receipt read: %d %s", proof.Status, proof.Body)
		}
		if err := os.WriteFile(filepath.Join(evidence, "native-delivered-receipt.json"), proof.Body, 0600); err != nil {
			t.Fatal(err)
		}
	})
	if t.Failed() {
		return
	}
	if onlyStop {
		return
	}
	t.Run("change-model", func(t *testing.T) {
		command("change_model", map[string]any{"model": "gemini-3.8-flash-medium", "effort": nil})
		idle()
		var model string
		_ = json.Unmarshal(worker()["model"], &model)
		if model != "gemini-3.8-flash-medium" {
			t.Fatal(model)
		}
		turn("ANTIGRAVITY_NATIVE_MODEL_CHANGE")
		command("change_model", map[string]any{"model": "gemini-3.8-flash-low", "effort": nil})
		idle()
	})
	if t.Failed() {
		return
	}
	t.Run("host-restart", func(t *testing.T) {
		procs := antigravityProcesses(f.root, "teamup-session-manager")
		if len(procs) != 1 {
			t.Fatalf("owned manager processes: %v", procs)
		}
		pid, _, _ := strings.Cut(procs[0], " ")
		n, e := strconv.Atoi(pid)
		if e != nil {
			t.Fatal(e)
		}
		if e = syscall.Kill(n, syscall.SIGKILL); e != nil {
			t.Fatal(e)
		}
		f.waitFor(150*time.Second, func() bool {
			p := antigravityProcesses(f.root, "teamup-session-manager")
			a, b := state()
			return len(p) == 1 && !strings.HasPrefix(p[0], pid+" ") && a == "running" && b == "idle"
		}, "scratch host restarted")
		if got := readSession(); got != id {
			t.Fatalf("session changed %s -> %s", id, got)
		}
		turn("ANTIGRAVITY_NATIVE_HOST_RESTART")
	})
	if t.Failed() {
		return
	}
	// has a separate zero-prompt session/new setup, executed independently.
	t.Run("signed-out-start", func(t *testing.T) {
		command("stop", map[string]any{})
		_ = os.WriteFile(filepath.Join(dir, "signed-out"), []byte("owned credential-free environment"), 0600)
		defer os.Remove(filepath.Join(dir, "signed-out"))
		r := f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", owner, map[string]any{"kind": "start", "args": map[string]any{}, "idempotency_key": "antigravity-empty-start"})
		var start managedCommand
		r.decode(t, &start)
		_ = h.waitCommand(c.MemberID, start.CommandID, 90*time.Second)
		w := worker()
		b, _ := json.Marshal(w)
		_ = os.WriteFile(filepath.Join(evidence, "conflicting-worker.json"), b, 0600)
		if !strings.Contains(string(b), "needs_you") || !strings.Contains(string(b), "Sign in to Antigravity on this machine, then press Start.") {
			t.Fatalf("signed-out state/text: %s", b)
		}
		events, _ := os.ReadFile(filepath.Join(dir, "native-events.jsonl"))
		for _, line := range strings.Split(string(events), "\n") {
			if strings.Contains(line, `"signed_out": true`) && strings.Contains(line, `"/usage"`) {
				t.Error("usage command during failed Start")
			}
		}
	})
	if t.Failed() {
		return
	}
	// Remove does not need a successful restart; signed-out mode is now cleared.
	t.Run("remove-delete", func(t *testing.T) {
		command("remove", map[string]any{"conversation": "delete"})
		delete(owned, id)
		p := exec.Command("/home/foo/.local/bin/agy", "conversations", "list", "--limit", "0")
		p.Env = f.env
		p.Dir = f.project
		b, e := p.CombinedOutput()
		if e != nil {
			t.Fatal(e)
		}
		if strings.Contains(string(b), id) {
			t.Fatal("deleted conversation remains listed")
		}
		if ps := antigravityProcesses(f.project, "connector antigravity mcp"); len(ps) > 0 {
			t.Fatalf("managed connector remains: %v", ps)
		}
	})
}

func antigravityProcesses(parts ...string) []string {
	entries, _ := os.ReadDir("/proc")
	var out []string
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		line := strings.ReplaceAll(strings.TrimRight(string(raw), "\x00"), "\x00", " ")
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(line, p)
		}
		if ok {
			out = append(out, e.Name()+" "+line)
		}
	}
	return out
}

// Creates one prompted native conversation, then adopts it (Alice 2026-11-29).
func TestNativeAddExisting(t *testing.T) { runAntigravityAddExisting(t, false) }

// Method preflight runs the entire adoption path with no native app or inference.
func TestAddExistingMethodPreflight(t *testing.T) { runAntigravityAddExisting(t, true) }

func runAntigravityAddExisting(t *testing.T, modelFree bool) {
	if !modelFree && os.Getenv("ANTIGRAVITY_NATIVE_AUTHORIZED") != "one-a6-task" {
		t.Fatal("explicit one-task native adoption grant required")
	}
	f := newFixture(t)
	var env []string
	for _, v := range f.env {
		if !strings.HasPrefix(v, "HOME=") && !strings.HasPrefix(v, "XDG_") {
			env = append(env, v)
		}
	}
	for _, v := range os.Environ() {
		if strings.HasPrefix(v, "HOME=") || strings.HasPrefix(v, "XDG_") {
			env = append(env, v)
		}
	}
	f.env = env
	binary := "/home/foo/.local/bin/agy"
	if modelFree {
		dir := filepath.Join(f.root, "fake-agy")
		if e := os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
		raw, e := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance/antigravity/fake-agy.py"))
		if e != nil {
			t.Fatal(e)
		}
		binary = filepath.Join(dir, "agy")
		if e = os.WriteFile(binary, raw, 0700); e != nil {
			t.Fatal(e)
		}
	}
	// One authorized one-word prompt makes the native conversation discoverable.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	p := exec.CommandContext(ctx, binary, "acp")
	p.Dir = f.project
	p.Env = f.env
	in, e := p.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	out, e := p.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = p.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		_ = in.Close()
		if p.Process != nil {
			_ = p.Process.Kill()
		}
		_ = p.Wait()
	}()
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 4096), 2<<20)
	var answer strings.Builder
	call := func(n int, method string, params any) map[string]any {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": n, "method": method, "params": params})
		if _, e = in.Write(append(b, '\n')); e != nil {
			t.Fatal(e)
		}
		for scan.Scan() {
			var m map[string]any
			if json.Unmarshal(scan.Bytes(), &m) != nil {
				t.Fatal("invalid native ACP response")
			}
			if m["method"] == "session/update" {
				params, _ := m["params"].(map[string]any)
				update, _ := params["update"].(map[string]any)
				if update["sessionUpdate"] == "agent_message_chunk" {
					content, _ := update["content"].(map[string]any)
					if text, ok := content["text"].(string); ok {
						answer.WriteString(text)
					}
				}
			}
			if m["id"] == float64(n) {
				if err := m["error"]; err != nil {
					t.Fatalf("native %s: %v", method, err)
				}
				v, ok := m["result"].(map[string]any)
				if !ok {
					t.Fatal("missing native result")
				}
				return v
			}
		}
		t.Fatalf("native ACP ended before %s: %v", method, scan.Err())
		return nil
	}
	call(1, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}, "clientInfo": map[string]any{"name": "Antigravity session adoption fixture", "version": "1"}})
	result := call(2, "session/new", map[string]any{"cwd": f.project, "mcpServers": []any{}})
	id, _ := result["sessionId"].(string)
	if id == "" {
		t.Fatal("native session/new missing ID")
	}
	t.Cleanup(func() {
		_, _, _ = f.run("stop", "--force")
		c := exec.Command(binary, "conversations", "clean", "--yes", id)
		c.Dir = f.project
		c.Env = f.env
		b, e := c.CombinedOutput()
		t.Logf("Adoption fixture owned session cleanup %s: %v %s", id, e, b)
	})
	models, _ := result["models"].(map[string]any)
	model, _ := models["currentModelId"].(string)
	if model == "" {
		t.Fatal("native current model missing")
	}
	model = "gemini-3.8-flash-low"
	call(3, "session/set_model", map[string]any{"sessionId": id, "modelId": model})
	if !modelFree {
		call(4, "session/prompt", map[string]any{"sessionId": id, "prompt": []map[string]string{{"type": "text", "text": "Reply with exactly the one word READY. Do not use any tools."}}})
		proof, _ := json.Marshal(map[string]any{"session": id, "model": model, "deliberate_tasks": 1, "answer": answer.String(), "folder": f.project})
		_ = os.WriteFile(filepath.Join(os.Getenv("ANTIGRAVITY_EVIDENCE"), "native-adoption-setup.json"), proof, 0600)
		if strings.TrimSpace(answer.String()) != "READY" {
			t.Fatalf("native one-word setup answer %q", answer.String())
		}
	}
	_ = in.Close()
	_ = p.Wait()
	p.Process = nil
	// Agy's selected model is process-local. The native load response, not
	// the setup process's selection, is the adoption oracle.
	p = exec.CommandContext(ctx, binary, "acp")
	p.Dir, p.Env = f.project, f.env
	in, e = p.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	out, e = p.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e = p.Start(); e != nil {
		t.Fatal(e)
	}
	scan = bufio.NewScanner(out)
	scan.Buffer(make([]byte, 4096), 2<<20)
	call(5, "initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}})
	loaded := call(6, "session/load", map[string]any{"sessionId": id, "cwd": f.project, "mcpServers": []any{}})
	loadedModels, _ := loaded["models"].(map[string]any)
	model, _ = loadedModels["currentModelId"].(string)
	if model == "" {
		t.Fatal("native load current model missing")
	}
	loadProof, _ := json.Marshal(map[string]any{"session": id, "folder": f.project, "models": loadedModels})
	_ = os.WriteFile(filepath.Join(os.Getenv("ANTIGRAVITY_EVIDENCE"), "native-adoption-load.json"), loadProof, 0600)
	_ = in.Close()
	_ = p.Wait()
	p.Process = nil
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"antigravity_binary": binary, "claude_binary": "/bin/false", "codex_binary": "/bin/false", "copilot_binary": "/bin/false", "opencode_binary": "/bin/false"})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	f.writeCfg("templates.json", `{"antigravity":{"adapter":"antigravity-acp","sandbox":"danger-full-access"}}`)
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	owner := f.operator()
	h := &managedRealHost{f: f, owner: owner}
	f.waitFor(60*time.Second, func() bool {
		var d struct {
			Hosts []struct {
				ID     string          `json:"host_id"`
				Report json.RawMessage `json:"report"`
			} `json:"hosts"`
		}
		f.do(http.MethodGet, "/v1/hosts", owner, nil).decode(t, &d)
		for _, x := range d.Hosts {
			if strings.Contains(string(x.Report), id) {
				h.hostID = x.ID
				_ = os.WriteFile(filepath.Join(os.Getenv("ANTIGRAVITY_EVIDENCE"), "adoption-host-report.json"), x.Report, 0600)
				return true
			}
		}
		return false
	}, "own prompted native session offered in Add existing candidates")
	r := f.do(http.MethodPost, "/v1/workers", owner, map[string]any{"kind": "add_existing", "idempotency_key": "antigravity-native-adopt", "args": map[string]any{"host": h.hostID, "template": "antigravity", "adapter": "antigravity-acp", "conversation": id, "display_name": "antigravity own adopted conversation", "description": "Native session adoption", "autocompact": "auto"}})
	if r.Status != 201 {
		t.Fatalf("adopt: %d %s", r.Status, r.Body)
	}
	var created managedCreated
	r.decode(t, &created)
	cmd := h.waitCommand(created.MemberID, created.Command.CommandID, 150*time.Second)
	if cmd.State != "done" {
		t.Fatalf("adopt state %s text %v", cmd.State, cmd.ResultText)
	}
	h.waitState(created.MemberID, "running", 30*time.Second)
	w := h.worker(created.MemberID)
	workerProof, _ := json.Marshal(w)
	_ = os.WriteFile(filepath.Join(os.Getenv("ANTIGRAVITY_EVIDENCE"), "adopted-worker.json"), workerProof, 0600)
	if w.Model == nil || *w.Model != model {
		t.Fatalf("adopted model %v expected %s", func() any {
			if w.Model == nil {
				return nil
			}
			return *w.Model
		}(), model)
	}
	db, e := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(f.teamup(), "data/room.sqlite3"), RawQuery: "mode=ro"}).String())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var got string
	if e = db.QueryRow("SELECT connector_subject_value FROM agent_members WHERE member_id = ?", created.MemberID).Scan(&got); e != nil {
		t.Fatal(e)
	}
	if got != id {
		t.Fatalf("adopted ID changed %s -> %s", id, got)
	}
	t.Logf("Adoption preserved native session=%s model=%s folder=%s", id, model, f.project)
}
