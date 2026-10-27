// Package management defines the small versioned manager/core package seam.
package management

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
)

const ProtocolVersion = 1
const EntryProtocol = 1

// MinEntryProtocol is the oldest core entry protocol this command can run.
// It is a string so release and test builds can set it with go -ldflags -X.
var MinEntryProtocol = "1"

// RequiredCoreEntryProtocol validates the entry's build-time protocol minimum.
func RequiredCoreEntryProtocol() (int, error) {
	minimum, err := strconv.Atoi(MinEntryProtocol)
	if err != nil || minimum < 1 {
		return 0, fmt.Errorf("invalid management.MinEntryProtocol build value %q: must be a positive integer", MinEntryProtocol)
	}
	return minimum, nil
}

// Info is intentionally independent of room and connector state. The probe
// must not create a native or Teamup session.
type Info struct {
	ProtocolVersion    int    `json:"protocol_version"`
	Component          string `json:"component"`
	Version            string `json:"version"`
	Commit             string `json:"commit"`
	BuildTime          string `json:"build_time"`
	MinManagerProtocol int    `json:"min_manager_protocol"`
	PluginProtocol     int    `json:"plugin_protocol"`
	EntryProtocol      int    `json:"entry_protocol"`
	MinEntryProtocol   int    `json:"min_entry_protocol"`
}

func CurrentCore(pluginProtocol int) Info {
	build := buildinfo.Current()
	return Info{ProtocolVersion: ProtocolVersion, Component: "core", Version: build.Version,
		Commit: build.Commit, BuildTime: build.BuildTime, MinManagerProtocol: ProtocolVersion,
		PluginProtocol: pluginProtocol, EntryProtocol: EntryProtocol, MinEntryProtocol: 1}
}

// Probe runs only the bounded metadata command on a candidate core.
func Probe(path string) (Info, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, path, "__management", "info").Output()
	if err != nil {
		return Info{}, fmt.Errorf("probe core management info: %w", err)
	}
	if len(output) > 4096 {
		return Info{}, errors.New("core management info exceeds size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	decoder.DisallowUnknownFields()
	var info Info
	if err := decoder.Decode(&info); err != nil {
		return Info{}, fmt.Errorf("decode core management info: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Info{}, errors.New("core management info has trailing data")
	}
	if info.ProtocolVersion != ProtocolVersion || info.Component != "core" || info.MinManagerProtocol > ProtocolVersion ||
		info.MinManagerProtocol < 1 || info.PluginProtocol < 1 || info.EntryProtocol < 1 || info.MinEntryProtocol < 1 ||
		info.Version == "" || info.Commit == "" || info.BuildTime == "" {
		return Info{}, errors.New("unsupported or invalid core management info")
	}
	return info, nil
}
