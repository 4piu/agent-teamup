package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestRemovedCommandNamesFailBeforeCoreLookup(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, test := range []struct {
		argv []string
		name string
	}{
		{[]string{"worker", "list"}, "worker"},
		{[]string{"chat", "status"}, "chat"},
		{[]string{"diagnostics"}, "diagnostics"},
		{[]string{"destroy", "--yes"}, "destroy"},
		{[]string{"webui"}, "webui"},
		{[]string{"server", "up", "-d"}, "server up"},
		{[]string{"server", "down"}, "server down"},
		{[]string{"server", "status"}, "server status"},
		{[]string{"enable", "id"}, "enable"},
		{[]string{"disable", "id"}, "disable"},
		{[]string{"configure", "id"}, "configure"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := run(test.argv)
			var usage usageError
			want := "Unknown command \"" + test.name + "\". See \"teamup help\"."
			if !errors.As(err, &usage) || err.Error() != want {
				t.Fatalf("got %v, want usage error %q", err, want)
			}
		})
	}
}

func TestSetupRejectsInvalidOptionsBeforeCreatingProject(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"--from"},
		{"--from", ".", "--core", "core@latest"},
		{"--connect", "none,codex"},
		{"--connect", "unknown"},
		{"--connect", "claude", "--connect", "codex"},
	} {
		err := run(append([]string{"setup"}, args...))
		var invalid usageError
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "usage: teamup setup") {
			t.Errorf("setup %v: expected setup usage, got %v", args, err)
		}
	}
	if _, err := os.Stat(".teamup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid setup options changed the project: %v", err)
	}
}
