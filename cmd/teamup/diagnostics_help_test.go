package main

import (
	"errors"
	"strings"
	"testing"
)

func TestProfilerHelpReachesProjectCore(t *testing.T) {
	t.Chdir(t.TempDir())
	err := runHelp([]string{"diagnostics", "profile"})
	var usage usageError
	if err == nil || errors.As(err, &usage) || !strings.Contains(err.Error(), "project core is unavailable") {
		t.Fatalf("expected manager to dispatch profiler help to the core, got %v", err)
	}
	if err := runHelp([]string{"diagnostics", "other"}); !errors.As(err, &usage) {
		t.Fatalf("expected manager to refuse unrelated help topics, got %v", err)
	}
}
