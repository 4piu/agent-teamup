package packageacquire

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

func inspectStageDirectory(info os.FileInfo, path string) error {
	if !info.IsDir() {
		return fmt.Errorf("acquisition stage %q must be a directory", path)
	}
	return nil
}

func inspectStageFile(info os.FileInfo, path string, total *int64, limit int64) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("acquisition stage %q must be a regular file", path)
	}
	if info.Size() < 0 || info.Size() > limit || *total > limit-info.Size() {
		return fmt.Errorf("acquisition stage %q exceeds size limit", path)
	}
	*total += info.Size()
	return nil
}

func identifyStagePath(path string, info os.FileInfo) (stageIdentity, error) {
	file, err := os.Open(path)
	if err != nil {
		return stageIdentity{}, err
	}
	defer file.Close()
	current, err := os.Lstat(path)
	opened, openedErr := file.Stat()
	if err != nil || openedErr != nil || !os.SameFile(current, info) || !os.SameFile(opened, info) {
		return stageIdentity{}, fmt.Errorf("acquisition stage changed during inspection: %q", path)
	}
	var stat windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &stat); err != nil {
		return stageIdentity{}, err
	}
	identity := stageIdentity{device: uint64(stat.VolumeSerialNumber), inode: uint64(stat.FileIndexHigh)<<32 | uint64(stat.FileIndexLow), mode: info.Mode().Type(), size: info.Size()}
	if info.IsDir() {
		identity.size = 0
		return identity, nil
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return stageIdentity{}, err
	}
	identity.hash = hex.EncodeToString(hash.Sum(nil))
	return identity, nil
}

func verifyStagePath(path string, expected stageIdentity) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	actual, err := identifyStagePath(path, info)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("acquisition stage changed before removal: %q", path)
	}
	return nil
}
