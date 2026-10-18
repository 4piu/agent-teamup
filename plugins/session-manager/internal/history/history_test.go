package history

import (
	"strings"
	"testing"
)

func TestExcerptCutsOnACharacterBoundaryAndKeepsTheFullSize(t *testing.T) {
	text := strings.Repeat("é", 10) // 20 bytes
	got := NewExcerpt(text, 7)
	if !got.Truncated || got.Bytes != 20 || len(got.Text) > 7 || !strings.HasPrefix(text, got.Text) || strings.ToValidUTF8(got.Text, "") != got.Text {
		t.Fatalf("%+v", got)
	}
	if whole := NewExcerpt("short", 100); whole.Truncated || whole.Text != "short" || whole.Bytes != 5 {
		t.Fatalf("%+v", whole)
	}
	if def := NewExcerpt(strings.Repeat("x", DefaultPreviewBytes+1), 0); !def.Truncated || len(def.Text) != DefaultPreviewBytes {
		t.Fatalf("default preview: %d", len(def.Text))
	}
}
