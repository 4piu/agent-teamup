//go:build linux

package manager

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

// TestLiveCopilotProbeListsSessions reads the installed Copilot's session
// list for one folder through the list-only probe. It starts no model turn
// and creates, loads or changes no session.
func TestLiveCopilotProbeListsSessions(t *testing.T) {
	workspace := os.Getenv("TEAMUP_COPILOT_LIST_LIVE_DIR")
	if workspace == "" {
		t.Skip("set TEAMUP_COPILOT_LIST_LIVE_DIR to a folder with Copilot sessions to read its list")
	}
	binary, err := exec.LookPath("copilot")
	if err != nil {
		t.Fatal("Copilot CLI is not installed")
	}
	workspace = filepath.Clean(workspace)
	profile := config.Profile{Adapter: config.CopilotAdapterID, Workspace: workspace, CopilotBinary: binary, Sandbox: "danger-full-access", ApprovalPolicy: "never"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	probe, err := NewLocalCopilotRuntime(nil).LaunchProbe(ctx, profile)
	if err != nil {
		t.Fatal(err)
	}
	pid := probe.ProcessID()
	// Cleanup is part of the gate: Close must succeed and the owned Copilot
	// process must be gone (Codex review of d07c670c).
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err := probe.Close(closeCtx); err != nil {
			t.Errorf("close Copilot probe: %v", err)
		}
		select {
		case <-probe.Done():
		case <-closeCtx.Done():
			t.Errorf("Copilot probe %d did not report exit", pid)
		}
		if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("Copilot probe process %d still exists: %v", pid, err)
		}
	}()
	capabilities, err := probe.Initialize(ctx)
	if err != nil || !capabilities.ListSessions || !capabilities.LoadSession {
		t.Fatalf("capabilities=%+v err=%v", capabilities, err)
	}
	page, err := probe.ListSessionPage(ctx, workspace, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range page.Sessions {
		if _, err := time.Parse(time.RFC3339Nano, session.UpdatedAt); err != nil {
			t.Fatalf("session %s time %q: %v", session.ID, session.UpdatedAt, err)
		}
	}
	t.Logf("Copilot %s listed %d sessions, next cursor %v", capabilities.AgentVersion, len(page.Sessions), page.NextCursor)
}
