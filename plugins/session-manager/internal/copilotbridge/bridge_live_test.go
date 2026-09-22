//go:build linux

package copilotbridge

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
)

func TestLiveCopilotACPHTTPBridgeExactLoad(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_COPILOT_ACP_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_COPILOT_ACP_LIVE=1 to run the real Copilot ACP HTTP bridge gate")
	}
	if testing.Short() {
		t.Skip("skipping live Copilot ACP gate in short mode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	copilot, err := exec.LookPath("copilot")
	if err != nil {
		copilot = filepath.Join(home, ".bun", "bin", "copilot")
		if info, statErr := os.Stat(copilot); statErr != nil || !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			t.Skip("Copilot CLI is not installed")
		}
	}
	sourceConfig := filepath.Join(home, ".copilot", "config.json")
	if _, err = os.Stat(sourceConfig); err != nil {
		t.Skip("Copilot authentication configuration is unavailable")
	}
	isolatedHome := filepath.Join(t.TempDir(), "copilot-home")
	if err = os.Mkdir(isolatedHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(sourceConfig, filepath.Join(isolatedHome, "config.json")); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	if output, err := exec.Command("git", "-C", project, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("initialize disposable repository: %v: %s", err, output)
	}
	environment := replaceEnvironment(os.Environ(), "COPILOT_HOME", isolatedHome)
	environment = replaceEnvironment(environment, "PWD", project)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge, err := Listen(ctx, Options{TeamupExecutable: fakeTeamup(t), Directory: project, Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = bridge.Close(closeCtx)
	})

	first := launchLiveCopilot(t, copilot, project, isolatedHome, environment)
	capabilities, err := first.Initialize(liveContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if capabilities.AgentVersion != copilotacp.PinnedVersion || !capabilities.LoadSession || !capabilities.HTTPMCP {
		t.Fatalf("Copilot ACP capabilities = %#v", capabilities)
	}
	mcpServer := bridge.MCPServer()
	session, err := first.NewSession(liveContext(t), project, []copilotacp.MCPServer{mcpServer})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Copilot ACP config options: %#v", session.ConfigOptions)
	if err = bridge.Bind(session.ID, first); err != nil {
		t.Fatal(err)
	}
	firstResult, err := first.Prompt(liveContext(t), session.ID, "You must call the status tool from the teamup MCP server exactly once. After the tool succeeds, respond with DONE. Do not call any other tool.")
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := bridge.AwaitAttach(liveAttachContext(t))
	if err != nil || evidence.SessionID != session.ID {
		t.Fatalf("first attachment = %#v, %v; prompt=%#v updates=%q stderr=%s diagnostics=%s", evidence, err, firstResult, first.Updates(), first.Stderr(), copilotDiagnostics(filepath.Join(isolatedHome, "logs"), mcpServer.Headers[0].Value))
	}
	closeController(t, first)

	second := launchLiveCopilot(t, copilot, project, isolatedHome, environment)
	if _, err = second.Initialize(liveContext(t)); err != nil {
		t.Fatal(err)
	}
	reference, err := copilotacp.NativeConversationReference(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := second.ResolveSessionReference(liveContext(t), project, reference)
	if err != nil || listed.ID != session.ID || listed.CWD != project {
		t.Fatalf("session list resolution = %#v, %v", listed, err)
	}
	loaded, err := second.LoadSession(liveContext(t), project, session.ID, []copilotacp.MCPServer{mcpServer})
	if err != nil || loaded.ID != session.ID {
		t.Fatalf("exact load = %#v, %v", loaded, err)
	}
	secondResult, err := second.Prompt(liveContext(t), session.ID, "You must call the status tool from the teamup MCP server exactly once. After the tool succeeds, respond with DONE. Do not call any other tool.")
	if err != nil {
		t.Fatal(err)
	}
	evidence, err = bridge.AwaitAttach(liveAttachContext(t))
	if err != nil || evidence.SessionID != session.ID {
		t.Fatalf("resumed attachment = %#v, %v; prompt=%#v updates=%q stderr=%s diagnostics=%s", evidence, err, secondResult, second.Updates(), second.Stderr(), copilotDiagnostics(filepath.Join(isolatedHome, "logs"), mcpServer.Headers[0].Value))
	}
	if capabilities.CloseSession {
		if err = second.CloseSession(liveContext(t), session.ID); err != nil {
			t.Fatal(err)
		}
	}
	closeController(t, second)
}

func launchLiveCopilot(t *testing.T, executable, project, isolatedHome string, environment []string) *copilotacp.Controller {
	t.Helper()
	controller, err := copilotacp.Launch(context.Background(), copilotacp.LaunchOptions{
		Executable: executable, Directory: project, Environment: environment, CloseGrace: 3 * time.Second,
		Args: []string{"--acp", "--allow-all", "--model", "auto", "--reasoning-effort", "low", "--disable-builtin-mcps", "--no-custom-instructions", "--no-auto-update", "--no-color", "--log-level", "debug", "--log-dir", filepath.Join(isolatedHome, "logs"), "-C", project},
	})
	if err != nil {
		t.Fatal(err)
	}
	return controller
}

func closeController(t *testing.T, controller *copilotacp.Controller) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := controller.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func liveContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func liveAttachContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func copilotDiagnostics(root, secret string) string {
	var output strings.Builder
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || output.Len() >= 8<<10 {
			return nil
		}
		file, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer file.Close()
		scanner := bufio.NewScanner(file)
		for scanner.Scan() && output.Len() < 8<<10 {
			line := scanner.Text()
			lower := strings.ToLower(line)
			if !strings.Contains(lower, "mcp") && !strings.Contains(lower, "teamup") && !strings.Contains(lower, "error") && !strings.Contains(lower, "warn") {
				continue
			}
			if strings.Contains(lower, "authorization") || strings.Contains(lower, "bearer") || strings.Contains(lower, "token") {
				output.WriteString("[redacted credential-bearing diagnostic]\n")
				continue
			}
			output.WriteString(strings.ReplaceAll(line, secret, "[redacted]"))
			output.WriteByte('\n')
		}
		return nil
	})
	return output.String()
}
