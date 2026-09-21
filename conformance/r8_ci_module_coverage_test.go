//go:build linux

package conformance

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCICoversEveryFirstPartyNestedGoModule(t *testing.T) {
	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	workflowData, err := os.ReadFile(filepath.Join(repository, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(workflowData)
	sections := []string{
		"Download and verify dependencies",
		"Vet",
		"Test",
		"Race-sensitive core tests",
		"CGO-disabled test and static build",
	}

	var modules []string
	err = filepath.WalkDir(repository, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && (entry.Name() == ".git" || entry.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if entry.IsDir() || entry.Name() != "go.mod" || path == filepath.Join(repository, "go.mod") {
			return nil
		}
		relative, err := filepath.Rel(repository, filepath.Dir(path))
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		// A source-tracked local replacement is compiled and tested through its
		// owning first-party module; it is not an independently shipped program.
		if strings.Contains(relative, "/third_party/") {
			return nil
		}
		modules = append(modules, relative)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(modules) == 0 {
		t.Fatal("no first-party nested Go modules discovered")
	}

	for _, sectionName := range sections {
		section := ciWorkflowStep(t, workflow, sectionName)
		for _, module := range modules {
			if !strings.Contains(section, "cd "+module+" ") {
				t.Errorf("CI step %q does not cover nested Go module %s", sectionName, module)
			}
		}
	}
}

func ciWorkflowStep(t *testing.T, workflow, name string) string {
	t.Helper()
	marker := "      - name: " + name
	start := strings.Index(workflow, marker)
	if start < 0 {
		t.Fatalf("CI workflow does not contain step %q", name)
	}
	rest := workflow[start+len(marker):]
	if end := strings.Index(rest, "\n      - name:"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}
