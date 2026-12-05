package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// coreEndpoint mirrors the core's Darwin endpoint format. An empty result
// denotes an unavailable or unsafe user temp directory or an oversized path.
func coreEndpoint(projectID string) string {
	output, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		return ""
	}
	directory := strings.TrimSuffix(string(output), "\n")
	if !strings.HasSuffix(directory, "/") || !filepath.IsAbs(directory) || strings.IndexByte(directory, 0) >= 0 {
		return ""
	}
	return coreEndpointInUserTemp(projectID, filepath.Clean(directory), os.Geteuid())
}

func coreEndpointInUserTemp(projectID, directory string, euid int) string {
	info, err := os.Lstat(directory)
	if err != nil || info.Mode() != os.ModeDir|0o700 {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(euid) {
		return ""
	}
	path := filepath.Join(directory, "teamup-v1-"+projectID+".sock")
	if len(path) > 103 {
		return ""
	}
	return path
}
