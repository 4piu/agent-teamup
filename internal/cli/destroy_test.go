package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func TestDestroyCLIRequiresConfirmationAndPreservesOutsideFile(t *testing.T) {
	root := t.TempDir()
	project, err := runtimecore.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "user.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	var out, diagnostic bytes.Buffer
	if code := RunWithIO([]string{"destroy", "--dry-run"}, os.Getenv, strings.NewReader(""), &out, &diagnostic); code != ExitOK {
		t.Fatalf("dry run exit %d: %s", code, diagnostic.String())
	}
	if !strings.Contains(out.String(), "Dry run only") {
		t.Fatalf("missing dry-run result: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup", "project.json")); err != nil {
		t.Fatalf("dry run removed project: %v", err)
	}
	out.Reset()
	diagnostic.Reset()
	for _, answer := range []string{"wrong\n", project.Binding.ProjectID + "\n"} {
		out.Reset()
		diagnostic.Reset()
		if code := RunWithIO([]string{"destroy"}, os.Getenv, strings.NewReader(answer), &out, &diagnostic); code != ExitOperationFailed {
			t.Fatalf("mismatched confirmation %q exit %d: %s", answer, code, diagnostic.String())
		}
		if !strings.Contains(out.String(), "Type yes to destroy") {
			t.Fatalf("confirmation prompt missing: %s", out.String())
		}
		if _, err := os.Stat(filepath.Join(root, ".teamup", "project.json")); err != nil {
			t.Fatalf("cancelled destroy removed project: %v", err)
		}
	}
	out.Reset()
	diagnostic.Reset()
	if code := RunWithIO([]string{"destroy"}, os.Getenv, strings.NewReader("yes\n"), &out, &diagnostic); code != ExitOK {
		t.Fatalf("confirmed destroy exit %d: %s", code, diagnostic.String())
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup")); !os.IsNotExist(err) {
		t.Fatalf("project state remains or inaccessible: %v", err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "keep" {
		t.Fatalf("outside file changed: %q, %v", data, err)
	}
}

// An unrecognized entry under .teamup is a warning: destroy proceeds and
// keeps it.
func TestDestroyCLIWarnsAboutAndKeepsUnrecognizedState(t *testing.T) {
	root := t.TempDir()
	if _, err := runtimecore.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(root, ".teamup", "backups-2026-10-09")
	if err := os.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	var out, diagnostic bytes.Buffer
	if code := RunWithIO([]string{"destroy", "--yes"}, os.Getenv, strings.NewReader(""), &out, &diagnostic); code != ExitOK {
		t.Fatalf("destroy exit %d: %s", code, diagnostic.String())
	}
	if !strings.Contains(diagnostic.String(), "warning: "+backup+" is not Teamup state; destroy keeps it") ||
		!strings.Contains(out.String(), "Kept unrecognized entries under ") {
		t.Fatalf("missing warning: stdout=%s stderr=%s", out.String(), diagnostic.String())
	}
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("kept entry removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup", "project.json")); !os.IsNotExist(err) {
		t.Fatalf("project binding remains: %v", err)
	}
}
