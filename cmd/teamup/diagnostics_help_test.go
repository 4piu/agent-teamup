package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProfilerHelpReachesProjectCore(t *testing.T) {
	t.Chdir(t.TempDir())
	err := runHelp([]string{"check", "profile"})
	var usage usageError
	if err == nil || errors.As(err, &usage) || !strings.Contains(err.Error(), "project core is unavailable") {
		t.Fatalf("expected manager to dispatch profiler help to the core, got %v", err)
	}
	if !strings.HasSuffix(err.Error(), `; run "teamup setup" first`) {
		t.Errorf("missing setup guidance: %v", err)
	}
	if err := runHelp([]string{"check", "other"}); !errors.As(err, &usage) {
		t.Fatalf("expected manager to refuse unrelated help topics, got %v", err)
	}
}

func TestManagerCommandHelpWidth(t *testing.T) {
	for _, command := range []string{"init", "install", "self-update", "setup", "update", "delete", "version", "licenses", "help"} {
		t.Run(command, func(t *testing.T) {
			output, err := os.CreateTemp(t.TempDir(), "help")
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			original := os.Stdout
			os.Stdout = output
			defer func() { os.Stdout = original }()
			if err := runHelp([]string{command}); err != nil {
				t.Fatal(err)
			}
			page, err := os.ReadFile(output.Name())
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(page), "\n") {
				if width := utf8.RuneCountInString(line); width > 80 {
					t.Errorf("help line has %d columns: %q", width, line)
				}
			}
		})
	}
}
