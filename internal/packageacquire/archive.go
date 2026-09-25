// Package packageacquire validates bounded package archives before selection.
package packageacquire

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

const maxArchiveBytes = 128 << 20
const maxUnpackedBytes = 128 << 20
const maxEntries = 256

// Unpack extracts a core or plugin archive into a fresh project-local staging
// directory. The caller must call cleanup even after a later install failure.
func Unpack(archivePath, stateDir string) (kind, artifact, digest string, cleanup func(), err error) {
	cleanup = func() {}
	info, err := os.Lstat(archivePath)
	if err != nil {
		return
	}
	if !info.Mode().IsRegular() || info.Size() > maxArchiveBytes {
		err = errors.New("package archive must be a bounded regular file")
		return
	}
	digest, err = toolchain.SHA256File(archivePath)
	if err != nil {
		return
	}
	stage, err := os.MkdirTemp(stateDir, ".package-")
	if err != nil {
		return
	}
	cleanup = func() { _ = os.RemoveAll(stage) }
	file, openErr := os.Open(archivePath)
	if openErr != nil {
		err = openErr
		return
	}
	defer file.Close()
	compressed, gzipErr := gzip.NewReader(file)
	if gzipErr != nil {
		err = gzipErr
		return
	}
	defer compressed.Close()
	reader := tar.NewReader(compressed)
	seen := map[string]bool{}
	var total int64
	for count := 0; ; count++ {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			err = nextErr
			return
		}
		if count >= maxEntries {
			err = errors.New("package archive has too many entries")
			return
		}
		name := strings.TrimSuffix(header.Name, "/")
		if name == "" || path.Clean(name) != name || path.IsAbs(name) || name == ".." ||
			strings.HasPrefix(name, "../") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
			err = fmt.Errorf("unsafe package archive path %q", header.Name)
			return
		}
		if seen[name] {
			err = fmt.Errorf("duplicate package archive entry %q", name)
			return
		}
		seen[name] = true
		target := filepath.Join(stage, filepath.FromSlash(name))
		switch header.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o700)
		case tar.TypeReg, tar.TypeRegA:
			if header.Size < 0 || header.Size > maxUnpackedBytes-total {
				err = errors.New("package archive exceeds unpacked size limit")
				return
			}
			total += header.Size
			if err = os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return
			}
			var output *os.File
			output, err = os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return
			}
			_, err = io.CopyN(output, reader, header.Size)
			if err == nil && header.Mode&0o111 != 0 {
				err = output.Chmod(0o700)
			}
			if closeErr := output.Close(); err == nil {
				err = closeErr
			}
		default:
			err = fmt.Errorf("unsupported package archive entry type %d", header.Typeflag)
		}
		if err != nil {
			return
		}
	}
	if len(seen) == 1 && seen["teamup-core"] {
		kind, artifact = "core", filepath.Join(stage, "teamup-core")
		return
	}
	var top string
	for name := range seen {
		first, _, _ := strings.Cut(name, "/")
		if top == "" {
			top = first
		}
		if first != top || name == top && !seen[top+"/manifest.json"] {
			err = errors.New("plugin archive must contain one versioned bundle directory")
			return
		}
	}
	if top == "" || !seen[top+"/manifest.json"] {
		err = errors.New("archive contains neither teamup-core nor a plugin bundle")
		return
	}
	kind, artifact = "plugin", filepath.Join(stage, top)
	return
}
