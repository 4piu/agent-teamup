package archtest

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// F-1 scans the complete source tree, including generated plugin source.
func TestP4fRemovedWakeIdentifiers(t *testing.T) {
	forbidden := []string{"mailbox.wake", "MailboxWake", "NextMailboxWake", "ReportWake", "wake-reports", "PrepareWake", "WakeInboxBytes", "WakeRetry", "AmendMS", "MaxAmendments", "waketrace", "TEAMUP_WAKE_TRACE", "submitWake", "emitToSession"}
	err := filepath.WalkDir("../..", func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			switch e.Name() {
			case "node_modules", "dev-notes", "docs", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") || (filepath.Ext(path) != ".go" && filepath.Ext(path) != ".ts" && filepath.Ext(path) != ".js") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, name := range forbidden {
			if strings.Contains(string(data), name) {
				t.Errorf("%s contains removed identifier %s", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
