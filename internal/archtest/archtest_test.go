// Package archtest enforces the structural import rules of the room.
package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/testenv"
)

// Rule 2: installed hosts own template application rules and app names.
func TestConfigProviderHasNoHostAppNames(t *testing.T) {
	err := filepath.WalkDir(filepath.Join("..", "configprovider"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, name := range []string{"codex", "claude", "copilot", "opencode", "TemplateAdapters"} {
			if strings.Contains(strings.ToLower(string(data)), strings.ToLower(name)) {
				t.Errorf("%s contains host-owned app rule %q", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

const module = "github.com/4piu/agent-teamup"

// imports returns, for every .go file under dir (relative to the module
// root), the import paths it declares.
func imports(t *testing.T, dir string) map[string][]string {
	return importsWhere(t, dir, func(string) bool { return false })
}

// importsWhere is imports with a filter: skip receives the path of a directory
// relative to the module root and prunes it when it returns true.
func importsWhere(t *testing.T, dir string, skip func(rel string) bool) map[string][]string {
	t.Helper()
	root := filepath.Join("..", "..")
	out := map[string][]string{}
	err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if testenv.IsNestedGitRepository(root, path) {
				return filepath.SkipDir
			}
			if rel, relErr := filepath.Rel(root, path); relErr == nil && skip(rel) {
				return filepath.SkipDir
			}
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

// Rule 3: no room package imports a shipped plugin. The scan covers the whole
// root module. Skipped, with the reason: plugins/ holds the plugins themselves
// (separate modules), third_party/ is vendored code, acceptance/ and
// experiments/ are black-box and exploratory harnesses outside the product,
// and nested repositories and build and dependency directories hold no room code.
func TestNoRoomPackageImportsTheSessionManagerOrTheWebUI(t *testing.T) {
	forbidden := func(path string) bool {
		for _, plugin := range []string{"/plugins/session-manager", "/plugins/webui"} {
			if path == module+plugin || strings.HasPrefix(path, module+plugin+"/") {
				return true
			}
		}
		return false
	}
	skipped := map[string]bool{"plugins": true, "third_party": true, "acceptance": true, "experiments": true,
		"build": true, "node_modules": true, ".git": true, ".teamup": true, ".opencode": true}
	files := importsWhere(t, ".", func(rel string) bool { return skipped[rel] })
	if bad := violations(files, forbidden); len(bad) > 0 {
		t.Fatalf("a room package imports a plugin:\n%s", strings.Join(bad, "\n"))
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

// The room core and HTTP layer must not depend on connectors.
func TestRoomImportsNoConnector(t *testing.T) {
	forbidden := func(path string) bool {
		return path == module+"/internal/connectors" || strings.HasPrefix(path, module+"/internal/connectors/")
	}
	for _, pkg := range []string{"internal/chat", "internal/httpapi"} {
		if bad := violations(imports(t, pkg), forbidden); len(bad) > 0 {
			t.Errorf("%s imports connector code:\n%s", pkg, strings.Join(bad, "\n"))
		}
	}
}

// Both layers store raw JSON without decoding the opaque body.
func TestClientRecordFilesNeverDecode(t *testing.T) {
	for _, name := range []string{"internal/chat/client_record.go", "internal/httpapi/client_record.go"} {
		data, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatal(err)
		}
		if bad := recordDecodeSelectors(t, string(data)); len(bad) > 0 {
			t.Errorf("%s decodes opaque records: %v", name, bad)
		}
	}
}
func recordDecodeSelectors(t *testing.T, source string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "record.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	ast.Inspect(file, func(node ast.Node) bool {
		if expr, ok := node.(*ast.SelectorExpr); ok && (expr.Sel.Name == "Unmarshal" || expr.Sel.Name == "Decode") {
			bad = append(bad, expr.Sel.Name)
		}
		return true
	})
	return bad
}
func TestRecordGuardSeesDecoderMutations(t *testing.T) {
	for _, body := range []string{`package record; import "encoding/json";func f(b []byte){var v any;json.Unmarshal(b,&v)}`, `package record; import "encoding/json";func f(d *json.Decoder){var v any;d.Decode(&v)}`} {
		if len(recordDecodeSelectors(t, body)) != 1 {
			t.Fatal("record decoder escaped guard")
		}
	}
}

// the planner is pure and the actor is the only client-record writer.
func TestLandingPlannerImportsNoHTTPClockOrLocalRoom(t *testing.T) {
	files := imports(t, "internal/connectors/connectorchat")
	for path, names := range files {
		if filepath.Base(path) != "landing.go" {
			continue
		}
		for _, name := range names {
			if name == "net/http" || name == "time" || name == module+"/internal/connectors/connectorchat/localroom" {
				t.Errorf("pure planner imports %s", name)
			}
		}
	}
}

func deliveryWriterCalls(t *testing.T, source string) int {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "delivery.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if fn, ok := call.Fun.(*ast.SelectorExpr); ok && fn.Sel.Name == "putClientRecord" {
			count++
		}
		return true
	})
	return count
}
func TestOnlyDeliveryActorWritesClientRecord(t *testing.T) {
	dir := filepath.Join("..", "connectors", "connectorchat", "localroom")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "delivery.go" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if deliveryWriterCalls(t, string(body)) != 0 {
			t.Errorf("%s writes the connector record outside the actor", name)
		}
	}
}
func TestDeliveryWriterGuardSeesAnOutOfActorWrite(t *testing.T) {
	if deliveryWriterCalls(t, `package localroom; func f(){ room.putClientRecord(ctx,0,body,1) }`) != 1 {
		t.Fatal("writer escaped actor guard")
	}
}
