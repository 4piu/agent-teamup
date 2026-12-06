package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func checkDirectory(path string) error         { return project.CheckPrivatePath(path, true) }
func checkRegular(path string) error           { return project.CheckPrivatePath(path, false) }
func ensurePrivateDirectory(path string) error { return project.MakePrivateDirectory(path) }
func syncDirectory(string) error               { return nil }

func safeBundleMember(path string, info os.FileInfo) bool {
	return project.CheckPrivatePath(path, info.IsDir()) == nil
}
func singleLink(path string, _ os.FileInfo) bool {
	file, err := project.OpenPrivatePath(path, 0, windows.OPEN_EXISTING, false)
	if err != nil {
		return false
	}
	defer file.Close()
	var stat windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &stat) == nil && stat.NumberOfLinks == 1
}
func bundleExecutable(path string, info os.FileInfo) bool {
	return info.Mode().IsRegular() && strings.EqualFold(filepath.Ext(path), ".exe")
}
func configExecutable(path string, info os.FileInfo) bool { return bundleExecutable(path, info) }
func publishedMode(info os.FileInfo, mode os.FileMode) bool {
	return info.Mode().Perm()&0o200 == mode&0o200
}
func privateDirectoryMode(os.FileInfo) bool { return true } // checkDirectory checked the ACL.
func privateFileMode(os.FileInfo) bool      { return true } // checkRegular checked the ACL.
func allowedPublishedModes(info os.FileInfo, modes map[os.FileMode]bool) bool {
	for mode := range modes {
		if publishedMode(info, mode) {
			return true
		}
	}
	return false
}

func endpointCleanupBarrier(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	connection, err := localruntime.DialVerified(ctx, path)
	if err == nil {
		_ = connection.Close()
		return "server endpoint remains bound"
	}
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return ""
	}
	return fmt.Sprintf("server endpoint absence could not be verified: %v", err)
}

func safeRelative(value string) bool {
	return value != "." && filepath.IsLocal(value) && filepath.Clean(value) == value
}

func sealBundleFile(path string, mode os.FileMode) error {
	file, err := project.OpenPrivatePath(path, windows.GENERIC_WRITE, windows.OPEN_EXISTING, false)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}
