package piextension

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaterializeExactIdempotentSource(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	first, err := Materialize(directory)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Materialize(directory)
	if err != nil || first != second || filepath.Base(first) != Filename {
		t.Fatalf("first=%q second=%q err=%v", first, second, err)
	}
	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"getSessionId()", "connector\", \"pi\", \"hold", "pi/follow-up", "pi/steer-queued", "session_shutdown"} {
		if !strings.Contains(string(data), required) {
			t.Fatalf("embedded extension omits %q", required)
		}
	}
	if SourceSHA256() == "" {
		t.Fatal("extension digest is empty")
	}
	if err = os.WriteFile(first, []byte("drift"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = Materialize(directory); err == nil {
		t.Fatal("drifted extension was silently replaced")
	}
}

func TestMaterializeRejectsUnsafeDirectory(t *testing.T) {
	if _, err := Materialize("relative"); err == nil {
		t.Fatal("relative extension directory was accepted")
	}
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Materialize(directory); err == nil {
		t.Fatal("non-private extension directory was accepted")
	}
}
