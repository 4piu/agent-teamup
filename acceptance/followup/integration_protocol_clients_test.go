//go:build acceptance

package followup

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// FUC-3e and the connector arm of FUC-3g, follow-up R-14..R-19.
// These drive each shipping connector entry point against a real room.
// Controlled MCP/bridge peers isolate the protocol boundary; this is not
// native-application or generated-plugin acceptance.
func TestIntegrationProtocolClientRefusalDirections(t *testing.T) {
	for _, direction := range []struct{ name, flags, sentence string }{
		{"room_newer", "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minConnectorProtocol=2", updateSentence},
		{"client_newer", "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2", newerRoomSentence},
	} {
		t.Run(direction.name, func(t *testing.T) {
			// Build once per direction; each client gets its own room and home.
			seed := newFixtureWithBuild(t, direction.flags)
			variant := seed.selectedCore()
			for _, app := range []string{"claude", "codex", "opencode", "copilot"} {
				t.Run(app, func(t *testing.T) {
					before, beforeDigest := binary, os.Getenv("FU_EXPECTED_SHA256")
					binary = variant
					setProtocolArtifactDigest(t, variant)
					f := func() *fixture {
						defer func() { binary = before; _ = os.Setenv("FU_EXPECTED_SHA256", beforeDigest) }()
						return newFixture(t)
					}()
					f.up()
					text, failed, log := protocolClientJoin(t, f, app)
					if !failed || !strings.Contains(text, direction.sentence) {
						t.Fatalf("R-19 %s %s: want error tool result containing %q; failed=%v text=%s stderr=%s", direction.name, app, direction.sentence, failed, text, log)
					}
					other := updateSentence
					if direction.sentence == other {
						other = newerRoomSentence
					}
					if strings.Contains(text, other) {
						t.Fatalf("wrong-direction wording also shown: %s", text)
					}
					t.Logf("R-19 %s %s refusal: %s; stderr=%s", direction.name, app, text, log)
					if direction.name == "client_newer" {
						// Observe with protocol 2 so the observer itself is admissible
						// under either test build; never use a rejected client's handle.
						r := f.do("POST", "/v1/sessions/operator", "", map[string]any{"attach_human": false, "connector_protocol": 2})
						var v struct {
							Handle string `json:"session_handle"`
						}
						r.decode(t, &v)
						if r.Status >= 300 || v.Handle == "" {
							t.Fatalf("observer bootstrap: %d %s", r.Status, r.Body)
						}
						agents := 0
						for _, member := range f.members(v.Handle) {
							if member.Kind == "agent" {
								agents++
								if member.Presence != "offline" {
									t.Fatalf("refused join left member online: %+v", member)
								}
							}
						}
						if agents > 1 {
							t.Fatalf("one refused join enrolled %d agents", agents)
						}
					}
				})
			}
		})
	}
}

func setProtocolArtifactDigest(t *testing.T, path string) {
	t.Helper()
	// Reuse the fixture's exact-artifact verification, including the hash.
	digest, err := toolchain.SHA256File(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Setenv("FU_EXPECTED_SHA256", digest); err != nil {
		t.Fatal(err)
	}
}

type protocolToolCall func(string, map[string]any) (string, bool)
type protocolAfterJoin func(protocolToolCall, int) (string, bool)

func protocolClientJoin(t *testing.T, f *fixture, app string, after ...protocolAfterJoin) (string, bool, string) {
	t.Helper()
	subject := "ef17b57a-b5d9-4fc6-8d2d-a8dd02003a01"
	logPath := filepath.Join(f.root, app+"-protocol.stderr")
	stderr, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	readLog := func() string { b, _ := os.ReadFile(logPath); return string(b) }
	args := []string{"connector", app, "mcp"}
	env := append([]string{}, f.env...)
	if app == "claude" {
		env = append(env, "CLAUDE_CODE_SESSION_ID="+subject, "CLAUDE_PROJECT_DIR="+f.project, "TEAMUP_EXPECTED_ROOM_ID="+f.projectID())
	} else if app == "codex" {
		// Persist only the structured first record expected by this connector.
		// No native CLI is run; this is a controlled root-conversation peer.
		profile := filepath.Join(f.root, "codex-profile")
		dir := filepath.Join(profile, "sessions", "2026", "11", "02")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		record := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"source\":\"cli\"}}\n", subject)
		if err := os.WriteFile(filepath.Join(dir, "rollout-"+subject+".jsonl"), []byte(record), 0600); err != nil {
			t.Fatal(err)
		}
		env = append(env, "CODEX_HOME="+profile)
		args = append(args, "--codex-bin", "/bin/false", "--expected-room-id", f.projectID())
	} else {
		args[2] = "bridge"
	}
	cmd := exec.Command(f.executable(), args...)
	cmd.Dir, cmd.Env, cmd.Stderr = f.project, env, stderr
	if app == "claude" || app == "codex" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		client := mcp.NewClient(&mcp.Implementation{Name: "protocol-controlled-peer", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatalf("MCP fixture connect %s: %v; %s", app, err, readLog())
		}
		t.Cleanup(func() { _ = session.Close() })
		call := func(name string, args map[string]any) (string, bool) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			params := &mcp.CallToolParams{Name: name, Arguments: args}
			if app == "codex" {
				params.Meta = mcp.Meta{"threadId": subject}
			}
			result, err := session.CallTool(ctx, params)
			if err != nil {
				t.Fatalf("MCP fixture %s %s: %v; %s", app, name, err, readLog())
			}
			var text []string
			for _, part := range result.Content {
				if p, ok := part.(*mcp.TextContent); ok {
					text = append(text, p.Text)
				}
			}
			return strings.Join(text, "\n"), result.IsError
		}
		text, failed := call("join", map[string]any{"session_id": subject, "idempotency_key": "protocol-direction-join"})
		if len(after) > 0 {
			if failed || !strings.Contains(text, "joined_ready") {
				t.Fatalf("initial join before upgrade: error=%v %s; stderr=%s", failed, text, readLog())
			}
			text, failed = after[0](call, cmd.Process.Pid)
		}
		return text, failed, readLog()
	}
	version, pidField := 2, "extension_pid"
	if app == "opencode" {
		version, pidField, subject = 1, "plugin_pid", "ses_protocolcontrolled0001"
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	write := func(frame any) {
		raw, e := json.Marshal(frame)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = io.WriteString(stdin, string(raw)+"\n"); e != nil {
			t.Fatal(e)
		}
	}
	lines := make(chan []byte, 32)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			lines <- append([]byte(nil), scanner.Bytes()...)
		}
	}()
	read := func() map[string]any {
		select {
		case raw, ok := <-lines:
			if !ok {
				t.Fatalf("%s bridge EOF: %s", app, readLog())
			}
			var frame map[string]any
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatal(err)
			}
			return frame
		case <-time.After(15 * time.Second):
			t.Fatalf("%s bridge timeout: %s", app, readLog())
			return nil
		}
	}
	write(map[string]any{"version": version, "kind": "hello", "payload": map[string]any{"session_id": subject, "project_root": f.project, pidField: os.Getpid(), "expected_room_id": f.projectID(), "child_generation": 1}})
	ready := read()
	if ready["method"] != "bridge.ready" {
		t.Fatalf("%s bridge readiness: %v", app, ready)
	}
	sequence := 0
	call := func(method string, args map[string]any) (string, bool) {
		sequence++
		id := fmt.Sprintf("protocol-%d", sequence)
		write(map[string]any{"version": version, "kind": "request", "id": id, "method": "chat." + method, "payload": args})
		for {
			frame := read()
			if frame["kind"] != "response" || frame["id"] != id {
				continue
			}
			raw, _ := json.Marshal(frame)
			return string(raw), frame["error"] != nil
		}
	}
	text, failed := call("join", map[string]any{"idempotency_key": "protocol-direction-join"})
	if len(after) > 0 {
		if failed || !strings.Contains(text, "joined_ready") {
			t.Fatalf("initial join before upgrade: error=%v %s; stderr=%s", failed, text, readLog())
		}
		text, failed = after[0](call, cmd.Process.Pid)
	}
	return text, failed, readLog()
}

// FUC-3f: retain the original connector process across the supported normal
// stop, entry install --from, and server start. Claude's unchanged oracle is
// TestC7UpgradedRoomRefusesRunningConnector in acceptance/p3-storage.
func TestIntegrationProtocolUpgradeRunningClients(t *testing.T) {
	if err := os.MkdirAll(scratchParent(), 0700); err != nil {
		t.Fatal(err)
	}
	buildRoot, err := os.MkdirTemp(scratchParent(), "upgrade-entry-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(buildRoot) })
	var goEnv map[string]string
	raw, err := exec.Command("go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &goEnv); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(buildRoot, "teamup")
	build := exec.Command("go", "build", "-o", entry, "./cmd/teamup")
	build.Dir = (&fixture{t: t}).repoRoot()
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOPROXY=off", "GOSUMDB=off")
	if raw, err := build.CombinedOutput(); err != nil {
		t.Fatalf("entry build: %v %s", err, raw)
	}
	for _, app := range []string{"codex", "opencode", "copilot"} {
		t.Run(app, func(t *testing.T) {
			f := newFixture(t)
			f.up()
			text, failed, log := protocolClientJoin(t, f, app, func(call protocolToolCall, pid int) (string, bool) {
				if text, failed := call("inbox", map[string]any{"after_sequence": 0, "limit": 10}); failed {
					t.Fatalf("initial inbox: %s", text)
				}
				proc := fmt.Sprintf("/proc/%d/exe", pid)
				before, err := toolchain.SHA256File(proc)
				if err != nil {
					t.Fatal(err)
				}
				f.down()
				if err := syscall.Kill(pid, 0); err != nil {
					t.Fatalf("normal stop ended connector: %v", err)
				}
				install := exec.Command(entry, "install", "--from", f.repoRoot())
				install.Dir = f.project
				install.Env = append(append([]string{}, f.env...), "GOFLAGS=-ldflags=-X=github.com/4piu/agent-teamup/internal/connectorprotocol.minConnectorProtocol=2", "CGO_ENABLED=0", "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
				for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOROOT"} {
					install.Env = append(install.Env, key+"="+goEnv[key])
				}
				if raw, err := install.CombinedOutput(); err != nil {
					t.Fatalf("supported install --from: %v %s", err, raw)
				}
				after, err := toolchain.SHA256File(f.selectedCore())
				if err != nil || before == after {
					t.Fatalf("selected upgrade artifact unchanged: %s %v", after, err)
				}
				f.up()
				probe := f.do("POST", "/v1/sessions/operator", "", map[string]any{"attach_human": false, "connector_protocol": 1})
				if probe.Status != 409 || probe.errorCode() != "teamup_updated" {
					t.Fatalf("upgraded room minimum precondition: %d %s", probe.Status, probe.Body)
				}
				var result string
				var isError bool
				f.waitFor(60*time.Second, func() bool {
					result, isError = call("inbox", map[string]any{"after_sequence": 0, "limit": 10})
					return isError && strings.Contains(result, updateSentence)
				}, "unchanged running connector's next tool result shows update sentence")
				same, err := toolchain.SHA256File(proc)
				if err != nil || same != before {
					t.Fatalf("connector PID/binary changed: %s want%s err%v", same, before, err)
				}
				t.Logf("FUC-3f %s: connector pid%d binary%s retained; selected upgraded core%s; tool result=%s", app, pid, before, after, result)
				return result, isError
			})
			if !failed || !strings.Contains(text, updateSentence) || !strings.Contains(log, updateSentence) {
				t.Fatalf("FUC-3f %s must show update in tool result and stderr: error=%v text=%s stderr=%s", app, failed, text, log)
			}
		})
	}
}
