package copilotadapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	args := os.Args[1:]
	if os.Getenv("TEAMUP_TEST_COPILOT_TOOLS") == "1" && slices.Equal(args, []string{"version", "--json"}) {
		fmt.Println(`{"name":"teamup","version":"test","commit":"test","build_time":"test"}`)
		return
	}
	if os.Getenv("TEAMUP_TEST_COPILOT_TOOLS") == "1" && len(args) >= 4 && slices.Equal(args[:4], []string{"connector", "copilot", "mcp", "--managed"}) {
		ctx, release, err := parentexit.Notify(context.Background())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer release()
		fmt.Println(`{"url":"http://127.0.0.1:12345/mcp"}`)
		<-ctx.Done()
		if marker := os.Getenv("TEAMUP_TEST_COPILOT_EOF_MARKER"); marker != "" {
			if err := os.WriteFile(marker, nil, 0600); err != nil {
				os.Exit(1)
			}
			time.Sleep(time.Hour)
		}
		return
	}
	os.Exit(m.Run())
}

func copilotToolsProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("TEAMUP_TEST_COPILOT_TOOLS", "1")
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		contents, err := os.ReadFile(executable)
		if err != nil {
			t.Fatal(err)
		}
		return adaptertest.ProjectWithCore(t, root, contents)
	}
	bin := filepath.Join(root, ".teamup", "programs", "core", "teamup-core")
	if err := os.MkdirAll(filepath.Dir(bin), 0755); err != nil {
		t.Fatal(err)
	}
	const script = `#!/bin/sh
trap 'exit 0' TERM
printf '%s\n' '{"url":"http://127.0.0.1:12345/mcp"}'
while :; do sleep 0.1; done
`
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return root
}
