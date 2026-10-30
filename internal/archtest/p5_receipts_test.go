package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestP5RetiredMailboxSurfacesAreAbsent(t *testing.T) {
	root := "../.."
	for _, base := range []string{"internal", "opencodebootstrap", "plugins/session-manager"} {
		err := filepath.WalkDir(filepath.Join(root, base), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, old := range []string{"nt" + "c_", "mailbox_" + "notices", "acknowledge" + "_ids", "inbox:" + "acknowledge"} {
				if strings.Contains(string(data), old) {
					t.Errorf("%s retains %s", path, old)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestP5ReceiptMutationOwners(t *testing.T) {
	files, err := filepath.Glob("../chat/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range p5MutationViolations(path, data) {
			t.Error(bad)
		}
	}
}

func p5MutationViolations(path string, data []byte) []string {
	var bad []string
	f, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
	if err != nil {
		return []string{err.Error()}
	}
	overdueWrite := regexp.MustCompile(`(?is)(?:UPDATE|INSERT\s+INTO)\s+message_receipts\b.*reply_state`)
	replyWrite := regexp.MustCompile(`(?is)(?:UPDATE|INSERT\s+INTO)\s+message_receipts\b.*(?:reply_state\s*=\s*'replied')`)
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			v := strings.Trim(lit.Value, "`\"")
			if overdueWrite.MatchString(v) && filepath.Base(path) != "reply_deadlines.go" {
				bad = append(bad, path+" mutates reply state outside deadline engine")
			}
			if replyWrite.MatchString(v) && fn.Name.Name != "recordReplyTx" {
				bad = append(bad, path+" writes replied outside recordReplyTx")
			}
			return true
		})
	}
	if filepath.Base(path) != "teamup_mail.go" && regexp.MustCompile(`Role\s*:\s*"system"`).Match(data) {
		bad = append(bad, path+" constructs system actor outside Teamup mail")
	}
	return bad
}

func TestP5ReceiptMutationRulesRejectWrongOwners(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"messages.go", "func write(){_ = `UPDATE message_receipts SET reply_state='notified'`}"},
		{"reply_deadlines.go", "func wrong(){_ = `UPDATE message_receipts SET reply_state='replied'`}"},
		{"messages.go", `func wrong(){_ = Actor{Role:"system"}}`},
	} {
		if len(p5MutationViolations(tc.path, []byte("package chat\n"+tc.body))) == 0 {
			t.Fatal(tc)
		}
	}
}
