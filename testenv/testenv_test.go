package testenv

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestScrubHostHarnessRemovesInheritedEndpoints(t *testing.T) {
	for _, name := range HostHarnessVariables {
		t.Setenv(name, "inherited")
	}
	ScrubHostHarness()
	for _, name := range HostHarnessVariables {
		if value, present := os.LookupEnv(name); present {
			t.Errorf("%s survived scrubbing with %q", name, value)
		}
	}
}

var subprocessPattern = regexp.MustCompile(`exec\.Command|os\.Args\[0\]|mcp\.CommandTransport|os\.StartProcess`)

// These modules do not depend on the root module and must isolate each test
// subprocess explicitly.
var independentModules = []string{
	"plugins/webui",
	"conformance/fixture-",
}

// The independent Web UI test launches this utility with an empty environment.
var isolatedWebUIGetconf = regexp.MustCompile(`(?m)^\tcommand := exec\.Command\("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR"\)
\tcommand\.Env = \[\]string\{\}
\toutput, err := command\.Output\(\)$`)

func startsSubprocess(relative string, data []byte) bool {
	if relative == "plugins/webui/bootstrap_darwin_test.go" {
		if call := isolatedWebUIGetconf.FindIndex(data); call != nil {
			// Exclude only the verified call. Check both sides for other launches.
			return subprocessPattern.Match(data[:call[0]]) || subprocessPattern.Match(data[call[1]:])
		}
	}
	return subprocessPattern.Match(data)
}

func TestEverySubprocessTestPackageScrubsHostHarness(t *testing.T) {
	root, err := filepath.Abs(filepath.Join(".."))
	if err != nil {
		t.Fatal(err)
	}
	spawning := map[string]bool{}
	scrubbing := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			if IsNestedGitRepository(root, path) {
				return filepath.SkipDir
			}
			switch entry.Name() {
			case ".git", "node_modules", "third_party", "build", ".teamup":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		directory := filepath.Dir(relative)
		if startsSubprocess(filepath.ToSlash(relative), data) {
			spawning[directory] = true
		}
		if strings.Contains(string(data), "testenv.ScrubHostHarness()") {
			scrubbing[directory] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for directory := range spawning {
		independent := false
		for _, prefix := range independentModules {
			if strings.HasPrefix(filepath.ToSlash(directory), prefix) {
				independent = true
			}
		}
		if independent {
			t.Errorf("%s starts subprocesses from tests but its module cannot use testenv; isolate its environment explicitly and update this list", directory)
			continue
		}
		if !scrubbing[directory] {
			t.Errorf("%s starts subprocesses from tests without a TestMain calling testenv.ScrubHostHarness()", directory)
		}
	}
}
