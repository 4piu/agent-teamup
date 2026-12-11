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

func syncDirectory(string) error { return nil }

func bundleExecutable(path string, info os.FileInfo) bool {
	return info.Mode().IsRegular() && strings.EqualFold(filepath.Ext(path), ".exe")
}
func configExecutable(path string, info os.FileInfo) bool { return bundleExecutable(path, info) }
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
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func ensurePrivateDirectory(path string) error { return project.MakePrivateDirectoryIfAbsent(path) }
