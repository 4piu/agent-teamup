package diskusage

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"strings"
)

type Part struct {
	Bytes *int64 `json:"bytes,omitempty"`
	Error string `json:"error,omitempty"`
}

type Parts struct {
	Database    Part `json:"database"`
	Attachments Part `json:"attachments"`
	Logs        Part `json:"logs"`
	Programs    Part `json:"programs"`
	Other       Part `json:"other"`
}

type partIndex int

const (
	databasePart partIndex = iota
	attachmentsPart
	logsPart
	programsPart
	otherPart
	partCount
)

// Measure walks the room folder once. Each failure applies only to the parts
// covered by the failed entry.
func Measure(root string, warnBytes int64) (Storage, error) {
	var sizes [partCount]int64
	var parts Parts
	buckets := [partCount]*Part{&parts.Database, &parts.Attachments, &parts.Logs, &parts.Programs, &parts.Other}
	room := filepath.Join(root, ".teamup")
	attachmentDir := filepath.Join("data", "attachments")
	if err := filepath.WalkDir(room, func(path string, entry fs.DirEntry, readErr error) error {
		relative, err := filepath.Rel(room, path)
		if err != nil {
			return err
		}
		bucket := diskBucket(relative, entry)
		if relative == attachmentDir && readErr == nil && entry.Type().IsRegular() {
			parts.Attachments.Error = fmt.Sprintf("%s is not a directory", path)
		}
		if readErr == nil && !entry.IsDir() && entry.Type().IsRegular() {
			var info fs.FileInfo
			info, readErr = entry.Info()
			if readErr == nil && info.Mode().IsRegular() {
				if info.Size() > math.MaxInt64-sizes[bucket] {
					readErr = errors.New("file sizes overflow")
				} else {
					sizes[bucket] += info.Size()
				}
			}
		}
		if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
			set := func(i partIndex) {
				if buckets[i].Error == "" {
					buckets[i].Error = readErr.Error()
				}
			}
			set(bucket)
			switch relative {
			case ".":
				for i := range buckets {
					set(partIndex(i))
				}
			case "data":
				set(databasePart)
				set(attachmentsPart)
			case attachmentDir:
				set(attachmentsPart)
			}
		}
		return nil
	}); err != nil {
		return Storage{}, err
	}
	for i, part := range buckets {
		if part.Error == "" {
			part.Bytes = &sizes[i]
		}
	}
	if parts.Attachments.Error != "" {
		return Storage{}, errors.New(parts.Attachments.Error)
	}
	return Storage{AttachmentsBytes: *parts.Attachments.Bytes, AttachmentsWarnBytes: warnBytes, Parts: parts}, nil
}

func diskBucket(path string, entry fs.DirEntry) partIndex {
	switch path {
	case filepath.Join("data", "room.sqlite3"),
		filepath.Join("data", "room.sqlite3-wal"),
		filepath.Join("data", "room.sqlite3-shm"):
		if entry == nil || !entry.IsDir() {
			return databasePart
		}
	}
	if filepath.Dir(path) == filepath.Join("data", "attachments") && (entry == nil || !entry.IsDir()) {
		return attachmentsPart
	}
	for first := path; first != "."; first = filepath.Dir(first) {
		switch first {
		case "logs":
			return logsPart
		case "programs":
			return programsPart
		}
	}
	return otherPart
}

func (p Parts) Summary() string {
	result := make([]string, 0, 6)
	var total int64
	complete := true
	for _, item := range []struct {
		name string
		part Part
	}{
		{"database", p.Database}, {"attachments", p.Attachments}, {"logs", p.Logs}, {"programs", p.Programs}, {"other", p.Other},
	} {
		size := "couldn't measure"
		if item.part.Bytes != nil {
			size = FormatBytes(*item.part.Bytes)
			if *item.part.Bytes <= math.MaxInt64-total {
				total += *item.part.Bytes
			} else {
				complete = false
			}
		} else {
			complete = false
		}
		result = append(result, item.name+" "+size)
	}
	totalText := "couldn't measure"
	if complete {
		totalText = FormatBytes(total)
	}
	return "Disk: " + strings.Join(append(result, "total "+totalText), ", ")
}
