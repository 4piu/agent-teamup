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

func TestRetiredMailboxSurfacesAreAbsent(t *testing.T) {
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

func TestReceiptMutationOwners(t *testing.T) {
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
		for _, bad := range receiptMutationViolations(path, data) {
			t.Error(bad)
		}
	}
}

func receiptMutationViolations(path string, data []byte) []string {
	var bad []string
	f, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
	if err != nil {
		return []string{err.Error()}
	}
	const conflict = `(?:\s+OR\s+(?:ROLLBACK|ABORT|REPLACE|FAIL|IGNORE))?`
	const write = `(?is)(?:UPDATE` + conflict + `|INSERT` + conflict + `\s+INTO)\s+message_receipts\b`
	overdueWrite := regexp.MustCompile(write + `.*reply_state`)
	replyWrite := regexp.MustCompile(write + `.*(?:reply_state\s*=\s*'replied')`)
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

func TestReceiptMutationRulesRejectWrongOwners(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"messages.go", "func write(){_ = `UPDATE message_receipts SET reply_state='notified'`}"},
		{"reply_deadlines.go", "func wrong(){_ = `UPDATE message_receipts SET reply_state='replied'`}"},
		{"messages.go", `func wrong(){_ = Actor{Role:"system"}}`},
	} {
		if len(receiptMutationViolations(tc.path, []byte("package chat\n"+tc.body))) == 0 {
			t.Fatal(tc)
		}
	}
}

func TestReceiptMutationRulesRejectConflictForms(t *testing.T) {
	for _, conflict := range []string{"ROLLBACK", "ABORT", "REPLACE", "FAIL", "IGNORE"} {
		for _, sql := range []string{
			"UPDATE OR " + conflict + " message_receipts SET reply_state='notified' WHERE 0",
			"INSERT OR " + conflict + " INTO message_receipts (reply_state) VALUES ('notified')",
		} {
			data := []byte("package chat\nfunc wrong(){_ = `" + sql + "`}")
			if len(receiptMutationViolations("messages.go", data)) == 0 {
				t.Errorf("wrong owner accepted: %s", sql)
			}
		}
		sql := "UPDATE OR " + conflict + " message_receipts SET reply_state='replied' WHERE 0"
		if len(receiptMutationViolations("reply_deadlines.go", []byte("package chat\nfunc wrong(){_ = `"+sql+"`}"))) == 0 {
			t.Errorf("wrong reply owner accepted: %s", sql)
		}
	}
}
