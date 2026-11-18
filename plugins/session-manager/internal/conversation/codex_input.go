package conversation

import (
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"regexp"
	"strconv"
	"strings"
)

// Native exec input is JavaScript source, not JSON. Only literal strings at
// the named operation are read; no source is executed or evaluated.
var commandLiteral = regexp.MustCompile(`(?:cmd|command)\s*:\s*("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|` + "`[^`]*`" + `)`)
var patchLiteral = regexp.MustCompile(`(?s)tools\.apply_patch\s*\(\s*("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|` + "`[^`]*`" + `)`)

func sourceLiteral(s string) string {
	if len(s) < 2 {
		return ""
	}
	if s[0] == '`' {
		if strings.Contains(s, "${") {
			return ""
		}
		return s[1 : len(s)-1]
	}
	if s[0] == '"' {
		v, _ := strconv.Unquote(s)
		return v
	}
	// Go's string unquoter accepts the JS backslash escapes after converting
	// a single-quoted string into a double-quoted literal.
	body := strings.ReplaceAll(s[1:len(s)-1], `\'`, `'`)
	body = strings.ReplaceAll(body, `"`, `\"`)
	v, _ := strconv.Unquote(`"` + body + `"`)
	return v
}
func codexTool(id, name string, input json.RawMessage) adapter.HistoryItem {
	item := toolItem(id, "codex", name, input)
	source := valueText(input)
	kind := ""
	var normalized json.RawMessage
	if name == "exec" && strings.Contains(source, "tools.apply_patch") {
		kind = "edit"
		m := patchLiteral.FindStringSubmatch(source)
		if len(m) > 1 {
			normalized, _ = json.Marshal(sourceLiteral(m[1]))
		}
	}
	if name == "exec" && kind == "" && strings.Contains(source, "tools.exec_command") {
		kind = "shell"
		m := commandLiteral.FindStringSubmatch(source)
		if len(m) > 1 {
			normalized, _ = json.Marshal(map[string]string{"command": sourceLiteral(m[1])})
		}
	}
	if name == "shell" || name == "exec_command" {
		kind = "shell"
		normalized = input
	}
	if kind != "" {
		native := "shell"
		if kind == "edit" {
			native = "patch"
		}
		item.Tool.Summary = summary("opencode", native, normalized)
	}
	return item
}
