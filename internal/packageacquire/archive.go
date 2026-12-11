// Package packageacquire validates bounded package archives before selection.
package packageacquire

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/toolchain"

	"github.com/4piu/agent-teamup/internal/project"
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
	stage, err := project.CreatePrivateTempDirectory(stateDir, ".package-")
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
	extractor := archiveStage{root: stage, seen: make(map[string]bool)}
	reader := bufio.NewReader(file)
	signature, _ := reader.Peek(4)
	if string(signature) == "PK\x03\x04" {
		err = extractor.unpackZIP(file, info.Size())
	} else {
		// The gzip reader verifies its own signature and retains the existing
		// error for data that does not begin with either signature.
		err = extractor.unpackTarGzip(reader)
	}
	if err != nil {
		return
	}
	seen := extractor.seen
	if len(seen) == 1 && seen[toolchain.ProgramName("teamup-core")] {
		kind, artifact = "core", filepath.Join(stage, toolchain.ProgramName("teamup-core"))
		return
	}
	if len(seen) == 1 && seen[toolchain.ProgramName("teamup")] {
		kind, artifact = "manager", filepath.Join(stage, toolchain.ProgramName("teamup"))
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

type archiveStage struct {
	root    string
	seen    map[string]bool
	written int64
}

func (stage *archiveStage) unpackTarGzip(source io.Reader) error {
	compressed, err := gzip.NewReader(source)
	if err != nil {
		return err
	}
	defer compressed.Close()
	reader := tar.NewReader(compressed)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		target, err := stage.entryTarget(header.Name)
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o700)
		case tar.TypeReg, tar.TypeRegA:
			if header.Size < 0 || header.Size > maxUnpackedBytes-stage.written {
				return errors.New("package archive exceeds unpacked size limit")
			}
			err = stage.writeFile(target, reader, header.Mode&0o111 != 0)
		default:
			return fmt.Errorf("unsupported package archive entry type %d", header.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

func (stage *archiveStage) unpackZIP(source io.ReaderAt, size int64) error {
	reader, err := zip.NewReader(source, size)
	// Apply the same path validation to both formats, regardless of GODEBUG.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return err
	}
	for _, entry := range reader.File {
		target, err := stage.entryTarget(entry.Name)
		if err != nil {
			return err
		}
		if entry.Flags&1 != 0 {
			return fmt.Errorf("encrypted package archive entry %q", entry.Name)
		}
		if entry.Method != zip.Store && entry.Method != zip.Deflate {
			return fmt.Errorf("unsupported package archive compression method %d", entry.Method)
		}
		if err := stage.extractZIPEntry(entry, target); err != nil {
			return err
		}
	}
	return nil
}

func (stage *archiveStage) extractZIPEntry(entry *zip.File, target string) error {
	mode := entry.Mode()
	if !validZIPMode(entry, mode) {
		return fmt.Errorf("unsupported package archive entry type for %q", entry.Name)
	}
	if mode.IsDir() {
		return os.MkdirAll(target, 0o700)
	}
	source, err := entry.Open()
	if err != nil {
		return err
	}
	defer source.Close()
	return stage.writeFile(target, source, mode&0o111 != 0)
}

func validZIPMode(entry *zip.File, mode os.FileMode) bool {
	if mode.Type() != os.ModeDir && !mode.IsRegular() {
		return false
	}
	// archive/zip maps unknown Unix types to regular files. Check the
	// original type bits when the creator stores Unix attributes.
	const (
		unixCreator   = 3
		macOSCreator  = 19
		unixTypeMask  = 0o170000
		unixRegular   = 0o100000
		unixDirectory = 0o040000
	)
	switch entry.CreatorVersion >> 8 {
	case unixCreator, macOSCreator:
		kind := entry.ExternalAttrs >> 16 & unixTypeMask
		return kind == 0 || kind == unixRegular || kind == unixDirectory
	default:
		return true
	}
}

func (stage *archiveStage) entryTarget(originalName string) (string, error) {
	if len(stage.seen) >= maxEntries {
		return "", errors.New("package archive has too many entries")
	}
	name := strings.TrimSuffix(originalName, "/")
	if name == "" || path.Clean(name) != name || path.IsAbs(name) || name == ".." ||
		strings.HasPrefix(name, "../") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("unsafe package archive path %q", originalName)
	}
	if stage.seen[name] {
		return "", fmt.Errorf("duplicate package archive entry %q", name)
	}
	stage.seen[name] = true
	return filepath.Join(stage.root, filepath.FromSlash(name)), nil
}

func (stage *archiveStage) writeFile(target string, source io.Reader, executable bool) (err error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := output.Close(); err == nil {
			err = closeErr
		}
	}()
	remaining := maxUnpackedBytes - stage.written
	written, err := io.Copy(output, io.LimitReader(source, remaining))
	stage.written += written
	if err != nil {
		return err
	}
	if written == remaining {
		// Check EOF (and any ZIP checksum) without writing beyond the limit.
		var extra [1]byte
		if _, err := io.ReadFull(source, extra[:]); err != io.EOF {
			if err != nil {
				return err
			}
			return errors.New("package archive exceeds unpacked size limit")
		}
	}
	if executable {
		return output.Chmod(0o700)
	}
	return nil
}
