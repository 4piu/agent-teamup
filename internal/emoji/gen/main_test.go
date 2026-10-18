package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestQuoteSequenceIsIndependentOfUnicodePrintability(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "new emoji", input: "\U0001faef", want: `"🫯"`},
		{name: "zero width joiner", input: "\u200d", want: `"\u200d"`},
		{name: "tag", input: "\U000e0067", want: `"\U000e0067"`},
		{name: "quotes and slash", input: "\"\\", want: `"\"\\"`},
		{name: "controls", input: "\x00\a\b\f\n\r\t\v\x1f\x7f", want: `"\x00\a\b\f\n\r\t\v\x1f\x7f"`},
		{name: "line separators", input: "\u2028\u2029", want: `"\u2028\u2029"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := quoteSequence(test.input); got != test.want {
				t.Fatalf("quoteSequence(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}

// The committed table is exactly what the generator makes from the vendored
// data, so the two cannot drift apart.
func TestCommittedTableMatchesTheVendoredData(t *testing.T) {
	input, err := os.Open(filepath.Join("..", filepath.FromSlash(source)))
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	generated, err := generate(input)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile(filepath.Join("..", "table.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(generated, committed) {
		t.Fatal("internal/emoji/table.go is stale; run go generate ./internal/emoji")
	}
}
