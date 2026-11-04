//go:build acceptance && p6one

package followup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// MANAGEDROOT e625365, M-1..M-3. These execute the selected core's main,
// not cli.Run or a connector function; all state and peers belong to a scratch room.
var managedrootApps = []struct{ app, adapter, namespace string }{
	{"claude", "claude-stream-json", "claude-code-session-v1"},
	{"codex", "codex-app-server", "codex"},
	{"opencode", "opencode-service", "opencode"},
	{"copilot", "copilot-acp", "copilot"},
}

func managedrootSibling(t *testing.T, f *fixture) string {
	t.Helper()
	p := filepath.Join(f.root, "unbound-worker")
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	for dir := p; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".teamup", "project.json")); err == nil {
			t.Fatalf("fixture sibling has ancestor binding at %s", dir)
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return p
}

func managedrootStop(t *testing.T, cmd *exec.Cmd, input io.Closer, done <-chan error) {
	t.Helper()
	if input != nil {
		_ = input.Close()
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Error("connector required exact-PID kill after shutdown deadline")
	}
}

func TestMANAGEDROOTA1SelectedEntrypointFromUnboundSibling(t *testing.T) {
	for _, app := range managedrootApps {
		t.Run(app.app, func(t *testing.T) {
			f := newFixture(t)
			f.up()
			owner := f.operator()
			host := f.installFakeHost("fu.host", "Managed root fixture", app.adapter)
			effort := any("medium")
			model := p6Model
			if app.app == "copilot" {
				effort = nil
				model = "auto"
			}
			template, _ := json.Marshal(map[string]any{"worker": map[string]any{"adapter": app.adapter}})
			f.writeCfg("templates.json", string(template))
			if out, code := f.reload(); code != 0 {
				t.Fatalf("templates: %d %s", code, out)
			}
			rep := host.call(http.MethodPut, "/v1/hosts/self", map[string]any{"default_folder": f.project, "adapters": []any{map[string]any{"adapter": app.adapter, "available": true, "default_model": model, "default_effort": effort, "models": []any{map[string]any{"model": model, "efforts": []string{"medium"}}}, "remove_options": []string{"keep"}, "candidates": []any{}, "capabilities": map[string]any{"compact": false, "stop_task": false, "change_model": true}}}})
			if rep.Status != 204 {
				t.Fatalf("host report: %d %s", rep.Status, rep.Body)
			}
			folder := managedrootSibling(t, f)
			res := f.do(http.MethodPost, "/v1/workers", owner, map[string]any{"kind": "create", "idempotency_key": "managedroot-" + app.app, "args": map[string]any{"host": host.serviceID, "template": "worker", "folder": folder, "model": model, "effort": effort, "display_name": "Root " + app.app, "description": "", "autocompact": "auto"}})
			if res.Status != 201 {
				t.Fatalf("create precondition: %d %s", res.Status, res.Body)
			}
			var c p6Created
			res.decode(t, &c)
			subject := "123e4567-e89b-42d3-a456-426614174000"
			if app.app == "opencode" {
				subject = "ses_managedroot12345678901234"
			}
			rep = host.call(http.MethodPut, "/v1/hosts/self/workers/"+c.MemberID, map[string]any{"adapter": app.adapter, "state": "starting", "sub_state": nil, "reason": nil, "model": model, "effort": effort, "context": nil, "quota": []any{}, "recovering_since": nil, "autocompact": "auto", "rebind": map[string]any{"command_id": c.Command.CommandID, "subject": map[string]any{"namespace": app.namespace, "value": subject}}})
			if rep.Status != 204 {
				t.Fatalf("subject precondition: %d %s", rep.Status, rep.Body)
			}
			link := f.newFakeLink("welcome")
			nonce := strings.Repeat("ac", 32)
			cmd := exec.Command(f.executable(), "connector", app.app, "mcp", "--managed", "--project", f.project)
			cmd.Dir = folder
			cmd.Env = append(append([]string{}, f.env...), managedEnv(link.path, c.MemberID, nonce, app.namespace+":"+subject, "")...)
			cmd.Env = append(cmd.Env, "TEAMUP_MANAGED_HTTP_TOKEN="+strings.Repeat("ab", 32))
			log, err := os.Create(filepath.Join(f.root, app.app+"-managed.stderr"))
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			cmd.Stderr = log
			out, err := os.Create(filepath.Join(f.root, app.app+"-managed.stdout"))
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			cmd.Stdout = out
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			exited := false
			defer func() {
				if !exited {
					managedrootStop(t, cmd, input, done)
				}
			}()
			timer := time.NewTimer(15 * time.Second)
			defer timer.Stop()
			hello, joined := false, false
			for !joined {
				select {
				case frame := <-link.frames:
					switch frame["type"] {
					case "hello":
						hello = frame["member_id"] == c.MemberID && frame["launch_nonce"] == nonce
					case "joined":
						joined = true
					}
				case err := <-done:
					exited = true
					raw, _ := os.ReadFile(log.Name())
					t.Fatalf("A-1 selected entrypoint exited before joined: %v; stderr=%s", err, raw)
				case <-timer.C:
					raw, _ := os.ReadFile(log.Name())
					t.Fatalf("A-1 no joined within 15s: hello=%v stderr=%s", hello, raw)
				}
			}
			if !hello {
				t.Error("joined without the correct managed hello")
			}
			online := false
			for _, m := range f.members(owner) {
				if m.ID == c.MemberID {
					online = m.Presence == "online"
				}
			}
			if !online {
				t.Error("joined member is not online")
			}
			raw, _ := os.ReadFile(log.Name())
			if strings.Contains(string(raw), "no binding found") {
				t.Fatalf("discovery error after join: %s", raw)
			}
			t.Logf("A-1 %s selected_core=%s worker_cwd=%s hello/joined/online", app.app, f.executable(), folder)
		})
	}
}

func TestMANAGEDROOTA2ProjectRefusals(t *testing.T) {
	f := newFixture(t)
	f.up()
	owner := f.operator()
	unbound := managedrootSibling(t, f)
	link := f.newFakeLink("welcome")
	for _, app := range managedrootApps {
		for _, row := range []struct {
			name string
			tail []string
			want string
		}{
			{"missing", nil, "Managed connectors need --project <absolute project root>."},
			{"relative", []string{"--project", "relative"}, "Managed connectors need --project <absolute project root>."},
			{"unbound", []string{"--project", unbound}, fmt.Sprintf("no binding found from %q", unbound)},
		} {
			t.Run(app.app+"/"+row.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
				defer cancel()
				args := append([]string{"connector", app.app, "mcp", "--managed"}, row.tail...)
				cmd := exec.CommandContext(ctx, f.executable(), args...)
				cmd.Dir = f.project
				subject := "123e4567-e89b-42d3-a456-426614174000"
				if app.app == "opencode" {
					subject = "ses_managedroot12345678901234"
				}
				cmd.Env = append(append([]string{}, f.env...), managedEnv(link.path, "mem_00000000000000000000000000", strings.Repeat("ab", 32), app.namespace+":"+subject, "")...)
				cmd.Env = append(cmd.Env, "TEAMUP_MANAGED_HTTP_TOKEN="+strings.Repeat("ab", 32))
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				err := cmd.Run()
				code := 0
				if e, ok := err.(*exec.ExitError); ok {
					code = e.ExitCode()
				}
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				if code != 4 || !strings.Contains(stderr.String(), row.want) {
					t.Errorf("A-2 want exit4 + %q; got exit%d stderr=%s", row.want, code, stderr.String())
				}
				select {
				case frame := <-link.frames:
					t.Errorf("refused launch opened managed link: %v", frame)
				default:
				}
				for _, m := range f.members(owner) {
					if m.Kind == "agent" && m.Presence == "online" {
						t.Errorf("refused launch joined %s", m.ID)
					}
				}
			})
		}
	}
}

func TestMANAGEDROOTA3PersonRunDiscoveryUnchanged(t *testing.T) {
	f := newFixture(t)
	f.up()
	owner := f.operator()
	outside := managedrootSibling(t, f)
	t.Run("inside_joins", func(t *testing.T) {
		text, failed, stderr := protocolClientJoin(t, f, "claude")
		if failed || !strings.Contains(text, "joined_ready") {
			t.Fatalf("person inside must join: failed=%v text=%s stderr=%s", failed, text, stderr)
		}
		n := 0
		for _, m := range f.members(owner) {
			if m.Kind == "agent" && m.Presence == "online" {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("person inside online=%d want1", n)
		}
	})
	for _, row := range []struct {
		name, dir string
		extra     []string
		code      int
		want      string
	}{
		{"outside_discovery", outside, nil, 4, fmt.Sprintf("no binding found from %q", outside)},
		{"project_without_managed", f.project, []string{"--project", f.project}, 2, "usage:"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd := exec.Command(f.executable(), append([]string{"connector", "claude", "mcp"}, row.extra...)...)
			cmd.Dir = row.dir
			cmd.Env = f.env
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err := cmd.Run()
			code := 0
			if e, ok := err.(*exec.ExitError); ok {
				code = e.ExitCode()
			}
			if code != row.code || !strings.Contains(stderr.String(), row.want) {
				t.Fatalf("want exit%d %q got exit%d %s", row.code, row.want, code, stderr.String())
			}
		})
	}
}

// A-4 crosses the real server, host actor and adapter; only native transports
// are model-free peers. Capture the command offered to the native app, not a
// reconstructed expected command or a source-text search.
func TestMANAGEDROOTA4HostLaunchCarriesProject(t *testing.T) {
	f := newFixture(t)
	f.installSessionManager()
	native := filepath.Join(f.root, "peers")
	f.goBuildTagged("plugins/session-manager", filepath.Join(native, "peer"), "./acceptance/managedroot-native", "acceptance")
	raw, err := os.ReadFile(filepath.Join(native, "peer"))
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"codex", "opencode", "copilot"} {
		if err = os.WriteFile(filepath.Join(native, app), raw, 0700); err != nil {
			t.Fatal(err)
		}
	}
	claude := filepath.Join(f.root, "fakeclaude", "claude")
	f.goBuildTagged(".", claude, "./acceptance/followup/fake-claude", "acceptance")
	cfg, _ := json.Marshal(map[string]any{"claude_binary": claude, "codex_binary": filepath.Join(native, "codex"), "opencode_binary": filepath.Join(native, "opencode"), "copilot_binary": filepath.Join(native, "copilot")})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(cfg))
	templates := map[string]any{}
	for _, app := range managedrootApps {
		templates[app.app] = map[string]any{"adapter": app.adapter}
	}
	tpl, _ := json.Marshal(templates)
	f.writeCfg("templates.json", string(tpl))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	owner := f.operator()
	var hostID string
	var adapters []struct {
		Adapter   string `json:"adapter"`
		Available bool   `json:"available"`
		Models    []struct {
			Model   string   `json:"model"`
			Efforts []string `json:"efforts"`
		} `json:"models"`
		Reason *string `json:"reason"`
	}
	f.waitFor(60*time.Second, func() bool {
		var d struct {
			Hosts []struct {
				ID     string `json:"host_id"`
				Report struct {
					Adapters []struct {
						Adapter   string `json:"adapter"`
						Available bool   `json:"available"`
						Models    []struct {
							Model   string   `json:"model"`
							Efforts []string `json:"efforts"`
						} `json:"models"`
						Reason *string `json:"reason"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}
		f.do(http.MethodGet, "/v1/hosts", owner, nil).decode(t, &d)
		if len(d.Hosts) != 1 || len(d.Hosts[0].Report.Adapters) != 4 {
			return false
		}
		hostID = d.Hosts[0].ID
		adapters = d.Hosts[0].Report.Adapters
		return true
	}, "four real adapter capability results")
	folder := managedrootSibling(t, f)
	for _, app := range managedrootApps {
		t.Run(app.app, func(t *testing.T) {
			model := ""
			var effort any
			for _, a := range adapters {
				if a.Adapter == app.adapter {
					if !a.Available || len(a.Models) == 0 {
						t.Fatalf("fixture precondition %s unavailable: %+v", app.app, a)
					}
					model = a.Models[0].Model
					if len(a.Models[0].Efforts) > 0 {
						effort = a.Models[0].Efforts[0]
					}
				}
			}
			if model == "" {
				t.Fatal("missing listed model")
			}
			res := f.do(http.MethodPost, "/v1/workers", owner, map[string]any{"kind": "create", "idempotency_key": "managedroot-host-" + app.app, "args": map[string]any{"host": hostID, "template": app.app, "folder": folder, "model": model, "effort": effort, "display_name": "Launch " + app.app, "description": "", "autocompact": "auto"}})
			if res.Status != 201 {
				t.Fatalf("host create: %d %s", res.Status, res.Body)
			}
			var c p6Created
			res.decode(t, &c)
			var command []string
			deadline := time.Now().Add(30 * time.Second)
			for len(command) == 0 && time.Now().Before(deadline) {
				switch app.app {
				case "claude":
					files, _ := filepath.Glob(filepath.Join(f.root, "fakeclaude", "records", "launch-*.json"))
					for _, file := range files {
						var l p6Launch
						b, _ := os.ReadFile(file)
						if json.Unmarshal(b, &l) == nil && l.Env["TEAMUP_MANAGED_MEMBER"] == c.MemberID {
							v, ok := argValue(l.Args, "--mcp-config")
							if ok {
								var doc struct {
									MCP map[string]struct {
										Command string   `json:"command"`
										Args    []string `json:"args"`
									} `json:"mcpServers"`
								}
								if json.Unmarshal([]byte(v), &doc) == nil {
									s := doc.MCP["teamup"]
									command = append([]string{s.Command}, s.Args...)
								}
							}
						}
					}
				case "codex", "opencode":
					data, _ := os.ReadFile(filepath.Join(native, "observations.jsonl"))
					for _, line := range bytes.Split(data, []byte("\n")) {
						var row struct {
							App, Kind string
							Value     json.RawMessage
						}
						if json.Unmarshal(line, &row) != nil || row.App != app.app {
							continue
						}
						if app.app == "codex" && row.Kind == "thread/resume" {
							var p struct {
								Config struct {
									Servers map[string]struct {
										Command string   `json:"command"`
										Args    []string `json:"args"`
									} `json:"mcp_servers"`
								} `json:"config"`
							}
							if json.Unmarshal(row.Value, &p) == nil {
								s := p.Config.Servers["teamup"]
								command = append([]string{s.Command}, s.Args...)
							}
						}
						if app.app == "opencode" && row.Kind == "launch" {
							var v struct{ Config string }
							if json.Unmarshal(row.Value, &v) == nil && v.Config != "" {
								var cfg struct {
									MCP map[string]struct {
										Command []string `json:"command"`
									} `json:"mcp"`
								}
								if json.Unmarshal([]byte(v.Config), &cfg) == nil {
									command = cfg.MCP["teamup"].Command
								}
							}
						}
					}
				case "copilot":
					// Its tool server is a separate real selected-core child, not an ACP
					// config argument. Read only exact executable/cwd/managed argv matches.
					dirs, _ := os.ReadDir("/proc")
					for _, d := range dirs {
						if !d.IsDir() {
							continue
						}
						p := filepath.Join("/proc", d.Name())
						exe, _ := os.Readlink(filepath.Join(p, "exe"))
						if exe != f.executable() {
							continue
						}
						b, _ := os.ReadFile(filepath.Join(p, "cmdline"))
						args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
						if len(args) >= 5 && args[1] == "connector" && args[2] == "copilot" && args[3] == "mcp" && args[4] == "--managed" {
							env, _ := os.ReadFile(filepath.Join(p, "environ"))
							if bytes.Contains(env, []byte("TEAMUP_MANAGED_MEMBER="+c.MemberID+"\x00")) {
								command = args
							}
						}
					}
				}
				if len(command) == 0 {
					time.Sleep(10 * time.Millisecond)
				}
			}
			if len(command) == 0 {
				t.Fatalf("fixture precondition: no actual %s managed launch/config observed; retained host/native logs identify setup boundary", app.app)
			}
			got, _ := argValue(command, "--project")
			if got != f.project {
				t.Errorf("A-4 actual %s managed command must carry --project %s; got %q", app.app, f.project, command)
			}
			if command[0] != f.executable() {
				t.Errorf("managed command changed selected core: %q", command)
			}
			if !strings.Contains(strings.Join(command, " "), "connector "+app.app+" mcp --managed") {
				t.Errorf("wrong managed command: %q", command)
			}
			encoded, _ := json.Marshal(map[string]any{"app": app.app, "worker": c.MemberID, "command": command, "folder": folder})
			t.Logf("A-4 launch %s", encoded)
		})
	}
}
