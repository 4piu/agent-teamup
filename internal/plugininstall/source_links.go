package plugininstall

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/plugins"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// followSourceLinks lets a person's plugin folder use links: a link to the
// folder itself, or a member that links to a regular file, installs from what
// the link leads to. A folder without links is used as it is. Otherwise the
// followed contents are copied to a private scratch folder, and cleanup
// removes it.
func followSourceLinks(bundlePath, pluginsRoot string) (source string, cleanup func(), err error) {
	noop := func() {}
	resolved, err := filepath.EvalSymlinks(bundlePath)
	if err != nil {
		return "", noop, fmt.Errorf("%s leads nowhere; check the path or the link", bundlePath)
	}
	// The folder the person named, not its scratch copy, must not hold the
	// project's own plugin store.
	if rel, err := filepath.Rel(resolved, pluginsRoot); err == nil && (rel == "." || safeRelative(rel)) {
		return "", noop, errors.New("plugin bundle cannot contain the project plugin store")
	}
	hasLink := false
	entries := 0
	err = filepath.WalkDir(resolved, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := checkSourceShape(resolved, path, &entries); err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		hasLink = true
		return checkSourceLink(resolved, path)
	})
	if err != nil {
		return "", noop, err
	}
	if !hasLink {
		return resolved, noop, nil
	}
	scratch, err := os.MkdirTemp("", "teamup-plugin-source-")
	if err != nil {
		return "", noop, err
	}
	cleanup = func() { _ = os.RemoveAll(scratch) }
	if err := copyFollowingLinks(resolved, scratch, declaredEntrypoint(resolved)); err != nil {
		cleanup()
		return "", noop, err
	}
	return scratch, cleanup, nil
}

func checkSourceLink(root, path string) error {
	rel, _ := filepath.Rel(root, path)
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%q in the plugin folder is a link that leads nowhere; repair or remove it", rel)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%q in the plugin folder links to something other than a file; replace the link with the file itself", rel)
	}
	return nil
}

// declaredEntrypoint names the program the manifest points at, or "" when the
// manifest can't say; every other check of the manifest is left to the normal
// bundle check.
func declaredEntrypoint(source string) string {
	path := filepath.Join(source, "manifest.json")
	// Only a regular file within the manifest size limit is read; anything
	// else is left for the normal bundle check to refuse.
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > plugins.MaxManifestBytes {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var manifest struct {
		Entrypoint struct {
			Executable string `json:"executable"`
		} `json:"entrypoint"`
	}
	if json.Unmarshal(data, &manifest) != nil || manifest.Entrypoint.Executable == "" {
		return ""
	}
	return filepath.Join(source, filepath.FromSlash(manifest.Entrypoint.Executable))
}

// checkSourceShape applies the bounds on how many entries and how deep a
// plugin folder may be before anything is read or copied, as the check of a
// folder without links does.
func checkSourceShape(root, path string, entries *int) error {
	*entries++
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	if *entries > 2*maxBundleFiles || strings.Count(rel, string(filepath.Separator)) >= 16 {
		return errors.New("local plugin bundle exceeds directory-count or depth limit")
	}
	return nil
}

func copyFollowingLinks(source, target, entrypoint string) error {
	files, total := 0, int64(0)
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		destination := filepath.Join(target, rel)
		if entry.IsDir() {
			return os.Mkdir(destination, 0o700)
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%q in the plugin folder isn't a regular file; replace the link or folder with the file itself", rel)
		}
		files++
		total += info.Size()
		if files > maxBundleFiles || total > maxBundleBytes {
			return errors.New("local plugin bundle exceeds size or file-count limit")
		}
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		defer input.Close()
		output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.CopyN(output, input, info.Size()); err != nil {
			_ = output.Close()
			return err
		}
		if err := output.Close(); err != nil {
			return err
		}
		// Every member keeps the permission bits it has: they are part of the
		// bundle's identity and of its settings check. The copy belongs to
		// the installer, so owner read and write are added to let it be read
		// back. Only the entrypoint's execute bit is replaced by what the
		// installer could do with the original file, because the copy has
		// another owner and group.
		mode := info.Mode().Perm() | 0o600
		if path == entrypoint {
			mode &^= 0o111
			if executableByInstaller(path, info) {
				mode |= 0o700
			}
		}
		return os.Chmod(destination, mode)
	})
}
