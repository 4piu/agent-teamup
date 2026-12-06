//go:build !windows

package coreinstall

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefreshOpenCodePluginRunsTheInstalledCoreAndReportsFailureWithoutFailing(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "core")
	if err := os.WriteFile(core, []byte("#!/bin/sh\necho \"args: $*\"\npwd\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	refreshOpenCodePlugin(&out, dir, core)
	if !strings.Contains(out.String(), "args: connector opencode refresh") || !strings.Contains(out.String(), dir) {
		t.Fatalf("the installed core was not asked to refresh in the project: %q", out.String())
	}
	out.Reset()
	refreshOpenCodePlugin(&out, dir, filepath.Join(dir, "missing"))
	if !strings.Contains(out.String(), "could not refresh the OpenCode plugin") || !strings.Contains(out.String(), "teamup connector opencode install") {
		t.Fatalf("a failure was not reported: %q", out.String())
	}
}
