package destroy

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A-7 (install.md §13 rule 1): attachments and worker host stores are
// Teamup's own files; destroy lists and removes them and keeps nothing as
// unrecognised.
func TestDestroyRemovesAttachmentsAndHostStores(t *testing.T) {
	root := testRoot(t)
	state := filepath.Join(root, ".teamup")
	owned := []string{
		filepath.Join(state, "data", "attachments", "att_aaaaaaaaaaaaaaaaaaaaaaaaaa"),
		filepath.Join(state, "data", "host", "svc_one.sqlite3"),
		filepath.Join(state, "data", "host", "svc_one.sqlite3-wal"),
	}
	for _, path := range owned {
		writeTestFile(t, path, "owned")
	}
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Retained) != 0 {
		t.Fatalf("listed as unrecognised: %v", plan.Retained)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	for _, path := range owned {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s remains: %v", path, err)
		}
	}
	if _, err := os.Lstat(state); !os.IsNotExist(err) {
		t.Fatalf(".teamup remains: %v", err)
	}
}
