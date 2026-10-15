package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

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
