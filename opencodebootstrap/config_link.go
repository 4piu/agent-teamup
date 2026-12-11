package opencodebootstrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// configFileInfo describes the file a coding app's config path leads to. A
// link the person made is followed; exists is false when nothing is there.
// A link that leads nowhere is an error, so Teamup never replaces the link.
func configFileInfo(path string) (info os.FileInfo, exists bool, err error) {
	link, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if link.Mode()&os.ModeSymlink == 0 {
		return link, true, nil
	}
	info, err = os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("%s is a link that leads nowhere; repair or remove the link first", path)
	}
	if err != nil {
		return nil, false, err
	}
	return info, true, nil
}

// followConfigLink returns the file a config path leads to, so a write replaces that
// file and leaves the person's link in place. A regular file, or a path with nothing
// there yet, is returned unchanged; a link that can't be followed, or that leads to
// something other than a regular file, is an error so the link is never
// replaced.
func followConfigLink(path string) (string, error) {
	link, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	if link.Mode()&os.ModeSymlink == 0 {
		if !link.Mode().IsRegular() {
			return "", fmt.Errorf("%s isn't a regular file; move it aside so Teamup can set up the connector", path)
		}
		return path, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%s is a link that leads nowhere; repair or remove the link first", path)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is a link to something other than a file; repair or remove the link first", path)
	}
	return resolved, nil
}

// configFolder checks a folder on the way to a config file. A link to a
// folder is followed; anything else that isn't a folder is refused by name.
func configFolder(path string) (exists bool, err error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return true, fmt.Errorf("%s is not a folder; move it aside so Teamup can set up the connector", path)
	}
	return true, nil
}
