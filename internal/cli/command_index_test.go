package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/cli/commandset"
)

func TestAllHelpMatchesDispatch(t *testing.T) {
	want := make(map[string]bool)
	for _, route := range []struct{ file, function, prefix string }{
		{"../../cmd/teamup/main.go", "run", ""},
		{"../../cmd/teamup/web.go", "parseWebCommand", "web "},
		{"cli.go", "runWithContext", ""},
		{"config.go", "runConfig", "config "},
		{"plugin.go", "runPlugin", "plugin "},
		{"service.go", "parseService", "service "},
		{"worker.go", "parseWorkerCommand", "agent "},
	} {
		for _, name := range dispatchSwitchNames(t, route.file, route.function) {
			if !strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "__") && (route.prefix != "" || name != "server" && name != "web") {
				want[route.prefix+name] = true
			}
		}
	}
	// These two routes check a single subcommand before calling its handler.
	for _, route := range []struct{ file, function, index, prefix string }{
		{"../../cmd/teamup/main.go", "run", "1", "server "},
		{"diagnostics.go", "runDiagnostics", "0", "check "},
	} {
		for _, name := range dispatchArgumentNames(t, route.file, route.function, route.index) {
			want[route.prefix+name] = true
		}
	}

	seen := make(map[string]int)
	for _, line := range strings.Split(commandset.Index(true, false), "\n") {
		if utf8.RuneCountInString(line) > 80 {
			t.Errorf("help line exceeds 80 columns: %q", line)
		}
		if strings.HasPrefix(line, "  ") {
			name, _, _ := strings.Cut(strings.TrimSpace(line), "  ")
			seen[name]++
		}
	}
	for name := range want {
		if seen[name] != 1 {
			t.Errorf("%q occurs %d times in help --all, want 1", name, seen[name])
		}
	}
	for name := range seen {
		if !want[name] {
			t.Errorf("help --all lists %q without a dispatch route", name)
		}
	}
}

func dispatchBody(t *testing.T, path, function string) *ast.BlockStmt {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == function {
			return fn.Body
		}
	}
	t.Fatalf("%s has no function %s", path, function)
	return nil
}

func dispatchSwitchNames(t *testing.T, path, function string) []string {
	t.Helper()
	for _, statement := range dispatchBody(t, path, function).List {
		if dispatch, ok := statement.(*ast.SwitchStmt); ok {
			var names []string
			for _, statement := range dispatch.Body.List {
				for _, value := range statement.(*ast.CaseClause).List {
					names = append(names, dispatchLiteral(t, value))
				}
			}
			return names
		}
	}
	t.Fatalf("%s has no dispatch switch in %s", path, function)
	return nil
}

func dispatchArgumentNames(t *testing.T, path, function, index string) []string {
	t.Helper()
	var names []string
	ast.Inspect(dispatchBody(t, path, function), func(node ast.Node) bool {
		comparison, ok := node.(*ast.BinaryExpr)
		if !ok || (comparison.Op != token.EQL && comparison.Op != token.NEQ) {
			return true
		}
		argument, ok := comparison.X.(*ast.IndexExpr)
		if !ok {
			return true
		}
		array, _ := argument.X.(*ast.Ident)
		position, _ := argument.Index.(*ast.BasicLit)
		if array != nil && array.Name == "args" && position != nil && position.Value == index {
			name := dispatchLiteral(t, comparison.Y)
			if !strings.HasPrefix(name, "-") {
				names = append(names, name)
			}
		}
		return true
	})
	if len(names) == 0 {
		t.Fatalf("%s has no command comparison in %s", path, function)
	}
	return names
}

func dispatchLiteral(t *testing.T, expression ast.Expr) string {
	t.Helper()
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		t.Fatalf("expected a dispatch name, found %T", expression)
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
