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
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
	_ "modernc.org/sqlite"

	"github.com/4piu/agent-teamup/internal/project"
)

// DefaultFolder is absolute on Windows and relative to the user's home elsewhere.
func DefaultFolder() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("LOCALAPPDATA"), "Teamup", "backups")
	}
	if runtime.GOOS == "darwin" {
		return "Library/Application Support/Teamup/backups"
	}
	return ".local/share/teamup/backups"
}

func DefaultFolderHint() string {
	if runtime.GOOS == "windows" {
		return `%LOCALAPPDATA%\Teamup\backups\<project-id>\`
	}
	return "~/" + DefaultFolder() + "/<project-id>/"
}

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
	BackupKind    string `json:"backup_kind"`
	CreatedAt     string `json:"created_at"`
	ProjectID     string `json:"project_id"`
	Consistency   string `json:"consistency"`
	Files         []File `json:"files"`
}

type RemovalFailure struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}
type Result struct {
	Path              string           `json:"path"`
	Missing           []string         `json:"missing"`
	CopiedAttachments int              `json:"copied_attachments"`
	Removed           []string         `json:"removed"`
	RemoveFailed      []RemovalFailure `json:"remove_failed"`
	PreviousError     string           `json:"previous_error,omitempty"`
}

// Create snapshots a project into a new target folder. It never publishes a
// partial target: work is staged beside the target and renamed at completion.
func Create(ctx context.Context, projectRoot, projectID, target string, now time.Time) (Result, error) {
	return CreateWithSettings(ctx, projectRoot, projectID, target, now, configprovider.SavedSettings(projectRoot))
}
func CreateWithSettings(ctx context.Context, projectRoot, projectID, target string, now time.Time, policy settings.Settings) (result Result, err error) {
	result.Missing = []string{}
	result.Removed = []string{}
	result.RemoveFailed = []RemovalFailure{}
	home, err := os.UserHomeDir()
	if err != nil {
		return result, err
	}
	defaultRoot := DefaultFolder()
	if !filepath.IsAbs(defaultRoot) {
		if runtime.GOOS == "windows" {
			return result, errors.New("LOCALAPPDATA must name an absolute path")
		}
		defaultRoot = filepath.Join(home, defaultRoot)
	}
	defaultFolder := filepath.Join(defaultRoot, projectID)
	isDefault := target == ""
	if isDefault {
		target = filepath.Join(defaultFolder, now.UTC().Format("20060102T150405.000Z"))
	}
	target, err = filepath.Abs(target)
	if err != nil {
		return result, err
	}
	state := filepath.Join(projectRoot, ".teamup")
	lockDir, err := localruntime.PrepareProjectLocks(projectRoot, projectID)
	if err != nil {
		return result, err
	}
	lock, err := acquire(filepath.Join(lockDir, "backup.lock"))
	if err != nil {
		return result, err
	}
	defer lock()
	if err := localruntime.CheckProjectAfterLock(projectRoot, projectID); err != nil {
		return result, err
	}
	previous, err := ownedBackups(defaultFolder, projectID)
	if err != nil {
		if isDefault {
			return result, err
		}
		result.PreviousError = fmt.Sprintf("Couldn't read %s: %v. Every attachment was copied in full.", defaultFolder, err)
		previous = nil
	}
	var prior string
	var oldManifest Manifest
	// A manifest may become unreadable after enumeration. Such a folder is
	// still unowned; try the next newest readable backup.
	for len(previous) > 0 {
		candidate := previous[len(previous)-1]
		data, readErr := os.ReadFile(filepath.Join(candidate, "manifest.json"))
		var manifest Manifest
		if readErr == nil && json.Unmarshal(data, &manifest) == nil {
			prior, oldManifest = candidate, manifest
			break
		}
		previous = previous[:len(previous)-1]
	}
	if result.PreviousError == "" {
		if err := clearStages(defaultFolder); err != nil {
			return result, err
		}
	}
	oldFiles := map[string]File{}
	for _, file := range oldManifest.Files {
		oldFiles[file.Path] = file
	}

	if _, err := os.Lstat(target); err == nil {
		return result, fmt.Errorf("%s already exists.", target)
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	parent := filepath.Dir(target)
	if err := makeBackupParent(parent, isDefault); err != nil {
		return result, fmt.Errorf("%s can't be written.", target)
	}
	staging, err := project.CreatePrivateTempDirectory(parent, ".teamup-backup-")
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
	location := storage.SQLiteFileURL(sourceDB)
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
		source := filepath.Join(state, filepath.FromSlash(rel))
		dest := filepath.Join(staging, filepath.FromSlash(rel))
		digest, size, hashErr := hashFile(source)
		if errors.Is(hashErr, os.ErrNotExist) {
			files = append(files, File{Path: rel, Status: "missing"})
			result.Missing = append(result.Missing, id)
			continue
		}
		if hashErr != nil {
			return result, hashErr
		}
		linked := false
		if old, ok := oldFiles[rel]; ok && old.Status == "ok" && old.SHA256 == digest && old.Bytes == size {
			oldPath := filepath.Join(prior, filepath.FromSlash(rel))
			info, e := os.Lstat(oldPath)
			if e == nil && info.Mode().IsRegular() && info.Size() == size {
				if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
					return result, e
				}
				if e = linkAttachment(oldPath, dest); e == nil {
					linked = true
				} else {
					result.CopiedAttachments++
				}
			}
		}
		if !linked {
			if e := copyFile(source, dest); e != nil {
				return result, e
			}
			copiedDigest, copiedSize, e := hashFile(dest)
			if e != nil {
				return result, e
			}
			if copiedDigest != digest || copiedSize != size {
				return result, fmt.Errorf("attachment changed while backing up: %s", id)
			}
		}
		files = append(files, File{Path: rel, SHA256: digest, Bytes: size, Status: "ok"})
	}

	hostRoot := filepath.Join(state, "data", "host")
	hostEntries, err := os.ReadDir(hostRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	for _, entry := range hostEntries {
		if !strings.HasSuffix(entry.Name(), ".sqlite3") {
			continue
		}
		info, err := os.Stat(filepath.Join(hostRoot, entry.Name()))
		if err != nil {
			return result, err
		}
		if !info.Mode().IsRegular() {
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
	kind := "explicit"
	if isDefault {
		kind = "default"
	}
	manifest := Manifest{FormatVersion: 2, BackupKind: kind, CreatedAt: now.UTC().Format(time.RFC3339Nano), ProjectID: projectID, Consistency: Consistency, Files: files}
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
	if isDefault {
		retained := append(previous, target)
		sort.Strings(retained)
		excess := len(retained) - int(policy.BackupKeep)
		for _, path := range retained {
			if excess <= 0 {
				break
			}
			if path == target {
				continue
			}
			excess--
			if removeErr := removeBackup(path); removeErr != nil {
				result.RemoveFailed = append(result.RemoveFailed, RemovalFailure{Path: path, Reason: removeErr.Error()})
			} else {
				result.Removed = append(result.Removed, path)
			}
		}
	}
	return result, nil
}

func referencedAttachments(ctx context.Context, snapshot string) ([]string, error) {
	db, err := sql.Open("sqlite", attachmentSnapshotDSN(snapshot))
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
	info, err := os.Stat(filepath.Join(sourceRoot, rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// A backup destination inside the source must not copy its own staging tree.
	target, err := os.Stat(targetRoot)
	if err != nil {
		return err
	}
	return copyTreeEntry(ctx, sourceRoot, targetRoot, rel, info, []os.FileInfo{target}, files)
}

func copyTreeEntry(ctx context.Context, sourceRoot, targetRoot, rel string, info os.FileInfo, parents []os.FileInfo, files *[]File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	source, target := filepath.Join(sourceRoot, rel), filepath.Join(targetRoot, rel)
	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup requires a regular file at %s; move the current item aside", rel)
		}
		if err := copyFile(source, target); err != nil {
			return err
		}
		return addFile(targetRoot, filepath.ToSlash(rel), files)
	}
	for _, parent := range parents {
		if os.SameFile(info, parent) {
			return fmt.Errorf("backup found a directory loop at %s; change the path to point outside the loop", rel)
		}
	}
	parents = append(parents, info)
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		return err
	}
	for _, entry := range entries {
		child := filepath.Join(rel, entry.Name())
		info, err := os.Stat(filepath.Join(sourceRoot, child))
		if err != nil {
			return err
		}
		if err := copyTreeEntry(ctx, sourceRoot, targetRoot, child, info, parents, files); err != nil {
			return err
		}
	}
	return nil
}

func snapshotPluginDatabase(ctx context.Context, source, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	location := storage.SQLiteFileURL(source)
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
	digest, size, err := hashFile(path)
	if err != nil {
		return err
	}
	*files = append(*files, File{Path: strings.TrimPrefix(filepath.ToSlash(rel), "./"), SHA256: digest, Bytes: size, Status: "ok"})
	return nil
}

// linkAttachment is a unit-test seam for filesystems refusing links.
var linkAttachment = os.Link

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("backup refuses non-regular file %s", path)
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
func ownedBackups(folder, id string) ([]string, error) {
	paths := []string{}
	entries, err := os.ReadDir(folder)
	if os.IsNotExist(err) {
		return paths, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		stamp, err := time.Parse("20060102T150405.000Z", entry.Name())
		if err != nil || stamp.Format("20060102T150405.000Z") != entry.Name() {
			continue
		}
		path := filepath.Join(folder, entry.Name())
		data, err := os.ReadFile(filepath.Join(path, "manifest.json"))
		if err != nil {
			continue
		}
		var manifest Manifest
		if json.Unmarshal(data, &manifest) == nil && manifest.FormatVersion == 2 && manifest.BackupKind == "default" && manifest.ProjectID == id {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths, nil
}
func clearStages(folder string) error {
	entries, err := os.ReadDir(folder)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".teamup-backup-") {
			if err := os.RemoveAll(filepath.Join(folder, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// Preserve the ownership manifest until every other entry is gone. A failed
// removal remains recognizable on the next backup, even after partial progress.
func removeBackup(path string) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == "manifest.json" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(path, "manifest.json")); err != nil {
		return err
	}
	return os.Remove(path)
}
