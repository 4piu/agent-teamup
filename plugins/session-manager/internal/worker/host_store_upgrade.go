package worker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"reflect"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
)

type hostStoreSchema struct {
	version int
	ddl     string
	steps   fs.FS
}

const hostStoreBindingQuery = `SELECT schema_version, room_id, host_id FROM meta WHERE id=1`

func (schema hostStoreSchema) prepare(ctx context.Context, path, roomID, hostID string) (int, error) {
	incompatible := fmt.Errorf("The agents' database at %s can't be used by this Teamup.", path)
	db, err := storage.OpenSQLiteForInspection(ctx, path)
	if err != nil {
		return 0, incompatible
	}
	defer db.Close()

	actual, err := hostSchema(ctx, db)
	if err != nil {
		return 0, incompatible
	}
	if len(actual) == 0 {
		return 0, nil
	}
	var version int
	var room, host string
	if err := db.QueryRowContext(ctx, hostStoreBindingQuery).Scan(&version, &room, &host); err != nil || room != roomID || host != hostID || version < oldestHostSchemaVersion {
		return 0, incompatible
	}
	if version > schema.version {
		return 0, fmt.Errorf("The agents' database at %s is from a newer Teamup. Run teamup update.", path)
	}
	if version == schema.version {
		matches, err := schema.matches(ctx, actual)
		if err != nil {
			return 0, err
		}
		if !matches {
			return 0, incompatible
		}
		return version, nil
	}
	matches, err := schema.matchesSource(ctx, actual, roomID, hostID, version)
	if err != nil {
		return 0, err
	}
	if !matches {
		return 0, incompatible
	}
	if err := storage.CreatePreMigrationSQLiteBackup(ctx, db, path); err != nil {
		return 0, fmt.Errorf("Couldn't upgrade the agents' database: create pre-migration backup: %w. Nothing was changed.", err)
	}
	return version, nil
}

func createHostSchema(ctx context.Context, db *sql.DB, ddl string, version int, roomID, hostID string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta VALUES(1,?,?,?,?)`, version, roomID, hostID, time.Now().UTC().UnixMicro()); err != nil {
		return err
	}
	return tx.Commit()
}

func (schema hostStoreSchema) upgrade(ctx context.Context, db *sql.DB, path, roomID, hostID string, version int) error {
	backupPath := storage.PreMigrationBackupPath(path)
	if err := schema.migrate(ctx, db, roomID, hostID, version); err != nil {
		return fmt.Errorf("Couldn't upgrade the agents' database: %w. Nothing was lost: a copy from before the upgrade is at %s.", err, backupPath)
	}
	log.Printf("Upgraded the agents' database. A copy from before the upgrade is at %s.", backupPath)
	return nil
}

func (schema hostStoreSchema) applySteps(ctx context.Context, db *sql.DB, roomID, hostID string, version, target int) error {
	for next := version + 1; next <= target; next++ {
		script, err := fs.ReadFile(schema.steps, fmt.Sprintf("host-upgrade-%d.sql", next))
		if err != nil {
			return fmt.Errorf("read host upgrade %d: %w", next, err)
		}
		if err := applyHostUpgradeStep(ctx, db, roomID, hostID, next, string(script)); err != nil {
			return fmt.Errorf("apply host upgrade %d: %w", next, err)
		}
	}

	return nil
}

func (schema hostStoreSchema) migrate(ctx context.Context, db *sql.DB, roomID, hostID string, version int) error {
	if err := schema.applySteps(ctx, db, roomID, hostID, version, schema.version); err != nil {
		return err
	}
	actual, err := hostSchema(ctx, db)
	if err != nil {
		return err
	}
	matches, err := schema.matches(ctx, actual)
	if err != nil {
		return err
	}
	if !matches {
		return errors.New("upgraded schema does not match the current schema")
	}
	return nil
}

func applyHostUpgradeStep(ctx context.Context, db *sql.DB, roomID, hostID string, next int, script string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, script); err != nil {
		return err
	}
	var version int
	var room, host string
	if err := tx.QueryRowContext(ctx, hostStoreBindingQuery).Scan(&version, &room, &host); err != nil {
		return err
	}
	if version != next || room != roomID || host != hostID {
		return fmt.Errorf("expected schema version %d and the existing room and host binding", next)
	}
	return tx.Commit()
}

func (schema hostStoreSchema) matchesSource(ctx context.Context, actual [][4]string, roomID, hostID string, version int) (bool, error) {
	reference, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		return false, err
	}
	defer reference.Close()
	reference.SetMaxOpenConns(1)
	if err := createHostSchema(ctx, reference, hostV4DDL, oldestHostSchemaVersion, roomID, hostID); err != nil {
		return false, err
	}
	if err := schema.applySteps(ctx, reference, roomID, hostID, oldestHostSchemaVersion, version); err != nil {
		return false, err
	}
	return sameHostSchema(ctx, reference, actual)
}

func (schema hostStoreSchema) matches(ctx context.Context, actual [][4]string) (bool, error) {
	reference, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return false, err
	}
	defer reference.Close()
	if _, err := reference.ExecContext(ctx, schema.ddl); err != nil {
		return false, err
	}
	return sameHostSchema(ctx, reference, actual)
}

func sameHostSchema(ctx context.Context, reference *sql.DB, actual [][4]string) (bool, error) {
	expected, err := hostSchema(ctx, reference)
	if err != nil {
		return false, err
	}
	return reflect.DeepEqual(actual, expected), nil
}
