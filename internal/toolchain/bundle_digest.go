package toolchain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	maxBundleDigestFiles = 256
	maxBundleDigestBytes = 128 << 20
)

// BundleDigest is the artifact fingerprint shared by installation and
// activation. It hashes every relative path, directory/file kind, file size,
// executable bit, and file byte in WalkDir order. A changed ancillary file
// therefore invalidates the selected bundle before another process starts.
func BundleDigest(root string) (string, error) {
	return bundleDigest(root, "", false)
}

// BundleDigestForInstall fingerprints the source as it will be published.
// The Unix installer gives the validated entrypoint owner-execute permission.
//
// A member that is a link the person made is fingerprinted as the regular file
// it leads to, with that file's own permission bits; an installed bundle
// (BundleDigest) never has links.
func BundleDigestForInstall(root, entrypoint string) (string, error) {
	if runtime.GOOS == "windows" {
		return bundleDigest(root, "", true)
	}
	return bundleDigest(root, entrypoint, true)
}

func bundleDigest(root, installedEntrypoint string, followLinks bool) (string, error) {
	hash := sha256.New()
	files, directories, total := 0, 0, int64(0)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			if !entry.IsDir() {
				return errors.New("plugin bundle root is not a directory")
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if followLinks && entry.Type()&os.ModeSymlink != 0 {
			if info, err = os.Stat(path); err != nil {
				return fmt.Errorf("plugin bundle member %q is a link that leads nowhere", rel)
			}
		}
		if entry.IsDir() {
			directories++
			if directories > maxBundleDigestFiles || strings.Count(rel, string(filepath.Separator)) >= 16 {
				return errors.New("plugin bundle exceeds directory-count or depth limit")
			}
		} else {
			if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("plugin bundle member %q is not a regular file", rel)
			}
			files++
			total += info.Size()
			if files > maxBundleDigestFiles || total > maxBundleDigestBytes {
				return errors.New("plugin bundle exceeds size or file-count limit")
			}
		}
		var size [8]byte
		if entry.IsDir() {
			_, _ = hash.Write([]byte{0})
		} else {
			_, _ = hash.Write([]byte{1})
		}
		binary.BigEndian.PutUint64(size[:], uint64(len(rel)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write([]byte(rel))
		if entry.IsDir() {
			return nil
		}
		binary.BigEndian.PutUint64(size[:], uint64(info.Size()))
		_, _ = hash.Write(size[:])
		if rel == installedEntrypoint || info.Mode().Perm()&0o100 != 0 {
			_, _ = hash.Write([]byte{1})
		} else {
			_, _ = hash.Write([]byte{0})
		}
		file, opened, err := openRegular(path)
		if err != nil {
			return err
		}
		if opened.Size() != info.Size() {
			_ = file.Close()
			return fmt.Errorf("plugin bundle member %q changed while it was read", rel)
		}
		n, err := io.Copy(hash, io.LimitReader(file, info.Size()+1))
		err = errors.Join(err, file.Close())
		if err == nil && n != info.Size() {
			err = fmt.Errorf("plugin bundle member %q changed while it was read", rel)
		}
		return err
	})
	return hex.EncodeToString(hash.Sum(nil)), err
}
