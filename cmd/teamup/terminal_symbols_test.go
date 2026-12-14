package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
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

// symbolProblems reports every character the launcher's strings print outside
// ASCII and WGL4, as "file: U+XXXX 'c'", once per file and character.
func symbolProblems(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	fset := token.NewFileSet()
	var parsed []*ast.File
	names := map[*ast.File]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, tree)
		names[tree] = filepath.Base(file)
	}
	// Constant values come from the type checker, so every spelling of a
	// string (escapes, concatenation, string(rune(n)), named constants) is seen
	// as the text it prints. Unresolved imports don't stop it evaluating them.
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	conf := types.Config{Error: func(error) {}}
	_, _ = conf.Check("main", fset, parsed, info)
	for _, tree := range parsed {
		name := names[tree]
		check := func(value string) {
			for i := 0; i < len(value); {
				r, size := utf8.DecodeRuneInString(value[i:])
				i += size
				if r > 0x7F && (r == utf8.RuneError && size == 1 || !inWGL4(r)) {
					found[fmt.Sprintf("%s: %c (U+%04X)", name, r, r)] = true
				}
			}
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			expr, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.CHAR {
				if value, ok := constant.Int64Val(constant.ToInt(constant.MakeFromLiteral(lit.Value, lit.Kind, 0))); ok {
					check(string(rune(value)))
				}
				return true
			}
			if tv, ok := info.Types[expr]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
				check(constant.StringVal(tv.Value))
				return false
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
	cases := []struct{ name, line, want string }{
		{"direct", "var marker = \"\u25b8 \"", "U+25B8"},
		{"unicode", "var marker = \"\\u25b8 \"", "U+25B8"},
		{"rune", "var marker = string('\u25b8')", "U+25B8"},
		{"rune escape", "var marker = string('\\u25b8')", "U+25B8"},
		{"rune conversion", "var marker = string(rune(0x25B8))", "U+25B8"},
		{"bytes", "var marker = \"\\xe2\" + \"\\x96\" + \"\\xb8\"", "U+25B8"},
		{"bytes in parentheses", "var marker = \"\\xe2\" + (\"\\x96\" + \"\\xb8\")", "U+25B8"},
		{"named constant", "const raw = \"\\xe2\\x96\\xb8\"\nvar marker = raw", "U+25B8"},
		{"raw", "var marker = `\u25b8`", "U+25B8"},
		{"replacement", "var marker = \"\\ufffd\"", "U+FFFD"},
		{"one operand", "var marker = \"x\" + \"\\u2603\"", "U+2603"},
		{"private use", "var marker = \"\\uf001\"", "U+F001"},
		{"split bytes of a listed character", "var marker = \"\\xc4\" + (\"\\x80\")", ""},
		{"listed characters", "var fine = \"\\u203a \\u25ba \\u25bc \\u221a \\u00d7 \\u25cb \\u0100 \\ufb01\"", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "menu.go"), []byte("package main\n\n"+c.line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			problems := symbolProblems(t, dir)
			if c.want == "" {
				if len(problems) != 0 {
					t.Fatalf("problems = %q, want none", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.HasPrefix(problems[0], "menu.go: ") || !strings.Contains(problems[0], "("+c.want+")") {
				t.Fatalf("problems = %q, want exactly one naming menu.go and %s", problems, c.want)
			}
		})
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

// The install scripts are checked against a closed list, not parsed. Their
// text is read as UTF-8 and every non-ASCII character must be in the common
// set. Any construct that can build a character (a PowerShell [char] cast in
// any letter case, \x, \u, `u{ or a backslash and three octal digits) is
// allowed only on the exact lines listed here; a new style of escape needs an
// explicit edit to this list.
var scriptCharacterConstruct = regexp.MustCompile("(?i)\\[char\\]|\\\\x|\\\\u|`u\\{|\\\\[0-7]{3}")

var allowedScriptConstructLines = map[string][]string{
	"install.ps1": {
		"$tick = [char]0x221A",
		"$cross = [char]0x00D7",
	},
	// Decodes \uXXXX escapes of the JSON the script reads.
	"install.sh": {
		`quoted = "\"([^\"\\\\[:cntrl:]]|\\\\u[[:xdigit:]][[:xdigit:]][[:xdigit:]][[:xdigit:]])*\""`,
	},
}

// scriptProblems reports, as "file:line: ...", every non-ASCII character
// outside the common font set and every character-building construct that is
// not on an allowed line.
func scriptProblems(name, text string) []string {
	var problems []string
	for number, line := range strings.Split(text, "\n") {
		for _, r := range line {
			if r > 0x7F && !inWGL4(r) {
				problems = append(problems, fmt.Sprintf("%s:%d: %c (U+%04X)", name, number+1, r, r))
			}
		}
		if !scriptCharacterConstruct.MatchString(line) || slices.Contains(allowedScriptConstructLines[name], strings.TrimSpace(line)) {
			continue
		}
		for _, construct := range scriptCharacterConstruct.FindAllString(line, -1) {
			problems = append(problems, fmt.Sprintf("%s:%d: %s", name, number+1, construct))
		}
	}
	return problems
}

// The install scripts print the same step marks as the launcher's setup, so
// their text stays inside the same set.
func TestInstallScriptsPrintOnlyCharactersEveryTerminalFontDraws(t *testing.T) {
	for _, name := range []string{"install.sh", "install.ps1"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		if problems := scriptProblems(name, string(data)); len(problems) != 0 {
			t.Errorf("characters or escapes outside the allowed list:\n%s", strings.Join(problems, "\n"))
		}
	}
}

// The script guard names the file, the line and the character or construct,
// and accepts the allowed lines.
func TestScriptGuardNamesTheFileLineAndConstruct(t *testing.T) {
	cases := []struct {
		name, file, text string
		want             []string
	}{
		{"literal tick in the shell script", "install.sh", "a\nprintf '\u2713 %s\\n' x", []string{"install.sh:2: \u2713 (U+2713)"}},
		{"literal cross in the PowerShell script", "install.ps1", "$cross = '\u2717'", []string{"install.ps1:1: \u2717 (U+2717)"}},
		{"upper-case cast", "install.ps1", "x\n$tick = [CHAR]0x2713", []string{"install.ps1:2: [CHAR]"}},
		{"cast inside a double-quoted string", "install.ps1", "Write-Host \"$('Result: ' + ([string]1) + [char]0x2713)\"", []string{"install.ps1:1: [char]"}},
		{"shell octal escapes in data", "install.sh", "printf '%s\\n' '\\342\\234\\223'", []string{"install.sh:1: \\342", "install.sh:1: \\234", "install.sh:1: \\223"}},
		{"backtick escape in a single-quoted string", "install.ps1", "Write-Host '`u{2713}'", []string{"install.ps1:1: `u{"}},
		{"shell hex escape", "install.sh", "printf '\\xe2'", []string{"install.sh:1: \\x"}},
		{"shell unicode escape", "install.sh", "printf '\\u2713'", []string{"install.sh:1: \\u"}},
		{"construct named in a comment", "install.ps1", "# [char]0x2713 is the old mark", []string{"install.ps1:1: [char]"}},
		{"allowed tick line", "install.ps1", "        $tick = [char]0x221A", nil},
		{"allowed cross line", "install.ps1", "        $cross = [char]0x00D7", nil},
		{"the allowed line with another value", "install.ps1", "$tick = [char]0x2713", []string{"install.ps1:1: [char]"}},
		{"listed characters", "install.sh", "printf '\u221a \u00d7 %s\\n' x", nil},
		{"colour escape", "install.sh", "printf '\\033[1m'", []string{"install.sh:1: \\033"}},
	}
	for _, c := range cases {
		got := scriptProblems(c.file, c.text)
		if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%s: problems = %q, want %q", c.name, got, c.want)
		}
	}
}
