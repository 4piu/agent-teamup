// Package projectbackup creates restorable, manifested project snapshots.
package projectbackup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
	_ "modernc.org/sqlite"
)

var ErrAlreadyRunning = errors.New("A backup is already running.")

const Consistency = "The room database and each worker host store are online snapshots; attachments are the files referenced by the room snapshot; configuration, project binding, and plugin data are copied afterward."

type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
	Status string `json:"status"`
}

type Manifest struct {
	FormatVersion int    `json:"format_version"`
	CreatedAt     string `json:"created_at"`
	ProjectID     string `json:"project_id"`
	Consistency   string `json:"consistency"`
	Files         []File `json:"files"`
}

type Result struct {
	Path    string
	Missing []string
}

// Create snapshots a project into a new target folder. It never publishes a
// partial target: work is staged beside the target and renamed at completion.
func Create(ctx context.Context, projectRoot, projectID, target string, now time.Time) (result Result, err error) {
	state := filepath.Join(projectRoot, ".teamup")
	lock, err := acquire(filepath.Join(state, "run", "backup.lock"))
	if err != nil {
		return result, err
	}
	defer lock()
	if _, err := os.Lstat(target); err == nil {
		return result, fmt.Errorf("%s already exists.", target)
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return result, fmt.Errorf("%s can't be written.", target)
	}
	staging, err := os.MkdirTemp(parent, ".teamup-backup-")
	if err != nil {
		return result, fmt.Errorf("%s can't be written.", target)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(staging)
		}
	}()
	if err = os.Chmod(staging, 0o700); err != nil {
		return result, err
	}
	databaseTarget := filepath.Join(staging, "data", "room.sqlite3")
	if err = os.MkdirAll(filepath.Dir(databaseTarget), 0o700); err != nil {
		return result, err
	}
	sourceDB := filepath.Join(state, "data", "room.sqlite3")
	location := &url.URL{Scheme: "file", Path: sourceDB}
	query := location.Query()
	query.Set("mode", "ro")
	location.RawQuery = query.Encode()
	db, openErr := sql.Open("sqlite", location.String())
	if openErr != nil {
		return result, openErr
	}
	defer db.Close()
	if err = storage.SnapshotDatabase(ctx, db, databaseTarget, projectID); err != nil {
		return result, err
	}
	files := []File{}
	if err = addFile(staging, "data/room.sqlite3", &files); err != nil {
		return result, err
	}
	attachmentIDs, err := referencedAttachments(ctx, databaseTarget)
	if err != nil {
		return result, err
	}
	for _, id := range attachmentIDs {
		rel := filepath.ToSlash(filepath.Join("data", "attachments", id))
		if copyErr := copyFile(filepath.Join(state, filepath.FromSlash(rel)), filepath.Join(staging, filepath.FromSlash(rel))); errors.Is(copyErr, os.ErrNotExist) {
			files = append(files, File{Path: rel, Status: "missing"})
			result.Missing = append(result.Missing, id)
		} else if copyErr != nil {
			return result, copyErr
		} else if err = addFile(staging, rel, &files); err != nil {
			return result, err
		}
	}
	hostRoot := filepath.Join(state, "data", "host")
	hostEntries, err := os.ReadDir(hostRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	for _, entry := range hostEntries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".sqlite3") {
			continue
		}
		rel := filepath.Join("data", "host", entry.Name())
		if err = snapshotPluginDatabase(ctx, filepath.Join(hostRoot, entry.Name()), filepath.Join(staging, rel)); err != nil {
			return result, err
		}
		if err = addFile(staging, filepath.ToSlash(rel), &files); err != nil {
			return result, err
		}
	}
	for _, rel := range []string{"project.json", "config", filepath.Join("data", "plugins")} {
		if err = copyTree(ctx, state, staging, rel, &files); err != nil {
			return result, err
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	manifest := Manifest{FormatVersion: 1, CreatedAt: now.UTC().Format(time.RFC3339Nano), ProjectID: projectID, Consistency: Consistency, Files: files}
	payload, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return result, err
	}
	payload = append(payload, '\n')
	if err = os.WriteFile(filepath.Join(staging, "manifest.json"), payload, 0o600); err != nil {
		return result, err
	}
	if err = os.Rename(staging, target); err != nil {
		return result, err
	}
	result.Path = target
	return result, nil
}

func referencedAttachments(ctx context.Context, snapshot string) ([]string, error) {
	db, err := sql.Open("sqlite", "file:"+snapshot+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT attachment_id FROM message_attachments WHERE removed_at_us IS NULL ORDER BY attachment_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func copyTree(ctx context.Context, sourceRoot, targetRoot, rel string, files *[]File) error {
	source := filepath.Join(sourceRoot, rel)
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		if err := copyFile(source, filepath.Join(targetRoot, rel)); err != nil {
			return err
		}
		return addFile(targetRoot, filepath.ToSlash(rel), files)
	}
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		child, _ := filepath.Rel(sourceRoot, path)
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(targetRoot, child), 0o700)
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return fmt.Errorf("backup refuses non-regular project file %s", child)
		}
		target := filepath.Join(targetRoot, child)
		if err := copyFile(path, target); err != nil {
			return err
		}
		return addFile(targetRoot, filepath.ToSlash(child), files)
	})
}

func snapshotPluginDatabase(ctx context.Context, source, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	location := &url.URL{Scheme: "file", Path: source}
	query := location.Query()
	query.Set("mode", "ro")
	location.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return err
	}
	defer db.Close()
	return storage.SnapshotSQLite(ctx, db, target)
}

func copyFile(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	return errors.Join(copyErr, closeErr)
}

func addFile(root, rel string, files *[]File) error {
	path := filepath.Join(root, filepath.FromSlash(rel))
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	*files = append(*files, File{Path: strings.TrimPrefix(filepath.ToSlash(rel), "./"), SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data)), Status: "ok"})
	return nil
}

func acquire(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); _ = file.Close() }, nil
}
