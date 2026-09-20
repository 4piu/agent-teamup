package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"github.com/4piu/agent-teamup/internal/identity"
)

const projectDatabaseName = "room.sqlite3"

// projectSQLiteReferenceChecker treats project SQLite as the sole enablement
// authority. It opens each database read-only and fails closed when a data-root
// entry or database cannot be safely inspected.
type projectSQLiteReferenceChecker struct {
	projectsDirectory string
}

func (checker projectSQLiteReferenceChecker) CheckPluginUnreferenced(ctx context.Context, pluginID string) error {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return fmt.Errorf("plugin ID: %w", err)
	}
	info, err := os.Lstat(checker.projectsDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect project data root: %w", err)
	}
	if err := validatePrivateReferenceDirectory(checker.projectsDirectory, info); err != nil {
		return err
	}
	entries, err := os.ReadDir(checker.projectsDirectory)
	if err != nil {
		return fmt.Errorf("scan project plugin references: %w", err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := identity.Validate(entry.Name(), "prj"); err != nil {
			return fmt.Errorf("unsafe project data entry %q while checking plugin references", entry.Name())
		}
		projectDirectory := filepath.Join(checker.projectsDirectory, entry.Name())
		projectInfo, err := os.Lstat(projectDirectory)
		if err != nil {
			return fmt.Errorf("inspect project data directory: %w", err)
		}
		if err := validatePrivateReferenceDirectory(projectDirectory, projectInfo); err != nil {
			return err
		}
		databasePath := filepath.Join(projectDirectory, projectDatabaseName)
		referenced, err := readOnlyProjectReferencesPlugin(ctx, databasePath, entry.Name(), pluginID)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check project plugin reference: %w", err)
		}
		if referenced {
			return ErrPluginStillEnabled
		}
	}
	return nil
}

func validatePrivateReferenceDirectory(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 ||
		stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("unsafe project data directory while checking plugin references: %s", path)
	}
	return nil
}

func readOnlyProjectReferencesPlugin(ctx context.Context, path, projectID, pluginID string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 ||
		stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o077 != 0 {
		return false, errors.New("unsafe project database metadata while checking plugin references")
	}
	database, err := sql.Open("sqlite", readOnlySQLiteDSN(path))
	if err != nil {
		return false, fmt.Errorf("open project database read-only: %w", err)
	}
	database.SetMaxOpenConns(1)
	defer database.Close()

	var boundProjectID string
	if err := database.QueryRowContext(ctx,
		"SELECT project_id FROM project_metadata WHERE singleton = 1",
	).Scan(&boundProjectID); err != nil {
		return false, fmt.Errorf("verify project database binding: %w", err)
	}
	if boundProjectID != projectID {
		return false, fmt.Errorf("project database binding is %q, expected %q", boundProjectID, projectID)
	}
	var tableCount int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema
WHERE type = 'table' AND name = 'plugin_enablements'`).Scan(&tableCount); err != nil {
		return false, fmt.Errorf("inspect project enablement schema: %w", err)
	}
	if tableCount == 0 {
		return false, nil
	}
	var present int
	err = database.QueryRowContext(ctx, `SELECT 1 FROM plugin_enablements
WHERE plugin_id = ? AND enabled = 1 LIMIT 1`, pluginID).Scan(&present)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("query project plugin enablement: %w", err)
	}
	return true, nil
}

func readOnlySQLiteDSN(path string) string {
	uri := &url.URL{Scheme: "file", Path: path}
	query := uri.Query()
	query.Set("mode", "ro")
	query.Set("_busy_timeout", "5000")
	query.Set("_foreign_keys", "on")
	query.Add("_pragma", "query_only(1)")
	uri.RawQuery = query.Encode()
	return uri.String()
}
