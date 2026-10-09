package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

type migration struct {
	number   int
	name     string
	contents []byte
	checksum [sha256.Size]byte
}

func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	var migrations []migration
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix, _, ok := strings.Cut(entry.Name(), "_")
		if !ok || len(prefix) != 4 {
			return nil, fmt.Errorf("invalid migration filename %q", entry.Name())
		}
		number, err := strconv.Atoi(prefix)
		if err != nil || number <= 0 {
			return nil, fmt.Errorf("invalid migration number in %q", entry.Name())
		}
		contents, err := fs.ReadFile(fsys, path.Join("migrations", entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		migrations = append(migrations, migration{
			number: number, name: entry.Name(), contents: contents, checksum: sha256.Sum256(contents),
		})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].number < migrations[j].number })
	if len(migrations) == 0 {
		return nil, errors.New("no migrations found")
	}
	for i, m := range migrations {
		want := i + 1
		if m.number != want {
			return nil, fmt.Errorf("migration sequence has %d, expected %d", m.number, want)
		}
	}
	return migrations, nil
}

func applyMigrations(ctx context.Context, db *sql.DB, migrationFS fs.FS, now func() time.Time, before func(int, int) error, faults *rebuildFaults) error {
	migrations, err := loadMigrations(migrationFS)
	if err != nil {
		return err
	}

	known, err := readAppliedMigrations(ctx, db)
	if err != nil {
		return err
	}
	if len(known) > 0 {
		max := 0
		for number, applied := range known {
			if number > len(migrations) {
				return fmt.Errorf("%w: database migration %d, executable maximum %d", ErrDatabaseNewer, number, len(migrations))
			}
			m := migrations[number-1]
			if applied.name != m.name || applied.checksum != m.checksum {
				return fmt.Errorf("%w: migration %d", ErrMigrationChecksum, number)
			}
			if number > max {
				max = number
			}
		}
		for number := 1; number <= max; number++ {
			if _, ok := known[number]; !ok {
				return fmt.Errorf("applied migrations missing predecessor %d", number)
			}
		}
	}

	firstPending := 0
	for _, m := range migrations {
		if _, ok := known[m.number]; !ok {
			firstPending = m.number
			break
		}
	}
	if firstPending != 0 && before != nil {
		if err := before(firstPending, len(migrations)); err != nil {
			return err
		}
	}

	for _, m := range migrations {
		if _, ok := known[m.number]; ok {
			continue
		}
		if isRebuildMigration(m) {
			if err := applyRebuildMigration(ctx, db, m, now, faults); err != nil {
				return err
			}
			continue
		}
		if err := applyMigration(ctx, db, m, now); err != nil {
			return err
		}
	}
	return nil
}

type appliedMigration struct {
	name     string
	checksum [sha256.Size]byte
}

func readAppliedMigrations(ctx context.Context, db *sql.DB) (map[int]appliedMigration, error) {
	var exists int
	if err := db.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'schema_migrations'",
	).Scan(&exists); err != nil {
		return nil, fmt.Errorf("inspect migration table: %w", err)
	}
	result := make(map[int]appliedMigration)
	if exists == 0 {
		return result, nil
	}
	rows, err := db.QueryContext(ctx,
		"SELECT migration_number, migration_name, checksum_sha256 FROM schema_migrations ORDER BY migration_number",
	)
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var name string
		var checksum []byte
		if err := rows.Scan(&number, &name, &checksum); err != nil {
			return nil, fmt.Errorf("scan applied migration: %w", err)
		}
		if len(checksum) != sha256.Size {
			return nil, fmt.Errorf("%w: migration %d has invalid checksum", ErrMigrationChecksum, number)
		}
		var sum [sha256.Size]byte
		copy(sum[:], checksum)
		result[number] = appliedMigration{name: name, checksum: sum}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	return result, nil
}

// ErrMigrationPrecondition reports existing data that a migration must not
// resolve silently. Nothing is migrated; the data needs an explicit decision.
var ErrMigrationPrecondition = errors.New("migration precondition failed")

type migrationQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// migrationPreconditions validate data before a migration's SQL runs, inside
// its transaction, and name what they reject.
var migrationPreconditions = map[string]func(context.Context, migrationQueryer) error{
	"0010_membership.sql": rejectDuplicateLegacyBindings,
}

func checkMigrationPrecondition(ctx context.Context, q migrationQueryer, m migration) error {
	check := migrationPreconditions[m.name]
	if check == nil {
		return nil
	}
	if err := check(ctx, q); err != nil {
		return fmt.Errorf("migration %d: %w", m.number, err)
	}
	return nil
}

// rejectDuplicateLegacyBindings refuses a store where one manager binding ID
// is recorded for more than one member: a binding links to one member only,
// and picking a row would be a guess.
func rejectDuplicateLegacyBindings(ctx context.Context, q migrationQueryer) error {
	rows, err := q.QueryContext(ctx, `SELECT owner_binding_id, group_concat(member_id, ',')
FROM agent_control_owners GROUP BY owner_binding_id HAVING count(*) > 1 ORDER BY owner_binding_id`)
	if err != nil {
		return fmt.Errorf("check legacy bindings: %w", err)
	}
	defer rows.Close()
	var conflicts []string
	for rows.Next() {
		var bindingID, members string
		if err := rows.Scan(&bindingID, &members); err != nil {
			return fmt.Errorf("check legacy bindings: %w", err)
		}
		conflicts = append(conflicts, fmt.Sprintf("binding %q is owned by members %s", bindingID, members))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("check legacy bindings: %w", err)
	}
	if len(conflicts) > 0 {
		return fmt.Errorf("%w: %s", ErrMigrationPrecondition, strings.Join(conflicts, "; "))
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, m migration, now func() time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration %d: %w", m.number, err)
	}
	defer tx.Rollback() //nolint:errcheck -- commit below makes rollback harmless.
	if err := checkMigrationPrecondition(ctx, tx, m); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, string(m.contents)); err != nil {
		return fmt.Errorf("apply migration %d: %w", m.number, err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO schema_migrations(migration_number, migration_name, checksum_sha256, applied_at_us) VALUES(?, ?, ?, ?)",
		m.number, m.name, m.checksum[:], now().UTC().UnixMicro(),
	); err != nil {
		return fmt.Errorf("record migration %d: %w", m.number, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %d: %w", m.number, err)
	}
	return nil
}

// rebuildHeader marks a migration that rebuilds tables other tables
// reference by foreign key. It runs with foreign keys off, using SQLite's
// documented table-rebuild sequence, and verifies them before COMMIT.
const rebuildHeader = "-- teamup:rebuild"

// rebuildCleanupTimeout bounds the cleanup after a rebuild. Cleanup uses its
// own context because the migration's may already be cancelled.
const rebuildCleanupTimeout = 10 * time.Second

// ErrMigrationOutcomeUnknown reports a rebuild whose COMMIT failed and whose
// outcome could not then be read back. SQLite commits atomically, so the next
// Open finds either the migration row (skip) or none (rerun).
var ErrMigrationOutcomeUnknown = errors.New("migration commit outcome unknown")

func isRebuildMigration(m migration) bool {
	first, _, _ := strings.Cut(string(m.contents), "\n")
	return strings.TrimSpace(first) == rebuildHeader
}

// rebuildFaults injects failures into the rebuild path. It is reachable only
// from this package's tests.
type rebuildFaults struct {
	afterSQL  func()                                          // after the migration SQL, before the FK check
	commit    func(ctx context.Context, conn *sql.Conn) error // replaces COMMIT
	restoreFK func() error                                    // fails the FK restore
	readBack  func() error                                    // fails the ambiguous-commit readback
}

type rebuildOutcome int

const (
	rebuildNotStarted rebuildOutcome = iota // no transaction was begun
	rebuildOpen                             // a transaction may be open; it must roll back
	rebuildCommitted
	rebuildCommitAmbiguous
)

func applyRebuildMigration(ctx context.Context, db *sql.DB, m migration, now func() time.Time, faults *rebuildFaults) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("pin connection for rebuild migration %d: %w", m.number, err)
	}
	outcome, stepErr := runRebuild(ctx, conn, m, now, faults)
	outcome, cleanupErr := finishRebuild(conn, m, outcome, faults)

	switch {
	case stepErr == nil && cleanupErr == nil:
		return nil
	case outcome == rebuildCommitted && stepErr == nil:
		return fmt.Errorf("rebuild migration %d committed; cleanup failed, connection discarded: %w", m.number, cleanupErr)
	case outcome == rebuildCommitted:
		return errors.Join(
			fmt.Errorf("rebuild migration %d committed although COMMIT reported an error: %w", m.number, stepErr),
			cleanupErr)
	case outcome == rebuildCommitAmbiguous:
		return errors.Join(
			fmt.Errorf("rebuild migration %d: %w", m.number, ErrMigrationOutcomeUnknown),
			stepErr, cleanupErr)
	default:
		return errors.Join(
			fmt.Errorf("rebuild migration %d not committed: %w", m.number, stepErr),
			cleanupErr)
	}
}

func runRebuild(ctx context.Context, conn *sql.Conn, m migration, now func() time.Time, faults *rebuildFaults) (rebuildOutcome, error) {
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
		return rebuildNotStarted, fmt.Errorf("migration: disable foreign keys: %w", err)
	}
	var enabled int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&enabled); err != nil {
		return rebuildNotStarted, fmt.Errorf("migration: read foreign keys: %w", err)
	}
	if enabled != 0 {
		return rebuildNotStarted, errors.New("migration: foreign keys still enabled before rebuild")
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return rebuildOpen, fmt.Errorf("migration: begin: %w", err)
	}
	if err := checkMigrationPrecondition(ctx, conn, m); err != nil {
		return rebuildOpen, fmt.Errorf("migration: %w", err)
	}
	if _, err := conn.ExecContext(ctx, string(m.contents)); err != nil {
		return rebuildOpen, fmt.Errorf("migration: apply: %w", err)
	}
	if faults != nil && faults.afterSQL != nil {
		faults.afterSQL()
	}
	if err := checkForeignKeys(ctx, conn); err != nil {
		return rebuildOpen, fmt.Errorf("migration: %w", err)
	}
	if _, err := conn.ExecContext(ctx,
		"INSERT INTO schema_migrations(migration_number, migration_name, checksum_sha256, applied_at_us) VALUES(?, ?, ?, ?)",
		m.number, m.name, m.checksum[:], now().UTC().UnixMicro(),
	); err != nil {
		return rebuildOpen, fmt.Errorf("migration: record: %w", err)
	}
	var commitErr error
	if faults != nil && faults.commit != nil {
		commitErr = faults.commit(ctx, conn)
	} else {
		_, commitErr = conn.ExecContext(ctx, "COMMIT")
	}
	if commitErr != nil {
		return rebuildCommitAmbiguous, fmt.Errorf("commit: %w", commitErr)
	}
	return rebuildCommitted, nil
}

func checkForeignKeys(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("foreign key check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		var table string
		var rowid sql.NullInt64
		var parent string
		var fkid int
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return fmt.Errorf("foreign key check: %w", err)
		}
		return fmt.Errorf("foreign key violation in %s row %v referencing %s", table, rowid.Int64, parent)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("foreign key check: %w", err)
	}
	return nil
}

// finishRebuild ends any open transaction, establishes an ambiguous commit's
// outcome, and restores foreign keys under a fresh bounded context. A
// connection that cannot be proved to have foreign keys on and no open
// transaction is discarded, never returned to the pool.
func finishRebuild(conn *sql.Conn, m migration, outcome rebuildOutcome, faults *rebuildFaults) (rebuildOutcome, error) {
	ctx, cancel := context.WithTimeout(context.Background(), rebuildCleanupTimeout)
	defer cancel()
	var errs []error

	if outcome == rebuildOpen || outcome == rebuildCommitAmbiguous {
		if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil && !strings.Contains(err.Error(), "no transaction is active") {
			errs = append(errs, fmt.Errorf("cleanup: rollback: %w", err))
		}
	}
	if outcome == rebuildCommitAmbiguous && len(errs) == 0 {
		var recorded int
		var err error
		if faults != nil && faults.readBack != nil {
			err = faults.readBack()
		}
		if err == nil {
			err = conn.QueryRowContext(ctx,
				"SELECT count(*) FROM schema_migrations WHERE migration_number = ? AND checksum_sha256 = ?",
				m.number, m.checksum[:]).Scan(&recorded)
		}
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("cleanup: read commit outcome: %w", err))
		case recorded == 1:
			outcome = rebuildCommitted
		default:
			outcome = rebuildOpen
		}
	}

	// PRAGMA foreign_keys is a no-op inside a transaction, so reading back 1
	// also proves that no transaction is open.
	restoreErr := func() error {
		if faults != nil && faults.restoreFK != nil {
			if err := faults.restoreFK(); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=ON"); err != nil {
			return err
		}
		var enabled int
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&enabled); err != nil {
			return err
		}
		if enabled != 1 {
			return errors.New("foreign keys did not re-enable; a transaction may still be open")
		}
		return nil
	}()
	if restoreErr != nil {
		errs = append(errs, fmt.Errorf("cleanup: restore foreign keys: %w", restoreErr))
	}

	if len(errs) == 0 {
		if err := conn.Close(); err != nil {
			return outcome, fmt.Errorf("cleanup: release connection: %w", err)
		}
		return outcome, nil
	}
	// Returning driver.ErrBadConn from Raw makes database/sql close this
	// physical connection instead of reusing it; closing it also rolls back
	// any transaction SQLite still holds.
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
	return outcome, errors.Join(errs...)
}
