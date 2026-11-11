package project

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoProtectBinding(t *testing.T) {
	selected, err := Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBinding(filepath.Join(selected.Root, ".teamup", "project.json")); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"true", "false"} {
		data := `{"format_version":1,"project_id":"` + selected.Binding.ProjectID + `","protected":` + value + `}`
		if _, err := DecodeBinding(strings.NewReader(data)); err == nil || err.Error() != `unknown field "protected"` {
			t.Errorf("protected=%s: %v", value, err)
		}
	}
}
