//go:build !darwin && !windows

package connectorchat

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func processParent(process int) (int, bool) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(process), "stat"))
	if err != nil {
		return 0, false
	}
	closing := bytes.LastIndexByte(data, ')')
	if closing < 0 {
		return 0, false
	}
	fields := strings.Fields(string(data[closing+1:]))
	if len(fields) < 2 {
		return 0, false
	}
	parent, err := strconv.Atoi(fields[1])
	return parent, err == nil
}
