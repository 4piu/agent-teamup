package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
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

func validateBackup(ctx context.Context, path, projectID string) error {
	location := &url.URL{Scheme: "file", Path: path}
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
	file, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
