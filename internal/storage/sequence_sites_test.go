package storage

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEveryDurableEventInsertSiteUsesProjectAllocator(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(here), "..", ".."))
	for _, name := range []string{
		"internal/chat/repository.go",
		"internal/chat/messages.go",
		"internal/plugins/project_repository.go",
		"internal/plugins/commands.go",
	} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if strings.Count(text, "INSERT INTO durable_events(") != 1 ||
			strings.Count(text, "storage.AllocateProjectSequence(ctx, tx)") != 1 {
			t.Fatalf("%s does not have one allocator-backed durable insert", name)
		}
	}
}
