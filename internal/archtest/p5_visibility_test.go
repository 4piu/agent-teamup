package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// P5-1: SQL reads of the private channel fields belong to visibility.go.
// channelSelect hydrates the Channel seam; it is not an access predicate.
func TestP5ChannelKindReadsHaveOneOwner(t *testing.T) {
	files, err := filepath.Glob("../chat/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		bad, err := p5ChannelReadViolations(path, data)
		if err != nil {
			t.Fatal(err)
		}
		for _, violation := range bad {
			t.Error(violation)
		}
	}
}

func p5ChannelReadViolations(path string, data []byte) ([]string, error) {
	if strings.HasSuffix(path, "_test.go") || filepath.Base(path) == "visibility.go" {
		return nil, nil
	}
	channelAlias := regexp.MustCompile(`(?i)\bchannels\s+(?:AS\s+)?([a-zA-Z_][a-zA-Z_0-9]*)`)
	aliases := []string{"channels"}
	for _, match := range channelAlias.FindAllStringSubmatch(string(data), -1) {
		aliases = append(aliases, regexp.QuoteMeta(match[1]))
	}
	qualified := regexp.MustCompile(`\b(?:` + strings.Join(aliases, "|") + `)\.(?:kind|private_member_id)\b`)
	f, err := parser.ParseFile(token.NewFileSet(), path, data, 0)
	if err != nil {
		return nil, err
	}
	var bad []string
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		} // parser already checked Go literal syntax.
		if qualified.MatchString(value) {
			bad = append(bad, path+" reads private channel fields outside visibility.go: "+value)
		}
		return true
	})
	// Keep the field projection owned by the channel scanner rather than
	// copying the private-member column into another reader's SQL.
	if filepath.Base(path) != "channels.go" && strings.Contains(string(data), "private_member_id") {
		bad = append(bad, path+" copies private channel storage outside visibility.go")
	}
	return bad, nil
}
