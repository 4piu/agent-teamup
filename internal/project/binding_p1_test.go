package project

import (
	"context"
	"path/filepath"
	"testing"
)

func TestProtectionDefaultsFalseAndPersists(t *testing.T) {
	root := t.TempDir()
	selected, err := Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if selected.Binding.Protected {
		t.Fatal("new project is protected")
	}
	path := filepath.Join(root, ".teamup", "project.json")
	if err := SetProtected(path, true); err != nil {
		t.Fatal(err)
	}
	got, err := ReadBinding(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Protected {
		t.Fatal("protected bit was not persisted")
	}
}
