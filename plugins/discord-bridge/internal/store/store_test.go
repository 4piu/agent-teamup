package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

const testProjectID = "prj_00000000000000000000000000"

func TestMigrationIdentityAndMonotonicSync(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := Open(ctx, directory, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := state.LoadSyncState(ctx)
	if err != nil || fresh.DurableCursor != 0 || fresh.MessageWatermark != 0 || fresh.UpdatedAt.IsZero() {
		t.Fatalf("fresh sync state = %#v, %v", fresh, err)
	}
	if err := state.SaveSyncState(ctx, 7, 4); err != nil {
		t.Fatal(err)
	}
	if err := state.SaveSyncState(ctx, 6, 5); err == nil {
		t.Fatal("cursor regression was accepted")
	}
	state.Close()
	reopened, err := Open(ctx, directory, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.LoadSyncState(ctx)
	if err != nil || got.DurableCursor != 7 || got.MessageWatermark != 4 || got.UpdatedAt.IsZero() {
		t.Fatalf("sync state = %#v, %v", got, err)
	}
	if _, err := Open(ctx, directory, "prj_11111111111111111111111111"); err == nil {
		t.Fatal("cross-project state reuse was accepted")
	}
}

func TestOpenRejectsUnsafeDirectoryAndDatabase(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, directory, testProjectID); err == nil {
		t.Fatal("unsafe directory mode was accepted")
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	realDirectory := filepath.Join(directory, "real")
	if err := os.Mkdir(realDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "link")
	if err := os.Symlink(realDirectory, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, link, testProjectID); err == nil {
		t.Fatal("state directory symlink was accepted")
	}
	database := filepath.Join(realDirectory, "discord-bridge.sqlite3")
	target := filepath.Join(realDirectory, "target")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, database); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, realDirectory, testProjectID); err == nil {
		t.Fatal("state database symlink was accepted")
	}
}
