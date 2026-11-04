// Package diskusage measures attachment storage without reading file contents.
package diskusage

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
)

type Storage struct {
	AttachmentsBytes     int64 `json:"attachments_bytes"`
	AttachmentsWarnBytes int64 `json:"attachments_warn_bytes"`
}

func Attachments(root string) (int64, error) {
	entries, err := os.ReadDir(filepath.Join(root, ".teamup", "data", "attachments"))
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var size int64
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return 0, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > math.MaxInt64-size {
			return 0, fmt.Errorf("attachment sizes overflow")
		}
		size += info.Size()
	}
	return size, nil
}
func FormatBytes(size int64) string {
	if size < 1024 {
		return strconv.FormatInt(size, 10) + " B"
	}
	units := []string{"KB", "MB", "GB", "TB"}
	n := float64(size) / 1024
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	text := strconv.FormatFloat(math.Round(n*10)/10, 'f', 1, 64)
	if text[len(text)-2:] == ".0" {
		text = text[:len(text)-2]
	}
	return text + " " + units[i]
}
func Notice(size int64) string {
	return "Attachments use " + FormatBytes(size) + ". Nothing is removed automatically."
}
