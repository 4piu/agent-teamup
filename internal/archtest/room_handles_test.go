package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Full syntax, not go-list/import scanning: the Web UI is another module.
// The unexported type may be declared, stored, aliased or converted only here.
func roomHandleDeclarations(files map[string][]byte) ([]string, error) {
	var bad []string
	for path, data := range files {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, data, 0)
		if err != nil {
			return nil, err
		}
		if filepath.ToSlash(path) == "plugins/webui/core.go" {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok && id.Name == "roomHandle" {
				bad = append(bad, fmt.Sprintf("%s: roomHandle outside core.go", fset.Position(id.Pos())))
			}
			return true
		})
	}
	sort.Strings(bad)
	return bad, nil
}
func TestRoomHandlesOnlyInWebUICore(t *testing.T) {
	root := filepath.Join("..", "..")
	files := map[string][]byte{}
	err := filepath.WalkDir(filepath.Join(root, "plugins", "webui"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "node_modules", "assets", "build", "vendor", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[rel] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	bad, err := roomHandleDeclarations(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatal(strings.Join(bad, "\n"))
	}
}
func TestRoomHandleScannerSelfTest(t *testing.T) {
	files := map[string][]byte{
		"plugins/webui/core.go": []byte(`package webui; type roomHandle string; type tabConn struct { handle roomHandle }`),
		"plugins/webui/leak.go": []byte(`package webui; type hidden = roomHandle; type leak struct { handles map[string][]*roomHandle }; var leaked roomHandle; func bad(h roomHandle) []roomHandle { return []roomHandle{roomHandle("secret")} }`),
		"plugins/webui/safe.go": []byte(`package webui; var plain string`),
	}
	bad, err := roomHandleDeclarations(files)
	if err != nil || len(bad) != 7 {
		t.Fatalf("scanner: %v %v", bad, err)
	}
	if _, err := roomHandleDeclarations(map[string][]byte{"bad.go": []byte(`not Go`)}); err == nil {
		t.Fatal("parser error silently skipped")
	}
}
