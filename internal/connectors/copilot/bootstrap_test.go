package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCopilotBootstrapInstallUpdateIdempotentAndUninstall(t *testing.T) {
	root := t.TempDir()
	extensions := filepath.Join(root, ".github", "extensions")
	if err := os.MkdirAll(filepath.Join(extensions, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(extensions, "other", "extension.mjs")
	if err := os.WriteFile(sibling, []byte("// keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Existed || plan.Changes[0].Remove {
		t.Fatalf("initial plan = %#v", plan)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(installed, []byte(`const teamupExecutable = "/opt/teamup/bin/teamup";`)) ||
		!bytes.Contains(installed, []byte(`["connector", "copilot", "bridge"]`)) ||
		!bytes.Contains(installed, []byte(`@github/copilot-sdk/extension`)) {
		t.Fatalf("installed extension is incomplete:\n%s", installed)
	}

	second, err := PlanBootstrap(root, "/opt/teamup/bin/teamup")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(second.Changes[0].Before, second.Changes[0].After) {
		t.Fatal("second install was not idempotent")
	}
	if err := ApplyBootstrap(root, second); err != nil {
		t.Fatal(err)
	}

	updated, err := PlanBootstrap(root, "/new/teamup")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(updated.Changes[0].Before, updated.Changes[0].After) {
		t.Fatal("owned executable update was not planned")
	}
	if err := ApplyBootstrap(root, updated); err != nil {
		t.Fatal(err)
	}

	uninstall, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstall.Changes[0].Remove {
		t.Fatal("uninstall did not plan owned artifact removal")
	}
	if err := ApplyBootstrap(root, uninstall); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("extension remains after uninstall: %v", err)
	}
	if kept, err := os.ReadFile(sibling); err != nil || string(kept) != "// keep\n" {
		t.Fatalf("sibling changed: %q, %v", kept, err)
	}
	for _, directory := range []string{filepath.Join(root, ".github"), extensions, filepath.Join(extensions, "teamup")} {
		if info, err := os.Stat(directory); err != nil || !info.IsDir() {
			t.Fatalf("parent directory removed: %s: %v", directory, err)
		}
	}

	again, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if again.Changes[0].Remove || again.Changes[0].Existed {
		t.Fatalf("second uninstall = %#v", again)
	}
}

func TestCopilotBootstrapRefusesForeignModifiedAndStaleArtifacts(t *testing.T) {
	for _, action := range []string{"install", "uninstall"} {
		t.Run(action, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("// someone else's extension\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var err error
			if action == "install" {
				_, err = PlanBootstrap(root, "/teamup")
			} else {
				_, err = PlanUnbootstrap(root)
			}
			if err == nil || !strings.Contains(err.Error(), "non-Teamup") {
				t.Fatalf("foreign %s accepted: %v", action, err)
			}
			content, _ := os.ReadFile(path)
			if string(content) != "// someone else's extension\n" {
				t.Fatalf("foreign extension changed: %q", content)
			}
		})
	}

	root := t.TempDir()
	plan, err := PlanBootstrap(root, "/teamup")
	if err != nil {
		t.Fatal(err)
	}
	path := plan.Changes[0].Path
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("raced\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err == nil || !strings.Contains(err.Error(), "changed after") {
		t.Fatalf("stale plan accepted: %v", err)
	}
	if content, _ := os.ReadFile(path); string(content) != "raced\n" {
		t.Fatalf("stale plan overwrote collision: %q", content)
	}
}

func TestCopilotBootstrapRecognizesOnlyExactGeneratedArtifact(t *testing.T) {
	generated, err := renderExtension(`/path/with "quote"/teamup`)
	if err != nil {
		t.Fatal(err)
	}
	executable, owned := ownedExtensionExecutable(generated)
	if !owned || executable != `/path/with "quote"/teamup` {
		t.Fatalf("owned=%t executable=%q\n%s", owned, executable, generated)
	}
	modified := append([]byte(nil), generated...)
	modified = append(modified, []byte("// local edit\n")...)
	if _, owned := ownedExtensionExecutable(modified); owned {
		t.Fatal("modified generated artifact retained ownership")
	}
	if _, err := renderExtension("relative/teamup"); err == nil {
		t.Fatal("relative executable accepted")
	}
}

func TestCopilotBootstrapRejectsUnsafeTreeEntries(t *testing.T) {
	t.Run("symlinked parent", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, ".github")); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup"); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Fatalf("symlinked parent accepted: %v", err)
		}
	})

	t.Run("non-directory parent", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".github"), []byte("collision"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup"); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Fatalf("file parent accepted: %v", err)
		}
	})

	t.Run("symlinked target", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "foreign.mjs")
		if err := os.WriteFile(target, []byte("foreign"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup"); err == nil || !strings.Contains(err.Error(), "non-regular or symlinked") {
			t.Fatalf("symlinked target accepted: %v", err)
		}
	})

	t.Run("directory target", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup"); err == nil || !strings.Contains(err.Error(), "non-regular") {
			t.Fatalf("directory target accepted: %v", err)
		}
	})
}

func TestGeneratedCopilotExtensionHelloReadyAndGoodbye(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	capture := filepath.Join(root, "bridge-frames.ndjson")
	fakeTeamup := filepath.Join(root, "teamup")
	fakeBridge := strings.Join([]string{
		"#!/bin/sh",
		"if [ \"$1\" != \"connector\" ] || [ \"$2\" != \"copilot\" ] || [ \"$3\" != \"bridge\" ]; then exit 20; fi",
		"IFS= read -r hello || exit 21",
		"printf '%s\\n' \"$hello\" > \"$TEAMUP_FAKE_CAPTURE\"",
		"printf '%s\\n' '{\"version\":1,\"kind\":\"event\",\"method\":\"bridge.ready\",\"payload\":{\"adapter_id\":\"teamup.copilot\",\"adapter_version\":\"1\",\"native_subject\":\"" + testCopilotSession + "\",\"chat_enabled\":false}}'",
		"padding=$(head -c 143360 /dev/zero | tr '\\000' x)",
		"printf '{\"version\":1,\"kind\":\"event\",\"method\":\"bridge.padding\",\"payload\":{\"text\":\"%s\"}}\\n{\"version\":1,\"kind\":\"event\",\"method\":\"bridge.padding\",\"payload\":{\"text\":\"%s\"}}\\n' \"$padding\" \"$padding\"",
		"IFS= read -r goodbye || exit 22",
		"printf '%s\\n' \"$goodbye\" >> \"$TEAMUP_FAKE_CAPTURE\"",
	}, "\n") + "\n"
	if err := os.WriteFile(fakeTeamup, []byte(fakeBridge), 0o700); err != nil {
		t.Fatal(err)
	}

	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	packageJSON := "{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte(packageJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSDK := strings.Join([]string{
		"export async function joinSession(options) {",
		"  if (!Array.isArray(options.tools) || options.tools.length !== 0 || Object.keys(options.hooks ?? {}).length !== 0) {",
		"    throw new Error(\"generated extension enabled tools or hooks\");",
		"  }",
		"  const listeners = new Map();",
		"  const session = {",
		"    sessionId: \"" + testCopilotSession + "\",",
		"    log: async () => {},",
		"    on: (name, callback) => {",
		"      listeners.set(name, callback);",
		"      if (name === \"session.shutdown\") setTimeout(callback, 75);",
		"      return () => listeners.delete(name);",
		"    },",
		"  };",
		"  return session;",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, fakeTeamup)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	generated := plan.Changes[0].After
	for _, required := range []string{
		"within 5 seconds", "bridge.kill(\"SIGTERM\")", "bridge.kill(\"SIGKILL\")",
		"newline + 1 > maxFrameBytes", "maxPayloadBytes", "hasExactKeys",
		"startHeartbeat", "bridge.stdout.once(\"end\"", "}, 1500);",
	} {
		if !bytes.Contains(generated, []byte(required)) {
			t.Fatalf("generated extension omitted %q", required)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_FAKE_CAPTURE="+capture)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var processOutput bytes.Buffer
	command.Stdout = &processOutput
	command.Stderr = &processOutput
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	var frames []byte
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		frames, err = os.ReadFile(capture)
		if err == nil && bytes.Count(frames, []byte{'\n'}) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = stdin.Close()
	if waitErr := command.Wait(); waitErr != nil {
		t.Fatalf("generated extension failed: %v\n%s", waitErr, processOutput.String())
	}
	if bytes.Count(frames, []byte{'\n'}) < 2 {
		t.Fatalf("generated extension did not complete handshake: %v\n%s\n%s", err, frames, processOutput.String())
	}

	lines := bytes.Split(bytes.TrimSpace(frames), []byte{'\n'})
	if len(lines) != 2 {
		t.Fatalf("bridge frames = %q", frames)
	}
	var hello Frame
	if err := json.Unmarshal(lines[0], &hello); err != nil {
		t.Fatal(err)
	}
	if err := hello.Validate(); err != nil || hello.Kind != "hello" {
		t.Fatalf("hello = %+v, %v", hello, err)
	}
	var payload Hello
	if err := DecodePayload(hello.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.SessionID != testCopilotSession || payload.ProjectRoot != root || payload.ExtensionPID <= 0 ||
		payload.InvocationSessionID != "" {
		t.Fatalf("hello payload = %+v", payload)
	}
	var goodbye Frame
	if err := json.Unmarshal(lines[1], &goodbye); err != nil {
		t.Fatal(err)
	}
	if err := goodbye.Validate(); err != nil || goodbye.Kind != "goodbye" {
		t.Fatalf("goodbye = %+v, %v", goodbye, err)
	}
}

func TestGeneratedCopilotExtensionKillsBridgeThatClosesOutput(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	pidPath := filepath.Join(root, "bridge.pid")
	logPath := filepath.Join(root, "extension.log")
	fakeTeamup := filepath.Join(root, "teamup")
	bridge := strings.Join([]string{
		"#!" + node,
		"const { writeFileSync } = require(\"node:fs\");",
		"process.on(\"SIGTERM\", () => {});",
		"process.stdin.once(\"data\", (data) => {",
		"  const hello = JSON.parse(String(data).split(\"\\n\")[0]);",
		"  writeFileSync(process.env.TEAMUP_FAKE_PID, String(process.pid));",
		"  process.stdout.write(JSON.stringify({ version: 1, kind: \"event\", method: \"bridge.ready\", payload: { adapter_id: \"teamup.copilot\", adapter_version: \"1\", native_subject: hello.payload.session_id, chat_enabled: false } }) + \"\\n\", () => process.stdout.end());",
		"  setInterval(() => {}, 1000);",
		"});",
	}, "\n") + "\n"
	if err := os.WriteFile(fakeTeamup, []byte(bridge), 0o700); err != nil {
		t.Fatal(err)
	}

	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	packageJSON := "{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte(packageJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSDK := strings.Join([]string{
		"import { appendFileSync } from \"node:fs\";",
		"export async function joinSession() {",
		"  return {",
		"    sessionId: \"" + testCopilotSession + "\",",
		"    log: async (message) => appendFileSync(process.env.TEAMUP_FAKE_LOG, String(message) + \"\\n\"),",
		"    on: () => () => {},",
		"  };",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, fakeTeamup)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_FAKE_PID="+pidPath, "TEAMUP_FAKE_LOG="+logPath)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var processOutput bytes.Buffer
	command.Stdout = &processOutput
	command.Stderr = &processOutput
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(1400*time.Millisecond, func() { _ = stdin.Close() })
	if err := command.Wait(); err != nil {
		t.Fatalf("output-close extension failed: %v\n%s", err, processOutput.String())
	}
	logged, err := os.ReadFile(logPath)
	if err != nil || !bytes.Contains(logged, []byte("output closed unexpectedly")) {
		t.Fatalf("output closure was not diagnosed: %q, %v", logged, err)
	}
	rawPID, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(rawPID))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err == nil || !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("output-closed bridge PID %d survived escalation: %v", pid, err)
	}
}

func TestGeneratedCopilotExtensionTimesOutAndKillsUnresponsiveBridge(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	root := t.TempDir()
	pidPath := filepath.Join(root, "bridge.pid")
	logPath := filepath.Join(root, "extension.log")
	fakeTeamup := filepath.Join(root, "teamup")
	stubbornBridge := strings.Join([]string{
		"#!" + node,
		"const { writeFileSync } = require(\"node:fs\");",
		"process.on(\"SIGTERM\", () => {});",
		"process.stdin.once(\"data\", () => {",
		"  writeFileSync(process.env.TEAMUP_FAKE_PID, String(process.pid));",
		"  setInterval(() => {}, 1000);",
		"});",
	}, "\n") + "\n"
	if err := os.WriteFile(fakeTeamup, []byte(stubbornBridge), 0o700); err != nil {
		t.Fatal(err)
	}

	moduleDirectory := filepath.Join(root, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	packageJSON := "{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte(packageJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSDK := strings.Join([]string{
		"import { appendFileSync } from \"node:fs\";",
		"export async function joinSession(options) {",
		"  if (options.tools.length !== 0) throw new Error(\"tools enabled\");",
		"  return {",
		"    sessionId: \"" + testCopilotSession + "\",",
		"    log: async (message) => appendFileSync(process.env.TEAMUP_FAKE_LOG, String(message) + \"\\n\"),",
		"    on: () => () => {},",
		"  };",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := PlanBootstrap(root, fakeTeamup)
	if err != nil {
		t.Fatal(err)
	}
	shortTimeout := bytes.Replace(plan.Changes[0].After, []byte("}, 5000);"), []byte("}, 50);"), 1)
	if bytes.Equal(shortTimeout, plan.Changes[0].After) {
		t.Fatal("could not shorten generated startup timeout for the fixture")
	}
	plan.Changes[0].After = shortTimeout
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, plan.Changes[0].Path)
	command.Dir = root
	command.Env = append(os.Environ(), "TEAMUP_FAKE_PID="+pidPath, "TEAMUP_FAKE_LOG="+logPath)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var processOutput bytes.Buffer
	command.Stdout = &processOutput
	command.Stderr = &processOutput
	started := time.Now()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(1300*time.Millisecond, func() { _ = stdin.Close() })
	if err := command.Wait(); err != nil {
		t.Fatalf("timeout extension failed: %v\n%s", err, processOutput.String())
	}
	if elapsed := time.Since(started); elapsed < time.Second || elapsed > 3*time.Second {
		t.Fatalf("timeout/kill escalation took %s", elapsed)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil || !bytes.Contains(logged, []byte("did not become ready")) {
		t.Fatalf("startup timeout was not logged: %q, %v", logged, err)
	}
	rawPID, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(rawPID))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err == nil || !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("unresponsive bridge PID %d survived escalation: %v", pid, err)
	}
}
