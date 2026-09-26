package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// installConfigDefaults publishes an immutable candidate and initializes the
// mutable active directory once. The caller holds the toolchain lock and must
// call the returned rollback if the selection transaction fails.
func installConfigDefaults(ctx context.Context, projectRoot, bundle, pluginID, version, digest string) (func() error, error) {
	source := filepath.Join(bundle, "config-defaults")
	if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
		return func() error { return nil }, nil
	} else if err != nil {
		return nil, err
	}
	if err := checkDirectory(source); err != nil {
		return nil, fmt.Errorf("plugin config defaults: %w", err)
	}
	base := filepath.Join(projectRoot, ".teamup", "plugin-config")
	idDir := filepath.Join(base, pluginID)
	defaults := filepath.Join(idDir, "defaults")
	candidate := filepath.Join(defaults, version+"-"+digest)
	active := filepath.Join(idDir, "active")
	createdDirs := []string{}
	createdCandidate, createdActive := false, false
	rollback := func() error {
		var errs []error
		if createdActive {
			errs = append(errs, os.RemoveAll(active))
		}
		if createdCandidate {
			errs = append(errs, os.RemoveAll(candidate))
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			if err := os.Remove(createdDirs[i]); err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}
	fail := func(err error) (func() error, error) { return nil, errors.Join(err, rollback()) }
	for _, dir := range []string{base, idDir, defaults} {
		if err := os.Mkdir(dir, 0o700); err == nil {
			createdDirs = append(createdDirs, dir)
		} else if !errors.Is(err, os.ErrExist) {
			return fail(err)
		}
		if err := checkPrivateConfigDirectory(dir); err != nil {
			return fail(err)
		}
	}
	if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
		stage, err := os.MkdirTemp(defaults, ".candidate-")
		if err != nil {
			return fail(err)
		}
		if err := copyConfigTree(ctx, source, stage, false); err != nil {
			return fail(errors.Join(err, os.RemoveAll(stage)))
		}
		if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, candidate, unix.RENAME_NOREPLACE); err != nil {
			return fail(errors.Join(err, os.RemoveAll(stage)))
		}
		createdCandidate = true
		if err := syncDirectory(defaults); err != nil {
			return fail(err)
		}
	} else if err != nil {
		return fail(err)
	} else if err := verifyConfigCandidate(source, candidate); err != nil {
		return fail(err)
	}
	if _, err := os.Lstat(active); errors.Is(err, os.ErrNotExist) {
		stage, err := os.MkdirTemp(idDir, ".active-")
		if err != nil {
			return fail(err)
		}
		if err := copyConfigTree(ctx, candidate, stage, true); err != nil {
			return fail(errors.Join(err, os.RemoveAll(stage)))
		}
		if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, active, unix.RENAME_NOREPLACE); err != nil {
			return fail(errors.Join(err, os.RemoveAll(stage)))
		}
		createdActive = true
		if err := syncDirectory(idDir); err != nil {
			return fail(err)
		}
	} else if err != nil {
		return fail(err)
	} else if err := checkPrivateConfigDirectory(active); err != nil {
		return fail(err)
	}
	return rollback, nil
}

func checkPrivateConfigDirectory(path string) error {
	if err := checkDirectory(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("plugin config directory must be private: %s", path)
	}
	return nil
}

func copyConfigTree(ctx context.Context, source, target string, mutable bool) error {
	files, dirs, total := 0, 0, int64(0)
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return checkPrivateConfigDirectory(source)
		}
		if !safeRelative(rel) || strings.Count(rel, string(filepath.Separator)) >= 16 {
			return fmt.Errorf("unsafe plugin config path %q", rel)
		}
		to := filepath.Join(target, rel)
		if entry.IsDir() {
			dirs++
			if dirs > maxBundleFiles {
				return errors.New("plugin config defaults exceed directory limit")
			}
			if err := checkPrivateConfigDirectory(path); err != nil {
				return err
			}
			return os.Mkdir(to, 0o700)
		}
		if err := checkRegular(path); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 || info.Mode().Perm()&0o111 != 0 {
			return fmt.Errorf("plugin config default must be a nonexecutable, single-link regular file: %s", rel)
		}
		files++
		total += info.Size()
		if files > maxBundleFiles || total > maxBundleBytes {
			return errors.New("plugin config defaults exceed size or file limit")
		}
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o400)
		if mutable {
			mode = 0o600
		}
		output, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			_ = input.Close()
			return err
		}
		_, copyErr := io.CopyN(output, input, info.Size())
		if copyErr == nil {
			copyErr = output.Sync()
		}
		return errors.Join(copyErr, input.Close(), output.Close())
	})
}

func verifyConfigCandidate(source, candidate string) error {
	if err := checkPrivateConfigDirectory(candidate); err != nil {
		return err
	}
	if err := filepath.WalkDir(candidate, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return checkPrivateConfigDirectory(path)
		}
		if err := checkRegular(path); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm() != 0o400 {
			return fmt.Errorf("plugin config candidate file changed mode: %s", path)
		}
		return nil
	}); err != nil {
		return err
	}
	want, err := bundleDigest(source)
	if err != nil {
		return err
	}
	got, err := bundleDigest(candidate)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("plugin config candidate conflicts with bundle defaults")
	}
	return nil
}
