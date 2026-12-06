//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// One failed part of a rollback must not skip the others: the files are
// restored even when an added plugin directory cannot be removed, and the
// failure is still reported.
func TestRestoreRestoresFilesEvenWhenAnAddedPluginCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not bind root")
	}
	root := t.TempDir()
	teamup := filepath.Join(root, ".teamup")
	version := filepath.Join(teamup, "programs", "plugins", "p", "1.0")
	for _, dir := range []string{filepath.Join(version, "d1"), teamup} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(teamup, "toolchain.json")
	if err := os.WriteFile(record, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := makeTransactionBackup(root, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The transaction publishes a new bundle and rewrites the record.
	if err := os.MkdirAll(filepath.Join(version, "d2"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Unlinking d2 needs write access to its parent: take it away.
	if err := os.Chmod(version, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(version, 0o700) })

	if err := backup.restore(root); err == nil {
		t.Fatal("restore reported success although an added plugin directory could not be removed")
	}
	got, err := os.ReadFile(record)
	if err != nil || string(got) != "old" {
		t.Fatalf("toolchain.json = %q (%v), want the backed-up %q: the failed removal skipped the file restore", got, err, "old")
	}
}
