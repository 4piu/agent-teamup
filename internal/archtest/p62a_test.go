package archtest

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestP62aSharedLinkHasNoAppNames(t *testing.T) {
	err := filepath.WalkDir("../connectors/connectorchat/managedlink", func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, app := range []string{"claude", "codex", "copilot", "opencode"} {
			if strings.Contains(strings.ToLower(string(data)), app) {
				t.Errorf("%s contains app name %s", path, app)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestP62aRetiredDriverIsGone(t *testing.T) {
	if _, err := os.Stat("../../plugins/session-manager/internal/codexdriver"); !os.IsNotExist(err) {
		t.Fatalf("retired driver directory: %v", err)
	}
	for file, paths := range imports(t, ".") {
		for _, path := range paths {
			if strings.Contains(path, "internal/codexdriver") {
				t.Errorf("%s imports retired driver %s", file, path)
			}
		}
	}
}
