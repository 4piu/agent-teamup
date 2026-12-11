package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMissingProjectSuggestsSetup(t *testing.T) {
	t.Chdir(t.TempDir())
	err := run([]string{"agent", "list"})
	var usage usageError
	if err == nil || errors.As(err, &usage) || !strings.Contains(err.Error(), "project core is unavailable") {
		t.Fatalf("expected missing-project error, got %v", err)
	}
	if !strings.HasSuffix(err.Error(), `; run "teamup setup" first`) {
		t.Errorf("missing setup guidance: %v", err)
	}
	if err := runHelp([]string{"check", "other"}); !errors.As(err, &usage) {
		t.Fatalf("expected manager to refuse unrelated help topics, got %v", err)
	}
}

func TestManagerCommandHelpWidth(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, test := range []struct{ topic, want string }{
		{"init", "teamup init"}, {"install", "teamup install"}, {"self-update", "teamup self-update"},
		{"setup", "teamup setup"}, {"update", "teamup update"}, {"delete", "teamup delete"},
		{"version", "teamup version"}, {"licenses", "teamup licenses"}, {"help", "teamup help"},
		{"agent", "teamup agent <command>"}, {"agent create", "teamup agent create"},
		{"web", `Usage:
  teamup web <command> [options]

Manage the web page server.

Commands:
  start         Run the web page server in the background.
  stop          Stop the web page server.
  status        Show the web page server's address and pairing code.

Run 'teamup help web <command>' for detailed usage.`},
		{"web start", "Usage: teamup web start"},
		{"web stop", "Usage: teamup web stop"},
		{"web status", "Usage: teamup web status"},
		{"check profile", "teamup check profile KIND"},
	} {
		t.Run(test.topic, func(t *testing.T) {
			output, err := os.CreateTemp(t.TempDir(), "help")
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			original := os.Stdout
			os.Stdout = output
			defer func() { os.Stdout = original }()
			if err := run(append([]string{"help"}, strings.Fields(test.topic)...)); err != nil {
				t.Fatal(err)
			}
			page, err := os.ReadFile(output.Name())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(page), test.want) {
				t.Fatalf("help omits %q: %s", test.want, page)
			}
			for _, line := range strings.Split(string(page), "\n") {
				if width := utf8.RuneCountInString(line); width > 80 {
					t.Errorf("help line has %d columns: %q", width, line)
				}
			}
		})
	}
	if _, err := os.Stat(".teamup"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("help changed the empty project folder: %v", err)
	}
}
