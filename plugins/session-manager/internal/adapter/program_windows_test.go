package adapter_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/antigravityadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudeadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencodeadapter"
)

func TestWindowsAppStartRefusesScriptsFromPath(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("PATH", directory)
	t.Setenv("PATHEXT", ".BAT;.CMD;.EXE")
	for _, row := range []struct {
		name, file string
		app        adapter.Adapter
	}{
		{"Claude Code", "claude.cmd", &claudeadapter.Adapter{Executable: "claude"}},
		{"Codex", "codex.cmd", &codexadapter.Adapter{Executable: "codex"}},
		{"OpenCode", "opencode.bat", &opencodeadapter.Adapter{}},
		{"Copilot", "copilot.cmd", &copilotadapter.Adapter{}},
		{"Antigravity", "agy.bat", &antigravityadapter.Adapter{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(directory, row.file)
			if err := os.WriteFile(path, []byte("@exit /b 88\r\n"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := row.app.Start(t.Context(), adapter.Launch{})
			want := fmt.Sprintf("%s's program is a script (%s); install %s's Windows program.", row.name, path, row.name)
			if err == nil || err.Error() != want || row.app.Classify(err) != adapter.SetupRequired {
				t.Fatalf("start = %v, want %q classified as setup required", err, want)
			}
		})
	}
}
