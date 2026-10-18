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

func TestCIPinsBunForPiExtensionTests(t *testing.T) {
	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	workflowData, err := os.ReadFile(filepath.Join(repository, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(workflowData)
	setup := ciWorkflowStep(t, workflow, "Set up Bun")
	if !strings.Contains(setup, "uses: oven-sh/setup-bun@v2") || !strings.Contains(setup, `bun-version: "1.4.2"`) {
		t.Fatalf("Bun setup must use oven-sh/setup-bun@v2 with exact version 1.4.2:\n%s", setup)
	}
	verify := ciWorkflowStep(t, workflow, "Verify Bun toolchain")
	if !strings.Contains(verify, `test "$(bun --version)" = "1.4.2"`) {
		t.Fatalf("Bun version verification drifted:\n%s", verify)
	}
	testStep := strings.Index(workflow, "      - name: Test\n")
	if setupStep := strings.Index(workflow, "      - name: Set up Bun\n"); setupStep < 0 || testStep < 0 || setupStep >= testStep {
		t.Fatal("Bun must be installed before the Go test stage")
	}
}

func TestCIWorkflowStepMatchesTheEntireName(t *testing.T) {
	workflow := `steps:
      - name: Test Go JSON release oracle
        run: echo prefix
      - name: Test
        run: echo exact
      - name: Test later
        run: echo suffix
`
	step := ciWorkflowStep(t, workflow, "Test")
	if strings.Contains(step, "echo prefix") || !strings.Contains(step, "echo exact") || strings.Contains(step, "echo suffix") {
		t.Fatalf("exact Test step = %q", step)
	}
}

func ciWorkflowStep(t *testing.T, workflow, name string) string {
	t.Helper()
	marker := "      - name: " + name + "\n"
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
