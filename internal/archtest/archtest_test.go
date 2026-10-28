// Package archtest enforces the structural import rules of the room.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/4piu/agent-teamup"

// imports returns, for every .go file under dir (relative to the module
// root), the import paths it declares.
func imports(t *testing.T, dir string) map[string][]string {
	t.Helper()
	root := filepath.Join("..", "..")
	out := map[string][]string{}
	err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			value, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			out[path] = append(out[path], value)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("no Go files found under %s", dir)
	}
	return out
}

func violations(files map[string][]string, forbidden func(string) bool) []string {
	var bad []string
	for path, list := range files {
		for _, imported := range list {
			if forbidden(imported) {
				bad = append(bad, path+" imports "+imported)
			}
		}
	}
	sort.Strings(bad)
	return bad
}

// Rule 1: the chat core knows nothing of the configuration provider or of any
// plugin package.
func TestChatImportsNeitherConfigProviderNorAnyPlugin(t *testing.T) {
	forbidden := func(path string) bool {
		return path == module+"/internal/configprovider" ||
			path == module+"/internal/plugins" || strings.HasPrefix(path, module+"/internal/plugins/") ||
			path == module+"/plugins" || strings.HasPrefix(path, module+"/plugins/")
	}
	if bad := violations(imports(t, "internal/chat"), forbidden); len(bad) > 0 {
		t.Fatalf("internal/chat must not import the configuration provider or a plugin package:\n%s", strings.Join(bad, "\n"))
	}
}

// Rule 3: no room package imports a shipped plugin.
func TestNoRoomPackageImportsTheSessionManagerOrTheWebUI(t *testing.T) {
	forbidden := func(path string) bool {
		for _, plugin := range []string{"/plugins/session-manager", "/plugins/webui"} {
			if path == module+plugin || strings.HasPrefix(path, module+plugin+"/") {
				return true
			}
		}
		return false
	}
	for _, dir := range []string{"internal", "cmd", "localapi", "protocol"} {
		if bad := violations(imports(t, dir), forbidden); len(bad) > 0 {
			t.Fatalf("room package under %s imports a plugin:\n%s", dir, strings.Join(bad, "\n"))
		}
	}
}

// The scanner must see a violation when there is one.
func TestViolationsReportsAForbiddenImport(t *testing.T) {
	bad := violations(map[string][]string{"x.go": {"fmt", module + "/internal/configprovider"}},
		func(path string) bool { return path == module+"/internal/configprovider" })
	if len(bad) != 1 || !strings.Contains(bad[0], "x.go imports") {
		t.Fatalf("violations = %v", bad)
	}
}
