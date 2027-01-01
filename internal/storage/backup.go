package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"modernc.org/sqlite"
)

const preMigrationBackupSuffix = ".pre-migration.bak"

type sqliteBackuper interface {
	NewBackup(string) (*sqlite.Backup, error)
}

// PreMigrationBackupPath returns the one retained recovery point for a project
// database. The path is stable so recovery never depends on timestamp parsing.
func PreMigrationBackupPath(databasePath string) string {
	return databasePath + preMigrationBackupSuffix
}

func createPreMigrationBackup(ctx context.Context, db *sql.DB, databasePath, projectID string) error {
	directory := filepath.Dir(databasePath)
	temporary, err := os.CreateTemp(directory, ".room.sqlite3.pre-migration-*")
	if err != nil {
		return fmt.Errorf("create temporary backup path: %w", err)
	}
	temporaryPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("close temporary backup placeholder: %w", err)
	}
	if err := os.Remove(temporaryPath); err != nil {
		return fmt.Errorf("prepare temporary backup path: %w", err)
	}
	defer os.Remove(temporaryPath) //nolint:errcheck -- best-effort cleanup of an unpublished snapshot.

	connection, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire backup source connection: %w", err)
	}
	defer connection.Close()
	if err := connection.Raw(func(driverConnection any) error {
		backuper, ok := driverConnection.(sqliteBackuper)
		if !ok {
			return errors.New("SQLite driver does not expose online backup")
		}
		backup, err := backuper.NewBackup(temporaryPath)
		if err != nil {
			return err
		}
		finished := false
		defer func() {
			if !finished {
				_ = backup.Finish()
			}
		}()
		for more := true; more; {
			more, err = backup.Step(-1)
			if err != nil {
				return err
			}
		}
		if err := backup.Finish(); err != nil {
			return err
		}
		finished = true
		return nil
	}); err != nil {
		return fmt.Errorf("copy SQLite snapshot: %w", err)
	}
	if err := os.Chmod(temporaryPath, 0o600); err != nil {
		return fmt.Errorf("secure SQLite snapshot: %w", err)
	}
	if err := validateBackup(ctx, temporaryPath, projectID); err != nil {
		return err
	}
	if err := syncFile(temporaryPath); err != nil {
		return fmt.Errorf("sync SQLite snapshot: %w", err)
	}
	if err := os.Rename(temporaryPath, PreMigrationBackupPath(databasePath)); err != nil {
		return fmt.Errorf("publish SQLite snapshot: %w", err)
	}
	if err := syncDirectory(directory); err != nil {
		return fmt.Errorf("sync SQLite snapshot directory: %w", err)
	}
	return nil
}

// CreatePreMigrationSQLiteBackup publishes a validated online snapshot of a
// plugin-owned SQLite database beside the original, replacing the previous backup.
func CreatePreMigrationSQLiteBackup(ctx context.Context, db *sql.DB, databasePath string) error {
	directory := filepath.Dir(databasePath)
	staging, err := os.MkdirTemp(directory, ".sqlite-pre-migration-")
	if err != nil {
		return fmt.Errorf("create temporary backup directory: %w", err)
	}
	defer os.Remove(staging)
	target := filepath.Join(staging, "snapshot")
	defer os.Remove(target)
	if err := SnapshotSQLite(ctx, db, target); err != nil {
		return err
	}
	if err := os.Rename(target, PreMigrationBackupPath(databasePath)); err != nil {
		return fmt.Errorf("publish SQLite snapshot: %w", err)
	}
	if err := syncDirectory(directory); err != nil {
		return fmt.Errorf("sync SQLite snapshot directory: %w", err)
	}
	return nil
}

// SnapshotDatabase writes and validates a single-step online backup to target.
// The target must not exist. Callers own publication and manifest handling.
func SnapshotDatabase(ctx context.Context, db *sql.DB, target, projectID string) error {
	if err := SnapshotSQLite(ctx, db, target); err != nil {
		return err
	}
	if err := validateBackup(ctx, target, projectID); err != nil {
		_ = os.Remove(target)
		return err
	}
	return nil
}

// SnapshotSQLite writes a single-step, integrity-checked online backup of an
// arbitrary SQLite database. It is used for plugin-owned stores whose schema
// intentionally has no room project_metadata table.
func SnapshotSQLite(ctx context.Context, db *sql.DB, target string) error {
	if db == nil || target == "" {
		return errors.New("SQLite snapshot requires a database and target")
	}
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("SQLite snapshot target already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	connection, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire backup source connection: %w", err)
	}
	defer connection.Close()
	if err := connection.Raw(func(driverConnection any) error {
		backuper, ok := driverConnection.(sqliteBackuper)
		if !ok {
			return errors.New("SQLite driver does not expose online backup")
		}
		backup, err := backuper.NewBackup(target)
		if err != nil {
			return err
		}
		finished := false
		defer func() {
			if !finished {
				_ = backup.Finish()
			}
		}()
		for more := true; more; {
			more, err = backup.Step(-1)
			if err != nil {
				return err
			}
		}
		if err := backup.Finish(); err != nil {
			return err
		}
		finished = true
		return nil
	}); err != nil {
		_ = os.Remove(target)
		return fmt.Errorf("copy SQLite snapshot: %w", err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		_ = os.Remove(target)
		return err
	}
	if err := validateSQLite(ctx, target); err != nil {
		_ = os.Remove(target)
		return err
	}
	return syncFile(target)
}

func validateSQLite(ctx context.Context, path string) error {
	location := SQLiteFileURL(path)
	query := location.Query()
	query.Set("mode", "ro")
	location.RawQuery = query.Encode()
	backupDB, err := sql.Open("sqlite", location.String())
	if err != nil {
		return fmt.Errorf("open SQLite snapshot for validation: %w", err)
	}
	defer backupDB.Close()
	var integrity string
	if err := backupDB.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return fmt.Errorf("validate SQLite snapshot integrity: %w", err)
	}
	if integrity != "ok" {
		return fmt.Errorf("validate SQLite snapshot integrity: %s", integrity)
	}
	foreignKeys, err := backupDB.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("validate SQLite snapshot foreign keys: %w", err)
	}
	defer foreignKeys.Close()
	if foreignKeys.Next() {
		return errors.New("validate SQLite snapshot foreign keys: violation found")
	}
	if err := foreignKeys.Err(); err != nil {
		return fmt.Errorf("validate SQLite snapshot foreign keys: %w", err)
	}
	return nil
}

func validateBackup(ctx context.Context, path, projectID string) error {
	if err := validateSQLite(ctx, path); err != nil {
		return err
	}
	location := SQLiteFileURL(path)
	query := location.Query()
	query.Set("mode", "ro")
	location.RawQuery = query.Encode()
	backupDB, err := sql.Open("sqlite", location.String())
	if err != nil {
		return fmt.Errorf("open SQLite snapshot for project validation: %w", err)
	}
	defer backupDB.Close()
	var backupProject string
	if err := backupDB.QueryRowContext(ctx,
		"SELECT project_id FROM project_metadata WHERE singleton = 1",
	).Scan(&backupProject); err != nil {
		return fmt.Errorf("validate SQLite snapshot project: %w", err)
	}
	if backupProject != projectID {
		return fmt.Errorf("%w: backup has %q, requested %q", ErrWrongProject, backupProject, projectID)
	}
	return nil
}

func syncFile(path string) error {
	file, err := openSnapshotSyncFile(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}
