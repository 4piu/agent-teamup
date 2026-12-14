package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/charmbracelet/x/ansi"
)

// wgl4 is the complete Windows Glyph List 4 as Microsoft publishes it (655
// code points), as inclusive ranges.
var wgl4 = [][2]rune{
	{0x0020, 0x007E}, {0x00A0, 0x017F}, {0x0192, 0x0192}, {0x01FA, 0x01FF},
	{0x02C6, 0x02C7}, {0x02C9, 0x02C9}, {0x02D8, 0x02DD}, {0x0384, 0x038A},
	{0x038C, 0x038C}, {0x038E, 0x03A1}, {0x03A3, 0x03CE}, {0x0400, 0x045F},
	{0x0490, 0x0491}, {0x1E80, 0x1E85}, {0x1EF2, 0x1EF3}, {0x2013, 0x2015},
	{0x2017, 0x201E}, {0x2020, 0x2022}, {0x2026, 0x2026}, {0x2030, 0x2030},
	{0x2032, 0x2033}, {0x2039, 0x203A}, {0x203C, 0x203C}, {0x203E, 0x203E},
	{0x2044, 0x2044}, {0x207F, 0x207F}, {0x20A3, 0x20A4}, {0x20A7, 0x20A7},
	{0x20AC, 0x20AC}, {0x2105, 0x2105}, {0x2113, 0x2113}, {0x2116, 0x2116},
	{0x2122, 0x2122}, {0x2126, 0x2126}, {0x212E, 0x212E}, {0x215B, 0x215E},
	{0x2190, 0x2195}, {0x21A8, 0x21A8}, {0x2202, 0x2202}, {0x2206, 0x2206},
	{0x220F, 0x220F}, {0x2211, 0x2212}, {0x2215, 0x2215}, {0x2219, 0x221A},
	{0x221E, 0x221F}, {0x2229, 0x2229}, {0x222B, 0x222B}, {0x2248, 0x2248},
	{0x2260, 0x2261}, {0x2264, 0x2265}, {0x2302, 0x2302}, {0x2310, 0x2310},
	{0x2320, 0x2321}, {0x2500, 0x2500}, {0x2502, 0x2502}, {0x250C, 0x250C},
	{0x2510, 0x2510}, {0x2514, 0x2514}, {0x2518, 0x2518}, {0x251C, 0x251C},
	{0x2524, 0x2524}, {0x252C, 0x252C}, {0x2534, 0x2534}, {0x253C, 0x253C},
	{0x2550, 0x256C}, {0x2580, 0x2580}, {0x2584, 0x2584}, {0x2588, 0x2588},
	{0x258C, 0x258C}, {0x2590, 0x2593}, {0x25A0, 0x25A1}, {0x25AA, 0x25AC},
	{0x25B2, 0x25B2}, {0x25BA, 0x25BA}, {0x25BC, 0x25BC}, {0x25C4, 0x25C4},
	{0x25CA, 0x25CB}, {0x25CF, 0x25CF}, {0x25D8, 0x25D9}, {0x25E6, 0x25E6},
	{0x263A, 0x263C}, {0x2640, 0x2640}, {0x2642, 0x2642}, {0x2660, 0x2660},
	{0x2663, 0x2663}, {0x2665, 0x2666}, {0x266A, 0x266B}, {0xFB01, 0xFB02},
}

func inWGL4(r rune) bool {
	for _, span := range wgl4 {
		if r >= span[0] && r <= span[1] {
			return true
		}
	}
	return false
}

// joinedStrings returns the value of a concatenation of string literals, so a
// character spelled as separate escaped bytes is seen as one.
func joinedStrings(expr ast.Expr) (string, bool) {
	switch node := expr.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(node.Value)
		return value, err == nil
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, ok := joinedStrings(node.X)
		if !ok {
			return "", false
		}
		right, ok := joinedStrings(node.Y)
		return left + right, ok
	}
	return "", false
}

// symbolProblems reports every character the launcher's strings print outside
// ASCII and WGL4, as "file: U+XXXX 'c'", once per file and character.
func symbolProblems(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		check := func(value string) {
			for i := 0; i < len(value); {
				r, size := utf8.DecodeRuneInString(value[i:])
				i += size
				if r > 0x7F && (r == utf8.RuneError && size == 1 || !inWGL4(r)) {
					found[fmt.Sprintf("%s: %c (U+%04X)", filepath.Base(file), r, r)] = true
				}
			}
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.BasicLit:
				switch node.Kind {
				case token.STRING:
					if value, err := strconv.Unquote(node.Value); err == nil {
						check(value)
					}
				case token.CHAR:
					if r, _, _, err := strconv.UnquoteChar(node.Value[1:len(node.Value)-1], '\''); err == nil {
						check(string(r))
					}
				}
			case *ast.BinaryExpr:
				if value, ok := joinedStrings(node); ok {
					check(value)
					return false
				}
			}
			return true
		})
	}
	var problems []string
	for problem := range found {
		problems = append(problems, problem)
	}
	sort.Strings(problems)
	return problems
}

// Every non-ASCII character the menu and setup print is one every common
// monospace font draws.
func TestLauncherPrintsOnlyCharactersEveryTerminalFontDraws(t *testing.T) {
	if problems := symbolProblems(t, "."); len(problems) != 0 {
		t.Fatalf("characters outside ASCII and the common font set:\n%s", strings.Join(problems, "\n"))
	}
}

// The guard names the character and the file, however the character is
// spelled, and accepts every symbol the menu uses.
func TestSymbolGuardNamesTheCharacterAndFile(t *testing.T) {
	spellings := map[string]string{
		"direct":      "var marker = \"\u25b8 \"",
		"unicode":     "var marker = \"\\u25b8 \"",
		"rune":        "var marker = string('\u25b8')",
		"rune escape": "var marker = string('\\u25b8')",
		"bytes":       "var marker = \"\\xe2\" + \"\\x96\" + \"\\xb8\"",
		"raw":         "var marker = `\u25b8`",
		"replacement": "var marker = \"\\ufffd\"",
		"one operand": "var marker = \"x\" + \"\\u2603\"",
		"private use": "var marker = \"\\uf001\"",
	}
	for name, line := range spellings {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			source := "package main\n\n" + line + "\n"
			if err := os.WriteFile(filepath.Join(dir, "menu.go"), []byte(source), 0o600); err != nil {
				t.Fatal(err)
			}
			problems := symbolProblems(t, dir)
			if len(problems) == 0 || !strings.Contains(problems[0], "menu.go") {
				t.Fatalf("problems = %q, want one naming menu.go", problems)
			}
		})
	}
	dir := t.TempDir()
	source := "package main\n\nvar fine = \"\u203a \u25ba \u25bc \u221a \u00d7 \u25cb \u0100 \ufb01\"\n"
	if err := os.WriteFile(filepath.Join(dir, "menu.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if problems := symbolProblems(t, dir); len(problems) != 0 {
		t.Fatalf("problems = %q, want none", problems)
	}
	if err := os.WriteFile(filepath.Join(dir, "menu.go"), []byte("package main\n\nvar marker = \"\u25b8 \"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	problems := symbolProblems(t, dir)
	if len(problems) != 1 || !strings.Contains(problems[0], "menu.go") || !strings.Contains(problems[0], "\u25b8") || !strings.Contains(problems[0], "25B8") {
		t.Fatalf("problems = %q, want one naming the file and U+25B8", problems)
	}
}

// The room's starting and stopping words, the selected rows and the group
// headings use the common symbols.
func TestMenuStateWordsAndSelectedActionRow(t *testing.T) {
	for state, want := range map[string]string{"starting": "○ Starting…", "stopping": "○ Stopping…"} {
		if got, _ := tuiState(state); got != want {
			t.Fatalf("%s = %q, want %q", state, got, want)
		}
	}
	m := menuFixture(t)
	menuContains(t, m.View(), "> Room")
	m.tab = settingsTab
	m.data.config = menuConfigFixture(t)
	menuContains(t, m.View(), "▼ Room", "► Messages")

	m = menuFixture(t)
	m.tab = pluginsTab
	m.data.plugins = []plugins.PluginStatus{{PluginID: plugins.SessionManagerPluginID, Enabled: true}}
	menuEnter(t, m, plugins.SessionManagerPluginID)
	line := ansi.Strip(m.rowLine(menuRow(t, m, "restart"), true, 16, 60))
	if !strings.HasPrefix(line, "> Restart") || !strings.HasSuffix(strings.TrimRight(line, " "), " ›") {
		t.Fatalf("selected Restart row = %q, want a leading \"> \" and a trailing \" ›\"", line)
	}
}

// The busy line cycles | / - \ and nothing else.
func TestMenuSpinnerCyclesAsciiFrames(t *testing.T) {
	m := menuFixture(t)
	m.invoke("Stop the room", "Room stopped.", "stop")
	t.Cleanup(m.cancel)
	seen := map[string]bool{}
	for range 8 {
		m.Update(tuiSpinnerTick(m.generation))
		view := m.View()
		for _, frame := range []string{"| Stop the room…", "/ Stop the room…", "- Stop the room…", `\ Stop the room…`} {
			if strings.Contains(view, frame) {
				seen[frame] = true
			}
		}
	}
	if len(seen) != 4 {
		t.Fatalf("frames seen = %v, want all four", seen)
	}
}
