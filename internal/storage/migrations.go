package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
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

func applyMigrations(ctx context.Context, db *sql.DB, migrationFS fs.FS, now func() time.Time, before func(int, int) error) error {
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

func applyMigration(ctx context.Context, db *sql.DB, m migration, now func() time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration %d: %w", m.number, err)
	}
	defer tx.Rollback() //nolint:errcheck -- commit below makes rollback harmless.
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
