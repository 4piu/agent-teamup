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

func (schema hostStoreSchema) initialize(ctx context.Context, db *sql.DB, path, roomID, hostID string) error {
	incompatible := fmt.Errorf("The agents' database at %s can't be used by this Teamup.", path)
	actual, err := hostSchema(ctx, db)
	if err != nil {
		return incompatible
	}
	if len(actual) == 0 {
		return schema.create(ctx, db, roomID, hostID)
	}
	var version int
	var room, host string
	if err := db.QueryRowContext(ctx, hostStoreBindingQuery).Scan(&version, &room, &host); err != nil || room != roomID || host != hostID || version < oldestHostSchemaVersion {
		return incompatible
	}
	if version > schema.version {
		return fmt.Errorf("The agents' database at %s is from a newer Teamup. Run teamup update.", path)
	}
	if version < schema.version {
		return schema.upgrade(ctx, db, path, roomID, hostID, version)
	}
	matches, err := schema.matches(ctx, actual)
	if err != nil {
		return err
	}
	if !matches {
		return incompatible
	}
	return nil
}

func (schema hostStoreSchema) create(ctx context.Context, db *sql.DB, roomID, hostID string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schema.ddl); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta VALUES(1,?,?,?,?)`, schema.version, roomID, hostID, time.Now().UTC().UnixMicro()); err != nil {
		return err
	}
	return tx.Commit()
}

func (schema hostStoreSchema) upgrade(ctx context.Context, db *sql.DB, path, roomID, hostID string, version int) error {
	backupPath := storage.PreMigrationBackupPath(path)
	if err := storage.CreatePreMigrationSQLiteBackup(ctx, db, path); err != nil {
		return fmt.Errorf("Couldn't upgrade the agents' database: create pre-migration backup: %w. Nothing was changed.", err)
	}
	if err := schema.applySteps(ctx, db, roomID, hostID, version); err != nil {
		return fmt.Errorf("Couldn't upgrade the agents' database: %w. Nothing was lost: a copy from before the upgrade is at %s.", err, backupPath)
	}
	log.Printf("Upgraded the agents' database. A copy from before the upgrade is at %s.", backupPath)
	return nil
}

func (schema hostStoreSchema) applySteps(ctx context.Context, db *sql.DB, roomID, hostID string, version int) error {
	for next := version + 1; next <= schema.version; next++ {
		script, err := fs.ReadFile(schema.steps, fmt.Sprintf("host-upgrade-%d.sql", next))
		if err != nil {
			return fmt.Errorf("read host upgrade %d: %w", next, err)
		}
		if err := applyHostUpgradeStep(ctx, db, roomID, hostID, next, string(script)); err != nil {
			return fmt.Errorf("apply host upgrade %d: %w", next, err)
		}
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

func (schema hostStoreSchema) matches(ctx context.Context, actual [][4]string) (bool, error) {
	reference, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return false, err
	}
	defer reference.Close()
	if _, err := reference.ExecContext(ctx, schema.ddl); err != nil {
		return false, err
	}
	expected, err := hostSchema(ctx, reference)
	if err != nil {
		return false, err
	}
	return reflect.DeepEqual(actual, expected), nil
}
