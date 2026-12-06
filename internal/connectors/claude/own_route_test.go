package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOwnRouteSelectionDoesNotFallBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"none", map[string]string{}, "Claude Code offers no way to receive mail in this session; read it with the inbox tool."},
		{"socket present empty", map[string]string{claudeMessagingSocketEnvironment: "", "TMUX_PANE": "%7"}, "Claude Code's message socket isn't usable:"},
		{"socket invalid", map[string]string{claudeMessagingSocketEnvironment: "/no-such-socket", "TMUX_PANE": "%7"}, "Claude Code's message socket isn't usable:"},
		{"tmux invalid", map[string]string{"TMUX_PANE": "%7"}, "The tmux pane %7 isn't usable:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			log := filepath.Join(bin, "calls")
			if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nprintf invoked >> '"+log+"'\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			route := selectOwnRoute(func(key string) (string, bool) { v, ok := tc.env[key]; return v, ok })
			if route.kind != "none" || route.handOver != nil || !strings.HasPrefix(route.diagnostic, tc.want) || !strings.HasSuffix(route.diagnostic, ".") {
				t.Fatalf("route = %+v", route)
			}
			_, err := os.Stat(log)
			if strings.HasPrefix(tc.name, "socket") && !os.IsNotExist(err) {
				t.Fatal("socket construction failure fell back to tmux")
			}
		})
	}
}

func TestOwnRouteTmuxNeedsOnlyPaneAndIsSelectedOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("this tmux fixture uses executable POSIX shell scripts")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fmt.Sprintf("#!/bin/sh\nprintf '%%s %%s\\n' \"$4\" %d\n", os.Getppid())), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	env := map[string]string{"TMUX_PANE": "%42"}
	route := selectOwnRoute(func(key string) (string, bool) { v, ok := env[key]; return v, ok })
	env[claudeMessagingSocketEnvironment] = "/invalid"
	if route.kind != "tmux" || route.handOver == nil || route.diagnostic != "" {
		t.Fatalf("route=%+v", route)
	}
}

func TestOwnRouteTmuxChecksPaneAncestor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("this tmux fixture uses executable POSIX shell scripts")
	}
	for _, tc := range []struct {
		name, paneOutput, parentOutput string
		missing                        bool
		want                           string
	}{
		{name: "owning", paneOutput: "%42 900001", parentOutput: "900001", want: "tmux"},
		{name: "foreign", paneOutput: "%42 900001", parentOutput: "1", want: "none"},
		{name: "missing", missing: true, want: "none"},
		{name: "missing PID", paneOutput: "%42", want: "none"},
		{name: "invalid PID", paneOutput: "%42 invalid", want: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			script := fmt.Sprintf("#!/bin/sh\n[ \"$*\" = 'display-message -p -t %%42 #{pane_id} #{pane_pid}' ] || exit 2\nprintf '%%s\\n' '%s'\n", tc.paneOutput)
			if tc.missing {
				script = "#!/bin/sh\nexit 1\n"
			}
			if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ps := fmt.Sprintf("#!/bin/sh\n[ \"$*\" = '-o ppid= -p %d' ] || exit 2\nprintf '%%s\\n' '%s'\n", os.Getppid(), tc.parentOutput)
			if err := os.WriteFile(filepath.Join(bin, "ps"), []byte(ps), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			route := selectOwnRoute(func(key string) (string, bool) { return "%42", key == "TMUX_PANE" })
			if route.kind != tc.want {
				t.Fatalf("route=%+v; want %s", route, tc.want)
			}
			if tc.name == "foreign" && route.diagnostic != "The tmux pane %42 isn't usable: it isn't running this Claude Code." {
				t.Fatalf("diagnostic=%q", route.diagnostic)
			}
		})
	}
}
