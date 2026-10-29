package claude

import (
	"os"
	"path/filepath"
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
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nprintf '%s\\n' \"$4\"\n"), 0700); err != nil {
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
