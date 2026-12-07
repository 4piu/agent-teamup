package archtest

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// identifierWords splits names at underscores, camel-case transitions and acronym boundaries. Only AST
// identifiers enter this check; comments and SQL/error text are not names.
func identifierWords(name string) []string {
	var words []string
	for _, part := range strings.Split(name, "_") {
		runes := []rune(part)
		start := 0
		for i := 1; i < len(runes); i++ {
			if unicode.IsUpper(runes[i]) && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]) || (unicode.IsUpper(runes[i-1]) && i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
				words = append(words, strings.ToLower(string(runes[start:i])))
				start = i
			}
		}
		if start < len(runes) {
			words = append(words, strings.ToLower(string(runes[start:])))
		}
	}
	return words
}

func isForbiddenWorkerName(name string) bool {
	if name == "ErrSessionFence" || name == "ErrBridgeServiceFence" || name == "ErrServiceChangeFence" || name == "ErrServicePublicationFence" || name == "ErrServiceSessionFence" {
		return false
	}
	words := " " + strings.Join(identifierWords(name), " ") + " "
	for _, phrase := range []string{"fence", "binding", "control owner", "recovery authority", "effect authority"} {
		if strings.Contains(words, " "+phrase+" ") {
			return true
		}
	}
	return false
}

func workerStructureViolations(path, source string) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, func() any {
		if source == "" {
			return nil
		}
		return source
	}(), 0)
	if err != nil {
		return nil, err
	}
	var bad []string
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && isForbiddenWorkerName(id.Name) {
			bad = append(bad, "forbidden identifier "+id.Name)
		}
		return true
	})
	if strings.HasSuffix(path, "_test.go") {
		return bad, nil
	}
	bad = append(bad, workerChangeKeyMisuse(file)...)
	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		// This check permits exactly this busy predicate and its two activity callers.
		// All other state decisions remain forbidden, as before this seam.
		if fn != nil && fn.Name.Name == "workerRunningBusy" {
			var declaration bytes.Buffer
			err := format.Node(&declaration, token.NewFileSet(), fn)
			if err != nil || filepath.ToSlash(filepath.Clean(path)) != "../chat/workerview.go" || declaration.String() != workerviewBusyDeclaration {
				bad = append(bad, "busy predicate has another body, signature or location")
			}
			continue
		}
		calls := map[*ast.Ident]bool{}
		ast.Inspect(decl, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "workerRunningBusy" {
					calls[id] = true
				}
			}
			return true
		})
		ast.Inspect(decl, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "workerRunningBusy" && (!calls[id] || !workerviewBusyCaller(path, fn)) {
				bad = append(bad, "busy predicate used outside its two activity callers")
			}
			return true
		})
		// Track Worker projections and aliases within each function. Incoming
		// WorkerReport.State and WorkerCommand.State are separate authorities.
		worker := map[string]bool{}
		state := map[string]bool{}
		predicate := map[string]bool{}
		var isPredicate func(ast.Expr) bool
		isPredicate = func(e ast.Expr) bool {
			switch x := e.(type) {
			case *ast.Ident:
				return predicate[x.Name]
			case *ast.ParenExpr:
				return isPredicate(x.X)
			case *ast.UnaryExpr:
				return x.Op == token.NOT
			case *ast.BinaryExpr:
				switch x.Op {
				case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ, token.LAND, token.LOR:
					return true
				}
			}
			return false
		}
		var fromWorker func(ast.Expr) bool
		fromWorker = func(e ast.Expr) bool {
			switch x := e.(type) {
			case *ast.Ident:
				return worker[x.Name]
			case *ast.ParenExpr:
				return fromWorker(x.X)
			case *ast.StarExpr:
				return fromWorker(x.X)
			case *ast.UnaryExpr:
				return fromWorker(x.X)
			case *ast.SelectorExpr:
				return x.Sel.Name == "Worker"
			case *ast.CallExpr:
				id, ok := x.Fun.(*ast.Ident)
				return ok && id.Name == "projectWorker"
			}
			return false
		}
		hasState := func(n ast.Node) bool {
			found := false
			ast.Inspect(n, func(node ast.Node) bool {
				if unary, ok := node.(*ast.UnaryExpr); ok && unary.Op == token.AND {
					return false
				}
				if id, ok := node.(*ast.Ident); ok && state[id.Name] {
					found = true
				}
				if sel, ok := node.(*ast.SelectorExpr); ok && (sel.Sel.Name == "State" || sel.Sel.Name == "SubState") && fromWorker(sel.X) {
					found = true
				}
				return true
			})
			return found
		}
		if fn != nil {
			// A fixed point covers aliases declared before a later assignment. The
			// syntactic scope is conservative: shadowed aliases remain protected.
			for changed := true; changed; {
				changed = false
				mark := func(names []ast.Expr, values []ast.Expr) {
					for i, lhs := range names {
						id, ok := lhs.(*ast.Ident)
						if !ok {
							continue
						}
						j := i
						if len(values) == 1 {
							j = 0
						}
						if j >= len(values) {
							continue
						}
						if fromWorker(values[j]) && !worker[id.Name] {
							worker[id.Name] = true
							changed = true
						}
						if hasState(values[j]) && !state[id.Name] {
							state[id.Name] = true
							changed = true
						}
						if hasState(values[j]) && isPredicate(values[j]) && !predicate[id.Name] {
							predicate[id.Name] = true
							changed = true
						}
					}
				}
				ast.Inspect(fn, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.ValueSpec:
						if typ, ok := x.Type.(*ast.Ident); ok && typ.Name == "Worker" {
							for _, name := range x.Names {
								if !worker[name.Name] {
									worker[name.Name] = true
									changed = true
								}
							}
						}
						var names []ast.Expr
						for _, id := range x.Names {
							names = append(names, id)
						}
						mark(names, x.Values)
					case *ast.Field:
						typ := x.Type
						if ptr, ok := typ.(*ast.StarExpr); ok {
							typ = ptr.X
						}
						if id, ok := typ.(*ast.Ident); ok && id.Name == "Worker" {
							for _, name := range x.Names {
								if !worker[name.Name] {
									worker[name.Name] = true
									changed = true
								}
							}
						}
					case *ast.AssignStmt:
						mark(x.Lhs, x.Rhs)
					}
					return true
				})
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				// SQL is normalized into words, including quoted identifiers. Writes
				// include REPLACE and conflict-updates; constants are checked as well.
				sql := strings.Join(strings.FieldsFunc(strings.ToLower(value), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }), " ")
				words := " " + sql + " "
				if filepath.ToSlash(filepath.Clean(path)) != "../chat/worker_commands.go" {
					if sqlWritesWorkerCommands(sql) {
						bad = append(bad, "worker_commands write outside worker_commands.go")
					}
				}
				if !isWorkerDeadlineEngineFile(path) && strings.Contains(words, " worker_reports ") && strings.Contains(words, " select ") {
					readsState := strings.Contains(words, " state ") || strings.Contains(value, "*")
					displayProjection := fn != nil && fn.Name.Name == "projectWorkers" && sql == "select member_id adapter host_id state sub_state reason detail_json reported_at_us from worker_reports where member_id in select value from json_each"
					// This count seam can read worker state
					// remains unavailable to other room-side decisions.
					idleHoldCount := filepath.ToSlash(filepath.Clean(path)) == "../chat/worker_holds.go" && fn != nil && fn.Name.Name == "WorkerHoldCount" && sql == idleholdCountSQL
					if readsState && !displayProjection && !idleHoldCount {
						bad = append(bad, "worker_reports.state read outside the display projection")
					}
				}
			}
			if !isWorkerDeadlineEngineFile(path) && fn != nil {
				if comparison, ok := n.(*ast.BinaryExpr); ok && workerviewBusyCaller(path, fn) && isPredicate(comparison) && hasState(comparison) {
					bad = append(bad, "activity caller compares worker state directly")
				}
				var decision ast.Node
				switch x := n.(type) {
				case *ast.IfStmt:
					decision = x.Cond
				case *ast.ForStmt:
					decision = x.Cond
				case *ast.SwitchStmt:
					decision = x.Tag
				case *ast.CaseClause:
					for _, expr := range x.List {
						if hasState(expr) {
							bad = append(bad, "worker state controls a case")
						}
					}
				case *ast.ReturnStmt:
					// Returning a state-derived predicate moves the decision into a
					// helper; plain state returns remain valid display projections.
					for _, expr := range x.Results {
						if isPredicate(expr) && hasState(expr) {
							bad = append(bad, "worker state controls a returned decision")
						}
					}
				}
				if decision != nil && hasState(decision) {
					bad = append(bad, "worker state controls a decision")
				}
			}
			return true
		})
	}
	return bad, nil
}

// workerChangeKeyMisuse finds a worker change key used for anything
// but an equality test against another key, or handed on by a return: the room
// compares the keys for change only and never reads what they hold.
func workerChangeKeyMisuse(file *ast.File) []string {
	isKey := func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return false
		}
		id, ok := call.Fun.(*ast.Ident)
		return ok && (id.Name == "workerReportKey" || id.Name == "storedWorkerKey" || id.Name == "incomingWorkerKey")
	}
	var bad []string
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if e, ok := n.(ast.Expr); ok && isKey(e) && len(stack) > 0 {
			switch parent := stack[len(stack)-1].(type) {
			case *ast.ReturnStmt:
			case *ast.BinaryExpr:
				if (parent.Op != token.EQL && parent.Op != token.NEQ) || !isKey(parent.X) || !isKey(parent.Y) {
					bad = append(bad, "worker change key used other than by equality with another key")
				}
			default:
				bad = append(bad, "worker change key used other than by equality with another key")
			}
		}
		stack = append(stack, n)
		return true
	})
	return bad
}

func sqlWritesWorkerCommands(sql string) bool {
	words := strings.Fields(sql)
	for i, word := range words {
		j := i + 1
		switch word {
		case "insert", "update":
			// SQLite accepts all five conflict algorithms on INSERT and UPDATE.
			if j+1 < len(words) && words[j] == "or" {
				switch words[j+1] {
				case "rollback", "abort", "fail", "ignore", "replace":
					j += 2
				}
			}
			if word == "insert" && j < len(words) && words[j] == "into" {
				j++
			}
		case "replace", "delete":
			if j < len(words) && (words[j] == "into" || words[j] == "from") {
				j++
			}
		default:
			continue
		}
		if j < len(words) && words[j] == "worker_commands" {
			return true
		}
	}
	return false
}

func TestRoomStructuralRules(t *testing.T) {
	for _, dir := range []string{"..", filepath.Join("..", "..", "cmd")} {
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			bad, err := workerStructureViolations(path, "")
			if err != nil {
				return err
			}
			for _, violation := range bad {
				if !strings.Contains(filepath.ToSlash(path), "/chat/") && !strings.Contains(filepath.ToSlash(path), "/httpapi/") && !strings.HasPrefix(violation, "worker_commands write") {
					continue
				}
				t.Errorf("%s: %s", path, violation)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkerStructuralGuardMutations(t *testing.T) {
	for _, name := range []string{"fence", "HTTPFence", "control_owner", "recoveryAuthority", "effect_authority", "sessionBinding", "ErrSessionFenceExtra"} {
		if !isForbiddenWorkerName(name) {
			t.Errorf("missed identifier %s", name)
		}
	}
	for _, name := range []string{"ErrSessionFence", "ErrBridgeServiceFence", "defence", "bindings", "controlOwnership", "recoveryAuthorities", "effectAuthoritative"} {
		if isForbiddenWorkerName(name) {
			t.Errorf("false positive %s", name)
		}
	}
	cases := []struct {
		name, source string
		bad          bool
	}{
		{"comments and strings", "package chat; // fence binding\n var text = `control_owner`", false},
		{"identifier", "package chat; var controlOwner int", true},
		{"write", "package chat; const query = `UPDATE worker_commands SET state=?`", true},
		{"delete", "package chat; const query = `DELETE FROM worker_commands WHERE command_id=?`", true},
		{"SQL decision", "package chat; const query = `SELECT member_id FROM worker_reports WHERE state='running'`", true},
		{"projection decision", "package chat; func f(m Member) { if m.Worker.State == `running` {} }", true},
		{"alias decision", "package chat; func f(m Member) { w := m.Worker; s := w.State; allowed := s == `running`; if allowed {} }", true},
		{"switch decision", "package chat; func f(w *Worker) { switch w.State { case `running`: } }", true},
		{"display", "package chat; func f(m Member) string { return m.Worker.State }", false},
		{"command decision", "package chat; func f(command WorkerCommand) { if command.State == `pending` {} }", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad, err := workerStructureViolations("other.go", tc.source)
			if err != nil {
				t.Fatal(err)
			}
			if (len(bad) > 0) != tc.bad {
				t.Fatalf("violations = %v; want bad=%v", bad, tc.bad)
			}
		})
	}
}

const idleholdCountSQL = "select count from worker_reports w join agent_members a on a member_id w member_id join members m on m member_id a member_id join plugin_service_current_sessions c on c service_id w host_id join plugin_service_sessions s on s session_id c session_id and s service_id c service_id join plugin_enablements e on e service_id s service_id where a control_mode managed and a retired_at_us is null and m status active and w state in starting running recovering limited and s server_instance_id and s status active and s expires_at_us and e enabled 1 and e revision s enablement_revision"

func TestWorkerHoldCountBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, path, function, query string
		bad                         bool
	}{
		{"count seam", "../chat/worker_holds.go", "WorkerHoldCount", idleholdCountSQL, false},
		{"missing limited state", "../chat/worker_holds.go", "WorkerHoldCount", strings.Replace(idleholdCountSQL, "recovering limited", "recovering", 1), true},
		{"extra state", "../chat/worker_holds.go", "WorkerHoldCount", strings.Replace(idleholdCountSQL, "recovering limited", "recovering limited stopped", 1), true},
		{"other file", "other.go", "WorkerHoldCount", idleholdCountSQL, true},
		{"other function", "../chat/worker_holds.go", "other", idleholdCountSQL, true},
		{"member projection", "../chat/worker_holds.go", "WorkerHoldCount", strings.Replace(idleholdCountSQL, "select count", "select member_id", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "package chat; func " + tc.function + "() { query := `" + tc.query + "`; _ = query }"
			bad, err := workerStructureViolations(tc.path, source)
			if err != nil {
				t.Fatal(err)
			}
			if (len(bad) > 0) != tc.bad {
				t.Fatalf("violations=%v; want bad=%v", bad, tc.bad)
			}
		})
	}
}

// The expected declaration is fixed; formatting ignores whitespace, not AST changes.
const workerviewBusyDeclaration = "func workerRunningBusy(w *Worker) bool {\n\treturn w != nil && w.State == \"running\" && w.SubState != nil && *w.SubState == \"busy\"\n}"

func workerviewBusyCaller(path string, fn *ast.FuncDecl) bool {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	pointer, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	receiver, ok := pointer.X.(*ast.Ident)
	if !ok {
		return false
	}
	switch filepath.ToSlash(filepath.Clean(path)) {
	case "../chat/workerview.go":
		return fn.Name.Name == "PutWorkerActivity" && receiver.Name == "Repository"
	case "../chat/live.go":
		return fn.Name.Name == "replaceMemberWithPublication" && receiver.Name == "liveHub"
	}
	return false
}

// isWorkerDeadlineEngineFile names the files that decide from worker state by
// design: the reply-deadline engine (room.md section 11) and the idle pass
// built on it. Every other room-side file keeps worker state display-only.
func isWorkerDeadlineEngineFile(path string) bool {
	base := filepath.Base(path)
	return base == "reply_deadlines.go" || base == "idle_reminders.go"
}
