package packageacquire

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func inspectStageDirectory(info os.FileInfo, path string) error {
	return project.CheckPrivatePath(path, true)
}

func inspectStageFile(info os.FileInfo, path string, total *int64, limit int64) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsafe acquisition stage file %q", path)
	}
	if info.Size() < 0 || info.Size() > limit || *total > limit-info.Size() {
		return fmt.Errorf("acquisition stage %q exceeds size limit", path)
	}
	*total += info.Size()
	return nil
}

func identifyStagePath(path string, info os.FileInfo) (stageIdentity, error) {
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ, windows.OPEN_EXISTING, info.IsDir())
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
	identity := stageIdentity{device: uint64(stat.VolumeSerialNumber), inode: uint64(stat.FileIndexHigh)<<32 | uint64(stat.FileIndexLow), mode: info.Mode(), size: info.Size()}
	if info.IsDir() {
		identity.size = 0
		return identity, nil
	}
	if stat.NumberOfLinks != 1 {
		return stageIdentity{}, fmt.Errorf("unsafe acquisition stage file %q", path)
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
