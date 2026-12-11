package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/storage"
	"os"
	"path/filepath"
	"syscall"

	"github.com/4piu/agent-teamup/internal/identity"
)

const projectDatabaseName = "room.sqlite3"

// projectSQLiteReferenceChecker consults only the selected project's room
// database. A disabled tombstone is not an active selection reference.
type projectSQLiteReferenceChecker struct {
	projectRoot string
	projectID   string
}

func NewProjectReferenceChecker(projectRoot, projectID string) ReferenceChecker {
	return projectSQLiteReferenceChecker{projectRoot: projectRoot, projectID: projectID}
}

func (checker projectSQLiteReferenceChecker) CheckPluginUnreferenced(ctx context.Context, pluginID string) error {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return fmt.Errorf("plugin ID: %w", err)
	}
	if !filepath.IsAbs(checker.projectRoot) || filepath.Clean(checker.projectRoot) != checker.projectRoot {
		return errors.New("project plugin reference root must be clean and absolute")
	}
	if err := identity.Validate(checker.projectID, "prj"); err != nil {
		return fmt.Errorf("project plugin reference ID: %w", err)
	}
	databasePath := filepath.Join(checker.projectRoot, ".teamup", "data", projectDatabaseName)
	info, err := os.Stat(filepath.Dir(databasePath))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect project data directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("project data path %s must be a directory", filepath.Dir(databasePath))
	}
	referenced, err := readOnlyProjectReferencesPlugin(ctx, databasePath, checker.projectID, pluginID)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check project plugin reference: %w", err)
	}
	if referenced {
		return ErrPluginStillEnabled
	}
	return nil
}

func readOnlyProjectReferencesPlugin(ctx context.Context, path, projectID, pluginID string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("project database %s must be a regular file", path)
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
	uri := storage.SQLiteFileURL(path)
	query := uri.Query()
	query.Set("mode", "ro")
	query.Set("_busy_timeout", "5000")
	query.Set("_foreign_keys", "on")
	query.Add("_pragma", "query_only(1)")
	uri.RawQuery = query.Encode()
	return uri.String()
}
