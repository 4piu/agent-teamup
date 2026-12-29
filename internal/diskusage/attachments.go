// Package diskusage measures project storage without reading file contents.
package diskusage

import (
	"math"
	"strconv"
)

type Storage struct {
	AttachmentsBytes     int64 `json:"attachments_bytes"`
	AttachmentsWarnBytes int64 `json:"attachments_warn_bytes"`
	Parts                Parts `json:"parts"`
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
