package toolchain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestWindowsCoreCopyRejectsTamperingAndOtherInvocations(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, projectID := selected.Root, selected.Binding.ProjectID
	pinned := filepath.Join(root, ".teamup", "teamup-core.exe")
	payload := []byte("fixture core")
	if err := os.WriteFile(pinned, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := SHA256File(pinned)
	if err != nil {
		t.Fatal(err)
	}
	doc := Document{FormatVersion: FormatVersion, Platform: Platform, Core: Core{
		Source: "local", SourceRef: pinned, Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: digest,
	}}
	if err := Create(root, doc); err != nil {
		t.Fatal(err)
	}
	copyPath, err := CoreForLaunch(root, projectID, pinned)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(os.Getenv("LOCALAPPDATA"), "Teamup", "run", projectID, "teamup-core-"+digest[:16]+".exe")
	if copyPath != want || !IsVerifiedCoreCopy(root, projectID, copyPath) || IsVerifiedCoreCopy(root, projectID, pinned) {
		t.Fatalf("verified copy = %q, want only %q", copyPath, want)
	}
	if err := os.WriteFile(copyPath, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if IsVerifiedCoreCopy(root, projectID, copyPath) {
		t.Fatal("core accepted a modified copy")
	}
	if _, err := CoreForLaunch(root, projectID, pinned); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("launch with modified copy: %v", err)
	}
	if _, err := os.Stat(copyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("modified copy remains: %v", err)
	}
}
