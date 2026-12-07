package archtest

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestNoInternalRecordMarkers(t *testing.T) {
	root := filepath.Join("..", "..")
	list := exec.Command("git", "ls-files", "-z")
	list.Dir = root
	files, err := list.Output()
	if err != nil {
		t.Fatalf("list tracked files: %v", err)
	}

	cardPath := regexp.MustCompile(`(?i)(^|[_./-])at-?[0-9]{2,3}([_./-]|$)`)
	phasePath := regexp.MustCompile(`(?i)(^|/)p[0-9][a-z0-9]*[_.-]`)
	cardText := regexp.MustCompile(`(^|[^A-Z])AT-?[0-9]{2,3}([^0-9]|$)`)
	sliceTest := regexp.MustCompile(`^Test[RP][0-9]`)
	for _, path := range strings.Split(string(files), "\x00") {
		switch {
		// Released migrations are stored and checked byte for byte.
		case path == "internal/storage/migrations/0029_coordinator_role_and_room_actions.sql",
			path == "internal/storage/migrations/0043_session_records_removed.sql",
			path == "internal/storage/migrations/0052_worker_antigravity.sql",
			path == "internal/storage/migrations/0053_member_avatar_family.sql":
			continue
		case path == "",
			path == ".gitignore",
			path == "internal/archtest/internal_record_markers_test.go",
			strings.HasPrefix(path, "plugins/webui/assets/"),
			strings.HasPrefix(path, "plugins/webui/sourcemaps/"),
			strings.HasPrefix(path, "third_party/"):
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Errorf("%s:1: %v", path, err)
			continue
		}
		if bytes.IndexByte(data[:min(len(data), 8*1024)], 0) >= 0 {
			continue
		}
		if cardPath.MatchString(path) || phasePath.MatchString(path) {
			t.Errorf("%s:1: internal record marker in tracked path", path)
		}
		lines := bytes.Split(data, []byte("\n"))
		for i, line := range lines {
			if cardText.Match(line) || bytes.Contains(line, []byte("dev-notes")) {
				t.Errorf("%s:%d: %s", path, i+1, line)
			}
		}
		if !strings.HasSuffix(path, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, data, parser.SkipObjectResolution)
		if err != nil {
			t.Error(err)
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && sliceTest.MatchString(fn.Name.Name) {
				line := fset.Position(fn.Name.Pos()).Line
				t.Errorf("%s:%d: %s", path, line, lines[line-1])
			}
		}
	}
}
